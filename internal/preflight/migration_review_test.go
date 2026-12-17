package preflight

import (
	"testing"

	"github.com/lx969788249/dockhop/internal/bundle"
	"github.com/lx969788249/dockhop/internal/host"
)

// 单盘模拟，不分配大文件。恢复普通非稀疏文件时，下载包、tar 分段、解开的新目录会同时占用空间。
func TestReviewDiskBudget(t *testing.T) {
	const gib = 1 << 30
	plan := &bundle.Plan{
		Source: testPlan().Source,
		Containers: []bundle.PlanContainer{{
			Name: "web", State: "running", Image: "nginx", Binds: []string{"/opt/site/uploads"},
		}},
		Images: []bundle.ImageFile{{File: "image-1", Bytes: 100 << 20, Size: 200 << 20}},
		Binds:  []bundle.PlanBind{{Path: "/opt/site/uploads", Bytes: 8 * gib}},
		Sizes: bundle.PlanSizes{
			Binds: 8 * gib, Bundle: 2 * gib, Images: 200 << 20, ImageFiles: 100 << 20,
		},
	}
	target := testTarget()
	target.Disk = func(string) (host.Disk, error) {
		return host.Disk{Path: "/", Dev: 1, Free: 14 * gib}, nil
	}
	res := Evaluate(plan, target, &Decisions{}, Options{
		Home: "/root/.dockhop", BaseDir: "/root/.dockhop/work",
	})
	t.Logf("同一块盘剩余 14 GiB，预检预计需要 %.2f GiB，发现的问题 %v", float64(res.NeedBytes)/gib, res.Issues)
	if find(res, "disk_base") == nil && find(res, "disk_bind") == nil {
		t.Error("预检应当报告空间不足，2 GiB 下载包、8 GiB 分段和 8 GiB 临时目录放不下")
	}
}
