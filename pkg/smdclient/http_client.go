// Copyright © 2025 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package smdclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

const (
	smdGatewayPathPrefix = "/apis/smd"
	smdAPIVersionPath    = "/hsm/v2"
	bootLookupTimeout    = 2 * time.Second
)

// HTTPClient is an SMD client backed by the SMD HTTP API.
type HTTPClient struct {
	baseURL      string
	client       *http.Client
	cache        *smdCache
	jwt          string
	tokenFn      func() string
	tokenManager *ServiceTokenManager
	wgmu         sync.RWMutex
	wgip         map[string]string
}

// NewHTTPClient creates an SMD client backed by the SMD HTTP API.
func NewHTTPClient(baseURL, jwt string) *HTTPClient {
	return NewHTTPClientWithTokenProvider(baseURL, func() string {
		return strings.TrimSpace(jwt)
	})
}

// NewHTTPClientWithTokenProvider creates an SMD HTTP client using a dynamic
// token provider callback.
func NewHTTPClientWithTokenProvider(baseURL string, tokenFn func() string) *HTTPClient {
	return &HTTPClient{
		baseURL: normalizeBaseURL(baseURL),
		client: &http.Client{
			Timeout: 10 * time.Second,
		},
		cache:   newSMDCache(time.Minute),
		tokenFn: tokenFn,
		wgip:    make(map[string]string),
	}
}

// WithServiceTokenManager enables dynamic TokenSmith-backed auth for outbound SMD requests.
func (c *HTTPClient) WithServiceTokenManager(manager *ServiceTokenManager) *HTTPClient {
	c.tokenManager = manager
	return c
}

func normalizeBaseURL(baseURL string) string {
	trimmed := strings.TrimRight(baseURL, "/")
	if strings.Contains(trimmed, smdAPIVersionPath) {
		return trimmed
	}
	if strings.Contains(trimmed, smdGatewayPathPrefix) {
		return trimmed + smdAPIVersionPath
	}
	return trimmed + smdAPIVersionPath
}

// IDfromIP returns the component ID for a given IP address.
func (c *HTTPClient) IDfromIP(ip string) (string, error) {
	// SMD filters EthernetInterfaces by IPAddress and ignores keys it does
	// not know, so also check the answer: only an interface that holds ip
	// identifies the caller.
	params := url.Values{}
	params.Set("IPAddress", ip)
	ctx, cancel := context.WithTimeout(context.Background(), bootLookupTimeout)
	defer cancel()
	body, err := c.getRawWithContext(ctx, "/Inventory/EthernetInterfaces", params)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(string(body)) == "" {
		return "", fmt.Errorf("%w for IP %s", ErrComponentNotFound, ip)
	}

	var resp []compEthInterfaceV2
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", err
	}
	var owner string
	for _, iface := range resp {
		if iface.ComponentID == "" {
			continue
		}
		for _, mapping := range iface.IPAddresses {
			if mapping.IPAddress == ip {
				if owner != "" && owner != iface.ComponentID {
					return "", fmt.Errorf("%w for %s", ErrAmbiguousIPOwner, ip)
				}
				owner = iface.ComponentID
				break
			}
		}
	}
	if owner != "" {
		return owner, nil
	}
	return "", fmt.Errorf("%w for IP %s", ErrComponentNotFound, ip)
}

// IDfromWGIP returns the component ID for a given WireGuard IP address.
func (c *HTTPClient) IDfromWGIP(wgip string) (string, error) {
	c.wgmu.RLock()
	defer c.wgmu.RUnlock()
	for id, storedWGIP := range c.wgip {
		if storedWGIP == wgip {
			return id, nil
		}
	}
	return "", fmt.Errorf("no component found for WireGuard IP %s", wgip)
}

// IPfromID returns the IP address for a given component ID (HMN-first).
func (c *HTTPClient) IPfromID(id string) (string, error) {
	ifaces, err := c.EthernetInterfaces(id)
	if err != nil {
		return "", err
	}
	if ip := pickHMNIP(ifaces); ip != "" {
		return ip, nil
	}
	if component, err := c.ComponentInformation(id); err == nil && component.IP != "" {
		return component.IP, nil
	}
	return "", fmt.Errorf("no IP found for ID %s", id)
}

