package main

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func discoveryPorts(t *testing.T) (uint16, uint16) {
	t.Helper()
	first, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	return uint16(first.LocalAddr().(*net.UDPAddr).Port), uint16(second.LocalAddr().(*net.UDPAddr).Port)
}

func testPairing(t *testing.T, passA, passB string) (*pairing, *pairing, <-chan pairIdentity, <-chan pairIdentity, pairIdentity, pairIdentity) {
	t.Helper()
	portA, portB := discoveryPorts(t)
	incomingA, incomingB := make(chan pairIdentity, 2), make(chan pairIdentity, 2)
	peer := func(delivery chan pairIdentity) *pairing {
		return &pairing{ctx: context.Background(), remember: func(_ context.Context, value pairIdentity, _ netip.Addr) error {
			delivery <- value
			return nil
		}}
	}
	a, b := peer(incomingA), peer(incomingB)
	t.Cleanup(a.close)
	t.Cleanup(b.close)
	ip := netip.MustParseAddr("127.0.0.1")
	prefix := netip.MustParsePrefix("127.0.0.0/8")
	network := func(own, remote uint16) pairNetwork {
		return pairNetwork{discoveryPort: own, destinations: []netip.AddrPort{netip.AddrPortFrom(ip, remote)}, prefixes: []netip.Prefix{prefix}}
	}
	idA := pairIdentity{ID: "AAAAAAA-AAAAAAA-AAAAAAA-AAAAAAA-AAAAAAA-AAAAAAA-AAAAAAA-AAAAAAA", Name: "Mac", SyncPort: 46521}
	idB := pairIdentity{ID: "BBBBBBB-BBBBBBB-BBBBBBB-BBBBBBB-BBBBBBB-BBBBBBB-BBBBBBB-BBBBBBB", Name: "Windows", SyncPort: 46522}
	if err := a.start(passA, idA, network(portA, portB)); err != nil {
		t.Fatal(err)
	}
	if err := b.start(passB, idB, network(portB, portA)); err != nil {
		t.Fatal(err)
	}
	return a, b, incomingA, incomingB, idA, idB
}

func waitPeer(t *testing.T, results <-chan pairIdentity) pairIdentity {
	t.Helper()
	select {
	case remote := <-results:
		return remote
	case <-time.After(8 * time.Second):
		t.Fatal("device was not paired")
	}
	return pairIdentity{}
}

func TestPairPasswordThroughDiscovery(t *testing.T) {
	a, b, incomingA, incomingB, idA, idB := testPairing(t, "示例密码一起用", "示例密码一起用")
	if got := waitPeer(t, incomingA); got != idB {
		t.Fatalf("A received %#v", got)
	}
	if got := waitPeer(t, incomingB); got != idA {
		t.Fatalf("B received %#v", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for a.status().Phase != "paired" || b.status().Phase != "paired" {
		if time.Now().After(deadline) {
			t.Fatalf("success was not shown: %v / %v", a.status(), b.status())
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestDifferentPasswordsDoNotPair(t *testing.T) {
	a, b, incomingA, incomingB, _, _ := testPairing(t, "test-alpha", "test-bravo")
	deadline := time.Now().Add(8 * time.Second)
	for !strings.Contains(a.status().Message, "确认") && !strings.Contains(b.status().Message, "确认") {
		if time.Now().After(deadline) {
			t.Fatalf("pairing failure was not reported: %v / %v", a.status(), b.status())
		}
		time.Sleep(25 * time.Millisecond)
	}
	select {
	case remote := <-incomingA:
		t.Fatalf("A paired with %#v after incorrect password", remote)
	case remote := <-incomingB:
		t.Fatalf("B paired with %#v after incorrect password", remote)
	default:
	}
	a.cancel()
	b.cancel()
	if a.status().Phase != "idle" || b.status().Phase != "idle" {
		t.Fatal("cancel did not end the waiting state")
	}
}
