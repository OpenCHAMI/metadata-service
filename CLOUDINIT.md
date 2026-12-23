<!--
SPDX-FileCopyrightText: © 2025 OpenCHAMI a Series of LF Projects, LLC

SPDX-License-Identifier: MIT
-->

# Cloud-Init Endpoint Reference

This service implements a NoCloud-style metadata server for cloud-init. It resolves the requesting node through SMD, renders group templates from stored resources, and serves YAML responses suitable for `nocloud-net` bootstrapping.

## Quick Start

1. Start the server with mock SMD enabled explicitly:

   ```bash
  go run ./cmd/server serve --host 127.0.0.1 --port 8888 --mock-smd --insecure-development --trusted-proxy-cidrs 127.0.0.1/32
   ```

2. Query the built-in mock nodes by HMN address through `X-Forwarded-For`:

   ```bash
   curl -H "X-Forwarded-For: 10.252.0.26" http://127.0.0.1:8888/meta-data
   curl -H "X-Forwarded-For: 10.252.0.26" http://127.0.0.1:8888/user-data
   curl -H "X-Forwarded-For: 10.252.0.26" http://127.0.0.1:8888/network-config
   ```

3. Create `ClusterDefaults` and `Group` resources before expecting useful `vendor-data` or `/{group}.yaml` responses. Without stored group resources, `/meta-data` still works, but group metadata and include lists will be empty.

Mock nodes available by default

| Component ID  | HMN IP      | Groups           |
|---------------|-------------|------------------|
| x1000c0s0b0n0 | 10.252.0.26 | compute, green   |
| x1000c0s0b0n1 | 10.252.0.27 | compute, blue    |
| x1000c0s1b0n0 | 10.252.0.28 | storage          |

## Endpoint Behavior

Node-specific endpoints return 404 when inventory cannot identify a unique node
or SMD confirms the component is missing.
If SMD cannot answer a required identity, component, or membership lookup and no
cached data is available, the endpoint returns 503. Cloud-init retries depend
on the client version. Some versions keep retrying vendor-data while a 503
persists, while older clients may boot without vendor-data after retrying.
Live SMD node lookups, including optional NIC and interface lookups, have a
two-second deadline per lookup. If background refresh fails, completed inventory
data can remain stale until the next successful refresh.

### `/meta-data`

Returns cloud-init metadata in YAML format.

Current behavior
- Resolves the node by request IP, accepting `X-Forwarded-For` from configured proxies
- Prefers a stored WireGuard IP to component lookup before falling back to direct IP lookup
- Prefers HMN data when choosing the boot IP and MAC for a component with multiple interfaces
- Includes every group membership in `instance_data.v1.vendor_data.groups`, even if a group has no template

Example response showing the versioned vendor data

```yaml
instance-id: x1000c0s0b0n0
local-hostname: tc1000
hostname: tc1000
cluster-name: testcluster
instance_data:
  v1:
    cloud-name: OpenCHAMI
    cloud-provider: OpenCHAMI
    region: lab
    availability-zone: lab-a
    instance-id: x1000c0s0b0n0
    local-hostname: tc1000
    hostname: tc1000
    local-ipv4: 10.252.0.26
    public_keys:
      - ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestKeyExample demo@example
    vendor_data:
      version: "1.0"
      cloud_init_base_url: http://localhost:8888
      cluster_name: testcluster
      nid: 1000
      role: compute
      mac: b4:2e:99:be:1a:6d
      interfaces:
        - name: eth0
          mac: b4:2e:99:be:1a:6d
          ip: 10.252.0.26
          network: HMN
          description: Node Management Network
          enabled: true
          redfishid: "1"
        - name: eth1
          mac: b4:2e:99:be:1a:6e
          ip: 10.100.0.26
          network: HSN
          description: High Speed Network
          enabled: true
          redfishid: "2"
      groups:
        compute:
          description: Compute nodes
          scheduler: slurm
        green:
          description: Green nodes
          color: green
      instance:
        labels:
          app: my-application
          env: production
        annotations:
          description: Production compute node
          owner: platform-team
```

### `/user-data`

Returns a fixed empty cloud-config:

```yaml
#cloud-config
{}
```

This endpoint is intentionally a no-op so user overrides can still be layered by the client.

### `/vendor-data`

Returns a `#include` list of group templates for the requesting node.

Current behavior
- Uses `ClusterDefaults.spec.base_url` to build include URLs. A node's
  `InstanceInfo.spec.cloud_init_base_url` takes precedence when set.
