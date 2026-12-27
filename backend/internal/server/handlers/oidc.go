package handlers

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	authpkg "github.com/Harsh-2002/Orva/backend/internal/auth"
	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/oidcrp"
	"github.com/Harsh-2002/Orva/backend/internal/secrets"
	"github.com/Harsh-2002/Orva/backend/internal/server/handlers/respond"
	"github.com/Harsh-2002/Orva/backend/internal/urlhint"
)

const (
	oidcStateTTLSeconds = 600
	oidcMaxScopes       = 16
	oidcMaxGroups       = 32
	oidcMaxRedirect     = 1024
	oidcMaxDisplayName  = 64
	oidcMaxSecret       = 4096
	oidcMaxClientID     = 255
	oidcMaxScopeToken   = 64
	oidcMaxGroupToken   = 256
	oidcSettingsMaxBody = 64 << 10
)

type OIDCHandler struct {
	*AuthHandler
	Secrets *secrets.Manager

	oidcLimiterOnce sync.Once
	oidcLimiter     *rateLimiter
}

func containsControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func oidcConfigured(cfg *database.OIDCProviderConfig) bool {
	if cfg == nil || !cfg.Enabled || cfg.ClientID == "" || cfg.ClientSecretEncrypted == "" ||
		len(cfg.Scopes) == 0 || len(cfg.Scopes) > oidcMaxScopes ||
		len(cfg.AllowedGroups) == 0 || len(cfg.AllowedGroups) > oidcMaxGroups {
		return false
	}
	if err := oidcrp.ValidateIssuer(cfg.Issuer); err != nil {
		return false
	}
	hasOpenID, hasGroups := false, false
	for _, scope := range cfg.Scopes {
		if strings.TrimSpace(scope) == "" || scope != strings.TrimSpace(scope) || containsControl(scope) {
			return false
		}
		if scope == "openid" {
			hasOpenID = true
		}
		if scope == "groups" {
			hasGroups = true
		}
	}
	for _, group := range cfg.AllowedGroups {
		if strings.TrimSpace(group) == "" || group != strings.TrimSpace(group) || containsControl(group) {
			return false
		}
	}
	return hasOpenID && hasGroups
}

