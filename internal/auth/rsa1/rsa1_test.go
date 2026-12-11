package rsa1

import (
	"bytes"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/Rehtt/ard-view/internal/auth/srp"
)

const testUser = "测试账户"
const testPassword = "仅用于内存测试"

// RFC 5054 附录 A 的 4096 位群。
const testGroupHex = "FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD129024E08" +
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

func serverHash(parts ...[]byte) []byte {
	sum := sha512.Sum512(bytes.Join(parts, nil))
	return sum[:]
}

func pad(value *big.Int) []byte { return value.FillBytes(make([]byte, 512)) }

func field16(value []byte) []byte {
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(value))), value...)
}

func field8(value []byte) []byte { return append([]byte{byte(len(value))}, value...) }

func field32(value []byte) []byte {
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(value))), value...)
}

func serverMessage(body []byte) []byte {
	return field32(append([]byte{0, 0, 0, 2}, field16(field32(body))...))
}

type serverSRP struct {
	modulus, generator, verifier, privateB, publicB *big.Int
	salt, options                                   []byte
}

func newServerSRP(t *testing.T) *serverSRP {
	t.Helper()
	modulus, ok := new(big.Int).SetString(testGroupHex, 16)
	if !ok || modulus.BitLen() != 4096 {
		t.Fatal("测试群参数错误")
	}
	server := &serverSRP{modulus: modulus, generator: big.NewInt(5),
		salt: []byte("test-server-salt"), options: []byte{0, 0x13, 0x80},
		privateB: new(big.Int).SetBytes(serverHash([]byte("测试服务端指数"))),
	}
	derived, err := pbkdf2.Key(sha512.New, testPassword, server.salt, 1000, 128)
	if err != nil {
		t.Fatal(err)
	}
	exponent := new(big.Int).SetBytes(serverHash(server.salt, serverHash([]byte(":"), derived)))
	server.verifier = new(big.Int).Exp(server.generator, exponent, modulus)
	multiplier := new(big.Int).SetBytes(serverHash(pad(modulus), pad(server.generator)))
	publicB := new(big.Int).Mul(multiplier, server.verifier)
	publicB.Add(publicB, new(big.Int).Exp(server.generator, server.privateB, modulus))
	server.publicB = publicB.Mod(publicB, modulus)
	return server
}

func (server *serverSRP) challenge() []byte {
	return serverMessage(bytes.Join([][]byte{
		{0}, field16(append([]byte{0}, pad(server.modulus)...)), field16(server.generator.Bytes()),
		field8(server.salt), field16(pad(server.publicB)), binary.BigEndian.AppendUint64(nil, 1000), field16(server.options),
	}, nil))
}

func (server *serverSRP) proofs(publicA []byte) (m1, m2, sessionKey []byte) {
	publicB := pad(server.publicB)
	scrambler := new(big.Int).SetBytes(serverHash(publicA, publicB))
	base := new(big.Int).Exp(server.verifier, scrambler, server.modulus)
	base.Mul(base, new(big.Int).SetBytes(publicA))
	shared := new(big.Int).Exp(base, server.privateB, server.modulus)
	sessionKey = serverHash(pad(shared))
	groupHash := serverHash(pad(server.modulus))
	for index, value := range serverHash(pad(server.generator)) {
		groupHash[index] ^= value
	}
	m1 = serverHash(groupHash, serverHash(), server.salt, publicA, publicB, sessionKey)
	return m1, serverHash(publicA, m1, sessionKey), sessionKey
}

func send(t *testing.T, conn net.Conn, packet []byte) {
	t.Helper()
	if count, err := conn.Write(packet); err != nil || count != len(packet) {
		t.Fatalf("假 Mac 发送失败：%v", err)
	}
}

func receive(t *testing.T, conn net.Conn, size int) []byte {
	t.Helper()
	packet := make([]byte, size)
	if _, err := io.ReadFull(conn, packet); err != nil {
		t.Fatal(err)
	}
	return packet
}

func readIdentity(t *testing.T, conn net.Conn, key *rsa.PrivateKey) {
	t.Helper()
	packet := receive(t, conn, 654)
	if !bytes.Equal(packet[:14], []byte("\x00\x00\x02\x8a\x01\x00RSA1\x00\x02\x01\x00")) ||
		!bytes.Equal(packet[270:], make([]byte, 384)) {
		t.Fatal("身份封装头部或填充错误")
	}
	plain, err := rsa.DecryptPKCS1v15(nil, key, packet[14:270]) //nolint:staticcheck // 检查 RSA1 指定的填充。
	if err != nil {
		t.Fatal(err)
	}
	identity, err := srp.EncodeIdentity(testUser)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain, field32(identity)) {
		t.Fatal("解密后的身份消息不匹配")
	}
}

func readProof(t *testing.T, conn net.Conn, options []byte) (publicA, m1 []byte) {
	t.Helper()
	packet := receive(t, conn, 4+1076)
	// 只从固定位置取出未知的 A、M1，其余所有字节都必须与独立构造的包一致。
	publicA, m1 = packet[20:532], packet[533:597]
	proof := bytes.Join([][]byte{field16(publicA), field8(m1), field16(options), field8(bytes.Repeat([]byte{0x75}, 16))}, nil)
	envelope := append([]byte("\x01\x00RSA1\x00\x02"), field16(field32(proof))...)
	envelope = append(envelope, make([]byte, 1076-len(envelope))...)
	if !bytes.Equal(packet, field32(envelope)) {
		t.Fatal("客户端证明封装、选项、随机数或填充错误")
	}
	return publicA, m1
}

