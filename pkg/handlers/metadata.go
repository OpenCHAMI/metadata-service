// Copyright © 2025 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package handlers

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/openchami/fabrica/pkg/fabrica"
	cloudinitv1 "github.com/openchami/metadata-service/apis/cloud-init.openchami.io/v1"
	"github.com/openchami/metadata-service/internal/requestip"
	"github.com/openchami/metadata-service/pkg/smdclient"
	"github.com/rs/zerolog/log"
	"gopkg.in/yaml.v3"
)

// Store defines the interface for data storage operations
type Store interface {
	GetClusterDefaults() (*ClusterDefaults, error)
	GetInstanceInfo(id string) (*InstanceInfo, error)
	GetGroupData(name string) (*cloudinitv1.Group, error)
}

// ClusterDefaults holds cluster-wide default configuration
type ClusterDefaults struct {
	BaseURL          string   `json:"base_url"`
	CloudProvider    string   `json:"cloud_provider"`
	Region           string   `json:"region"`
	AvailabilityZone string   `json:"availability_zone"`
	ClusterName      string   `json:"cluster_name"`
	ShortName        string   `json:"short_name"`
	NidLength        int      `json:"nid_length"`
	PublicKeys       []string `json:"public_keys"`
}

// InstanceInfo holds instance-specific configuration
type InstanceInfo struct {
	InstanceID       string           `json:"instance_id"`
	LocalHostname    string           `json:"local_hostname"`
	Hostname         string           `json:"hostname"`
	CloudInitBaseURL string           `json:"cloud_init_base_url"`
	PublicKeys       []string         `json:"public_keys"`
	Metadata         fabrica.Metadata `json:"metadata"`
}

// MetaData represents the metadata structure returned to cloud-init clients
type MetaData struct {
	InstanceID    string       `json:"instance-id" yaml:"instance-id"`
	LocalHostname string       `json:"local-hostname" yaml:"local-hostname"`
	Hostname      string       `json:"hostname" yaml:"hostname"`
	ClusterName   string       `json:"cluster-name" yaml:"cluster-name"`
	InstanceData  InstanceData `json:"instance-data" yaml:"instance_data"`
}

// InstanceData contains detailed instance information for cloud-init
type InstanceData struct {
	V1 struct {
		CloudName        string     `json:"cloud-name,omitempty" yaml:"cloud_name,omitempty"`
		AvailabilityZone string     `json:"availability-zone,omitempty" yaml:"availability_zone,omitempty"`
		InstanceID       string     `json:"instance-id,omitempty" yaml:"instance_id,omitempty"`
		InstanceType     string     `json:"instance-type,omitempty" yaml:"instance_type,omitempty"`
		LocalHostname    string     `json:"local-hostname,omitempty" yaml:"local_hostname,omitempty"`
		Region           string     `json:"region,omitempty" yaml:"region,omitempty"`
		Hostname         string     `json:"hostname,omitempty" yaml:"hostname,omitempty"`
		LocalIPv4        string     `json:"local-ipv4,omitempty" yaml:"local_ipv4,omitempty"`
		CloudProvider    string     `json:"cloud-provider,omitempty" yaml:"cloud_provider,omitempty"`
		PublicKeys       []string   `json:"public-keys,omitempty" yaml:"public_keys,omitempty"`
		VendorData       VendorData `json:"vendor-data,omitempty" yaml:"vendor_data,omitempty"`
	} `json:"v1" yaml:"v1"`
}

// VendorData contains vendor-specific metadata
type VendorData struct {
	Version          string                    `json:"version" yaml:"version"`
	CloudInitBaseURL string                    `json:"cloud_init_base_url,omitempty" yaml:"cloud_init_base_url,omitempty"`
	ClusterName      string                    `json:"cluster_name,omitempty" yaml:"cluster_name,omitempty"`
	Nid              int64                     `json:"nid,omitempty" yaml:"nid,omitempty"`
	Role             string                    `json:"role,omitempty" yaml:"role,omitempty"`
	MAC              string                    `json:"mac,omitempty" yaml:"mac,omitempty"`
	Interfaces       []map[string]any          `json:"interfaces,omitempty" yaml:"interfaces,omitempty"`
	Groups           map[string]map[string]any `json:"groups,omitempty" yaml:"groups,omitempty"`
	Instance         InstanceMetadata          `json:"instance,omitempty" yaml:"instance,omitempty"`
}

