package restore

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/compose"
	"github.com/lx969788249/dockhop/internal/crypto"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/docker/dockertest"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/logging"
	"github.com/lx969788249/dockhop/internal/preflight"
	"github.com/lx969788249/dockhop/internal/spec"
	"github.com/lx969788249/dockhop/internal/transfer"
)

// DH-01：目标路径出现非 ErrNotExist 错误时必须 fail-closed，绝不按 Existed=false 记账导致回滚误删原件。
func TestFailClosedUnknownDestinationPreservesOriginal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("权限拒绝用例需要非 root 运行")
	}
	for _, kind := range []string{"directory", "file"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			parent := filepath.Join(root, "target")
			staged := filepath.Join(root, "staged")
			sub := parent
			if kind == "directory" {
				sub = filepath.Join(parent, "service")
			}
			os.MkdirAll(sub, 0o700)
			os.MkdirAll(staged, 0o700)
			sentinel := filepath.Join(sub, "config")
			os.WriteFile(sentinel, []byte("original"), 0o600)
			os.WriteFile(filepath.Join(staged, "config"), []byte("incoming"), 0o600)

			m := testMigrate(t, Deps{}, Options{})
			m.j = testJournal(t)

			if err := os.Chmod(parent, 0o000); err != nil {
				t.Fatal(err)
			}
			defer os.Chmod(parent, 0o700)
			probe := sub
			if kind == "file" {
				probe = sentinel
			}
			if _, err := os.Lstat(probe); !errors.Is(err, os.ErrPermission) {
				t.Skipf("环境未返回权限拒绝：%v", err)
			}

			var err error
			if kind == "directory" {
				err = m.replaceDir(staged, sub)
			} else {
				_, err = m.installTree(staged, sub, nil)
			}
			_ = os.Chmod(parent, 0o700)
			if err == nil {
				t.Fatal("目标路径读不到时必须返回错误")
			}
			entries, rerr := readJournal(m.j.dir)
			if rerr != nil {
				t.Fatal(rerr)
			}
			if issues := m.undo.rollback(context.Background(), entries); len(issues) > 0 {
				t.Fatalf("未写入改动时回滚不应报错：%v", issues)
			}
			got, rerr := os.ReadFile(sentinel)
			if rerr != nil || string(got) != "original" {
				t.Fatalf("回滚后原件应完整保留，实际 got=%q err=%v", got, rerr)
			}
		})
	}
}

// DH-02 / R-08：重试跳过清单损坏或 Docker 查询返回 500 时必须中止，不能按未迁入处理并在 --yes 下覆盖已保留服务。
func TestSkipDoneFailClosedOnCorruptJSONAndDocker500(t *testing.T) {
	t.Run("状态文件损坏时中止", func(t *testing.T) {
		home := t.TempDir()
		r := testRun(t, Deps{Home: home}, Options{})
		r.opts.Link.Token = "tok-bad"
		r.engineID = "ENG-1"
		p := r.donePath()
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte("{corrupt"), 0o600)
		if err := r.skipDone(context.Background(), &checked{}); err == nil {
			t.Fatal("损坏的跳过清单必须阻断迁入")
		}
		if err := r.mergeDone("tok-bad", "ENG-1", []doneContainer{{Name: "app", ID: "id-1"}}); err == nil {
			t.Fatal("损坏的跳过清单不应被 mergeDone 静默覆盖")
		}
	})

	t.Run("容器查询 500 中止而 404 允许重迁", func(t *testing.T) {
		for _, status := range []int{http.StatusInternalServerError, http.StatusNotFound} {
			home := t.TempDir()
			fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
				if req.URL.Path == "/containers/id-good/json" {
					http.Error(w, `{"message":"err"}`, status)
					return true
				}
				return false
			})
			r := testRun(t, Deps{Home: home, Docker: fake.Client()}, Options{})
			r.opts.Link.Token = "tok-retry"
			r.engineID = "ENG-1"
			if err := r.mergeDone("tok-retry", "ENG-1", []doneContainer{{Name: "good", ID: "id-good"}}); err != nil {
				t.Fatal(err)
			}
			chk := &checked{}
			err := r.skipDone(context.Background(), chk)
			if status == http.StatusInternalServerError && err == nil {
				t.Fatal("Docker 500 必须阻断 skipDone")
			}
			if status == http.StatusNotFound && (err != nil || slices.Contains(chk.d.SkipContainers, "good")) {
				t.Fatalf("明确 404 应允许重迁：err=%v skip=%v", err, chk.d.SkipContainers)
			}
		}
	})
}

