package host

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const (
	// WorkdirName 是 DockHop 在用户指定目录或 Docker 同盘父目录下创建的专用工作区子目录名。
	WorkdirName = ".dockhop-work"

	// WorkdirLockName 是外部工作区（.dockhop-work）的互斥锁文件，避免不同 DOCKHOP_HOME 共用同一外部目录时互相清理在用文件。
	WorkdirLockName = ".dockhop-work.lock"

	workdirMarker = ".dockhop-owner"
	workdirMagic  = "dockhop-workdir-v1\n"
)

// WorkspaceRoot 把用户或自动选盘给出的目录规范成 DockHop 专用工作区目录（<dir>/.dockhop-work）。
// 路径本身已经以 .dockhop-work 结尾时直接返回，避免重复套用。
func WorkspaceRoot(dir string) string {
	clean := filepath.Clean(dir)
	if filepath.Base(clean) == WorkdirName {
		return clean
	}
	return filepath.Join(clean, WorkdirName)
}

// IsOwnedWorkdir 确认 ws 本身不是软链接、是一个真实目录，且内含 DockHop 写入的归属标记文件。
func IsOwnedWorkdir(ws string) bool {
	return IsOwnedDir(ws)
}

// IsOwnedDir 确认 dir 本身不是软链接、是一个真实目录，且内含 DockHop 写入的归属标记文件。
func IsOwnedDir(dir string) bool {
	st, err := os.Lstat(dir)
	if err != nil || st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return false
	}
	marker := filepath.Join(dir, workdirMarker)
	mst, err := os.Lstat(marker)
	if err != nil || !mst.Mode().IsRegular() {
		return false
	}
	data, err := os.ReadFile(marker)
	return err == nil && bytes.Equal(data, []byte(workdirMagic))
}

// MarkOwnedDir 创建（或复用）DockHop 专用子目录并写入归属标记文件，供后续清理确认归属，绝不误删用户自有目录。
func MarkOwnedDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if IsOwnedDir(dir) {
		return nil
	}
	marker := filepath.Join(dir, workdirMarker)
	f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if IsOwnedDir(dir) {
			return nil
		}
		return err
	}
	_, werr := f.WriteString(workdirMagic)
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(marker)
		return werr
	}
	if cerr != nil {
		_ = os.Remove(marker)
		return cerr
	}
	return nil
}

// CheckOwnedWorkdir 检查 ws 是否可以安全作为 DockHop 专用工作区：
// 不存在、或已存在且确认为 DockHop 创建并拥有标记时返回 nil；
// 遇到软链接、非目录，或无法确认归属的已有目录时返回错误，绝不改动原内容。
func CheckOwnedWorkdir(ws string) error {
	clean := filepath.Clean(ws)
	if clean == "/" || clean == "." {
		return errors.New("不能使用根目录作为工作区")
	}
	if parent := filepath.Dir(clean); parent != clean {
		if pst, err := os.Stat(parent); err == nil && !pst.IsDir() {
			return fmt.Errorf("%s 不是目录，请换一个目录", parent)
		}
	}
	st, err := os.Lstat(clean)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("检查工作目录 %s 失败：%w", clean, err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return fmt.Errorf("%s 已存在且不是 DockHop 工作目录，已保留原内容，请换一个目录", clean)
	}
	if !IsOwnedWorkdir(clean) {
		return fmt.Errorf("%s 已存在且无法确认属于 DockHop，已保留原内容，请换一个目录", clean)
	}
	return nil
}

// PrepareOwnedWorkdir 在 dir 对应的专用工作区目录不存在时创建并写入归属标记；
// 若已存在，仅在确认归属后复用，否则返回错误且保留原内容。
func PrepareOwnedWorkdir(dir string) (string, error) {
	ws := WorkspaceRoot(dir)
	if err := CheckOwnedWorkdir(ws); err != nil {
		return "", err
	}
	if IsOwnedWorkdir(ws) {
		return ws, nil
	}
	if err := os.MkdirAll(ws, 0o700); err != nil {
		return "", err
	}
	marker := filepath.Join(ws, workdirMarker)
	f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if IsOwnedWorkdir(ws) {
			return ws, nil
		}
		return "", err
	}
	_, werr := f.WriteString(workdirMagic)
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(marker)
		return "", werr
	}
	if cerr != nil {
		_ = os.Remove(marker)
		return "", cerr
	}
	return ws, nil
}

// RemoveOwnedWorkdirIfEmpty 仅当 ws 确认属于 DockHop 且内部除归属标记与锁文件外已无其他文件时，
// 删除内部标记和 ws 本身；绝不触碰上级目录，也绝不删除非空或非归属目录。
func RemoveOwnedWorkdirIfEmpty(ws string) {
	if !IsOwnedWorkdir(ws) {
		return
	}
	entries, err := os.ReadDir(ws)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Name() != workdirMarker && e.Name() != WorkdirLockName {
			return
		}
	}
	_ = os.Remove(filepath.Join(ws, WorkdirLockName))
	_ = os.Remove(filepath.Join(ws, workdirMarker))
	_ = os.Remove(ws)
}
