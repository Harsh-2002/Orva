package auth

import "context"

const (
	AuthSourceSession = "session"
	AuthSourceAPIKey  = "api_key"
)

type authSourceKey struct{}

// WithAuthSource records which credential authenticated the request. Handlers
// that need origin checks read this trusted context value instead of sniffing
// headers themselves.
func WithAuthSource(ctx context.Context, source string) context.Context {
	return context.WithValue(ctx, authSourceKey{}, source)
}

func AuthSourceFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	source, _ := ctx.Value(authSourceKey{}).(string)
	return source
}