- Includes only groups with non-empty templates
- Returns HTTP 500 if a template needs an include URL and the selected base URL
  is missing or is invalid as an absolute HTTP or HTTPS URL. Nodes with no
  templates receive an empty `#include` list even without a base URL.
- Still exposes metadata for empty-template groups in `/meta-data`

Example response after creating `compute` and `green` groups:

```yaml
#include
http://127.0.0.1:8888/compute.yaml
http://127.0.0.1:8888/green.yaml
```

### `/network-config`

The endpoint returns an empty response by default so cloud-init can use its
usual network configuration. Interface metadata is still available to templates
through `/meta-data`.

Sites that rely on metadata-service for network provisioning can set
`enable_network_config: true` in the server configuration, set
`METADATA_SERVICE_ENABLE_NETWORK_CONFIG=true`, or pass
`--enable-network-config` to serve cloud-init network-config v1 YAML derived from
SMD Ethernet data. Verify that the SMD NIC records match the interfaces on
booting nodes before enabling it. An absent NIC listed in the generated
configuration can prevent cloud-init from applying group configuration.

Current behavior
- Emits one `physical` config item per discovered interface
- Uses the interface MAC and IP from SMD. The description is left out, because
  cloud-init's network-config v1 schema doesn't allow it
- Emits static subnet entries using the discovered address with a `/24` mask
- Returns `version: 1` with an empty `config` list when no interface data is available

Example response:

```yaml
version: 1
config:
  - type: physical
    name: eth0
    mac_address: b4:2e:99:be:1a:6d
    subnets:
      - type: static
        address: 10.252.0.26/24
  - type: physical
    name: eth1
    mac_address: b4:2e:99:be:1a:6e
    subnets:
      - type: static
        address: 10.100.0.26/24
```

### `/{group}.yaml`

Returns the rendered template for a group the node belongs to.

Current behavior
- Rejects requests for groups the node is not a member of
- Serves the stored template for cloud-init to render on the node
- Uses the same identity resolution path as `/meta-data`

## Template Variables

Cloud-init supplies standardized instance data under `v1` and exposes the
NoCloud metadata document under `ds.meta_data`.

### Available Template Variables

Start the file with `## template: jinja` so cloud-init renders it. Use the
`ds` prefix to access NoCloud datasource fields.

**Identity & Networking:**
- `{{ v1.local_hostname }}` - Node hostname
- `{{ v1.instance_id }}` - Instance ID
- `{{ v1.platform }}` and `{{ v1.machine }}` - Datasource platform and node architecture
- `{{ ds.meta_data.instance_data.v1.vendor_data.nid }}` - Numeric node ID
- `{{ ds.meta_data.instance_data.v1.vendor_data.role }}` - Node role from SMD
- `{{ ds.meta_data.instance_data.v1.vendor_data.mac }}` - Primary MAC address
- `{{ ds.meta_data.instance_data.v1.local_ipv4 }}` - Primary IPv4 address
- `{{ ds.meta_data.instance_data.v1.vendor_data.interfaces }}` - List of network interfaces with MAC/IP/network. An interface known to SMD without Redfish
  data may omit `enabled` and `redfishid`.

**Cluster Configuration:**
- `{{ ds.meta_data.instance_data.v1.vendor_data.cluster_name }}` - Cluster name
- `{{ ds.meta_data.instance_data.v1.vendor_data.cloud_init_base_url }}` - Cloud-init server URL
- `{{ ds.meta_data.instance_data.v1.cloud_provider }}` - Provider name
- `{{ ds.meta_data.instance_data.v1.region }}` - Cluster region
- `{{ ds.meta_data.instance_data.v1.availability_zone }}` - Availability zone

**SSH Keys:**
```jinja
## template: jinja
#cloud-config
users:
  - name: root
    ssh_authorized_keys: {{ ds.meta_data.instance_data.v1.public_keys | default([]) | tojson }}
```

**Instance Metadata (Labels & Annotations):**
- `{{ ds.meta_data.instance_data.v1.vendor_data.instance.labels }}` - Map of instance labels
- `{{ ds.meta_data.instance_data.v1.vendor_data.instance.annotations }}` - Map of instance annotations

Example access:
```jinja
## template: jinja
#cloud-config
write_files:
  - path: /etc/node-labels
    content: |
      APP={{ ds.meta_data.instance_data.v1.vendor_data.instance.labels.app }}
      ENV={{ ds.meta_data.instance_data.v1.vendor_data.instance.labels.env }}
```

