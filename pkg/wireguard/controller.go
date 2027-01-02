// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: © 2025 OpenCHAMI a Series of LF Projects, LLC

package wireguard

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/curve25519"
)

type contextKey string

// ControllerContextKey tags request contexts with an attached WireGuard controller.
const ControllerContextKey contextKey = "wireguard-controller"

// Controller manages peer lifecycle with userspace device
// Controller manages peers, allocations, and device configuration.
type Controller struct {
	Device      DeviceAPI
	Network     net.IPNet
	ServerIP    net.IP
	Peers       map[string]PeerState // key: peer identifier (clientIP or resource UID)
	PeersMutex  sync.RWMutex
	IPAllocator *IPAllocator
	Persistence *Persistence

	// persistence writer: changes mark the state dirty and one background
	// goroutine writes it, outside PeersMutex, coalescing bursts.
	persistOnce   sync.Once
	persistKick   chan struct{}
	persistDone   chan struct{}
	persistMu     sync.Mutex
	persistQueued int // changes not yet written
	// persistDebounce is how long the writer waits after a change before it
	// writes, so a burst of peer changes becomes one write (default 200ms).
	persistDebounce time.Duration
}

// PeerState tracks the configured state for a peer.
type PeerState struct {
	PublicKey string
	VPNIP     string
	ClientIP  string
	AllowedIP string
}

// NewController initializes a WireGuard controller with userspace device and optional persistence.
func NewController(interfaceName string, serverIP net.IP, network *net.IPNet, listenPort int, persistenceFile string) (*Controller, error) {
	dev, err := NewDevice(interfaceName, listenPort)
	if err != nil {
		return nil, fmt.Errorf("failed to create userspace device: %w", err)
	}

	// Without an address and the link up, handshakes complete but the kernel
	// drops everything that comes out of the tunnel.
	if err := configureLink(dev, serverIP, network); err != nil {
		_ = dev.Close()
		return nil, err
	}

	allocator, err := NewIPAllocator(network.String())
	if err != nil {
		_ = dev.Close()
		return nil, fmt.Errorf("failed to create IP allocator: %w", err)
	}
	if err := allocator.Reserve(net.IPAddr{IP: serverIP}); err != nil {
		_ = dev.Close()
		return nil, fmt.Errorf("failed to reserve server IP: %w", err)
	}

	var persistence *Persistence
	var privKey, pubKey string
	var peers map[string]PeerState

	// Initialize persistence layer
	if persistenceFile != "" {
		p, err := NewPersistence(persistenceFile)
		if err != nil {
			_ = dev.Close()
			return nil, fmt.Errorf("failed to initialize persistence: %w", err)
		}
		persistence = p

		// Try to load persisted state
		state, err := p.Load()
		if err != nil {
			fmt.Printf("Warning: failed to load persisted state: %v; regenerating\n", err)
		} else if state.ServerPrivateKey != "" {
			// Use persisted keys
			privKey = state.ServerPrivateKey
			pubKey = state.ServerPublicKey
			peers = reconstructPeersFromState(state, allocator)
		}
	}

	// Generate new keys if not loaded from persistence
	if privKey == "" {
		priv, pub, err := generateKeypair()
		if err != nil {
			_ = dev.Close()
			return nil, fmt.Errorf("failed to generate wireguard keypair: %w", err)
		}
		privKey = priv
		pubKey = pub
	}

	if err := dev.SetPrivateKey(privKey); err != nil {
		_ = dev.Close()
		return nil, fmt.Errorf("failed to set private key: %w", err)
	}
	dev.SetPublicKeyValue(pubKey)

	// Restore persisted peers to the device
	for _, peer := range peers {
		if err := dev.AddPeer(peer.PublicKey, peer.AllowedIP); err != nil {
			fmt.Printf("Warning: failed to restore peer %s: %v\n", peer.PublicKey, err)
		}
	}

	if peers == nil {
		peers = make(map[string]PeerState)
	}

	return &Controller{
		Device:      dev,
		Network:     *network,
		ServerIP:    serverIP,
		Peers:       peers,
		PeersMutex:  sync.RWMutex{},
		IPAllocator: allocator,
		Persistence: persistence,
	}, nil
}

