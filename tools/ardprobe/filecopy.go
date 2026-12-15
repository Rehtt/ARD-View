package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Rehtt/ard-view/internal/session"
)

// 0x22 探针只操作这些固定的远端临时路径，不提供任意远端路径参数。
const (
	fileCopyProbeDir  = "/private/tmp"
	fileCopyProbeName = "ard-0x22-probe.txt"
	fileCopyProbePath = fileCopyProbeDir + "/" + fileCopyProbeName

	fileCopyOverwriteDir     = "/private/tmp"
	fileCopyOverwriteName    = "ard-0x22-overwrite-probe.txt"
	fileCopyOverwritePath    = fileCopyOverwriteDir + "/" + fileCopyOverwriteName
	fileCopyOverwritePattern = fileCopyOverwriteDir + "/ard-0x22-overwrite-probe*"

	fileCopyMkdirName      = "ard-0x22-probe-dir"
	fileCopyMkdirPath      = fileCopyProbeDir + "/" + fileCopyMkdirName
	fileCopyMkdirChildName = "child.txt"
	fileCopyMkdirChildPath = fileCopyMkdirPath + "/" + fileCopyMkdirChildName

	fileCopyChunkSize     = 65536
	fileCopyAttrMode      = uint16(0o100644)
	fileCopyDirMode       = uint16(0o040755)
	fileCopyItemTypeFile  = byte(0x01)
	fileCopyItemTypeDir   = byte(0x02)
	fileCopyHexLimit      = 64
	fileCopyReadTextLimit = 512
)

// 0x22 消息的 kind。
const (
	fileCopyKindStartFileSend    = 1
	fileCopyKindStartFileReceive = 2
	fileCopyKindStat             = 100
	fileCopyKindAttributes       = 101
	fileCopyKindData             = 102
	fileCopyKindEnd              = 104
	fileCopyKindStatus           = 200
)

func checkFileCopyFlags(readOnly, probe, overwrite, mkdir bool, timeout time.Duration, user, snapshot string, pasteboard time.Duration, hp, adaptive, click bool) error {
	modes := []struct {
		name string
		on   bool
	}{
		{"-filecopy-probe", probe},
		{"-filecopy-read-only", readOnly},
		{"-filecopy-overwrite", overwrite},
		{"-filecopy-mkdir", mkdir},
	}
	var active []string
	for _, m := range modes {
		if m.on {
			active = append(active, m.name)
		}
	}
	if len(active) == 0 {
		return nil
	}
	if len(active) > 1 {
		return fmt.Errorf("%s 与 %s 不能同用", active[0], active[1])
	}
	mode := active[0]
	if timeout <= 0 {
		return errors.New("-filecopy-timeout 必须大于零")
	}
	if user == "" || snapshot != "" || pasteboard > 0 || hp || adaptive || click {
		return fmt.Errorf("%s 需要 -user，且不能与 -snapshot、-pasteboard、-hp、-adaptive、-click 或其他 -filecopy-* 模式同用", mode)
	}
	return nil
}

func fileCopyKindName(kind uint16) string {
	switch kind {
	case fileCopyKindStartFileSend:
		return "StartFileSend"
	case fileCopyKindStartFileReceive:
		return "StartFileReceive"
	case fileCopyKindStat:
		return "Stat"
	case fileCopyKindAttributes:
		return "Attributes"
	case fileCopyKindData:
		return "Data"
	case fileCopyKindEnd:
		return "End"
	default:
		return "未知"
	}
}

func fileCopyPathPayload(path string) []byte {
	payload := binary.BigEndian.AppendUint32(nil, 4)
	payload = binary.BigEndian.AppendUint16(payload, uint16(len(path)))
	return append(payload, path...)
}

func fileCopyStartSend(path string) session.FileCopyMessage {
	return session.FileCopyMessage{
		Sub: 0x02, Ver: 1, Kind: fileCopyKindStartFileSend, SID: 2, Arg: 1,
		Payload: fileCopyPathPayload(path),
	}
}

func fileCopyStartReceive(dir string) session.FileCopyMessage {
	payload := append(fileCopyPathPayload(dir), 0)
	return session.FileCopyMessage{
		Sub: 0x02, Ver: 1, Kind: fileCopyKindStartFileReceive, SID: 2, Arg: 1,
		Payload: payload,
	}
}

func fileCopyStatMessage(size int) session.FileCopyMessage {
	payload := make([]byte, 48)
	binary.BigEndian.PutUint32(payload[8:], uint32(size))
	binary.BigEndian.PutUint32(payload[16:], uint32(size))
	binary.BigEndian.PutUint32(payload[24:], 1)
	return session.FileCopyMessage{
		Sub: 0, Ver: 1, Kind: fileCopyKindStat, SID: 2, Arg: 1, Payload: payload,
	}
}

