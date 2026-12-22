<!--
SPDX-FileCopyrightText: © 2025 OpenCHAMI a Series of LF Projects, LLC

SPDX-License-Identifier: MIT
-->

# Cloud-Init Endpoint Reference

This service implements a NoCloud-style metadata server for cloud-init. It resolves the requesting node through SMD and serves that node’s metadata and group templates for `nocloud-net` bootstrapping.

## Quick Start

1. Start the server with mock SMD enabled explicitly:

   ```bash
  go run ./cmd/server serve --host 127.0.0.1 --port 8888 --mock-smd --insecure-development --trusted-proxy-cidrs 127.0.0.1/32 --data-dir ./data
   ```

2. Query the built-in mock nodes by HMN address through `X-Forwarded-For`:

   ```bash
   curl -H "X-Forwarded-For: 10.252.0.26" http://127.0.0.1:8888/meta-data
   curl -H "X-Forwarded-For: 10.252.0.26" http://127.0.0.1:8888/user-data
   curl -H "X-Forwarded-For: 10.252.0.26" http://127.0.0.1:8888/network-config
   ```

3. Create `ClusterDefaults` and `Group` resources before expecting useful `vendor-data` or `/{group}.yaml` responses. An SMD membership with no matching stored group still appears in `/meta-data` as an empty map. Only stored groups with a non-empty template contribute an include URL.

Mock nodes available by default

| Component ID  | HMN IP      | Groups           |
|---------------|-------------|------------------|
| x1000c0s0b0n0 | 10.252.0.26 | compute, green   |
| x1000c0s0b0n1 | 10.252.0.27 | compute, blue    |
| x1000c0s1b0n0 | 10.252.0.28 | storage          |

## Endpoint Behavior

### `/meta-data`

Returns cloud-init metadata in YAML format.

Current behavior
- Resolves the node by request IP, accepting `X-Forwarded-For` from configured proxies
- Prefers a stored WireGuard IP to component lookup before falling back to direct IP lookup
- Prefers HMN data when choosing the boot IP and MAC for a component with multiple interfaces
- Includes every group membership in `instance_data.v1.vendor_data.groups`, even if a group has no template

Example response

```yaml
instance-id: x1000c0s0b0n0
local-hostname: tc1000
hostname: tc1000
cluster-name: testcluster
instance_data:
  v1:
    cloud_name: OpenCHAMI
    cloud_provider: OpenCHAMI
    region: lab
    availability_zone: lab-a
    instance_id: x1000c0s0b0n0
    local_hostname: tc1000
    hostname: tc1000
    local_ipv4: 10.252.0.26
    public_keys:
      - ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestKeyExample demo@example
    vendor_data:
      version: "1.0"
      cloud_init_base_url: http://127.0.0.1:8888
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

Returns cloud-init network-config v1 YAML derived from SMD Ethernet data.

Current behavior
- Emits one `physical` config item per discovered interface
- Uses the interface MAC, description, and IP from SMD
- Emits static subnet entries using the discovered address with a `/24` mask
- Returns `version: 1` with an empty `config` list when no interface data is available

Example response:

```yaml
version: 1
config:
  - type: physical
    name: eth0
    mac_address: b4:2e:99:be:1a:6d
    description: Node Management Network
    subnets:
      - type: static
        address: 10.252.0.26/24
  - type: physical
    name: eth1
    mac_address: b4:2e:99:be:1a:6e
    description: High Speed Network
    subnets:
      - type: static
        address: 10.100.0.26/24
```

### `/{group}.yaml`

Returns the stored template text to members of the named SMD group. A request from a nonmember receives HTTP 404. A member can fetch this URL to inspect the template before cloud-init renders it on the node.

## Template Variables

For a NoCloud group template, put `## template: jinja` on the first line and `#cloud-config` on the second. Cloud-init exposes the YAML from `/meta-data` at `ds.meta_data`. The separate `/vendor-data` endpoint supplies the include URLs. [Cloud-init Jinja format](https://docs.cloud-init.io/en/latest/explanation/format/jinja.html)

| Value | Path in a cloud-init template |
| --- | --- |
| Hostname, instance ID, boot IPv4 address, public keys | `ds.meta_data.instance_data.v1` fields `hostname`, `instance_id`, `local_ipv4`, `public_keys` |
| Cloud provider, region, availability zone | `ds.meta_data.instance_data.v1` fields `cloud_provider`, `region`, `availability_zone` |
| Cluster name, NID, role, boot MAC, network interfaces | `ds.meta_data.instance_data.v1.vendor_data` fields `cluster_name`, `nid`, `role`, `mac`, `interfaces` |
| SMD group names | Keys of `ds.meta_data.instance_data.v1.vendor_data.groups` |
| Group defaults | `ds.meta_data.instance_data.v1.vendor_data.groups[<group name>]` contains the matching metadata-service `Group.spec.description` and `Group.spec.metaData` entries |
| Per-node labels and annotations | `ds.meta_data.instance_data.v1.vendor_data.instance.labels` and `.instance.annotations` come from the matching metadata-service `InstanceInfo.metadata` |

