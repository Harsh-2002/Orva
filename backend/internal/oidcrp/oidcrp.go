// Package oidcrp implements the external OpenID Connect relying-party
// operations used by Orva: bounded discovery, authorization-code exchange, and
// strict ID-token verification.
package oidcrp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	CallbackPath        = "/api/v1/auth/oidc/callback"
	requestTimeout      = 10 * time.Second
	maxResponseBodySize = 1 << 20
	maxIssuerLength     = 2048
	maxEndpointLength   = 4096
)

// AllowedSigningAlgs is the explicit asymmetric-only ID-token algorithm
// allowlist. It intentionally excludes none and all HMAC algorithms.
var AllowedSigningAlgs = []string{
	oidc.RS256, oidc.RS384, oidc.RS512,
	oidc.ES256, oidc.ES384, oidc.ES512,
	oidc.PS256, oidc.PS384, oidc.PS512,
	oidc.EdDSA,
}

var (
	ErrRedirectRejected = errors.New("OIDC provider redirect is not allowed")
	ErrInvalidIssuer    = errors.New("invalid OIDC issuer URL")
	ErrInvalidEndpoint  = errors.New("invalid OIDC discovery endpoint")
)

type Metadata struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	JWKSURI               string   `json:"jwks_uri"`
	EndSessionEndpoint    string   `json:"end_session_endpoint"`
	ScopesSupported       []string `json:"scopes_supported"`
}

type Provider struct {
	metadata Metadata
	oid      *oidc.Provider
}

type Claims struct {
	Subject           string
	Email             string
	PreferredUsername string
	Groups            []string
	GroupsPresent     bool
	GroupsValid       bool
}

// ValidateIssuer enforces an absolute HTTPS issuer URL, allowing HTTP only for
// loopback hosts used by local tests and development.
func ValidateIssuer(raw string) error {
	if raw == "" || raw != strings.TrimSpace(raw) || len(raw) > maxIssuerLength || !utf8.ValidString(raw) || hasControl(raw) {
		return ErrInvalidIssuer
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Opaque != "" || u.Host == "" || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawFragment != "" {
		return ErrInvalidIssuer
	}
	if !allowedScheme(u) {
		return ErrInvalidIssuer
	}
	return nil
}

func hasControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func isLoopbackHost(hostname string) bool {
	if strings.EqualFold(hostname, "localhost") {
		return true
	}
	ip := net.ParseIP(hostname)
	return ip != nil && ip.IsLoopback()
}

func allowedScheme(u *url.URL) bool {
	switch strings.ToLower(u.Scheme) {
	case "https":
		return true
	case "http":
		return isLoopbackHost(u.Hostname())
	default:
		return false
	}
}

func validateEndpointURL(raw string) error {
	if raw == "" || len(raw) > maxEndpointLength || !utf8.ValidString(raw) || hasControl(raw) {
		return ErrInvalidEndpoint
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Opaque != "" || u.Host == "" || u.Hostname() == "" ||
		u.User != nil || u.Fragment != "" || u.RawFragment != "" {
		return ErrInvalidEndpoint
	}
	if !allowedScheme(u) {
		return ErrInvalidEndpoint
	}
	return nil
}

type limitedRoundTripper struct {
	next  http.RoundTripper
	limit int64
}

func (t *limitedRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.Body != nil {
		resp.Body = &limitedReadCloser{
			rc: resp.Body,
			r:  io.LimitReader(resp.Body, t.limit),
		}
	}
	return resp, nil
}

type limitedReadCloser struct {
	rc io.ReadCloser
	r  io.Reader
}

func (l *limitedReadCloser) Read(p []byte) (int, error) { return l.r.Read(p) }
func (l *limitedReadCloser) Close() error               { return l.rc.Close() }

func newHTTPClient() *http.Client {
	var base http.RoundTripper = http.DefaultTransport
	if transport, ok := http.DefaultTransport.(*http.Transport); ok {
		cloned := transport.Clone()
		cloned.ResponseHeaderTimeout = requestTimeout
		base = cloned
	}
	return &http.Client{
		Timeout: requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return ErrRedirectRejected
		},
		Transport: &limitedRoundTripper{next: base, limit: maxResponseBodySize},
	}
}

func Discover(ctx context.Context, issuer string) (*Provider, error) {
	if err := ValidateIssuer(issuer); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = oidc.ClientContext(ctx, newHTTPClient())
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, fmt.Errorf("OIDC discovery failed: %w", err)
	}
	var raw struct {
		Issuer                string   `json:"issuer"`
		AuthorizationEndpoint string   `json:"authorization_endpoint"`
		TokenEndpoint         string   `json:"token_endpoint"`
		JWKSURI               string   `json:"jwks_uri"`
		EndSessionEndpoint    string   `json:"end_session_endpoint"`
		ScopesSupported       []string `json:"scopes_supported"`
	}
	if err := provider.Claims(&raw); err != nil {
		return nil, fmt.Errorf("OIDC discovery claims: %w", err)
	}
	if raw.Issuer != issuer {
		return nil, errors.New("OIDC discovery issuer mismatch")
	}
	if err := validateEndpointURL(raw.AuthorizationEndpoint); err != nil {
		return nil, fmt.Errorf("%w: authorization_endpoint", ErrInvalidEndpoint)
	}
	if err := validateEndpointURL(raw.TokenEndpoint); err != nil {
		return nil, fmt.Errorf("%w: token_endpoint", ErrInvalidEndpoint)
	}
	if err := validateEndpointURL(raw.JWKSURI); err != nil {
		return nil, fmt.Errorf("%w: jwks_uri", ErrInvalidEndpoint)
	}
	if raw.EndSessionEndpoint != "" {
		if err := validateEndpointURL(raw.EndSessionEndpoint); err != nil {
			return nil, fmt.Errorf("%w: end_session_endpoint", ErrInvalidEndpoint)
		}
	}
	scopes := raw.ScopesSupported
	if scopes == nil {
		scopes = []string{}
	}
	return &Provider{
		metadata: Metadata{
			Issuer:                raw.Issuer,
			AuthorizationEndpoint: raw.AuthorizationEndpoint,
			TokenEndpoint:         raw.TokenEndpoint,
			JWKSURI:               raw.JWKSURI,
			EndSessionEndpoint:    raw.EndSessionEndpoint,
			ScopesSupported:       append([]string(nil), scopes...),
		},
		oid: provider,
	}, nil
}

