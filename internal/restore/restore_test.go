package restore

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/crypto"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/docker/dockertest"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 检查环境时按 Ctrl+C：还没改动新服务器，按“已取消”处理，不显示被打断的那一步“失败”了。
func TestCancelWhileChecking(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/info") {
			cancel() // 读取 Docker 信息时用户按了 Ctrl+C
			<-r.Context().Done()
			return true
		}
		return false
	})
	dc := fake.Client()
	link, _ := crypto.NewLink("127.0.0.1", 1)
	var out bytes.Buffer
	var counted []string
	err := Run(ctx, Deps{Docker: dc, Screen: ui.New(&out, false, nil).WithContext(ctx), Home: t.TempDir(),
		Succeeded: func() { counted = append(counted, "成功") }, Failed: func(string) { counted = append(counted, "失败") },
	}, Options{Link: link, Yes: true})
	if !errors.Is(err, ui.ErrCancelled) || !strings.Contains(out.String(), "已取消，这台服务器上什么都没有改动") || strings.Contains(out.String(), "✗") {
		t.Fatalf("应按已取消处理、不显示失败：%v\n%s", err, out.String())
	}
	if len(counted) > 0 {
		t.Errorf("取消不算成功也不算失败：%v", counted)
	}
}

// 还没改动这台服务器就停下了（这里是读取 Docker 信息就失败）：照样显示迁入失败、留着日志，但不算一次失败
// （问题表 D10）；失败的次数只算动了手之后没成功的（见 TestEnding）。
func TestStopBeforeChangeNotCounted(t *testing.T) {
	fake := dockertest.New(t, func(http.ResponseWriter, *http.Request) bool { return false })
	dc := fake.Client() // 读取 Docker 信息就失败
	link, _ := crypto.NewLink("127.0.0.1", 1)
	var out bytes.Buffer
	var counted []string
	err := Run(context.Background(), Deps{Docker: dc, Screen: ui.New(&out, false, nil), Home: t.TempDir(),
		Succeeded: func() { counted = append(counted, "成功") }, Failed: func(string) { counted = append(counted, "失败") },
	}, Options{Link: link, Yes: true})
	if !errors.Is(err, ui.ErrReported) || !strings.Contains(out.String(), "❌ 迁入失败") || len(counted) > 0 {
		t.Fatalf("应显示失败，不算成功也不算失败：%v %v\n%s", err, counted, out.String())
	}
}

// 迁入的结局：结果摘要按它写，迁移次数按它统计。已经提交、只是清理没做完的，服务和数据都已迁入，
// 算成功；只迁入了一部分、改动之后失败的算失败；还没改动就取消或者停下、改动之后按 Ctrl+C 中断的
// 不算成功也不算失败。
func TestEnding(t *testing.T) {
	bg := context.Background()
	stopped, cancel := context.WithCancel(bg)
	cancel()
	// state 是这次迁入走到了哪里：开始了事务（began）、提交了、只保留了一部分、删过上次留下的内容。
	type state struct{ began, committed, partial, rollbackDone bool }
	cases := []struct {
		name string
		ctx  context.Context
		err  error
		st   state
		want ending
	}{
		{"迁入完成", bg, nil, state{began: true, committed: true}, endSucceeded},
		{"已经提交，清理没做完", bg, ui.ErrReported, state{began: true, committed: true}, endCommitted},
		{"只迁入了一部分", bg, errPartial, state{began: true, committed: true, partial: true}, endPartial},
		{"还没改动就停下（检查发现问题、动手前核对发现变了）", bg, ui.ErrReported, state{}, endStopped},
		{"改动之后失败", bg, ui.ErrReported, state{began: true}, endFailed},
		{"还没改动就按了 Ctrl+C", stopped, ui.ErrReported, state{}, endCancelled},
		{"回答问题时按了 Ctrl+D", bg, io.EOF, state{}, endCancelled},
		{"改动之后按了 Ctrl+C", stopped, ui.ErrReported, state{began: true}, endInterrupted},
		{"删除上次留下的内容之后按了 Ctrl+C", stopped, ui.ErrReported, state{rollbackDone: true}, endInterrupted},
	}
	for _, c := range cases {
		r := testMigrate(t, Deps{}, Options{})
		if c.st.began {
			r.at.mg = r // 开始改动了（见 steps）
		}
		r.out.committed, r.out.partial, r.out.rollbackDone = c.st.committed, c.st.partial, c.st.rollbackDone
		if got := r.ending(c.ctx, c.err); got != c.want {
			t.Errorf("%s：%v，应为 %v", c.name, got, c.want)
		}
	}
}

