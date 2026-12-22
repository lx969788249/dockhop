package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lx969788249/dockhop/internal/compose"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/docker/dockertest"
	"github.com/lx969788249/dockhop/internal/host"
	"github.com/lx969788249/dockhop/internal/ui"
)

// stoppedDocker 是容器最初停着、被启动后变为运行中的假 Docker；返回的函数列出启动过哪些容器。
func stoppedDocker(t *testing.T) (*docker.Client, func() []string) {
	t.Helper()
	running := false
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/json"):
			if running {
				io.WriteString(w, `{"Id":"abc","Name":"/web","State":{"Status":"running","Running":true}}`)
			} else {
				io.WriteString(w, `{"Id":"abc","Name":"/web","State":{"Status":"exited","Running":false}}`)
			}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
			running = true
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
		return true
	})
	return fake.Client(), func() []string {
		var started []string
		for _, c := range fake.Calls() {
			if strings.HasSuffix(c, "/start") {
				started = append(started, c)
			}
		}
		return started
	}
}

// 上次迁出被强制结束后，记录里的进程号被别的进程占用了（例如服务器重启后），
// 也要恢复停下的容器；只有那次迁出真的还在运行（拿着锁）时才跳过。
func TestRecoverInterruptedUsesLock(t *testing.T) {
	home := t.TempDir()
	write := func() {
		if err := writeStopped(home, "", []StoppedContainer{{Name: "web", ID: "abc", State: "running"}}); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	screen := ui.New(&out, false, nil)
	prompt := ui.NewPrompter(nil, &out)

	// 那次迁出还在运行：拿着锁。不能动它停下的容器。
	write()
	dc, started := stoppedDocker(t)
	lock, err := host.TryLock(lockPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if err := RecoverInterrupted(context.Background(), dc, home, screen, prompt); err != nil {
		t.Fatal(err)
	}
	lock.Unlock()
	if len(started()) != 0 {
		t.Fatalf("迁出还在运行时不应启动容器：%v", started())
	}
	if _, err := os.Stat(statePath(home)); err != nil {
		t.Fatal("迁出还在运行时不应删除停机记录")
	}

	// 那次迁出已经结束，记录里的进程号现在是一个正在运行的别的进程（这里用父进程）。
	b, _ := os.ReadFile(statePath(home))
	b = bytes.Replace(b, []byte(`"pid": `+strconv.Itoa(os.Getpid())), []byte(`"pid": `+strconv.Itoa(os.Getppid())), 1)
	if !bytes.Contains(b, []byte(`"pid": `+strconv.Itoa(os.Getppid()))) {
		t.Fatalf("没改成父进程的进程号：%s", b)
	}
	os.WriteFile(statePath(home), b, 0o600)
	if err := RecoverInterrupted(context.Background(), dc, home, screen, prompt); err != nil {
		t.Fatal(err)
	}
	if len(started()) != 1 {
		t.Fatalf("应恢复停下的容器：%v\n%s", started(), out.String())
	}
	if _, err := os.Stat(statePath(home)); !os.IsNotExist(err) {
		t.Error("恢复后应删除停机记录")
	}
}

// Docker 临时出错、读不到停下的容器时，不能当作容器已经删掉、把停机记录删了。
func TestRecoverInterruptedKeepsRecordOnDockerError(t *testing.T) {
	home := t.TempDir()
	if err := writeStopped(home, "", []StoppedContainer{{Name: "web", ID: "abc", State: "running"}}); err != nil {
		t.Fatal(err)
	}
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		http.Error(w, `{"message":"模拟的 Docker 内部错误"}`, http.StatusInternalServerError)
		return true
	})
	dc := fake.Client()
	var out bytes.Buffer
	err := RecoverInterrupted(context.Background(), dc, home, ui.New(&out, false, nil), ui.NewPrompter(nil, &out))
	var de *docker.Error
	if !errors.As(err, &de) || de.Status != http.StatusInternalServerError {
		t.Fatalf("应报出 Docker 的错误：%v", err)
	}
	if _, err := os.Stat(statePath(home)); err != nil {
		t.Fatal("停机记录应保留")
	}
}