Only SMD membership names are copied into the groups map. SMD group tags, descriptions, other members and partition names are omitted. Each node can read every value in its own `/meta-data`, including labels and annotations. A proposed future inventory-service integration would move ownership of group and node labels and annotations to inventory-service. The examples below use the current metadata-service resources.

To copy the node's public keys into a cloud-config user, use the `public_keys` list from the datasource metadata.

```jinja
## template: jinja
#cloud-config
users:
  - name: root
    ssh_authorized_keys: {{ ds.meta_data.instance_data.v1.public_keys | default([]) | tojson }}
```

### One group template with per-node overrides

Suppose a compute group mounts `/apps` over NFS. Most members use the same export and IPoIB interface name. The second mock node needs a different export and interface name. Keep both defaults on the `compute` group, then set just the exceptions on that node. The template chooses precedence separately for each key.

Save this group template as `compute.yaml`. It mounts the selected export and writes the IPoIB interface name to a file for site tooling.

```jinja
## template: jinja
#cloud-config
{% set vendor = ds.meta_data.instance_data.v1.vendor_data %}
{% set group = vendor.groups['compute'] %}
{% set instance = vendor.get('instance', {}) %}
{% set annotations = instance.get('annotations', {}) %}
{% set labels = instance.get('labels', {}) %}
mounts:
  - [{{ annotations.get('apps_volume', group.apps_volume) | tojson }}, "/apps", "nfs", "defaults,_netdev", "0", "0"]
write_files:
  - path: /etc/ipoib-interface
    content: {{ labels.get('ipoib_interface', group.ipoib_interface) | tojson }}
```

With the mock server and cluster defaults from the README quick start, use the following as the `compute` group **in place of** the quick start's compute group. Run the commands from the repository root with `compute.yaml` in the current directory.

```bash
server=http://127.0.0.1:8888
jq -n --rawfile template compute.yaml '{
  metadata: {name: "compute"},
  spec: {
    template: $template,
    metaData: {apps_volume: "nfs.example.org:/apps", ipoib_interface: "ib0"}
  }
}' | curl -fsS -H 'Content-Type: application/json' --data-binary @- "$server/groups"
```

Create an `InstanceInfo` only for the second mock node. Both maps take string values. Set them alongside `metadata.name` and identify the node by its SMD xname.

```bash
curl -fsS -H 'Content-Type: application/json' --data-binary @- "$server/instanceinfos" <<'JSON'
{
  "metadata": {
    "name": "x1000c0s0b0n1",
    "labels": {"ipoib_interface": "ib1"},
    "annotations": {"apps_volume": "nfs-alt.example.org:/apps"}
  },
  "spec": {"instance_id": "x1000c0s0b0n1"}
}
JSON
```

Compare `/meta-data` for the two mock nodes. Both receive the same group template. The first uses both group defaults. A node that sets only one key uses the group default for the other.

| Mock node | Export mounted at `/apps` | Contents of `/etc/ipoib-interface` |
| --- | --- | --- |
| `x1000c0s0b0n0` (`10.252.0.26`) | `nfs.example.org:/apps` | `ib0` |
| `x1000c0s0b0n1` (`10.252.0.27`) | `nfs-alt.example.org:/apps` | `ib1` |

```bash
curl -fsS -H 'X-Forwarded-For: 10.252.0.26' "$server/meta-data"
curl -fsS -H 'X-Forwarded-For: 10.252.0.27' "$server/meta-data"
```

To preview either result before booting, use a host with cloud-init and Python 3 with PyYAML. Run these commands against the mock server, substituting either address. The Python step wraps the endpoint YAML in the NoCloud instance-data structure expected by the renderer.

```bash
node_ip=10.252.0.27
curl -fsS -H "X-Forwarded-For: $node_ip" "$server/meta-data" |
  python3 -c 'import json, sys, yaml; json.dump({"ds": {"meta_data": yaml.safe_load(sys.stdin)}}, sys.stdout)' > instance-data.json
curl -fsS -H "X-Forwarded-For: $node_ip" "$server/compute.yaml" > node-template.yaml
cloud-init devel render --instance-data instance-data.json node-template.yaml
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
- `metaData`
- `osVersion`

Group templates are stored as plain text and served to group members. There is no `templateEncoding` field in the current API.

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