// 删除上次被强制结束的迁入留下的内容时按 Ctrl+C：和这次迁入失败时的撤销一样做完，不能停在
// 一半；也不能说成“什么都没有改动”、当作普通的取消（那样日志会被删掉）。删不掉的地方列在
// 结果里，回滚资料留着，下次运行迁入时接着删。
func TestCancelDuringRecovery(t *testing.T) {
	for _, stuck := range []bool{false, true} {
		t.Run(fmt.Sprintf("删不掉=%v", stuck), func(t *testing.T) {
			t.Setenv("PATH", t.TempDir()) // 不调用这台机器上真的 docker compose
			home := t.TempDir()
			dir := filepath.Join(home, "rollback", "current")
			j, err := openJournal(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"new-a", "new-b"} {
				for _, e := range []Entry{{Op: opContainer, Name: name}, {Op: opCreated, Name: name, ID: name}} {
					if err := j.add(e); err != nil {
						t.Fatal(err)
					}
				}
			}
			j.close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var deleted []string
			fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
				p := req.URL.Path
				switch {
				case p == "/info":
					io.WriteString(w, `{"ServerVersion":"29.0.0"}`)
				case p == "/containers/json":
					io.WriteString(w, `[]`)
				case req.Method == http.MethodGet && strings.HasSuffix(p, "/json"):
					name := strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/json")
					fmt.Fprintf(w, `{"Id":%q,"Name":"/%s","State":{"Status":"running","Running":true}}`, name, name)
				case req.Method == http.MethodDelete:
					cancel() // 删第一个容器时用户按了 Ctrl+C
					if stuck && p == "/containers/new-a" {
						return false
					}
					deleted = append(deleted, strings.TrimPrefix(p, "/containers/"))
					w.WriteHeader(http.StatusNoContent)
				default:
					return false
				}
				return true
			})
			dc := fake.Client()
			link, _ := crypto.NewLink("127.0.0.1", 1)
			var out bytes.Buffer
			err = Run(ctx, Deps{Docker: dc, Screen: ui.New(&out, false, nil).WithContext(ctx), Home: home}, Options{Link: link, Yes: true})
			_, statErr := os.Stat(journalPath(dir))
			text := out.String()
			if errors.Is(err, ui.ErrCancelled) || !errors.Is(err, ui.ErrReported) || strings.Contains(text, "什么都没有改动") {
				t.Fatalf("改动过这台服务器，不能按普通的取消处理：%v\n%s", err, text)
			}
			if !stuck {
				if strings.Join(deleted, ",") != "new-b,new-a" || statErr == nil || !strings.Contains(text, "迁入的内容已全部删除") {
					t.Fatalf("按了 Ctrl+C 也要删完（删了 %v，日志还在：%v）：\n%s", deleted, statErr == nil, text)
				}
				return
			}
			if statErr != nil || !strings.Contains(text, "迁入的内容没能全部删除") || !strings.Contains(text, "new-a 没能删除") ||
				!strings.Contains(text, "回滚资料："+dir) {
				t.Fatalf("删不掉的要列在结果里，回滚资料留着：\n%s", text)
			}
		})
	}
}

// 迁出正在运行（拿着 out.lock）时，它的临时容器在读数据卷：迁入不能把它当作遗留的删掉。
// 这里是老版本的临时容器（没记是谁的）；旧服务器连不上，迁入在下载之前就结束。
func TestRestoreKeepsRunningExportHelper(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // 不调用这台机器上真的 docker compose
	home := t.TempDir()
	lock, err := host.TryLock(filepath.Join(home, "locks", "out.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()
	var deleted []string
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case strings.HasSuffix(req.URL.Path, "/containers/json"):
			io.WriteString(w, `[{"Id":"export-helper","Names":["/dockhop-helper-x-1"],"Labels":{"dockhop.helper":"1"}}]`)
		case req.Method == http.MethodDelete:
			deleted = append(deleted, req.URL.Path)
			w.WriteHeader(204)
		default:
			return false
		}
		return true
	})
	dc := fake.Client()
	link, _ := crypto.NewLink("127.0.0.1", 1)
	var out bytes.Buffer
	Run(context.Background(), Deps{Docker: dc, Home: home, Screen: ui.New(&out, false, nil), Prompt: ui.NewPrompter(nil, &out)}, Options{Link: link})
	if len(deleted) > 0 {
		t.Errorf("删除了 %v", deleted)
	}
}

