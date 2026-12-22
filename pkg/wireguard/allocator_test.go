// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: © 2025 OpenCHAMI a Series of LF Projects, LLC

package wireguard

import (
	"errors"
	"net"
	"testing"
	"time"
)

func TestAllocatorHandsOutTheWholePrefix(t *testing.T) {
	a, err := NewIPAllocator("100.97.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Reserve(net.IPAddr{IP: net.ParseIP("100.97.0.1")}); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 65533; i++ { // 65536 - network - broadcast - server
			ip, err := a.NextAvailable()
			if err != nil {
				done <- err
				return
			}
			s := ip.IP.String()
			if seen[s] {
				done <- errors.New("duplicate " + s)
				return
			}
			seen[s] = true
		}
		_, err := a.NextAvailable()
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNoAvailableIPs) {
			t.Fatalf("after the pool is used up: %v, want ErrNoAvailableIPs", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("NextAvailable did not return: the allocator loops")
	}
	for _, bad := range []string{"100.97.0.0", "100.97.255.255", "100.97.0.1"} {
		if seen[bad] {
			t.Errorf("handed out %s", bad)
		}
	}
	if !seen["100.97.1.0"] || !seen["100.97.255.254"] {
		t.Errorf("did not hand out addresses beyond the last octet")
	}
}

func TestAllocatorReleaseAndReuse(t *testing.T) {
	a, err := NewIPAllocator("10.0.0.0/30") // usable: .1 and .2
	if err != nil {
		t.Fatal(err)
	}
	x, err := a.NextAvailable()
	if err != nil || x.IP.String() != "10.0.0.1" {
		t.Fatalf("first: %v %v", x.IP, err)
	}
	y, err := a.NextAvailable()
	if err != nil || y.IP.String() != "10.0.0.2" {
		t.Fatalf("second: %v %v", y.IP, err)
	}
	if _, err := a.NextAvailable(); !errors.Is(err, ErrNoAvailableIPs) {
		t.Fatalf("full /30: %v", err)
	}
	if err := a.Release(x); err != nil {
		t.Fatal(err)
	}
	z, err := a.NextAvailable()
	if err != nil || z.IP.String() != "10.0.0.1" {
		t.Fatalf("after release: %v %v", z.IP, err)
	}
}

func TestAllocatorSkipsReservedAndAcceptsSixteenByteIPs(t *testing.T) {
	a, err := NewIPAllocator("100.97.0.1/24")
	if err != nil {
		t.Fatal(err)
	}
	// net.ParseIP returns 16-byte IPv4 addresses; Reserve must treat them as
	// the same address NextAvailable hands out.
	for _, s := range []string{"100.97.0.1", "100.97.0.2"} {
		if err := a.Reserve(net.IPAddr{IP: net.ParseIP(s)}); err != nil {
			t.Fatal(err)
		}
	}
	ip, err := a.NextAvailable()
	if err != nil || ip.IP.String() != "100.97.0.3" {
		t.Fatalf("got %v %v, want 100.97.0.3", ip.IP, err)
	}
	if err := a.Reserve(net.IPAddr{IP: net.ParseIP("10.0.0.1")}); err == nil {
		t.Fatal("reserved an address outside the network")
	}
}
