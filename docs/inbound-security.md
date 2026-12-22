<!--
SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
SPDX-License-Identifier: MIT
-->

# Inbound API authorization

Configure the operator JWT verifier before upgrading. It is independent of
the SMD and TokenSmith settings that metadata-service uses for outbound calls.

```yaml
jwks_url: https://identity.example.org/.well-known/jwks.json
jwt_issuer: https://identity.example.org
jwt_audience: metadata-service
```

The equivalent CLI flags are `--jwks-url`, `--jwt-issuer`, and
`--jwt-audience`. The equivalent environment variables are
`METADATA_SERVICE_JWKS_URL`, `METADATA_SERVICE_JWT_ISSUER`, and
`METADATA_SERVICE_JWT_AUDIENCE`. Flag values take precedence over environment
values, followed by the configuration file. Legacy `enable_auth: true` is
accepted with complete verifier settings.

The service requires a reachable JWKS at startup and refreshes it every five
minutes. Use HTTPS and keep signing keys available while tokens signed with
those keys are still valid. Literal loopback HTTP is available for tests.
Incomplete verifier settings, invalid JWKS URLs, unknown configuration keys,
and unreachable initial JWKS prevent startup. Use the explicit
`--insecure-development` flag to exercise local fixtures without an issuer.
Bind those fixtures to loopback. The server logs when this flag disables
operator authorization.

The server ignores Kubernetes and legacy container service-link variables.
A numeric `METADATA_SERVICE_PORT` still overrides the configured listen port.

## Route policy

| Routes | Required scope |
| --- | --- |
| GET cluster defaults collection or item | `metadata:read` |
| GET template groups collection or item | `groups:read` |
| GET instance information collection or item | `instanceinfo:read` |
| GET WireGuard peers collection or item | `wireguardpeers:read` |
| POST collection, PUT/PATCH/DELETE item, PUT/PATCH item status | Corresponding `:write` scope |
| Enabled debug/profiler routes | `debug:profile` |

The verifier accepts RS, PS, or ES signatures with SHA-2 and requires matching
issuer and audience, a subject, expiration, and issued-at. Scope values are
exact, in a whitespace-separated string or an array of strings. Missing or
invalid credentials return HTTP 401 with a Bearer challenge. Valid
credentials with insufficient scope return HTTP 403.
Denial logs identify the registered route pattern and request ID. Raw URLs and
credentials are excluded from the denial event.

Health, service status, OpenAPI, API catalog, docs, and both metrics listeners
retain their existing public policies. Cloud-init bootstrap requires the
configured node identity policy and works without a JWT. Only configured
reverse proxies can supply the cloud-init forwarding chain. WireGuard
enrollment and cleanup continue to use the direct transport peer. See
[deployment ingress configuration](DEPLOYMENT.md#reverse-proxy-and-wireguard-ingress).

## Upgrade checks

Give existing operators and automation site-issued tokens with the new
audience and their specific read and write scopes. Validate one scoped
operator read and mutation plus a node boot without an operator token before
rolling out. Check both direct VPN access and the reverse-proxied cloud-init
request path where deployed. The route scopes follow the service's proposal
in [issue #69](https://github.com/OpenCHAMI/metadata-service/issues/69).
Cross-project policy is tracked in
[roadmap #142](https://github.com/OpenCHAMI/roadmap/issues/142).
