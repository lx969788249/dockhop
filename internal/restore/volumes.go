package restore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/lx969788249/dockhop/internal/docker"
	"github.com/lx969788249/dockhop/internal/helper"
	"github.com/lx969788249/dockhop/internal/spec"
)

// 数据卷的读写都通过临时容器和 Docker 接口完成，不需要 alpine 之类的辅助镜像：
//   - 读、写：创建一个不启动的临时容器挂载这个卷，用“容器文件归档”接口读出或写入；
//   - 清空：接口没有删除文件的功能，所以启动一个临时容器，在里面运行 DockHop 自己
//     （程序是静态编译的，任何镜像里都能运行）来删除卷里的文件。

// helperImage 挑一个本机的镜像来建读写数据卷的临时容器（见 anyImage）；一个都没有时为空。
func (r *run) helperImage(ctx context.Context) string {
	list, err := r.Docker.Images(ctx)
	if err != nil {
		return ""
	}
	return anyImage(list)
}

// newVolumeIO 准备读写数据卷：挑一个本机的镜像建临时容器；Docker 在本机时，再复制好清空数据卷用的
// DockHop 程序。复制失败时返回错误，程序路径为空，照样能读写（见 volumeIO）。
func (r *run) newVolumeIO(ctx context.Context) (*volumeIO, error) {
	v := &volumeIO{dc: r.Docker, lock: lockPath(r.Home)}
	if r.Log != nil {
		v.localBlock = r.Log.LocalBlock
	}
	var err error
	if r.Docker.Local() {
		v.helperBin, err = prepareHelper(r.Home)
	}
	v.image = r.helperImage(ctx)
	return v, err
}

// volumes 是这次迁入读写数据卷用的 volumeIO：第一次用到时准备（见 prepare），撤销时也用它。
func (r *migrate) volumes(ctx context.Context) *volumeIO {
	if r.vio == nil {
		vio, err := r.newVolumeIO(ctx)
		if err != nil {
			r.Screen.Warn("准备清空数据卷用的程序失败：%v", err)
		}
		r.vio, r.undo.vio = vio, vio
	}
	return r.vio
}

// anyImage 从本机的镜像里挑一个：临时容器只用来挂上数据卷、放进 DockHop 程序，哪个镜像都行。
// 优先用名字，其次用“名字@摘要”（按 ID 创建时 containerd 存储会给多平台镜像选错平台），
// 都没有时用 ID；一个镜像都没有时为空。
func anyImage(list []docker.Image) string {
	for _, im := range list {
		for _, tag := range im.RepoTags {
			if tag != "<none>:<none>" {
				return tag
			}
		}
	}
	for _, im := range list {
		for _, d := range im.RepoDigests {
			if !strings.HasPrefix(d, "<none>@") {
				return d
			}
		}
	}
	if len(list) > 0 {
		return list[0].ID
	}
	return ""
}

type volumeIO struct {
	dc         *docker.Client
	image      string // 用来创建临时容器的镜像（任何本地镜像都行）
	helperBin  string // 宿主机上 DockHop 程序的路径，清空卷时挂进临时容器
	lock       string // 这个任务拿着的锁，标在临时容器上（见 helper.Label）
	localBlock func(header, text string)
	n          atomic.Int32
}

// helperHostConfig 是启动辅助容器挂载 dockhop-helper 时共用的 HostConfig：断网、只读挂载程序，
// 并关闭 SELinux 标签限制（label=disable），否则 Rocky/Alma/RHEL/Fedora 开启 SELinux enforcing 时
// 容器没有权限执行 ~/.dockhop/bin/dockhop-helper。
func helperHostConfig(helperBin string) map[string]any {
	return map[string]any{
		"NetworkMode": "none",
		"Binds":       []string{helperBin + ":/dockhop-helper:ro"},
		"SecurityOpt": []string{"label=disable"},
	}
}

func (v *volumeIO) create(ctx context.Context, volume string, entrypoint []string, readOnly bool) (string, error) {
	hc := map[string]any{"NetworkMode": "none"}
	if v.helperBin != "" && len(entrypoint) > 0 && entrypoint[0] == "/dockhop-helper" {
		hc = helperHostConfig(v.helperBin)
	}
	hc["Mounts"] = []map[string]any{{"Type": "volume", "Source": volume, "Target": "/dockhop-data", "ReadOnly": readOnly}}
	spec := map[string]any{
		"Image":      v.image,
		"Entrypoint": entrypoint,
		"User":       "0:0",
		"WorkingDir": "/",
		"Labels":     helper.Labels(v.lock),
		"HostConfig": hc,
	}
	name := fmt.Sprintf("dockhop-helper-%s-%d", runID, v.n.Add(1))
	return v.dc.CreateContainer(ctx, name, spec)
}