// 不经过命令行调用迁入时可以不给 MountPoint，按这台机器的实际情况判断（见 host.IsMountPoint），
// 不能在换目录时崩溃（问题表 D14）。挂载信息只有 Linux 上有，别的系统上只看不崩溃。
func TestRunDefaultsMountPoint(t *testing.T) {
	r := newRun(Deps{Home: t.TempDir()}, Options{})
	mg, err := r.begin(nil, &checked{}, &bundleFiles{}, &scope{})
	if err != nil {
		t.Fatal(err)
	}
	defer mg.j.close()
	if _, err := mg.newDirSwap(t.TempDir(), true); err != nil && runtime.GOOS == "linux" {
		t.Fatal(err)
	}
}

func TestFailPoint(t *testing.T) {
	r := testRun(t, Deps{}, Options{})
	r.Screen.Begin(5, totalSteps, "恢复数据")
	if got := r.failPoint(endFailed); got != "in:data" {
		t.Errorf("第 5 步 = %q，应为 in:data", got)
	}
	r.Screen.Fail()
	if got := r.failPoint(endFailed); got != "in:data" {
		t.Errorf("Fail() 后仍应为 in:data，实际 %q", got)
	}
	if got := r.failPoint(endPartial); got != "in:partial" {
		t.Errorf("部分迁入 = %q，应为 in:partial", got)
	}

	r2 := testRun(t, Deps{}, Options{})
	r2.at.sc = &scope{}
	if got := r2.failPoint(endStopped); got != "in:begin" {
		t.Errorf("开始事务失败 = %q，应为 in:begin", got)
	}

	if StepPoint(0) != "" || StepPoint(6) != "in:start" {
		t.Errorf("StepPoint 异常：0=%q 6=%q", StepPoint(0), StepPoint(6))
	}
}

// 迁入成功结果摘要必须输出：已核验数据统计、未迁入大文件、源机强杀容器（过滤掉本次未迁入的容器，但保留共用数据的源容器）、
// 系统路径提示与快照切流提醒。
func TestReportSuccessIncludesVerificationCaveatsAndSnapshotReminder(t *testing.T) {
	var out bytes.Buffer
	link, _ := crypto.NewLink("127.0.0.1", 1)
	r := testRun(t, Deps{Screen: ui.New(&out, false, nil)}, Options{Link: link})
	r.out.verified.addVolume(bundle.ArchiveStats{Files: 10, FileBytes: 4096})
	r.out.verified.addBind(bundle.ArchiveStats{Files: 2, FileBytes: 1024})
	r.at.chk = &checked{}
	r.at.pkg = &bundleFiles{m: &bundle.Manifest{
		Containers:   []bundle.Container{{Name: "db"}, {Name: "skipped-app"}},
		ForceStopped: []string{"db", "skipped-app", "shared-worker"},
	}}
	r.at.sc = &scope{
		items: []*citem{{m: bundle.Container{Name: "db", State: "running"}, c: &docker.Container{}}},
		projects: []bundle.Project{{
			Name:    "blog",
			Skipped: []string{"/opt/blog/dump.sql"},
		}},
	}
	if err := r.report(context.Background(), endSucceeded); err != nil {
		t.Fatalf("成功报告不应返回错误：%v", err)
	}
	got := out.String()
	for _, want := range []string{
		"数据核验：已核对 1 个数据卷、1 个挂载目录（共 12 个文件，5KB）",
		"⚠️ 未迁入的大文件（>100MB）：/opt/blog/dump.sql",
		"⚠️ 源机停机时超时被强杀（退出码 137）：db、shared-worker，请核查其数据完整性",
		snapshotReminder,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("成功结果摘要缺少 %q：\n%s", want, got)
		}
	}
	if strings.Contains(got, "skipped-app") {
		t.Errorf("本次未迁入的容器不应出现在强杀提醒中：\n%s", got)
	}
}

