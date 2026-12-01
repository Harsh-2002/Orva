package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/server/handlers"
	"github.com/Harsh-2002/Orva/backend/internal/server/handlers/respond"
)

const sessionLifetimeKey = "browser_session_days"
const day = 24 * time.Hour
const maxSessionDays = int((1<<63 - 1) / day)

func seedSessionLifetime(ctx context.Context, db *database.Database, days int) error {
	if days < 1 || days > maxSessionDays {
		days = 7
	}
	return db.SeedSystemConfig(ctx, sessionLifetimeKey, strconv.Itoa(days))
}

func mountManagedWebAuth(mux *http.ServeMux, db *database.Database, ops *managedRouteDeps) {
	fallback := ops.Security.SessionDays
	if fallback < 1 || fallback > maxSessionDays {
		fallback = 7
	}
	sessionDays := func() int {
		days := db.GetSystemConfigInt(sessionLifetimeKey, fallback)
		if days < 1 || days > maxSessionDays {
			return fallback
		}
		return days
	}
	webAuth := &handlers.AuthHandler{
		DB:                db,
		InvalidateSession: ops.InvalidateSession,
		SecureCookies:     ops.Security.SecureCookies,
		SessionLifetime:   func() time.Duration { return time.Duration(sessionDays()) * day },
	}
	mux.HandleFunc("GET /api/v1/auth/status", webAuth.Status)
	mux.HandleFunc("POST /api/v1/auth/onboard", webAuth.Onboard)
	mux.HandleFunc("POST /api/v1/auth/login", webAuth.Login)
	mux.HandleFunc("POST /api/v1/auth/logout", webAuth.Logout)
	mux.HandleFunc("GET /api/v1/auth/me", webAuth.Me)
	mux.HandleFunc("POST /api/v1/auth/refresh", webAuth.Refresh)
	gateSessionRoute(mux, db, ops, "POST /api/v1/auth/change-password", managedWrite, webAuth.ChangePassword)
	const settings = "/api/v1/auth/session-lifetime"
	type sessionSetting struct {
		Days int `json:"days"`
	}
	gateSessionRoute(mux, db, ops, "GET "+settings, managedAdmin, func(w http.ResponseWriter, _ *http.Request) {
		respond.JSON(w, http.StatusOK, sessionSetting{Days: sessionDays()})
	})
	gateSessionRoute(mux, db, ops, "PUT "+settings, managedAdmin, func(w http.ResponseWriter, r *http.Request) {
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		decoder.DisallowUnknownFields()
		var value sessionSetting
		if decoder.Decode(&value) != nil || decoder.Decode(new(any)) != io.EOF || value.Days < 1 || value.Days > maxSessionDays {
			respond.Error(w, http.StatusBadRequest, "VALIDATION", "Session lifetime must be a positive whole number of days within the supported range", "")
			return
		}
		if err := db.SetSystemConfig(sessionLifetimeKey, strconv.Itoa(value.Days)); err != nil {
			respond.Error(w, http.StatusInternalServerError, "INTERNAL", "Could not save browser session lifetime", "")
			return
		}
		respond.JSON(w, http.StatusOK, value)
	})
}
