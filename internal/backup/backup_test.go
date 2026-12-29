package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/crypto"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/docker/dockertest"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/transfer"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 迁出拿到锁之后，以前被强制结束时留下的、确认属于 DockHop 的工作目录删掉；迁入的和用户无归属目录不动。
func TestDropStaleOutWork(t *testing.T) {
	home := t.TempDir()
	_ = host.MarkOwnedDir(filepath.Join(home, "work", "out-old"))
	for _, p := range []string{"work/out-old/bundle", "work/out-user/note", "work/in-x/bundle"} {
		full := filepath.Join(home, p)
		os.MkdirAll(filepath.Dir(full), 0o700)
		os.WriteFile(full, []byte("x"), 0o600)
	}
	dropStale(home)
	if _, err := os.Stat(filepath.Join(home, "work", "out-old")); !os.IsNotExist(err) {
		t.Errorf("遗留的迁出工作目录应删掉：%v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "work", "out-user", "note")); err != nil {
		t.Errorf("无归属标记的 out- 目录绝不应删除：%v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "work", "in-x", "bundle")); err != nil {
		t.Errorf("迁入的不应动：%v", err)
	}
}

// 检查环境时按 Ctrl+C：还没改动任何东西，按“已取消”处理（日志、目录都不留），不显示被打断的
// 那一步“失败”了。被打断的那一步返回什么错误都有可能，看的是用户有没有按 Ctrl+C。
func TestCancelWhileChecking(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case strings.HasSuffix(r.URL.Path, "/info"):
			cancel() // 读取 Docker 信息时用户按了 Ctrl+C
			<-r.Context().Done()
		default:
			http.Error(w, `{"message":"x"}`, http.StatusInternalServerError)
		}
		return true
	})
	dc := fake.Client()
	var out bytes.Buffer
	failed := 0
	err := Run(ctx, Deps{Docker: dc, Screen: ui.New(&out, false, nil).WithContext(ctx), Home: t.TempDir(),
		Failed: func(string) { failed++ }}, Options{})
	if !errors.Is(err, ui.ErrCancelled) || !strings.Contains(out.String(), "已取消，这台服务器上什么都没有改动") || strings.Contains(out.String(), "✗") {
		t.Fatalf("应按已取消处理、不显示失败：%v\n%s", err, out.String())
	}
	if failed > 0 {
		t.Errorf("取消不算失败：%d", failed)
	}
}

// 还没改动这台服务器就停下了（这里是读取 Docker 信息就失败）：照样显示迁出失败、留着日志，但不算一次失败
// （问题表 D10）；失败的次数只算动了手之后没成功的（见 TestEnding）。
func TestStopBeforeChangeNotCounted(t *testing.T) {
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		http.Error(w, `{"message":"x"}`, http.StatusInternalServerError) // 读取 Docker 信息就失败
		return true
	})
	dc := fake.Client()
	var out bytes.Buffer
	failed := 0
	err := Run(context.Background(), Deps{Docker: dc, Screen: ui.New(&out, false, nil), Home: t.TempDir(),
		Failed: func(string) { failed++ }}, Options{})
	if !errors.Is(err, ui.ErrReported) || !strings.Contains(out.String(), "❌ 迁出失败") || failed != 0 {
		t.Fatalf("应显示失败，不算一次失败（算了 %d 次）：%v\n%s", failed, err, out.String())
	}
}