// restoreBind 在解压同一遍流中校验 ArchiveStats：一致时登记 verified 统计，不一致时中止写入且不落盘。
func TestRestoreBindVerifiesArchiveStats(t *testing.T) {
	root := t.TempDir()
	dst := filepath.Join(root, "app-data")
	rel := strings.TrimPrefix(dst, "/")
	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	tw.WriteHeader(&tar.Header{Name: rel + "/", Typeflag: tar.TypeDir, Mode: 0o755})
	tw.WriteHeader(&tar.Header{Name: rel + "/ok.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 4})
	tw.Write([]byte("good"))
	tw.Close()
	raw := tb.Bytes()
	wantStats, err := bundle.ScanArchiveWithStats(bytes.NewReader(raw), rel)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, "binds", "b1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "binds", "b1", "part-000001"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. 校验和篡改：拒绝且目标目录未创建
	badStats := wantStats
	badStats.Digest = strings.Repeat("0", 64)
	rBad := testRun(t, Deps{}, Options{})
	mgBad, err := rBad.begin(nil, &checked{}, &bundleFiles{dataDir: dataDir}, &scope{})
	if err != nil {
		t.Fatal(err)
	}
	defer mgBad.j.close()
	if err := mgBad.restoreBind(context.Background(), bundle.Bind{ID: "b1", Path: dst, Dir: true, Parts: 1, Stats: &badStats}); err == nil || !strings.Contains(err.Error(), "清点结果") {
		t.Fatalf("清点不一致时 restoreBind 必须报错：%v", err)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("清点不一致时不应替换目标目录")
	}

	// 2. 清点一致：正常恢复并计入 verified 统计
	rOK := testRun(t, Deps{}, Options{})
	mgOK, err := rOK.begin(nil, &checked{}, &bundleFiles{dataDir: dataDir}, &scope{})
	if err != nil {
		t.Fatal(err)
	}
	defer mgOK.j.close()
	if err := mgOK.restoreBind(context.Background(), bundle.Bind{ID: "b1", Path: dst, Dir: true, Parts: 1, Stats: &wantStats}); err != nil {
		t.Fatalf("清点一致时 restoreBind 不应报错：%v", err)
	}
	if mgOK.out.verified.binds != 1 || mgOK.out.verified.files != 1 || mgOK.out.verified.bytes != 4 {
		t.Fatalf("verified 统计不对：%+v", mgOK.out.verified)
	}
}

// writeVolumeStream 写入数据卷时同一遍流式校验 SHA-256：校验和一致时计入 verified，篡改时报错。
func TestWriteVolumeStreamVerifiesDigest(t *testing.T) {
	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	tw.WriteHeader(&tar.Header{Name: "dockhop-data/", Typeflag: tar.TypeDir, Mode: 0o755})
	tw.WriteHeader(&tar.Header{Name: "dockhop-data/db.dat", Typeflag: tar.TypeReg, Mode: 0o644, Size: 6})
	tw.Write([]byte("123456"))
	tw.Close()
	raw := tb.Bytes()
	wantStats, err := bundle.ScanArchiveWithStats(bytes.NewReader(raw), "dockhop-data")
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, "volumes", "vol1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "volumes", "vol1", "part-000001"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/images/json":
			io.WriteString(w, `[{"Id":"sha256:1","RepoTags":["alpine:latest"]}]`)
		case r.Method == http.MethodPost && r.URL.Path == "/containers/create":
			io.WriteString(w, `{"Id":"helper-1"}`)
		case r.Method == http.MethodPut && r.URL.Path == "/containers/helper-1/archive":
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete && r.URL.Path == "/containers/helper-1":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
		return true
	})

	badStats := wantStats
	badStats.Digest = strings.Repeat("a", 64)
	mgBad := testMigrate(t, Deps{Docker: fake.Client()}, Options{})
	mgBad.pkg = &bundleFiles{dataDir: dataDir}
	if err := mgBad.writeVolumeStream(context.Background(), bundle.Volume{Name: "vol1", Parts: 1, Stats: &badStats}, "vol1", false, nil); err == nil || !strings.Contains(err.Error(), "校验和") {
		t.Fatalf("卷流校验和不一致必须报错：%v", err)
	}

	mgOK := testMigrate(t, Deps{Docker: fake.Client()}, Options{})
	mgOK.pkg = &bundleFiles{dataDir: dataDir}
	if err := mgOK.writeVolumeStream(context.Background(), bundle.Volume{Name: "vol1", Parts: 1, Stats: &wantStats}, "vol1", false, nil); err != nil {
		t.Fatalf("卷流校验和一致不应报错：%v", err)
	}
	if mgOK.out.verified.volumes != 1 || mgOK.out.verified.files != 1 || mgOK.out.verified.bytes != 6 {
		t.Fatalf("卷 verified 统计不对：%+v", mgOK.out.verified)
	}
}

func TestWorkdirClashes(t *testing.T) {
	plan := &bundle.Plan{
		Binds:    []bundle.PlanBind{{Path: "/mnt/nvme0n1-4/hermes"}},
		Projects: []bundle.PlanProject{{WorkingDir: "/mnt/nvme0n1-4/apps/blog"}},
	}
	if workdirClashes(plan, "/mnt/nvme0n1-4/.dockhop-work") {
		t.Fatal("同盘兄弟目录 .dockhop-work 不应判定为冲突")
	}
	if !workdirClashes(&bundle.Plan{Binds: []bundle.PlanBind{{Path: "/mnt/nvme0n1-4"}}}, "/mnt/nvme0n1-4/.dockhop-work") {
		t.Fatal("挂载目录包含 .dockhop-work 时必须判定为冲突，避免替换挂载目录时删掉工作文件")
	}
}
