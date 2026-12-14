package ui

import (
	"errors"
	"path/filepath"

	"github.com/Rehtt/ard-view/internal/profiles"
	"github.com/Rehtt/ard-view/ui/locales"
	"github.com/egoist/mygo"
)

// ErrNoPassword 表示 Store 里没有这台设备保存的密码。
var ErrNoPassword error = noPasswordError{}

// noPasswordError 的文字在调用 Error 时按当前语言取，不在包初始化时固定。
type noPasswordError struct{}

func (noPasswordError) Error() string { return locales.NoSavedPassword() }

// Store 是设备列表、偏好和密码的存储。
// 除 Load 外，调用方都不在主线程调用这些方法（它们可能阻塞，如解锁凭据管理器）。
// Load 在 App 构建时同步调用一次：配置文件很小，读一次可以接受。
type Store interface {
	Load() (profiles.Data, error)
	Save(profiles.Data) error
	Password(id string) (string, error) // 没有时返回 ErrNoPassword
	SetPassword(id, password string) error
	DeletePassword(id string) error
}

// fileStore 把设备列表存在用户数据目录的 profiles.json，密码存在系统凭据存储。
type fileStore struct {
	path   string // 取不到用户数据目录时为空
	pathEr error
}

func newFileStore() *fileStore {
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return &fileStore{pathEr: err}
	}
	return &fileStore{path: filepath.Join(dir, "profiles.json")}
}

// secretKey 是设备密码在凭据存储里的键。
func secretKey(id string) string { return "profile:" + id }

// Load 在取不到数据目录时返回空数据，设备列表这次运行只存在于内存里。
func (f *fileStore) Load() (profiles.Data, error) {
	if f.pathEr != nil {
		return profiles.Data{Version: 1, Settings: profiles.DefaultSettings()}, nil
	}
	return profiles.Load(f.path)
}

func (f *fileStore) Save(d profiles.Data) error {
	if f.pathEr != nil {
		return f.pathEr
	}
	return profiles.Save(f.path, d)
}

func (f *fileStore) Password(id string) (string, error) {
	b, err := mygo.Secrets.Get(secretKey(id))
	if errors.Is(err, mygo.ErrSecretNotFound) {
		return "", ErrNoPassword
	}
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (f *fileStore) SetPassword(id, password string) error {
	return mygo.Secrets.Set(secretKey(id), []byte(password))
}

func (f *fileStore) DeletePassword(id string) error {
	return mygo.Secrets.Delete(secretKey(id))
}