// 迁出的结局：结果摘要按它写，失败的次数按它统计。传输开始之后用户自己结束传输都算正常结束
// （新服务器迁入失败时，失败算在新服务器那边）；停机打包之后失败、停下的容器没能全部恢复算失败；
// 还没改动就取消或者停下、停机打包时按 Ctrl+C 中断的不算失败。
func TestEnding(t *testing.T) {
	bg := context.Background()
	stopped, cancel := context.WithCancel(bg)
	cancel()
	serving := &transfer.Server{}
	// state 是这次迁出走到了哪里：开始了传输（serving）、新服务器报告的结果、停下了几个容器、恢复了几个。
	type state struct {
		serving             bool
		status              string
		toRestore, restored int
	}
	cases := []struct {
		name string
		ctx  context.Context
		err  error
		st   state
		want ending
	}{
		{"新服务器迁入成功", bg, nil, state{serving: true, status: "success"}, endSucceeded},
		{"新服务器迁入失败后结束传输", bg, nil, state{serving: true, status: "failed"}, endSucceeded},
		{"传输时按 Ctrl+C 结束", stopped, nil, state{serving: true}, endSucceeded},
		{"还没改动就停下（检查发现问题、停机前核对发现变了）", bg, ui.ErrReported, state{}, endStopped},
		{"停机打包之后失败", bg, ui.ErrReported, state{toRestore: 2, restored: 2}, endFailed},
		{"停下的容器没能全部恢复", bg, nil, state{toRestore: 2, restored: 1}, endFailed},
		{"还没改动就按了 Ctrl+C", stopped, ui.ErrReported, state{}, endCancelled},
		{"回答问题时按了 Ctrl+D", bg, io.EOF, state{}, endCancelled},
		{"停机打包时按了 Ctrl+C", stopped, ui.ErrReported, state{toRestore: 2, restored: 2}, endInterrupted},
	}
	for _, c := range cases {
		r := testRun(t, Deps{}, Options{})
		if c.st.serving {
			r.server = serving
		}
		r.status, r.toRestore, r.restored = c.st.status, c.st.toRestore, c.st.restored
		if got := r.ending(c.ctx, c.err); got != c.want {
			t.Errorf("%s：%v，应为 %v", c.name, got, c.want)
		}
	}
}

// 迁出停下时，建议单独写在建议里（结果摘要的“建议：”一行），不接在原因后面：以前磁盘可能不够、端口都被占用、
// 容器停不下、停下的容器恢复不了这四处，把建议当成了出错的细节和原因连成一句，结果摘要里没有建议。
func TestAdviceIsHint(t *testing.T) {
	hintApart(t, "磁盘可能不够", outSteps(t, 1<<60, 0))
	if ln, err := net.Listen("tcp", ":65535"); err == nil { // 占不上是别的程序在用，一样
		defer ln.Close()
	}
	hintApart(t, "端口都被占用", outSteps(t, 10, 65535))

	fake := dockertest.New(t, func(http.ResponseWriter, *http.Request) bool { return false }) // 停止、启动都失败
	r := testRun(t, Deps{Docker: fake.Client()}, Options{})
	web := &docker.Container{ID: "web-id", Name: "/web"}
	web.State.Running = true
	_, stopErr := r.stopSources(context.Background(), &collected{sel: &selection{items: []*item{{c: web}}}})
	hintApart(t, "容器停不下", stopErr)
	r.stopped = []StoppedContainer{{Name: "web", ID: "web-id", State: "running"}}
	hintApart(t, "停下的容器恢复不了", r.resumeSources(context.Background(), time.Now()))
}

// hintApart 确认 err 是带建议的 *ui.Failure，建议没有接在原因里。
func hintApart(t *testing.T, what string, err error) {
	t.Helper()
	var f *ui.Failure
	if !errors.As(err, &f) || f.Hint == "" || strings.Contains(f.Error(), f.Hint) {
		t.Errorf("%s：建议应单独写在建议里：%v（建议：%q）", what, err, ui.HintOf(err))
	}
}

// outSteps 用只有一个容器 web（挂着数据卷 data，大小 size）的假 Docker 按步骤迁出 web，--port 是 port；
// 返回在提供下载之前停下时出的错。
func outSteps(t *testing.T, size int64, port int) error {
	t.Helper()
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/info":
			io.WriteString(w, `{"ServerVersion":"27.5.1"}`)
		case "/containers/json":
			io.WriteString(w, `[{"Id":"web-id","Names":["/web"],"State":"running"}]`)
		case "/containers/web-id/json":
			io.WriteString(w, `{"Id":"web-id","Name":"/web","Image":"sha256:img","Config":{"Image":"alpine"},"State":{"Status":"running","Running":true},`+
				`"Mounts":[{"Type":"volume","Name":"data","Destination":"/data","RW":true}]}`)
		case "/system/df":
			fmt.Fprintf(w, `{"Volumes":[{"Name":"data","UsageData":{"Size":%d}}]}`, size)
		case "/images/sha256:img/json":
			io.WriteString(w, `{"Id":"sha256:img","Size":100}`)
		case "/volumes":
			io.WriteString(w, `{"Volumes":[{"Name":"data","Driver":"local"}]}`)
		case "/volumes/data":
			io.WriteString(w, `{"Name":"data","Driver":"local"}`)
		default:
			return false
		}
		return true
	})
	return testRun(t, Deps{Docker: fake.Client()}, Options{Include: []string{"web"}, Port: port}).steps(context.Background())
}

