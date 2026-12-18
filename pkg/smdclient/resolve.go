// Copyright © 2025 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package smdclient

import (
	"errors"
	"fmt"
)

// ErrAmbiguousIPOwner reports that multiple components claim a management IP.
var ErrAmbiguousIPOwner = errors.New("ambiguous IP owner")

// addIPOwner records conflicting claims as a present key with an empty owner.
// Further claims cannot make that address unique again within the same index.
func addIPOwner(owners map[string]string, ip, id string) {
	if ip == "" || id == "" {
		return
	}
	if previous, found := owners[ip]; found && previous != id {
		owners[ip] = ""
		return
	}
	owners[ip] = id
}

// ResolveComponentID returns the component ID for a request IP, preferring a
// WireGuard reverse lookup before falling back to a direct IP lookup.
func ResolveComponentID(client SMDClient, ip string) (string, error) {
	if client == nil {
		return "", fmt.Errorf("nil SMD client")
	}

	if resolver, ok := client.(ComponentResolver); ok {
		id, err := resolver.ResolveComponentID(ip)
		if errors.Is(err, ErrAmbiguousIPOwner) || (err == nil && id != "") {
			return id, err
		}
	}

	if id, err := client.IDfromWGIP(ip); err == nil && id != "" {
		return id, nil
	}

	if id, err := client.IDfromIP(ip); errors.Is(err, ErrAmbiguousIPOwner) || (err == nil && id != "") {
		return id, err
	}

	return "", fmt.Errorf("no component found for IP %s", ip)
}