// 恢复上次停下的容器时按 Ctrl+C：照样全部恢复，不能让剩下的一直停着。
func TestRecoverInterruptedFinishesWhenCancelled(t *testing.T) {
	home := t.TempDir()
	if err := writeStopped(home, "", []StoppedContainer{{Name: "db", ID: "db", State: "running"}, {Name: "web", ID: "web", State: "running"}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	running := map[string]bool{}
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		id := strings.Split(strings.TrimPrefix(r.URL.Path, "/containers/"), "/")[0]
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/json"):
			w.Write([]byte(`{"Id":"` + id + `","Name":"/` + id + `","State":{"Running":` + strconv.FormatBool(running[id]) + `}}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
			cancel() // 启动第一个容器时用户按了 Ctrl+C
			running[id] = true
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
		return true
	})
	dc := fake.Client()
	var out bytes.Buffer
	if err := RecoverInterrupted(ctx, dc, home, ui.New(&out, false, nil), ui.NewPrompter(nil, &out)); err != nil {
		t.Fatalf("应全部恢复：%v\n%s", err, out.String())
	}
	if !running["db"] || !running["web"] {
		t.Fatalf("两个容器都要启动：%v", running)
	}
	if _, err := os.Stat(statePath(home)); !os.IsNotExist(err) {
		t.Fatal("全部恢复后停机记录应删除")
	}
}

// 中断恢复按记录里原来的状态判断：原来暂停、现在却在运行的（停机打包时恢复运行之后、或者恢复时
// 启动之后被强制结束）要再暂停；已经是原来状态的不动。恢复不了时保留记录，下次接着恢复。
func TestRecoverInterruptedStates(t *testing.T) {
	cases := []struct {
		name, recorded, now string
		pauseOK             bool
		want                string // 收到的操作
		keepRecord          bool
	}{
		{"原来运行、现在停着", "running", "exited", true, "start", false},
		{"原来运行、现在在运行", "running", "running", true, "", false},
		{"原来暂停、现在停着", "paused", "exited", true, "start pause", false},
		{"原来暂停、现在在运行", "paused", "running", true, "pause", false},
		{"原来暂停、现在暂停", "paused", "paused", true, "", false},
		{"原来暂停、现在在运行、暂停失败", "paused", "running", false, "pause", true},
	}
	states := map[string]string{
		"exited":  `"Status":"exited","Running":false`,
		"running": `"Status":"running","Running":true`,
		"paused":  `"Status":"paused","Running":true,"Paused":true`,
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			if err := writeStopped(home, "", []StoppedContainer{{Name: "web", ID: "abc", State: c.recorded}}); err != nil {
				t.Fatal(err)
			}
			now := c.now
			var calls []string
			fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
				switch {
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/json"):
					w.Write([]byte(`{"Id":"abc","Name":"/web","State":{` + states[now] + `}}`))
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
					calls, now = append(calls, "start"), "running"
					w.WriteHeader(http.StatusNoContent)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pause"):
					calls = append(calls, "pause")
					if !c.pauseOK {
						http.Error(w, `{"message":"模拟暂停失败"}`, http.StatusInternalServerError)
						return true
					}
					now = "paused"
					w.WriteHeader(http.StatusNoContent)
				default:
					http.NotFound(w, r)
				}
				return true
			})
			dc := fake.Client()
			var out bytes.Buffer
			err := RecoverInterrupted(context.Background(), dc, home, ui.New(&out, false, nil), ui.NewPrompter(nil, &out))
			if got := strings.Join(calls, " "); got != c.want {
				t.Errorf("操作：%q，应该：%q", got, c.want)
			}
			_, statErr := os.Stat(statePath(home))
			if kept := statErr == nil; kept != c.keepRecord || (err != nil) != c.keepRecord {
				t.Errorf("记录保留：%v，应该：%v（错误：%v）", kept, c.keepRecord, err)
			}
		})
	}
}

// 停机记录读不懂时（例如更早的版本写到一半断了电）不能删掉：上次停下的容器可能还停着，删了
// 就没人管了。保留记录，说明怎么处理。
func TestRecoverInterruptedKeepsBrokenRecord(t *testing.T) {
	home := t.TempDir()
	os.MkdirAll(filepath.Dir(statePath(home)), 0o700)
	os.WriteFile(statePath(home), []byte(`{"pid": 12, "containers": [{"na`), 0o600)
	dc, started := stoppedDocker(t)
	var out bytes.Buffer
	err := RecoverInterrupted(context.Background(), dc, home, ui.New(&out, false, nil), ui.NewPrompter(nil, &out))
	var se *json.SyntaxError
	if !errors.As(err, &se) {
		t.Fatalf("记录读不懂时应停下：%v", err)
	}
	if _, serr := os.Stat(statePath(home)); serr != nil {
		t.Error("读不懂的停机记录应保留")
	}
	if len(started()) != 0 {
		t.Errorf("不应启动任何容器：%v", started())
	}
}

// Docker 接受 /start 后容器若立刻退出、反复重启、闪退或查询持续报错，restoreStates 都不能误报“已恢复”。
func TestRestoreStatesDetectsImmediateExit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		states []string // start 后各次 inspect 返回（空串表示 503 错误）
		wantOK bool
	}{
		{"立刻退出", []string{`{"Id":"abc","Name":"/web","State":{"Status":"exited","Running":false,"ExitCode":1}}`}, false},
		{"查询持续 503", []string{"", "", ""}, false},
		{"反复重启", []string{
			`{"Id":"abc","Name":"/web","State":{"Status":"restarting","Running":true}}`,
			`{"Id":"abc","Name":"/web","State":{"Status":"restarting","Running":true}}`,
			`{"Id":"abc","Name":"/web","State":{"Status":"exited","Running":false,"ExitCode":1}}`,
		}, false},
		{"短暂 running 后闪退", []string{
			`{"Id":"abc","Name":"/web","State":{"Status":"running","Running":true}}`,
			`{"Id":"abc","Name":"/web","State":{"Status":"exited","Running":false,"ExitCode":1}}`,
		}, false},
		{"持续稳定运行", []string{
			`{"Id":"abc","Name":"/web","State":{"Status":"running","Running":true}}`,
			`{"Id":"abc","Name":"/web","State":{"Status":"running","Running":true}}`,
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := false
			idx := 0
			fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
				switch {
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/json"):
					if !started {
						io.WriteString(w, `{"Id":"abc","Name":"/web","State":{"Status":"exited","Running":false}}`)
						return true
					}
					resp := tc.states[min(idx, len(tc.states)-1)]
					idx++
					if resp == "" {
						http.Error(w, `{"message":"unavailable"}`, http.StatusServiceUnavailable)
						return true
					}
					io.WriteString(w, resp)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
					started = true
					w.WriteHeader(http.StatusNoContent)
				default:
					return false
				}
				return true
			})
			var out bytes.Buffer
			failed := restoreStates(context.Background(), fake.Client(), []StoppedContainer{{Name: "web", ID: "abc", State: "running"}}, ui.New(&out, false, nil))
			if tc.wantOK && len(failed) != 0 {
				t.Fatalf("稳定运行的容器不应判失败：%v", failed)
			}
			if !tc.wantOK && (len(failed) != 1 || failed[0] != "web") {
				t.Fatalf("异常容器应判为恢复失败，实际：%v", failed)
			}
		})
	}
}

// 切到另一台 Docker 引擎时，不能因为另一台引擎对源容器返回 404 就删掉停机记录；
// 且容器处于 restarting（Running=true）时，cleanup 二次调用 restoreStates 也不能误判恢复并销账。
func TestRecoverInterruptedEngineIDAndRestartingSecondPass(t *testing.T) {
	home := t.TempDir()
	if err := writeStopped(home, "ENGINE-SRC", []StoppedContainer{{Name: "web", ID: "abc", State: "running"}}); err != nil {
		t.Fatal(err)
	}
	other := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/info" {
			io.WriteString(w, `{"ID":"ENGINE-OTHER"}`)
			return true
		}
		http.NotFound(w, r)
		return true
	})
	var out bytes.Buffer
	err := RecoverInterrupted(context.Background(), other.Client(), home, ui.New(&out, false, nil), ui.NewPrompter(nil, &out))
	if err == nil || !strings.Contains(err.Error(), "另一台 Docker 引擎") {
		t.Fatalf("切换引擎时必须拒绝并保留停机记录：%v", err)
	}
	if _, serr := os.Stat(statePath(home)); serr != nil {
		t.Fatal("切错引擎时绝不能删除停机记录")
	}

	// 容器一直处于 restarting（Running=true）：即使已经不再调用 /start（模拟 cleanup 二次调 restoreStates），也必须判定失败。
	restarting := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/containers/abc/json" {
			io.WriteString(w, `{"Id":"abc","Name":"/web","State":{"Status":"restarting","Running":true}}`)
			return true
		}
		http.NotFound(w, r)
		return true
	})
	failed := restoreStates(context.Background(), restarting.Client(), []StoppedContainer{{Name: "web", ID: "abc", State: "running"}}, ui.New(&out, false, nil))
	if len(failed) != 1 || failed[0] != "web" {
		t.Fatalf("restarting（Running=true）在二次恢复时也必须判失败，实际：%v", failed)
	}
}