type enospcWriter struct{ left int }

func (w *enospcWriter) Write(p []byte) (int, error) {
	if w.left <= 0 {
		return 0, &os.PathError{Op: "write", Path: "bundle", Err: syscall.ENOSPC}
	}
	if len(p) > w.left {
		n := w.left
		w.left = 0
		return n, &os.PathError{Op: "write", Path: "bundle", Err: syscall.ENOSPC}
	}
	w.left -= len(p)
	return len(p), nil
}

func TestFailPoint(t *testing.T) {
	// 与 worker/src/index.js 的 POINT_RE 保持一致，确保所有错误点都会被线上接收。
	pointRe := regexp.MustCompile(`^(in|out):[a-z_]{1,24}$`)
	check := func(name string, r *run, err error, want string) {
		t.Helper()
		got := r.failPoint(err)
		if got != want {
			t.Errorf("%s = %q，应为 %q", name, got, want)
		}
		if !pointRe.MatchString(got) {
			t.Errorf("%s 返回的 %q 不符合 Worker 白名单正则", name, got)
		}
	}

	step4 := func() *run {
		r := testRun(t, Deps{}, Options{})
		r.Screen.Begin(4, totalSteps, "停机打包数据")
		return r
	}
	r := step4()
	check("第 4 步通用错误", r, errors.New("boom"), "out:pack")
	r.Screen.Fail()
	check("Fail() 后仍保持第 4 步", r, errors.New("boom"), "out:pack")

	// 第 4 步内源容器未全恢复（无论来自 resumeSources 还是 cleanup），不能被 out:pack 遮蔽。
	r2 := step4()
	r2.toRestore, r2.restored = 2, 1
	check("第 4 步内源容器未全恢复", r2, errors.New("boom"), "out:restore_stopped")
	check("resumeSources 返回 errRestoreStopped", step4(), &ui.Failure{Kind: errRestoreStopped, Reason: "恢复失败"}, "out:restore_stopped")

	// 第 4 步内按真实根因细分错误点。
	check("停止源容器失败", step4(), &ui.Failure{Kind: errStopSource, Reason: "停不下"}, "out:stop")
	check("打包容器改动失败", step4(), &ui.Failure{Kind: errPackChanges, Reason: "改动失败"}, "out:pack_changes")
	check("打包数据卷失败", step4(), &ui.Failure{Kind: errPackVolume, Reason: "卷失败"}, "out:pack_volume")
	check("打包宿主机数据失败", step4(), &ui.Failure{Kind: errPackHost, Reason: "目录失败"}, "out:pack_host")
	changedErr := copyOpen(context.Background(), io.Discard, strings.NewReader("abc"), "/data/a.db", 8, false, t.Logf)
	check("打包期间文件变化", step4(), &ui.Failure{Kind: errPackHost, Reason: "打包目录失败", Err: changedErr}, "out:pack_changed")
	if ui.HintOf(&ui.Failure{Kind: errPackHost, Reason: "打包目录失败", Err: changedErr}) == "" {
		t.Error("文件变化错误应保留排查建议")
	}

	// 磁盘写满（经过真实 bundle.Writer 的 tar→zstd→age 流水线）必须透传 ENOSPC 并识别为 out:disk_full。
	link, _ := crypto.NewLink("1.2.3.4", 8080)
	bw, err := bundle.NewWriter(&enospcWriter{left: 512}, link)
	if err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 256<<10)
	for i := range payload {
		payload[i] = byte(i*31 + i/257) // 不可压缩数据，确保密文写出超过 512 字节触发 ENOSPC
	}
	_, _, werr := bw.AddStream("volumes/big", bytes.NewReader(payload))
	if werr == nil {
		werr = bw.Close()
	}
	if !errors.Is(werr, syscall.ENOSPC) {
		t.Fatalf("bundle.Writer 写入磁盘满时必须保留 syscall.ENOSPC 以便分类，实际：%v", werr)
	}
	volDiskErr := &ui.Failure{Kind: errPackVolume, Reason: "打包数据卷失败", Err: werr, Hint: diskHint(werr)}
	check("打包数据卷写满磁盘", step4(), volDiskErr, "out:disk_full")
	if volDiskErr.Hint == "" {
		t.Error("磁盘写满时应给出空间检查建议")
	}

	r5 := testRun(t, Deps{}, Options{})
	r5.Screen.Begin(5, totalSteps, "打包镜像")
	check("第 5 步通用错误", r5, errors.New("boom"), "out:images")
	check("第 5 步写满磁盘", r5, &ui.Failure{Reason: "导出镜像失败", Err: werr}, "out:disk_full")

	r3 := testRun(t, Deps{}, Options{})
	r3.server = &transfer.Server{}
	check("传输阶段", r3, nil, "out:serve")

	if StepPoint(0) != "" || StepPoint(5) != "out:images" {
		t.Errorf("StepPoint 异常：0=%q 5=%q", StepPoint(0), StepPoint(5))
	}
}