// DH-04：同名同镜像但无 Compose 项目标签的应急独立容器绝不能被停删；停写查询报错时绝不能动数据。
func TestRollbackProtectsStandaloneEmergencyOccupantAndUnknownWriter(t *testing.T) {
	t.Run("保护无项目标签同名同镜像应急容器", func(t *testing.T) {
		fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
			switch req.Method + " " + req.URL.Path {
			case "GET /containers/old/json":
				http.NotFound(w, req)
			case "GET /containers/web/json":
				io.WriteString(w, `{"Id":"rescue","Name":"/web","Image":"sha256:orig","Config":{"Image":"busybox","Labels":{}},"State":{"Running":true,"Status":"running"}}`)
			case "POST /containers/rescue/stop", "DELETE /containers/rescue":
				w.WriteHeader(204)
			default:
				return false
			}
			return true
		})
		u := testUndo(t, fake.Client(), nil)
		u.record = func(Entry) error { return nil }
		o := OldContainer{Name: "web", ID: "old", State: "exited",
			Raw: []byte(`{"Id":"old","Name":"/web","Image":"sha256:orig","HostConfig":{},"Config":{"Image":"busybox","Labels":{"com.docker.compose.project":"original"}}}`)}
		issues := u.rollback(context.Background(), []Entry{{Op: opComposeOld, Name: "original", Old: []OldContainer{o}}})
		calls := fake.Calls()
		if slices.Contains(calls, "POST /containers/rescue/stop") || slices.Contains(calls, "DELETE /containers/rescue") {
			t.Fatalf("绝不能停止或删除无项目标签的应急容器：%v", calls)
		}
		if len(issues) == 0 {
			t.Fatal("原容器名被外来容器占用时必须报告回滚问题")
		}
	})

	t.Run("停写阶段查询原容器报错阻断动数据", func(t *testing.T) {
		var volumeTouched atomic.Bool
		fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
			if strings.HasPrefix(req.URL.Path, "/volumes/") {
				volumeTouched.Store(true)
			}
			return false // 全部返回 500
		})
		u := testUndo(t, fake.Client(), nil)
		o := OldContainer{Name: "web", ID: "old", State: "running", Raw: []byte(`{"Id":"old","Name":"/web"}`)}
		issues := u.rollback(context.Background(), []Entry{
			{Op: opComposeOld, Name: "original", Old: []OldContainer{o}},
			{Op: opVolume, Name: "data", Existed: false},
		})
		if len(issues) == 0 || volumeTouched.Load() {
			t.Fatalf("查询原容器失败时必须阻断动数据：issues=%v volumeTouched=%v", issues, volumeTouched.Load())
		}
	})
}

// DH-08 & DH-14：卷备份删除失败必须阻止旧服务重启；InspectVolume 500 必须报错且不静默跳过。
func TestRollbackVolumeBackupDeleteFailureAndInspectError(t *testing.T) {
	t.Run("备份删除失败阻止旧服务启动", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("目录只读用例需要非 root 运行")
		}
		var started atomic.Bool
		fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
			switch req.URL.Path {
			case "/volumes/data":
				io.WriteString(w, `{"Name":"data","Driver":"local"}`)
			case "/containers/create":
				io.WriteString(w, `{"Id":"helper"}`)
			case "/containers/helper/wait":
				io.WriteString(w, `{"StatusCode":0}`)
			case "/containers/helper/archive":
				io.Copy(io.Discard, req.Body)
			case "/containers/helper/start", "/containers/helper":
				w.WriteHeader(204)
			case "/containers/svc/json":
				io.WriteString(w, `{"Id":"svc","State":{"Status":"exited","Running":false}}`)
			case "/containers/svc/start":
				started.Store(true)
				w.WriteHeader(204)
			default:
				return false
			}
			return true
		})
		dir := t.TempDir()
		backup := filepath.Join(dir, "volume-0001")
		f, _ := os.Create(backup)
		tw := tar.NewWriter(f)
		tw.WriteHeader(&tar.Header{Name: "dockhop-data/", Typeflag: tar.TypeDir, Mode: 0o755})
		tw.Close()
		f.Close()
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(dir, 0o700)

		u := testUndo(t, fake.Client(), nil)
		u.vio = &volumeIO{dc: fake.Client(), image: "alpine", helperBin: "/unused"}
		issues := u.rollback(context.Background(), []Entry{
			{Op: opStop, Name: "svc", ID: "svc", State: "running"},
			{Op: opVolume, Name: "data", Existed: true, Backup: backup},
		})
		if len(issues) == 0 || started.Load() {
			t.Fatalf("备份未删掉时必须报错并阻止启动旧服务：issues=%v started=%v", issues, started.Load())
		}
	})

	t.Run("InspectVolume 500 必须报告问题", func(t *testing.T) {
		fake := dockertest.New(t, nil)
		u := testUndo(t, fake.Client(), nil)
		issues := u.rollback(context.Background(), []Entry{{Op: opVolume, Name: "v1", Existed: false}})
		if len(issues) == 0 {
			t.Fatal("InspectVolume 500 时回滚必须报告问题")
		}
	})
}

