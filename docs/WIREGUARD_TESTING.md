<!--
SPDX-FileCopyrightText: © 2025 OpenCHAMI a Series of LF Projects, LLC

SPDX-License-Identifier: MIT
-->

# Testing Guide: Reconciliation Runtime & WireGuard Peer Lifecycle

This is a quick guide for testing the WireGuard with the metadata-service.

## Prerequisites

Two terminal sessions — one for the server, one for testing. You'll also need `jq` and `wg` (WireGuard tools) installed. This guide assumes that you have cloned the respository and are testing from source. Install `go`, `git`, and `make` if necessary and build the binaries before proceeding with the rest of this guide.

```bash
git clone https://github.com/openchami/metadata-service
cd metadata-service && make build && ls bin -lah
```

Additionally, export the host of the server as an environment variable. We will need this for the steps below.

```bash
export METADATA_SERVICE_HOST=http://localhost:8080
```

> [!TIP]
> You may also need to run the following if you receieve an error stating "Failed to initialize WireGuard controller: failed to create userspace device: failed to create TUN device: operation not permitted".
>
> ```bash
> sudo setcap cap_net_admin+ep bin/metadata-service-server
> ```
>
> If you are using Podman Quadlets, add the following lines to your quadlet file under the `[Container]` section.
>
> ```ini
> AddCapability=cap_net_admin
> AddDevice=/dev/net/tun
> ```

---

### 1. Start the server with WireGuard enabled

```bash
bin/metadata-service-server serve \
  --data-dir /tmp/metadata-test \
  --wireguard-server 100.97.0.1/24 \
  --wireguard-state-file /tmp/metadata-test/wg-state.yaml
```

Expected startup log lines:

- `"WireGuard userspace controller enabled on 100.97.0.1/24"`
- `"Mock SMD client initialized with sample data"`
- `"Reconciliation runtime initialized"`

---

### 2. Test WireGuard peer initialization (`POST /wg-init`)

```bash
PUBKEY=$(wg genkey | wg pubkey)

RESPONSE=$(curl -s -X POST $METADATA_SERVICE_HOST/wg-init \
  -H "Content-Type: application/json" \
  -d "{\"public_key\": \"$PUBKEY\"}")
echo "$RESPONSE" | jq .
PEER_UID=$(echo "$RESPONSE" | jq -r '."peer-uid"')
```

Expected response (HTTP 202):

```json
{
  "message": "WireGuard peer allocation accepted",
  "peer-uid": "wireguardpeer_<26 chars>",
  "client-vpn-ip": "100.97.0.2",
  "server-public-key": "<base64>",
  "server-ip": "100.97.0.1",
  "server-port": "51820"
}
```

Treat `peer-uid` as an opaque string. New peers get TypeIDs such as
`wireguardpeer_01m738n2rkf45rpkzas3w8prnh`; peers created by releases before
v0.3.0 keep their `wireguardpeer-<hex>` UIDs.

---

### 3. Test idempotency (same key returns same config)

```bash
curl -s -X POST $METADATA_SERVICE_HOST/wg-init \
  -H "Content-Type: application/json" \
  -d "{\"public_key\": \"$PUBKEY\"}" | jq .
```

Expected: Same `peer-uid` and `client-vpn-ip` as the first call. `/wg-init`
finds the existing peer by public key, so this also holds for a peer created
through `/wireguardpeers`.

---

### 4. Verify the peer via the REST API

```bash
curl -s $METADATA_SERVICE_HOST/wireguardpeers | jq .
curl -s $METADATA_SERVICE_HOST/wireguardpeers/$PEER_UID | jq .
```

Expected: Status shows `"phase": "Ready"` if reconciliation succeeded. `"Degraded"` is also normal when running outside the reconciler's event bus (peer still works).

---

### 5. Test phone-home de-registration (`POST /phone-home/{id}`)

Run this request from the matching peer through its WireGuard tunnel, using the
service tunnel address. A physical-network or reverse-proxy request now records a
report without removing the peer. Forwarding headers do not authorize removal.
See [Phone-home events](PHONE_HOME.md) for receipt and shutdown-result events.

```bash
curl -s -X POST $METADATA_SERVICE_HOST/phone-home/$PEER_UID -w "\nHTTP %{http_code}\n"
curl -s $METADATA_SERVICE_HOST/wireguardpeers/$PEER_UID
```

Expected: HTTP 200, then 404 (peer intent deleted). Wait for the correlated
shutdown event with `outcome: removed` to confirm controller removal. The deletion
event by itself is not confirmation of tunnel shutdown.

---

### 6. Test REST API CRUD directly

```bash
curl -s -X POST $METADATA_SERVICE_HOST/wireguardpeers \
  -H "Content-Type: application/json" \
  -d '{
    "apiVersion": "v1",
    "kind": "WireGuardPeer",
    "metadata": {"name": "test-peer"},
    "spec": {
      "public_key": "'"$(wg genkey | wg pubkey)"'",
      "allowed_ip": "100.97.0.42/32"
    }
  }' | jq .

curl -s $METADATA_SERVICE_HOST/wireguardpeers | jq '.items | length'

PEER_UID=$(curl -s $METADATA_SERVICE_HOST/wireguardpeers | jq -r '.items[0].metadata.uid')
curl -s -X DELETE "$METADATA_SERVICE_HOST/wireguardpeers/$PEER_UID" -w "HTTP %{http_code}\n"
```

---

### 7. Test WireGuard-only access restriction

Restart the server with the following.

```bash
bin/metadata-service-server serve \
  --data-dir /tmp/metadata-test-wgonly \
  --wireguard-server 100.97.0.1/24 \
  --wireguard-only
curl -s "$METADATA_SERVICE_HOST/meta-data" -w "\nHTTP %{http_code}\n"                               # 403 outside the VPN
# From a registered WireGuard peer, use the server's VPN address directly.
curl -s http://100.97.0.1:8080/meta-data -w "\nHTTP %{http_code}\n"                                  # 200 from the VPN
curl -s $METADATA_SERVICE_HOST/metrics -o /dev/null -w "HTTP %{http_code}\n"                         # 200: public routes bypass wireguard-only
```

---

### 8. Run the test suite

```bash
go test ./cmd/server/... ./pkg/reconcilers/... ./pkg/wireguard/... -v -count=1 2>&1 | \
  grep -E "^(=== RUN|--- PASS|--- FAIL|ok |FAIL)"
```

---

### 9. Test state persistence

Stop the server from step 1 (Ctrl+C), then restart:

```bash
bin/metadata-service-server serve \
  --data-dir /tmp/metadata-test \
  --wireguard-server 100.97.0.1/24 \
  --wireguard-state-file /tmp/metadata-test/wg-state.yaml

curl -s $METADATA_SERVICE_HOST/wireguardpeers | jq '.items | length'
```

Expected: Previous peers are still present (reconciled from storage on startup).

---

### Cleanup

```bash
rm -rf /tmp/metadata-test /tmp/metadata-test-wgonly
```
