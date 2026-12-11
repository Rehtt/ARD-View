package hpmedia

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// KeyPair 是一个方向对的 SRTP 主密钥，每个 46 字节：32 字节 AES-256 密钥加 14 字节盐。
// 密钥是机密，String 和 GoString 不输出内容，避免被 %v 打进日志。
type KeyPair struct{ ViewerToServer, ServerToViewer [46]byte }

func (KeyPair) String() string   { return "hpmedia.KeyPair{…}" }
func (KeyPair) GoString() string { return "hpmedia.KeyPair{…}" }

// configurationMessage 生成 RFBMediaStreamServerConfiguration（版本 3），单显示器。
//
//	+0x00 u8   0x1c
//	+0x01 u8   填充
//	+0x02 u16  正文长度（此字段之后的全部字节）
//	+0x04 u16  版本 = 3
//	+0x06 u32  flags（大端）
//	+0x0a u16  音频 offer 长度
//	+0x0c u16  视频 1 offer 长度
//	+0x0e u16  视频 2 offer 长度，单显示器为 0
//	+0x14 16B  会话 UUID
//	+0x24 46B  音频密钥 查看端 -> Mac
//	+0x52 46B  音频密钥 Mac -> 查看端
//	+0x80      音频 offer，然后 46B 视频密钥 v->s、46B s->v、视频 offer
func configurationMessage(uuid *[16]byte, audioOffer []byte, audioKeys KeyPair, videoOffer []byte, videoKeys KeyPair) ([]byte, error) {
	total := 0x80 + len(audioOffer) + 92 + len(videoOffer)
	if len(audioOffer) > 0xffff || len(videoOffer) > 0xffff || total-4 > 0xffff {
		return nil, errors.New("hpmedia: 0x1c 消息超出 u16 长度")
	}
	msg := make([]byte, 0x80, total)
	msg[0] = 0x1c
	binary.BigEndian.PutUint16(msg[2:], uint16(total-4))
	binary.BigEndian.PutUint16(msg[4:], 3)
	binary.BigEndian.PutUint32(msg[6:], flags)
	binary.BigEndian.PutUint16(msg[0x0a:], uint16(len(audioOffer)))
	binary.BigEndian.PutUint16(msg[0x0c:], uint16(len(videoOffer)))
	copy(msg[0x14:], uuid[:])
	copy(msg[0x24:], audioKeys.ViewerToServer[:])
	copy(msg[0x52:], audioKeys.ServerToViewer[:])
	msg = append(msg, audioOffer...)
	msg = append(msg, videoKeys.ViewerToServer[:]...)
	msg = append(msg, videoKeys.ServerToViewer[:]...)
	msg = append(msg, videoOffer...)
	return msg, nil
}

// Offers 是一次会话的协商身份：UUID、call id、密钥和 SSRC。
// Mac 每收到一个 offer 就开新流（新 SSRC、同端口），所以密钥不必在 offer 之间更换。
type Offers struct {
	uuid                 [16]byte
	callID               string
	audioKeys, videoKeys KeyPair
	audioSSRC, videoSSRC uint32
	codec                Codec
	tiles                int
}

// NewOffers 从 rand 读取随机数生成会话身份。tiles 只能是 1 或 4。
func NewOffers(codec Codec, tiles int, rand io.Reader) (*Offers, error) {
	if tiles != 1 && tiles != 4 {
		return nil, fmt.Errorf("hpmedia: tiles 只能是 1 或 4，得到 %d", tiles)
	}
	o := &Offers{codec: codec, tiles: tiles}
	var ssrc [8]byte
	for _, dst := range [][]byte{
		o.audioKeys.ViewerToServer[:], o.audioKeys.ServerToViewer[:],
		o.videoKeys.ViewerToServer[:], o.videoKeys.ServerToViewer[:],
		o.uuid[:], ssrc[:],
	} {
		if _, err := io.ReadFull(rand, dst); err != nil {
			return nil, fmt.Errorf("hpmedia: 读取随机数: %w", err)
		}
	}
	o.uuid[6] = o.uuid[6]&0x0f | 0x40
	o.uuid[8] = o.uuid[8]&0x3f | 0x80
	o.audioSSRC = binary.BigEndian.Uint32(ssrc[:4])
	o.videoSSRC = binary.BigEndian.Uint32(ssrc[4:])
	u := o.uuid
	const hex = "0123456789ABCDEF"
	id := make([]byte, 0, 36)
	for i, b := range u {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			id = append(id, '-')
		}
		id = append(id, hex[b>>4], hex[b&15])
	}
	o.callID = string(id)
	return o, nil
}

// Configuration 生成完整的 0x1c 消息，显示器大小为 width×height 个后备像素。
func (o *Offers) Configuration(width, height uint16) ([]byte, error) {
	if width == 0 || height == 0 {
		return nil, errors.New("hpmedia: 显示器宽高不能为 0")
	}
	audio, err := offer(modeAudio, audioOfferBlob(o.audioSSRC), o.callID)
	if err != nil {
		return nil, err
	}
	video, err := offer(modeVideo, videoOfferBlob(o.videoSSRC, width, height, uint64(o.tiles), o.codec), o.callID)
	if err != nil {
		return nil, err
	}
	return configurationMessage(&o.uuid, audio, o.audioKeys, video, o.videoKeys)
}

func (o *Offers) VideoKeys() KeyPair { return o.videoKeys }
func (o *Offers) AudioKeys() KeyPair { return o.audioKeys }
func (o *Offers) VideoSSRC() uint32  { return o.videoSSRC }
func (o *Offers) AudioSSRC() uint32  { return o.audioSSRC }