// 导出镜像期间若标签改指向另一个镜像（或导出的 tar 内 manifest.json 与清单记录的 ImageID 不一致），
// 必须拒绝生成迁移包，不能把错误版本冒充原版本发出去。
func TestExportImagesRejectsRetag(t *testing.T) {
	const idA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const idB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	makeSaveTar := func(cfgID string) []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		manifest := fmt.Sprintf(`[{"Config":"%s.json","RepoTags":["app:stable"],"Layers":[]}]`, strings.TrimPrefix(cfgID, "sha256:"))
		tw.WriteHeader(&tar.Header{Name: "manifest.json", Typeflag: tar.TypeReg, Size: int64(len(manifest)), Mode: 0o644})
		tw.Write([]byte(manifest))
		tw.Close()
		return buf.Bytes()
	}

	for _, tc := range []struct {
		name      string
		inspectID string
		tarID     string
		rawTar    []byte
		wantErr   bool
	}{
		{"正常一致", idA, idA, nil, false},
		{"导出前标签已漂移", idB, idB, nil, true},
		{"导出归档实际内容与清单不符", idA, idB, nil, true},
		{"元数据前干净截断（缺少结束块与清单）", idA, "", func() []byte {
			var b bytes.Buffer
			tw := tar.NewWriter(&b)
			tw.WriteHeader(&tar.Header{Name: "layer.tar", Typeflag: tar.TypeReg, Size: 5, Mode: 0o644})
			tw.Write([]byte("hello"))
			tw.Close()
			return b.Bytes()[:1024] // 切掉 tar 全零结束块且不含 manifest.json
		}(), true},
		{"含清单但缺少 tar 结束块（成员边界截断）", idA, "", func() []byte {
			full := makeSaveTar(idA)
			return full[:len(full)-1024] // 剥掉末尾 1024 字节全零块
		}(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
				switch req.URL.Path {
				case "/images/app:stable/json", "/images/" + idA + "/json":
					fmt.Fprintf(w, `{"Id":%q}`, tc.inspectID)
				case "/images/get":
					if tc.rawTar != nil {
						w.Write(tc.rawTar)
					} else {
						w.Write(makeSaveTar(tc.tarID))
					}
				default:
					return false
				}
				return true
			})
			link, _ := crypto.NewLink("1.2.3.4", 8080)
			r := testRun(t, Deps{Docker: fake.Client()}, Options{})
			r.workdir = t.TempDir()
			_, _, err := r.exportImages(context.Background(), link, map[string]string{"app:stable": idA}, 100)
			if tc.wantErr && err == nil {
				t.Fatal("镜像不一致或归档截断时必须失败")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("一致且完整的镜像不应失败：%v", err)
			}
		})
	}
}

// 打包数据卷时若归档流在成员边界提前截断或返回 ErrUnexpectedEOF，packVolumeStream 必须当场报错。
func TestPackVolumeStreamRejectsTruncatedTar(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "dockhop-data/", Typeflag: tar.TypeDir, Mode: 0o755})
	tw.WriteHeader(&tar.Header{Name: "dockhop-data/a.txt", Typeflag: tar.TypeReg, Size: 5, Mode: 0o644})
	tw.Write([]byte("hello"))
	tw.WriteHeader(&tar.Header{Name: "dockhop-data/b.txt", Typeflag: tar.TypeReg, Size: 5, Mode: 0o644})
	tw.Write([]byte("world"))
	tw.Close()
	full := buf.Bytes()

	for _, tc := range []struct {
		name    string
		stream  io.Reader
		wantErr bool
	}{
		{"完整归档", bytes.NewReader(full), false},
		{"成员边界截断（干净 EOF）", bytes.NewReader(full[:1536]), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			link, _ := crypto.NewLink("1.2.3.4", 8080)
			var out bytes.Buffer
			bw, err := bundle.NewWriter(&out, link)
			if err != nil {
				t.Fatal(err)
			}
			r := testRun(t, Deps{}, Options{})
			_, _, stats, err := r.addVerifiedStream(bw, "volumes/data", "卷 data", tc.stream, 0, "dockhop-data")
			if tc.wantErr && err == nil {
				t.Fatal("残缺卷归档必须报错")
			}
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("完整卷归档不应报错：%v", err)
				}
				if stats.Entries != 3 || stats.Files != 2 || stats.FileBytes != 10 || stats.Digest == "" {
					t.Fatalf("完整卷归档清点摘要不对：%+v", stats)
				}
			}
		})
	}
}