// 一个容器的 /start 响应头卡住时：
//  1. 单次控制调用受 ControlTimeout 约束，绝不无限挂死；
//  2. 同批次独立的另一个服务并发立即恢复；
//  3. 若卡住的启动其实已在 Docker 后台生效，超时后按原 ID 复查能确认其已恢复；仍未启动则记失败留记录。
func TestRestoreStatesStalledContainerDoesNotBlockIndependent(t *testing.T) {
	for _, tc := range []struct {
		name           string
		slowActuallyUp bool
		wantFailed     string
	}{
		{"超时但实际未启动", false, "slow"},
		{"超时但后台已启动", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			fastUp := false
			slowUp := false
			release := make(chan struct{})
			defer close(release)

			fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
				switch r.URL.Path {
				case "/containers/id-slow/start":
					if tc.slowActuallyUp {
						mu.Lock()
						slowUp = true
						mu.Unlock()
					}
					select {
					case <-r.Context().Done():
					case <-release:
					}
					return true
				case "/containers/id-fast/start":
					mu.Lock()
					fastUp = true
					mu.Unlock()
					w.WriteHeader(http.StatusNoContent)
				case "/containers/id-slow/json":
					mu.Lock()
					up := slowUp
					mu.Unlock()
					if up {
						io.WriteString(w, `{"Id":"id-slow","Name":"/slow","State":{"Status":"running","Running":true}}`)
					} else {
						io.WriteString(w, `{"Id":"id-slow","Name":"/slow","State":{"Status":"exited","Running":false}}`)
					}
				case "/containers/id-fast/json":
					mu.Lock()
					up := fastUp
					mu.Unlock()
					if up {
						io.WriteString(w, `{"Id":"id-fast","Name":"/fast","State":{"Status":"running","Running":true}}`)
					} else {
						io.WriteString(w, `{"Id":"id-fast","Name":"/fast","State":{"Status":"exited","Running":false}}`)
					}
				default:
					http.NotFound(w, r)
				}
				return true
			})
			dc, err := docker.New(context.Background(), docker.WithHost(fake.Host()), docker.WithControlTimeout(150*time.Millisecond))
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			start := time.Now()
			failed := restoreStates(context.Background(), dc, []StoppedContainer{
				{Name: "slow", ID: "id-slow", State: "running", Wave: 1},
				{Name: "fast", ID: "id-fast", State: "running", Wave: 1},
			}, ui.New(&out, false, nil))
			if time.Since(start) > 3*time.Second {
				t.Fatalf("应受 ControlTimeout 约束快速结束，实际耗时 %v", time.Since(start))
			}
			mu.Lock()
			if !fastUp {
				mu.Unlock()
				t.Fatal("独立的 fast 容器必须已恢复运行")
			}
			mu.Unlock()
			if strings.Join(failed, ",") != tc.wantFailed {
				t.Fatalf("failed=%v，期望=%q", failed, tc.wantFailed)
			}
		})
	}
}