func sha256HexString(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func randomURLToken(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func pkceS256Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func oidcFlowCookieName(stateHash string) string {
	if len(stateHash) < 16 {
		return "orva_oidc_" + stateHash
	}
	return "orva_oidc_" + stateHash[:16]
}

func setOIDCFlowCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     oidcrp.CallbackPath,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
}

func sanitizeOIDCRedirect(raw string) string {
	if raw == "" || len(raw) > oidcMaxRedirect || !utf8.ValidString(raw) || containsControl(raw) {
		return "/"
	}
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") ||
		strings.HasPrefix(raw, `/\`) || strings.ContainsRune(raw, '\\') {
		return "/"
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.User != nil ||
		!strings.HasPrefix(parsed.Path, "/") || strings.Contains(parsed.Path, "//") ||
		strings.ContainsRune(parsed.Path, '\\') ||
		containsControl(parsed.Path) {
		return "/"
	}
	for _, segment := range strings.Split(parsed.Path, "/") {
		if segment == "." || segment == ".." {
			return "/"
		}
	}
	return raw
}

func normalizeOIDCPostLoginRedirect(target string) string {
	target = sanitizeOIDCRedirect(target)
	parsed, err := url.Parse(target)
	if err != nil {
		return "/web/"
	}
	path := parsed.EscapedPath()
	if path == "/oauth" || strings.HasPrefix(path, "/oauth/") {
		return "/oauth" + strings.TrimPrefix(target, "/oauth")
	}
	if path == "/web" || strings.HasPrefix(path, "/web/") {
		return "/web" + strings.TrimPrefix(target, "/web")
	}
	return "/web" + target
}

func redirectToLoginError(w http.ResponseWriter, r *http.Request, code, target string, knownRedirect bool) {
	q := url.Values{}
	q.Set("oidc_error", code)
	if knownRedirect && target != "" {
		q.Set("redirect", sanitizeOIDCRedirect(target))
	}
	http.Redirect(w, r, "/web/login?"+q.Encode(), http.StatusFound)
}

func (h *OIDCHandler) clearFlowCookie(w http.ResponseWriter, stateHash string) {
	if stateHash == "" {
		return
	}
	setOIDCFlowCookie(w, oidcFlowCookieName(stateHash), "", -1)
}

func (h *OIDCHandler) Login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	rawRedirect := r.URL.Query().Get("redirect")
	target := sanitizeOIDCRedirect(rawRedirect)
	preserveRedirect := r.URL.Query().Has("redirect")
	if !urlhint.IsHTTPS(r) {
		redirectToLoginError(w, r, "https_required", target, preserveRedirect)
		return
	}
	h.oidcLimiterOnce.Do(func() { h.oidcLimiter = newRateLimiter() })
	if !h.oidcLimiter.Allow("oidc_login", urlhint.ClientIP(r), loginAttemptsPerMin) {
		respond.ErrorWithDetail(w, http.StatusTooManyRequests, respond.ErrorOpts{
			Code:        "RATE_LIMITED",
			Message:     "too many login attempts, slow down",
			RequestID:   r.Header.Get("X-Request-ID"),
			RetryAfterS: 60,
		})
		return
	}
	if _, err := h.DB.DeleteExpiredOIDCAuthRequests(r.Context()); err != nil {
		slog.Warn("oidc login failed", "stage", "cleanup", "reason", "failed")
	}
	fail := func(code string) {
		slog.Warn("oidc login failed", "stage", "start", "reason", code)
		redirectToLoginError(w, r, code, target, preserveRedirect)
	}

	cfg, err := h.DB.GetOIDCProviderConfig()
	if err != nil || !oidcConfigured(cfg) {
		fail("not_configured")
		return
	}
	usableAdmin, err := h.DB.HasUsableLocalPasswordUser(r.Context())
	if err != nil {
		fail("not_configured")
		return
	}
	if !usableAdmin {
		fail("not_configured")
		return
	}
	if h.Secrets == nil {
		fail("failed")
		return
	}
	state, err := randomURLToken(32)
	if err != nil {
		fail("failed")
		return
	}
	nonce, err := randomURLToken(32)
	if err != nil {
		fail("failed")
		return
	}
	verifier, err := randomURLToken(32)
	if err != nil {
		fail("failed")
		return
	}
	binding, err := randomURLToken(32)
	if err != nil {
		fail("failed")
		return
	}
	stateHash := sha256HexString(state)
	browserHash := sha256HexString(binding)
	encryptedVerifier, err := h.Secrets.EncryptValue(verifier)
	if err != nil {
		fail("failed")
		return
	}
	redirectURI := urlhint.BaseURL(r) + oidcrp.CallbackPath
	expiresAt := time.Now().UTC().Add(oidcStateTTLSeconds * time.Second)
	if err := h.DB.InsertOIDCAuthRequest(r.Context(), &database.OIDCAuthRequest{
		StateHash:             stateHash,
		BrowserHash:           browserHash,
		Nonce:                 nonce,
		CodeVerifierEncrypted: encryptedVerifier,
		RedirectTo:            target,
		RedirectURI:           redirectURI,
		ConfigRevision:        cfg.Revision,
		ExpiresAt:             expiresAt,
	}); err != nil {
		fail("failed")
		return
	}
	setOIDCFlowCookie(w, oidcFlowCookieName(stateHash), binding, oidcStateTTLSeconds)

	provider, err := oidcrp.Discover(r.Context(), cfg.Issuer)
	if err != nil {
		_, _ = h.DB.ConsumeOIDCAuthRequest(r.Context(), stateHash, browserHash)
		h.clearFlowCookie(w, stateHash)
		fail("unavailable")
		return
	}
	authURL, err := provider.AuthCodeURL(cfg.ClientID, redirectURI, cfg.Scopes, state, nonce, pkceS256Challenge(verifier))
	if err != nil {
		_, _ = h.DB.ConsumeOIDCAuthRequest(r.Context(), stateHash, browserHash)
		h.clearFlowCookie(w, stateHash)
		fail("unavailable")
		return
	}
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (h *OIDCHandler) Callback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if !urlhint.IsHTTPS(r) {
		redirectToLoginError(w, r, "https_required", "", false)
		return
	}
	q := r.URL.Query()
	state := q.Get("state")
	stateHash := ""
	cookieValue := ""
	if state != "" {
		stateHash = sha256HexString(state)
		h.clearFlowCookie(w, stateHash)
		if c, err := r.Cookie(oidcFlowCookieName(stateHash)); err == nil {
			cookieValue = c.Value
		}
	}
	fail := func(code, target string, known bool) {
		if known {
			target = sanitizeOIDCRedirect(target)
		} else {
			target = ""
		}
		redirectToLoginError(w, r, code, target, known)
	}

	if providerErr := q.Get("error"); providerErr != "" {
		var flow *database.OIDCAuthRequest
		if stateHash != "" && cookieValue != "" {
			if consumed, err := h.DB.ConsumeOIDCAuthRequest(r.Context(), stateHash, sha256HexString(cookieValue)); err == nil {
				flow = consumed
			}
		}
		if flow == nil {
			slog.Warn("oidc callback failed", "stage", "provider", "reason", "state_invalid")
			fail("state_invalid", "", false)
			return
		}
		code := "provider_error"
		if providerErr == "access_denied" {
			code = "denied"
		}
		slog.Warn("oidc callback failed", "stage", "provider", "reason", code)
		fail(code, flow.RedirectTo, true)
		return
	}

	if stateHash == "" || cookieValue == "" {
		slog.Warn("oidc callback failed", "stage", "state", "reason", "state_invalid")
		fail("state_invalid", "", false)
		return
	}
	flow, err := h.DB.ConsumeOIDCAuthRequest(r.Context(), stateHash, sha256HexString(cookieValue))
	if err != nil {
		slog.Warn("oidc callback failed", "stage", "state", "reason", "state_invalid")
		fail("state_invalid", "", false)
		return
	}
	target := flow.RedirectTo
	failKnown := func(code string) {
		slog.Warn("oidc callback failed", "stage", "flow", "reason", code)
		fail(code, target, true)
	}

	cfg, err := h.DB.GetOIDCProviderConfig()
	if err != nil {
		if errors.Is(err, database.ErrInvalidStoredOIDCConfig) {
			failKnown("not_configured")
		} else {
			failKnown("unavailable")
		}
		return
	}
	if flow.ConfigRevision != cfg.Revision {
		failKnown("state_invalid")
		return
	}
	if !oidcConfigured(cfg) {
		failKnown("not_configured")
		return
	}
	if iss := q.Get("iss"); iss != "" && iss != cfg.Issuer {
		failKnown("state_invalid")
		return
	}
	code := q.Get("code")
	if code == "" {
		failKnown("provider_error")
		return
	}
	if h.Secrets == nil {
		failKnown("failed")
		return
	}
	verifier, err := h.Secrets.DecryptValue(flow.CodeVerifierEncrypted)
	if err != nil {
		failKnown("failed")
		return
	}
	provider, err := oidcrp.Discover(r.Context(), cfg.Issuer)
	if err != nil {
		slog.Warn("oidc callback failed", "stage", "discovery", "reason", "unavailable")
		failKnown("unavailable")
		return
	}
	clientSecret, err := h.Secrets.DecryptValue(cfg.ClientSecretEncrypted)
	if err != nil {
		failKnown("failed")
		return
	}
	token, err := provider.ExchangeCode(r.Context(), cfg.ClientID, clientSecret, flow.RedirectURI, code, verifier)
	if err != nil {
		slog.Warn("oidc callback failed", "stage", "token_exchange", "reason", "exchange_failed")
		failKnown("exchange_failed")
		return
	}
	rawIDToken := oidcrp.IDTokenFromToken(token)
	if rawIDToken == "" {
		slog.Warn("oidc callback failed", "stage", "id_token", "reason", "token_invalid")
		failKnown("token_invalid")
		return
	}
	claims, err := provider.VerifyIDToken(r.Context(), rawIDToken, cfg.ClientID, flow.Nonce)
	if err != nil {
		slog.Warn("oidc callback failed", "stage", "id_token", "reason", "token_invalid")
		failKnown("token_invalid")
		return
	}
	if !claims.GroupsValid || !hasAllowedGroup(cfg.AllowedGroups, claims.Groups) {
		slog.Warn("oidc callback failed", "stage", "groups", "reason", "not_allowed")
		failKnown("not_allowed")
		return
	}

	currentCfg, err := h.DB.GetOIDCProviderConfig()
	if err != nil {
		if errors.Is(err, database.ErrInvalidStoredOIDCConfig) {
			failKnown("not_configured")
		} else {
			failKnown("unavailable")
		}
		return
	}
	if currentCfg.Revision != cfg.Revision {
		failKnown("state_invalid")
		return
	}
	if !oidcConfigured(currentCfg) {
		failKnown("not_configured")
		return
	}
	cfg = currentCfg

	user, err := h.DB.GetOrCreateOIDCUser(r.Context(), cfg.Issuer, claims.Subject, claims.Email, claims.PreferredUsername)
	if err != nil {
		if errors.Is(err, database.ErrOIDCNoUsableLocalUser) {
			failKnown("not_configured")
			return
		}
		slog.Warn("oidc callback failed", "stage", "provision", "reason", "failed")
		failKnown("failed")
		return
	}
	oldSession := ""
	if c, err := r.Cookie("session_token"); err == nil {
		oldSession = c.Value
	}
	if _, _, err := h.createFirstSession(w, r, user, oldSession); err != nil {
		slog.Warn("oidc callback failed", "stage", "session", "reason", "failed")
		failKnown("failed")
		return
	}
	http.Redirect(w, r, normalizeOIDCPostLoginRedirect(target), http.StatusFound)
}

func hasAllowedGroup(allowed, groups []string) bool {
	if len(allowed) == 0 {
		return false
	}
	for _, group := range groups {
		for _, want := range allowed {
			if group == want {
				return true
			}
		}
	}
	return false
}

type oidcSettingsResponse struct {
	Enabled         bool     `json:"enabled"`
	DisplayName     string   `json:"display_name"`
	Issuer          string   `json:"issuer"`
	ClientID        string   `json:"client_id"`
	Scopes          []string `json:"scopes"`
	AllowedGroups   []string `json:"allowed_groups"`
	HasClientSecret bool     `json:"has_client_secret"`
	Revision        int64    `json:"revision"`
	CallbackURL     string   `json:"callback_url"`
}

func (h *OIDCHandler) settingsResponse(r *http.Request, cfg *database.OIDCProviderConfig) oidcSettingsResponse {
	if cfg == nil {
		cfg = &database.OIDCProviderConfig{
			DisplayName:   database.DefaultOIDCDisplayName,
			Scopes:        append([]string(nil), database.DefaultOIDCScopes...),
			AllowedGroups: []string{},
		}
	}
	scopes := append([]string(nil), cfg.Scopes...)
	if scopes == nil {
		scopes = []string{}
	}
	groups := append([]string(nil), cfg.AllowedGroups...)
	if groups == nil {
		groups = []string{}
	}
	display := cfg.DisplayName
	if strings.TrimSpace(display) == "" {
		display = database.DefaultOIDCDisplayName
	}
	return oidcSettingsResponse{
		Enabled:         cfg.Enabled,
		DisplayName:     display,
		Issuer:          cfg.Issuer,
		ClientID:        cfg.ClientID,
		Scopes:          scopes,
		AllowedGroups:   groups,
		HasClientSecret: cfg.ClientSecretEncrypted != "",
		Revision:        cfg.Revision,
		CallbackURL:     urlhint.BaseURL(r) + oidcrp.CallbackPath,
	}
}

func requireOIDCSettingsMutation(w http.ResponseWriter, r *http.Request) bool {
	switch authpkg.AuthSourceFromContext(r.Context()) {
	case authpkg.AuthSourceAPIKey:
		return true
	case authpkg.AuthSourceSession:
		if r.Header.Get("Origin") == urlhint.BaseURL(r) {
			return true
		}
		respond.Error(w, http.StatusForbidden, "FORBIDDEN", "same-origin request required", "")
		return false
	default:
		respond.Error(w, http.StatusForbidden, "FORBIDDEN", "authenticated admin request required", "")
		return false
	}
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("unexpected trailing JSON")
	}
	return nil
}

func (h *OIDCHandler) GetSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	cfg, err := h.DB.GetOIDCProviderConfig()
	if err != nil {
		respond.Error(w, http.StatusInternalServerError, "INTERNAL", "failed to load OIDC settings", "")
		return
	}
	respond.JSON(w, http.StatusOK, h.settingsResponse(r, cfg))
}

type oidcSettingsRequest struct {
	Enabled          bool      `json:"enabled"`
	DisplayName      string    `json:"display_name"`
	Issuer           string    `json:"issuer"`
	ClientID         string    `json:"client_id"`
	ClientSecret     string    `json:"client_secret"`
	Scopes           *[]string `json:"scopes"`
	AllowedGroups    *[]string `json:"allowed_groups"`
	ExpectedRevision *int64    `json:"expected_revision"`
}

func (h *OIDCHandler) PutSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !requireOIDCSettingsMutation(w, r) {
		return
	}
	if h.Secrets == nil {
		respond.Error(w, http.StatusInternalServerError, "INTERNAL", "OIDC configuration unavailable", "")
		return
	}
	var req oidcSettingsRequest
	if err := decodeStrictJSON(w, r, oidcSettingsMaxBody, &req); err != nil {
		respond.Error(w, http.StatusBadRequest, "INVALID_JSON", "invalid request body", "")
		return
	}
	if req.ExpectedRevision == nil || *req.ExpectedRevision < 0 {
		respond.Error(w, http.StatusBadRequest, "VALIDATION", "expected_revision is required", "")
		return
	}
	current, err := h.DB.GetOIDCProviderConfig()
	if err != nil {
		respond.Error(w, http.StatusInternalServerError, "INTERNAL", "failed to load OIDC settings", "")
		return
	}
	if current.Revision != *req.ExpectedRevision {
		respond.Error(w, http.StatusConflict, "CONFLICT", "OIDC settings changed; reload and retry", "")
		return
	}

	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = database.DefaultOIDCDisplayName
	}
	if utf8.RuneCountInString(displayName) > oidcMaxDisplayName || containsControl(displayName) {
		respond.Error(w, http.StatusBadRequest, "VALIDATION", "display_name is too long or invalid", "")
		return
	}
	issuer := strings.TrimSpace(req.Issuer)
	if issuer != "" {
		if err := oidcrp.ValidateIssuer(issuer); err != nil {
			respond.Error(w, http.StatusBadRequest, "VALIDATION", "issuer must be an absolute HTTPS URL without query, fragment or userinfo", "")
			return
		}
	}
	clientID := strings.TrimSpace(req.ClientID)
	if len(clientID) > oidcMaxClientID || containsControl(clientID) || !utf8.ValidString(clientID) {
		respond.Error(w, http.StatusBadRequest, "VALIDATION", "client_id is too long or invalid", "")
		return
	}

	var scopes []string
	if req.Scopes == nil {
		scopes = append([]string(nil), database.DefaultOIDCScopes...)
	} else {
		if len(*req.Scopes) == 0 || len(*req.Scopes) > oidcMaxScopes {
			respond.Error(w, http.StatusBadRequest, "VALIDATION", "scopes must contain between 1 and 16 entries", "")
			return
		}
		seen := map[string]bool{}
		for _, rawScope := range *req.Scopes {
			scope := strings.TrimSpace(rawScope)
			if scope == "" || len(scope) > oidcMaxScopeToken || containsControl(scope) ||
				strings.ContainsAny(scope, " \t\r\n") {
				respond.Error(w, http.StatusBadRequest, "VALIDATION", "scopes must contain non-empty tokens", "")
				return
			}
			if seen[scope] {
				continue
			}
			seen[scope] = true
			scopes = append(scopes, scope)
		}
	}
	if len(scopes) > oidcMaxScopes {
		respond.Error(w, http.StatusBadRequest, "VALIDATION", "scopes must contain at most 16 entries", "")
		return
	}
	scopeSet := map[string]bool{}
	for _, scope := range scopes {
		scopeSet[scope] = true
	}
	if !scopeSet["openid"] {
		respond.Error(w, http.StatusBadRequest, "VALIDATION", "scopes must include openid", "")
		return
	}

	var groups []string
	if req.AllowedGroups != nil {
		if len(*req.AllowedGroups) > oidcMaxGroups {
			respond.Error(w, http.StatusBadRequest, "VALIDATION", "allowed_groups must contain at most 32 entries", "")
			return
		}
		seen := map[string]bool{}
		for _, rawGroup := range *req.AllowedGroups {
			group := strings.TrimSpace(rawGroup)
			if group == "" || len(group) > oidcMaxGroupToken || containsControl(group) {
				respond.Error(w, http.StatusBadRequest, "VALIDATION", "allowed_groups must contain non-empty unique strings", "")
				return
			}
			if seen[group] {
				continue
			}
			seen[group] = true
			groups = append(groups, group)
		}
	}
	if groups == nil {
		groups = []string{}
	}
	if len(groups) > 0 && !scopeSet["groups"] {
		respond.Error(w, http.StatusBadRequest, "VALIDATION", "scopes must include groups when allowed_groups is set", "")
		return
	}

	secretEncrypted := current.ClientSecretEncrypted
	if strings.TrimSpace(req.ClientSecret) != "" {
		if len(req.ClientSecret) > oidcMaxSecret {
			respond.Error(w, http.StatusBadRequest, "VALIDATION", "client_secret is too long", "")
			return
		}
		encrypted, err := h.Secrets.EncryptValue(req.ClientSecret)
		if err != nil {
			respond.Error(w, http.StatusInternalServerError, "INTERNAL", "failed to protect client secret", "")
			return
		}
		secretEncrypted = encrypted
	}
	if secretEncrypted == "" {
		respond.Error(w, http.StatusBadRequest, "VALIDATION", "client_secret is required", "")
		return
	}
	if req.Enabled {
		if issuer == "" || clientID == "" {
			respond.Error(w, http.StatusBadRequest, "VALIDATION", "issuer and client_id are required when enabling OIDC", "")
			return
		}
		if len(groups) == 0 {
			respond.Error(w, http.StatusBadRequest, "VALIDATION", "allowed_groups is required when enabling OIDC", "")
			return
		}
		usableAdmin, err := h.DB.HasUsableLocalPasswordUser(r.Context())
		if err != nil {
			respond.Error(w, http.StatusInternalServerError, "INTERNAL", "failed to check local administrators", "")
			return
		}
		if !usableAdmin {
			respond.Error(w, http.StatusBadRequest, "VALIDATION", "enabling OIDC requires at least one local password administrator", "")
			return
		}
		if _, err := oidcrp.Discover(r.Context(), issuer); err != nil {
			slog.Warn("oidc settings save failed", "stage", "discovery", "reason", "OIDC_DISCOVERY_FAILED")
			respond.Error(w, http.StatusBadGateway, "OIDC_DISCOVERY_FAILED", "OIDC discovery failed", "")
			return
		}
	}

	next := &database.OIDCProviderConfig{
		Enabled:               req.Enabled,
		DisplayName:           displayName,
		Issuer:                issuer,
		ClientID:              clientID,
		ClientSecretEncrypted: secretEncrypted,
		Scopes:                scopes,
		AllowedGroups:         groups,
	}
	revoked, newRevision, err := h.DB.SaveOIDCProviderConfig(r.Context(), *req.ExpectedRevision, next)
	if err != nil {
		if errors.Is(err, database.ErrOIDCConfigConflict) || errors.Is(err, sql.ErrNoRows) {
			respond.Error(w, http.StatusConflict, "CONFLICT", "OIDC settings changed; reload and retry", "")
			return
		}
		slog.Warn("oidc settings save failed", "stage", "commit", "reason", "failed")
		respond.Error(w, http.StatusInternalServerError, "INTERNAL", "failed to save OIDC settings", "")
		return
	}
	for _, token := range revoked {
		h.forgetSession(token)
	}
	next.Revision = newRevision
	respond.JSON(w, http.StatusOK, h.settingsResponse(r, next))
}

func (h *OIDCHandler) TestDiscovery(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !requireOIDCSettingsMutation(w, r) {
		return
	}
	var req struct {
		Issuer string `json:"issuer"`
	}
	if err := decodeStrictJSON(w, r, 16<<10, &req); err != nil {
		respond.Error(w, http.StatusBadRequest, "INVALID_JSON", "invalid request body", "")
		return
	}
	issuer := strings.TrimSpace(req.Issuer)
	if issuer == "" {
		cfg, err := h.DB.GetOIDCProviderConfig()
		if err != nil {
			respond.Error(w, http.StatusBadRequest, "VALIDATION", "issuer is required", "")
			return
		}
		issuer = strings.TrimSpace(cfg.Issuer)
	}
	if issuer == "" {
		respond.Error(w, http.StatusBadRequest, "VALIDATION", "issuer is required", "")
		return
	}
	if err := oidcrp.ValidateIssuer(issuer); err != nil {
		respond.Error(w, http.StatusBadRequest, "VALIDATION", "issuer must be an absolute HTTPS URL without query, fragment or userinfo", "")
		return
	}
	provider, err := oidcrp.Discover(r.Context(), issuer)
	if err != nil {
		slog.Warn("oidc discovery test failed", "reason", "OIDC_DISCOVERY_FAILED")
		respond.Error(w, http.StatusBadGateway, "OIDC_DISCOVERY_FAILED", "OIDC discovery failed", "")
		return
	}
	respond.JSON(w, http.StatusOK, provider.Metadata())
}
