// Package srp 实现 Apple 屏幕共享认证类型 33 和 36 共用的 SRP 计算和消息正文。
package srp

import (
	"bytes"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"math/big"
	"unicode/utf8"
)

// MaxIterations 防止恶意服务端让客户端长时间执行 PBKDF2；真机实测后可调整。
const MaxIterations = 2_000_000

const groupBytes = 512

// RFC 5054 附录 A 第 5 组，生成元为 5。
const groupHex = "FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD129024E08" +
	"8A67CC74020BBEA63B139B22514A08798E3404DDEF9519B3CD3A431B" +
	"302B0A6DF25F14374FE1356D6D51C245E485B576625E7EC6F44C42E9" +
	"A637ED6B0BFF5CB6F406B7EDEE386BFB5A899FA5AE9F24117C4B1FE6" +
	"49286651ECE45B3DC2007CB8A163BF0598DA48361C55D39A69163FA8" +
	"FD24CF5F83655D23DCA3AD961C62F356208552BB9ED529077096966D" +
	"670C354E4ABC9804F1746C08CA18217C32905E462E36CE3BE39E772C" +
	"180E86039B2783A2EC07A28FB5C55DF06F4C52C9DE2BCBF695581718" +
	"3995497CEA956AE515D2261898FA051015728E5A8AAAC42DAD33170D" +
	"04507A33A85521ABDF1CBA64ECFB850458DBEF0A8AEA71575D060C7D" +
	"B3970F85A6E1E4C7ABF5AE8CDB0933D71E8C94E04A25619DCEE3D226" +
	"1AD2EE6BF12FFA06D98A0864D87602733EC86A64521F2B18177B200C" +
	"BBE117577A615D6C770988C0BAD946E208E24FA074E5AB3143DB5BFC" +
	"E0FD108E4B82D120A92108011A723C12A787E6D788719A10BDBA5B26" +
	"99C327186AF4E23C1A946834B6150BDA2583E9CA2AD44CE8DBBBC2DB" +
	"04DE8EF92E8EFC141FBECAA6287C59474E6BC05D99B2964FA090C3A2" +
	"233BA186515BE7ED1F612970CEE2D7AFB81BDD762170481CD0069127" +
	"D5B05AA993B4EA988D8FDDC186FFB7DC90A6C08F4DF435C934063199" +
	"FFFFFFFFFFFFFFFF"

var groupN, _ = new(big.Int).SetString(groupHex, 16)
var errInvalidSecret = errors.New("无效的 SRP 客户端临时密钥")

type Challenge struct {
	N, G       *big.Int
	Salt       []byte
	B          *big.Int
	Iterations uint64
	Options    []byte
}

func EncodeIdentity(username string) ([]byte, error) {
	if len(username) > math.MaxUint16 || !utf8.ValidString(username) {
		return nil, errors.New("用户名必须是至多 65535 字节的 UTF-8 字符串")
	}
	body := binary.BigEndian.AppendUint16([]byte{0, 0}, uint16(len(username)))
	body = append(body, username...)
	return append(body, 0, 0, 0), nil
}

type bodyReader struct {
	data []byte
	err  error
}

func (reader *bodyReader) take(size int) []byte {
	if reader.err != nil || size > len(reader.data) {
		reader.err = io.ErrUnexpectedEOF
		return nil
	}
	value := reader.data[:size]
	reader.data = reader.data[size:]
	return value
}

func (reader *bodyReader) field8() []byte {
	prefix := reader.take(1)
	if prefix == nil {
		return nil
	}
	return reader.take(int(prefix[0]))
}

func (reader *bodyReader) field16() []byte {
	prefix := reader.take(2)
	if prefix == nil {
		return nil
	}
	return reader.take(int(binary.BigEndian.Uint16(prefix)))
}

func (reader *bodyReader) finish() error {
	if reader.err != nil {
		return reader.err
	}
	if len(reader.data) != 0 {
		return errors.New("SRP 消息正文有多余字节")
	}
	return nil
}

func ParseChallenge(body []byte) (Challenge, error) {
	reader := bodyReader{data: body}
	reader.take(1) // control 不参与计算。
	modulus := reader.field16()
	generator := reader.field16()
	salt := reader.field8()
	publicB := reader.field16()
	iterations := reader.take(8)
	options := reader.field16()
	if err := reader.finish(); err != nil {
		return Challenge{}, err
	}
	return Challenge{
		N: new(big.Int).SetBytes(modulus), G: new(big.Int).SetBytes(generator),
		Salt: bytes.Clone(salt), B: new(big.Int).SetBytes(publicB),
		Iterations: binary.BigEndian.Uint64(iterations), Options: bytes.Clone(options),
	}, nil
}

func ParseServerProof(body []byte) ([]byte, error) {
	reader := bodyReader{data: body}
	m2 := reader.field8()
	reader.field8()
	reader.field16()
	reader.take(4)
	if err := reader.finish(); err != nil {
		return nil, err
	}
	if len(m2) != sha512.Size {
		return nil, errors.New("SRP 服务端证明长度不正确")
	}
	return bytes.Clone(m2), nil
}

