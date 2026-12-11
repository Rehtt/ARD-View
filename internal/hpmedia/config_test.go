package hpmedia

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"
)

// seqReader 产生确定性字节流 0,1,2,…（回绕）。
type seqReader struct{ n byte }

func (s *seqReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = s.n
		s.n++
	}
	return len(p), nil
}

func TestConfigurationMessageLayout(t *testing.T) {
	uuid := [16]byte{0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x11}
	a := KeyPair{bytes46(0xa1), bytes46(0xa2)}
	v := KeyPair{bytes46(0xb1), bytes46(0xb2)}
	audio, video := bytes.Repeat([]byte{0xaa}, 300), bytes.Repeat([]byte{0xbb}, 400)
	msg, err := configurationMessage(&uuid, audio, a, video, v)
	if err != nil {
		t.Fatal(err)
	}
	if msg[0] != 0x1c || msg[1] != 0 {
		t.Error("类型或填充不对")
	}
	if int(binary.BigEndian.Uint16(msg[2:])) != len(msg)-4 {
		t.Error("正文长度不对")
	}
	if !bytes.Equal(msg[4:6], []byte{0, 3}) {
		t.Error("版本不对")
	}
	if !bytes.Equal(msg[6:10], []byte{0, 0, 0, 5}) {
		t.Errorf("flags % x", msg[6:10])
	}
	if binary.BigEndian.Uint16(msg[0x0a:]) != 300 || binary.BigEndian.Uint16(msg[0x0c:]) != 400 {
		t.Error("offer 长度不对")
	}
	if msg[0x0e] != 0 || msg[0x0f] != 0 {
		t.Error("video2 长度应为 0")
	}
	if !bytes.Equal(msg[0x14:0x24], uuid[:]) {
		t.Error("UUID 位置不对")
	}
	if !bytes.Equal(msg[0x24:0x52], a.ViewerToServer[:]) || !bytes.Equal(msg[0x52:0x80], a.ServerToViewer[:]) {
		t.Error("音频密钥位置不对")
	}
	if !bytes.Equal(msg[0x80:0x80+300], audio) {
		t.Error("音频 offer 位置不对")
	}
	vk := 0x80 + 300
	if !bytes.Equal(msg[vk:vk+46], v.ViewerToServer[:]) || !bytes.Equal(msg[vk+46:vk+92], v.ServerToViewer[:]) {
		t.Error("视频密钥位置不对")
	}
	if !bytes.Equal(msg[vk+92:], video) {
		t.Error("视频 offer 位置不对")
	}
}

func bytes46(b byte) (k [46]byte) {
	for i := range k {
		k[i] = b
	}
	return
}

func TestNewOffers(t *testing.T) {
	o1, err := NewOffers(HEVC, 4, &seqReader{})
	if err != nil {
		t.Fatal(err)
	}
	o2, _ := NewOffers(HEVC, 4, &seqReader{})
	m1, err := o1.Configuration(1600, 1000)
	if err != nil {
		t.Fatal(err)
	}
	m2, _ := o2.Configuration(1600, 1000)
	if !bytes.Equal(m1, m2) {
		t.Error("确定性随机源下两次结果不同")
	}
	// 密钥按读取顺序：音频 v->s 从 0 开始，每个 46 字节。
	ak := o1.AudioKeys()
	if !bytes.Equal(m1[0x24:0x52], ak.ViewerToServer[:]) || ak.ViewerToServer[0] != 0 {
		t.Error("音频密钥不对")
	}
	if vk := o1.VideoKeys(); vk.ViewerToServer[0] != 92 {
		t.Errorf("视频密钥起点 %d", vk.ViewerToServer[0])
	}
	if o1.AudioSSRC() == o1.VideoSSRC() {
		t.Error("SSRC 应不同")
	}
	if o1.uuid[6]>>4 != 4 || o1.uuid[8]>>6 != 2 {
		t.Errorf("UUID 版本/变体位不对: %x", o1.uuid)
	}
	if !regexp.MustCompile(`^[0-9A-F]{8}-[0-9A-F]{4}-4[0-9A-F]{3}-[89AB][0-9A-F]{3}-[0-9A-F]{12}$`).MatchString(o1.callID) {
		t.Errorf("callID %q", o1.callID)
	}
	if _, err := NewOffers(HEVC, 2, &seqReader{}); err == nil {
		t.Error("tiles=2 应返回错误")
	}
	if _, err := NewOffers(HEVC, 1, io.LimitReader(&seqReader{}, 100)); err == nil {
		t.Error("随机源提前 EOF 应返回错误")
	}
	if _, err := o1.Configuration(0, 100); err == nil {
		t.Error("宽为 0 应返回错误")
	}
	if _, err := o1.Configuration(100, 0); err == nil {
		t.Error("高为 0 应返回错误")
	}
}

func TestKeyPairNotPrinted(t *testing.T) {
	kp := KeyPair{bytes46(0xab), bytes46(0xab)}
	s := fmt.Sprintf("%v %+v %#v", kp, kp, kp)
	if strings.Contains(s, "ab") || strings.Contains(s, "171") {
		t.Errorf("输出可能含密钥: %s", s)
	}
}
