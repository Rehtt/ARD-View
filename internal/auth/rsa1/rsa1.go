// Package rsa1 实现 Apple 屏幕共享认证类型 33 的 RSA1 封装。
package rsa1

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/Rehtt/ard-view/internal/auth/srp"
)

const (
	maxMessage = 64 << 10
	rsaBytes   = 256
)

type Result struct {
	WrapKey         [16]byte // 交给记录层解 0x44f。
	ServerKeySHA256 [32]byte // 服务端 RSA 公钥 DER 的 SHA-256，供首次信任固定使用。
}

type RejectedError struct {
	Code uint32
}

func (err *RejectedError) Error() string {
	return fmt.Sprintf("认证被拒绝（结果码 %d）：密码错误，或该账户没有远程管理的观察和控制权限", err.Code)
}

var ErrServerProof = errors.New("Mac 接受了登录，但服务端证明 M2 校验失败（可能是 M2 公式与实测不符，或存在中间人）") //nolint:staticcheck // Mac 是专有名词。

// Authenticate 在 rfb.Handshake 之后发送选择字节，完成类型 33 认证；不初始化会话。
func Authenticate(rw io.ReadWriter, username, password string) (Result, error) {
	return authenticate(rw, username, password, rand.Reader)
}

func authenticate(rw io.ReadWriter, username, password string, random io.Reader) (Result, error) {
	if err := writePacket(rw, []byte("\x21\x00\x00\x00\x0a\x01\x00RSA1\x00\x00\x00\x00")); err != nil {
		return Result{}, fmt.Errorf("请求 RSA 公钥：%w", err)
	}
	message, err := readMessage(rw)
	if err != nil {
		return Result{}, fmt.Errorf("读取 RSA 公钥：%w", err)
	}
	publicKey, der, err := parsePublicKey(message)
	if err != nil {
		return Result{}, err
	}
	identity, err := srp.EncodeIdentity(username)
	if err != nil {
		return Result{}, err
	}
	plain := append(binary.BigEndian.AppendUint32(nil, uint32(len(identity))), identity...)
	// 类型 33 的身份封装固定使用 PKCS#1 v1.5，不能改用 OAEP。
	ciphertext, err := rsa.EncryptPKCS1v15(random, publicKey, plain) //nolint:staticcheck // 兼容 RSA1 线格式。
	if err != nil {
		return Result{}, fmt.Errorf("加密 RSA 身份封装：%w", err)
	}
	if len(ciphertext) != rsaBytes {
		return Result{}, errors.New("RSA 身份密文不是 256 字节")
	}
	if err := writeEnvelope(rw, ciphertext, 650); err != nil {
		return Result{}, fmt.Errorf("发送 RSA 身份封装：%w", err)
	}
	message, err = readMessage(rw)
	if err != nil {
		return Result{}, fmt.Errorf("读取 SRP 挑战：%w", err)
	}
	if len(message) >= 4 && string(message[:4]) == "\x00\x01\x00\x00" {
		return Result{}, errors.New("Mac 无法解密身份封装") //nolint:staticcheck // Mac 是专有名词。
	}
	body, err := srpBody(message)
	if err != nil {
		return Result{}, fmt.Errorf("解析 SRP 挑战：%w", err)
	}
	challenge, err := srp.ParseChallenge(body)
	if err != nil {
		return Result{}, fmt.Errorf("解析 SRP 挑战正文（头部 %x）：%w", prefix(message), err)
	}
	client, err := srp.NewClient(challenge, password)
	if err != nil {
		return Result{}, err
	}
	var clientRandom [16]byte
	if _, err := io.ReadFull(random, clientRandom[:]); err != nil {
		return Result{}, fmt.Errorf("生成客户端随机数：%w", err)
	}
	proof := client.Proof(clientRandom)
	if len(proof) > maxMessage-14 {
		return Result{}, errors.New("RSA1 客户端证明封装超过 64 KiB")
	}
	if err := writeEnvelope(rw, append(binary.BigEndian.AppendUint32(nil, uint32(len(proof))), proof...), 1076); err != nil {
		return Result{}, fmt.Errorf("发送客户端证明：%w", err)
	}
	first, err := readUint32(rw)
	if err != nil {
		return Result{}, fmt.Errorf("读取服务端证明长度或结果码：%w", err)
	}
	// 防御处理：认证失败时 Mac 可能不发证明，直接发结果；尚未经真机确认。
	if first < 16 {
		return Result{}, &RejectedError{Code: first}
	}
	message, err = readPayload(rw, first)
	if err != nil {
		return Result{}, fmt.Errorf("读取服务端证明：%w", err)
	}
	body, err = srpBody(message)
	if err != nil {
		return Result{}, fmt.Errorf("解析服务端证明：%w", err)
	}
	m2, err := srp.ParseServerProof(body)
	if err != nil {
		return Result{}, fmt.Errorf("解析服务端证明正文（头部 %x）：%w", prefix(message), err)
	}
	code, err := readUint32(rw)
	if err != nil {
		return Result{}, fmt.Errorf("读取认证结果：%w", err)
	}
	if code != 0 {
		return Result{}, &RejectedError{Code: code}
	}
	wrapKey, err := client.VerifyServer(m2)
	if err != nil {
		return Result{}, ErrServerProof
	}
	return Result{WrapKey: wrapKey, ServerKeySHA256: sha256.Sum256(der)}, nil
}