// AddPeer allocates a VPN IP and configures a peer keyed by client IP.
func (c *Controller) AddPeer(clientIP, publicKey string) (string, error) {
	c.PeersMutex.Lock()
	defer c.PeersMutex.Unlock()

	if peer, ok := c.Peers[clientIP]; ok {
		return peer.VPNIP, nil
	}

	ip, err := c.IPAllocator.NextAvailable()
	if err != nil {
		return "", fmt.Errorf("failed to allocate VPN IP: %w", err)
	}
	vpnIP := ip.IP.String()

	if err := c.Device.AddPeer(publicKey, vpnIP+"/32"); err != nil {
		_ = c.IPAllocator.Release(ip)
		return "", fmt.Errorf("failed to add peer: %w", err)
	}

	c.Peers[clientIP] = PeerState{PublicKey: publicKey, VPNIP: vpnIP, ClientIP: clientIP}

	c.schedulePersist()

	return vpnIP, nil
}

// UpsertPeer configures a peer using a provided allowed IP (CIDR) and identifier.
// This is used by the WireGuardPeer resource reconciliation path.
// UpsertPeer configures a peer keyed by an identifier with an explicit allowed CIDR.
func (c *Controller) UpsertPeer(peerID, publicKey, allowedIP string) error {
	c.PeersMutex.Lock()
	defer c.PeersMutex.Unlock()

	if peer, ok := c.Peers[peerID]; ok {
		// If unchanged, no-op
		if peer.PublicKey == publicKey && peer.AllowedIP == allowedIP {
			return nil
		}
		// Update existing peer in device
		if err := c.Device.AddPeer(publicKey, allowedIP); err != nil {
			return fmt.Errorf("failed to update peer: %w", err)
		}
		c.Peers[peerID] = PeerState{PublicKey: publicKey, AllowedIP: allowedIP, VPNIP: peer.VPNIP, ClientIP: peer.ClientIP}

		c.schedulePersist()
		return nil
	}

	if err := c.Device.AddPeer(publicKey, allowedIP); err != nil {
		return fmt.Errorf("failed to add peer: %w", err)
	}
	// When provided allowedIP already includes mask, store IP portion for display if parseable
	ip, _, _ := net.ParseCIDR(allowedIP)
	vpn := ""
	if ip != nil {
		vpn = ip.String()
		// Keep the allocator in step with configured peers; reserving an
		// address /wg-init already allocated is a no-op.
		if c.IPAllocator != nil {
			_ = c.IPAllocator.Reserve(net.IPAddr{IP: ip})
		}
	}
	c.Peers[peerID] = PeerState{PublicKey: publicKey, AllowedIP: allowedIP, VPNIP: vpn, ClientIP: peerID}

	c.schedulePersist()
	return nil
}

// RemovePeerByID removes a peer tracked by resource ID.
func (c *Controller) RemovePeerByID(peerID string) error {
	c.PeersMutex.Lock()
	defer c.PeersMutex.Unlock()
	peer, ok := c.Peers[peerID]
	if !ok {
		return fmt.Errorf("peer not found: %s", peerID)
	}
	if err := c.removeDevicePeer(peerID, peer.PublicKey); err != nil {
		return err
	}
	if ip := peerIP(peer); ip != nil && c.IPAllocator != nil {
		_ = c.IPAllocator.Release(net.IPAddr{IP: ip})
	}
	delete(c.Peers, peerID)

	c.schedulePersist()
	return nil
}

// removeDevicePeer takes id's peer off the device. The device knows peers only
// by public key, so when a node has enrolled again with the same key, removing
// the old peer would take the new one's tunnel down. The device then keeps the
// key, set to the address of the peer that remains. Must be called with
// PeersMutex held.
func (c *Controller) removeDevicePeer(id, publicKey string) error {
	for otherID, other := range c.Peers {
		if otherID == id || other.PublicKey != publicKey {
			continue
		}
		allowedIP := other.AllowedIP
		if allowedIP == "" {
			allowedIP = other.VPNIP + "/32"
		}
		if err := c.Device.AddPeer(publicKey, allowedIP); err != nil {
			return fmt.Errorf("failed to keep peer %s: %w", otherID, err)
		}
		return nil
	}
	if err := c.Device.RemovePeer(publicKey); err != nil {
		return fmt.Errorf("failed to remove peer: %w", err)
	}
	return nil
}

