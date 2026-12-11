package hpmedia

import (
	"encoding/binary"
	"fmt"
)

// ReplyKind 是 1010 回复的种类。
type ReplyKind int

const (
	ReplyPorts  ReplyKind = iota // 消息 1：端口公告
	ReplyAnswer                  // 消息 2：offer 应答
	ReplyError                   // 消息 3：Mac 无法启动流
	ReplyOther                   // 未知消息类型
)

// Reply 是解析后的 1010 矩形正文。
type Reply struct {
	Kind ReplyKind
	// 消息 1：音频和视频端口，Mac 从这些端口发出，查看端在相同端口号上接收。
	// Video2Port 为 0 表示没有第二路。
	AudioPort, VideoPort, Video2Port uint16
	// 消息 2：应答里的视频路数。
	Videos int
	// 消息 3：错误码。
	ErrKind, ErrSub uint32
	// 原始消息类型。
	Type uint16
}

// ParseReply 解析编码 1010 矩形的正文（u16 长度之后的字节）。
func ParseReply(body []byte) (Reply, error) {
	if len(body) < 8 {
		return Reply{}, fmt.Errorf("hpmedia: 回复只有 %d 字节，没有头", len(body))
	}
	be := binary.BigEndian
	r := Reply{Type: be.Uint16(body)}
	switch r.Type {
	case 1:
		if len(body) < 36 {
			return Reply{}, fmt.Errorf("hpmedia: 消息 1 只有 %d 字节，不足三条端口记录", len(body))
		}
		audioFlags, videoFlags, video2Flags := be.Uint32(body[10:]), be.Uint32(body[16:]), be.Uint32(body[22:])
		if audioFlags&videoFlags&1 == 0 {
			return Reply{}, fmt.Errorf("hpmedia: 消息 1 没有同时启用音频和视频")
		}
		r.Kind = ReplyPorts
		r.AudioPort = be.Uint16(body[8:])
		r.VideoPort = be.Uint16(body[14:])
		if video2Flags&1 != 0 {
			r.Video2Port = be.Uint16(body[20:])
		}
	case 2:
		if len(body) < 18 {
			return Reply{}, fmt.Errorf("hpmedia: 应答只有 %d 字节，不足 offer 长度字段", len(body))
		}
		audio, video, video2 := int(be.Uint16(body[8:])), int(be.Uint16(body[10:])), int(be.Uint16(body[12:]))
		if want := 18 + audio + video + video2; len(body) != want {
			return Reply{}, fmt.Errorf("hpmedia: 应答 %d 字节，与 offer 长度推出的 %d 不符", len(body), want)
		}
		r.Kind = ReplyAnswer
		r.Videos = 1
		if video2 != 0 {
			r.Videos = 2
		}
	case 3:
		if len(body) < 16 {
			return Reply{}, fmt.Errorf("hpmedia: 错误消息只有 %d 字节，不足错误码", len(body))
		}
		r.Kind = ReplyError
		r.ErrKind = be.Uint32(body[8:])
		r.ErrSub = be.Uint32(body[12:])
	default:
		r.Kind = ReplyOther
	}
	return r, nil
}
