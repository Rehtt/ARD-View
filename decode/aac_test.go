package decode

import (
	"bytes"
	"math/rand"
	"slices"
	"testing"
)

func TestAACELDOpenAndClose(t *testing.T) {
	loadOrSkip(t)
	d, err := NewAACELD()
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	d.Close()
	if _, err := d.Decode([]byte{1}, nil); err == nil {
		t.Error("Close 后 Decode 应返回错误")
	}
}

func TestAACELDGarbage(t *testing.T) {
	loadOrSkip(t)
	d, err := NewAACELD()
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	rng := rand.New(rand.NewSource(1))
	inputs := [][]byte{make([]byte, 100), bytes.Repeat([]byte{0xff}, 100)}
	for i := 0; i < 20; i++ {
		b := make([]byte, 20+rng.Intn(300))
		rng.Read(b)
		inputs = append(inputs, b)
	}
	for i, in := range inputs {
		out, err := d.Decode(in, nil)
		if len(out)%AACChannels != 0 {
			t.Errorf("输入 %d：输出长度 %d 不是声道数的倍数", i, len(out))
		}
		if err != nil {
			t.Logf("输入 %d 错误：%v", i, err)
		}
	}
	// 越界长度返回错误；之后解码器仍可调用。
	if _, err := d.Decode(nil, nil); err == nil {
		t.Error("空单元应返回错误")
	}
	if _, err := d.Decode(make([]byte, maxAACUnit+1), nil); err == nil {
		t.Error("过大单元应返回错误")
	}
	if _, err := d.Decode(make([]byte, 50), nil); err != nil {
		t.Log("之后仍可调用，错误：", err)
	}
}

func TestFltpToS16(t *testing.T) {
	l := []float32{0, 1, -1, 2, -3, 0.5, 1.0 / 32767 * 0.4, 1.0 / 32767 * 0.6}
	r := []float32{0.25, -0.5, 1, -1, 0, 0, 0, 0}
	got := fltpToS16([]int16{7}, l, r)
	want := []int16{7,
		0, 8192, // 0.25*32767=8191.75 → 8192
		32767, -16384, // -0.5*32767=-16383.5 → 四舍五入远离零 -16384
		-32767, 32767,
		32767, -32767, // 限幅
		-32767, 0,
		16384, 0, // 0.5*32767=16383.5 → 16384
		0, 0, // 0.4 → 0
		1, 0, // 0.6 → 1
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}
