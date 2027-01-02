<!--
SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC

SPDX-License-Identifier: MIT
-->

# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Before Deploying

- Back up the data directory and plan to roll forward. New resources get
  TypeID UIDs (for example `group_01m738…`) as soon as the upgraded service
  creates them, and no setting disables this. Fabrica does not consider binaries
  without dual-format UID parsing safe rollback targets once TypeIDs are stored.
- **`/metrics` is public by default.** When metrics are built in, the main
  port serves them without authentication. Set `enable_metrics: false` to
  disable the endpoint on both listeners.
  `wireguard_only` does not cover it: `/metrics` sits with the public routes
  (`/health`, `/service/status`, `/.well-known/api-catalog`, `/openapi.json`,
  `/docs`), which skip the WireGuard check. To require authenticated scraping,
  configure authentication for `/metrics` at the reverse proxy and give
  Prometheus a dedicated scraper credential. Restrict direct access to the
  backend listeners so scrapes cannot bypass that policy.
- **Metric names changed** from `main_http_*` to `metadata_service_http_*`.
  Update dashboards and alerts, or they will stop matching.
- Clients that create resources without a `spec` must send one; a missing or
  `null` `spec` now returns HTTP 400.
- When creating resources with the standalone generated CLI, pass the full
  request envelope, including `metadata` and `spec`, to `--spec` or stdin.
  Use `metadata.name` to name a group.
- Treat UIDs as opaque strings.

### Added

- Public `GET /service/status` endpoint backed by SMD readiness
  (`initializing` until the first SMD sync completes, `down` for other SMD or
  TokenSmith failures, `ok` otherwise)
