// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: © 2025 OpenCHAMI a Series of LF Projects, LLC

package wireguard

import (
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type memDevice struct {
	mu    sync.Mutex
	peers map[string]string
}

func (d *memDevice) SetPrivateKey(string) error { return nil }
func (d *memDevice) AddPeer(pub, allowed string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.peers[pub] = allowed
	return nil
}
func (d *memDevice) RemovePeer(pub string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.peers, pub)
	return nil
}
func (d *memDevice) Close() error                     { return nil }
func (d *memDevice) PublicKeyValue() string           { return "server-pub" }
func (d *memDevice) SetPublicKeyValue(string)         {}
func (d *memDevice) ListenPortValue() int             { return 51820 }
func (d *memDevice) PrivateKeyValue() (string, error) { return "server-priv", nil }

func newTestController(t *testing.T) (*Controller, string) {
	t.Helper()
	_, network, _ := net.ParseCIDR("100.97.0.0/16")
	alloc, err := NewIPAllocator(network.String())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "state.yaml")
	p, err := NewPersistence(file)
	if err != nil {
		t.Fatal(err)
	}
	return &Controller{
		Device:      &memDevice{peers: map[string]string{}},
		Network:     *network,
		ServerIP:    net.ParseIP("100.97.0.1"),
		Peers:       map[string]PeerState{},
		IPAllocator: alloc,
		Persistence: p,
	}, file
}

// Adding peers must not rewrite the whole state file once per peer under the
// peer lock: that made each add O(peers) and filling the device O(n^2).
func TestUpsertManyPeersIsNotQuadraticAndPersists(t *testing.T) {
	c, file := newTestController(t)
	const n = 5000
	start := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < 16; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := w; i < n; i += 16 {
				ip, err := c.IPAllocator.NextAvailable()
				if err != nil {
					t.Error(err)
					return
				}
				if err := c.UpsertPeer(fmt.Sprintf("peer-%d", i), fmt.Sprintf("key-%d", i), ip.IP.String()+"/32"); err != nil {
					t.Error(err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("%d upserts took %s", n, d)
	}
	if err := c.FlushPersist(); err != nil {
		t.Fatal(err)
	}
	p, _ := NewPersistence(file)
	st, err := p.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Peers) != n {
		t.Fatalf("persisted %d peers, want %d", len(st.Peers), n)
	}
}

func TestBackgroundWriterPersistsWithoutFlush(t *testing.T) {
	c, file := newTestController(t)
	c.persistDebounce = 10 * time.Millisecond
	if err := c.UpsertPeer("peer-a", "key-a", "100.97.0.9/32"); err != nil {
		t.Fatal(err)
	}
	p, _ := NewPersistence(file)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st, err := p.Load(); err == nil && len(st.Peers) == 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("state was never written")
}

// RemovePeerByID (the reconciler's path, after phone-home) must return the
// address to the pool, and UpsertPeer must reserve it.
func TestRemovePeerByIDReleasesAndUpsertReserves(t *testing.T) {
	c, _ := newTestController(t)
	if err := c.UpsertPeer("peer-a", "key-a", "100.97.0.2/32"); err != nil {
		t.Fatal(err)
	}
	if err := c.IPAllocator.Reserve(net.IPAddr{IP: net.ParseIP("100.97.0.1")}); err != nil {
		t.Fatal(err)
	}
	ip, err := c.IPAllocator.NextAvailable()
	if err != nil || ip.IP.String() == "100.97.0.2" {
		t.Fatalf("allocator handed out an upserted peer's address: %v %v", ip.IP, err)
	}
	if err := c.RemovePeerByID("peer-a"); err != nil {
		t.Fatal(err)
	}
	c.IPAllocator.mu.Lock()
	_, held := c.IPAllocator.used[mustAddr(t, "100.97.0.2")]
	c.IPAllocator.mu.Unlock()
	if held {
		t.Fatal("RemovePeerByID did not release 100.97.0.2")
	}
}

func mustAddr(t *testing.T, s string) netip.Addr {
	t.Helper()
	ip, ok := toAddr(net.ParseIP(s))
	if !ok {
		t.Fatal(s)
	}
	return ip
}

// A node that enrolls again with the same key gets a new peer while its old one
// is still waiting for its delayed removal. Removing the old peer must leave
// the new one on the device, with its own address.
func TestRemovingAPeerKeepsAnotherPeerWithTheSameKey(t *testing.T) {
	c, _ := newTestController(t)
	dev := c.Device.(*memDevice)
	for id, ip := range map[string]string{"old": "100.97.0.2/32", "new": "100.97.0.3/32"} {
		if err := c.UpsertPeer(id, "key-a", ip); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.RemovePeerByID("old"); err != nil {
		t.Fatal(err)
	}
	if got := dev.peers["key-a"]; got != "100.97.0.3/32" {
		t.Fatalf("device has %q for the key, want the new peer's 100.97.0.3/32", got)
	}
	if err := c.RemovePeerByID("new"); err != nil {
		t.Fatal(err)
	}
	if _, ok := dev.peers["key-a"]; ok {
		t.Fatal("the last peer with the key was removed but the device still has it")
	}
}
