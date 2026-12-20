package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/backkem/spake2-go"
)

const maxPairFrame = 4096

type pairHello struct {
	Protocol string       `json:"protocol"`
	From     string       `json:"from"`
	To       string       `json:"to"`
	Identity pairIdentity `json:"device"`
}

func validPairNonce(nonce string) bool {
	return len(nonce) >= 20 && len(nonce) <= 64 &&
		strings.Trim(nonce, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") == ""
}

func (s *pairSession) hello(remoteNonce string) pairHello {
	return pairHello{Protocol: pairProtocol, From: s.nonce, To: remoteNonce, Identity: s.identity}
}

func (s *pairSession) checkHello(hello pairHello) error {
	if hello.Protocol != pairProtocol || hello.To != s.nonce || hello.From == s.nonce ||
		!validPairNonce(hello.From) || !deviceID.MatchString(hello.Identity.ID) ||
		hello.Identity.ID == s.identity.ID || hello.Identity.SyncPort == 0 ||
		utf8.RuneCountInString(hello.Identity.Name) > 60 || len(hello.Identity.Name) == 0 {
		return errors.New("无效的局域网设备")
	}
	for _, character := range hello.Identity.Name {
		if unicode.IsControl(character) {
			return errors.New("无效的设备名称")
		}
	}
	return nil
}

func pairOptions(client, server pairHello) *spake2.Options {
	options := spake2.DefaultOptions()
	options.IdentityA = []byte(client.Identity.ID)
	options.IdentityB = []byte(server.Identity.ID)
	options.AAD, _ = json.Marshal([2]pairHello{client, server})
	return options
}

func (s *pairSession) exchangeClient(conn net.Conn, remoteNonce string, address netip.Addr) {
	defer conn.Close()
	stop := context.AfterFunc(s.ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(pairHandshakeTimeout))
	client := s.hello(remoteNonce)
	if err := writeHello(conn, client); err != nil {
		return
	}
	server, err := readHello(conn)
	if err != nil || s.checkHello(server) != nil || server.From != remoteNonce {
		return
	}
	protocol := spake2.NewClient(s.secret, pairOptions(client, server))
	initial, err := protocol.Start()
	if err != nil || writeFrame(conn, initial) != nil {
		return
	}
	reply, err := readFrame(conn)
	if err != nil {
		return
	}
	confirmation, err := protocol.Finish(reply)
	if err != nil || writeFrame(conn, confirmation) != nil {
		return
	}
	final, err := readFrame(conn)
	if err != nil || protocol.Verify(final) != nil {
		s.report("还未配对，请确认两台电脑输入的密码相同。")
		return
	}
	_ = s.installPeer(server.Identity, address, nil)
}

func (s *pairSession) exchangeServer(conn net.Conn, address netip.Addr) {
	defer conn.Close()
	stop := context.AfterFunc(s.ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(pairHandshakeTimeout))
	client, err := readHello(conn)
	if err != nil || s.checkHello(client) != nil || client.From >= s.nonce || !s.admit(client.From) {
		return
	}
	server := s.hello(client.From)
	if err := writeHello(conn, server); err != nil {
		return
	}
	first, err := readFrame(conn)
	if err != nil {
		return
	}
	protocol := spake2.NewServer(s.secret, pairOptions(client, server))
	response, err := protocol.Exchange(first)
	if err != nil || writeFrame(conn, response) != nil {
		return
	}
	confirmation, err := readFrame(conn)
	if err != nil {
		return
	}
	final, err := protocol.Confirm(confirmation)
	if err != nil {
		s.report("还未配对，请确认两台电脑输入的密码相同。")
		return
	}
	_ = s.installPeer(client.Identity, address, func() error { return writeFrame(conn, final) })
}

func writeHello(writer io.Writer, hello pairHello) error {
	data, err := json.Marshal(hello)
	if err != nil {
		return err
	}
	return writeFrame(writer, data)
}

func readHello(reader io.Reader) (pairHello, error) {
	var hello pairHello
	data, err := readFrame(reader)
	if err != nil {
		return hello, err
	}
	err = json.Unmarshal(data, &hello)
	return hello, err
}

func writeFrame(writer io.Writer, data []byte) error {
	if len(data) == 0 || len(data) > maxPairFrame {
		return errors.New("配对消息超出范围")
	}
	frame := binary.BigEndian.AppendUint16(make([]byte, 0, len(data)+2), uint16(len(data)))
	frame = append(frame, data...)
	n, err := writer.Write(frame)
	if err == nil && n != len(frame) {
		return io.ErrShortWrite
	}
	return err
}

func readFrame(reader io.Reader) ([]byte, error) {
	var header [2]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return nil, err
	}
	length := binary.BigEndian.Uint16(header[:])
	if length == 0 || length > maxPairFrame {
		return nil, errors.New("配对消息超出范围")
	}
	data := make([]byte, length)
	_, err := io.ReadFull(reader, data)
	return data, err
}
