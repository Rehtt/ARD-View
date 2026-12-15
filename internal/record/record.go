package record

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
)

const (
	RekeyLength = 36
	MaxBody     = 65520 - 2 - sha1.Size
)

func aes128(key [16]byte) cipher.Block {
	// 定长数组保证密钥长度合法。
	block, _ := aes.NewCipher(key[:])
	return block
}

// UnwrapRekey 解包 0x44f 矩形正文；密钥和 IV 各自独立解密一块。
func UnwrapRekey(wrapKey []byte, body []byte) (generation uint32, key, iv [16]byte, err error) {
	if len(wrapKey) != 16 {
		return 0, key, iv, errors.New("rekey 包装密钥长度必须为 16 字节")
	}
	if len(body) != RekeyLength {
		return 0, key, iv, errors.New("rekey 正文长度必须为 36 字节")
	}
	block := aes128([16]byte(wrapKey))
	block.Decrypt(key[:], body[4:20])
	block.Decrypt(iv[:], body[20:36])
	return binary.BigEndian.Uint32(body[:4]), key, iv, nil
}

func integrity(seq uint32, content []byte) [sha1.Size]byte {
	var prefix [4]byte
	binary.BigEndian.PutUint32(prefix[:], seq)
	hash := sha1.New()
	hash.Write(prefix[:])
	hash.Write(content)
	var sum [sha1.Size]byte
	hash.Sum(sum[:0])
	return sum
}

// Writer 保存一个发送方向的 CBC 链和记录序号，不能被多个 goroutine 同时使用。
type Writer struct {
	dst io.Writer
	cbc cipher.BlockMode
	seq uint32
	err error
}

func NewWriter(w io.Writer, key, iv [16]byte) *Writer {
	return &Writer{dst: w, cbc: cipher.NewCBCEncrypter(aes128(key), iv[:])}
}

// WriteMessage 将消息分成记录，一次写入底层；写入失败后不能再使用这条 CBC 链。
func (w *Writer) WriteMessage(msg []byte) error {
	if w.err != nil {
		return w.err
	}
	var wire []byte
	for {
		bodyLen := min(len(msg), MaxBody)
		size := 2 + bodyLen + sha1.Size
		size += -size & (aes.BlockSize - 1)
		wire = binary.BigEndian.AppendUint16(wire, uint16(size))
		start := len(wire)
		wire = append(wire, make([]byte, size)...)
		plain := wire[start:]
		binary.BigEndian.PutUint16(plain[:2], uint16(bodyLen))
		copy(plain[2:], msg[:bodyLen])
		digestStart := size - sha1.Size
		sum := integrity(w.seq, plain[:digestStart])
		copy(plain[digestStart:], sum[:])
		w.cbc.CryptBlocks(plain, plain)
		w.seq++
		msg = msg[bodyLen:]
		if len(msg) == 0 {
			break
		}
	}
	written, err := w.dst.Write(wire)
	if err == nil && written != len(wire) {
		err = io.ErrShortWrite
	}
	w.err = err
	return err
}

// Reader 把通过完整性校验的记录正文作为连续字节流读取。
type Reader struct {
	src     io.Reader
	cbc     cipher.BlockMode
	seq     uint32
	pending []byte
	err     error
}

func NewReader(r io.Reader, key, iv [16]byte) *Reader {
	return &Reader{src: r, cbc: cipher.NewCBCDecrypter(aes128(key), iv[:])}
}

func (r *Reader) Read(dst []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	if len(dst) == 0 {
		return 0, nil
	}
	for len(r.pending) == 0 {
		pending, err := r.readRecord()
		if err != nil {
			var retry *retryableReadError
			if errors.As(err, &retry) {
				return 0, retry.err
			}
			r.err = err
			return 0, err
		}
		r.pending = pending
	}
	count := copy(dst, r.pending)
	r.pending = r.pending[count:]
	return count, nil
}

// retryableReadError 表示在记录开头等待数据时发生的读超时；没有消耗任何字节，可以重试。
type retryableReadError struct{ err error }

func (e *retryableReadError) Error() string { return e.err.Error() }
func (e *retryableReadError) Unwrap() error { return e.err }

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout())
}

func (r *Reader) readRecord() ([]byte, error) {
	var header [2]byte
	n, err := io.ReadFull(r.src, header[:])
	if err != nil {
		if n == 0 && isTimeout(err) {
			return nil, &retryableReadError{err: err}
		}
		return nil, err
	}
	size := int(binary.BigEndian.Uint16(header[:]))
	if size < 32 || size%aes.BlockSize != 0 {
		return nil, errors.New("记录密文长度不合法")
	}
	plain := make([]byte, size)
	if _, err := io.ReadFull(r.src, plain); err != nil {
		if err == io.EOF {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, err
	}
	r.cbc.CryptBlocks(plain, plain)
	digestStart := size - sha1.Size
	sum := integrity(r.seq, plain[:digestStart])
	if subtle.ConstantTimeCompare(plain[digestStart:], sum[:]) != 1 {
		return nil, errors.New("记录完整性校验失败")
	}
	bodyEnd := 2 + int(binary.BigEndian.Uint16(plain[:2]))
	if bodyEnd > digestStart {
		return nil, errors.New("记录正文长度不合法")
	}
	r.seq++
	return plain[2:bodyEnd], nil
}