func fileCopyAttributesMessage(name string, size int, itemType byte, mode uint16) session.FileCopyMessage {
	payload := make([]byte, 100+len(name))
	binary.BigEndian.PutUint32(payload[42:], uint32(size))
	binary.BigEndian.PutUint16(payload[0x5a:], mode)
	binary.BigEndian.PutUint16(payload[0x60:], uint16(len(name)))
	copy(payload[0x64:], name)
	return session.FileCopyMessage{
		Sub: 0, Ver: 1, Kind: fileCopyKindAttributes, SID: 2,
		Arg: uint32(itemType) << 24, Payload: payload,
	}
}

func fileCopyDataMessage(chunk []byte) session.FileCopyMessage {
	return session.FileCopyMessage{
		Sub: 0, Ver: 1, Kind: fileCopyKindData, SID: 2, Arg: uint32(len(chunk)), Payload: chunk,
	}
}

func fileCopyEndMessage() session.FileCopyMessage {
	return session.FileCopyMessage{Sub: 0, Ver: 1, Kind: fileCopyKindEnd, SID: 2, Arg: 0}
}

// fileCopyUploadMessages 按上传协议构造完整消息序列：StartFileReceive、Stat、Attributes、数据块、End。
func fileCopyUploadMessages(dir string, content []byte, name string) []session.FileCopyMessage {
	msgs := make([]session.FileCopyMessage, 0, 4+(len(content)+fileCopyChunkSize-1)/fileCopyChunkSize)
	msgs = append(msgs,
		fileCopyStartReceive(dir),
		fileCopyStatMessage(len(content)),
		fileCopyAttributesMessage(name, len(content), fileCopyItemTypeFile, fileCopyAttrMode),
	)
	for offset := 0; offset < len(content); offset += fileCopyChunkSize {
		end := min(offset+fileCopyChunkSize, len(content))
		msgs = append(msgs, fileCopyDataMessage(content[offset:end]))
	}
	msgs = append(msgs, fileCopyEndMessage())
	return msgs
}

// fileCopyDirectoryMessages 构造创建目录的消息序列：StartFileReceive、Attributes（目录）、End，不发 Data。
func fileCopyDirectoryMessages(parentDir, name string) []session.FileCopyMessage {
	return []session.FileCopyMessage{
		fileCopyStartReceive(parentDir),
		fileCopyAttributesMessage(name, 0, fileCopyItemTypeDir, fileCopyDirMode),
		fileCopyEndMessage(),
	}
}

func fileCopyOverwriteContent(round int, now time.Time) []byte {
	marker := "A"
	switch round {
	case 1:
	case 2:
		marker = "B"
	default:
		marker = fmt.Sprintf("R%d", round)
	}
	return []byte(fmt.Sprintf("ARD 0x22 overwrite probe round %d marker %s %s\n",
		round, marker, now.UTC().Format(time.RFC3339Nano)))
}

func fileCopyMkdirContent(stage string, now time.Time) []byte {
	return []byte(fmt.Sprintf("ARD 0x22 mkdir probe %s %s\n",
		stage, now.UTC().Format(time.RFC3339Nano)))
}

func fileCopyProbeContent(now time.Time) []byte {
	return []byte("ARD 0x22 probe " + now.UTC().Format(time.RFC3339Nano) + "\n" +
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n")
}

func fileCopyMessageLine(prefix string, m session.FileCopyMessage) string {
	return fmt.Sprintf("%s 0x22：kind=%d（%s），sub=%d，ver=%d，sid=%d，arg=%d，payload %d 字节",
		prefix, m.Kind, fileCopyKindName(m.Kind), m.Sub, m.Ver, m.SID, m.Arg, len(m.Payload))
}

func printFileCopyMessage(out io.Writer, prefix string, m session.FileCopyMessage) error {
	if _, err := fmt.Fprintln(out, fileCopyMessageLine(prefix, m)); err != nil {
		return err
	}
	if len(m.Payload) > 0 {
		n := min(fileCopyHexLimit, len(m.Payload))
		if _, err := fmt.Fprintf(out, "  payload 前 %d 字节 hex=%x\n", n, m.Payload[:n]); err != nil {
			return err
		}
	}
	return nil
}

func fileCopyTimeout(err error) bool {
	var netErr net.Error
	return errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout())
}

// readFileCopyResponses 打印上传阶段收到的 0x22 响应，直到读超时（视为正常）。
func readFileCopyResponses(next func() (session.Update, error), out io.Writer) error {
	for {
		update, err := next()
		if err != nil {
			if fileCopyTimeout(err) {
				return nil
			}
			return err
		}
		for _, m := range update.FileCopy {
			if err := printFileCopyMessage(out, "收到", m); err != nil {
				return err
			}
		}
	}
}