// InstanceMetadata contains instance-specific metadata
type InstanceMetadata struct {
	Labels      map[string]string `json:"labels,omitempty" yaml:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty" yaml:"annotations,omitempty"`
}

func resolveRequestComponentID(w http.ResponseWriter, smd smdclient.SMDClient, ip string) (string, error) {
	if ip == "" {
		http.Error(w, "node not found", http.StatusNotFound)
		return "", smdclient.ErrComponentNotFound
	}
	id, err := smdclient.ResolveComponentID(smd, ip)
	if err == nil {
		return id, nil
	}
	log.Error().Err(err).Str("ip", ip).Msg("Failed to resolve node identity")
	writeSMDLookupError(w, err, "node inventory temporarily unavailable")
	return "", err
}

func writeSMDLookupError(w http.ResponseWriter, err error, unavailable string) {
	if errors.Is(err, smdclient.ErrComponentNotFound) || errors.Is(err, smdclient.ErrAmbiguousIPOwner) {
		http.Error(w, "node not found", http.StatusNotFound)
		return
	}
	http.Error(w, unavailable, http.StatusServiceUnavailable)
}

// MetaDataHandler returns metadata for the requesting node based on its IP address
func MetaDataHandler(smd smdclient.SMDClient, store Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Get component ID from requesting IP
		ip := requestip.Client(r)
		log.Debug().Msgf("Metadata request from IP: %s", ip)

		id, err := resolveRequestComponentID(w, smd, ip)
		if err != nil {
			return
		}

		log.Debug().Msgf("Getting metadata for component: %s", id)

		// Get component information
		component, err := smd.ComponentInformation(id)
		if err != nil {
			log.Error().Err(err).Msgf("Failed to get component information for %s", id)
			writeSMDLookupError(w, err, "component information not available")
			return
		}

		// Get group memberships
		groups, err := smd.GroupMembership(id)
		if err != nil {
			log.Warn().Err(err).Str("component", id).Msg("Failed to get group membership")
			writeSMDLookupError(w, err, "group membership temporarily unavailable")
			return
		}

		// Get boot IP and MAC
		bootIP, _ := smd.IPfromID(id)
		bootMAC, _ := smd.MACfromID(id)

		// Generate metadata
		metadata := generateMetaData(smd, component, groups, bootIP, bootMAC, store)

		// Return as YAML
		w.Header().Set("Content-Type", "application/x-yaml")
		w.WriteHeader(http.StatusOK)

		yamlData, err := yaml.Marshal(metadata)
		if err != nil {
			log.Error().Err(err).Msg("Failed to marshal metadata to YAML")
			http.Error(w, "failed to encode metadata", http.StatusInternalServerError)
			return
		}

		if _, err = w.Write(yamlData); err != nil {
			log.Error().Err(err).Msg("Failed to write response")
		}
	}
}