// PeerIDs returns the identifiers of all configured peers.
func (c *Controller) PeerIDs() []string {
	c.PeersMutex.RLock()
	defer c.PeersMutex.RUnlock()

	ids := make([]string, 0, len(c.Peers))
	for id := range c.Peers {
		ids = append(ids, id)
	}
	return ids
}

// GetPeerVPNIP returns the peer VPN IP for the provided peer identifier.
func (c *Controller) GetPeerVPNIP(peerID string) (string, bool) {
	c.PeersMutex.RLock()
	defer c.PeersMutex.RUnlock()

	peer, ok := c.Peers[peerID]
	if !ok || peer.VPNIP == "" {
		return "", false
	}
	return peer.VPNIP, true
}

// RemovePeer removes a peer tracked by client IP and releases its allocation.
func (c *Controller) RemovePeer(clientIP string) error {
	c.PeersMutex.Lock()
	defer c.PeersMutex.Unlock()
	peer, ok := c.Peers[clientIP]
	if !ok {
		return fmt.Errorf("peer not found: %s", clientIP)
	}
	if err := c.removeDevicePeer(clientIP, peer.PublicKey); err != nil {
		return err
	}
	_ = c.IPAllocator.Release(net.IPAddr{IP: net.ParseIP(peer.VPNIP)})
	delete(c.Peers, clientIP)

	c.schedulePersist()
	return nil
}

// PublicKey returns the controller's server public key.
func (c *Controller) PublicKey() string { return c.Device.PublicKeyValue() }

// ListenPort returns the configured WireGuard listen port.
func (c *Controller) ListenPort() int { return c.Device.ListenPortValue() }

// ServerIPString returns the server IP as a string.
func (c *Controller) ServerIPString() string { return c.ServerIP.String() }

// generateKeypair creates base64-encoded private and public keys compatible with wireguard-go IPC
// NormalizePublicKey decodes a WireGuard public key and returns canonical base64.
func NormalizePublicKey(publicKey string) (string, error) {
	trimmed := strings.TrimSpace(publicKey)
	if trimmed == "" {
		return "", fmt.Errorf("public_key is required")
	}
	decoded, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		return "", fmt.Errorf("public_key must be valid base64")
	}
	if len(decoded) != 32 {
		return "", fmt.Errorf("public_key must decode to 32 bytes")
	}
	return base64.StdEncoding.EncodeToString(decoded), nil
}

func generateKeypair() (private string, public string, err error) {
	// WireGuard keys are 32 bytes; encode base64
	privBytes := make([]byte, 32)
	if _, err = rand.Read(privBytes); err != nil {
		return "", "", err
	}
	private = base64.StdEncoding.EncodeToString(privBytes)
	public, err = derivePublicKey(private)
	return
}

// derivePublicKey computes the base64-encoded Curve25519 public key from a base64 private key.
func derivePublicKey(private string) (string, error) {
	privBytes, err := base64.StdEncoding.DecodeString(private)
	if err != nil {
		return "", fmt.Errorf("decode private key: %w", err)
	}
	if len(privBytes) != 32 {
		return "", fmt.Errorf("private key must be 32 bytes, got %d", len(privBytes))
	}
	pubBytes, err := curve25519.X25519(privBytes, curve25519.Basepoint)
	if err != nil {
		return "", fmt.Errorf("derive public key: %w", err)
	}
	return base64.StdEncoding.EncodeToString(pubBytes), nil
}

// peerIP is the peer's tunnel address, from VPNIP or else AllowedIP.
func peerIP(p PeerState) net.IP {
	if ip := net.ParseIP(p.VPNIP); ip != nil {
		return ip
	}
	if ip, _, err := net.ParseCIDR(p.AllowedIP); err == nil {
		return ip
	}
	return nil
}

