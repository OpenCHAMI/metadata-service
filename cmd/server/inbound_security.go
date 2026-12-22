// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/MicahParks/keyfunc/v3"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/golang-jwt/jwt/v5"
	"github.com/openchami/metadata-service/pkg/handlers"
	"github.com/spf13/viper"
)

type inboundSecurityConfig struct {
	JWKSURL             string
	Issuer              string
	Audience            string
	InsecureDevelopment bool
}

// Kubernetes and legacy container links use the application prefix for service discovery.
var serviceLinkEnvKey = regexp.MustCompile(`^METADATA_SERVICE_(SERVICE_HOST|SERVICE_PORT(_[A-Z0-9_]+)?|PORT_[0-9]+_(TCP|UDP|SCTP)(_(ADDR|PORT|PROTO))?)$`)

// discardServiceLinkPort leaves numeric operator overrides and invalid values
// to normal config decoding. A service-link URI is discovery data.
func discardServiceLinkPort() error {
	const name = "METADATA_SERVICE_PORT"
	scheme, endpoint, _ := strings.Cut(os.Getenv(name), "://")
	if scheme == "tcp" || scheme == "udp" || scheme == "sctp" {
		if addr, err := netip.ParseAddrPort(endpoint); err == nil && addr.Port() != 0 {
			return os.Unsetenv(name)
		}
	}
	return nil
}

func loadInboundSecurityConfig(v *viper.Viper, allowInsecure bool) (inboundSecurityConfig, error) {
	c := inboundSecurityConfig{
		JWKSURL: strings.TrimSpace(v.GetString("jwks_url")), Issuer: strings.TrimSpace(v.GetString("jwt_issuer")),
		Audience: strings.TrimSpace(v.GetString("jwt_audience")), InsecureDevelopment: v.GetBool("insecure_development"),
	}
	// Reject unknown keys to catch misspelled or obsolete security settings.
	known := map[string]bool{
		"wireguard_server": true, "smd_url": true, "smd_jwt": true, "smd_token": true,
		"jwks_url": true, "jwt_issuer": true, "jwt_audience": true, "insecure_development": true,
		"enable_auth": true, "config": true, "mock_smd": true,
		// The generated event runtime reads these directly from Viper.
		"event_type_prefix": true, "lifecycle_events_enabled": true, "condition_events_enabled": true,
	}
	addConfigKeys(known, reflect.TypeFor[Config]())
	for _, key := range v.AllKeys() {
		if !known[key] {
			return c, fmt.Errorf("unknown configuration key %q", key)
		}
	}
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if serviceLinkEnvKey.MatchString(name) {
			continue
		}
		if strings.HasPrefix(name, "METADATA_SERVICE_") && !known[strings.ToLower(strings.TrimPrefix(name, "METADATA_SERVICE_"))] {
			return c, fmt.Errorf("unknown environment key %q", name)
		}
	}
	if v.IsSet("enable_auth") && (!v.GetBool("enable_auth") || c.InsecureDevelopment) {
		return c, errors.New("legacy enable_auth requires true and a configured verifier; remove it for insecure development")
	}
	if c.InsecureDevelopment && !allowInsecure {
		return c, errors.New("insecure development requires the explicit --insecure-development flag")
	}
	if c.InsecureDevelopment {
		if c.JWKSURL != "" || c.Issuer != "" || c.Audience != "" {
			return c, errors.New("insecure_development cannot be combined with JWT configuration")
		}
		return c, nil
	}
	if c.JWKSURL == "" || c.Issuer == "" || c.Audience == "" {
		return c, errors.New("jwks_url, jwt_issuer and jwt_audience are required")
	}
	u, err := url.Parse(c.JWKSURL)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" {
		return c, errors.New("invalid jwks_url")
	}
	addr, addrErr := netip.ParseAddr(u.Hostname())
	if u.Scheme != "https" && (u.Scheme != "http" || addrErr != nil || !addr.IsLoopback()) {
		return c, errors.New("jwks_url requires HTTPS (HTTP allowed only for literal loopback test servers)")
	}
	return c, nil
}

func addConfigKeys(known map[string]bool, typ reflect.Type) {
	for i := range typ.NumField() {
		field := typ.Field(i)
		name, options, _ := strings.Cut(field.Tag.Get("mapstructure"), ",")
		if field.Anonymous && options == "squash" {
			addConfigKeys(known, field.Type)
		} else if name != "" {
			known[name] = true
		}
	}
}

type inboundSecurity struct {
	config  inboundSecurityConfig
	keyfunc jwt.Keyfunc
}

func newInboundSecurity(ctx context.Context, c inboundSecurityConfig) (*inboundSecurity, error) {
	s := &inboundSecurity{config: c}
	if c.InsecureDevelopment {
		slog.Warn("INSECURE DEVELOPMENT: administrative API authorization disabled")
		return s, nil
	}
	noErrorReturnFirstHTTPReq := false
	kf, err := keyfunc.NewDefaultOverrideCtx(ctx, []string{c.JWKSURL}, keyfunc.Override{
		Client: &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return errors.New("JWKS redirects are disabled")
			},
		},
		NoErrorReturnFirstHTTPReq: &noErrorReturnFirstHTTPReq, RefreshInterval: 5 * time.Minute,
		RateLimitWaitMax: 100 * time.Millisecond,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize JWT verifier: %w", err)
	}
	s.keyfunc = kf.Keyfunc
	return s, nil
}