func (v *volumeIO) remove(ctx context.Context, id string) {
	_ = v.dc.RemoveContainerAndVolumes(context.WithoutCancel(ctx), id)
}

// read 读出卷里的全部内容（tar，路径以 dockhop-data/ 开头）。
func (v *volumeIO) read(ctx context.Context, volume string) (io.ReadCloser, error) {
	id, err := v.create(ctx, volume, []string{"/dockhop-helper-never-started"}, true)
	if err != nil {
		return nil, err
	}
	rc, err := v.dc.GetArchive(ctx, id, "/dockhop-data")
	if err != nil {
		v.remove(ctx, id)
		return nil, err
	}
	return &closer{ReadCloser: rc, after: func() { v.remove(ctx, id) }}, nil
}

type closer struct {
	io.ReadCloser
	after func()
}

func (c *closer) Close() error {
	err := c.ReadCloser.Close()
	c.after()
	return err
}

// write 把 tar（路径以 dockhop-data/ 开头）写进卷里，保留属主和权限。
func (v *volumeIO) write(ctx context.Context, volume string, r io.Reader) error {
	id, err := v.create(ctx, volume, []string{"/dockhop-helper-never-started"}, false)
	if err != nil {
		return err
	}
	defer v.remove(ctx, id)
	return v.dc.PutArchive(ctx, id, "/", r)
}

// clear 删除卷里的全部内容。
func (v *volumeIO) clear(ctx context.Context, volume string) error {
	if v.helperBin == "" {
		return errors.New("没法清空已有的数据卷：Docker 不在这台服务器上")
	}
	id, err := v.create(ctx, volume, []string{"/dockhop-helper", "__clear", "/dockhop-data"}, false)
	if err != nil {
		return err
	}
	defer v.remove(ctx, id)
	if err := v.dc.StartContainer(ctx, id); err != nil {
		return fmt.Errorf("启动清空数据卷的临时容器失败：%v", err)
	}
	code, err := v.dc.WaitContainer(ctx, id)
	if err != nil {
		return err
	}
	if code != 0 {
		if logs := strings.TrimSpace(v.dc.ContainerLogs(ctx, id, 10)); logs != "" && v.localBlock != nil {
			v.localBlock("清空数据卷 "+volume+" 临时容器输出：", logs)
		}
		return fmt.Errorf("清空数据卷失败（退出码 %d，详情见本地日志）", code)
	}
	return nil
}

// replace 把卷的内容换成 r：先清空，再写入。
func (v *volumeIO) replace(ctx context.Context, volume string, r io.Reader) error {
	if err := v.clear(ctx, volume); err != nil {
		return err
	}
	return v.write(ctx, volume, r)
}

// mustClear 表示写进卷之前要不要先清空：已有的卷要清空，匿名卷也要（新容器创建时 Docker 新建的
// 匿名卷里可能有镜像带的文件，见 transplantAnonymous）。清空要把本机的 DockHop 程序放进临时容器
// （见 clear），Docker 不在本机时做不到（见 localWork）。
func mustClear(volume string, existed bool) bool { return existed || spec.IsAnonymousVolume(volume) }

// helperPath 是复制给临时容器挂载的 DockHop 程序（见 prepareHelper）。
func helperPath(home string) string { return filepath.Join(home, "bin", "dockhop-helper") }

// prepareHelper 把 DockHop 程序复制到自己的目录里，供临时容器挂载：通过一行命令
// 运行时，程序在 /tmp 下，有的系统 /tmp 不允许执行程序。迁入结束时删掉（removeHelper）。
func prepareHelper(home string) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	dst := helperPath(home)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	_ = os.Chmod(filepath.Dir(dst), 0o755) // 已有旧的 0700 目录时放开遍历权限，兼容 userns-remap
	in, err := os.Open(self)
	if err != nil {
		return "", err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return dst, nil
}

// removeHelper 删掉复制出来的程序：它只在迁入过程中给临时容器用（临时容器要先删掉），
// 下次需要时再复制。
func removeHelper(home string) {
	_ = os.Remove(helperPath(home))
}
