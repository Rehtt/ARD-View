package ui

import (
	"context"
	"fmt"
	"image"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/rehtt/ard/internal/frames"
	"github.com/rehtt/ard/internal/remote"
	"github.com/rehtt/ard/internal/session"
)

// Remote 是一个已建立的远程会话，ui 只通过它读更新和关闭。
type Remote interface {
	ReadUpdate() (session.Update, error)
	Framebuffer() *image.RGBA
	ServerInit() session.ServerInit
	Close() error
}

// Dialer 建立连接并完成认证。ctx 取消时应尽快返回。
type Dialer func(ctx context.Context, host string, port int, user, password string) (Remote, error)

func dialReal(ctx context.Context, host string, port int, user, password string) (Remote, error) {
	c, err := remote.Dial(ctx, host, port, user, password)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Home 是应用的根视图，使用真实的网络连接。
func Home() { App(dialReal)() }

// activeSession 是一次已建立的会话，只在主线程上访问。
type activeSession struct {
	remote Remote
	bitmap *ui.Bitmap
	info   *ui.Signal[string] // 顶栏文字：名字和分辨率
	name   string
	closed bool
}

func (a *activeSession) close() {
	if !a.closed {
		a.closed = true
		_ = a.remote.Close()
	}
}

// App 返回使用 dial 建立连接的根视图。
func App(dial Dialer) func() {
	return func() {
		c := ui.Current()
		host := ui.NewSignal("")
		port := ui.NewSignal("5900")
		user := ui.NewSignal("")
		password := ui.NewSignal("")
		errText := ui.NewSignal("")
		connecting := ui.NewSignal(false)
		current := ui.NewSignal[*activeSession](nil)

		dialCtx, cancelDial := context.WithCancel(context.Background())
		viewGone := false
		ui.OnCleanup(func() {
			viewGone = true
			cancelDial()
			if a := current.Peek(); a != nil {
				a.close()
			}
		})

		start := func(r Remote) {
			a := &activeSession{
				remote: r,
				bitmap: ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1))),
			}
			init := r.ServerInit()
			a.name = init.Name
			a.info = ui.NewSignal(fmt.Sprintf("%s %d×%d", a.name, init.Width, init.Height))
			ex := frames.NewExchange()
			take := func() {
				if a.closed {
					return
				}
				if f := ex.Take(); f != nil {
					a.bitmap.Update(f)
					a.info.Set(fmt.Sprintf("%s %d×%d", a.name, f.Rect.Dx(), f.Rect.Dy()))
				}
			}
			go func() {
				for {
					u, err := r.ReadUpdate()
					if err != nil {
						c.Post(func() {
							if a.closed {
								return
							}
							a.close()
							current.Set(nil)
							errText.Set("连接已断开：" + err.Error())
						})
						return
					}
					if len(u.Rects) > 0 || u.Resized {
						if ex.Publish(r.Framebuffer()) {
							c.Post(take)
						}
					}
				}
			}()
			current.Set(a)
		}

		connect := func() {
			if connecting.Peek() {
				return
			}
			h := strings.TrimSpace(host.Peek())
			u := strings.TrimSpace(user.Peek())
			p, perr := strconv.Atoi(strings.TrimSpace(port.Peek()))
			switch {
			case h == "":
				errText.Set("连接失败：主机不能为空")
				return
			case perr != nil || p < 1 || p > 65535:
				errText.Set("连接失败：端口必须是 1 到 65535 的整数")
				return
			case u == "":
				errText.Set("连接失败：用户名不能为空")
				return
			}
			pw := password.Peek()
			errText.Set("")
			connecting.Set(true)
			go func() {
				r, err := dial(dialCtx, h, p, u, pw)
				c.Post(func() {
					if viewGone {
						if err == nil {
							_ = r.Close()
						}
						return
					}
					connecting.Set(false)
					if err != nil {
						errText.Set("连接失败：" + err.Error())
						return
					}
					start(r)
				})
			}()
		}

		disconnect := func() {
			if a := current.Peek(); a != nil {
				a.close()
				current.Set(nil)
				errText.Set("")
			}
		}

		ui.Show(func() bool { return current.Get() != nil }, func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				ui.Row().Style(s.Gap(8), s.Padding(s.Pad(6, 8))).Children(func() {
					ui.Text(func() string {
						if a := current.Get(); a != nil {
							return a.info.Get()
						}
						return ""
					})
					ui.Spacer()
					ui.Button("断开").OnClick(disconnect)
				})
				ui.Dynamic(func() {
					a := current.Peek()
					if a == nil {
						return
					}
					ui.Image(a.bitmap).Fit(ui.Contain).Style(s.Width(s.Fill), s.Height(s.Fill))
				})
			})
		}, func() {
			ui.Column().Style(s.Gap(8), s.Padding(16)).Children(func() {
				ui.TextInput(host).Placeholder("主机").Label("主机")
				ui.TextInput(port).Placeholder("端口").Label("端口")
				ui.TextInput(user).Placeholder("用户名").Label("用户名")
				ui.TextInput(password).Password(true).Placeholder("密码").Label("密码")
				ui.Button(func() string {
					if connecting.Get() {
						return "连接中…"
					}
					return "连接"
				}).Disabled(connecting.Get).OnClick(connect)
				ui.Show(func() bool { return errText.Get() != "" }, func() {
					ui.Text(errText).Style(s.TextColor(s.Palette.Danger))
				})
			})
		})
	}
}
