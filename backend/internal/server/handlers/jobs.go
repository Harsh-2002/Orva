package handlers

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/registry"
	"github.com/Harsh-2002/Orva/backend/internal/server/handlers/respond"
	"github.com/Harsh-2002/Orva/backend/internal/workloadasync"
)

// JobsHandler exposes the operator-authenticated background-job queue.
type JobsHandler struct {
	DB           *database.Database
	Registry     *registry.Registry
	AsyncEnabled bool
	AsyncIAM     *workloadasync.Service
}

// Enqueue handles POST /api/v1/jobs.
func (h *JobsHandler) Enqueue(w http.ResponseWriter, r *http.Request) {
	if h.AsyncEnabled {
		h.asyncEnqueue(w, r)
		return
	}
	reqID := r.Header.Get("X-Request-ID")

	body, err := readBoundedBody(r.Body, MaxEnqueueBody)
	if err != nil {
		respond.Error(w, http.StatusBadRequest, "INVALID_BODY", err.Error(), reqID)
		return
	}
	var req EnqueueJobRequest
	if err := json.Unmarshal(body, &req); err != nil {
		respond.Error(w, http.StatusBadRequest, "INVALID_JSON", "invalid request body", reqID)
		return
	}
	job, serr := EnqueueJob(h.DB, "", "", "", &req)
	if serr != nil {
		serr.write(w, reqID)
		return
	}
	if job.Replayed {
		w.Header().Set("X-Idempotency-Replayed", "true")
	}
	respond.JSON(w, http.StatusCreated, job)
}

// List handles GET /api/v1/jobs?status=...&function_id=...&limit=...
func (h *JobsHandler) List(w http.ResponseWriter, r *http.Request) {
	if h.AsyncEnabled {
		h.asyncList(w, r)
		return
	}
	reqID := r.Header.Get("X-Request-ID")
	status := r.URL.Query().Get("status")
	fnID := r.URL.Query().Get("function_id")
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	jobs, err := h.DB.ListJobs(status, fnID, limit)
	if err != nil {
		respond.Error(w, http.StatusInternalServerError, "INTERNAL", "list failed: "+err.Error(), reqID)
		return
	}
	if jobs == nil {
		jobs = []*database.Job{}
	}
	respond.JSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}

// Get handles GET /api/v1/jobs/{id}.
func (h *JobsHandler) Get(w http.ResponseWriter, r *http.Request) {
	if h.AsyncEnabled {
		h.asyncGet(w, r)
		return
	}
	reqID := r.Header.Get("X-Request-ID")
	id := r.PathValue("id")
	job, err := h.DB.GetJob(id)
	if err != nil {
		respond.Error(w, http.StatusNotFound, "NOT_FOUND", "job not found", reqID)
		return
	}
	respond.JSON(w, http.StatusOK, job)
}

// Retry handles POST /api/v1/jobs/{id}/retry. Only a failed job is reopened.
// A pending job is an idempotent 200 no-op; running and succeeded jobs are
// refused because reopening them would race a live attempt or rewrite history.
func (h *JobsHandler) Retry(w http.ResponseWriter, r *http.Request) {
	if h.AsyncEnabled {
		h.asyncMutate(w, r, "retry")
		return
	}
	reqID := r.Header.Get("X-Request-ID")
	id := r.PathValue("id")
	status, _, err := h.DB.RetryJob(id)
	if errors.Is(err, sql.ErrNoRows) {
		respond.Error(w, http.StatusNotFound, "NOT_FOUND", "job not found", reqID)
		return
	}
	if err != nil {
		respond.Error(w, http.StatusInternalServerError, "INTERNAL", "retry failed: "+err.Error(), reqID)
		return
	}
	if status != "pending" {
		msg := "job is " + status + "; only a failed job can be retried"
		respond.Error(w, http.StatusConflict, "CONFLICT", msg, reqID)
		return
	}
	respond.JSON(w, http.StatusOK, map[string]string{"status": "pending", "id": id})
}

// Delete handles DELETE /api/v1/jobs/{id}.
func (h *JobsHandler) Delete(w http.ResponseWriter, r *http.Request) {
	if h.AsyncEnabled {
		h.asyncMutate(w, r, "delete")
		return
	}
	reqID := r.Header.Get("X-Request-ID")
	id := r.PathValue("id")
	if err := h.DB.DeleteJob(id); err != nil {
		respond.Error(w, http.StatusInternalServerError, "INTERNAL", "delete failed: "+err.Error(), reqID)
		return
	}
	respond.JSON(w, http.StatusOK, map[string]string{"status": "deleted", "id": id})
}
