package server

import (
	"net/http"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/mcp"
	"github.com/Harsh-2002/Orva/backend/internal/oauth"
	"github.com/Harsh-2002/Orva/backend/internal/server/handlers"
)

func mountOAuth(mux *http.ServeMux, db *database.Database, secureCookies bool) {
	// MCP clients use both the origin and the resource-specific discovery paths.
	for _, suffix := range []string{"", "/mcp"} {
		mux.HandleFunc("GET /.well-known/oauth-protected-resource"+suffix, mcp.PRMHandler)
		mux.HandleFunc("GET /.well-known/oauth-authorization-server"+suffix, handlers.OAuthAuthServerMetadataHandler)
		mux.HandleFunc("GET /.well-known/openid-configuration"+suffix, handlers.OpenIDConfigurationHandler)
	}
	handler := &oauth.Handler{DB: db, SecureCookies: secureCookies}
	mux.HandleFunc("POST /register", handler.Register)
	mux.HandleFunc("GET /oauth/authorize", handler.AuthorizeGET)
	mux.HandleFunc("POST /oauth/authorize", handler.AuthorizePOST)
	mux.HandleFunc("POST /oauth/token", handler.Token)
	mux.HandleFunc("POST /oauth/revoke", handler.Revoke)
}