// generateMetaData creates the metadata structure from component and storage data
func generateMetaData(smd smdclient.SMDClient, component *smdclient.Component, groups []string, bootIP, bootMAC string, store Store) MetaData {
	metadata := MetaData{}

	// Get cluster defaults
	clusterDefaults, err := store.GetClusterDefaults()
	if err != nil || clusterDefaults == nil {
		log.Warn().Err(err).Msg("Failed to get cluster defaults, using empty values")
		clusterDefaults = &ClusterDefaults{}
	}

	// Get instance-specific info
	instanceInfo, err := store.GetInstanceInfo(component.ID)
	if err != nil || instanceInfo == nil {
		log.Debug().Err(err).Msgf("No instance info for %s, using defaults", component.ID)
		instanceInfo = &InstanceInfo{}
	}

	// Set instance ID
	if instanceInfo.InstanceID != "" {
		metadata.InstanceID = instanceInfo.InstanceID
	} else {
		metadata.InstanceID = component.ID
	}

	// Set hostnames
	if instanceInfo.LocalHostname != "" {
		metadata.LocalHostname = instanceInfo.LocalHostname
	} else {
		metadata.LocalHostname = generateHostname(clusterDefaults.ClusterName, clusterDefaults.ShortName, clusterDefaults.NidLength, component)
	}

	if instanceInfo.Hostname != "" {
		metadata.Hostname = instanceInfo.Hostname
	} else {
		metadata.Hostname = generateHostname(clusterDefaults.ClusterName, clusterDefaults.ShortName, clusterDefaults.NidLength, component)
	}

	metadata.ClusterName = clusterDefaults.ClusterName

	// Build instance data
	instanceData := InstanceData{}
	instanceData.V1.CloudName = "OpenCHAMI"
	instanceData.V1.CloudProvider = clusterDefaults.CloudProvider
	instanceData.V1.Region = clusterDefaults.Region
	instanceData.V1.AvailabilityZone = clusterDefaults.AvailabilityZone
	instanceData.V1.InstanceID = metadata.InstanceID
	instanceData.V1.LocalHostname = metadata.LocalHostname
	instanceData.V1.Hostname = metadata.Hostname
	instanceData.V1.LocalIPv4 = bootIP

	// Merge public keys
	instanceData.V1.PublicKeys = append(clusterDefaults.PublicKeys, instanceInfo.PublicKeys...)

	// Build vendor data
	instanceData.V1.VendorData.Version = "1.0"
	instanceData.V1.VendorData.ClusterName = clusterDefaults.ClusterName
	instanceData.V1.VendorData.Nid = component.NID
	instanceData.V1.VendorData.Role = component.Role
	instanceData.V1.VendorData.MAC = bootMAC

	// Set cloud-init base URL
	if instanceInfo.CloudInitBaseURL != "" {
		instanceData.V1.VendorData.CloudInitBaseURL = instanceInfo.CloudInitBaseURL
	} else {
		instanceData.V1.VendorData.CloudInitBaseURL = clusterDefaults.BaseURL
	}

	// Set Instance metadata
	instanceData.V1.VendorData.Instance.Labels = instanceInfo.Metadata.Labels
	instanceData.V1.VendorData.Instance.Annotations = instanceInfo.Metadata.Annotations

	// Add group data to vendor data (all memberships)
	if len(groups) > 0 {
		instanceData.V1.VendorData.Groups = make(map[string]map[string]any)
		for _, groupName := range groups {
			groupData, err := store.GetGroupData(groupName)
			groupMeta := make(map[string]any)
			if err != nil || groupData == nil {
				log.Warn().Err(err).Msgf("No data for group %s, including empty metadata", groupName)
				instanceData.V1.VendorData.Groups[groupName] = groupMeta
				continue
			}

			groupMeta["description"] = groupData.Spec.Description
			for k, v := range groupData.Spec.MetaData {
				groupMeta[k] = wholeNumbers(v)
			}
			instanceData.V1.VendorData.Groups[groupName] = groupMeta
		}
	}

	// Add network interface information from SMD
	nics, _ := smd.EthernetNICInfo(component.ID)
	ifaces, _ := smd.EthernetInterfaces(component.ID)
	instanceData.V1.VendorData.Interfaces = buildAllInterfacesArray(nics, ifaces)

	metadata.InstanceData = instanceData
	return metadata
}