// MACfromID returns the MAC address for a given component ID (HMN-first).
func (c *HTTPClient) MACfromID(id string) (string, error) {
	ifaces, err := c.EthernetInterfaces(id)
	if err != nil {
		return "", err
	}
	if mac := pickHMNMAC(ifaces); mac != "" {
		return mac, nil
	}
	if component, err := c.ComponentInformation(id); err == nil && component.MAC != "" {
		return component.MAC, nil
	}
	return "", fmt.Errorf("no MAC found for ID %s", id)
}

// ComponentInformation returns detailed information about a component.
func (c *HTTPClient) ComponentInformation(id string) (*Component, error) {
	if component, ok := c.cache.getComponent(id); ok {
		return component, nil
	}

	path := fmt.Sprintf("/State/Components/%s", id)
	body, err := c.getComponentRaw(path, id)
	if err != nil {
		return nil, err
	}

	var single componentResponse
	if err := json.Unmarshal(body, &single); err == nil && single.ID != "" {
		ip := single.IP
		if ip == "" {
			ip = single.IPAddress
		}
		component := &Component{ID: single.ID, NID: single.NID, Role: single.Role, MAC: single.MAC, IP: ip}
		c.cache.setComponent(id, component)
		return component, nil
	}

	var list componentListResponse
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, err
	}
	if len(list.Components) == 0 {
		return nil, fmt.Errorf("%w for ID %s", ErrComponentNotFound, id)
	}
	ip := list.Components[0].IP
	if ip == "" {
		ip = list.Components[0].IPAddress
	}
	component := &Component{ID: list.Components[0].ID, NID: list.Components[0].NID, Role: list.Components[0].Role, MAC: list.Components[0].MAC, IP: ip}
	c.cache.setComponent(id, component)
	return component, nil
}

// GroupMembership returns the list of groups a component belongs to.
func (c *HTTPClient) GroupMembership(id string) ([]string, error) {
	path := fmt.Sprintf("/memberships/%s", id)
	body, err := c.getComponentRaw(path, id)
	if err != nil {
		return nil, err
	}

	var resp membershipResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, err
	}
	if len(resp.GroupLabels) > 0 {
		return resp.GroupLabels, nil
	}
	if len(resp.Groups) > 0 {
		return resp.Groups, nil
	}
	return []string{}, nil
}

// AddWGIP records the allocated WireGuard IP for a component.
func (c *HTTPClient) AddWGIP(id, wgip string) error {
	c.wgmu.Lock()
	defer c.wgmu.Unlock()
	c.wgip[id] = wgip
	return nil
}

// WGIPfromID returns the stored WireGuard IP for a component.
func (c *HTTPClient) WGIPfromID(id string) (string, error) {
	c.wgmu.RLock()
	defer c.wgmu.RUnlock()
	if ip, ok := c.wgip[id]; ok {
		return ip, nil
	}
	return "", fmt.Errorf("no WGIP found for ID %s", id)
}

// EthernetNICInfo returns the list of network interfaces from RedfishSystemInfo.
func (c *HTTPClient) EthernetNICInfo(id string) ([]EthernetNIC, error) {
	if nics, ok := c.cache.getEthernetNICs(id); ok {
		return nics, nil
	}

	path := fmt.Sprintf("/Inventory/ComponentEndpoints/%s", id)
	ctx, cancel := context.WithTimeout(context.Background(), bootLookupTimeout)
	defer cancel()
	var resp componentEndpointResponse
	if err := c.doGet(ctx, path, nil, &resp); err != nil {
		return nil, err
	}

	var nics []EthernetNIC
	if resp.RedfishSystemInfo != nil {
		for _, nic := range resp.RedfishSystemInfo.EthNICInfo {
			ifaceEnabled := false
			if nic.InterfaceEnabled != nil {
				ifaceEnabled = *nic.InterfaceEnabled
			}
			nics = append(nics, EthernetNIC{
				RedfishID:           nic.RedfishID,
				Description:         nic.Description,
				MACAddress:          nic.MACAddress,
				PermanentMACAddress: nic.PermanentMACAddress,
				InterfaceEnabled:    ifaceEnabled,
			})
		}
	}

	c.cache.setEthernetNICs(id, nics)
	return nics, nil
}