// 源机停机与恢复遵守 Compose depends_on（含 condition: service_healthy）：
// stopWaves 先停 worker 再停 db；恢复时先启 db、等 db 从 starting 变为 healthy 后再启 worker。
func TestStopWavesAndRestoreWaitHealth(t *testing.T) {
	dbC := &docker.Container{ID: "id-db", Name: "/app-db-1"}
	dbC.Config.Labels = map[string]string{labelProject: "app", labelService: "db"}
	dbC.State.Running = true
	workerC := &docker.Container{ID: "id-worker", Name: "/app-worker-1"}
	workerC.Config.Labels = map[string]string{labelProject: "app", labelService: "worker"}
	workerC.State.Running = true

	all := []*item{{c: workerC}, {c: dbC}}
	proj := &projectInfo{
		u: &unit{project: "app", items: all},
		services: map[string]compose.Service{
			"db":     {Image: "postgres:16"},
			"worker": {Image: "worker:1", DependsOn: map[string]any{"db": map[string]any{"condition": "service_healthy"}}},
		},
	}
	waves := stopWaves(&inventory{byName: indexByName(all), byID: indexByID(all)}, all, proj)
	if len(waves) != 2 || waves[0][0].name() != "app-worker-1" || waves[1][0].name() != "app-db-1" {
		t.Fatalf("stopWaves 应先停 worker（波次 0）再停 db（波次 1）：%+v", waves)
	}
	hdeps := healthyDeps([]*projectInfo{proj})
	if strings.Join(hdeps["id-worker"], ",") != "id-db" {
		t.Fatalf("worker 应等待 db 健康：%v", hdeps)
	}

	var mu sync.Mutex
	var dbRunning, dbHealthy, workerRunning bool
	var dbChecks int
	var startOrder []string
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/containers/id-db/start":
			dbRunning = true
			startOrder = append(startOrder, "db")
			w.WriteHeader(http.StatusNoContent)
		case "/containers/id-worker/start":
			startOrder = append(startOrder, "worker")
			if dbHealthy {
				workerRunning = true
			}
			w.WriteHeader(http.StatusNoContent)
		case "/containers/id-db/json":
			if !dbRunning {
				io.WriteString(w, `{"Id":"id-db","Name":"/app-db-1","State":{"Status":"exited","Running":false}}`)
				return true
			}
			dbChecks++
			status := "starting"
			if dbChecks >= 4 {
				dbHealthy = true
				status = "healthy"
			}
			io.WriteString(w, `{"Id":"id-db","Name":"/app-db-1","State":{"Status":"running","Running":true,"Health":{"Status":"`+status+`"}}}`)
		case "/containers/id-worker/json":
			if workerRunning {
				io.WriteString(w, `{"Id":"id-worker","Name":"/app-worker-1","State":{"Status":"running","Running":true}}`)
			} else {
				io.WriteString(w, `{"Id":"id-worker","Name":"/app-worker-1","State":{"Status":"exited","Running":false,"ExitCode":1}}`)
			}
		default:
			http.NotFound(w, r)
		}
		return true
	})
	var out bytes.Buffer
	failed := restoreStates(context.Background(), fake.Client(), []StoppedContainer{
		{Name: "app-worker-1", ID: "id-worker", State: "running", Wave: 1, WaitHealth: []string{"id-db"}},
		{Name: "app-db-1", ID: "id-db", State: "running", Wave: 2},
	}, ui.New(&out, false, nil))
	if len(failed) != 0 {
		t.Fatalf("等 db 健康后再启 worker 应全部一次恢复，失败：%v", failed)
	}
	if strings.Join(startOrder, ",") != "db,worker" {
		t.Fatalf("启动顺序应为 db,worker，实际：%v", startOrder)
	}
}