**Full Metadata Access:**
- `{{ ds.meta_data }}` - Complete metadata document as nested YAML
- `{{ ds.meta_data.instance_data.v1.vendor_data }}` - Vendor-specific data including group metadata

**Custom Variables:**
Find custom keys from `Group.spec.metaData` under
`ds.meta_data.instance_data.v1.vendor_data.groups`. Use brackets for group names
or keys containing punctuation.
```yaml
## template: jinja
#cloud-config
write_files:
  - path: /etc/node-scheduler
    content: "{{ ds.meta_data.instance_data.v1.vendor_data.groups.compute.scheduler }}"
```

This example uses a group named `compute` with `spec.metaData.scheduler` set.
Upload validation checks simple paths against example metadata and the submitted
group's data. Cloud-init supplies top-level `v1` fields and the node's labels
and annotations at render time. Use `cloud-init query` on a booted node to
inspect the actual context.

Values can be nested. They reach the node unchanged in `/meta-data`, under
`instance_data.v1.vendor_data.groups.<group>`:
```yaml
# If the compute group's Group.Spec.MetaData = {"slurm": {"partition": "batch"}}
partition: {{ ds.meta_data.instance_data.v1.vendor_data.groups['compute'].slurm.partition }}
```

### Example Template

```yaml
## template: jinja
#cloud-config
hostname: {{ v1.local_hostname }}
fqdn: {{ v1.local_hostname }}.{{ ds.meta_data.instance_data.v1.vendor_data.cluster_name }}.local

users:
  - name: root
    ssh_authorized_keys:{% for key in ds.meta_data.instance_data.v1.public_keys %}
      - {{ key }}{% endfor %}

write_files:
  - path: /etc/node-info
    content: |
      NODE_ID={{ v1.instance_id }}
      NODE_NID={{ ds.meta_data.instance_data.v1.vendor_data.nid }}
      NODE_ROLE={{ ds.meta_data.instance_data.v1.vendor_data.role }}
      CLUSTER={{ ds.meta_data.instance_data.v1.vendor_data.cluster_name }}
      PRIMARY_IP={{ ds.meta_data.instance_data.v1.local_ipv4 }}
      PRIMARY_MAC={{ ds.meta_data.instance_data.v1.vendor_data.mac }}
```

### Example Response

```yaml
#cloud-config
hostname: tc1000
fqdn: tc1000.production.local

users:
  - name: root
    ssh_authorized_keys:
      - ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAACAQC... admin@production
      - ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI... deploy@automation

write_files:
  - path: /etc/node-info
    content: |
      NODE_ID=x1000c0s0b0n0
      NODE_NID=1000
      NODE_ROLE=compute
      CLUSTER=production
      PRIMARY_IP=10.252.0.26
      PRIMARY_MAC=b4:2e:99:be:1a:6d
```

## Resource Inputs Used By The Endpoints

### ClusterDefaults

Relevant fields from `ClusterDefaults.Spec`
- `base_url`
- `cloud_provider`
- `region`
- `availability_zone`
- `cluster_name`
- `short_name`
- `nid_length`
- `public_keys`

### InstanceInfo

Relevant fields from `InstanceInfo.Spec`
- `instance_id`
- `local_hostname`
- `hostname`
- `cloud_init_base_url`
- `public_keys`

### InstanceInfo Resource Metadata

Relevant fields from `InstanceInfo.Metadata`

- `metadata.labels` - Instance labels (map[string]string)
- `metadata.annotations` - Instance annotations (map[string]string)

### Group

Relevant fields from `Group.Spec`
- `description`
- `template`
- `metaData` - map of names to strings, numbers, booleans, lists or nested maps
- `osVersion`

Group templates are stored and rendered as plain text. There is no `templateEncoding` field in the current API.

## Identity Resolution

For both cloud-init and network-config requests, the server determines the node by:
1. Resolving the direct connection address or the X-Forwarded-For chain from a configured proxy.
2. Looking up a component by WireGuard-assigned IP if one exists.
3. Falling back to a direct SMD IP lookup.
4. Querying SMD for component data, group membership, and Ethernet interfaces.

## Related Service Endpoints

- `/health`
- `/openapi.json`
- `/docs`

## Validation And Testing

Run the project test suite with:

```bash
make test
```

Useful focused checks:

```bash
go test ./pkg/handlers/... -v
go test ./cmd/server/... -v
```
