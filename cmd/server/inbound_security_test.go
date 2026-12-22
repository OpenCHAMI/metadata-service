// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/openchami/fabrica/pkg/events"
	"github.com/openchami/metadata-service/pkg/handlers"
	"github.com/spf13/viper"
)

func testInboundSecurity(t *testing.T) (*inboundSecurity, func(jwt.MapClaims) string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s := &inboundSecurity{config: inboundSecurityConfig{Issuer: "https://issuer.test", Audience: "metadata-service"},
		keyfunc: func(token *jwt.Token) (any, error) {
			if token.Header["kid"] != "test" {
				return nil, fmt.Errorf("unknown key")
			}
			return &key.PublicKey, nil
		}}
	sign := func(overrides jwt.MapClaims) string {
		claims := jwt.MapClaims{"iss": "https://issuer.test", "aud": "metadata-service", "sub": "operator", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Add(-time.Minute).Unix(), "scope": "metadata:read"}
		for key, value := range overrides {
			if value == nil {
				delete(claims, key)
			} else {
				claims[key] = value
			}
		}
		tok := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
		tok.Header["kid"] = "test"
		raw, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	return s, sign
}

func setupSecureRouter(t *testing.T, security *inboundSecurity) http.Handler {
	t.Helper()
	previousMock, previousWG, previousHealth := mockSMD, currentWGController, currentSMDHealth
	previousEvents := events.GetEventConfig()
	viper.Reset()
	cfg := DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.Debug = true
	mockSMD = true
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		mockSMD = previousMock
		currentWGController = previousWG
		currentSMDHealth = previousHealth
		events.SetEventConfig(previousEvents)
		viper.Reset()
	})
	features, err := loadGeneratedFeatures(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(features.Close)
	handler, err := newRouter(ctx, cfg, features, security)
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func TestProductionGeneratedRoutesAuthorization(t *testing.T) {
	s, sign := testInboundSecurity(t)
	handler := setupSecureRouter(t, s)
	resources := map[string]string{"clusterdefaultss": "metadata", "groups": "groups", "instanceinfos": "instanceinfo", "wireguardpeers": "wireguardpeers"}
	for resource, scope := range resources {
		for _, route := range []struct{ method, suffix, permission string }{
			{"GET", "", "read"}, {"POST", "", "write"}, {"GET", "/some-uid", "read"},
			{"GET", "/", "read"}, {"POST", "/", "write"}, {"PUT", "/some-uid/", "write"}, {"PATCH", "/some-uid/", "write"}, {"DELETE", "/some-uid/", "write"},
			{"PUT", "/some-uid/status/", "write"}, {"PATCH", "/some-uid/status/", "write"},
		} {
			for _, credential := range []struct {
				name, token string
				want        int
			}{
				{"anonymous", "", 401}, {"malformed", "garbage", 401},
				{"wrong_scope", sign(jwt.MapClaims{"scope": "unrelated:read"}), 403},
				{"opposite_scope", sign(jwt.MapClaims{"scope": scope + ":" + map[string]string{"read": "write", "write": "read"}[route.permission]}), 403},
			} {
				t.Run(resource+"/"+route.method+route.suffix+"/"+credential.name, func(t *testing.T) {
					req := httptest.NewRequest(route.method, "/"+resource+route.suffix, nil)
					if credential.token != "" {
						req.Header.Set("Authorization", "Bearer "+credential.token)
					}
					recorder := httptest.NewRecorder()
					handler.ServeHTTP(recorder, req)
					if recorder.Code != credential.want {
						t.Fatalf("got %d want %d: %s", recorder.Code, credential.want, recorder.Body.String())
					}
				})
			}
		}
		t.Run(resource+"/authorized_read", func(t *testing.T) {
			req := httptest.NewRequest("GET", "/"+resource+"/", nil)
			req.Header.Set("Authorization", "Bearer "+sign(jwt.MapClaims{"scope": []string{scope + ":read"}}))
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, req)
			if recorder.Code != 200 {
				t.Fatalf("got %d: %s", recorder.Code, recorder.Body.String())
			}
		})
	}
	for _, path := range []string{"/debug/pprof/", "/debug/pprof/cmdline"} {
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 401 {
			t.Errorf("%s returned %d", path, w.Code)
		}
	}
	for _, path := range []string{"/health", "/service/status", "/.well-known/api-catalog", "/docs", "/openapi.json", "/metrics", "/meta-data", "/user-data"} {
		req := httptest.NewRequest("GET", path, nil)
		req.RemoteAddr = "10.252.0.26:1234"
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Errorf("public/bootstrap %s returned %d", path, w.Code)
		}
	}
}

func TestRouteInventoryAcceptsNoCloudRoutes(t *testing.T) {
	router := chi.NewRouter()
	router.Get(handlers.GroupUserDataRoute, handlers.GroupUserDataHandler(nil, nil))
	if err := validateRouteInventory(router); err != nil {
		t.Fatalf("NoCloud route rejected by inbound policy: %v", err)
	}
}