// DH-09：写入与读取校验对称，绝不写出系统路径 opMkdir；appendJournal 遇到残尾或无换行合法尾行都不会损坏日志。
func TestJournalWriteReadSymmetryAndTailRepair(t *testing.T) {
	j := testJournal(t)
	if err := j.add(Entry{Op: opMkdir, Path: "/srv"}); err == nil {
		t.Fatal("写端必须拒绝系统目录 opMkdir /srv")
	}
	if err := j.add(Entry{Op: opMkdir, Path: "/srv/app"}); err != nil {
		t.Fatalf("非系统子目录应允许写入：%v", err)
	}
	j.close()
	if _, err := readJournal(j.dir); err != nil {
		t.Fatalf("写出的记录应能原样读回：%v", err)
	}

	// 1) 断电截断残行后再 appendJournal
	dir1 := t.TempDir()
	j1, err := openJournalFor(dir1, "ENG-1")
	if err != nil {
		t.Fatal(err)
	}
	_ = j1.add(Entry{Op: opComposeOld, Name: "p", Old: []OldContainer{{ID: "old", Name: "app"}}})
	j1.close()
	f1, _ := os.OpenFile(journalPath(dir1), os.O_APPEND|os.O_WRONLY, 0)
	_, _ = io.WriteString(f1, `{"op":"sta`)
	f1.Close()
	if err := appendJournal(dir1, Entry{Op: opRebuilt, Name: "app", ID: "new-1"}); err != nil {
		t.Fatalf("残行后追加失败：%v", err)
	}
	got1, err := readJournal(dir1)
	if err != nil || len(got1) != 3 {
		t.Fatalf("修复残行并追加后应读回 3 条记录：len=%d err=%v", len(got1), err)
	}

	// 2) 合法记录仅缺换行符时必须保留该条（绝不误截）并补换行再追加
	dir2 := t.TempDir()
	j2, err := openJournalFor(dir2, "ENG-1")
	if err != nil {
		t.Fatal(err)
	}
	j2.close()
	raw, _ := os.ReadFile(journalPath(dir2))
	os.WriteFile(journalPath(dir2), bytes.TrimSuffix(raw, []byte("\n")), 0o600)
	if err := appendJournal(dir2, Entry{Op: opRebuilt, Name: "app", ID: "new-2"}); err != nil {
		t.Fatalf("合法无换行尾行后追加失败：%v", err)
	}
	got2, err := readJournal(dir2)
	if err != nil || len(got2) != 2 || got2[0].Op != opStart || got2[1].Op != opRebuilt {
		t.Fatalf("应完整保留首条并追加新条：%+v err=%v", got2, err)
	}
}

// DH-05 & DH-13：部分提交日志改写成功必须保留 EngineID；改写失败必须阻塞停放且 cleanLeftovers 拒绝清理混合日志。
func TestPartialCommitRewriteEngineIDAndMixedLeftoverGuard(t *testing.T) {
	t.Run("改写成功后保留 EngineID 且阻止另一台引擎清理", func(t *testing.T) {
		ctx := context.Background()
		fake := dockertest.New(t, nil)
		r := testRun(t, Deps{Docker: fake.Client(), Log: &logging.Logger{}}, Options{})
		r.engineID = "ENG-A"
		j, err := openJournalFor(r.rbDir, r.engineID)
		if err != nil {
			t.Fatal(err)
		}
		_ = j.add(Entry{Op: opRename, Group: "good", ID: "old", Name: "app", Backup: "app.bak"})
		pc := Entry{Op: opPartialCommit, Names: []string{"good"}, Token: "tok", Done: []doneContainer{{Name: "app", ID: "new"}}}
		_ = j.add(pc)
		j.close()
		entries, err := readJournal(r.rbDir)
		if err != nil {
			t.Fatal(err)
		}
		issues, left := r.finishPartial(ctx, entries, pc)
		if len(issues) != 0 || len(left) == 0 {
			t.Fatalf("应只剩清理残留：issues=%v left=%v", issues, left)
		}
		after, err := readJournal(r.rbDir)
		if err != nil {
			t.Fatal(err)
		}
		if journalEngineID(after) != "ENG-A" {
			t.Fatalf("改写后丢失 EngineID：%q", journalEngineID(after))
		}
		r.engineID = "ENG-B"
		if r.checkJournalEngine(ctx, after, r.rbDir) == nil {
			t.Fatal("不同引擎必须被阻止清理")
		}
	})

	t.Run("改写失败时阻塞停放且绝不把混合日志当纯提交清理", func(t *testing.T) {
		var started, deletedBad atomic.Bool
		fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
			switch req.Method + " " + req.URL.Path {
			case "GET /containers/old-bad/json", "GET /containers/bad.bak/json":
				fmt.Fprintf(w, `{"Id":"old-bad","Name":"/bad.bak","State":{"Status":"running","Running":%t}}`, started.Load())
			case "GET /containers/bad/json":
				http.NotFound(w, req)
			case "POST /containers/old-bad/rename":
				w.WriteHeader(204)
			case "POST /containers/old-bad/start":
				started.Store(true)
				w.WriteHeader(204)
			case "DELETE /containers/old-good":
				return false
			case "DELETE /containers/old-bad":
				deletedBad.Store(true)
				w.WriteHeader(204)
			default:
				return false
			}
			return true
		})
		home := t.TempDir()
		r := testRun(t, Deps{Home: home, Docker: fake.Client(), Log: &logging.Logger{}}, Options{})
		r.engineID = "ENG-A"
		j, err := openJournalFor(r.rbDir, r.engineID)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range []Entry{
			{Op: opStop, Group: "bad", Name: "bad", ID: "old-bad", State: "running"},
			{Op: opRename, Group: "bad", Name: "bad", ID: "old-bad", Backup: "bad.bak"},
			{Op: opRename, Group: "good", Name: "good", ID: "old-good", Backup: "good.bak"},
			{Op: opCreated, Group: "good", Name: "good", ID: "new-good"},
			{Op: opPartialCommit, Names: []string{"good"}, Token: "tok", Done: []doneContainer{{Name: "good", ID: "new-good"}}},
		} {
			_ = j.add(e)
		}
		j.close()
		// 占住 journal.jsonl.new，迫使 rewriteJournal 失败。
		os.Mkdir(journalPath(r.rbDir)+".new", 0o700)
		if err := r.recoverInterrupted(context.Background()); err == nil {
			t.Fatal("rewriteJournal 失败时 recoverInterrupted 必须返回阻塞错误")
		}
		if leftovers, _ := filepath.Glob(filepath.Join(home, "rollback", "leftover-*")); len(leftovers) != 0 {
			t.Fatalf("改写失败时绝不能挪入 leftover：%v", leftovers)
		}
		// 即使人工或历史版本遗留了混合日志在 leftover-* 中，cleanLeftovers 也绝不能按已提交误删 old-bad。
		fakeLeft := filepath.Join(home, "rollback", "leftover-mixed")
		os.MkdirAll(fakeLeft, 0o700)
		raw, _ := os.ReadFile(journalPath(r.rbDir))
		os.WriteFile(journalPath(fakeLeft), raw, 0o600)
		r.cleanLeftovers(context.Background())
		if deletedBad.Load() {
			t.Fatal("cleanLeftovers 绝不能对含 opPartialCommit 的混合日志执行 cleanupCommitted")
		}
	})
}