func (p *Provider) Metadata() Metadata {
	if p == nil {
		return Metadata{}
	}
	meta := p.metadata
	meta.ScopesSupported = append([]string(nil), meta.ScopesSupported...)
	if meta.ScopesSupported == nil {
		meta.ScopesSupported = []string{}
	}
	return meta
}

func (p *Provider) AuthCodeURL(clientID, redirectURI string, scopes []string, state, nonce, codeChallenge string) (string, error) {
	if p == nil || p.metadata.AuthorizationEndpoint == "" {
		return "", errors.New("OIDC provider is not configured")
	}
	endpoint, err := url.Parse(p.metadata.AuthorizationEndpoint)
	if err != nil {
		return "", ErrInvalidEndpoint
	}
	q := endpoint.Query()
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", strings.Join(scopes, " "))
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	endpoint.RawQuery = q.Encode()
	return endpoint.String(), nil
}

func (p *Provider) oauthConfig(clientID, clientSecret, redirectURI string) (*oauth2.Config, error) {
	if p == nil || p.metadata.AuthorizationEndpoint == "" || p.metadata.TokenEndpoint == "" {
		return nil, errors.New("OIDC provider is not configured")
	}
	return &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURL:  redirectURI,
		Endpoint: oauth2.Endpoint{
			AuthURL:   p.metadata.AuthorizationEndpoint,
			TokenURL:  p.metadata.TokenEndpoint,
			AuthStyle: oauth2.AuthStyleInHeader,
		},
	}, nil
}

func (p *Provider) ExchangeCode(ctx context.Context, clientID, clientSecret, redirectURI, code, codeVerifier string) (*oauth2.Token, error) {
	conf, err := p.oauthConfig(clientID, clientSecret, redirectURI)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = oidc.ClientContext(ctx, newHTTPClient())
	return conf.Exchange(ctx, code, oauth2.VerifierOption(codeVerifier))
}

func IDTokenFromToken(token *oauth2.Token) string {
	if token == nil {
		return ""
	}
	raw, _ := token.Extra("id_token").(string)
	return raw
}

func (p *Provider) VerifyIDToken(ctx context.Context, rawIDToken, clientID, expectedNonce string) (*Claims, error) {
	if p == nil || p.oid == nil {
		return nil, errors.New("OIDC provider is not configured")
	}
	if rawIDToken == "" || clientID == "" || expectedNonce == "" {
		return nil, errors.New("OIDC ID token verification parameters missing")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = oidc.ClientContext(ctx, newHTTPClient())
	verifier := p.oid.VerifierContext(ctx, &oidc.Config{
		ClientID:             clientID,
		SupportedSigningAlgs: AllowedSigningAlgs,
	})
	idToken, err := verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return nil, fmt.Errorf("OIDC ID token verification failed: %w", err)
	}
	if idToken.Subject == "" {
		return nil, errors.New("OIDC ID token missing subject")
	}
	if idToken.Issuer != p.metadata.Issuer {
		return nil, errors.New("OIDC ID token issuer mismatch")
	}
	if idToken.Nonce != expectedNonce {
		return nil, errors.New("OIDC ID token nonce mismatch")
	}
	var payload struct {
		Azp               *string         `json:"azp"`
		Email             string          `json:"email"`
		PreferredUsername string          `json:"preferred_username"`
		Groups            json.RawMessage `json:"groups"`
	}
	if err := idToken.Claims(&payload); err != nil {
		return nil, fmt.Errorf("OIDC ID token claims: %w", err)
	}
	if payload.Azp != nil && *payload.Azp != clientID {
		return nil, errors.New("OIDC ID token azp mismatch")
	}
	claims := &Claims{
		Subject:           idToken.Subject,
		Email:             payload.Email,
		PreferredUsername: payload.PreferredUsername,
		Groups:            []string{},
	}
	if len(payload.Groups) > 0 {
		claims.GroupsPresent = true
		trimmed := strings.TrimSpace(string(payload.Groups))
		if trimmed != "null" {
			var rawGroups []json.RawMessage
			if err := json.Unmarshal(payload.Groups, &rawGroups); err == nil {
				groups := make([]string, 0, len(rawGroups))
				valid := true
				for _, rawGroup := range rawGroups {
					item := strings.TrimSpace(string(rawGroup))
					if len(item) == 0 || item[0] != '"' {
						valid = false
						break
					}
					var group string
					if err := json.Unmarshal(rawGroup, &group); err != nil {
						valid = false
						break
					}
					groups = append(groups, group)
				}
				if valid {
					claims.Groups = groups
					claims.GroupsValid = true
				}
			}
		}
	}
	return claims, nil
}
