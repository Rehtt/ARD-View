package main

import (
	"fmt"
	"image"
	"io"
	"strings"

	"github.com/Rehtt/ard-view/internal/session"
)

type diagnostics struct {
	out        io.Writer
	heartbeats int
	lastCursor *image.Point
}

func miscStatusName(command uint16) string {
	names := [...]string{
		1: "Mac 用户结束会话", 2: "Mac 剪贴板变化", 3: "Mac 需要承诺的剪贴板数据",
		4: "心跳", 5: "显示器休眠", 6: "显示器唤醒",
		9: "允许控制", 10: "只允许观察", 11: "指针隐藏", 12: "指针显示",
		13: "忙碌光标通知 1", 14: "忙碌光标通知 2", 17: "用户会话变化",
	}
	if int(command) < len(names) && names[command] != "" {
		return names[command]
	}
	return "未知"
}

func layoutFlagsDescription(flags uint32) string {
	var active []string
	for bit, name := range [...]string{"虚拟显示器", "可在虚拟和物理显示器之间切换", "控制台", "登录窗口的锁屏", "登录窗口"} {
		if flags&(1<<bit) != 0 {
			active = append(active, name)
		}
	}
	if len(active) == 0 {
		return ""
	}
	return "（" + strings.Join(active, "、") + "）"
}

func (d *diagnostics) printUpdate(update session.Update) error {
	for _, command := range update.MiscStatus {
		if command == 4 {
			d.heartbeats++
			if d.heartbeats > 1 {
				continue
			}
		}
		if _, err := fmt.Fprintf(d.out, "MiscStatus %d（%s）\n", command, miscStatusName(command)); err != nil {
			return err
		}
	}
	if layout := update.Layout; layout != nil {
		if _, err := fmt.Fprintf(d.out, "显示布局：%d×%d 点，%d×%d 像素，flags 0x%x%s，当前显示器 0x%x\n",
			layout.PointsWidth, layout.PointsHeight, layout.PixelWidth, layout.PixelHeight,
			layout.Flags, layoutFlagsDescription(layout.Flags), layout.CurrentDisplay); err != nil {
			return err
		}
	}
	if pos := update.CursorPos; pos != nil && (d.lastCursor == nil || *d.lastCursor != *pos) {
		if _, err := fmt.Fprintf(d.out, "光标位置 %v\n", *pos); err != nil {
			return err
		}
		d.lastCursor = pos
	}
	for _, cursor := range update.Cursors {
		var err error
		if cursor.Store {
			_, err = fmt.Fprintf(d.out, "光标图像 STORE id=%d %d×%d 热点(%d,%d)\n", cursor.CacheID, cursor.Width, cursor.Height, cursor.HotX, cursor.HotY)
		} else {
			_, err = fmt.Fprintf(d.out, "光标图像 SELECT id=%d\n", cursor.CacheID)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