- Public RFC 9727 API catalog at `GET`/`HEAD /.well-known/api-catalog`
- Phone-home reports without WireGuard, emitted as bounded JSON CloudEvents to
  stdout and the existing event bus; no notification store or query API (#68).
- Correlated WireGuard shutdown-result events distinguish removal, an already
  absent peer, controller failure, and disabled-controller skips.

### Changed

- Group `metaData` values can be nested maps, lists, numbers and booleans, not only
  strings. `/meta-data` passes them through unchanged. Go programs that use
  `GroupSpec.MetaData` must change its type to `map[string]any`
  ([#104](https://github.com/OpenCHAMI/metadata-service/issues/104))
- Upgraded Fabrica from v0.4.10 to v0.4.17 and Go to 1.27.5
- Generated clients can supply an `If-Match` value for conditional writes.
  Fabrica normalizes resource timestamps to microseconds. Clients should
  refresh cached ETags after an upgrade before resuming conditional writes.
- Adopted Fabrica's generated feature loader: storage, event bus, and metrics
  startup now live in generated `cmd/server/features_generated.go`, so
  `.fabrica.yaml` feature changes no longer require editing `main.go`.
  Commit `cmd/server/features_manifest_generated.json` with generated code
- The WireGuard peer reconciler now subscribes to the generated event bus
  instead of starting its own. Event type prefix (`io.fabrica`), source
  (`metadata-service`), and condition prefix are unchanged; set
  `event_type_prefix` to override the prefix
- Prometheus metrics are selected at build time by `.fabrica.yaml`, use the
  `metadata_service` namespace, and are served at `/metrics` on the main
  port by default. `enable_metrics: true` also starts the dedicated listener
  on `metrics_port`.
- Resource creation via the generated API now issues TypeID/UUIDv7 UIDs.
  Existing legacy UIDs are never rewritten and remain fully usable
- `/wg-init` now assigns TypeID UIDs (`wireguardpeer_…`) to new WireGuard
  peers and finds existing peers by public key instead of by a UID derived from
  it. Repeating `/wg-init` with the same key still returns the same peer, and
  existing `wireguardpeer-<hex>` peers keep their UIDs (#72)
- Generated create handlers require the `spec` envelope; conditional
  `If-Match` updates and deletes are atomic, and `If-None-Match` accepts weak
  ETags
- `make generate` now runs the Fabrica version pinned in `go.mod` instead of
  `@latest`

### Security

- Phone-home cleanup requires a direct WireGuard peer whose transport address
  matches the stored assignment and the active tunnel. Other callbacks are
  report-only when allowed by the ingress policy.

### Fixed

- Fixed `wireguard_only` refusing `/wg-init` with a 403 from outside the tunnel,
  which left nodes no way to get a tunnel. `/wg-init` still refuses requests
  that come through a trusted proxy
- Fixed `wg0` being created without an address and left down, so handshakes
  completed but no request through the tunnel reached the service
  ([#112](https://github.com/OpenCHAMI/metadata-service/issues/112))
- Fixed the WireGuard address allocator handing out only the 256 addresses
  of the server's last octet in a wider pool, then looping forever while
  holding its lock, which hung every later `/wg-init`. It now walks the whole
  prefix and returns an error when the pool is full
  ([#111](https://github.com/OpenCHAMI/metadata-service/issues/111))
- Fixed WireGuard peer changes rewriting the whole state file while holding
  the peer lock, which made adding peers quadratic. State is now written in
  the background, outside the lock, and a peer removed after phone-home
  returns its address to the pool
  ([#121](https://github.com/OpenCHAMI/metadata-service/issues/121))
- Fixed `/phone-home` removing the node's WireGuard peer before its reply had
  gone back through that peer's tunnel, so the node never received the 200.
  The peer is now removed 10 seconds after the reply
  ([#122](https://github.com/OpenCHAMI/metadata-service/issues/122))
- Fixed WireGuard peers left behind when the service stops during those 10
  seconds: a restored peer with no stored `WireGuardPeer` is removed at startup
- Fixed a node that enrolls again with the same key during those 10 seconds
  losing its new tunnel when its old peer is removed
- Fixed `/user-data`, and the config of a group with no stored data, making
  cloud-init finish `degraded` with an `empty cloud config` warning. Both now
  return an explicit empty mapping
  ([#102](https://github.com/OpenCHAMI/metadata-service/issues/102))

- Fixed the container image build failing with goreleaser 2.20 and later by
  building `linux/amd64` binaries for both the `v1` baseline and `v3`. The
  container image publishes `v1` as `linux/amd64` and `v3` as
  `linux/amd64/v3`, and release archives for `v3` carry a `_v3` suffix
  ([#71](https://github.com/OpenCHAMI/metadata-service/issues/71))
- `/network-config` no longer includes a `description` for each interface, which
  cloud-init's schema check rejected
  ([#107](https://github.com/OpenCHAMI/metadata-service/issues/107))
- `go build ./...` and `go vet ./...` failed because the root `doc.go` declared
  `package main` without a `main` function
- `cmd/server/main.go` no longer carries a "Code generated ... DO NOT EDIT"
  header, so linters check it
- `/meta-data` left out interfaces that are in SMD's EthernetInterfaces but have
  no matching Redfish NIC data. `/network-config` still lists only Redfish NICs
  ([#110](https://github.com/OpenCHAMI/metadata-service/issues/110))
- `Dockerfile.standalone` defaulted to a Go toolchain older than `go.mod`
  requires
- `/wg-init` created a second peer, with a second VPN IP, for a public key
  already registered through `/wireguardpeers`. Concurrent `/wg-init` calls for
  the same key can no longer create two peers either

### Known Limitations

- `/.well-known/api-catalog` and the OpenAPI `servers` entry report
  `http://localhost:8080` in every deployment (OpenCHAMI/fabrica#170)
- `/wg-init` scans every stored WireGuard peer when it does not find one under
  the legacy UID, so its cost grows with the number of peers
- `/wireguardpeers` does not reject a public key that another peer already
  uses, so a peer created there at the same moment as a `/wg-init` call for
  the same key can still produce a duplicate

## [0.2.1] - 2026-08-04

### Changed

- Standardized the server environment variable prefix to `METADATA_SERVICE`
- Updated configuration discovery to use `/etc/metadata-service/config.yaml`
  and the platform-specific user configuration directory
- Renamed the built server and client binaries from `ochami-metadata-*` to
  `metadata-service-*`
- Reduced SMD synchronization API calls by using bulk group membership,
  Ethernet interface, and Ethernet NIC lookups while retaining the existing
  cache when bulk synchronization fails
- Updated `github.com/getkin/kin-openapi` from v0.133.0 to v0.144.0
- BREAKING: Changed the Go module and import path from
  `github.com/OpenCHAMI/metadata-service` to
  `github.com/openchami/metadata-service`

### Fixed

- Added support for the standardized non-prefixed TokenSmith environment
  variables, including `TOKENSMITH_BOOTSTRAP_POLICY_SCOPES_HINT`, replacing
  the legacy `TOKENSMITH_SCOPES` variable

## [0.2.0] - 2026-07-22

### Added

- Added WireGuardPeer reconciliation runtime and reconciler support for
  applying persisted WireGuard peer intent to device state
- Added WireGuard peer allocation persistence, deterministic peer UIDs, peer
  status handling, and reconciliation/deletion tests
- Added Prometheus metrics support with `enable_metrics`/`--enable-metrics`,
  `metrics_port`/`--metrics-port`, and `/metrics` endpoints
- Added generated `version` commands and build/version metadata for the server
  and client
- Added generated simple create/update client helpers for resource APIs
- Added architecture, client usage, deployment, FAQ, troubleshooting, and
  WireGuard testing documentation

### Changed

- Regenerated server and client using Fabrica v0.4.9
- Updated cloud-init template handling to return group templates unrendered for
  client-side cloud-init rendering
- Updated template context to use the cloud-init datasource-style `ds` wrapper
- Updated WireGuard initialization to persist `WireGuardPeer` resources and
  return accepted peer allocation responses
- Updated code generation checks to use a locally built Fabrica binary
- Updated Go version to 1.26.5
- Updated `github.com/go-chi/chi/v5` from v5.2.3 to v5.2.4

### Fixed

- Fixed config precedence so underscore-separated YAML and environment keys
  override defaults while CLI flags continue to use hyphen-separated names
- Added `/etc/ochami-metadata` to the server config search path
- Fixed SMD sync startup race by waiting for token readiness before background
  synchronization
- Improved SMD dynamic token logging and diagnostics
- Fixed metadata validation sample data to include expected cloud-init keys
- Fixed WireGuard key handling by converting base64 keys to hex for
  `wireguard-go`
- Fixed WireGuard route registration and middleware ordering issues

## [0.1.2] - 2026-06-17

### Added

- Added YAML struct tags to allow marshalling/unmarshalling YAML data for resources

### Changed

- Regenerated server and client using Fabrica v0.4.8
- Generalized container runtime in Makefile

## [0.1.1] - 2026-06-02

### Added

- Added `--log-level`/`-l` flag and debug messages for client containing HTTP request/response details
- Added client unit tests
- Added SMD integration service with caching and dynamic token support

### Changed

- Regenerated server and client using Fabrica v0.4.7

## [0.1.0] - 2026-05-12

Initial release.

### Added

- Fabrica-generated resource APIs and client commands for `clusterdefaults`, `group`, `instanceinfo`, and `wireguardpeer`.
- NoCloud-style cloud-init endpoints at `/meta-data`, `/user-data`, `/vendor-data`, `/network-config`, and `/{group}.yaml`.
- OpenAPI output at `/openapi.json`, Swagger UI at `/docs`, and a health endpoint at `/health`.
- File-backed persistence under `/data` for generated resources and WireGuard state.
- Mock SMD data for local development when `SMD_URL` is unset.
- Group template validation with Pongo2 rendering, YAML validation, required-variable tracking, and template history/status fields.
- Userspace WireGuard bootstrap support with `/wg-init`, `/phone-home/{id}`, persistence, reverse lookup integration, and generated `wireguardpeer` resources.

### Changed

- Replaced the legacy admin workflow with generated resource APIs and a generated client.
- Standardized server defaults around `/data` storage and explicit dash-to-underscore flag aliases for server configuration.
- Expanded request identity resolution to prefer WireGuard IP reverse lookup before falling back to direct IP lookup.
- Preferred HMN interface data when selecting boot IP and MAC values for metadata generation.

### Fixed

- Filtered `vendor-data` includes so groups without templates stay visible in `/meta-data` but do not produce empty include entries.
- Added fallback IP and MAC resolution from SMD component data when Ethernet interface records are incomplete.
- Corrected local development docs and example scripts to match the current mock SMD addresses, generated client request shape, and WireGuard flag behavior.