// EthernetInterfaces returns the list of EthernetInterface entries for a component.
func (c *HTTPClient) EthernetInterfaces(id string) ([]EthernetInterface, error) {
	if ifaces, ok := c.cache.getEthernetIfaces(id); ok {
		return ifaces, nil
	}

	params := url.Values{}
	params.Set("ComponentID", id)
	ctx, cancel := context.WithTimeout(context.Background(), bootLookupTimeout)
	defer cancel()
	var resp []compEthInterfaceV2
	if err := c.doGet(ctx, "/Inventory/EthernetInterfaces", params, &resp); err != nil {
		return nil, err
	}
	ifaces := make([]EthernetInterface, 0, len(resp))
	for _, iface := range resp {
		ipMappings := make([]IPMapping, 0, len(iface.IPAddresses))
		for _, ip := range iface.IPAddresses {
			ipMappings = append(ipMappings, IPMapping(ip))
		}
		ifaces = append(ifaces, EthernetInterface{
			ID:          iface.ID,
			Description: iface.Description,
			MACAddress:  iface.MACAddress,
			IPAddresses: ipMappings,
			ComponentID: iface.ComponentID,
			Type:        iface.Type,
		})
	}
	c.cache.setEthernetIfaces(id, ifaces)
	return ifaces, nil
}

func (c *HTTPClient) getComponentRaw(path, id string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), bootLookupTimeout)
	defer cancel()

	body, err := c.getRawWithContext(ctx, path, nil)
	var status *smdResponseError
	if errors.As(err, &status) && status.code == http.StatusNotFound {
		return nil, fmt.Errorf("%w for ID %s", ErrComponentNotFound, id)
	}
	return body, err
}

func (c *HTTPClient) doGet(ctx context.Context, path string, params url.Values, out any) error {
	body, err := c.getRawWithContext(ctx, path, params)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}

type smdResponseError struct {
	code int
	body string
}

func (e *smdResponseError) Error() string {
	return fmt.Sprintf("smd request failed (%d): %s", e.code, e.body)
}

func (c *HTTPClient) getRawWithContext(ctx context.Context, path string, params url.Values) ([]byte, error) {
	fullURL := c.baseURL + path
	if len(params) > 0 {
		fullURL += "?" + params.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, err
	}
	if c.tokenManager != nil {
		log.Debug().
			Str("method", "GET").
			Str("path", path).
			Msg("Requesting dynamic auth token for SMD request")
		token, tokenErr := c.tokenManager.GetToken(req.Context())
		if tokenErr != nil {
			log.Error().
				Err(tokenErr).
				Str("method", "GET").
				Str("path", path).
				Msg("Failed to get dynamic SMD auth token")
			return nil, fmt.Errorf("failed to get dynamic SMD auth token: %w", tokenErr)
		}
		log.Debug().
			Str("method", "GET").
			Str("path", path).
			Msg("Dynamic auth token obtained successfully")
		req.Header.Set("Authorization", "Bearer "+token)
	} else {
		token := c.jwt
		if c.tokenFn != nil {
			token = strings.TrimSpace(c.tokenFn())
		}
		if token != "" {
			log.Debug().
				Str("method", "GET").
				Str("path", path).
				Msg("Using static auth token for SMD request")
			req.Header.Set("Authorization", "Bearer "+token)
		} else {
			log.Warn().
				Str("method", "GET").
				Str("path", path).
				Msg("No auth token available for SMD request")
		}
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, &smdResponseError{code: resp.StatusCode, body: strings.TrimSpace(string(body))}
	}
	return body, nil
}

