package hpmedia

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"
)

func TestDisplayConfiguration(t *testing.T) {
	msg := DisplayConfiguration(1600, 1000, 1600, 1000, true)
	be := binary.BigEndian
	descriptor := descriptorHead + 5*modeEntry
	if msg[0] != 0x1d || msg[1] != 0 {
		t.Fatalf("消息头 % x", msg[:2])
	}
	if int(be.Uint16(msg[2:])) != len(msg)-4 || len(msg) != configHead+descriptor {
		t.Fatalf("长度 %d，长度字段 %d", len(msg), be.Uint16(msg[2:]))
	}
	if be.Uint16(msg[4:]) != 1 || be.Uint16(msg[6:]) != 1 || be.Uint32(msg[8:]) != 0 {
		t.Fatalf("版本、显示器数量或 flags 不符：% x", msg[4:12])
	}
	d := msg[configHead:]
	if int(be.Uint16(d)) != descriptor {
		t.Fatalf("描述符长度 %d", be.Uint16(d))
	}
	name := "Screen Sharing Virtual Display"
	if !bytes.Equal(d[2:2+len(name)], []byte(name)) || !bytes.Equal(d[2+len(name):0x7a], make([]byte, 0x7a-2-len(name))) {
		t.Fatal("名字或补零不符")
	}
	if be.Uint32(d[0x7a:]) != 1 || be.Uint32(d[0x7e:]) != 4 {
		t.Fatal("display_flags 或 display_type 不符")
	}
	mm := func(at int) float32 { return math.Float32frombits(be.Uint32(d[at:])) }
	if mm(0x82) != 369.45456 || mm(0x86) != 207.81818 {
		t.Fatalf("物理毫米 %v %v", mm(0x82), mm(0x86))
	}
	if be.Uint32(d[0x8a:]) != 3840 || be.Uint32(d[0x8e:]) != 2160 {
		t.Fatal("最大尺寸不符")
	}
	if be.Uint16(d[0x92:]) != 0 || be.Uint16(d[0x94:]) != 0 || be.Uint32(d[0x96:]) != 7 || be.Uint16(d[0x9a:]) != 5 {
		t.Fatal("模式索引、rotations 或模式数不符")
	}
	want := [][4]uint32{
		{1600, 1000, 1600, 1000}, {2880, 1800, 1440, 900}, {3840, 2160, 1920, 1080},
		{2880, 1620, 1440, 810}, {2624, 1696, 1312, 848},
	}
	hz30 := []byte{0x40, 0x3e, 0, 0, 0, 0, 0, 0} // 30.0 的 f64 大端
	for i, w := range want {
		m := d[descriptorHead+i*modeEntry:]
		for j, v := range w {
			if got := be.Uint32(m[4*j:]); got != v {
				t.Fatalf("模式 %d 字段 %d = %d，期望 %d", i, j, got, v)
			}
		}
		if !bytes.Equal(m[16:24], hz30) || be.Uint32(m[24:]) != 0 {
			t.Fatalf("模式 %d 刷新率或 flags 不符", i)
		}
	}
}

func TestDisplayConfigurationOpening(t *testing.T) {
	m := OpeningMode
	opening := DisplayConfiguration(m[0], m[1], m[2], m[3], false)
	resize := DisplayConfiguration(m[0], m[1], m[2], m[3], true)
	if binary.BigEndian.Uint32(opening[configHead+0x7e:]) != 0 || binary.BigEndian.Uint32(resize[configHead+0x7e:]) != 4 {
		t.Fatal("display_type 不符")
	}
	if len(opening) != len(resize) {
		t.Fatal("长度不同")
	}
	at := configHead + 0x7a
	if binary.BigEndian.Uint32(opening[at:]) != 0 || binary.BigEndian.Uint32(resize[at:]) != 1 {
		t.Fatal("display_flags 不符")
	}
	for i := range opening {
		if (i < at || i >= at+4) && (i < at+4 || i >= at+8) && opening[i] != resize[i] {
			t.Fatalf("偏移 0x%x 处除 display_flags 外也不同", i)
		}
	}
	if m != [4]uint16{3840, 2160, 1920, 1080} {
		t.Fatalf("开场模式 %v", m)
	}
}

func TestDynamicDescriptorRequirements(t *testing.T) {
	be := binary.BigEndian
	msg := DisplayConfiguration(1920, 1080, 1920, 1080, true)
	d := msg[configHead:]
	if be.Uint32(d[0x7a:])&1 != 1 || be.Uint32(d[0x7e:]) != 4 || be.Uint32(d[0x96:]) != 7 {
		t.Fatal("display_flags、display_type 或 rotations 不符")
	}
	n, cur, pref := be.Uint16(d[0x9a:]), be.Uint16(d[0x92:]), be.Uint16(d[0x94:])
	if n == 0 || cur >= n || pref >= n {
		t.Fatalf("模式数 %d，当前 %d，首选 %d", n, cur, pref)
	}
	if be.Uint32(d[descriptorHead:]) != 1920 || be.Uint32(d[descriptorHead+4:]) != 1080 {
		t.Fatal("第一个模式应是请求的尺寸")
	}
	if be.Uint32(d[0x8a:]) < 1920 || be.Uint32(d[0x8e:]) < 1080 {
		t.Fatal("最大尺寸应覆盖请求尺寸")
	}
}
