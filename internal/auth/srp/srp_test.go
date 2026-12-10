package srp

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"math"
	"math/big"
	"strings"
	"testing"
)

// RFC 5054 附录 B：只验证群运算，不使用其中的 SHA-1。
const (
	rfcN = "EEAF0AB9ADB38DD69C33F80AFA8FC5E86072618775FF3C0B9EA2314C9C256576" +
		"D674DF7496EA81D3383B4813D692C6E0E0D5D8E250B98BE48E495C1D6089DAD1" +
		"5DC7D7B46154D6B6CE8EF4AD69B15D4982559B297BCF1885C529F566660E57EC" +
		"68EDBC3C05726CC02FD4CBF4976EAA9AFD5138FE8376435B9FC61D2FC0EB06E3"
	rfcK       = "7556AA045AEF2CDD07ABAF0F665C3E818913186F"
	rfcX       = "94B7555AABE9127CC58CCF4993DB6CF84D16C124"
	rfcSecret  = "60975527035CF2AD1989806F0407210BC81EDC04E2762A56AFD529DDDA2D4393"
	rfcPublicB = "BD0C61512C692C0CB6D041FA01BB152D4916A1E77AF46AE105393011BAF38964" +
		"DC46A0670DD125B95A981652236F99D9B681CBF87837EC996C6DA04453728610" +
		"D0C6DDB58B318885D7D82C7F8DEB75CE7BD4FBAA37089E6F9C6059F388838E7A" +
		"00030B331EB76840910440B1B27AAEAEEB4012B7D7665238A8E3FB004B117B58"
	rfcU         = "CE38B9593487DA98554ED47D70A7AE5F462EF019"
	rfcPremaster = "B0DC82BABCF30674AE450C0287745E7990A3381F63B387AAF271A10D233861E3" +
		"59B48220F7C4693C9AE12B0A6F67809F0876E2D013800D6C41BB59B6D5979B5C" +
		"00A172B4A2A5903A0BDCAF8A709585EB2AFAFA8F3499B200210DCC1F10EB3394" +
		"3CD67FC88A2F39A4BE5BEC4EC0A3212DC346D7E474B29EDE8A469FFECA686E5A"
)

// Apple 固定向量由独立实现生成，A 的首字节为零。
const (
	vectorPassword   = "pässwörd"
	vectorIterations = 1000
	vectorSalt       = "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
	vectorSecret     = "4420dd908104291ccae331fa30ebbd5dee590d09de905be545a3d5e9c4d4b98c" +
		"eea83ff9525bfb82cbfde31ef825ee371274c4700412cec91c568815fb0cb188"
	vectorA = "00cc91bfebd4dafcbfad60c1f2645fe6468d805f27641fcf28be97336a575d0b" +
		"c4d8f56d7dffbf3f1337b233f61611870b5f057c9e168a5c5acc6fcdd601fd9f" +
		"51521ab99e1112f84c487b088ff8839041c93e5584f69d0eef8c2c4d5fae9d05" +
		"b82dc3f3c8e4b42d8b8b65c88685469881bbe70505a22567d4786752bf309d42" +
		"59e37c42acd2b9ee7e284ba01d700c72e6c1442044856c5cef322f20d7873bf3" +
		"a1996940ac577f1861a03efd75211e0a235668442c284ed81e3e48b9a63f4f3b" +
		"31232a04c660293f93133fff206fa1532ad6fd1bd66a2de675098c0366741d01" +
		"78093012c2841d2a8ac75c68851f1f67d5112e46f5f0502af8c714f0e46f0d0f" +
		"1f94ff7c066f331e1ac61e6d9fe8b544bdd3cf74f16b0891df405eb849e498a4" +
		"07e029e377338d7f588713de59aedb8ce64b63c582ef9a2d154da0999010a320" +
		"72d66b938f4b380277daf2c3d0e32d21a9b888fbf9e0cfcc7bde40c5849c7607" +
		"478d109bae21d3f81a17f46aaa9e2e15304313e3752be09bf3fb4dfb8f8285fe" +
		"91dfb115e43ece2b77efa34bbbdaf700bdd08d51c36d5523298ff91f6e43154d" +
		"a80dbae0612c5e4db3a5ab1d5a35bdedaf60ac9f938724b8f99681be2bfbec6d" +
		"c2ced121136d132bbfa1a2cd8781cb265d48ed71972e9fe2bb6b98495dacea35" +
		"7168c33fd983e20fd82123ae87e14036bfcbedb7b82e8bba72d707932a53d59d"
	vectorB = "96427ed96532c67b7469e5a7388b1f97dbf1a96c36212514a732b6b30d3fa20d" +
		"1fd5277d6671127a98993f506cd2f0bcc70f081f396be00a0b01cde9e65878e4" +
		"7aa1dd11c449e7e2a74d487b8c1f6f73a987d303a38bc4d6dcdf02cc2b3df2c5" +
		"2e80ef969646cb91a4b38e2b4da034d3a59636757f218673324049ffbc89a952" +
		"fb049866cc9b634d89b6bb113e167c721db0c221114663acf54bad8bd6fa142b" +
		"015875b563f2577e853b4d5ed9886e0107293aec521c964257f96e1c025c5fcf" +
		"1b3b5559e66a2aad02b3db9bfd086cfa420f5cccee885d06328f18c350e3e88b" +
		"375e8c9faf14bf03d7e2cbf1d70020336aea7408e4aa786d51ec698bb195eb2a" +
		"1bf77dea65cdd8ea77d77fd4d3f129c72d6c759aed5beb62b040f38bc7914fbe" +
		"2848c6a9f19f1725dde42fc50d1e9324274c83788a3a84688624a315844bd163" +
		"6ef008c0f42c164e7b9d2dfa725c4231abcc63703ea3a5d412871f5de9935ac9" +
		"d7f3416d002be2ffeb811d6c4ddb2d3a39a60fae2ee2ea043bc3fbb6dd49d238" +
		"4f190c5a1057f22e5eae5b4b9161e39855ee5c4357021f54be9a18f8dca9cec6" +
		"0f34f8627e897493faadcdf23088fff3c54dac069d491a7aea4fa98dc757f9b9" +
		"80b1ef894bffac1b4acd7bdbfe1afd97a9689b7a62c0258692c77707005c988c" +
		"a438862074d86f9e8a3ee38e6b9204e26dffb82162e8376752f4b1020ac8f506"
	vectorK = "98e472e4025825df4d72ba5fb3592d90820da87361613c6d9ae7ff1af3ed7ed7" +
		"33248e2accfed5b19c07730cc962e2f7a71a096c98ae92438fb53649f1740295"
	vectorM1 = "c7b49d7bcbcca1f17b3ac6c27513d0e40c45fee69a0c30f4fceedbbf52837e8b" +
		"2cb004a3f4367f79dffd1b873a0eba453f731daa31f93cc15ac9e8c4adf2d068"
	vectorM2 = "058e6f2fbe096c0953326e7fd394fe57e5b523a7292dc5ad2d3e6b85d25ccad7" +
		"98365f5c0b485eebaa00805dae26cdb2e0e1c11b26fbed0586d4a8ae104d4e1e"
	vectorWrap = "779995a3d17eb827a42cb9f974798916"
)