// DH-07：Compose 网络快照出错中止；回滚查网出错上报；独立网络 409 后回滚绝不按名误删。
func TestNetworkTransactionSymmetryAndSnapshotErrors(t *testing.T) {
	t.Run("独立网络 409 冲突记 opNetNotCreated 且回滚不删网", func(t *testing.T) {
		fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
			switch req.Method + " " + req.URL.Path {
			case "GET /networks/site":
				http.NotFound(w, req)
			case "POST /networks/create":
				http.Error(w, "conflict", http.StatusConflict)
			case "DELETE /networks/site":
				w.WriteHeader(204)
			default:
				return false
			}
			return true
		})
		m := testMigrate(t, Deps{Docker: fake.Client(), Log: &logging.Logger{}}, Options{})
		m.j = testJournal(t)
		if err := m.ensureNetwork(context.Background(), "site", []byte(`{"Name":"site","Driver":"bridge"}`)); err == nil {
			t.Fatal("409 应返回错误")
		}
		entries, err := readJournal(m.j.dir)
		if err != nil {
			t.Fatal(err)
		}
		_ = m.undo.rollback(context.Background(), entries)
		if slices.Contains(fake.Calls(), "DELETE /networks/site") {
			t.Fatalf("409 冲突后绝不能按名删网：%v", fake.Calls())
		}
	})

	t.Run("Compose 建网前快照失败中止，回滚查网失败上报", func(t *testing.T) {
		ctx := context.Background()
		dir := t.TempDir()
		script := "#!/bin/sh\ncase \" $* \" in\n *\" compose version \"*) echo v2.27.0 ;;\n *\" config --format json \"*) echo '{\"services\":{\"web\":{\"image\":\"busybox\"}}}' ;;\n *\" up --help \"*) echo --pull ;;\n *) exit 1 ;;\nesac\n"
		os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o700)
		t.Setenv("PATH", dir)
		fake := dockertest.New(t, nil) // /networks 返回 500
		tool, err := compose.Detect(ctx, fake.Host())
		if err != nil {
			t.Fatal(err)
		}
		m := testMigrate(t, Deps{Docker: fake.Client(), Log: &logging.Logger{}}, Options{})
		m.tool = tool
		m.j = testJournal(t)
		m.pkg.workdir = dir
		c := &docker.Container{}
		c.Config.Image = "busybox"
		u := &unit{project: &bundle.Project{Name: "site", WorkingDir: dir, ConfigArgs: []string{"compose.yml"}},
			items: []*citem{{m: bundle.Container{Name: "site-web-1", Project: "site", Service: "web"}, c: c}}}
		if err := m.createProject(ctx, u); err == nil {
			t.Fatal("建网前读取网络列表失败应中止")
		}
		entries, _ := readJournal(m.j.dir)
		if slices.ContainsFunc(entries, func(e Entry) bool { return e.Op == opComposeUp }) {
			t.Fatal("网络快照失败后不应写入 opComposeUp")
		}
		issues := m.undo.rollback(ctx, []Entry{{Op: opComposeUp, Name: "site"}})
		if len(issues) == 0 {
			t.Fatal("回滚读取网络列表失败必须报告问题")
		}
	})
}

