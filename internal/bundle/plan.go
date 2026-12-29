package bundle

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/lx969788249/dockhop/internal/crypto"
)

// PlanVersion 是迁移计划的格式版本。3：加上 Compose 项目的目录和项目目录外的文件，容器挂载的目录按它在
// 迁移包里是哪一个记（挂载的路径在它里面、或者是指向它的软链接时也算上）。迁入前检查和迁入都按迁移计划
// 算要写到新服务器上的哪些地方，版本不一样的不能用（见 DecryptPlan）。
const PlanVersion = 3

// ErrPlanOlder 表示迁移计划是旧版本的 DockHop 生成的，缺迁入要用的内容：要在旧服务器上用新版本重新迁出。
var ErrPlanOlder = errors.New("迁移计划是旧版本的 DockHop 生成的")

// ErrPlanNewer 表示迁移计划是更新版本的 DockHop 生成的：要用新版本迁入。
var ErrPlanNewer = errors.New("迁移计划是更新版本的 DockHop 生成的")

// Plan 是迁移计划：新服务器在下载迁移包之前，先拿它检查自己能不能迁入。
// 内容只有“迁移需要什么”，没有任何业务数据；同样用链接里的密钥加密。
type Plan struct {
	Version    int             `json:"version"`
	Source     Source          `json:"source"`
	Sizes      PlanSizes       `json:"sizes"`
	Containers []PlanContainer `json:"containers"`
	Projects   []PlanProject   `json:"projects,omitempty"`
	Volumes    []PlanVolume    `json:"volumes,omitempty"`
	Binds      []PlanBind      `json:"binds,omitempty"`
	Networks   []PlanNetwork   `json:"networks,omitempty"`
	Images     []ImageFile     `json:"images,omitempty"` // 单独提供的镜像文件：新服务器下载之前决定每个镜像从哪里来
	// BundleSHA256 是迁移包文件的 SHA-256（v1.1.6 起），新服务器下载后据此确认。
	BundleSHA256 string `json:"bundle_sha256,omitempty"`
}

// PlanSizes 是各部分解开后的大小（字节），新服务器据此检查磁盘空间。
type PlanSizes struct {
	Bundle     int64 `json:"bundle"`                // 迁移包文件
	ImageFiles int64 `json:"image_files,omitempty"` // 单独提供的镜像文件合计
	Images     int64 `json:"images"`
	Volumes    int64 `json:"volumes"`
	Binds      int64 `json:"binds"`
	Projects   int64 `json:"projects,omitempty"` // Compose 项目目录和它引用的项目目录外的文件（v1.1.6 起）
	Changes    int64 `json:"changes,omitempty"`  // 容器里没挂载出来的改动（v1.1.6 起）
}

// PlanContainer 是预检需要的容器信息。
type PlanContainer struct {
	Name         string        `json:"name"`
	Project      string        `json:"project,omitempty"`
	State        string        `json:"state"`
	Image        string        `json:"image"`
	DigestPinned bool          `json:"digest_pinned,omitempty"`
	NetworkMode  string        `json:"network_mode"`
	Runtime      string        `json:"runtime,omitempty"`
	GPU          bool          `json:"gpu,omitempty"`
	Devices      []string      `json:"devices,omitempty"`
	Memory       int64         `json:"memory,omitempty"`
	Ports        []PlanPort    `json:"ports,omitempty"`
	Networks     []PlanNetAddr `json:"networks,omitempty"`
	Volumes      []string      `json:"volumes,omitempty"`
	Binds        []string      `json:"binds,omitempty"`
}

// PlanPort 是一个端口映射。
type PlanPort struct {
	HostIP        string `json:"host_ip,omitempty"`
	HostPort      string `json:"host_port"`
	ContainerPort string `json:"container_port"`
	Proto         string `json:"proto"`
}

// PlanNetAddr 是容器在一个网络里的固定 IP（没有固定时为空）。
type PlanNetAddr struct {
	Name string `json:"name"`
	IP   string `json:"ip,omitempty"`
}

// PlanProject 是一个 Compose 项目。
type PlanProject struct {
	Name       string   `json:"name"`
	Services   []string `json:"services"`
	WorkingDir string   `json:"working_dir"`       // 项目目录，迁入时把项目文件放回这里
	Outside    []string `json:"outside,omitempty"` // 项目目录以外被引用的文件，迁入时放回原来的路径
}

// PlanVolume 是一个数据卷。
type PlanVolume struct {
	Name     string            `json:"name"`
	Driver   string            `json:"driver"`
	Opts     map[string]string `json:"opts,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
	Bytes    int64             `json:"bytes"`
	Explicit bool              `json:"explicit,omitempty"` // 卷名虽形如 64 位十六进制，但属于显式命名卷（非匿名卷）
}

// PlanBind 是一个宿主机目录或文件。
type PlanBind struct {
	Path  string   `json:"path"`
	Link  string   `json:"link,omitempty"`
	Links []string `json:"links,omitempty"` // 全部软链接（1.0.5 起）
	Bytes int64    `json:"bytes"`
}

// AllLinks 返回全部软链接；老版本的迁移计划只有 Link。
func (b PlanBind) AllLinks() []string {
	if len(b.Links) > 0 {
		return b.Links
	}
	if b.Link != "" {
		return []string{b.Link}
	}
	return nil
}

// PlanNetwork 是一个自定义网络。
type PlanNetwork struct {
	Name     string   `json:"name"`
	Driver   string   `json:"driver"`
	Internal bool     `json:"internal,omitempty"` // 是否禁止外部访问（Docker network internal）
	Subnets  []string `json:"subnets,omitempty"`
	Compose  bool     `json:"compose,omitempty"` // 由 Compose 创建，迁入时交给 Compose
	Project  string   `json:"project,omitempty"` // 所属的 Compose 项目名（未迁移该项目时由 DockHop 自己建网）
}

// EncryptPlan 把迁移计划加密后写到 w。
func EncryptPlan(w io.Writer, link crypto.Link, p *Plan) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	ew, err := link.Encrypt(w)
	if err != nil {
		return err
	}
	if _, err := ew.Write(b); err != nil {
		return err
	}
	return ew.Close()
}

// DecryptPlan 解密并读出迁移计划。版本和这个程序的不一样时返回 ErrPlanOlder 或 ErrPlanNewer。
func DecryptPlan(r io.Reader, link crypto.Link) (*Plan, error) {
	dr, err := link.Decrypt(r)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, io.LimitReader(dr, 64<<20)); err != nil {
		return nil, err
	}
	var p Plan
	if err := json.Unmarshal(buf.Bytes(), &p); err != nil {
		return nil, err
	}
	switch {
	case p.Version < PlanVersion:
		return nil, ErrPlanOlder
	case p.Version > PlanVersion:
		return nil, ErrPlanNewer
	}
	return &p, nil
}