// ListComponents returns all components from SMD.
func (c *HTTPClient) ListComponents() ([]*Component, error) {
	var resp componentListResponse
	if err := c.doGet(context.Background(), "/State/Components", nil, &resp); err != nil {
		return nil, err
	}

	result := make([]*Component, 0, len(resp.Components))
	for _, item := range resp.Components {
		ip := item.IP
		if ip == "" {
			ip = item.IPAddress
		}
		component := &Component{
			ID:   item.ID,
			NID:  item.NID,
			Role: item.Role,
			MAC:  item.MAC,
			IP:   ip,
		}
		result = append(result, component)
		c.cache.setComponent(component.ID, component)
	}
	return result, nil
}

// BulkGroupMemberships retrieves group memberships for all components in a single call.
func (c *HTTPClient) BulkGroupMemberships() (map[string][]string, error) {
	var resp []membershipResponse
	if err := c.doGet(context.Background(), "/memberships", nil, &resp); err != nil {
		return nil, err
	}

	result := make(map[string][]string, len(resp))
	for _, membership := range resp {
		groups := membership.GroupLabels
		if len(groups) == 0 {
			groups = membership.Groups
		}
		if membership.ID != "" {
			result[membership.ID] = groups
		}
	}
	return result, nil
}

// BulkEthernetInterfaces retrieves all EthernetInterfaces for all components in a single call.
func (c *HTTPClient) BulkEthernetInterfaces() (map[string][]EthernetInterface, error) {
	var resp []compEthInterfaceV2
	if err := c.doGet(context.Background(), "/Inventory/EthernetInterfaces", nil, &resp); err != nil {
		return nil, err
	}

	result := make(map[string][]EthernetInterface)
	for _, iface := range resp {
		if iface.ComponentID == "" {
			continue
		}

		ipMappings := make([]IPMapping, 0, len(iface.IPAddresses))
		for _, ip := range iface.IPAddresses {
			ipMappings = append(ipMappings, IPMapping(ip))
		}

		ethIface := EthernetInterface{
			ID:          iface.ID,
			Description: iface.Description,
			MACAddress:  iface.MACAddress,
			IPAddresses: ipMappings,
			ComponentID: iface.ComponentID,
			Type:        iface.Type,
		}

		result[iface.ComponentID] = append(result[iface.ComponentID], ethIface)
	}

	// Cache the results
	for componentID, ifaces := range result {
		c.cache.setEthernetIfaces(componentID, ifaces)
	}

	return result, nil
}

// BulkEthernetNICInfo retrieves EthernetNIC info for all components in a single call.
func (c *HTTPClient) BulkEthernetNICInfo() (map[string][]EthernetNIC, error) {
	// Use the bulk ComponentEndpoints API to get all endpoints at once
	var resp struct {
		ComponentEndpoints []componentEndpointResponse `json:"ComponentEndpoints"`
	}

	if err := c.doGet(context.Background(), "/Inventory/ComponentEndpoints", nil, &resp); err != nil {
		return nil, err
	}

	result := make(map[string][]EthernetNIC)

	for _, endpoint := range resp.ComponentEndpoints {
		if endpoint.ID == "" {
			continue
		}

		var nics []EthernetNIC
		if endpoint.RedfishSystemInfo != nil {
			for _, nic := range endpoint.RedfishSystemInfo.EthNICInfo {
				ifaceEnabled := false
				if nic.InterfaceEnabled != nil {
					ifaceEnabled = *nic.InterfaceEnabled
				}
				nics = append(nics, EthernetNIC{
					RedfishID:           nic.RedfishID,
					Description:         nic.Description,
					MACAddress:          nic.MACAddress,
					PermanentMACAddress: nic.PermanentMACAddress,
					InterfaceEnabled:    ifaceEnabled,
				})
			}
		}

		result[endpoint.ID] = nics
		c.cache.setEthernetNICs(endpoint.ID, nics)
	}

	return result, nil
}

type componentResponse struct {
	ID        string `json:"ID"`
	NID       int64  `json:"NID"`
	Role      string `json:"Role"`
	MAC       string `json:"MAC,omitempty"`
	IP        string `json:"IP,omitempty"`
	IPAddress string `json:"IPAddress,omitempty"`
}

