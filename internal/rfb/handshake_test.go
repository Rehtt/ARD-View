package rfb

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func handshakeWithServer(t *testing.T, version string, response []byte) ([]byte, error) {
	t.Helper()
	client, server := net.Pipe()
	t.Cleanup(func() { _ = server.Close() })
	deadline := time.Now().Add(5 * time.Second)
	if err := client.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := server.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	var types []byte
	var handshakeErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		types, handshakeErr = Handshake(client)
		if err := client.Close(); err != nil {
			t.Errorf("关闭客户端：%v", err)
		}
	}()
	if _, err := io.WriteString(server, version); err != nil {
		t.Fatal(err)
	}
	if response == nil {
		var unexpected [1]byte
		if count, err := server.Read(unexpected[:]); count != 0 || err != io.EOF {
			t.Fatalf("版本不匹配后应直接断开，收到 %x，错误 %v", unexpected[:count], err)
		}
	} else {
		var reply [12]byte
		if _, err := io.ReadFull(server, reply[:]); err != nil {
			t.Fatal(err)
		}
		if string(reply[:]) != "RFB 003.889\n" {
			t.Fatalf("客户端版本串不符：%q", reply[:])
		}
		if _, err := server.Write(response); err != nil {
			t.Fatal(err)
		}
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	<-done
	return types, handshakeErr
}

func TestHandshake(t *testing.T) {
	types, err := handshakeWithServer(t, "RFB 003.889\n", []byte{4, 0x1e, 0x21, 0x24, 0x23})
	if err != nil || !bytes.Equal(types, []byte{30, 33, 36, 35}) {
		t.Fatalf("认证类型：%v，错误：%v", types, err)
	}
}

func TestHandshakeRefused(t *testing.T) {
	const reason = "屏幕共享暂不可用"
	response := binary.BigEndian.AppendUint32([]byte{0}, uint32(len(reason)))
	_, err := handshakeWithServer(t, "RFB 003.889\n", append(response, reason...))
	var refused *RefusedError
	if !errors.As(err, &refused) || refused.Reason != reason || !strings.Contains(err.Error(), reason) {
		t.Fatalf("期望拒绝原因 %q，实际错误：%v", reason, err)
	}
}

func TestHandshakeWrongVersion(t *testing.T) {
	_, err := handshakeWithServer(t, "RFB 003.008\n", nil)
	if err == nil || !strings.Contains(err.Error(), "RFB 003.008") {
		t.Fatalf("期望错误包含收到的版本，实际错误：%v", err)
	}
}

func TestHandshakeTruncatedList(t *testing.T) {
	_, err := handshakeWithServer(t, "RFB 003.889\n", []byte{4, 0x1e, 0x21})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("期望 io.ErrUnexpectedEOF，实际错误：%v", err)
	}
}