// wholeNumbers returns v with every whole float64 in it as an int64. Stored
// resources are JSON, which decodes all numbers to float64, and YAML would then
// write 1000000 as 1e+06, which cloud-init reads as a string.
func wholeNumbers(v any) any {
	switch typed := v.(type) {
	case float64:
		const maxExact = 1 << 53
		if typed == math.Trunc(typed) && math.Abs(typed) <= maxExact {
			return int64(typed)
		}
	case []any:
		out := make([]any, len(typed))
		for i := range typed {
			out[i] = wholeNumbers(typed[i])
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k := range typed {
			out[k] = wholeNumbers(typed[k])
		}
		return out
	}
	return v
}

func buildTemplateContext(metadata MetaData) map[string]any {
	// Build core context structure
	ctx := map[string]any{
		"instance_id":    metadata.InstanceID,
		"local_hostname": metadata.LocalHostname,
		"hostname":       metadata.Hostname,
		"cluster_name":   metadata.ClusterName,
	}

	v1 := metadata.InstanceData.V1
	ctx["cloud_name"] = v1.CloudName
	ctx["availability_zone"] = v1.AvailabilityZone
	ctx["instance_type"] = v1.InstanceType
	ctx["region"] = v1.Region
	ctx["local_ipv4"] = v1.LocalIPv4
	ctx["cloud_provider"] = v1.CloudProvider
	ctx["public_keys"] = v1.PublicKeys

	vendorData := map[string]any{
		"version":             v1.VendorData.Version,
		"cloud_init_base_url": v1.VendorData.CloudInitBaseURL,
		"cluster_name":        v1.VendorData.ClusterName,
		"nid":                 v1.VendorData.Nid,
		"role":                v1.VendorData.Role,
		"mac":                 v1.VendorData.MAC,
		"interfaces":          v1.VendorData.Interfaces,
		"groups":              v1.VendorData.Groups,
		"instance":            v1.VendorData.Instance,
	}

	ctx["vendor_data"] = vendorData
	ctx["base_url"] = v1.VendorData.CloudInitBaseURL
	ctx["nid"] = v1.VendorData.Nid
	ctx["role"] = v1.VendorData.Role
	ctx["mac"] = v1.VendorData.MAC
	ctx["ip"] = v1.LocalIPv4
	ctx["interfaces"] = v1.VendorData.Interfaces

	metaBytes, err := yaml.Marshal(metadata)
	if err == nil {
		var metaMap map[string]any
		if err := yaml.Unmarshal(metaBytes, &metaMap); err == nil {
			ctx["meta_data"] = metaMap
		}
	}

	// Wrap in 'ds' (datasource) key for cloud-init standards compliance
	// This enables template variables like: {{ ds.meta_data.instance_data.v1.public_keys }}
	// and matches the validation structure in group_types.go
	return map[string]any{
		"ds": ctx,
	}
}

// generateHostname creates a hostname from cluster name and component NID
func generateHostname(clusterName, shortName string, nidLength int, component *smdclient.Component) string {
	var sname string
	var nlen int

	if shortName == "" {
		if len(clusterName) >= 2 {
			sname = clusterName[:2]
		} else {
			sname = clusterName
		}
	} else {
		sname = shortName
	}

	if nidLength == 0 {
		nlen = 4
	} else {
		nlen = nidLength
	}

	return fmt.Sprintf("%s%0*d", sname, nlen, component.NID)
}

// buildInterfacesArray combines EthernetNICInfo and EthernetInterface data into a unified array
// for template rendering. Maps MAC addresses to IPs and networks.
func buildInterfacesArray(nics []smdclient.EthernetNIC, ifaces []smdclient.EthernetInterface) []map[string]any {
	// Create a map of MAC -> interface for quick lookup
	ifaceMap := make(map[string]*smdclient.EthernetInterface)
	for i := range ifaces {
		ifaceMap[macKey(ifaces[i].MACAddress)] = &ifaces[i]
	}

	var result []map[string]any
	for idx, nic := range nics {
		ifaceData := map[string]any{
			"name":        fmt.Sprintf("eth%d", idx),
			"mac":         nic.MACAddress,
			"description": nic.Description,
			"enabled":     nic.InterfaceEnabled,
			"redfishid":   nic.RedfishID,
		}

		// Look up IP and network information from EthernetInterface
		if iface, ok := ifaceMap[macKey(nic.MACAddress)]; ok {
			addAddresses(ifaceData, iface)
		}

		result = append(result, ifaceData)
	}

	return result
}

// buildAllInterfacesArray is buildInterfacesArray plus the interfaces that SMD
// knows only from an EthernetInterface record. Those follow the Redfish NICs,
// so the names of the NICs don't change, and have no Redfish fields.
func buildAllInterfacesArray(nics []smdclient.EthernetNIC, ifaces []smdclient.EthernetInterface) []map[string]any {
	result := buildInterfacesArray(nics, ifaces)
	seen := make(map[string]bool, len(nics)+len(ifaces))
	for _, nic := range nics {
		seen[macKey(nic.MACAddress)] = true
	}
	for i := range ifaces {
		key := macKey(ifaces[i].MACAddress)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		ifaceData := map[string]any{
			"name":        fmt.Sprintf("eth%d", len(result)),
			"mac":         ifaces[i].MACAddress,
			"description": ifaces[i].Description,
		}
		addAddresses(ifaceData, &ifaces[i])
		result = append(result, ifaceData)
	}
	return result
}

// macKey returns mac in a form that compares equal however it was written.
func macKey(mac string) string {
	return strings.ToLower(strings.NewReplacer(":", "", "-", "").Replace(mac))
}

// addAddresses adds the IP and network information of iface to ifaceData.
func addAddresses(ifaceData map[string]any, iface *smdclient.EthernetInterface) {
	if len(iface.IPAddresses) == 0 {
		return
	}
	ifaceData["ip"] = iface.IPAddresses[0].IPAddress
	ifaceData["network"] = iface.IPAddresses[0].Network
	// Include all IP addresses if multiple are assigned
	if len(iface.IPAddresses) > 1 {
		var ipAddrs []map[string]string
		for _, ipMap := range iface.IPAddresses {
			ipAddrs = append(ipAddrs, map[string]string{
				"ip":      ipMap.IPAddress,
				"network": ipMap.Network,
			})
		}
		ifaceData["ip_addresses"] = ipAddrs
	}
}

// NetworkConfigHandler returns network configuration for the requesting node
// Implements the /network-config endpoint for NoCloud datasource
func NetworkConfigHandler(smd smdclient.SMDClient, store Store) http.HandlerFunc { //nolint:revive
	return func(w http.ResponseWriter, r *http.Request) {
		// Get component ID from requesting IP
		ip := requestip.Client(r)
		log.Debug().Msgf("Network-config request from IP: %s", ip)

		id, err := resolveRequestComponentID(w, smd, ip)
		if err != nil {
			return
		}

		// Query SMD for network interface information
		nics, _ := smd.EthernetNICInfo(id)
		ifaces, _ := smd.EthernetInterfaces(id)

		// If no network interfaces available, return empty network-config
		if len(nics) == 0 || len(ifaces) == 0 {
			log.Debug().Msgf("No network interfaces found for %s, returning empty network config", id)
			w.Header().Set("Content-Type", "text/cloud-config")
			w.WriteHeader(http.StatusOK)
			if _, err := w.Write([]byte("version: 1\nconfig: []\n")); err != nil {
				log.Error().Err(err).Msg("Failed to write response")
			}
			return
		}

		// Build interfaces array from SMD data
		interfacesArray := buildInterfacesArray(nics, ifaces)

		// Create network config template data
		networkConfig := map[string]any{
			"version": 1,
			"config":  []any{},
		}

		// Build config array from interfaces
		configItems := make([]any, 0)
		for _, iface := range interfacesArray {
			configItem := map[string]any{
				"type":        "physical",
				"name":        iface["name"],
				"mac_address": iface["mac"],
			}

			// Add subnets with static IP if available
			if ip, ok := iface["ip"].(string); ok {
				configItem["subnets"] = []map[string]any{
					{
						"type":    "static",
						"address": ip + "/24",
					},
				}
			}

			configItems = append(configItems, configItem)
		}
		networkConfig["config"] = configItems

		// Marshal to YAML and return
		w.Header().Set("Content-Type", "text/cloud-config")
		w.WriteHeader(http.StatusOK)

		yamlData, err := yaml.Marshal(networkConfig)
		if err != nil {
			log.Error().Err(err).Msg("Failed to marshal network config to YAML")
			http.Error(w, "failed to encode network config", http.StatusInternalServerError)
			return
		}

		if _, err = w.Write(yamlData); err != nil {
			log.Error().Err(err).Msg("Failed to write response")
		}
	}
}

// emptyCloudConfig is a cloud-config that sets nothing. The explicit empty
// mapping matters: a document with only the header parses as null, which
// cloud-init reports as "empty cloud config" and finishes degraded.
const emptyCloudConfig = "#cloud-config\n{}\n"

// UserDataHandler returns user-data for the requesting node
// For OpenCHAMI, this is always blank to preserve user override capability
func UserDataHandler(w http.ResponseWriter, r *http.Request) { //nolint: revive
	w.Header().Set("Content-Type", "text/cloud-config")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte(emptyCloudConfig)); err != nil {
		log.Error().Err(err).Msg("Failed to write response")
	}
}