// 源机原本就处于 restarting（反复重启）的容器：停机记录必须保留 "restarting" 形态而非抹成 "running"；
// 恢复运行后回到 restarting（或稳定 running）视为已恢复并清理停机记录；若彻底退出（exited）或查不到状态仍判失败。
// 另外 resumeSources 失败时应更新 r.restored、清空 r.stopped（避免 cleanup 二次重复启动），并保留 out-stopped.json。
func TestRestartingSourceContainerPreservesStateAndRestores(t *testing.T) {
	// 1. stopSources 记录原始状态，resumeSources 恢复 restarting 容器成功并清理记录。
	started := false
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/containers/flaky-id/stop":
			w.WriteHeader(http.StatusNoContent)
		case "/containers/flaky-id/start":
			started = true
			w.WriteHeader(http.StatusNoContent)
		case "/containers/flaky-id/json":
			if !started {
				io.WriteString(w, `{"Id":"flaky-id","Name":"/flaky","State":{"Status":"exited","Running":false}}`)
			} else {
				io.WriteString(w, `{"Id":"flaky-id","Name":"/flaky","State":{"Status":"restarting","Running":true}}`)
			}
		default:
			http.NotFound(w, r)
		}
		return true
	})
	flaky := &docker.Container{ID: "flaky-id", Name: "/flaky"}
	flaky.State.Status = "restarting"
	flaky.State.Running = true
	r := testRun(t, Deps{Docker: fake.Client()}, Options{})
	if _, err := r.stopSources(context.Background(), &collected{sel: &selection{items: []*item{{c: flaky}}}}); err != nil {
		t.Fatalf("stopSources 不应失败：%v", err)
	}
	if len(r.stopped) != 1 || r.stopped[0].State != "restarting" {
		t.Fatalf("应记录原始状态 restarting，实际：%+v", r.stopped)
	}
	if err := r.resumeSources(context.Background(), time.Now()); err != nil {
		t.Fatalf("原本就是 restarting 的容器恢复后回到 restarting 不应判失败：%v", err)
	}
	if r.restored != 1 || len(r.stopped) != 0 {
		t.Fatalf("恢复后计数与状态不对：restored=%d stopped=%d", r.restored, len(r.stopped))
	}
	if _, err := os.Stat(statePath(r.Home)); !os.IsNotExist(err) {
		t.Fatalf("恢复成功后应删除停机记录：%v", err)
	}

	// 2. 原本 restarting 的容器若启动后彻底退出或查询持续 503，仍必须判恢复失败。
	for _, tc := range []struct {
		name string
		resp string
	}{
		{"启动后彻底退出", `{"Id":"flaky-id","Name":"/flaky","State":{"Status":"exited","Running":false,"ExitCode":1}}`},
		{"查询持续 503", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := false
			f := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
				switch r.URL.Path {
				case "/containers/flaky-id/start":
					up = true
					w.WriteHeader(http.StatusNoContent)
				case "/containers/flaky-id/json":
					if !up {
						io.WriteString(w, `{"Id":"flaky-id","Name":"/flaky","State":{"Status":"exited","Running":false}}`)
						return true
					}
					if tc.resp == "" {
						http.Error(w, `{"message":"unavailable"}`, http.StatusServiceUnavailable)
						return true
					}
					io.WriteString(w, tc.resp)
				default:
					http.NotFound(w, r)
				}
				return true
			})
			var out bytes.Buffer
			if failed := restoreStates(context.Background(), f.Client(), []StoppedContainer{{Name: "flaky", ID: "flaky-id", State: "restarting"}}, ui.New(&out, false, nil)); len(failed) != 1 {
				t.Fatalf("%s 应判失败，实际：%v", tc.name, failed)
			}
		})
	}

	// 3. RecoverInterrupted 认出原为 restarting 且当前已是 restarting 的容器已恢复，清理停机记录。
	home := t.TempDir()
	if err := writeStopped(home, "", []StoppedContainer{{Name: "flaky", ID: "flaky-id", State: "restarting"}}); err != nil {
		t.Fatal(err)
	}
	recFake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/containers/flaky-id/json" {
			io.WriteString(w, `{"Id":"flaky-id","Name":"/flaky","State":{"Status":"restarting","Running":true}}`)
			return true
		}
		http.NotFound(w, r)
		return true
	})
	var recOut bytes.Buffer
	if err := RecoverInterrupted(context.Background(), recFake.Client(), home, ui.New(&recOut, false, nil), ui.NewPrompter(nil, &recOut)); err != nil {
		t.Fatalf("RecoverInterrupted 不应失败：%v", err)
	}
	if _, err := os.Stat(statePath(home)); !os.IsNotExist(err) {
		t.Fatalf("原本 restarting 且当前已 restarting 应清理停机记录：%v", err)
	}

	// 4. resumeSources 失败时应记下已恢复数并清空 r.stopped（cleanup 不重复启动），且保留停机记录。
	startCalls := 0
	failFake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/containers/web-id/start":
			startCalls++
			w.WriteHeader(http.StatusNoContent)
		case "/containers/web-id/json":
			io.WriteString(w, `{"Id":"web-id","Name":"/web","State":{"Status":"exited","Running":false,"ExitCode":1}}`)
		default:
			http.NotFound(w, r)
		}
		return true
	})
	rFail := testRun(t, Deps{Docker: failFake.Client()}, Options{})
	list := []StoppedContainer{{Name: "web", ID: "web-id", State: "running"}}
	if err := writeStopped(rFail.Home, "", list); err != nil {
		t.Fatal(err)
	}
	rFail.stopped, rFail.toRestore = list, 1
	if err := rFail.resumeSources(context.Background(), time.Now()); err == nil {
		t.Fatal("恢复失败时 resumeSources 必须报错")
	}
	rFail.cleanup()
	if startCalls != 1 {
		t.Fatalf("cleanup 不应重复尝试启动已失败的源容器，实际 /start 调用 %d 次", startCalls)
	}
	if rFail.restored != 0 {
		t.Fatalf("rFail.restored = %d，应为 0", rFail.restored)
	}
	if _, err := os.Stat(statePath(rFail.Home)); err != nil {
		t.Fatalf("恢复失败时必须保留停机记录供下次补救：%v", err)
	}
}