func readUint32(reader io.Reader) (uint32, error) {
	var field [4]byte
	_, err := io.ReadFull(reader, field[:])
	return binary.BigEndian.Uint32(field[:]), err
}

func readMessage(reader io.Reader) ([]byte, error) {
	size, err := readUint32(reader)
	if err != nil {
		return nil, err
	}
	return readPayload(reader, size)
}

func readPayload(reader io.Reader, size uint32) ([]byte, error) {
	if size > maxMessage {
		return nil, fmt.Errorf("RSA1 消息长度 %d 超过 64 KiB", size)
	}
	message := make([]byte, size)
	count, err := io.ReadFull(reader, message)
	if err != nil {
		return nil, fmt.Errorf("预期 %d 字节，收到 %d（头部 %x）：%w", size, count, prefix(message[:count]), err)
	}
	return message, nil
}

func prefix(message []byte) []byte { return message[:min(16, len(message))] }

func parsePublicKey(message []byte) (*rsa.PublicKey, []byte, error) {
	if len(message) < 6 || int(binary.BigEndian.Uint16(message[4:6])) > len(message)-6 {
		return nil, nil, fmt.Errorf("RSA 公钥 DER 长度不一致（头部 %x）", prefix(message))
	}
	der := message[6 : 6+int(binary.BigEndian.Uint16(message[4:6]))]
	key, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, nil, fmt.Errorf("解析 RSA 公钥 DER：%w", err)
	}
	publicKey, ok := key.(*rsa.PublicKey)
	if !ok || publicKey.N.BitLen() != 2048 {
		return nil, nil, errors.New("服务端公钥必须是 2048 位 RSA 公钥")
	}
	return publicKey, der, nil
}

func srpBody(message []byte) ([]byte, error) {
	if len(message) < 10 || int(binary.BigEndian.Uint16(message[4:6])) != len(message)-6 ||
		binary.BigEndian.Uint32(message[6:10]) != uint32(len(message)-10) {
		return nil, fmt.Errorf("RSA1 消息分段长度不一致（头部 %x）", prefix(message))
	}
	return message[10:], nil
}

func writeEnvelope(writer io.Writer, data []byte, minSize int) error {
	size := max(minSize, 10+len(data))
	packet := make([]byte, 4+size)
	binary.BigEndian.PutUint32(packet, uint32(size))
	copy(packet[4:12], "\x01\x00RSA1\x00\x02")
	binary.BigEndian.PutUint16(packet[12:14], uint16(len(data)))
	copy(packet[14:], data)
	return writePacket(writer, packet)
}

func writePacket(writer io.Writer, packet []byte) error {
	count, err := writer.Write(packet)
	if err == nil && count != len(packet) {
		return io.ErrShortWrite
	}
	return err
}
