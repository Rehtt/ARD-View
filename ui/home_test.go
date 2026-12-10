package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestHomeShowsDisconnected(t *testing.T) {
	view := ui.NewTester(Home, 480, 320)
	if !view.HasExactText("尚未连接") {
		t.Fatalf("首页应显示“尚未连接”，实际文字：%q", view.Texts())
	}
}
