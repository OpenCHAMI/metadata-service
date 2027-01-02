// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC

package wireguard

import (
	"fmt"
	"net"

	"github.com/vishvananda/netlink"
)

// configureLink gives the tunnel interface the server's address and brings it up.
// The prefix length also gives the kernel its route to the peers.
func configureLink(dev *Device, serverIP net.IP, network *net.IPNet) error {
	name, err := dev.TUN.Name()
	if err != nil {
		return fmt.Errorf("failed to get TUN name: %w", err)
	}
	link, err := netlink.LinkByName(name)
	if err != nil {
		return fmt.Errorf("failed to find %s: %w", name, err)
	}
	addr := &netlink.Addr{IPNet: &net.IPNet{IP: serverIP, Mask: network.Mask}}
	if err := netlink.AddrReplace(link, addr); err != nil {
		return fmt.Errorf("failed to assign %s to %s: %w", addr.IPNet, name, err)
	}
	if err := netlink.LinkSetUp(link); err != nil {
		return fmt.Errorf("failed to bring up %s: %w", name, err)
	}
	return nil
}
