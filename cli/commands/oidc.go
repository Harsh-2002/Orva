package commands

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
)

// oidcCmd exposes the external OIDC sign-in provider settings to the terminal.
// It hits the same /api/v1/settings/oidc endpoints the dashboard uses. The
// client secret is write-only: the API never returns it and the CLI never
// prints it.
var oidcCmd = &cobra.Command{
	Use:   "oidc",
	Short: "Manage external OIDC sign-in settings",
	Long: `Configure external OpenID Connect sign-in (relying party) for the dashboard.

Local username/password sign-in remains available as a break-glass path. The
provider configuration is stored server-side and applied without a restart.
Enabling OIDC requires a local password administrator to already exist and a
non-empty allowed-groups list; every valid Orva browser session is full admin,
so restrict access at the identity provider and in allowed groups.`,
	Example: `  # Show the current OIDC settings
  orva oidc get

  # Point Orva at an identity provider and enable sign-in
  orva oidc set --enabled --display-name "Pocket ID" \
    --issuer https://auth.example.com --client-id orva \
    --client-secret @client-secret.txt \
    --scopes "openid,profile,email,groups" \
    --allowed-groups infrastructure-admins

  # Keep the stored secret while changing only allowed groups
  orva oidc set --allowed-groups infrastructure-admins,operators

  # Verify discovery before saving
  orva oidc test --issuer https://auth.example.com`,
}

var oidcGetCmd = &cobra.Command{
	Use:   "get",
	Short: "Show the OIDC provider settings",
	Long: `Show the current OIDC settings: enabled state, display name, issuer, client
ID, scopes, allowed groups, callback URL, whether a client secret is stored,
and the configuration revision.

The client secret is write-only and is never returned or printed.`,
	Example: `  orva oidc get
  orva oidc get -o json`,
	Args: cobra.NoArgs,
	RunE: runOIDCGet,
}

var oidcSetCmd = &cobra.Command{
	Use:   "set",
	Short: "Update OIDC provider settings",
	Long: `Update OIDC provider settings. Only the flags you pass are changed; every
other field keeps its current server-side value. At least one flag is required.

The command reads the current settings first, merges the changed flags, and
saves the complete configuration with its expected revision. If another change
landed in the meantime the save is refused with a conflict error rather than
overwriting it.

--client-secret accepts inline text, - or @- for stdin, or @file for a file.
Omit it to preserve the stored secret. The secret is never printed.

--scopes accepts comma- and/or space-separated scope names. --allowed-groups
accepts comma-separated group names; pass an empty value to clear the list
(but a non-empty list is required when enabling OIDC).`,
	Example: `  orva oidc set --enabled
  orva oidc set --enabled=false
  orva oidc set --display-name "Single sign-on"
  orva oidc set --issuer https://auth.example.com --client-id orva
  orva oidc set --client-secret @secret.txt
  printf %s "$SECRET" | orva oidc set --client-secret -
  orva oidc set --scopes "openid profile email groups"
  orva oidc set --allowed-groups admins,operators
  orva oidc set --allowed-groups ""`,
	Args: cobra.NoArgs,
	RunE: runOIDCSet,
}

var oidcTestCmd = &cobra.Command{
	Use:   "test",
	Short: "Test OIDC provider discovery",
	Long: `Fetch and validate the provider's OIDC discovery document without saving
anything or requiring the client secret. Pass --issuer to test a candidate
issuer URL before saving it; without it the server tests the stored issuer.

Reports the discovered issuer, authorization/token/JWKS (and optional
end-session) endpoints, and supported scopes.`,
	Example: `  orva oidc test
  orva oidc test --issuer https://auth.example.com
  orva oidc test --issuer https://auth.example.com -o json`,
	Args: cobra.NoArgs,
	RunE: runOIDCTest,
}

