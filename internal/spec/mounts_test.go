package spec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lx969788249/dockhop/internal/compose"
	"github.com/lx969788249/dockhop/internal/docker"
)

func TestCompareMountsUnifiedRules(t *testing.T) {
	anon := strings.Repeat("a", 64)
	root := t.TempDir()
	realDir := filepath.Join(root, "real-cfg")
	linkDir := filepath.Join(root, "link-cfg")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}

	c := &docker.Container{
		Mounts: []docker.Mount{
			{Type: "volume", Name: "vol_a", Source: "/var/lib/docker/volumes/vol_a/_data/tenant-a", Destination: "/data", RW: true},
			{Type: "volume", Name: anon, Destination: "/var/lib/postgresql/data", RW: true},
			{Type: "bind", Source: realDir, Destination: "/etc/app", RW: false, Mode: "ro"},
		},
	}
	actual := ContainerMounts(c)
	imgVols := map[string]struct{}{"/var/lib/postgresql/data": {}}

	// 1. 一致挂载（软链接等价、subpath 一致、Dockerfile 匿名卷省略）应返回空差异。
	sameWant := ComposeMounts([]compose.VolumeMount{
		{
			Type: "volume", Source: "vol_a", Volume: "vol_a", Target: "/data",
			VolumeOpt: &struct {
				Subpath string `json:"subpath"`
			}{Subpath: "tenant-a"},
		},
		{Type: "bind", Source: linkDir, Target: "/etc/app", ReadOnly: true},
	}, "", "")
	if diffs := CompareMounts(actual, sameWant, MountCompareOpts{IgnoreMissingAnon: true, ImageVolumes: imgVols}); len(diffs) != 0 {
		t.Fatalf("一致挂载不应有差异：%+v", diffs)
	}

	// 2. 同时存在“换卷（changed）”和“删挂载（removed）”时，changed 应排在最前且两者都被报出。
	changedAndRemoved := ComposeMounts([]compose.VolumeMount{
		{Type: "volume", Source: "vol_b", Volume: "vol_b", Target: "/data"},
	}, "", "")
	diffs := CompareMounts(actual, changedAndRemoved, MountCompareOpts{IgnoreMissingAnon: true, ImageVolumes: imgVols})
	if len(diffs) != 2 || diffs[0].Kind != "changed" || diffs[0].Target != "/data" || !strings.Contains(diffs[0].Detail, "vol_b") {
		t.Fatalf("应优先报出 /data 换卷并同时检测出 /etc/app 被移除：%+v", diffs)
	}
	if diffs[1].Kind != "removed" || diffs[1].Target != "/etc/app" {
		t.Fatalf("第二条差异应为移除 /etc/app：%+v", diffs)
	}

	// 3. 非 Dockerfile 声明的匿名卷被从 YAML 删除时，传入非 nil ImageVolumes 必须检出；SkipRemoved 时跳过。
	nonImgDiffs := CompareMounts(actual, sameWant, MountCompareOpts{IgnoreMissingAnon: true, ImageVolumes: map[string]struct{}{}})
	if len(nonImgDiffs) != 1 || nonImgDiffs[0].Target != "/var/lib/postgresql/data" || nonImgDiffs[0].Kind != "removed" {
		t.Fatalf("非镜像声明匿名卷被移除必须检出：%+v", nonImgDiffs)
	}
	if skipDiffs := CompareMounts(actual, changedAndRemoved, MountCompareOpts{SkipRemoved: true}); len(skipDiffs) != 1 || skipDiffs[0].Kind != "changed" {
		t.Fatalf("SkipRemoved 时只应保留 changed/added 差异：%+v", skipDiffs)
	}

	// 4. stageDir → workDir 相对路径映射与 ExactRW 比较。
	stage := filepath.Join(root, "stage")
	mapped := ComposeMounts([]compose.VolumeMount{
		{Type: "bind", Source: filepath.Join(stage, "conf"), Target: "/conf"},
	}, "/srv/demo", stage)
	if got := mapped["/conf"].Source; got != "/srv/demo/conf" {
		t.Fatalf("stageDir 映射错误：%q", got)
	}
	rwDiff := CompareMounts(
		map[string]MountSpec{"/data": {Type: "volume", Target: "/data", Volume: "v", RW: true}},
		map[string]MountSpec{"/data": {Type: "volume", Target: "/data", Volume: "v", RW: false}},
		MountCompareOpts{ExactRW: true},
	)
	if len(rwDiff) != 1 || !strings.Contains(rwDiff[0].Detail, "读写模式") {
		t.Fatalf("ExactRW 必须检出读写模式差异：%+v", rwDiff)
	}
}