func hexBytes(t *testing.T, value string) []byte {
	t.Helper()
	decoded, err := hex.DecodeString(value)
	if err != nil {
		t.Fatal(err)
	}
	return decoded
}

func hexInt(t *testing.T, value string) *big.Int {
	t.Helper()
	decoded, ok := new(big.Int).SetString(value, 16)
	if !ok {
		t.Fatal("测试向量不是十六进制整数")
	}
	return decoded
}

func TestRFC5054Premaster(t *testing.T) {
	shared := premasterSecret(hexInt(t, rfcN), big.NewInt(2), hexInt(t, rfcK), hexInt(t, rfcX),
		hexInt(t, rfcU), hexInt(t, rfcSecret), hexInt(t, rfcPublicB))
	if shared.Cmp(hexInt(t, rfcPremaster)) != 0 {
		t.Fatal("预主密钥与 RFC 5054 附录 B 不符")
	}
}

func vectorChallenge(t *testing.T) Challenge {
	t.Helper()
	return Challenge{N: hexInt(t, groupHex), G: big.NewInt(5), Salt: hexBytes(t, vectorSalt),
		B: hexInt(t, vectorB), Iterations: vectorIterations, Options: []byte{0x80, 0, 0xff}}
}

func vectorClient(t *testing.T) *Client {
	t.Helper()
	client, err := newClientWithSecret(vectorChallenge(t), vectorPassword, hexInt(t, vectorSecret))
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestAppleVector(t *testing.T) {
	client := vectorClient(t)
	if !bytes.Equal(client.publicA, hexBytes(t, vectorA)) {
		t.Fatal("补齐后的 A 与向量不符")
	}
	if !bytes.Equal(client.sessionKey, hexBytes(t, vectorK)) {
		t.Fatal("K 与向量不符")
	}
	if !bytes.Equal(client.m1, hexBytes(t, vectorM1)) {
		t.Fatal("M1 与向量不符")
	}
	wrap, err := client.VerifyServer(hexBytes(t, vectorM2))
	if err != nil || !bytes.Equal(wrap[:], hexBytes(t, vectorWrap)) {
		t.Fatalf("M2 校验或包装密钥与向量不符：%v", err)
	}
}

func TestVerifyFailureIsPermanent(t *testing.T) {
	client := vectorClient(t)
	correct := hexBytes(t, vectorM2)
	wrong := bytes.Clone(correct)
	wrong[0] ^= 1
	for _, proof := range [][]byte{wrong, correct, nil} {
		if wrap, err := client.VerifyServer(proof); err == nil || wrap != [16]byte{} {
			t.Fatal("M2 错误后仍通过校验或返回了密钥")
		}
	}
}

func TestNewClient(t *testing.T) {
	client, err := NewClient(vectorChallenge(t), vectorPassword)
	if err != nil {
		t.Fatal(err)
	}
	public := new(big.Int).SetBytes(client.publicA)
	if len(client.publicA) != 512 || public.Sign() == 0 || public.Cmp(groupN) >= 0 {
		t.Fatal("随机生成的公钥无效")
	}
}

func TestRejectChallenge(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*Challenge)
	}{
		{"换群", func(ch *Challenge) { ch.N = big.NewInt(37) }},
		{"换生成元", func(ch *Challenge) { ch.G = big.NewInt(2) }},
		{"公钥为零", func(ch *Challenge) { ch.B = big.NewInt(0) }},
		{"公钥为N", func(ch *Challenge) { ch.B = ch.N }},
		{"公钥过宽", func(ch *Challenge) { ch.B = new(big.Int).Lsh(big.NewInt(1), 4096) }},
		{"空盐", func(ch *Challenge) { ch.Salt = nil }},
		{"迭代为零", func(ch *Challenge) { ch.Iterations = 0 }},
		{"迭代过多", func(ch *Challenge) { ch.Iterations = MaxIterations + 1 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			ch := vectorChallenge(t)
			test.change(&ch)
			if client, err := NewClient(ch, vectorPassword); err == nil || client != nil {
				t.Fatal("接受了无效挑战")
			}
		})
	}
}