func init() {
	oidcSetCmd.Flags().Bool("enabled", false, "enable or disable OIDC sign-in (use --enabled=false to disable)")
	oidcSetCmd.Flags().String("display-name", "", "name shown on the login page")
	oidcSetCmd.Flags().String("issuer", "", "OIDC issuer URL")
	oidcSetCmd.Flags().String("client-id", "", "OIDC client ID")
	oidcSetCmd.Flags().String("client-secret", "", "OIDC client secret (inline, - / @- for stdin, or @file); omit to keep the stored secret")
	oidcSetCmd.Flags().String("scopes", "", "comma- or space-separated scopes (replaces the list)")
	oidcSetCmd.Flags().String("allowed-groups", "", "comma-separated allowed groups (empty clears the list)")

	oidcTestCmd.Flags().String("issuer", "", "issuer URL to test (defaults to the stored issuer)")

	oidcCmd.AddCommand(oidcGetCmd, oidcSetCmd, oidcTestCmd)
}

// oidcSettingsResponse mirrors GET/PUT /api/v1/settings/oidc. It deliberately
// has no client_secret field: the API never returns the secret.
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

// oidcSettingsRequest is the complete PUT body. ClientSecret is omitted when
// not supplied so the server preserves the stored secret.
type oidcSettingsRequest struct {
	Enabled          bool     `json:"enabled"`
	DisplayName      string   `json:"display_name"`
	Issuer           string   `json:"issuer"`
	ClientID         string   `json:"client_id"`
	ClientSecret     string   `json:"client_secret,omitempty"`
	Scopes           []string `json:"scopes"`
	AllowedGroups    []string `json:"allowed_groups"`
	ExpectedRevision int64    `json:"expected_revision"`
}

type oidcDiscoveryResult struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	JWKSURI               string   `json:"jwks_uri"`
	EndSessionEndpoint    string   `json:"end_session_endpoint"`
	ScopesSupported       []string `json:"scopes_supported"`
}

