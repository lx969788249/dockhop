package restore

import (
	"os"
	"path/filepath"
	"testing"
)

// 在测试临时目录中模拟手动选择已有目录。不能仅凭 in- 前缀认定某个目录属于旧任务。
func TestReviewCustomDownloadRoot(t *testing.T) {
	base := t.TempDir()
	for _, name := range []string{"in-progress", "photos"} {
		if err := os.Mkdir(filepath.Join(base, name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, name, "note.txt"), []byte("other project"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	r := testRun(t, Deps{}, Options{})
	r.opts.Link.Token = "testtransfer"
	chk := &checked{}
	chk.d.Workdir = base
	if err := r.prepareWorkdir(chk, &bundleFiles{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"in-progress", "photos"} {
		_, err := os.Stat(filepath.Join(base, name, "note.txt"))
		t.Logf("准备工作目录后，%s/note.txt 是否存在 %v", name, err == nil)
		if err != nil {
			t.Errorf("无关文件 %s/note.txt 应当保留，实际结果 %v", name, err)
		}
	}
}
