package record

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha1"
	"encoding/binary"
	"fmt"
	"io"
	"testing"
	"testing/iotest"
)

var (
	testKey = [16]byte([]byte("0123456789abcdef"))
	testIV  = [16]byte([]byte("fedcba9876543210"))
)

// referenceWire 接收手工布局的长度、正文和填充，独立计算摘要并一次加密全部记录。
func referenceWire(t *testing.T, contents ...[]byte) []byte {
	t.Helper()
	var plain []byte
	for seq, content := range contents {
		prefix := binary.BigEndian.AppendUint32(nil, uint32(seq))
		sum := sha1.Sum(append(prefix, content...))
		plain = append(plain, content...)
		plain = append(plain, sum[:]...)
	}
	block, err := aes.NewCipher(testKey[:])
	if err != nil {
		t.Fatal(err)
	}
	ciphertext := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, testIV[:]).CryptBlocks(ciphertext, plain)
	var wire []byte
	for _, content := range contents {
		size := len(content) + sha1.Size
		wire = binary.BigEndian.AppendUint16(wire, uint16(size))
		wire = append(wire, ciphertext[:size]...)
		ciphertext = ciphertext[size:]
	}
	return wire
}

func TestKnownAnswer(t *testing.T) {
	first := []byte("abc")
	second := []byte("0123456789abcdefg")
	firstContent := []byte{0, 3, 'a', 'b', 'c', 0, 0, 0, 0, 0, 0, 0}
	secondContent := append([]byte{0, 17}, second...)
	secondContent = append(secondContent, make([]byte, 9)...)
	want := referenceWire(t, firstContent, secondContent)
	var wire bytes.Buffer
	writer := NewWriter(&wire, testKey, testIV)
	for _, msg := range [][]byte{first, second} {
		if err := writer.WriteMessage(msg); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(wire.Bytes(), want) {
		t.Fatalf("连续记录密文不符：得到 %x，期望 %x", wire.Bytes(), want)
	}
	src := iotest.OneByteReader(bytes.NewReader(want))
	reader := NewReader(src, testKey, testIV)
	if err := iotest.TestReader(reader, append(first, second...)); err != nil {
		t.Fatal(err)
	}
}

func TestUnwrapRekey(t *testing.T) {
	wrapKey := []byte("wrapping-key-128")
	block, err := aes.NewCipher(wrapKey)
	if err != nil {
		t.Fatal(err)
	}
	body := make([]byte, 36)
	binary.BigEndian.PutUint32(body[:4], 0x1234abcd)
	block.Encrypt(body[4:20], testKey[:])
	block.Encrypt(body[20:], testIV[:])
	generation, key, iv, err := UnwrapRekey(wrapKey, body)
	if err != nil || generation != 0x1234abcd || key != testKey || iv != testIV {
		t.Fatalf("rekey 解包不符，generation=%x，错误：%v", generation, err)
	}
	for _, size := range []int{0, 15, 17, 24, 32} {
		if _, _, _, err := UnwrapRekey(make([]byte, size), body); err == nil {
			t.Errorf("接受了 %d 字节包装密钥", size)
		}
	}
	for _, size := range []int{0, 35, 37} {
		if _, _, _, err := UnwrapRekey(wrapKey, make([]byte, size)); err == nil {
			t.Errorf("接受了 %d 字节 rekey 正文", size)
		}
	}
}

type countingBuffer struct {
	bytes.Buffer
	writes int
}

func (buf *countingBuffer) Write(data []byte) (int, error) {
	buf.writes++
	return buf.Buffer.Write(data)
}

func TestLongMessage(t *testing.T) {
	msg := make([]byte, MaxBody*2+100)
	for index := range msg {
		msg[index] = byte(index)
	}
	var wire countingBuffer
	if err := NewWriter(&wire, testKey, testIV).WriteMessage(msg); err != nil {
		t.Fatal(err)
	}
	if wire.writes != 1 {
		t.Fatalf("一条消息触发 %d 次底层写入", wire.writes)
	}
	rest := wire.Bytes()
	for _, want := range []int{65520, 65520, 128} {
		if len(rest) < 2+want || int(binary.BigEndian.Uint16(rest[:2])) != want {
			t.Fatalf("未找到完整的 %d 字节密文", want)
		}
		rest = rest[2+want:]
	}
	if len(rest) != 0 {
		t.Fatalf("三条记录后多出 %d 字节", len(rest))
	}
	got, err := io.ReadAll(NewReader(&wire, testKey, testIV))
	if err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("长消息未正确还原：读到 %d 字节，错误：%v", len(got), err)
	}
}