func runOIDCGet(cmd *cobra.Command, _ []string) error {
	client, err := getClient(cmd)
	if err != nil {
		return err
	}

	resp, err := client.Get("/api/v1/settings/oidc")
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	if err := checkResponse(resp); err != nil {
		return err
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if outputJSON(cmd) {
		return emitRaw(raw)
	}

	var cfg oidcSettingsResponse
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	printOIDCSettings(cfg)
	return nil
}

func runOIDCSet(cmd *cobra.Command, _ []string) error {
	changed := func(name string) bool { return cmd.Flags().Changed(name) }
	if !changed("enabled") && !changed("display-name") && !changed("issuer") &&
		!changed("client-id") && !changed("client-secret") &&
		!changed("scopes") && !changed("allowed-groups") {
		return fmt.Errorf("nothing to set — pass at least one of --enabled, --display-name, --issuer, --client-id, --client-secret, --scopes, --allowed-groups")
	}
	var requestedSecret string
	if changed("client-secret") {
		raw, _ := cmd.Flags().GetString("client-secret")
		secret, err := readOIDCSecret(cmd, raw)
		if err != nil {
			return fmt.Errorf("read --client-secret: %w", err)
		}
		if strings.TrimSpace(secret) == "" {
			return fmt.Errorf("--client-secret input is empty; omit the flag to keep the stored secret")
		}
		requestedSecret = secret
	}

	client, err := getClient(cmd)
	if err != nil {
		return err
	}

	// Read the current settings so the PUT carries the complete configuration
	// and the revision it is based on (optimistic concurrency).
	getResp, err := client.Get("/api/v1/settings/oidc")
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	if err := checkResponse(getResp); err != nil {
		return err
	}
	var current oidcSettingsResponse
	if err := decodeJSON(getResp, &current); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}

	body := oidcSettingsRequest{
		Enabled:          current.Enabled,
		DisplayName:      current.DisplayName,
		Issuer:           current.Issuer,
		ClientID:         current.ClientID,
		Scopes:           nonNilStrings(current.Scopes),
		AllowedGroups:    nonNilStrings(current.AllowedGroups),
		ExpectedRevision: current.Revision,
	}

	if changed("enabled") {
		v, _ := cmd.Flags().GetBool("enabled")
		body.Enabled = v
	}
	if changed("display-name") {
		v, _ := cmd.Flags().GetString("display-name")
		body.DisplayName = v
	}
	if changed("issuer") {
		v, _ := cmd.Flags().GetString("issuer")
		body.Issuer = v
	}
	if changed("client-id") {
		v, _ := cmd.Flags().GetString("client-id")
		body.ClientID = v
	}
	if changed("client-secret") {
		body.ClientSecret = requestedSecret
	}
	if changed("scopes") {
		raw, _ := cmd.Flags().GetString("scopes")
		body.Scopes = splitScopes(raw)
	}
	if changed("allowed-groups") {
		raw, _ := cmd.Flags().GetString("allowed-groups")
		body.AllowedGroups = splitCommaList(raw)
	}

	resp, err := client.Put("/api/v1/settings/oidc", body)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	if err := checkResponse(resp); err != nil {
		return err
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if outputJSON(cmd) {
		return emitRaw(raw)
	}

	var updated oidcSettingsResponse
	if err := json.Unmarshal(raw, &updated); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	okf(cmd, "OIDC settings updated")
	printOIDCSettings(updated)
	return nil
}

func runOIDCTest(cmd *cobra.Command, _ []string) error {
	client, err := getClient(cmd)
	if err != nil {
		return err
	}

	body := map[string]any{}
	if cmd.Flags().Changed("issuer") {
		issuer, _ := cmd.Flags().GetString("issuer")
		if strings.TrimSpace(issuer) == "" {
			return fmt.Errorf("--issuer requires a non-empty URL")
		}
		body["issuer"] = issuer
	}

	resp, err := client.Post("/api/v1/settings/oidc/test", body)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	if err := checkResponse(resp); err != nil {
		return err
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if outputJSON(cmd) {
		return emitRaw(raw)
	}

	var result oidcDiscoveryResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	printOIDCDiscovery(result)
	return nil
}

// readOIDCSecret resolves --client-secret input: inline text, "-" / "@-" for
// stdin, or "@file" for a file. Trailing line endings from files/editors are
// trimmed. Errors intentionally never echo the value.
func readOIDCSecret(cmd *cobra.Command, v string) (string, error) {
	var b []byte
	var err error
	switch {
	case v == "-" || v == "@-":
		b, err = io.ReadAll(cmd.InOrStdin())
	case strings.HasPrefix(v, "@"):
		b, err = readBodyArg(v)
	default:
		return v, nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(b), "\r\n"), nil
}

// splitScopes parses a comma- and/or whitespace-separated scope list.
func splitScopes(raw string) []string {
	return splitFields(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
}

// splitCommaList parses a comma-separated list, trimming whitespace around
// entries and dropping blanks.
func splitCommaList(raw string) []string {
	return splitFields(raw, func(r rune) bool { return r == ',' })
}

func splitFields(raw string, isSep func(rune) bool) []string {
	out := []string{}
	for _, part := range strings.FieldsFunc(raw, isSep) {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return append([]string{}, v...)
}

func printOIDCSettings(cfg oidcSettingsResponse) {
	t := newTable("FIELD", "VALUE")
	t.row("enabled", cfg.Enabled)
	t.row("display_name", dash(cfg.DisplayName))
	t.row("issuer", dash(cfg.Issuer))
	t.row("client_id", dash(cfg.ClientID))
	t.row("has_client_secret", cfg.HasClientSecret)
	t.row("scopes", dash(strings.Join(cfg.Scopes, ", ")))
	t.row("allowed_groups", dash(strings.Join(cfg.AllowedGroups, ", ")))
	t.row("callback_url", dash(cfg.CallbackURL))
	t.row("revision", cfg.Revision)
	t.flush()
}

func printOIDCDiscovery(result oidcDiscoveryResult) {
	t := newTable("FIELD", "VALUE")
	t.row("issuer", dash(result.Issuer))
	t.row("authorization_endpoint", dash(result.AuthorizationEndpoint))
	t.row("token_endpoint", dash(result.TokenEndpoint))
	t.row("jwks_uri", dash(result.JWKSURI))
	t.row("end_session_endpoint", dash(result.EndSessionEndpoint))
	t.row("scopes_supported", dash(strings.Join(result.ScopesSupported, ", ")))
	t.flush()
}
