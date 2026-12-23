// Package profiles 负责保存的设备列表和全局偏好的读写。
// 本包不处理密码，配置文件里不会出现密码。
package profiles

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const (
	currentVersion = 1
	defaultPort    = 5900
	maxFileSize    = 4 << 20
)

// Profile 是一台保存的 Mac。
type Profile struct {
	ID           string `json:"id"`   // 随机生成，16 字节 crypto/rand 的十六进制
	Name         string `json:"name"` // 显示名，可为空（界面用 Host 代替）
	Host         string `json:"host"`
	Port         int    `json:"port"` // 0 表示默认 5900
	User         string `json:"user"`
	SavePassword bool   `json:"savePassword"` // 密码是否存进了凭据管理器；本包不存密码
	Adaptive     bool   `json:"adaptive"`     // 画质：Adaptive
	// HighPerformance 画质：高性能（UDP 媒体流）；与 Adaptive 互斥，同时为真时界面按高性能处理。
	HighPerformance bool `json:"highPerformance"`
	// HEVC 仅在高性能画质时生效；默认 false，使用 H.264。
	HEVC bool `json:"hevc"`
	// VirtualDisplay 画质：Adaptive + 虚拟显示器（标准 RFB 画面，可改远端分辨率）；只在 Adaptive 为真且不是高性能时生效。
	VirtualDisplay bool `json:"virtualDisplay"`
	Scale          int  `json:"scale"` // 缩放选项下标：0 100%，1 75%，2 50%，3 适应窗口
	// HPResolution 高性能会话和虚拟显示器会话的分辨率选项下标：0 跟随窗口，其余见 ui 的选项表；上限由 ui 校验，本包只拒绝负数。
	HPResolution int    `json:"hpResolution"`
	ViewMode     int    `json:"viewMode,omitempty"`   // 0 普通窗口，1 窗口化全屏，2 全屏
	WindowSize   string `json:"windowSize,omitempty"` // remember 记住大小和位置（默认），fixed 固定大小，maximized 最大化
	WindowWidth  int    `json:"windowWidth,omitempty"`
	WindowHeight int    `json:"windowHeight,omitempty"`
	// NoShotCover 为真时设备卡片不用会话截图作封面，也不把截图存到磁盘；默认 false，使用截图。
	NoShotCover bool      `json:"noShotCover,omitempty"`
	LastUsed    time.Time `json:"lastUsed,omitzero"`
}

const (
	CloseActionAsk  = ""
	CloseActionTray = "tray"
	CloseActionQuit = "quit"
)

// Settings 是全局偏好。
type Settings struct {
	ShowFPS       bool `json:"showFps"`
	ShowLatency   bool `json:"showLatency"`
	ShowSpeed     bool `json:"showSpeed"`
	ShowDuration  bool `json:"showDuration"`
	ShowMemory    bool `json:"showMemory"`
	SystemKeys    bool `json:"systemKeys"`
	ShowDebug     bool `json:"showDebug"` // 高性能会话显示诊断行，默认隐藏
	ReverseScroll bool `json:"reverseScroll"`
	// ClipboardToMac / ClipboardFromMac 分别控制本机→Mac、Mac→本机方向的剪贴板同步。
	ClipboardToMac   bool `json:"clipboardToMac"`
	ClipboardFromMac bool `json:"clipboardFromMac"`
	// CtrlAsCommand 为 true 表示键位预设"Ctrl→⌘"，false 表示"Mac 键位"。
	CtrlAsCommand bool   `json:"ctrlAsCommand"`
	CloseAction   string `json:"closeAction,omitempty"`
}

// DefaultSettings 返回默认偏好：五项统计都显示，剪贴板两个方向都同步，
// 系统键、滚轮反向、Ctrl→⌘ 都关闭（键位预设为"Mac 键位"）。
func DefaultSettings() Settings {
	return Settings{ShowFPS: true, ShowLatency: true, ShowSpeed: true, ShowDuration: true, ShowMemory: true,
		ClipboardToMac: true, ClipboardFromMac: true}
}

// Data 是配置文件的全部内容。
type Data struct {
	Version  int       `json:"version"` // 当前为 1
	Profiles []Profile `json:"profiles"`
	Settings Settings  `json:"settings"`
}

// NewID 生成一个新的设备 ID。
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand 失败属于系统级故障
	}
	return hex.EncodeToString(b[:])
}

// EffectivePort 返回 Port，为 0 时返回 5900。
func (p Profile) EffectivePort() int {
	if p.Port == 0 {
		return defaultPort
	}
	return p.Port
}

// Address 返回 "host" 或 "host:port"（端口不是 0 也不是 5900 时带上），IPv6 地址加方括号。
func (p Profile) Address() string {
	if p.Port == 0 || p.Port == defaultPort {
		if ip := net.ParseIP(p.Host); ip != nil && ip.To4() == nil {
			return "[" + p.Host + "]"
		}
		return p.Host
	}
	return net.JoinHostPort(p.Host, strconv.Itoa(p.Port))
}

// Title 返回 Name，为空时返回 Address()。
func (p Profile) Title() string {
	if p.Name != "" {
		return p.Name
	}
	return p.Address()
}

// Load 读取 path。文件不存在时返回空列表和 DefaultSettings，不是错误。
// 内容损坏（JSON 解析失败、Version 不认识）时返回错误，调用方决定怎么办，本包不覆盖坏文件。
func Load(path string) (Data, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Data{Version: currentVersion, Settings: DefaultSettings()}, nil
	}
	if err != nil {
		return Data{}, err
	}
	defer func() { _ = f.Close() }()

	raw, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return Data{}, err
	}
	if len(raw) > maxFileSize {
		return Data{}, fmt.Errorf("profiles: %s 超过 %d 字节上限", path, maxFileSize)
	}

	// 缺省字段取默认偏好，文件里写了的再覆盖。
	d := Data{Settings: DefaultSettings()}
	if err := json.Unmarshal(raw, &d); err != nil {
		return Data{}, fmt.Errorf("profiles: 解析 %s: %w", path, err)
	}
	if d.Version != currentVersion {
		return Data{}, fmt.Errorf("profiles: 不支持的版本 %d", d.Version)
	}
	d.Profiles = normalize(d.Profiles)
	return d, nil
}

// normalize 丢弃无效条目并修正越界字段。
func normalize(in []Profile) []Profile {
	out := make([]Profile, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, p := range in {
		if p.Host == "" || p.ID == "" || seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		if p.Port < 1 || p.Port > 65535 {
			p.Port = 0
		}
		if p.Scale < 0 || p.Scale > 3 {
			p.Scale = 0
		}
		if p.HPResolution < 0 {
			p.HPResolution = 0
		}
		out = append(out, p)
	}
	return out
}

// Save 原子地写入 path：写同目录下的临时文件，fsync，再 rename 覆盖；目录不存在时创建（0700）。
// 文件权限 0600。
func Save(path string, d Data) error {
	d.Version = currentVersion
	if d.Profiles == nil {
		d.Profiles = []Profile{}
	}
	raw, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp") // 创建时权限即为 0600
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	ok = true
	return nil
}