// R-01 & DH-11：confirmItem 不放过 starting 健康检查、刚重启容器和未暂停容器；弱依赖暂停失败不被吞掉。
func TestConfirmItemAndPauseFailure(t *testing.T) {
	t.Run("健康检查回到 starting 时 confirmItem 重新等待而非放行", func(t *testing.T) {
		var polls atomic.Int32
		fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
			if req.URL.Path == "/containers/hc/json" {
				st := "starting"
				if polls.Add(1) >= 2 {
					st = "healthy"
				}
				fmt.Fprintf(w, `{"Id":"hc","Name":"/hc","Config":{"Healthcheck":{"Test":["CMD","true"]}},"State":{"Status":"running","Running":true,"Health":{"Status":%q}}}`, st)
				return true
			}
			return false
		})
		m := testMigrate(t, Deps{Docker: fake.Client(), Log: &logging.Logger{}}, Options{})
		c := &docker.Container{}
		c.State.Running = true
		it := &citem{m: bundle.Container{Name: "hc"}, newID: "hc", c: c}
		fail, abort := m.confirmItem(context.Background(), it)
		if fail != nil || abort != nil || polls.Load() < 2 {
			t.Fatalf("应重新等到 healthy（polls>=2）：polls=%d fail=%v abort=%v", polls.Load(), fail, abort)
		}
	})

	t.Run("弱依赖暂停失败绝不被吞掉也不放行 confirmItem", func(t *testing.T) {
		fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
			switch req.URL.Path {
			case "/containers/dep/json":
				io.WriteString(w, `{"Id":"dep","Name":"/dep","Config":{"Healthcheck":{"Test":["CMD","true"]}},"State":{"Running":true,"Status":"running","Health":{"Status":"healthy"}}}`)
				return true
			case "/containers/dep/pause":
				http.Error(w, "pause failed", http.StatusInternalServerError)
				return true
			}
			return false
		})
		m := testMigrate(t, Deps{Docker: fake.Client(), Log: &logging.Logger{}}, Options{})
		c := &docker.Container{}
		c.State.Running, c.State.Paused = true, true
		it := &citem{m: bundle.Container{Name: "dep"}, newID: "dep", c: c}
		dep := &unit{key: "c:dep", started: true, label: "dep", items: []*citem{it}}
		user := &unit{key: "c:user", label: "user", deps: []*unitDep{{on: dep, prefer: true}}}
		if err := m.waitBefore(context.Background(), user); err == nil {
			t.Fatal("暂停失败绝不能被弱依赖吞掉")
		}
		if it.ready {
			t.Fatal("暂停失败后 it.ready 必须保持 false")
		}
		if fail, abort := m.confirmItem(context.Background(), it); fail == nil && abort == nil {
			t.Fatal("期望暂停但仍在 running 时 confirmItem 必须报错")
		}
	})

	t.Run("无健康检查容器若中途重启过则 confirmItem 重新确认稳定运行", func(t *testing.T) {
		var polls atomic.Int32
		startedAt := time.Now().UTC().Format(time.RFC3339Nano)
		fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
			if req.URL.Path == "/containers/app/json" {
				polls.Add(1)
				fmt.Fprintf(w, `{"Id":"app","Name":"/app","RestartCount":1,"State":{"Status":"running","Running":true,"StartedAt":%q}}`, startedAt)
				return true
			}
			return false
		})
		m := testMigrate(t, Deps{Docker: fake.Client(), Log: &logging.Logger{}}, Options{})
		m.Test.StartupGrace = 50 * time.Millisecond
		m.Test.HealthWait = time.Second
		c := &docker.Container{}
		c.State.Running = true
		it := &citem{m: bundle.Container{Name: "app"}, newID: "app", c: c, readyRestarts: 0}
		fail, abort := m.confirmItem(context.Background(), it)
		if fail != nil || abort != nil || polls.Load() < 2 {
			t.Fatalf("RestartCount 增长时应进入 waitReady 复核（polls>=2）：polls=%d fail=%v abort=%v", polls.Load(), fail, abort)
		}
	})
}