func TestRouteInventoryRejectsUnclassifiedRoutes(t *testing.T) {
	for _, path := range []string{"/something-new", "/groups/extra", "/another.yaml", "/phone-home/extra"} {
		r := chi.NewRouter()
		r.Get(path, func(http.ResponseWriter, *http.Request) {})
		if err := validateRouteInventory(r); err == nil {
			t.Errorf("route %q accepted without a policy", path)
		}
	}
}

func TestSecurityConfigurationFailsClosed(t *testing.T) {
	const valid = "jwks_url: https://issuer.test/jwks\njwt_issuer: https://issuer.test\njwt_audience: metadata-service\n"
	for _, test := range []struct {
		name, yaml, want string
		flag             bool
	}{
		{name: "empty", want: "are required"},
		{name: "valid", yaml: valid + "data_dir: /test\ntrusted_proxy_cidrs: []\n"},
		{name: "generated event settings", yaml: valid + "event_type_prefix: org.example\nlifecycle_events_enabled: false\ncondition_events_enabled: false\n"},
		{name: "legacy true", yaml: valid + "enable_auth: true\n"},
		{name: "legacy false", yaml: valid + "enable_auth: false\n", want: "legacy enable_auth"},
		{name: "unknown", yaml: valid + "jwt_audienc: misplaced\n", want: "unknown configuration key"},
		{name: "invalid URL", yaml: strings.Replace(valid, "https://issuer.test/jwks", "https://issuer.test/jwks?token=secret", 1), want: "invalid jwks_url"},
		{name: "cleartext", yaml: strings.Replace(valid, "https://issuer.test/jwks", "http://issuer.test/jwks", 1), want: "requires HTTPS"},
		{name: "insecure config alone", yaml: "insecure_development: true\n", want: "explicit --insecure-development flag"},
		{name: "insecure flag", yaml: "insecure_development: true\n", flag: true},
		{name: "insecure conflict", yaml: valid + "insecure_development: true\n", flag: true, want: "cannot be combined"},
	} {
		t.Run(test.name, func(t *testing.T) {
			v := viper.New()
			v.SetConfigType("yaml")
			if err := v.ReadConfig(strings.NewReader(test.yaml)); err != nil {
				t.Fatal(err)
			}
			_, err := loadInboundSecurityConfig(v, test.flag)
			if test.want == "" && err != nil || test.want != "" &&
				(err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Errorf("configuration error %v, want %q", err, test.want)
			}
		})
	}
	t.Run("generated event environment settings", func(t *testing.T) {
		t.Setenv("METADATA_SERVICE_EVENT_TYPE_PREFIX", "org.example")
		t.Setenv("METADATA_SERVICE_LIFECYCLE_EVENTS_ENABLED", "false")
		t.Setenv("METADATA_SERVICE_CONDITION_EVENTS_ENABLED", "false")
		v := viper.New()
		v.SetEnvPrefix("METADATA_SERVICE")
		v.AutomaticEnv()
		v.SetConfigType("yaml")
		if err := v.ReadConfig(strings.NewReader(valid)); err != nil {
			t.Fatal(err)
		}
		if _, err := loadInboundSecurityConfig(v, false); err != nil {
			t.Fatalf("generated event environment settings rejected: %v", err)
		}
	})
	t.Setenv("METADATA_SERVICE_JWT_AUDIENC", "misspelled")
	if _, err := loadInboundSecurityConfig(viper.New(), false); err == nil || !strings.Contains(err.Error(), "unknown environment key") {
		t.Errorf("misspelled environment variable returned %v", err)
	}
}

func TestInboundTokenValidationAndAuditRedaction(t *testing.T) {
	s, sign := testInboundSecurity(t)
	var audit bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&audit, nil)))
	defer slog.SetDefault(previous)
	for _, tc := range []struct {
		name   string
		claims jwt.MapClaims
		want   int
	}{
		{"expired", jwt.MapClaims{"exp": time.Now().Add(-time.Second).Unix()}, 401},
		{"wrong_issuer", jwt.MapClaims{"iss": "other"}, 401},
		{"wrong_audience", jwt.MapClaims{"aud": "other"}, 401},
		{"missing_exp", jwt.MapClaims{"exp": nil}, 401},
		{"missing_iat", jwt.MapClaims{"iat": nil}, 401},
		{"future_iat", jwt.MapClaims{"iat": time.Now().Add(time.Hour).Unix()}, 401},
		{"future_nbf", jwt.MapClaims{"nbf": time.Now().Add(time.Hour).Unix()}, 401},
		{"missing_sub", jwt.MapClaims{"sub": nil}, 401},
		{"malformed_scope", jwt.MapClaims{"scope": []any{1}}, 401},
		{"missing_scope", jwt.MapClaims{"scope": nil}, 403},
		{"substring_scope", jwt.MapClaims{"scope": "metadata:read:all"}, 403},
		{"correct", nil, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := sign(tc.claims)
			req := httptest.NewRequest("GET", "/groups/?template=secret", nil)
			req.Header.Set("Authorization", "Bearer "+raw)
			w := httptest.NewRecorder()
			if s.authorize(w, req, "metadata:read", "/groups") {
				w.WriteHeader(200)
			}
			if w.Code != tc.want {
				t.Fatalf("got %d want %d", w.Code, tc.want)
			}
			if strings.Contains(audit.String(), raw) || strings.Contains(audit.String(), "template=") {
				t.Fatal("audit exposed credentials or request data")
			}
		})
	}
	for _, tc := range []struct {
		name   string
		method jwt.SigningMethod
		key    any
	}{
		{"hmac", jwt.SigningMethodHS256, []byte("a-very-long-secret-for-test-only")},
		{"wrong_key", jwt.SigningMethodES256, func() any { k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader); return k }()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tok := jwt.NewWithClaims(tc.method, jwt.MapClaims{"iss": s.config.Issuer, "aud": s.config.Audience, "sub": "user", "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(), "scope": "metadata:read"})
			tok.Header["kid"] = "test"
			raw, err := tok.SignedString(tc.key)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("GET", "/groups/", nil)
			req.Header.Set("Authorization", "Bearer "+raw)
			w := httptest.NewRecorder()
			if s.authorize(w, req, "metadata:read", "/groups") {
				t.Fatal("invalid signature accepted")
			}
			if w.Code != 401 {
				t.Fatal(w.Code)
			}
		})
	}
}

