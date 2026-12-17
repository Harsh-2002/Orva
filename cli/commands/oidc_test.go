package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type oidcTestServer struct {
	mu sync.Mutex

	enabled         bool
	displayName     string
	issuer          string
	clientID        string
	scopes          []string
	allowedGroups   []string
	hasClientSecret bool
	revision        int64
	callbackURL     string

	putStatus        int
	putError         string
	testStatus       int
	testErrorCode    string
	testErrorMessage string

	calls       []string
	lastPut     map[string]any
	lastPutRaw  string
	lastTest    map[string]any
	lastTestRaw string
	srv         *httptest.Server
}

func newOIDCTestServer(t *testing.T) *oidcTestServer {
	t.Helper()
	t.Setenv("NO_PROXY", "127.0.0.1")
	t.Setenv("ORVA_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	f := &oidcTestServer{
		enabled:         false,
		displayName:     "Single sign-on",
		issuer:          "https://auth.example.com",
		clientID:        "orva",
		scopes:          []string{"openid", "profile", "email", "groups"},
		allowedGroups:   []string{"infrastructure-admins"},
		hasClientSecret: true,
		revision:        4,
		callbackURL:     "https://orva.example.com/api/v1/auth/oidc/callback",
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Orva-API-Key") != "orva_oidc_admin" {
			writeOIDCError(w, http.StatusUnauthorized, "UNAUTHORIZED", "bad api key")
			return
		}
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		var putBody map[string]any
		var testBody map[string]any
		switch r.URL.Path {
		case "/api/v1/settings/oidc":
			if r.Method == "PUT" {
				_ = json.Unmarshal(body, &putBody)
				f.lastPut = putBody
				f.lastPutRaw = string(body)
			}
		case "/api/v1/settings/oidc/test":
			if r.Method == "POST" {
				_ = json.Unmarshal(body, &testBody)
				f.lastTest = testBody
				f.lastTestRaw = string(body)
			}
		}
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/settings/oidc":
			f.mu.Lock()
			reply := map[string]any{
				"enabled":           f.enabled,
				"display_name":      f.displayName,
				"issuer":            f.issuer,
				"client_id":         f.clientID,
				"scopes":            nonNilStrings(f.scopes),
				"allowed_groups":    nonNilStrings(f.allowedGroups),
				"has_client_secret": f.hasClientSecret,
				"revision":          f.revision,
				"callback_url":      f.callbackURL,
			}
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(reply)
		case r.Method == "PUT" && r.URL.Path == "/api/v1/settings/oidc":
			f.mu.Lock()
			status, errJSON := f.putStatus, f.putError
			f.mu.Unlock()
			if status != 0 {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, errJSON)
				return
			}
			str := func(key string) string { v, _ := putBody[key].(string); return v }
			ary := func(key string) []string {
				var out []string
				if list, ok := putBody[key].([]any); ok {
					for _, item := range list {
						if s, ok := item.(string); ok {
							out = append(out, s)
						}
					}
				}
				return out
			}
			f.mu.Lock()
			f.enabled, _ = putBody["enabled"].(bool)
			f.displayName = str("display_name")
			f.issuer = str("issuer")
			f.clientID = str("client_id")
			f.scopes = ary("scopes")
			f.allowedGroups = ary("allowed_groups")
			if _, ok := putBody["client_secret"]; ok {
				f.hasClientSecret = true
			}
			if rev, ok := putBody["expected_revision"].(float64); ok {
				f.revision = int64(rev) + 1
			}
			reply := map[string]any{
				"enabled":           f.enabled,
				"display_name":      f.displayName,
				"issuer":            f.issuer,
				"client_id":         f.clientID,
				"scopes":            nonNilStrings(f.scopes),
				"allowed_groups":    nonNilStrings(f.allowedGroups),
				"has_client_secret": f.hasClientSecret,
				"revision":          f.revision,
				"callback_url":      f.callbackURL,
			}
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(reply)
		case r.Method == "POST" && r.URL.Path == "/api/v1/settings/oidc/test":
			f.mu.Lock()
			status, code, msg := f.testStatus, f.testErrorCode, f.testErrorMessage
			f.mu.Unlock()
			if status != 0 {
				writeOIDCError(w, status, code, msg)
				return
			}
			_, _ = io.WriteString(w, oidcDiscoveryJSON)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"code":"NOT_FOUND","message":"not found"}}`)
		}
	}))
	t.Cleanup(f.srv.Close)
	t.Setenv("ORVA_ENDPOINT", f.srv.URL)
	t.Setenv("ORVA_API_KEY", "orva_oidc_admin")
	return f
}

func (f *oidcTestServer) set(fn func(*oidcTestServer)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *oidcTestServer) callsSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *oidcTestServer) putSnapshot() (map[string]any, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lastPut == nil {
		return nil, f.lastPutRaw
	}
	out := make(map[string]any, len(f.lastPut))
	for k, v := range f.lastPut {
		out[k] = v
	}
	return out, f.lastPutRaw
}

func (f *oidcTestServer) testSnapshot() (map[string]any, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lastTest == nil {
		return nil, f.lastTestRaw
	}
	out := make(map[string]any, len(f.lastTest))
	for k, v := range f.lastTest {
		out[k] = v
	}
	return out, f.lastTestRaw
}

const oidcDiscoveryJSON = `{"issuer":"https://auth.example.com","authorization_endpoint":"https://auth.example.com/authorize","token_endpoint":"https://auth.example.com/api/oidc/token","jwks_uri":"https://auth.example.com/api/oidc/jwks","end_session_endpoint":"https://auth.example.com/logout","scopes_supported":["openid","profile","email","groups"]}`

func writeOIDCError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{"code": code, "message": msg},
	})
}

func resetOIDCFlags() func() {
	resetCmd := func(c *cobra.Command) {
		c.Flags().VisitAll(func(f *pflag.Flag) {
			_ = f.Value.Set(f.DefValue)
			f.Changed = false
		})
	}
	reset := func() {
		resetCmd(oidcSetCmd)
		resetCmd(oidcTestCmd)
	}
	reset()
	return reset
}

// runOIDC executes the real root command and captures both OS-level streams
// (the output framework writes directly to os.Stdout / os.Stderr).
func runOIDC(t *testing.T, stdin string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	reset := resetOIDCFlags()
	t.Cleanup(reset)

	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	realOut, realErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	outCh := make(chan string, 1)
	errCh := make(chan string, 1)
	go func() { b, _ := io.ReadAll(outR); outCh <- string(b) }()
	go func() { b, _ := io.ReadAll(errR); errCh <- string(b) }()

	root := NewRoot()
	root.SetIn(strings.NewReader(stdin))
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SetArgs(args)
	execErr := root.Execute()

	os.Stdout, os.Stderr = realOut, realErr
	_ = outW.Close()
	_ = errW.Close()
	stdout = <-outCh
	stderr = <-errCh
	_ = outR.Close()
	_ = errR.Close()
	return stdout, stderr, execErr
}

func TestOIDCGetTableAndJSON(t *testing.T) {
	f := newOIDCTestServer(t)
	f.set(func(f *oidcTestServer) {
		f.enabled = true
		f.displayName = "Pocket ID"
		f.issuer = "https://auth.l3b.cc.cd"
		f.clientID = "orva"
		f.allowedGroups = []string{"infrastructure-admins"}
		f.hasClientSecret = true
		f.revision = 7
		f.callbackURL = "https://orva.l3b.cc.cd/api/v1/auth/oidc/callback"
	})

	stdout, stderr, err := runOIDC(t, "", "oidc", "get")
	if err != nil {
		t.Fatalf("oidc get failed: %v (stderr %q)", err, stderr)
	}
	for _, want := range []string{
		"enabled", "true", "Pocket ID", "https://auth.l3b.cc.cd", "orva",
		"has_client_secret", "infrastructure-admins",
		"https://orva.l3b.cc.cd/api/v1/auth/oidc/callback", "7",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("table output missing %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "client_secret\"") || strings.Contains(stdout, "stored-secret") {
		t.Fatalf("table output leaked secret material:\n%s", stdout)
	}

	jsonOut, stderr, err := runOIDC(t, "", "oidc", "get", "-o", "json")
	if err != nil {
		t.Fatalf("oidc get -o json failed: %v (stderr %q)", err, stderr)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(jsonOut), &parsed); err != nil {
		t.Fatalf("json output invalid: %v\n%s", err, jsonOut)
	}
	if parsed["callback_url"] != "https://orva.l3b.cc.cd/api/v1/auth/oidc/callback" || parsed["has_client_secret"] != true {
		t.Fatalf("json output missing callback_url/has_client_secret: %s", jsonOut)
	}
	if _, ok := parsed["client_secret"]; ok {
		t.Fatalf("json output contains client_secret: %s", jsonOut)
	}
	if parsed["revision"] != float64(7) || parsed["display_name"] != "Pocket ID" {
		t.Fatalf("json output values wrong: %s", jsonOut)
	}
	if calls := f.callsSnapshot(); len(calls) != 2 {
		t.Fatalf("expected two GET calls, got %v", calls)
	}
}

func TestOIDCSetPartialMergePreservesSecret(t *testing.T) {
	f := newOIDCTestServer(t)
	f.set(func(f *oidcTestServer) {
		f.enabled = false
		f.revision = 4
	})

	stdout, stderr, err := runOIDC(t, "", "oidc", "set", "--display-name", "Pocket ID", "--allowed-groups", "admins, operators")
	if err != nil {
		t.Fatalf("oidc set failed: %v (stderr %q)", err, stderr)
	}
	lastPut, lastPutRaw := f.putSnapshot()
	if lastPut == nil {
		t.Fatal("PUT was not sent")
	}
	if _, hasSecret := lastPut["client_secret"]; hasSecret {
		t.Fatalf("client_secret sent when flag omitted: %s", lastPutRaw)
	}
	if lastPut["enabled"] != false || lastPut["display_name"] != "Pocket ID" ||
		lastPut["issuer"] != "https://auth.example.com" || lastPut["client_id"] != "orva" {
		t.Fatalf("merged settings wrong: %s", lastPutRaw)
	}
	if got, _ := lastPut["expected_revision"].(float64); got != 4 {
		t.Fatalf("expected_revision = %v, want 4 (%s)", lastPut["expected_revision"], lastPutRaw)
	}
	groups, ok := lastPut["allowed_groups"].([]any)
	if !ok || len(groups) != 2 || groups[0] != "admins" || groups[1] != "operators" {
		t.Fatalf("allowed_groups wrong: %s", lastPutRaw)
	}
	scopes, ok := lastPut["scopes"].([]any)
	if !ok || len(scopes) != 4 || scopes[0] != "openid" || scopes[3] != "groups" {
		t.Fatalf("scopes should be preserved: %s", lastPutRaw)
	}
	if !strings.Contains(stdout, "Pocket ID") || !strings.Contains(stdout, "https://orva.example.com/api/v1/auth/oidc/callback") ||
		!strings.Contains(stdout, "has_client_secret") || !strings.Contains(stdout, "true") {
		t.Fatalf("set output missing settings: %s", stdout)
	}
	if strings.Contains(stdout+stderr, "client_secret\"") {
		t.Fatalf("output leaked client_secret field: %s%s", stdout, stderr)
	}
}

func TestOIDCSetEnabledFalseScopesAndClearGroups(t *testing.T) {
	f := newOIDCTestServer(t)
	f.set(func(f *oidcTestServer) {
		f.enabled = true
		f.revision = 2
	})

	_, stderr, err := runOIDC(t, "", "oidc", "set", "--enabled=false", "--scopes", "openid, profile email\tgroups", "--allowed-groups", "")
	if err != nil {
		t.Fatalf("oidc set failed: %v (stderr %q)", err, stderr)
	}
	lastPut, lastPutRaw := f.putSnapshot()
	if lastPut["enabled"] != false {
		t.Fatalf("--enabled=false did not change enabled: %s", lastPutRaw)
	}
	scopes, ok := lastPut["scopes"].([]any)
	wantScopes := []string{"openid", "profile", "email", "groups"}
	if !ok || len(scopes) != len(wantScopes) {
		t.Fatalf("scopes wrong: %s", lastPutRaw)
	}
	for i, want := range wantScopes {
		if scopes[i] != want {
			t.Fatalf("scope[%d] = %v, want %q (%s)", i, scopes[i], want, lastPutRaw)
		}
	}
	groups, ok := lastPut["allowed_groups"].([]any)
	if !ok || len(groups) != 0 {
		t.Fatalf("empty --allowed-groups should clear to []: %s", lastPutRaw)
	}

	// --enabled turns it back on; current revision 3 is sent.
	_, stderr, err = runOIDC(t, "", "oidc", "set", "--enabled")
	if err != nil {
		t.Fatalf("oidc set --enabled failed: %v (stderr %q)", err, stderr)
	}
	lastPut, lastPutRaw = f.putSnapshot()
	if lastPut["enabled"] != true {
		t.Fatalf("--enabled did not set enabled: %s", lastPutRaw)
	}
	if rev, _ := lastPut["expected_revision"].(float64); rev != 3 {
		t.Fatalf("expected_revision after update = %v, want 3 (%s)", lastPut["expected_revision"], lastPutRaw)
	}
}

func TestOIDCSetSecretInputsNeverPrinted(t *testing.T) {
	const secret = "top-secret-client-value-123"
	secretFile := filepath.Join(t.TempDir(), "client-secret.txt")
	if err := os.WriteFile(secretFile, []byte(secret+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		args  []string
		stdin string
	}{
		{"dash stdin", []string{"oidc", "set", "--client-secret", "-"}, secret + "\n"},
		{"at-dash stdin", []string{"oidc", "set", "--client-secret", "@-"}, secret + "\r\n"},
		{"at-file", []string{"oidc", "set", "--client-secret", "@" + secretFile}, ""},
		{"json output", []string{"oidc", "set", "--client-secret", "-", "-o", "json"}, secret + "\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOIDCTestServer(t)
			f.set(func(f *oidcTestServer) { f.revision = 10 })
			stdout, stderr, err := runOIDC(t, tc.stdin, tc.args...)
			if err != nil {
				t.Fatalf("set failed: %v", err)
			}
			lastPut, lastPutRaw := f.putSnapshot()
			if lastPut["client_secret"] != secret {
				t.Fatalf("client_secret not sent correctly (raw length %d)", len(lastPutRaw))
			}
			if got, _ := lastPut["expected_revision"].(float64); got != 10 {
				t.Fatalf("expected_revision = %v, want 10", lastPut["expected_revision"])
			}
			combined := stdout + stderr
			if strings.Contains(combined, secret) || strings.Contains(combined, strings.TrimSpace(secret)) {
				t.Fatal("client secret appeared in output")
			}
			if len(tc.args) > 0 && tc.args[len(tc.args)-1] == "json" {
				var parsed map[string]any
				if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
					t.Fatalf("json set output invalid: %v\n%s", err, stdout)
				}
				if parsed["has_client_secret"] != true || parsed["revision"] != float64(11) {
					t.Fatalf("json set output wrong: %s", stdout)
				}
				if _, ok := parsed["client_secret"]; ok {
					t.Fatalf("json set output contained client_secret: %s", stdout)
				}
			}
		})
	}
}

func TestOIDCSetRequiresFlag(t *testing.T) {
	f := newOIDCTestServer(t)
	stdout, stderr, err := runOIDC(t, "", "oidc", "set")
	if err == nil || !strings.Contains(err.Error(), "nothing to set") {
		t.Fatalf("expected nothing-to-set error, got %v", err)
	}
	if calls := f.callsSnapshot(); len(calls) != 0 {
		t.Fatalf("no-flags set reached the server: %v", calls)
	}
	if strings.TrimSpace(stdout+stderr) != "" {
		t.Fatalf("unexpected output: %q", stdout+stderr)
	}
}

func TestOIDCSetConflictAndValidationErrors(t *testing.T) {
	t.Run("conflict", func(t *testing.T) {
		f := newOIDCTestServer(t)
		f.set(func(f *oidcTestServer) {
			f.putStatus = http.StatusConflict
			f.putError = `{"error":{"code":"CONFLICT","message":"settings changed; refresh and retry"}}`
		})
		const secret = "conflict-secret-value"
		stdout, stderr, err := runOIDC(t, "", "oidc", "set", "--issuer", "https://new.example.com", "--client-secret", secret)
		if err == nil || !strings.Contains(err.Error(), "409") || !strings.Contains(err.Error(), "CONFLICT") ||
			!strings.Contains(err.Error(), "refresh and retry") {
			t.Fatalf("conflict error unclear: %v", err)
		}
		if strings.Contains(stdout+stderr+err.Error(), secret) {
			t.Fatal("secret leaked into conflict output/error")
		}
		puts := 0
		calls := f.callsSnapshot()
		for _, c := range calls {
			if c == "PUT /api/v1/settings/oidc" {
				puts++
			}
		}
		if puts != 1 {
			t.Fatalf("conflict was retried: %v", calls)
		}
	})
	t.Run("validation", func(t *testing.T) {
		f := newOIDCTestServer(t)
		f.set(func(f *oidcTestServer) {
			f.putStatus = http.StatusBadRequest
			f.putError = `{"error":{"code":"VALIDATION","message":"allowed_groups is required when enabled"}}`
		})
		_, _, err := runOIDC(t, "", "oidc", "set", "--enabled")
		if err == nil || !strings.Contains(err.Error(), "400") || !strings.Contains(err.Error(), "VALIDATION") ||
			!strings.Contains(err.Error(), "allowed_groups is required when enabled") {
			t.Fatalf("validation error unclear: %v", err)
		}
	})
}

func TestOIDCRejectsExplicitEmptyInputs(t *testing.T) {
	f := newOIDCTestServer(t)
	cases := []struct {
		name  string
		stdin string
		args  []string
		want  string
	}{
		{"empty stdin secret", "", []string{"oidc", "set", "--client-secret", "-"}, "input is empty"},
		{"whitespace inline secret", "", []string{"oidc", "set", "--client-secret", "   "}, "input is empty"},
		{"empty test issuer", "", []string{"oidc", "test", "--issuer", "   "}, "non-empty URL"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := runOIDC(t, tc.stdin, tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
	if calls := f.callsSnapshot(); len(calls) != 0 {
		t.Fatalf("explicit empty inputs reached the server: %v", calls)
	}
}

func TestOIDCTestDiscoveryAndErrors(t *testing.T) {
	f := newOIDCTestServer(t)
	stdout, stderr, err := runOIDC(t, "", "oidc", "test", "--issuer", "https://candidate.example.com")
	if err != nil {
		t.Fatalf("oidc test failed: %v (stderr %q)", err, stderr)
	}
	lastTest, lastTestRaw := f.testSnapshot()
	if lastTest["issuer"] != "https://candidate.example.com" {
		t.Fatalf("test body issuer wrong: %s", lastTestRaw)
	}
	for _, want := range []string{
		"https://auth.example.com/authorize", "https://auth.example.com/api/oidc/token",
		"https://auth.example.com/api/oidc/jwks", "https://auth.example.com/logout",
		"openid, profile, email, groups",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("discovery table missing %q:\n%s", want, stdout)
		}
	}

	jsonOut, stderr, err := runOIDC(t, "", "oidc", "test", "-o", "json")
	if err != nil {
		t.Fatalf("oidc test -o json failed: %v (stderr %q)", err, stderr)
	}
	lastTest, lastTestRaw = f.testSnapshot()
	if _, hasIssuer := lastTest["issuer"]; hasIssuer {
		t.Fatalf("test without --issuer should omit issuer: %s", lastTestRaw)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(jsonOut), &parsed); err != nil {
		t.Fatalf("discovery json invalid: %v\n%s", err, jsonOut)
	}
	if parsed["issuer"] != "https://auth.example.com" || parsed["jwks_uri"] != "https://auth.example.com/api/oidc/jwks" {
		t.Fatalf("discovery json wrong: %s", jsonOut)
	}

	// Discovery failure returns a clear server error.
	f.set(func(f *oidcTestServer) {
		f.testStatus = http.StatusBadGateway
		f.testErrorCode = "OIDC_DISCOVERY_FAILED"
		f.testErrorMessage = "issuer mismatch"
	})
	_, _, err = runOIDC(t, "", "oidc", "test", "--issuer", "https://bad.example.com")
	if err == nil || !strings.Contains(err.Error(), "OIDC_DISCOVERY_FAILED") || !strings.Contains(err.Error(), "issuer mismatch") {
		t.Fatalf("discovery error unclear: %v", err)
	}
}
