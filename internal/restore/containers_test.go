package restore

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/docker/dockertest"
	"github.com/lx969788249/dockhop/internal/ui"
)

// 同一个 Compose 服务的副本只能用同一个镜像：镜像里只删每个副本都删过的文件，只有部分副本删过
// 的明确提示会重新出现；新增和修改的文件各写各的，不放进镜像。
func TestServiceImageKeepsReplicasApart(t *testing.T) {
	rep := func(name string, deleted ...string) *citem {
		c := &docker.Container{}
		c.Config.Image = "app:1"
		return &citem{m: bundle.Container{Name: name, Changes: &bundle.Changes{Deleted: deleted}}, c: c}
	}
	a, b := rep("stack-web-1", "/etc/a", "/etc/common"), rep("stack-web-2", "/etc/common", "/etc/b")
	var out bytes.Buffer
	r := testMigrate(t, Deps{Screen: ui.New(&out, false, nil)}, Options{})
	r.vio = &volumeIO{}
	img, err := r.serviceImage(context.Background(), "stack", "web", []*citem{a, b})
	if err != nil {
		t.Fatal(err)
	}
	// 这里没有能删除文件的程序（Docker 不在本机）：照原镜像，并且说明。
	if img != "app:1" || a.img != img || b.img != img {
		t.Errorf("镜像：%q（%q、%q）", img, a.img, b.img)
	}
	for _, w := range []string{"容器 stack-web-1 里删除过的 1 个文件在新服务器上会重新出现", "容器 stack-web-2 里删除过的 1 个文件"} {
		if !strings.Contains(out.String(), w) {
			t.Errorf("应提示「%s」：\n%s", w, out.String())
		}
	}
	if got := intersect([]string{"/a", "/b", "/c"}, []string{"/c", "/a"}); strings.Join(got, ",") != "/a,/c" {
		t.Errorf("每个副本都删过的：%v", got)
	}
}

// 副本按编号排好，才能和新服务器上的容器一一对应（编号可能不连续）。
func TestReplicasOrder(t *testing.T) {
	mk := func(name, svc, num string) *citem {
		c := &docker.Container{}
		c.Config.Labels = map[string]string{"com.docker.compose.container-number": num}
		return &citem{m: bundle.Container{Name: name, Service: svc}, c: c}
	}
	items := []*citem{mk("p-web-3", "web", "3"), mk("p-db-1", "db", "1"), mk("p-web-1", "web", "1"), mk("p-web-10", "web", "10")}
	var got []string
	for _, it := range replicas(items, "web") {
		got = append(got, it.m.Name)
	}
	if strings.Join(got, ",") != "p-web-1,p-web-3,p-web-10" {
		t.Errorf("副本顺序：%v", got)
	}
}

// 挂载宿主机上的 dockhop-helper 启动临时容器（清空卷、删除容器里的文件）时，必须带上
// SecurityOpt: ["label=disable"]，避免 Rocky/Alma/RHEL/Fedora 开启 SELinux enforcing 时
// 报 permission denied；存放辅助程序的 bin 目录也应允许遍历（0755）。
func TestHelperDisablesSELinuxLabel(t *testing.T) {
	var seen [][]string
	fake := dockertest.New(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/containers/create":
			var body struct {
				HostConfig struct {
					SecurityOpt []string `json:"SecurityOpt"`
				} `json:"HostConfig"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			seen = append(seen, body.HostConfig.SecurityOpt)
			io.WriteString(w, `{"Id":"helper-1"}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
			w.WriteHeader(204)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/wait"):
			io.WriteString(w, `{"StatusCode":0}`)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/containers/"):
			w.WriteHeader(204)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/images/") && strings.HasSuffix(r.URL.Path, "/json"):
			io.WriteString(w, `{"Id":"sha256:base","Config":{"Entrypoint":["/bin/sh"],"Cmd":[]}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/commit":
			io.WriteString(w, `{"Id":"sha256:committed"}`)
		default:
			return false
		}
		return true
	})
	home := t.TempDir()
	bin, err := prepareHelper(home)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Dir(bin))
	if err != nil || st.Mode().Perm()&0o111 != 0o111 {
		t.Errorf("helper 目录应允许其他 UID 遍历：%v %v", st, err)
	}

	vio := &volumeIO{dc: fake.Client(), image: "alpine", helperBin: bin}
	if err := vio.clear(context.Background(), "v1"); err != nil {
		t.Fatal(err)
	}
	j, err := openJournal(filepath.Join(home, "rollback"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()
	var out bytes.Buffer
	r := testMigrate(t, Deps{Docker: fake.Client(), Screen: ui.New(&out, false, nil), Home: home}, Options{})
	r.j = j
	r.vio = vio
	if _, err := r.imageWithout(context.Background(), "alpine", []string{"/tmp/gone"}, "app"); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 {
		t.Fatalf("应创建 2 个辅助容器，实际 %d", len(seen))
	}
	for i, opts := range seen {
		if !slices.Contains(opts, "label=disable") {
			t.Errorf("第 %d 个辅助容器缺少 SecurityOpt label=disable：%v", i+1, opts)
		}
	}
}
