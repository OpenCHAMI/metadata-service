// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC

//go:build !linux

package wireguard

import (
	"fmt"
	"net"
	"runtime"
)

func configureLink(*Device, net.IP, *net.IPNet) error {
	return fmt.Errorf("configuring the WireGuard interface is not supported on %s", runtime.GOOS)
}