// routeScope classifies registered Chi patterns. Public and bootstrap endpoints
// have no operator scope; bootstrap uses the ingress policy in requestip.
func routeScope(method, path string) (scope string, classified bool) {
	path = strings.TrimSuffix(path, "/")
	read := method == http.MethodGet || method == http.MethodHead
	if read {
		switch path {
		case "/health", "/service/status", "/.well-known/api-catalog", "/docs", "/openapi.json",
			"/meta-data", "/user-data", "/vendor-data", "/network-config", handlers.GroupUserDataRoute:
			return "", true
		}
	}
	if path == "/metrics" {
		// Fabrica registers the entire metrics handler for this public path.
		return "", true
	}
	if path == "/debug" || strings.HasPrefix(path, "/debug/") {
		return "debug:profile", true
	}
	switch path {
	case "/wg-init", "/phone-home/{id}":
		return "", method == http.MethodPost
	}

	path, item, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	switch path {
	case "clusterdefaultss":
		scope = "metadata"
	case "groups":
		scope = "groups"
	case "instanceinfos":
		scope = "instanceinfo"
	case "wireguardpeers":
		scope = "wireguardpeers"
	default:
		return "", false
	}
	switch item {
	case "":
		if method == http.MethodPost {
			return scope + ":write", true
		}
		return scope + ":read", read
	case "{uid}":
		if read {
			return scope + ":read", true
		}
		return scope + ":write", method == http.MethodPut || method == http.MethodPatch || method == http.MethodDelete
	case "{uid}/status":
		return scope + ":write", method == http.MethodPut || method == http.MethodPatch
	default:
		return "", false
	}
}

func validateRouteInventory(r chi.Routes) error {
	return chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if _, ok := routeScope(method, route); !ok {
			return fmt.Errorf("route has no security policy: %s %s", method, route)
		}
		return nil
	})
}

func (s *inboundSecurity) middleware(routes chi.Routes) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Match on the same path used by Chi, including its raw-path handling.
			path := r.URL.RawPath
			if path == "" {
				path = r.URL.Path
			}
			pattern := routes.Find(chi.NewRouteContext(), r.Method, path)
			if pattern != "" {
				scope, ok := routeScope(r.Method, pattern)
				if !ok {
					denySecurity(w, r, pattern, http.StatusNotFound, "unclassified_route")
					return
				}
				if scope != "" && !s.authorize(w, r, scope, pattern) {
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func denySecurity(w http.ResponseWriter, r *http.Request, pattern string, status int, reason string) {
	// Never log the URL, Authorization, token, claims, template, or verifier error.
	slog.WarnContext(r.Context(), "request denied", "event", "authorization_denied",
		"status", status, "reason", reason, "method", r.Method,
		"route", pattern, "request_id", middleware.GetReqID(r.Context()))
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer realm="metadata-service"`)
	}
	http.Error(w, http.StatusText(status), status)
}

func (s *inboundSecurity) authorize(w http.ResponseWriter, r *http.Request, scope, pattern string) bool {
	if s.config.InsecureDevelopment {
		return true
	}
	fields := strings.Fields(r.Header.Get("Authorization"))
	if len(r.Header.Values("Authorization")) != 1 || len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
		denySecurity(w, r, pattern, http.StatusUnauthorized, "missing_or_invalid_credentials")
		return false
	}
	claims := jwt.MapClaims{}
	token, err := jwt.ParseWithClaims(fields[1], claims, s.keyfunc,
		jwt.WithValidMethods([]string{"RS256", "RS384", "RS512", "PS256", "PS384", "PS512", "ES256", "ES384", "ES512"}),
		jwt.WithIssuer(s.config.Issuer), jwt.WithAudience(s.config.Audience),
		jwt.WithExpirationRequired(), jwt.WithIssuedAt(),
	)
	if err != nil || token == nil || !token.Valid {
		denySecurity(w, r, pattern, http.StatusUnauthorized, "invalid_credentials")
		return false
	}
	sub, _ := claims["sub"].(string)
	iat, iatErr := claims.GetIssuedAt()
	if strings.TrimSpace(sub) == "" || iatErr != nil || iat == nil {
		denySecurity(w, r, pattern, http.StatusUnauthorized, "invalid_credentials")
		return false
	}
	var scopes []string
	switch value := claims["scope"].(type) {
	case string:
		scopes = strings.Fields(value)
	case []any:
		for _, item := range value {
			str, ok := item.(string)
			if !ok {
				denySecurity(w, r, pattern, http.StatusUnauthorized, "invalid_credentials")
				return false
			}
			scopes = append(scopes, str)
		}
	case nil:
	default:
		denySecurity(w, r, pattern, http.StatusUnauthorized, "invalid_credentials")
		return false
	}
	if !slices.Contains(scopes, scope) {
		denySecurity(w, r, pattern, http.StatusForbidden, "insufficient_scope")
		return false
	}
	return true
}
