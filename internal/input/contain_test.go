package input

import "testing"

func TestContain(t *testing.T) {
	tests := []struct {
		name         string
		x, y         float32
		boxW, boxH   float32
		fbW, fbH     int
		wantX, wantY int
		inside       bool
	}{
		{"铺满中心", 100, 50, 200, 100, 200, 100, 100, 50, true},
		{"铺满左上角", 0, 0, 200, 100, 200, 100, 0, 0, true},
		{"左右黑边内的点", 150, 50, 300, 100, 200, 100, 100, 50, true},
		{"左黑边", 20, 50, 300, 100, 200, 100, 0, 50, false},
		{"右黑边", 290, 50, 300, 100, 200, 100, 199, 50, false},
		{"上下黑边内的点", 100, 100, 200, 200, 200, 100, 100, 50, true},
		{"上黑边", 100, 10, 200, 200, 200, 100, 100, 0, false},
		{"下黑边", 100, 190, 200, 200, 200, 100, 100, 99, false},
		{"右下角边缘", 200, 100, 200, 100, 200, 100, 199, 99, false},
		{"右下角内侧", 199.9, 99.9, 200, 100, 200, 100, 199, 99, true},
		{"放大两倍", 100, 50, 400, 200, 200, 100, 50, 25, true},
		{"放大两倍的右下角内侧", 399, 199, 400, 200, 200, 100, 199, 99, true},
		{"缩小一半", 50, 25, 100, 50, 200, 100, 100, 50, true},
		{"负坐标", -5, -5, 200, 100, 200, 100, 0, 0, false},
		{"框宽为零", 1, 1, 0, 100, 200, 100, 0, 0, false},
		{"框高为负", 1, 1, 200, -1, 200, 100, 0, 0, false},
		{"帧缓冲宽为零", 1, 1, 200, 100, 0, 100, 0, 0, false},
		{"帧缓冲高为负", 1, 1, 200, 100, 200, -1, 0, 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			px, py, in := Contain(tc.x, tc.y, tc.boxW, tc.boxH, tc.fbW, tc.fbH)
			if px != tc.wantX || py != tc.wantY || in != tc.inside {
				t.Fatalf("得到 (%d,%d,%v)，期望 (%d,%d,%v)", px, py, in, tc.wantX, tc.wantY, tc.inside)
			}
		})
	}
}