// fileCopyDownload 聚合回读阶段收到的文件数据。
type fileCopyDownload struct {
	Data []byte
	Done bool
}

func (d *fileCopyDownload) handle(update session.Update, out io.Writer) error {
	for _, m := range update.FileCopy {
		if err := printFileCopyMessage(out, "收到", m); err != nil {
			return err
		}
		switch m.Kind {
		case fileCopyKindData:
			d.Data = append(d.Data, m.Payload...)
		case fileCopyKindEnd:
			d.Done = true
		}
	}
	return nil
}

// readFileCopyDownload 读取回读阶段的消息，遇到 kind 104 结束；超时返回明确错误。
func readFileCopyDownload(next func() (session.Update, error), out io.Writer) (*fileCopyDownload, error) {
	d := &fileCopyDownload{}
	for {
		update, err := next()
		if err != nil {
			if fileCopyTimeout(err) {
				if len(d.Data) > 0 {
					if _, printErr := fmt.Fprintf(out, "回读超时，已收到 %d 字节\n", len(d.Data)); printErr != nil {
						return d, printErr
					}
				}
				return d, fmt.Errorf("等待文件回读结束超时（已收到 %d 字节）：%w", len(d.Data), err)
			}
			return d, err
		}
		if err := d.handle(update, out); err != nil {
			return d, err
		}
		if d.Done {
			return d, nil
		}
	}
}

func verifyFileCopyContent(upload, downloaded []byte, out io.Writer) error {
	uploadSum := sha256.Sum256(upload)
	downloadSum := sha256.Sum256(downloaded)
	if _, err := fmt.Fprintf(out, "上传 SHA-256：%x\n回读 SHA-256：%x\n", uploadSum[:], downloadSum[:]); err != nil {
		return err
	}
	if uploadSum != downloadSum {
		return fmt.Errorf("回读内容 SHA-256 不一致：上传 %d 字节，回读 %d 字节", len(upload), len(downloaded))
	}
	_, err := fmt.Fprintf(out, "校验通过：回读 %d 字节与上传内容一致，可自行删除远端文件 %s\n", len(downloaded), fileCopyProbePath)
	return err
}