func TestAuthenticate(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	shortKey, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	server := newServerSRP(t)
	for _, scenario := range []string{"成功", "密码错误", "直接结果", "篡改M2", "再次公钥", "短公钥", "挑战长度错误"} {
		t.Run(scenario, func(t *testing.T) {
			clientConn, serverConn := net.Pipe()
			defer func() { _ = serverConn.Close() }()
			deadline := time.Now().Add(5 * time.Second)
			for _, conn := range []net.Conn{clientConn, serverConn} {
				if err := conn.SetDeadline(deadline); err != nil {
					t.Fatal(err)
				}
			}
			password := testPassword
			if scenario == "密码错误" || scenario == "直接结果" {
				password += "无效"
			}
			type outcome struct {
				result Result
				err    error
			}
			done := make(chan outcome, 1)
			go func() {
				result, err := authenticate(clientConn, testUser, password, bytes.NewReader(bytes.Repeat([]byte{0x75}, 1024)))
				_ = clientConn.Close()
				done <- outcome{result, err}
			}()
			request := make([]byte, 16)
			count, err := serverConn.Read(request)
			if err != nil || string(request[:count]) != "\x21\x00\x00\x00\x0a\x01\x00RSA1\x00\x00\x00\x00" {
				t.Fatal("首次 Write 不是完整的 15 字节公钥请求")
			}
			serverKey := key
			if scenario == "短公钥" {
				serverKey = shortKey
			}
			der, err := x509.MarshalPKIXPublicKey(&serverKey.PublicKey)
			if err != nil {
				t.Fatal(err)
			}
			keyMessage := field32(append(append([]byte{0, 1, 0, 0}, field16(der)...), 0))
			send(t, serverConn, keyMessage)
			var wantWrap [16]byte
			if scenario != "短公钥" {
				readIdentity(t, serverConn, serverKey)
			}
			switch scenario {
			case "短公钥":
				if count, err := serverConn.Read(request); count != 0 || !errors.Is(err, io.EOF) {
					t.Fatal("拒绝短公钥后仍有客户端数据，或未及时返回")
				}
			case "再次公钥":
				send(t, serverConn, keyMessage)
			case "挑战长度错误":
				send(t, serverConn, field32([]byte{0, 0, 0, 2, 0, 11, 0, 0, 0, 6, 1, 2, 3, 4, 5, 6}))
			default:
				send(t, serverConn, server.challenge())
				publicA, gotM1 := readProof(t, serverConn, server.options)
				m1, m2, sessionKey := server.proofs(publicA)
				wrongPassword := password != testPassword
				if bytes.Equal(m1, gotM1) == wrongPassword {
					t.Fatal("服务端 M1 校验结果不符")
				}
				var code uint32
				if wrongPassword {
					code = 1
					if _, err := rand.Read(m2); err != nil {
						t.Fatal(err)
					}
				}
				if scenario == "篡改M2" {
					m2[0] ^= 1
				}
				if scenario != "直接结果" {
					body := bytes.Join([][]byte{field8(m2), field8(make([]byte, 16)), field16(nil), {0, 0, 0, 0}}, nil)
					send(t, serverConn, serverMessage(body))
				}
				send(t, serverConn, binary.BigEndian.AppendUint32(nil, code))
				sum := sha256.Sum256(sessionKey)
				copy(wantWrap[:], sum[:16])
			}
			got := <-done
			if scenario != "成功" && got.result != (Result{}) {
				t.Fatal("失败时返回了非空结果")
			}
			switch scenario {
			case "成功":
				if got.err != nil || got.result.WrapKey != wantWrap || got.result.ServerKeySHA256 != sha256.Sum256(der) {
					t.Fatalf("密钥或公钥指纹不符：%v", got.err)
				}
			case "密码错误", "直接结果":
				var refused *RejectedError
				if !errors.As(got.err, &refused) || refused.Code != 1 {
					t.Fatalf("预期结果码 1：%v", got.err)
				}
			case "篡改M2":
				if !errors.Is(got.err, ErrServerProof) {
					t.Fatalf("预期 M2 校验错误：%v", got.err)
				}
			default:
				want := map[string]string{"再次公钥": "Mac 无法解密身份封装", "短公钥": "2048", "挑战长度错误": "00000002000b00000006010203040506"}[scenario]
				if got.err == nil || !strings.Contains(got.err.Error(), want) {
					t.Fatalf("预期错误包含 %q，实际 %v", want, got.err)
				}
			}
		})
	}
}

func TestServerLengths(t *testing.T) {
	if _, err := readMessage(bytes.NewReader([]byte{0xff, 0xff, 0xff, 0xff})); err == nil || !strings.Contains(err.Error(), "64 KiB") {
		t.Fatal("未拒绝超长的网络消息")
	}
	for _, message := range [][]byte{{1, 2, 3}, {0, 0, 0, 2, 0, 4, 0xff, 0xff, 0xff, 0xff}} {
		if _, err := srpBody(message); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%x", message)) {
			t.Fatal("分段长度错误缺少头部诊断")
		}
	}
}
