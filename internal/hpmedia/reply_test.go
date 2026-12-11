package hpmedia

import "testing"

func msg1(audio, video, video2 uint32, p1, p2, p3 uint16) []byte {
	b := make([]byte, 36)
	b[1] = 1
	put := func(at int, port uint16, flags uint32) {
		b[at], b[at+1] = byte(port>>8), byte(port)
		b[at+2], b[at+3], b[at+4], b[at+5] = byte(flags>>24), byte(flags>>16), byte(flags>>8), byte(flags)
	}
	put(8, p1, audio)
	put(14, p2, video)
	put(20, p3, video2)
	return b
}

func TestParseReplyPorts(t *testing.T) {
	r, err := ParseReply(msg1(1, 1, 0, 5900, 5901, 5902))
	if err != nil || r.Kind != ReplyPorts || r.AudioPort != 5900 || r.VideoPort != 5901 || r.Video2Port != 0 {
		t.Errorf("%+v %v", r, err)
	}
	r, err = ParseReply(msg1(1, 1, 1, 5900, 5901, 5902))
	if err != nil || r.Video2Port != 5902 {
		t.Errorf("%+v %v", r, err)
	}
	if _, err := ParseReply(msg1(0, 1, 0, 1, 2, 3)); err == nil {
		t.Error("音频未启用应报错")
	}
	if _, err := ParseReply(msg1(1, 0, 0, 1, 2, 3)); err == nil {
		t.Error("视频未启用应报错")
	}
	if _, err := ParseReply(msg1(1, 1, 0, 1, 2, 3)[:35]); err == nil {
		t.Error("35 字节应报错")
	}
}

func msg2(a, v, v2 uint16, extra int) []byte {
	b := make([]byte, 18+int(a)+int(v)+int(v2)+extra)
	b[1] = 2
	b[9], b[11], b[13] = byte(a), byte(v), byte(v2)
	return b
}

func TestParseReplyAnswer(t *testing.T) {
	r, err := ParseReply(msg2(3, 5, 0, 0))
	if err != nil || r.Kind != ReplyAnswer || r.Videos != 1 {
		t.Errorf("%+v %v", r, err)
	}
	if _, err := ParseReply(msg2(3, 5, 0, 1)); err == nil {
		t.Error("长度对不上应报错")
	}
	r, err = ParseReply(msg2(3, 5, 4, 0))
	if err != nil || r.Videos != 2 {
		t.Errorf("%+v %v", r, err)
	}
	if _, err := ParseReply(msg2(0, 0, 0, 0)[:17]); err == nil {
		t.Error("17 字节应报错")
	}
}

func TestParseReplyErrorOther(t *testing.T) {
	b := make([]byte, 16)
	b[1], b[11], b[15] = 3, 2, 0
	r, err := ParseReply(b)
	if err != nil || r.Kind != ReplyError || r.ErrKind != 2 || r.ErrSub != 0 {
		t.Errorf("%+v %v", r, err)
	}
	if _, err := ParseReply(b[:15]); err == nil {
		t.Error("15 字节应报错")
	}
	o := make([]byte, 8)
	o[1] = 9
	r, err = ParseReply(o)
	if err != nil || r.Kind != ReplyOther || r.Type != 9 {
		t.Errorf("%+v %v", r, err)
	}
	if _, err := ParseReply(o[:7]); err == nil {
		t.Error("7 字节应报错")
	}
}