// schedulePersist records that the state changed and wakes the writer. It
// never blocks and never does I/O, so it is safe with PeersMutex held.
func (c *Controller) schedulePersist() {
	if c.Persistence == nil {
		return
	}
	c.persistOnce.Do(func() {
		c.persistKick = make(chan struct{}, 1)
		c.persistDone = make(chan struct{}, 1)
		go c.persistLoop()
	})
	c.persistMu.Lock()
	c.persistQueued++
	c.persistMu.Unlock()
	select {
	case c.persistKick <- struct{}{}:
	default:
	}
}

func (c *Controller) persistLoop() {
	wait := c.persistDebounce
	if wait <= 0 {
		wait = 200 * time.Millisecond
	}
	for range c.persistKick {
		time.Sleep(wait)
		c.persistMu.Lock()
		n := c.persistQueued
		c.persistQueued = 0
		c.persistMu.Unlock()
		if n == 0 {
			continue
		}
		c.PeersMutex.RLock()
		state, err := c.snapshotState()
		c.PeersMutex.RUnlock()
		if err == nil {
			err = c.Persistence.Save(state)
		}
		if err != nil {
			fmt.Printf("Warning: failed to persist controller state: %v\n", err)
		}
		select {
		case c.persistDone <- struct{}{}:
		default:
		}
	}
}

// FlushPersist writes any pending state change now, outside PeersMutex.
func (c *Controller) FlushPersist() error {
	if c.Persistence == nil {
		return nil
	}
	c.persistMu.Lock()
	c.persistQueued = 0
	c.persistMu.Unlock()
	c.PeersMutex.RLock()
	state, err := c.snapshotState()
	c.PeersMutex.RUnlock()
	if err != nil {
		return err
	}
	return c.Persistence.Save(state)
}

// snapshotState builds the serializable state. Must be called with
// PeersMutex held (read or write).
func (c *Controller) snapshotState() (*ControllerState, error) {
	privKey, err := c.Device.PrivateKeyValue()
	if err != nil {
		return nil, fmt.Errorf("get private key: %w", err)
	}

	// Collect all peers for serialization
	peers := make([]PersistentPeerState, 0, len(c.Peers))
	for _, peer := range c.Peers {
		peers = append(peers, PersistentPeerState{
			PeerID:    peer.ClientIP,
			PublicKey: peer.PublicKey,
			VPNIP:     peer.VPNIP,
			ClientIP:  peer.ClientIP,
			AllowedIP: peer.AllowedIP,
		})
	}

	state := &ControllerState{
		Version:          "1",
		ServerPrivateKey: privKey,
		ServerPublicKey:  c.Device.PublicKeyValue(),
		// AllocatedIPs derived from peer VPNIPs for portability
		AllocatedIPs: collectAllocatedIPsFromPeers(peers),
		Peers:        peers,
	}

	return state, nil
}

// reconstructPeersFromState restores peers from persisted state.
// Skips peers that cannot be restored to the allocator.
func reconstructPeersFromState(state *ControllerState, allocator *IPAllocator) map[string]PeerState {
	peers := make(map[string]PeerState)
	for _, pp := range state.Peers {
		// Re-reserve the VPN IP if present
		if pp.VPNIP != "" {
			if err := allocator.Reserve(net.IPAddr{IP: net.ParseIP(pp.VPNIP)}); err != nil {
				fmt.Printf("Warning: failed to reserve VPN IP %s: %v\n", pp.VPNIP, err)
			}
		}
		peers[pp.PeerID] = PeerState{
			PublicKey: pp.PublicKey,
			VPNIP:     pp.VPNIP,
			ClientIP:  pp.ClientIP,
			AllowedIP: pp.AllowedIP,
		}
	}
	return peers
}

// collectAllocatedIPsFromPeers extracts VPN IPs from peer states.
func collectAllocatedIPsFromPeers(peers []PersistentPeerState) []string {
	ips := make([]string, 0, len(peers))
	for _, p := range peers {
		if p.VPNIP != "" {
			ips = append(ips, p.VPNIP)
		}
	}
	return ips
}