// DH-12：目标端 restoreState 启动后立刻退出或处于 restarting 循环时绝不能误报恢复成功并提交。
func TestRestoreStateVerifiesSteadyRunning(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		wantOK bool
	}{
		{"stable-running", `{"Id":"s","State":{"Running":true,"Status":"running"}}`, true},
		{"start-then-exit", `{"Id":"s","State":{"Running":false,"Status":"exited","ExitCode":1}}`, false},
		{"restarting-loop", `{"Id":"s","State":{"Running":true,"Status":"restarting","Restarting":true}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
				switch req.URL.Path {
				case "/containers/s/json":
					io.WriteString(w, tc.body)
					return true
				case "/containers/s/start":
					w.WriteHeader(204)
					return true
				}
				return false
			})
			err := restoreState(context.Background(), fake.Client(), "s", "running")
			if (err == nil) != tc.wantOK {
				t.Fatalf("%s：err=%v，wantOK=%v", tc.name, err, tc.wantOK)
			}
		})
	}
}

// R-02 / DH-06 / R-03 / DH-10：普通网络复用绝不绕过隔离检查；Compose 网络检查拦截隔离不一致；
// 已有本地绑定卷软链接同样拒绝；copyAcross 不破坏已有兄弟文件。
func TestNetworkIsolationExistingBindVolumeAndCopyAcross(t *testing.T) {
	t.Run("ReuseNetwork 绝不绕过 Internal 隔离检查", func(t *testing.T) {
		fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
			if req.URL.Path == "/networks/site" {
				io.WriteString(w, `{"Name":"site","Driver":"bridge","Internal":false}`)
				return true
			}
			return false
		})
		m := testMigrate(t, Deps{Docker: fake.Client()}, Options{Yes: true})
		m.chk.d = preflight.Decisions{ReuseNetwork: []string{"site"}}
		raw := []byte(`{"Name":"site","Driver":"bridge","Internal":true}`)
		if err := m.ensureNetwork(context.Background(), "site", raw); err == nil {
			t.Fatal("仅批准普通 ReuseNetwork 时绝不能放行 Internal=true -> false 降级")
		}
		if err := m.checkComposeNetwork(context.Background(), "site", raw); err == nil {
			t.Fatal("Compose 网络目标隔离不一致时必须拦截")
		}
		m.chk.d.AllowIsolation = []string{"site"}
		if err := m.ensureNetwork(context.Background(), "site", raw); err != nil {
			t.Fatalf("明确人工授权 AllowIsolation 后应放行：%v", err)
		}
	})

	t.Run("已有同名 local 绑定卷底层目录为软链接时同样拒绝", func(t *testing.T) {
		dir := t.TempDir()
		realDir := filepath.Join(dir, "real")
		os.MkdirAll(realDir, 0o755)
		linkDev := filepath.Join(dir, "voldev")
		os.Symlink(realDir, linkDev)

		dataDir := t.TempDir()
		os.MkdirAll(filepath.Join(dataDir, "volumes"), 0o700)
		meta, _ := json.Marshal(map[string]any{"Driver": "local", "Options": map[string]string{"type": "none", "o": "bind", "device": linkDev}})
		os.WriteFile(filepath.Join(dataDir, "volumes", "v1.json"), meta, 0o600)

		fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
			if req.URL.Path == "/volumes/v1" {
				fmt.Fprintf(w, `{"Name":"v1","Driver":"local","Options":{"type":"none","o":"bind","device":%q}}`, linkDev)
				return true
			}
			return false
		})
		m := testMigrate(t, Deps{Docker: fake.Client()}, Options{})
		m.j = testJournal(t)
		m.pkg.dataDir = dataDir
		err := m.restoreVolume(context.Background(), bundle.Volume{Name: "v1", Driver: "local", Parts: 1})
		if !errors.Is(err, errLinked) {
			t.Fatalf("已有同名 local 绑定卷的底层软链接必须拒绝：err=%v", err)
		}
	})

	t.Run("copyAcross 保留无关同名后缀兄弟文件", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "src")
		dst := filepath.Join(dir, "cfg.yml")
		sibling := dst + ".dockhop-partial"
		os.WriteFile(src, []byte("original"), 0o600)
		os.WriteFile(sibling, []byte("keep-me"), 0o600)
		if err := copyAcross(src, dst); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(sibling); err != nil || string(b) != "keep-me" {
			t.Fatalf("无关兄弟文件遭到破坏：got=%q err=%v", b, err)
		}
	})
}

// DH-03：64 位十六进制显式命名卷与真正匿名卷区分清楚：
//   - spec.IsExplicitNamedVolume / IsAnonymousMount 依据 Binds/Mounts 精确判断；
//   - transplantAnonymousWith 绝不清空显式 64-hex 卷或迁入前已存在的卷（即便兼容旧迁移包）。
func TestExplicit64HexVolumeNotClearedAsAnonymous(t *testing.T) {
	hex64 := strings.Repeat("a", 64)
	explicit := &docker.Container{
		Mounts: []docker.Mount{{Type: "volume", Name: hex64, Destination: "/data"}},
	}
	explicit.HostConfig.Binds = []string{hex64 + ":/data"}
	if !spec.IsExplicitNamedVolume(explicit, hex64) || spec.IsAnonymousMount(explicit, explicit.Mounts[0]) {
		t.Fatal("Binds 中显式声明的 64 位十六进制卷绝不能判为匿名卷")
	}

	anon := &docker.Container{
		Mounts: []docker.Mount{{Type: "volume", Name: hex64, Destination: "/data"}},
	}
	if spec.IsExplicitNamedVolume(anon, hex64) || !spec.IsAnonymousMount(anon, anon.Mounts[0]) {
		t.Fatal("未显式声明的 64 位十六进制卷应判为匿名卷")
	}

	// 1) 源容器把 64-hex 显式命名卷作为普通数据卷挂载时，transplantAnonymousWith 绝不会按匿名卷清空它。
	srcRaw, _ := json.Marshal(explicit)
	m := testMigrate(t, Deps{Log: &logging.Logger{}}, Options{})
	m.sc = &scope{
		explicitVolumes:    map[string]bool{hex64: true},
		preExistingVolumes: map[string]bool{},
		anonVolumes:        map[string]bundle.Volume{hex64: {Name: hex64}},
	}
	itExplicit := &citem{m: bundle.Container{Name: "app"}, c: explicit, raw: srcRaw}
	if err := m.transplantAnonymousWith(context.Background(), itExplicit, "new-id", explicit); err != nil {
		t.Fatalf("显式 64-hex 命名卷应跳过匿名移植：%v", err)
	}

	// 2) 源容器确为匿名卷，而新容器同目标路径落到迁入前已存在的 64-hex 卷（即便旧迁移包没有 explicit 标记）：
	// 必须中止迁入保护数据，绝不清空该已有卷。
	srcAnon := strings.Repeat("b", 64)
	srcAnonC := &docker.Container{Mounts: []docker.Mount{{Type: "volume", Name: srcAnon, Destination: "/data"}}}
	srcAnonRaw, _ := json.Marshal(srcAnonC)
	m.sc.explicitVolumes = map[string]bool{}
	m.sc.preExistingVolumes = map[string]bool{hex64: true}
	m.sc.anonVolumes = map[string]bundle.Volume{srcAnon: {Name: srcAnon}}
	itAnon := &citem{m: bundle.Container{Name: "app"}, c: srcAnonC, raw: srcAnonRaw}
	if err := m.transplantAnonymousWith(context.Background(), itAnon, "new-id", anon); err == nil || !strings.Contains(err.Error(), "为了保护数据已中止迁入") {
		t.Fatalf("迁入前已存在的 64-hex 卷绝不能被清空：err=%v", err)
	}
}

// DH-14：新建 local 绑定卷时若由本次迁入自动创建了宿主机 device 目录，事务日志记录 Path 并在回滚时删净；
// 若该路径是挂载点则拒绝删除。
func TestNewLocalBindVolumeRollbackRemovesCreatedDeviceDir(t *testing.T) {
	dir := t.TempDir()
	dev := filepath.Join(dir, "new-bind-dev")
	var created atomic.Bool
	var removedVols []string
	fake := dockertest.New(t, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/volumes/vbind":
			if !created.Load() {
				w.WriteHeader(http.StatusNotFound)
			} else {
				io.WriteString(w, `{"Name":"vbind","Driver":"local"}`)
			}
			return true
		case req.Method == http.MethodPost && req.URL.Path == "/volumes/create":
			created.Store(true)
			io.WriteString(w, `{"Name":"vbind","Driver":"local"}`)
			return true
		case req.Method == http.MethodDelete && req.URL.Path == "/volumes/vbind":
			created.Store(false)
			removedVols = append(removedVols, "vbind")
			w.WriteHeader(http.StatusNoContent)
			return true
		}
		return false
	})

	m := testMigrate(t, Deps{Docker: fake.Client(), Log: &logging.Logger{}}, Options{})
	m.j = testJournal(t)
	opts := map[string]string{"type": "none", "o": "bind", "device": dev}
	if err := m.prepareVolume(context.Background(), "vbind", nil, "local", opts, nil, false, dev, false); err != nil {
		t.Fatalf("新建 local 绑定卷准备失败：%v", err)
	}
	if _, err := os.Stat(dev); err != nil {
		t.Fatalf("prepareVolume 应已创建 device 目录：%v", err)
	}
	entries, err := readJournal(m.j.dir)
	if err != nil || len(entries) < 2 || entries[1].Op != opVolume || entries[1].Path != dev {
		t.Fatalf("事务日志应记录新建 local 绑定卷的 device Path：entries=%+v err=%v", entries, err)
	}
	// 模拟已向新建 local 绑定卷写入业务文件，确认回滚能整棵删净非空目录（不止靠 opMkdir 的空目录 Remove）。
	if err := os.WriteFile(filepath.Join(dev, "written.bin"), []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}

	var problems []string
	u := testUndo(t, fake.Client(), nil)
	u.undoVolume(context.Background(), entries[1], entries, map[string]bool{}, func(f string, a ...any) {
		problems = append(problems, fmt.Sprintf(f, a...))
	})
	if len(problems) != 0 || len(removedVols) != 1 {
		t.Fatalf("回滚应成功删除卷和新建的 device 目录：problems=%v removedVols=%v", problems, removedVols)
	}
	if _, err := os.Stat(dev); !os.IsNotExist(err) {
		t.Fatalf("回滚后应清理本次新建的 device 目录：%v", err)
	}
}

// R-04：Docker 不在本机时，哪怕是新建的 local 绑定卷（仍需在宿主机创建目录）也必须被 localWork 拦截。
func TestRemoteDockerRejectsNewLocalBindVolume(t *testing.T) {
	w := preflight.Writes{
		Volumes:       []string{"vbind"},
		VolumeDevices: map[string]string{"vbind": "/srv/new-bind"},
	}
	tg := &preflight.Target{
		Local:   false,
		Volumes: map[string]*docker.Volume{},
		Exists:  func(string) bool { return false },
	}
	what := localWork(w, tg)
	if !slices.Contains(what, "操作绑定宿主机目录的数据卷") {
		t.Fatalf("远端 Docker 上新建 local 绑定卷必须被 localWork 拦截，实际：%v", what)
	}
}

// R-14：镜像文件名只接受单段合法名称，fetchPlan 在下载落盘前直接拒绝含路径穿越的计划。
func TestInvalidImageFileNameRejected(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "../evil", "sub/image-1", `a\b`, "a/b.tar"} {
		if validImageFileName(bad) {
			t.Errorf("非法镜像文件名 %q 应被拒绝", bad)
		}
	}
	if !validImageFileName("image-1") {
		t.Error("合法镜像文件名 image-1 应通过")
	}

	link, err := crypto.NewLink("127.0.0.1", 0)
	if err != nil {
		t.Fatal(err)
	}
	badPlan := &bundle.Plan{
		Version: bundle.PlanVersion,
		Images:  []bundle.ImageFile{{File: "../escape.tar", Refs: []string{"nginx:latest"}}},
	}
	var enc bytes.Buffer
	if err := bundle.EncryptPlan(&enc, link, badPlan); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	planPath := filepath.Join(dir, "plan")
	bundlePath := filepath.Join(dir, "bundle")
	os.WriteFile(planPath, enc.Bytes(), 0o600)
	os.WriteFile(bundlePath, []byte("x"), 0o600)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	link.Port = ln.Addr().(*net.TCPAddr).Port
	srv, err := transfer.NewServer(ln, link, bundlePath, planPath, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve()
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	r := testRun(t, Deps{}, Options{Link: link})
	if _, err := r.fetchPlan(context.Background()); err == nil || !strings.Contains(err.Error(), "镜像文件名不合法") {
		t.Fatalf("fetchPlan 必须拒绝含路径穿越的镜像文件名：%v", err)
	}
}

// DH-15 / DH-22 / R-09：共享外部 .dockhop-work 必须加锁互斥，避免并发迁入误删对方文件；
// cleanPlaintext 清理所有解密后的临时明文目录和临时覆盖文件，保留加密包以支持断点续传。
func TestSharedExternalWorkdirLockAndPlaintextCleanup(t *testing.T) {
	ext := t.TempDir()
	link1, _ := crypto.NewLink("127.0.0.1", 1)
	link2, _ := crypto.NewLink("127.0.0.1", 2)

	r1 := testRun(t, Deps{Home: t.TempDir()}, Options{Link: link1})
	pkg1 := &bundleFiles{}
	if err := r1.prepareWorkdir(&checked{d: preflight.Decisions{Workdir: ext}}, pkg1); err != nil {
		t.Fatalf("r1 准备外部工作目录失败：%v", err)
	}
	os.WriteFile(filepath.Join(pkg1.workdir, "bundle"), []byte("enc-1"), 0o600)

	// r2 复用同一外部工作区时被工作区锁拒绝，且不得删除 r1 正在使用的目录。
	r2 := testRun(t, Deps{Home: t.TempDir()}, Options{Link: link2})
	if err := r2.prepareWorkdir(&checked{d: preflight.Decisions{Workdir: ext}}, &bundleFiles{}); err == nil || !strings.Contains(err.Error(), "正被另一个迁入任务占用") {
		t.Fatalf("并发占用同一外部 .dockhop-work 时必须报错：%v", err)
	}
	if _, err := os.Stat(filepath.Join(pkg1.workdir, "bundle")); err != nil {
		t.Fatalf("r1 正在使用的加密包被破坏：%v", err)
	}

	// 制造遗留明文目录和临时覆盖文件，验证 cleanPlaintext 彻底清理明文但保留加密包。
	for _, rel := range []string{"data/secret.env", "check-123/compose.yml", "stage-456/payload", "dockhop-override-789.yml"} {
		full := filepath.Join(pkg1.workdir, rel)
		os.MkdirAll(filepath.Dir(full), 0o700)
		os.WriteFile(full, []byte("plain"), 0o600)
	}
	if err := cleanPlaintext(pkg1.workdir); err != nil {
		t.Fatalf("cleanPlaintext 失败：%v", err)
	}
	for _, removed := range []string{"data", "check-123", "stage-456", "dockhop-override-789.yml"} {
		if _, err := os.Stat(filepath.Join(pkg1.workdir, removed)); !os.IsNotExist(err) {
			t.Errorf("明文残留 %s 未清理", removed)
		}
	}
	if _, err := os.Stat(filepath.Join(pkg1.workdir, "bundle")); err != nil {
		t.Errorf("加密下载包应保留以便同链接续传：%v", err)
	}

	// 释放 r1 锁并清理后，空外部 .dockhop-work 可被安全移除。
	r1.cleanFiles(pkg1, true)
	if _, err := os.Stat(host.WorkspaceRoot(ext)); !os.IsNotExist(err) {
		t.Fatalf("r1 释放锁并清理后空的 .dockhop-work 应被移除：%v", err)
	}
}