func TestEmptyMessage(t *testing.T) {
	var wire bytes.Buffer
	writer := NewWriter(&wire, testKey, testIV)
	if err := writer.WriteMessage(nil); err != nil {
		t.Fatal(err)
	}
	if wire.Len() != 34 || binary.BigEndian.Uint16(wire.Bytes()) != 32 {
		t.Fatal("空消息应写出一条 32 字节密文记录")
	}
	if err := writer.WriteMessage([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	reader := NewReader(&wire, testKey, testIV)
	var dst [1]byte
	for _, want := range []byte("ok") {
		if count, err := reader.Read(dst[:]); count != 1 || err != nil || dst[0] != want {
			t.Fatalf("跳过空记录后期望 %q，读到 %q，错误：%v", want, dst[:count], err)
		}
	}
	if count, err := reader.Read(dst[:]); count != 0 || err != io.EOF {
		t.Fatalf("记录边界应为 EOF，得到 (%d, %v)", count, err)
	}
}

func TestNonzeroFiller(t *testing.T) {
	content := []byte{0, 1, 'x', 1, 2, 3, 4, 5, 6, 7, 8, 9}
	wire := referenceWire(t, content)
	got, err := io.ReadAll(NewReader(bytes.NewReader(wire), testKey, testIV))
	if err != nil || string(got) != "x" {
		t.Fatalf("非零填充读取得到 %q，错误：%v", got, err)
	}
}

func TestExtendedFiller(t *testing.T) {
	content := append([]byte{0, 1, 'x'}, bytes.Repeat([]byte{0xa5}, 25)...)
	wire := referenceWire(t, content)
	got, err := io.ReadAll(NewReader(bytes.NewReader(wire), testKey, testIV))
	if err != nil || string(got) != "x" {
		t.Fatalf("25 字节填充记录应只返回正文 x，得到 %q，错误：%v", got, err)
	}
}

func TestInvalidRecord(t *testing.T) {
	tampered := referenceWire(t, make([]byte, 12))
	tampered[len(tampered)-1] ^= 1
	cases := map[string][]byte{
		"密文篡改": tampered,
		"正文越界": referenceWire(t, append([]byte{0, 11}, make([]byte, 10)...)),
	}
	for _, size := range []uint16{0, 16, 17, 33, 65535} {
		cases[fmt.Sprintf("密文长度%d", size)] = binary.BigEndian.AppendUint16(nil, size)
	}
	for name, wire := range cases {
		t.Run(name, func(t *testing.T) {
			reader := NewReader(bytes.NewReader(wire), testKey, testIV)
			var dst [1]byte
			count, first := reader.Read(dst[:])
			if count != 0 || first == nil || first == io.EOF || first == io.ErrUnexpectedEOF {
				t.Fatalf("期望拒绝非法记录，得到 (%d, %v)", count, first)
			}
			if count, err := reader.Read(dst[:]); count != 0 || err != first {
				t.Fatalf("应保留首次错误 %v，得到 (%d, %v)", first, count, err)
			}
		})
	}
}

func TestTruncatedRecord(t *testing.T) {
	wire := referenceWire(t, make([]byte, 12))
	for end := 0; end <= len(wire); end++ {
		reader := NewReader(bytes.NewReader(wire[:end]), testKey, testIV)
		want := io.ErrUnexpectedEOF
		if end == 0 || end == len(wire) {
			want = io.EOF
		}
		var dst [1]byte
		if count, err := reader.Read(dst[:]); count != 0 || err != want {
			t.Errorf("在 %d 字节处结束，期望 %v，得到 (%d, %v)", end, want, count, err)
		}
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

type timeoutOnceReader struct {
	times int
	rest  io.Reader
}

func (r *timeoutOnceReader) Read(p []byte) (int, error) {
	if r.times > 0 {
		r.times--
		return 0, timeoutError{}
	}
	return r.rest.Read(p)
}

func TestReadTimeoutRetry(t *testing.T) {
	wire := referenceWire(t, append([]byte{0, 1, 'x'}, make([]byte, 9)...))
	src := &timeoutOnceReader{times: 1, rest: bytes.NewReader(wire)}
	reader := NewReader(src, testKey, testIV)
	var dst [1]byte
	if n, err := reader.Read(dst[:]); n != 0 || !isTimeout(err) {
		t.Fatalf("首次读超时得到 (%d, %v)", n, err)
	}
	if n, err := reader.Read(dst[:]); n != 1 || err != nil || dst[0] != 'x' {
		t.Fatalf("超时重试得到 (%d, %q, %v)", n, dst[:n], err)
	}
}

type partialTimeoutReader struct {
	sent bool
	rest io.Reader
}

func (r *partialTimeoutReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		p[0] = 0
		return 1, timeoutError{}
	}
	return r.rest.Read(p)
}

func TestPartialHeaderTimeoutCached(t *testing.T) {
	wire := referenceWire(t, append([]byte{0, 1, 'x'}, make([]byte, 9)...))
	reader := NewReader(&partialTimeoutReader{rest: bytes.NewReader(wire)}, testKey, testIV)
	var dst [1]byte
	_, first := reader.Read(dst[:])
	if !isTimeout(first) {
		t.Fatalf("期望读超时，得到 %v", first)
	}
	if n, err := reader.Read(dst[:]); n != 0 || err != first {
		t.Fatalf("部分记录头读出后应保留错误 %v，得到 (%d, %v)", first, n, err)
	}
}