func TestProfilerRequiresDedicatedScope(t *testing.T) {
	s, sign := testInboundSecurity(t)
	router := setupSecureRouter(t, s)
	for _, tt := range []struct {
		scope string
		want  int
	}{
		{"metadata:read metadata:write", http.StatusForbidden},
		{"debug:profile", http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodGet, "/debug/pprof/cmdline", nil)
		req.Header.Set("Authorization", "Bearer "+sign(jwt.MapClaims{"scope": tt.scope}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != tt.want {
			t.Errorf("GET profiler with %q returned %d, want %d", tt.scope, w.Code, tt.want)
		}
	}
}

func TestDeniedRequestAuditIdentifiesMatchedRoute(t *testing.T) {
	s, sign := testInboundSecurity(t)
	router := setupSecureRouter(t, s)
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	token := sign(nil)
	req := httptest.NewRequest(http.MethodGet, "/groups/private-group?private-query=value", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Request-ID", "audit-request")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("GET group returned %d, want 403", w.Code)
	}
	var event map[string]any
	if err := json.Unmarshal(output.Bytes(), &event); err != nil {
		t.Fatal(err)
	}
	if event["route"] != "/groups/{uid}" || event["request_id"] != "audit-request" {
		t.Fatalf("missing route pattern or request ID: %s", output.String())
	}
	for _, private := range []string{token, "private-group", "private-query"} {
		if strings.Contains(output.String(), private) {
			t.Fatal("audit recorded raw request data")
		}
	}
}

func TestRouterRequiresInboundSecurity(t *testing.T) {
	if _, err := newRouter(t.Context(), DefaultConfig(), nil, nil); err == nil {
		t.Fatal("router accepted nil inbound security")
	}
}

func TestJWKSStartupAndLoopbackHTTP(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encode := func(value []byte) string { return base64.RawURLEncoding.EncodeToString(value) }
	document := map[string]any{"keys": []any{map[string]any{"kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "kid": "test", "x": encode(key.X.FillBytes(make([]byte, 32))), "y": encode(key.Y.FillBytes(make([]byte, 32)))}}}
	keys := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(document) }))
	defer keys.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, err := newInboundSecurity(ctx, inboundSecurityConfig{JWKSURL: keys.URL, Issuer: "https://issuer.test", Audience: "metadata-service"})
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(setupSecureRouter(t, s))
	defer api.Close()
	req, _ := http.NewRequest("GET", api.URL+"/groups/", nil)
	response, err := api.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != 401 {
		t.Fatal(response.StatusCode)
	}
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{"iss": s.config.Issuer, "aud": s.config.Audience, "sub": "operator", "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(), "scope": "groups:read"})
	token.Header["kid"] = "test"
	raw, err := token.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+raw)
	response, err = api.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatal(response.StatusCode)
	}
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer broken.Close()
	if _, err = newInboundSecurity(ctx, inboundSecurityConfig{JWKSURL: broken.URL, Issuer: s.config.Issuer, Audience: s.config.Audience}); err == nil {
		t.Fatal("unavailable JWKS accepted at startup")
	}
}

func TestProductionScopedGroupMutation(t *testing.T) {
	s, sign := testInboundSecurity(t)
	handler := setupSecureRouter(t, s)
	req := httptest.NewRequest("POST", "/groups/", strings.NewReader(`{"metadata":{"name":"authz-test"},"spec":{"template":"#cloud-config\n"}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+sign(jwt.MapClaims{"scope": "groups:write"}))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("authorized create: %d %s", w.Code, w.Body.String())
	}
	var created struct {
		Metadata struct {
			UID string `json:"uid"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest("DELETE", "/groups/"+created.Metadata.UID+"/", nil)
	req.Header.Set("Authorization", "Bearer "+sign(jwt.MapClaims{"scope": "groups:write"}))
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("authorized delete: %d %s", w.Code, w.Body.String())
	}
}