func printableFileCopyText(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	for _, r := range string(data) {
		if r != '\n' && r != '\r' && r != '\t' && !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// printFileCopyReadResult 打印只读模式读到的字节数、SHA-256，以及前 512 字节文本或 hex 摘要。
func printFileCopyReadResult(data []byte, out io.Writer) error {
	sum := sha256.Sum256(data)
	if _, err := fmt.Fprintf(out, "读回 %d 字节\n回读 SHA-256：%x\n", len(data), sum[:]); err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	prefix := data[:min(fileCopyReadTextLimit, len(data))]
	if printableFileCopyText(prefix) {
		_, err := fmt.Fprintf(out, "前 %d 字节 UTF-8 文本：\n%s\n", len(prefix), prefix)
		return err
	}
	_, err := fmt.Fprintf(out, "前 %d 字节 hex=%x\n", len(prefix), prefix)
	return err
}

// fileCopySession 登录并打印 ServerInit 与 Accepts(0x22)；服务端不接受时返回错误。
func fileCopySession(conn net.Conn, user string, out io.Writer) (*session.Session, error) {
	password, err := readPassword()
	if err != nil {
		return nil, err
	}
	sess, err := session.ConnectWith(conn, user, password, session.Options{})
	if err != nil {
		return nil, err
	}
	info := sess.ServerInit()
	if _, err := fmt.Fprintf(out, "ServerInit：%d×%d，flags 0x%x，commands=%x，Accepts(0x22)=%t\n",
		info.Width, info.Height, info.Flags, info.Commands[:], info.Accepts(0x22)); err != nil {
		return nil, err
	}
	if !info.Accepts(0x22) {
		if _, err := fmt.Fprintf(out, "服务端不接受文件传输消息 0x22（commands=%x）\n", info.Commands[:]); err != nil {
			return nil, err
		}
		return nil, errors.New("服务端不接受文件传输消息 0x22")
	}
	return sess, nil
}

// probeFileCopyReadOnly 只读验证 0x22：读取固定临时文件并打印大小、哈希和内容摘要，不上传也不比对。
func probeFileCopyReadOnly(conn net.Conn, user string, wait time.Duration, out io.Writer) error {
	sess, err := fileCopySession(conn, user, out)
	if err != nil {
		return err
	}
	if err := conn.SetDeadline(time.Now().Add(wait)); err != nil {
		return fmt.Errorf("设置回读阶段超时：%w", err)
	}
	start := fileCopyStartSend(fileCopyProbePath)
	if err := sess.SendFileCopy(start); err != nil {
		return fmt.Errorf("发送 0x22 回读请求：%w", err)
	}
	if _, err := fmt.Fprintln(out, fileCopyMessageLine("发送", start)); err != nil {
		return err
	}
	downloaded, err := readFileCopyDownload(sess.ReadUpdate, out)
	if err != nil {
		return err
	}
	return printFileCopyReadResult(downloaded.Data, out)
}

// probeFileCopy 正常登录后验证 0x22 文件传输：上传固定内容到固定临时文件，再回读比对 SHA-256。
func probeFileCopy(conn net.Conn, user string, wait time.Duration, out io.Writer) error {
	sess, err := fileCopySession(conn, user, out)
	if err != nil {
		return err
	}

	content := fileCopyProbeContent(time.Now())
	if err := conn.SetDeadline(time.Now().Add(wait)); err != nil {
		return fmt.Errorf("设置上传阶段超时：%w", err)
	}
	for _, m := range fileCopyUploadMessages(fileCopyProbeDir, content, fileCopyProbeName) {
		if err := sess.SendFileCopy(m); err != nil {
			return fmt.Errorf("发送 0x22 上传消息：%w", err)
		}
		if _, err := fmt.Fprintln(out, fileCopyMessageLine("发送", m)); err != nil {
			return err
		}
	}
	if err := readFileCopyResponses(sess.ReadUpdate, out); err != nil {
		return fmt.Errorf("读取上传响应：%w", err)
	}

	if err := conn.SetDeadline(time.Now().Add(wait)); err != nil {
		return fmt.Errorf("设置回读阶段超时：%w", err)
	}
	start := fileCopyStartSend(fileCopyProbePath)
	if err := sess.SendFileCopy(start); err != nil {
		return fmt.Errorf("发送 0x22 回读请求：%w", err)
	}
	if _, err := fmt.Fprintln(out, fileCopyMessageLine("发送", start)); err != nil {
		return err
	}
	downloaded, err := readFileCopyDownload(sess.ReadUpdate, out)
	if err != nil {
		return err
	}
	return verifyFileCopyContent(content, downloaded.Data, out)
}

func writeFileCopyf(out io.Writer, format string, args ...any) error {
	_, err := fmt.Fprintf(out, format, args...)
	return err
}

// fileCopyStatus 是 kind=200 上传完成状态的解码结果。
type fileCopyStatus struct {
	ErrorCode  uint16 // arg 高 16 位
	NameLength uint16 // arg 低 16 位，不含末尾 NUL
	Name       string // payload 中文件名，去掉末尾 NUL
	Valid      bool   // name length 与 payload 边界、末尾 NUL 均符合约定
	Warning    string
}

func decodeFileCopyStatus(m session.FileCopyMessage) fileCopyStatus {
	s := fileCopyStatus{
		ErrorCode:  uint16(m.Arg >> 16),
		NameLength: uint16(m.Arg & 0xffff),
	}
	payload := m.Payload
	n := int(s.NameLength)
	if n > len(payload) {
		s.Warning = fmt.Sprintf("文件名长度 %d 超过 payload 长度 %d", n, len(payload))
		return s
	}
	s.Name = string(payload[:n])
	if n >= len(payload) {
		s.Warning = fmt.Sprintf("payload 长度 %d 缺少末尾 NUL", len(payload))
		return s
	}
	if payload[n] != 0 {
		s.Warning = fmt.Sprintf("payload 第 %d 字节不是 NUL（0x%02x）", n, payload[n])
		return s
	}
	if len(payload) != n+1 {
		s.Warning = fmt.Sprintf("payload 在末尾 NUL 后还有 %d 字节", len(payload)-n-1)
		return s
	}
	s.Valid = true
	return s
}

func validFileCopyName(name string) bool {
	if name == "" || name == "." || name == ".." || !utf8.ValidString(name) {
		return false
	}
	return !strings.ContainsRune(name, '/') && !strings.ContainsRune(name, 0)
}

// AcceptedName 返回 error code 为 0 且格式有效、可安全拼成回读路径的文件名。
func (s fileCopyStatus) AcceptedName() string {
	if s.ErrorCode != 0 || !s.Valid || !validFileCopyName(s.Name) {
		return ""
	}
	return s.Name
}

func printFileCopyStatusFailure(out io.Writer, label string, status fileCopyStatus) error {
	switch {
	case status.ErrorCode != 0:
		return writeFileCopyf(out, "%s 未成功：服务端返回错误 error code=%d，name length=%d\n",
			label, status.ErrorCode, status.NameLength)
	case !status.Valid:
		reason := status.Warning
		if reason == "" {
			reason = "payload 格式无效"
		}
		return writeFileCopyf(out, "%s 未成功：kind=200 状态格式无效（%s）\n", label, reason)
	case status.Name == "":
		return writeFileCopyf(out, "%s 未成功：error code=0，但返回的文件名为空\n", label)
	case !validFileCopyName(status.Name):
		return writeFileCopyf(out, "%s 未成功：error code=0，但返回的文件名无效：%q\n", label, status.Name)
	default:
		return writeFileCopyf(out, "%s 未成功：未知原因\n", label)
	}
}

func printFileCopyStatus(out io.Writer, m session.FileCopyMessage) error {
	s := decodeFileCopyStatus(m)
	if err := writeFileCopyf(out,
		"  kind=200 状态解码：kind=%d，sub=%d，ver=%d，sid=%d，arg=%d，error code=%d，name length=%d\n",
		m.Kind, m.Sub, m.Ver, m.SID, m.Arg, s.ErrorCode, s.NameLength); err != nil {
		return err
	}
	if int(s.NameLength) > len(m.Payload) {
		if err := writeFileCopyf(out, "  文件名：无法解码（%s）\n", s.Warning); err != nil {
			return err
		}
	} else {
		if err := writeFileCopyf(out, "  文件名（去掉末尾 NUL）：%q\n", s.Name); err != nil {
			return err
		}
		if s.Warning != "" {
			if err := writeFileCopyf(out, "  注意：%s\n", s.Warning); err != nil {
				return err
			}
		}
	}
	return writeFileCopyf(out, "  payload hex=%x\n", m.Payload)
}

// readFileCopyStatus 打印收到的 0x22 响应，直到收到 kind=200 状态；超时返回明确错误。
func readFileCopyStatus(next func() (session.Update, error), out io.Writer) (session.FileCopyMessage, error) {
	for {
		update, err := next()
		if err != nil {
			if fileCopyTimeout(err) {
				return session.FileCopyMessage{}, fmt.Errorf("等待上传完成状态 kind=200 超时：%w", err)
			}
			return session.FileCopyMessage{}, err
		}
		for _, m := range update.FileCopy {
			if err := printFileCopyMessage(out, "收到", m); err != nil {
				return session.FileCopyMessage{}, err
			}
			if m.Kind == fileCopyKindStatus {
				if err := printFileCopyStatus(out, m); err != nil {
					return m, err
				}
				return m, nil
			}
		}
	}
}

func sendFileCopyAndWaitStatus(conn net.Conn, sess *session.Session, msgs []session.FileCopyMessage, wait time.Duration, out io.Writer, stage string) (session.FileCopyMessage, fileCopyStatus, error) {
	if err := conn.SetDeadline(time.Now().Add(wait)); err != nil {
		return session.FileCopyMessage{}, fileCopyStatus{}, fmt.Errorf("设置%s超时：%w", stage, err)
	}
	for _, m := range msgs {
		if err := sess.SendFileCopy(m); err != nil {
			return session.FileCopyMessage{}, fileCopyStatus{}, fmt.Errorf("发送%s的 0x22 消息：%w", stage, err)
		}
		if _, err := fmt.Fprintln(out, fileCopyMessageLine("发送", m)); err != nil {
			return session.FileCopyMessage{}, fileCopyStatus{}, err
		}
	}
	m, err := readFileCopyStatus(sess.ReadUpdate, out)
	if err != nil {
		return session.FileCopyMessage{}, fileCopyStatus{}, fmt.Errorf("%s：%w", stage, err)
	}
	return m, decodeFileCopyStatus(m), nil
}

func fetchFileCopyFile(conn net.Conn, sess *session.Session, path string, wait time.Duration, out io.Writer, stage string) ([]byte, error) {
	if err := conn.SetDeadline(time.Now().Add(wait)); err != nil {
		return nil, fmt.Errorf("设置%s超时：%w", stage, err)
	}
	start := fileCopyStartSend(path)
	if err := sess.SendFileCopy(start); err != nil {
		return nil, fmt.Errorf("发送 0x22 回读请求：%w", err)
	}
	if _, err := fmt.Fprintln(out, fileCopyMessageLine("发送", start)); err != nil {
		return nil, err
	}
	downloaded, err := readFileCopyDownloadForProbe(sess.ReadUpdate, out)
	if err != nil {
		return nil, err
	}
	return downloaded.Data, nil
}

// readFileCopyDownloadForProbe 读取新探针回读阶段的消息，遇到 kind=104 结束；
// 同时解码 kind=200 状态，服务端明确拒绝时立即返回错误，避免一直等到超时。
func readFileCopyDownloadForProbe(next func() (session.Update, error), out io.Writer) (*fileCopyDownload, error) {
	d := &fileCopyDownload{}
	for {
		update, err := next()
		if err != nil {
			if fileCopyTimeout(err) {
				if len(d.Data) > 0 {
					if _, printErr := fmt.Fprintf(out, "回读超时，已收到 %d 字节\n", len(d.Data)); printErr != nil {
						return d, printErr
					}
				}
				return d, fmt.Errorf("等待文件回读结束超时（已收到 %d 字节）：%w", len(d.Data), err)
			}
			return d, err
		}
		for _, m := range update.FileCopy {
			if err := printFileCopyMessage(out, "收到", m); err != nil {
				return d, err
			}
			switch m.Kind {
			case fileCopyKindData:
				d.Data = append(d.Data, m.Payload...)
			case fileCopyKindEnd:
				d.Done = true
				return d, nil
			case fileCopyKindStatus:
				if err := printFileCopyStatus(out, m); err != nil {
					return d, err
				}
				s := decodeFileCopyStatus(m)
				if s.ErrorCode != 0 {
					return d, fmt.Errorf("回读被服务端拒绝：error code=%d，name length=%d", s.ErrorCode, s.NameLength)
				}
			}
		}
	}
}

func printFileCopyCompare(label string, upload, downloaded []byte, out io.Writer) (bool, error) {
	uploadSum := sha256.Sum256(upload)
	downloadSum := sha256.Sum256(downloaded)
	if err := writeFileCopyf(out, "%s：读回 %d 字节，回读 SHA-256：%x\n",
		label, len(downloaded), downloadSum[:]); err != nil {
		return false, err
	}
	same := bytes.Equal(upload, downloaded)
	if same {
		if err := writeFileCopyf(out, "%s：与对应上传内容一致（上传 %d 字节，SHA-256：%x）\n",
			label, len(upload), uploadSum[:]); err != nil {
			return false, err
		}
	} else {
		if err := writeFileCopyf(out, "%s：与对应上传内容不一致（上传 %d 字节，SHA-256：%x）\n",
			label, len(upload), uploadSum[:]); err != nil {
			return false, err
		}
	}
	return same, nil
}

func printFileCopyOverwriteHint(out io.Writer) error {
	return writeFileCopyf(out,
		"探针固定路径：%s\n可在 Mac 上检查：ls -la %s\n清理命令：rm -f %s\n",
		fileCopyOverwritePath, fileCopyOverwritePattern, fileCopyOverwritePattern)
}

func printFileCopyMkdirHint(out io.Writer) error {
	return writeFileCopyf(out, "探针固定目录：%s\n清理命令：rm -rf %s\n",
		fileCopyMkdirPath, fileCopyMkdirPath)
}

// probeFileCopyOverwrite 连续两次向同一目录上传同名文件，验证服务端的防覆盖命名行为并回读校验。
func probeFileCopyOverwrite(conn net.Conn, user string, wait time.Duration, out io.Writer) (err error) {
	sess, err := fileCopySession(conn, user, out)
	if err != nil {
		return err
	}
	defer func() {
		if printErr := printFileCopyOverwriteHint(out); printErr != nil && err == nil {
			err = printErr
		}
	}()

	if err := writeFileCopyf(out, "开始防覆盖测试：固定目录 %s，固定文件名 %s，连续上传两次不同内容\n",
		fileCopyOverwriteDir, fileCopyOverwriteName); err != nil {
		return err
	}
	now := time.Now()
	contents := [2][]byte{
		fileCopyOverwriteContent(1, now),
		fileCopyOverwriteContent(2, now),
	}
	var names [2]string
	for i := range contents {
		round := i + 1
		label := fmt.Sprintf("第 %d 次上传", round)
		if err := writeFileCopyf(out, "\n%s：目标目录 %s，文件名 %s，内容 %d 字节\n",
			label, fileCopyOverwriteDir, fileCopyOverwriteName, len(contents[i])); err != nil {
			return err
		}
		_, status, uploadErr := sendFileCopyAndWaitStatus(conn, sess,
			fileCopyUploadMessages(fileCopyOverwriteDir, contents[i], fileCopyOverwriteName), wait, out, label)
		if uploadErr != nil {
			if printErr := writeFileCopyf(out, "%s失败：%v\n", label, uploadErr); printErr != nil {
				return printErr
			}
			return uploadErr
		}
		name := status.AcceptedName()
		if name == "" {
			if err := printFileCopyStatusFailure(out, label, status); err != nil {
				return err
			}
			continue
		}
		names[i] = name
		if err := writeFileCopyf(out, "%s服务端接受上传，返回最终文件名：%s\n", label, name); err != nil {
			return err
		}
		readPath := fileCopyOverwriteDir + "/" + name
		if err := writeFileCopyf(out, "%s回读路径：%s\n", label, readPath); err != nil {
			return err
		}
		data, readErr := fetchFileCopyFile(conn, sess, readPath, wait, out, label+"回读")
		if readErr != nil {
			if printErr := writeFileCopyf(out, "%s回读失败：%v\n", label, readErr); printErr != nil {
				return printErr
			}
			return readErr
		}
		if _, err := printFileCopyCompare(fmt.Sprintf("%s文件 %s", label, name), contents[i], data, out); err != nil {
			return err
		}
	}

	if names[0] != "" {
		readPath := fileCopyOverwriteDir + "/" + names[0]
		label := fmt.Sprintf("第二次上传后复核第 1 个文件 %s", names[0])
		if err := writeFileCopyf(out, "\n%s：回读路径 %s\n", label, readPath); err != nil {
			return err
		}
		data, readErr := fetchFileCopyFile(conn, sess, readPath, wait, out, label)
		if readErr != nil {
			if printErr := writeFileCopyf(out, "%s回读失败：%v\n", label, readErr); printErr != nil {
				return printErr
			}
			return readErr
		}
		if _, err := printFileCopyCompare(label, contents[0], data, out); err != nil {
			return err
		}
	}

	switch {
	case names[0] != "" && names[1] != "" && names[1] != names[0]:
		return writeFileCopyf(out, "\n结论：两次上传返回了不同文件名（%s 与 %s），请结合三次回读结果判断防覆盖行为。\n",
			names[0], names[1])
	case names[0] != "" && names[1] != "":
		return writeFileCopyf(out, "\n结论：两次上传返回了相同文件名（%s），请检查上面复核结果是否显示第 1 次内容被覆盖。\n",
			names[0])
	case names[1] == "":
		return writeFileCopyf(out, "\n结论：第 2 次上传未返回可回读的文件名，请查看上面的失败原因与第 1 个文件复核结果。\n")
	default:
		return writeFileCopyf(out, "\n结论：第 1 次上传未返回可回读的文件名，无法交叉验证防覆盖行为。\n")
	}
}

// probeFileCopyMkdir 验证 0x22 能否创建目录：先直接上传子文件，失败后尝试 Attributes 建目录再上传。
func probeFileCopyMkdir(conn net.Conn, user string, wait time.Duration, out io.Writer) (err error) {
	sess, err := fileCopySession(conn, user, out)
	if err != nil {
		return err
	}
	defer func() {
		if printErr := printFileCopyMkdirHint(out); printErr != nil && err == nil {
			err = printErr
		}
	}()

	if err := writeFileCopyf(out, "开始建目录测试：固定目录 %s，固定文件名 %s\n",
		fileCopyMkdirPath, fileCopyMkdirChildName); err != nil {
		return err
	}
	if err := writeFileCopyf(out, "注意：探针不会自动删除远端目录；请先确认 Mac 上 %s 事先不存在。\n",
		fileCopyMkdirPath); err != nil {
		return err
	}

	contentA := fileCopyMkdirContent("步骤 a", time.Now())
	if err := writeFileCopyf(out, "\n步骤 a：直接上传 %s 到目录 %s（观察服务端是否自动创建父目录）\n",
		fileCopyMkdirChildName, fileCopyMkdirPath); err != nil {
		return err
	}
	_, statusA, uploadErr := sendFileCopyAndWaitStatus(conn, sess,
		fileCopyUploadMessages(fileCopyMkdirPath, contentA, fileCopyMkdirChildName), wait, out, "步骤 a 上传")
	if uploadErr != nil {
		if printErr := writeFileCopyf(out, "步骤 a 上传失败：%v\n", uploadErr); printErr != nil {
			return printErr
		}
		return uploadErr
	}
	if nameA := statusA.AcceptedName(); nameA == "" {
		if err := printFileCopyStatusFailure(out, "步骤 a", statusA); err != nil {
			return err
		}
		if err := writeFileCopyf(out, "步骤 a 结论：服务端未接受直接上传，继续步骤 b。\n"); err != nil {
			return err
		}
	} else {
		if err := writeFileCopyf(out, "步骤 a 服务端接受上传，返回最终文件名：%s\n", nameA); err != nil {
			return err
		}
		if err := writeFileCopyf(out, "步骤 a 回读固定路径：%s\n", fileCopyMkdirChildPath); err != nil {
			return err
		}
		data, readErr := fetchFileCopyFile(conn, sess, fileCopyMkdirChildPath, wait, out, "步骤 a 回读")
		if readErr != nil {
			if printErr := writeFileCopyf(out, "步骤 a 回读失败：%v\n", readErr); printErr != nil {
				return printErr
			}
			return readErr
		}
		same, compareErr := printFileCopyCompare("步骤 a 上传后回读 child.txt", contentA, data, out)
		if compareErr != nil {
			return compareErr
		}
		if same {
			return writeFileCopyf(out, "步骤 a 结论：上传与回读一致；在目录事先不存在的前提下，说明服务端自动创建了父目录，无需显式建目录，跳过步骤 b 和 c。\n")
		}
		if err := writeFileCopyf(out, "步骤 a 结论：上传成功但回读内容与上传不一致，继续步骤 b。\n"); err != nil {
			return err
		}
	}

	if err := writeFileCopyf(out, "\n步骤 b：向 %s 发送 StartFileReceive + Attributes（typeOfItem=0x02，mode=0o040755，大小 0）+ End 创建目录 %s\n",
		fileCopyProbeDir, fileCopyMkdirName); err != nil {
		return err
	}
	_, statusB, bErr := sendFileCopyAndWaitStatus(conn, sess,
		fileCopyDirectoryMessages(fileCopyProbeDir, fileCopyMkdirName), wait, out, "步骤 b")
	if bErr != nil {
		if printErr := writeFileCopyf(out, "步骤 b 失败：%v\n", bErr); printErr != nil {
			return printErr
		}
		return bErr
	}
	bOK := false
	if statusB.ErrorCode == 0 {
		switch nameB := statusB.AcceptedName(); {
		case nameB == fileCopyMkdirName:
			bOK = true
			if err := writeFileCopyf(out, "步骤 b 成功：服务端接受创建目标目录，返回名字：%s\n", nameB); err != nil {
				return err
			}
		case nameB != "":
			if err := writeFileCopyf(out, "步骤 b 返回了不同目录名 %q（期望 %s），不视为创建目标目录成功；继续用步骤 c 验证。\n",
				nameB, fileCopyMkdirName); err != nil {
				return err
			}
		default:
			if err := writeFileCopyf(out, "步骤 b 返回 error code=0，但未返回有效目录名；继续用步骤 c 验证目录是否可用。\n"); err != nil {
				return err
			}
		}
	} else if err := printFileCopyStatusFailure(out, "步骤 b", statusB); err != nil {
		return err
	}

	contentC := fileCopyMkdirContent("步骤 c", time.Now())
	if err := writeFileCopyf(out, "\n步骤 c：再次上传 %s 到 %s 并回读校验\n",
		fileCopyMkdirChildName, fileCopyMkdirPath); err != nil {
		return err
	}
	_, statusC, cErr := sendFileCopyAndWaitStatus(conn, sess,
		fileCopyUploadMessages(fileCopyMkdirPath, contentC, fileCopyMkdirChildName), wait, out, "步骤 c 上传")
	if cErr != nil {
		if printErr := writeFileCopyf(out, "步骤 c 上传失败：%v\n", cErr); printErr != nil {
			return printErr
		}
		return cErr
	}
	nameC := statusC.AcceptedName()
	if nameC == "" {
		if err := printFileCopyStatusFailure(out, "步骤 c 上传", statusC); err != nil {
			return err
		}
		return writeFileCopyf(out, "步骤 c 结论：失败，目录创建后仍无法上传 %s。\n", fileCopyMkdirChildName)
	}
	if err := writeFileCopyf(out, "步骤 c 服务端接受上传，返回最终文件名：%s\n", nameC); err != nil {
		return err
	}
	if err := writeFileCopyf(out, "步骤 c 回读固定路径：%s\n", fileCopyMkdirChildPath); err != nil {
		return err
	}
	data, readErr := fetchFileCopyFile(conn, sess, fileCopyMkdirChildPath, wait, out, "步骤 c 回读")
	if readErr != nil {
		if printErr := writeFileCopyf(out, "步骤 c 回读失败：%v\n", readErr); printErr != nil {
			return printErr
		}
		return readErr
	}
	same, compareErr := printFileCopyCompare("步骤 c 上传后回读 child.txt", contentC, data, out)
	if compareErr != nil {
		return compareErr
	}
	if same {
		if bOK {
			return writeFileCopyf(out, "步骤 c 结论：成功，步骤 b 创建目录后可以上传并回读 %s，内容一致。\n", fileCopyMkdirChildName)
		}
		return writeFileCopyf(out, "步骤 c 结论：此时可以上传并回读 %s 且内容一致，但步骤 b 未确认创建目标目录成功（目录可能事先存在），不能据此认定 Attributes 建目录成功。\n", fileCopyMkdirChildName)
	}
	return writeFileCopyf(out, "步骤 c 结论：失败，回读内容与上传内容不一致。\n")
}
