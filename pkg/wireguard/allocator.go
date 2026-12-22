// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: © 2025 OpenCHAMI a Series of LF Projects, LLC

// Package wireguard implements userspace WireGuard helpers and utilities.
package wireguard

import (
	"errors"
	"net"
	"net/netip"
	"sync"
)

// ErrNoAvailableIPs is returned when every usable address in the network is
// reserved.
var ErrNoAvailableIPs = errors.New("no available IPs")

// IPAllocator manages IP reservations within a CIDR. Usable addresses are
// every address of the prefix except the network address and, for IPv4, the
// broadcast address.
type IPAllocator struct {
	network *net.IPNet
	prefix  netip.Prefix
	first   netip.Addr // network address + 1
	last    netip.Addr // broadcast - 1 (IPv4) or last address (IPv6)
	next    netip.Addr // where the next search starts
	used    map[netip.Addr]bool
	mu      sync.Mutex
}

// NewIPAllocator constructs an allocator for the provided CIDR.
func NewIPAllocator(cidr string) (*IPAllocator, error) {
	_, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return nil, err
	}
	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return nil, err
	}
	prefix = prefix.Masked()
	base := prefix.Addr()
	first := base.Next()
	last := lastAddr(prefix)
	if base.Is4() {
		last = last.Prev() // the broadcast address is not usable
	}
	a := &IPAllocator{
		network: ipnet,
		prefix:  prefix,
		first:   first,
		last:    last,
		next:    first,
		used:    make(map[netip.Addr]bool),
	}
	return a, nil
}

// lastAddr returns the highest address in p.
func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Addr().AsSlice()
	bits := p.Bits()
	for i := range b {
		for j := 0; j < 8; j++ {
			if i*8+j >= bits {
				b[i] |= 0x80 >> j
			}
		}
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}

func toAddr(ip net.IP) (netip.Addr, bool) {
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	a, ok := netip.AddrFromSlice(ip)
	return a.Unmap(), ok
}

// usable reports whether a is an address the allocator hands out.
func (a *IPAllocator) usable(addr netip.Addr) bool {
	return a.first.IsValid() && a.last.IsValid() &&
		addr.Compare(a.first) >= 0 && addr.Compare(a.last) <= 0
}

// Reserve marks an IP as used if it is within the configured network.
func (a *IPAllocator) Reserve(addr net.IPAddr) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	ip, ok := toAddr(addr.IP)
	if !ok || !a.prefix.Contains(ip) {
		return errors.New("IP not in subnet")
	}
	a.used[ip] = true
	return nil
}

// NextAvailable returns the next free usable IP address within the network.
// It searches from just after the last address it handed out, wraps once, and
// returns ErrNoAvailableIPs when every usable address is reserved.
func (a *IPAllocator) NextAvailable() (net.IPAddr, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.usable(a.first) || a.first.Compare(a.last) > 0 {
		return net.IPAddr{}, ErrNoAvailableIPs
	}
	start := a.next
	if !a.usable(start) {
		start = a.first
	}
	ip := start
	for {
		if !a.used[ip] {
			a.used[ip] = true
			a.next = ip.Next()
			if !a.usable(a.next) {
				a.next = a.first
			}
			return net.IPAddr{IP: net.IP(ip.AsSlice())}, nil
		}
		ip = ip.Next()
		if !a.usable(ip) {
			ip = a.first
		}
		if ip == start {
			return net.IPAddr{}, ErrNoAvailableIPs
		}
	}
}

// Release frees a previously reserved IP address.
func (a *IPAllocator) Release(addr net.IPAddr) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ip, ok := toAddr(addr.IP); ok {
		delete(a.used, ip)
	}
	return nil
}
