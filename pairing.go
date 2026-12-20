package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	discoveryPort        = 46283
	passwordPairPort     = 46284
	pairWindow           = 2 * time.Minute
	pairHandshakeTimeout = 5 * time.Second
	pairProtocol         = "lanbridge/password-pair/v1"
)

type pairStatus struct {
	Phase   string `json:"phase"`
	Message string `json:"message"`
	Session string `json:"session,omitempty"`
}

type pairIdentity struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	SyncPort uint16 `json:"port"`
}

type pairNetwork struct {
	discoveryPort uint16
	listenPort    uint16
	destinations  []netip.AddrPort
	prefixes      []netip.Prefix
}

type pairing struct {
	ctx      context.Context
	remember func(context.Context, pairIdentity, netip.Addr) error
	mu       sync.Mutex
	session  *pairSession
	last     pairStatus
}

type pairSession struct {
	manager     *pairing
	ctx         context.Context
	cancel      context.CancelFunc
	done        chan struct{}
	secret      []byte
	nonce       string
	identity    pairIdentity
	network     pairNetwork
	udp         *net.UDPConn
	tcp         *net.TCPListener
	workers     sync.WaitGroup
	mu          sync.Mutex
	attempts    int
	lastAttempt map[string]time.Time
	completing  bool
	complete    bool
}

type announcement struct {
	Protocol string `json:"protocol"`
	Nonce    string `json:"nonce"`
	Port     uint16 `json:"port"`
}

func (p *pairing) status() pairStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last.Phase == "" {
		return pairStatus{Phase: "idle"}
	}
	return p.last
}

func (p *pairing) start(password string, identity pairIdentity, network pairNetwork) error {
	if length := utf8.RuneCountInString(password); length < 6 || length > 64 {
		return errors.New("请输入 6 至 64 个字符的配对密码")
	}
	for _, character := range password {
		if unicode.IsControl(character) {
			return errors.New("配对密码不能包含控制字符")
		}
	}
	if len(network.destinations) == 0 {
		return errors.New("暂时找不到可用的局域网，请连接 Wi-Fi 或网线")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.session != nil {
		return errors.New("已有配对正在进行")
	}
	tcp, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4zero, Port: int(network.listenPort)})
	if err != nil {
		return fmt.Errorf("无法启动密码配对端口: %w", err)
	}
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: int(network.discoveryPort)})
	if err == nil {
		err = enableBroadcast(udp)
	}
	if err != nil {
		_ = tcp.Close()
		if udp != nil {
			_ = udp.Close()
		}
		return fmt.Errorf("无法启动局域网设备发现: %w", err)
	}
	ctx, cancel := context.WithTimeout(p.ctx, pairWindow)
	session := &pairSession{
		manager: p, ctx: ctx, cancel: cancel, done: make(chan struct{}),
		secret: []byte(password), nonce: rand.Text(), identity: identity,
		network: network, tcp: tcp, udp: udp, lastAttempt: map[string]time.Time{},
	}
	p.session = session
	p.last = pairStatus{Phase: "waiting", Message: "正在等待另一台电脑输入相同密码…", Session: session.nonce}
	go session.run()
	return nil
}

func (p *pairing) cancel() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.session != nil {
		p.session.cancel()
		if p.last.Phase == "waiting" {
			p.last = pairStatus{Phase: "idle"}
		}
	}
}

func (p *pairing) close() {
	p.mu.Lock()
	session := p.session
	if session != nil {
		session.cancel()
	}
	p.mu.Unlock()
	if session != nil {
		<-session.done
	}
}

func (s *pairSession) run() {
	defer close(s.done)
	defer s.cancel()
	packet, _ := json.Marshal(announcement{
		Protocol: pairProtocol, Nonce: s.nonce, Port: uint16(s.tcp.Addr().(*net.TCPAddr).Port),
	})
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	s.workers.Add(2)
	go s.receiveAnnouncements()
	go s.accept()
	for {
		for _, destination := range s.network.destinations {
			_, _ = s.udp.WriteToUDPAddrPort(packet, destination)
		}
		select {
		case <-ticker.C:
			continue
		case <-s.ctx.Done():
		}
		break
	}
	_ = s.tcp.Close()
	_ = s.udp.Close()
	s.workers.Wait()
	clear(s.secret)
	p := s.manager
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.session == s {
		if p.last.Phase == "waiting" {
			p.last = pairStatus{Phase: "expired", Message: "配对已超时，请在两台电脑上重新输入相同密码。", Session: s.nonce}
		}
		p.session = nil
	}
}

