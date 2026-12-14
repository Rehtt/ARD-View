package ui

import (
	"os"
	"testing"
)

// 现有测试按简体中文文案断言：无窗口测试里 mygo 的语言取自 MYGO_LOCALE。
func TestMain(m *testing.M) {
	if err := os.Setenv("MYGO_LOCALE", "zh-Hans"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}