// VendorDataHandler returns vendor-data as an include-file list
func VendorDataHandler(smd smdclient.SMDClient, store Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Get component ID from requesting IP
		ip := requestip.Client(r)
		log.Debug().Msgf("Vendor-data request from IP: %s", ip)

		id, err := resolveRequestComponentID(w, smd, ip)
		if err != nil {
			return
		}

		// Get group memberships
		groupMemberships, err := smd.GroupMembership(id)
		if err != nil {
			log.Warn().Err(err).Str("component", id).Msg("Failed to get group membership")
			writeSMDLookupError(w, err, "group membership temporarily unavailable")
			return
		}

		// Get base URL
		clusterDefaults, err := store.GetClusterDefaults()
		baseURL := ""
		if err == nil && clusterDefaults != nil {
			baseURL = clusterDefaults.BaseURL
		}

		// Check for instance-specific override
		instanceInfo, err := store.GetInstanceInfo(id)
		if err == nil && instanceInfo != nil && instanceInfo.CloudInitBaseURL != "" {
			baseURL = instanceInfo.CloudInitBaseURL
		}

		// Get groups with a template
		var groups []cloudinitv1.Group
		for _, groupName := range groupMemberships {
			groupData, err := store.GetGroupData(groupName)
			// Skip groups with no content to avoid empty cloud-config MIME parts
			if err != nil || groupData == nil || groupData.Spec.Template == "" {
				log.Debug().Msgf("Skipping empty group %s from vendor-data include list", groupName)
				continue
			}
			// Add SMD group name to metadata name for future use in sorting
			// and the loop to ensure name still present when metadata.name not set
			group := *groupData
			if group.GetName() == "" {
				group.Metadata.Name = groupName
			}
			groups = append(groups, group)
		}
		// Sort groups by their Order to ensure group with Order=0 comes before
		// group with Order=10
		slices.SortFunc(groups, func(a, b cloudinitv1.Group) int {
			return cmp.Or(
				cmp.Compare(a.Spec.Order, b.Spec.Order),
				// Fallback to sort by the order of SMD groups to keep previous behavior
				cmp.Compare(slices.Index(groupMemberships, a.GetName()), slices.Index(groupMemberships, b.GetName())),
			)
		})

		// Build include list, filtering out groups with no content (issue #100 fix)
		payload := "#include\n"
		var includeBase *url.URL
		for _, group := range groups {
			if includeBase == nil {
				includeBase, err = url.Parse(baseURL)
				if err != nil || includeBase.Hostname() == "" ||
					(includeBase.Scheme != "http" && includeBase.Scheme != "https") {
					const message = "vendor-data requires an absolute HTTP(S) base URL"
					log.Error().Str("component", id).Str("group", group.GetName()).Msg(message)
					http.Error(w, message, http.StatusInternalServerError)
					return
				}
			}
			payload += includeBase.JoinPath(url.PathEscape(group.GetName())+".yaml").String() + "\n"
		}

		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte(payload)); err != nil {
			log.Error().Err(err).Msg("Failed to write response")
		}
	}
}