func (s *pairSession) receiveAnnouncements() {
	defer s.workers.Done()
	var packet [512]byte
	for {
		n, source, err := s.udp.ReadFromUDPAddrPort(packet[:])
		if err != nil {
			return
		}
		if !s.network.contains(source.Addr()) {
			continue
		}
		var notice announcement
		if json.Unmarshal(packet[:n], &notice) != nil || notice.Protocol != pairProtocol ||
			!validPairNonce(notice.Nonce) || s.nonce >= notice.Nonce || notice.Port == 0 ||
			(s.network.listenPort != 0 && notice.Port != s.network.listenPort) {
			continue
		}
		if !s.admit(notice.Nonce) {
			continue
		}
		addr := netip.AddrPortFrom(source.Addr().Unmap(), notice.Port)
		dialer := net.Dialer{Timeout: 1200 * time.Millisecond}
		conn, err := dialer.DialContext(s.ctx, "tcp4", addr.String())
		if err != nil {
			continue
		}
		s.exchangeClient(conn, notice.Nonce, addr.Addr())
	}
}

func (s *pairSession) accept() {
	defer s.workers.Done()
	slots := make(chan struct{}, 3)
	for {
		conn, err := s.tcp.AcceptTCP()
		if err != nil {
			return
		}
		source := conn.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap()
		if !s.network.contains(source) {
			_ = conn.Close()
			continue
		}
		select {
		case slots <- struct{}{}:
			s.workers.Add(1)
			go func() {
				defer s.workers.Done()
				defer func() { <-slots }()
				s.exchangeServer(conn, source)
			}()
		default:
			_ = conn.Close()
		}
	}
}

func (s *pairSession) admit(nonce string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if s.completing || s.complete || s.ctx.Err() != nil || s.attempts >= 12 ||
		now.Sub(s.lastAttempt[nonce]) < 8*time.Second {
		return false
	}
	s.attempts++
	s.lastAttempt[nonce] = now
	return true
}

func (s *pairSession) report(message string) {
	p := s.manager
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.session == s && p.last.Phase == "waiting" && s.ctx.Err() == nil {
		p.last.Message = message
	}
}

func (s *pairSession) installPeer(peer pairIdentity, address netip.Addr, confirm func() error) error {
	s.mu.Lock()
	if s.completing || s.complete || s.ctx.Err() != nil {
		s.mu.Unlock()
		return errors.New("配对已结束")
	}
	s.completing = true
	s.mu.Unlock()
	err := s.manager.remember(s.ctx, peer, address)
	if err == nil && confirm != nil {
		err = confirm()
	}
	s.mu.Lock()
	s.completing = false
	s.complete = err == nil
	s.mu.Unlock()
	if err != nil {
		s.report("配对未保存，请重试。")
		return err
	}
	p := s.manager
	p.mu.Lock()
	if p.session == s {
		p.last = pairStatus{Phase: "paired", Message: "已与「" + peer.Name + "」配对", Session: s.nonce}
	}
	p.mu.Unlock()
	s.cancel()
	return nil
}

func (n pairNetwork) contains(address netip.Addr) bool {
	for _, prefix := range n.prefixes {
		if prefix.Contains(address.Unmap()) {
			return true
		}
	}
	return false
}

func localPairNetwork() pairNetwork {
	network := pairNetwork{discoveryPort: discoveryPort, listenPort: passwordPairPort}
	interfaces, _ := net.Interfaces()
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || iface.Flags&net.FlagBroadcast == 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, entry := range addrs {
			prefix, err := netip.ParsePrefix(entry.String())
			if err != nil || !prefix.Addr().Is4() || prefix.Bits() > 30 ||
				(!prefix.Addr().IsPrivate() && !prefix.Addr().IsLinkLocalUnicast()) {
				continue
			}
			prefix = prefix.Masked()
			bytes := prefix.Addr().As4()
			broadcast := binary.BigEndian.Uint32(bytes[:]) | ^uint32(0)>>prefix.Bits()
			binary.BigEndian.PutUint32(bytes[:], broadcast)
			network.prefixes = append(network.prefixes, prefix)
			network.destinations = append(network.destinations, netip.AddrPortFrom(netip.AddrFrom4(bytes), discoveryPort))
		}
	}
	return network
}

func (d *syncService) startPair(ctx context.Context, password string) error {
	var status engineStatus
	if err := d.get(ctx, "/system/status", &status); err != nil {
		return err
	}
	host, _ := os.Hostname()
	name := []rune(host)
	if len(name) > 60 {
		name = name[:60]
	}
	if len(name) == 0 {
		name = []rune("局域网设备")
	}
	return d.pair.start(password, pairIdentity{ID: status.ID, Name: string(name), SyncPort: uint16(d.syncPort)}, localPairNetwork())
}

func (d *syncService) rememberPaired(ctx context.Context, remote pairIdentity, addr netip.Addr) error {
	var devices []device
	if err := d.get(ctx, "/config/devices", &devices); err != nil {
		return err
	}
	for _, entry := range devices {
		if entry.ID == remote.ID {
			return nil
		}
	}
	address := net.JoinHostPort(addr.String(), strconv.Itoa(int(remote.SyncPort)))
	return d.saveDevice(ctx, form{ID: remote.ID, Name: remote.Name, Address: address})
}