func (ch Challenge) validate() error {
	switch {
	case ch.N == nil || ch.N.Cmp(groupN) != 0 || ch.G == nil || ch.G.Cmp(big.NewInt(5)) != 0:
		return errors.New("不支持的 SRP 群")
	case ch.B == nil || ch.B.Sign() <= 0 || ch.B.BitLen() > groupBytes*8 || new(big.Int).Mod(ch.B, ch.N).Sign() == 0:
		return errors.New("无效的 SRP 服务端公钥")
	case len(ch.Salt) == 0 || len(ch.Salt) > math.MaxUint8:
		return errors.New("无效的 SRP 盐长度")
	case ch.Iterations == 0 || ch.Iterations > MaxIterations:
		return errors.New("无效的 PBKDF2 迭代次数")
	case len(ch.Options) > math.MaxUint16:
		return errors.New("SRP 选项过长")
	}
	return nil
}

func padded(value *big.Int) []byte {
	return value.FillBytes(make([]byte, groupBytes))
}

func digest(parts ...[]byte) []byte {
	hash := sha512.New()
	for _, part := range parts {
		hash.Write(part)
	}
	return hash.Sum(nil)
}

// premasterSecret 只做群运算，不依赖群的位数或哈希算法。
func premasterSecret(N, g, k, x, u, a, B *big.Int) *big.Int {
	verifier := new(big.Int).Exp(g, x, N)
	base := new(big.Int).Mul(k, verifier)
	base.Sub(B, base)
	exponent := new(big.Int).Mul(u, x)
	exponent.Add(a, exponent)
	return new(big.Int).Exp(base, exponent, N)
}

// Client 对应一次认证会话，由调用方串行使用。
type Client struct {
	publicA, options []byte
	sessionKey       []byte
	m1, m2           []byte
}

func NewClient(ch Challenge, password string) (*Client, error) {
	for {
		var secret [64]byte
		if _, err := rand.Read(secret[:]); err != nil {
			return nil, err
		}
		client, err := newClientWithSecret(ch, password, new(big.Int).SetBytes(secret[:]))
		if err != errInvalidSecret {
			return client, err
		}
	}
}

func newClientWithSecret(ch Challenge, password string, a *big.Int) (*Client, error) {
	if err := ch.validate(); err != nil {
		return nil, err
	}
	if a == nil || a.Sign() <= 0 || a.Cmp(ch.N) >= 0 {
		return nil, errInvalidSecret
	}
	A := new(big.Int).Exp(ch.G, a, ch.N)
	if A.Sign() == 0 {
		return nil, errInvalidSecret
	}
	publicA, publicB := padded(A), padded(ch.B)
	u := new(big.Int).SetBytes(digest(publicA, publicB))
	if u.Sign() == 0 {
		return nil, errors.New("无效的 SRP 扰乱参数")
	}
	derived, err := pbkdf2.Key(sha512.New, password, ch.Salt, int(ch.Iterations), 128)
	if err != nil {
		return nil, err
	}
	x := new(big.Int).SetBytes(digest(ch.Salt, digest([]byte(":"), derived)))
	modulus, generator := padded(ch.N), padded(ch.G)
	k := new(big.Int).SetBytes(digest(modulus, generator))
	shared := premasterSecret(ch.N, ch.G, k, x, u, a, ch.B)
	sessionKey := digest(padded(shared))
	groupHash := digest(modulus)
	subtle.XORBytes(groupHash, groupHash, digest(generator))
	m1 := digest(groupHash, digest(), ch.Salt, publicA, publicB, sessionKey)
	return &Client{
		publicA: publicA, options: bytes.Clone(ch.Options), sessionKey: sessionKey,
		m1: m1, m2: digest(publicA, m1, sessionKey),
	}, nil
}

func (client *Client) Proof(clientRandom [16]byte) []byte {
	body := binary.BigEndian.AppendUint16(nil, groupBytes)
	body = append(body, client.publicA...)
	body = append(body, byte(len(client.m1)))
	body = append(body, client.m1...)
	body = binary.BigEndian.AppendUint16(body, uint16(len(client.options)))
	body = append(body, client.options...)
	body = append(body, byte(len(clientRandom)))
	return append(body, clientRandom[:]...)
}

// VerifyServer 只在 M2 校验通过后派生包装密钥；一旦失败，此会话不再接受证明。
func (client *Client) VerifyServer(m2 []byte) ([16]byte, error) {
	if len(client.m2) != sha512.Size || subtle.ConstantTimeCompare(client.m2, m2) != 1 {
		client.m2 = nil
		client.sessionKey = nil
		return [16]byte{}, errors.New("SRP 服务端证明校验失败")
	}
	digest := sha256.Sum256(client.sessionKey)
	return [16]byte(digest[:16]), nil
}