func TestRejectSecret(t *testing.T) {
	ch := vectorChallenge(t)
	for _, secret := range []*big.Int{nil, big.NewInt(-1), big.NewInt(0), ch.N} {
		if _, err := newClientWithSecret(ch, vectorPassword, secret); err == nil {
			t.Fatal("接受了无效的临时密钥")
		}
	}
}

func TestIdentity(t *testing.T) {
	body, err := EncodeIdentity("bob")
	if err != nil || !bytes.Equal(body, hexBytes(t, "00000003626f62000000")) {
		t.Fatal("身份正文不符")
	}
	name := strings.Repeat("名", math.MaxUint16/3)
	body, err = EncodeIdentity(name)
	if err != nil || binary.BigEndian.Uint16(body[2:4]) != math.MaxUint16 {
		t.Fatal("未按 UTF-8 字节数编码最大长度的用户名")
	}
	if _, err := EncodeIdentity(name + "a"); err == nil {
		t.Fatal("接受了过长的用户名")
	}
}

func appendField16(body, value []byte) []byte {
	body = binary.BigEndian.AppendUint16(body, uint16(len(value)))
	return append(body, value...)
}

func TestChallengeBody(t *testing.T) {
	want := vectorChallenge(t)
	body := appendField16([]byte{0xf1}, append([]byte{0}, want.N.Bytes()...))
	body = appendField16(body, []byte{0, 5})
	body = append(body, byte(len(want.Salt)))
	body = append(body, want.Salt...)
	body = appendField16(body, append([]byte{0, 0}, want.B.Bytes()...))
	body = binary.BigEndian.AppendUint64(body, want.Iterations)
	body = appendField16(body, want.Options)
	got, err := ParseChallenge(body)
	if err != nil {
		t.Fatal(err)
	}
	if got.N.Cmp(want.N) != 0 || got.G.Cmp(want.G) != 0 || got.B.Cmp(want.B) != 0 ||
		got.Iterations != want.Iterations || !bytes.Equal(got.Salt, want.Salt) || !bytes.Equal(got.Options, want.Options) {
		t.Fatal("挑战正文解析不符")
	}
	for size := range len(body) {
		if _, err := ParseChallenge(body[:size]); err == nil {
			t.Fatalf("接受了截断到 %d 字节的挑战", size)
		}
	}
	if _, err := ParseChallenge(append(body, 0)); err == nil {
		t.Fatal("忽略了挑战的尾部字节")
	}
}

func TestClientProofBody(t *testing.T) {
	random := [16]byte{0: 0x12, 7: 0x34, 15: 0x56}
	body := vectorClient(t).Proof(random)
	reader := bodyReader{data: body}
	public, m1 := reader.field16(), reader.field8()
	options, nonce := reader.field16(), reader.field8()
	if err := reader.finish(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(public, hexBytes(t, vectorA)) || !bytes.Equal(m1, hexBytes(t, vectorM1)) ||
		!bytes.Equal(options, vectorChallenge(t).Options) || !bytes.Equal(nonce, random[:]) {
		t.Fatal("客户端证明正文不符")
	}
}

func TestServerProofBody(t *testing.T) {
	want := hexBytes(t, vectorM2)
	body := append([]byte{64}, want...)
	body = append(body, 3, 1, 2, 3)
	body = appendField16(body, []byte("任意"))
	body = binary.BigEndian.AppendUint32(body, 0x12345678)
	got, err := ParseServerProof(body)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("服务端证明正文解析不符")
	}
	for size := range len(body) {
		if _, err := ParseServerProof(body[:size]); err == nil {
			t.Fatalf("接受了截断到 %d 字节的服务端证明", size)
		}
	}
	if _, err := ParseServerProof(append(body, 0)); err == nil {
		t.Fatal("忽略了服务端证明的尾部字节")
	}
}
