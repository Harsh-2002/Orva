package mcp

import (
	"context"

	authpkg "github.com/Harsh-2002/Orva/backend/internal/auth"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// cacheScopeMiddleware rewrites the caching hint the 2026-07-28 protocol added
// to list and resource-read results.
//
// The SDK stamps every one of them with cacheScope "public"
// (Cacheable.setDefaultCacheableValues), and it does so on a result the SDK
// builds itself after the handler returns — so a tool handler cannot express
// anything different. "public" means any client OR INTERMEDIARY may cache the
// response and serve it to somebody else.
//
// That is wrong for every result Orva produces. The tool catalog is built per
// principal: registerFunctionTools and friends are gated on the caller's
// permission set, and a channel token sees only the functions bundled into that
// channel — one invoke-only tool each. Two callers hitting the same URL are
// entitled to different answers, so a shared cache entry is a cross-tenant
// disclosure of what other principals can do. Resource reads carry instance
// data and are no more shareable.
//
// Operator tool and resource-template catalogs are static per permission set,
// so a short private TTL lets clients reuse them without refetching every turn.
// Channel catalogs stay at TTL 0 because channel membership and function names
// can change independently. Resource reads and server/discover remain 0.
func cacheScopeMiddleware() mcpsdk.Middleware {
	return func(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
		return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
			result, err := next(ctx, method, req)
			if err != nil {
				return result, err
			}
			principal, _ := ctx.Value(principalCtxKey{}).(*authpkg.Principal)
			operatorCatalog := principal != nil && principal.Kind != authpkg.KindChannel
			// Every cacheable result type is handled explicitly rather than
			// through the CacheableResult interface, which is read-only
			// (GetCacheScope, no setter). A new cacheable result added by a
			// future SDK version will keep the "public" default here, so this
			// list is checked by TestEveryCacheableResultIsScopedPrivate.
			switch r := result.(type) {
			case *mcpsdk.ListToolsResult:
				r.CacheScope, r.TTLMs = cacheScopePrivate, catalogTTL(operatorCatalog)
			case *mcpsdk.ListResourcesResult:
				r.CacheScope, r.TTLMs = cacheScopePrivate, catalogTTL(operatorCatalog)
			case *mcpsdk.ListResourceTemplatesResult:
				r.CacheScope, r.TTLMs = cacheScopePrivate, catalogTTL(operatorCatalog)
			case *mcpsdk.ListPromptsResult:
				r.CacheScope, r.TTLMs = cacheScopePrivate, catalogTTL(operatorCatalog)
			case *mcpsdk.ReadResourceResult:
				r.CacheScope = cacheScopePrivate
			case *mcpsdk.DiscoverResult:
				r.CacheScope = cacheScopePrivate
			}
			return result, err
		}
	}
}

// cacheScopePrivate is the spec's value for "only the requesting user's client
// may cache this".
const (
	cacheScopePrivate    = "private"
	operatorCatalogTTLMs = 60_000
)

func catalogTTL(operator bool) int {
	if operator {
		return operatorCatalogTTLMs
	}
	return 0
}