// GroupUserDataRoute matches the full filename so group names can contain dots.
const GroupUserDataRoute = `/{groupFile:[^/]+\.yaml}`

// GroupUserDataHandler returns group-specific cloud-config with template rendering
func GroupUserDataHandler(smd smdclient.SMDClient, store Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		groupName := strings.TrimSuffix(chi.URLParam(r, "groupFile"), ".yaml")

		// Get component ID from requesting IP
		ip := requestip.Client(r)
		log.Debug().Msgf("Group user-data request from IP: %s for group: %s", ip, groupName)

		id, err := resolveRequestComponentID(w, smd, ip)
		if err != nil {
			return
		}

		// Verify node is member of group
		groups, err := smd.GroupMembership(id)
		if err != nil {
			log.Error().Err(err).Msgf("Failed to get group membership for %s", id)
			writeSMDLookupError(w, err, "group membership temporarily unavailable")
			return
		}

		if !slices.Contains(groups, groupName) {
			log.Warn().Msgf("Node %s is not a member of group %s", id, groupName)
			http.Error(w, fmt.Sprintf("node %s is not a member of group %s", id, groupName), http.StatusNotFound)
			return
		}

		// Get group data
		groupData, err := store.GetGroupData(groupName)
		if err != nil {
			log.Warn().Err(err).Msgf("No data for group %s, returning empty cloud-config", groupName)
			w.Header().Set("Content-Type", "text/cloud-config")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(emptyCloudConfig)) //nolint: errcheck
			return
		}

		// Get component info for metadata context
		component, err := smd.ComponentInformation(id)
		if err != nil {
			log.Error().Err(err).Msgf("Failed to get component information for %s", id)
			writeSMDLookupError(w, err, "component information not available")
			return
		}

		// Get boot IP and MAC for metadata generation
		bootIP, _ := smd.IPfromID(id)
		bootMAC, _ := smd.MACfromID(id)

		// Build full metadata and template context
		metadata := generateMetaData(smd, component, groups, bootIP, bootMAC, store)
		merged := buildTemplateContext(metadata)
		for k, v := range groupData.Spec.MetaData {
			merged[k] = wholeNumbers(v)
		}

		w.Header().Set("Content-Type", "text/cloud-config")
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte(groupData.Spec.Template)); err != nil {
			log.Error().Err(err).Msg("Failed to write response")
		}
	}
}