type componentListResponse struct {
	Components []componentResponse `json:"Components"`
}

type membershipResponse struct {
	ID          string   `json:"id"`
	GroupLabels []string `json:"groupLabels"`
	Groups      []string `json:"Groups"`
}

type compEthInterfaceV2 struct {
	ID          string             `json:"ID"`
	Description string             `json:"Description"`
	MACAddress  string             `json:"MACAddress"`
	IPAddresses []compEthIPMapping `json:"IPAddresses"`
	ComponentID string             `json:"ComponentID"`
	Type        string             `json:"Type"`
}

type compEthIPMapping struct {
	IPAddress string `json:"IPAddress"`
	Network   string `json:"Network,omitempty"`
}

type componentEndpointResponse struct {
	ID                string             `json:"ID"`
	RedfishSystemInfo *redfishSystemInfo `json:"RedfishSystemInfo"`
}

type redfishSystemInfo struct {
	EthNICInfo []ethernetNICInfo `json:"EthernetNICInfo"`
}

type ethernetNICInfo struct {
	RedfishID           string `json:"RedfishId"`
	Description         string `json:"Description"`
	MACAddress          string `json:"MACAddress"`
	PermanentMACAddress string `json:"PermanentMACAddress"`
	InterfaceEnabled    *bool  `json:"InterfaceEnabled"`
}

type smdCache struct {
	mu         sync.RWMutex
	ttl        time.Duration
	components map[string]cachedComponent
	ethIfaces  map[string]cachedEthernetIfaces
	ethNICs    map[string]cachedEthernetNICs
}

type cachedComponent struct {
	value   *Component
	expires time.Time
}

type cachedEthernetIfaces struct {
	value   []EthernetInterface
	expires time.Time
}

type cachedEthernetNICs struct {
	value   []EthernetNIC
	expires time.Time
}

func newSMDCache(ttl time.Duration) *smdCache {
	return &smdCache{
		ttl:        ttl,
		components: make(map[string]cachedComponent),
		ethIfaces:  make(map[string]cachedEthernetIfaces),
		ethNICs:    make(map[string]cachedEthernetNICs),
	}
}

func (c *smdCache) getComponent(id string) (*Component, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entry, ok := c.components[id]
	if !ok || time.Now().After(entry.expires) {
		return nil, false
	}
	copy := *entry.value
	return &copy, true
}

func (c *smdCache) setComponent(id string, component *Component) {
	if component == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	copy := *component
	c.components[id] = cachedComponent{value: &copy, expires: time.Now().Add(c.ttl)}
}

func (c *smdCache) getEthernetIfaces(id string) ([]EthernetInterface, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entry, ok := c.ethIfaces[id]
	if !ok || time.Now().After(entry.expires) {
		return nil, false
	}
	result := make([]EthernetInterface, len(entry.value))
	copy(result, entry.value)
	return result, true
}

func (c *smdCache) setEthernetIfaces(id string, ifaces []EthernetInterface) {
	c.mu.Lock()
	defer c.mu.Unlock()
	copyIfaces := make([]EthernetInterface, len(ifaces))
	copy(copyIfaces, ifaces)
	c.ethIfaces[id] = cachedEthernetIfaces{value: copyIfaces, expires: time.Now().Add(c.ttl)}
}

func (c *smdCache) getEthernetNICs(id string) ([]EthernetNIC, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entry, ok := c.ethNICs[id]
	if !ok || time.Now().After(entry.expires) {
		return nil, false
	}
	result := make([]EthernetNIC, len(entry.value))
	copy(result, entry.value)
	return result, true
}

func (c *smdCache) setEthernetNICs(id string, nics []EthernetNIC) {
	c.mu.Lock()
	defer c.mu.Unlock()
	copyNics := make([]EthernetNIC, len(nics))
	copy(copyNics, nics)
	c.ethNICs[id] = cachedEthernetNICs{value: copyNics, expires: time.Now().Add(c.ttl)}
}