// runSteps 遇到未预料 panic 时必须 recover 并转成 *ui.Failure，不让外层源容器恢复逻辑被跳过。
func TestRunStepsRecoversPanic(t *testing.T) {
	r := testRun(t, Deps{Docker: nil}, Options{})
	err := r.runSteps(context.Background())
	if err == nil || !strings.Contains(err.Error(), "内部错误") {
		t.Fatalf("runSteps 应捕获 panic 并返回内部错误，实际：%v", err)
	}
}

// 源机停机打包时若有容器因超时被强杀（退出码 137），stopSources 必须返回其名称供记入清单并在目标端提醒用户。
func TestStopSourcesReturnsForceStopped(t *testing.T) {
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/containers/db-id/stop", "/containers/web-id/stop":
			w.WriteHeader(http.StatusNoContent)
		case "/containers/db-id/json":
			io.WriteString(w, `{"Id":"db-id","Name":"/db","State":{"Running":false,"ExitCode":137}}`)
		case "/containers/web-id/json":
			io.WriteString(w, `{"Id":"web-id","Name":"/web","State":{"Running":false,"ExitCode":0}}`)
		default:
			http.NotFound(w, r)
		}
		return true
	})
	db := &docker.Container{ID: "db-id", Name: "/db"}
	db.State.Running = true
	web := &docker.Container{ID: "web-id", Name: "/web"}
	web.State.Running = true
	r := testRun(t, Deps{Docker: fake.Client()}, Options{})
	forced, err := r.stopSources(context.Background(), &collected{sel: &selection{items: []*item{{c: db}, {c: web}}}})
	if err != nil {
		t.Fatalf("stopSources 不应报错：%v", err)
	}
	if len(forced) != 1 || forced[0] != "db" {
		t.Fatalf("应只记录退出码 137 的 db，实际：%v", forced)
	}
}

// DH-18：scene 必须区分 running 与 restarting（与 stoppedState 保持一致），确保等待确认期间进入重启循环能被 recheck 发现。
func TestSceneDistinguishesRunningAndRestarting(t *testing.T) {
	mk := func(status string, running, paused bool) *item {
		c := &docker.Container{ID: "c1", Name: "/app"}
		c.State.Status, c.State.Running, c.State.Paused = status, running, paused
		return &item{c: c}
	}
	sRun := scene([]*item{mk("running", true, false)})
	sRestart := scene([]*item{mk("restarting", true, false)})
	if sRun[0] == sRestart[0] || !strings.HasSuffix(sRestart[0], " restarting") {
		t.Fatalf("running 与 restarting 必须区分：run=%v restart=%v", sRun, sRestart)
	}
}

// DH-17：hostTar 在打包阶段跳过超过 bigLimit 的文件时，通过 onSkip 回传真实跳过列表，保证清单与归档一致。
func TestHostTarActualSkippedCallback(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, "small.txt")
	big := filepath.Join(dir, "big.bin")
	os.WriteFile(small, []byte("ok"), 0o600)
	os.WriteFile(big, make([]byte, 2048), 0o600)

	var skipped []string
	rc := (hostTar{
		ctx:      context.Background(),
		roots:    []string{dir},
		base:     dir,
		bigLimit: 1024,
		onSkip:   func(p string) { skipped = append(skipped, p) },
		logf:     func(string, ...any) {},
	}).stream()
	defer rc.Close()

	tr := tar.NewReader(rc)
	var archived []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		archived = append(archived, h.Name)
	}
	if len(skipped) != 1 || skipped[0] != big {
		t.Fatalf("onSkip 应回调真实跳过的超大文件 %q，实际：%v", big, skipped)
	}
	if strings.Contains(strings.Join(archived, ","), "big.bin") {
		t.Fatalf("超大文件不应进入 tar 归档：%v", archived)
	}
}
