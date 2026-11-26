package handlers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/backup"
	"github.com/Harsh-2002/Orva/backend/internal/config"
	"github.com/Harsh-2002/Orva/backend/internal/database"
	"github.com/Harsh-2002/Orva/backend/internal/server/handlers/respond"
)

// BackupHandler exposes operator-facing snapshot + restore endpoints. The
// admin permission gate is handled by middleware_auth.go (see the
// requiredPermission map there). These handlers assume the request has
// already been authenticated and authorized.
type BackupHandler struct {
	DB        *database.Database
	Cfg       *config.Config
	restoreMu sync.Mutex
}

// Download handles GET /api/v1/backup. Streams a gzip tar of the data
// dir to the client. Steps:
//
//  1. VACUUM INTO a tempfile under cfg.Data.Dir (so the snapshot lives on
//     the same filesystem as the live DB — keeps the rename inside
//     ArchiveTo cheap and avoids EXDEV on cross-FS temp dirs).
//  2. Stream a gzip-tar response containing orva.db (the snapshot) and
//     the entire functions/ tree.
//  3. Remove the tempfile on the way out.
//
// Content-Disposition uses an RFC3339 timestamp so multiple backups in
// the same browser session get unique filenames.
func (h *BackupHandler) Download(w http.ResponseWriter, r *http.Request) {
	if h.DB == nil || h.Cfg == nil {
		respond.Error(w, http.StatusInternalServerError, "INTERNAL", "backup handler not wired", "")
		return
	}

	downloadBackup(w, r, h.DB, h.Cfg.Data.Dir, false, func(_ context.Context, dst io.Writer, snapshot string) error {
		return backup.ArchiveTo(dst, h.Cfg.Data.Dir, snapshot)
	})
}

func DownloadManagedBackup(w http.ResponseWriter, r *http.Request, db *database.Database, dataDir string,
	writeArchive func(context.Context, io.Writer, string) error,
) {
	downloadBackup(w, r, db, dataDir, true, writeArchive)
}

func downloadBackup(w http.ResponseWriter, r *http.Request, db *database.Database, dataDir string, managed bool,
	writeArchive func(context.Context, io.Writer, string) error,
) {
	tmp, err := os.CreateTemp(dataDir, "snapshot-*.db")
	if err != nil {
		respond.Error(w, http.StatusInternalServerError, "BACKUP_FAILED", "create snapshot tempfile: "+err.Error(), "")
		return
	}
	tmpPath := tmp.Name()
	// SQLite refuses to clobber, so close + delete the empty tempfile
	// before VACUUM INTO writes the real snapshot in its place.
	tmp.Close()
	_ = os.Remove(tmpPath)
	defer os.Remove(tmpPath)

	if err := backup.SnapshotDB(db.WriteDB(), tmpPath); err != nil {
		respond.Error(w, http.StatusInternalServerError, "BACKUP_FAILED", "snapshot: "+err.Error(), "")
		return
	}

	// RFC3339 timestamps include `:` (e.g. 2026-05-01T12:34:56Z) which is
	// illegal on Windows / SMB filesystems. Replace `:` with `-` so the
	// filename is portable across the dashboard's likely download targets.
	stamp := strings.ReplaceAll(time.Now().UTC().Format(time.RFC3339), ":", "-")
	filename := fmt.Sprintf("orva-backup-%s.tar.gz", stamp)
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	// Disable any intermediate buffering proxies might do.
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if !managed {
		_ = writeArchive(r.Context(), w, tmpPath)
		return
	}
	tracked := &archiveResponse{ResponseWriter: w}
	if err := writeArchive(r.Context(), tracked, tmpPath); err != nil {
		if tracked.started {
			// Signal an incomplete HTTP body so the client cannot report Saved.
			panic(http.ErrAbortHandler)
		}
		w.Header().Del("Content-Disposition")
		respond.Error(w, http.StatusInternalServerError, "BACKUP_FAILED", "Could not prepare backup", "")
	}
}

type archiveResponse struct {
	http.ResponseWriter
	started bool
}

func (w *archiveResponse) Write(p []byte) (int, error) {
	w.started = true
	return w.ResponseWriter.Write(p)
}

// restoreRestartExitCode is what the process exits with after a successful
// restore. It must be non-zero so Restart=on-failure brings the service back
// up; 70 is EX_SOFTWARE from sysexits.h, conventionally "internal state
// requires a restart".
const restoreRestartExitCode = 70

// Restore accepts a candidate without changing live files. Startup applies
// it under the layout lock before opening SQLite.
func (h *BackupHandler) Restore(w http.ResponseWriter, r *http.Request) {
	if h.DB == nil || h.Cfg == nil {
		respond.Error(w, http.StatusInternalServerError, "INTERNAL", "backup handler not wired", "")
		return
	}
	if r.URL.Query().Get("confirm") != "1" {
		respond.Error(w, http.StatusBadRequest, "CONFIRM_REQUIRED", "restore overwrites the live database; pass ?confirm=1", "")
		return
	}
	if !h.restoreMu.TryLock() {
		respond.Error(w, http.StatusConflict, "RESTORE_PENDING", "another restore is being prepared", "")
		return
	}
	defer h.restoreMu.Unlock()

	// Caps multipart memory at 32 MiB; larger uploads spill to disk.
	// The bodySizeMiddleware is bypassed here — restore archives are
	// expected to exceed the API's 6 MB JSON cap. We rely on the
	// admin-only auth gate as the abuse control.
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		respond.Error(w, http.StatusBadRequest, "BAD_MULTIPART", "parse multipart: "+err.Error(), "")
		return
	}
	defer r.MultipartForm.RemoveAll()
	file, header, err := r.FormFile("archive")
	if err != nil {
		respond.Error(w, http.StatusBadRequest, "MISSING_ARCHIVE", "expected multipart field 'archive'", "")
		return
	}
	defer file.Close()

	root := h.Cfg.Data.Dir
	candidate, err := backup.StageLegacyRestore(file, root, backup.LegacyStageOptions{ArchiveName: header.Filename})
	var intent *backup.LegacyRestoreIntent
	if err == nil {
		intent, err = backup.AcceptLegacyRestore(root, candidate)
		if err != nil && intent == nil {
			if discardErr := backup.DiscardLegacyCandidate(root, candidate); discardErr != nil {
				slog.Warn("legacy restore stage retained", "restore_id", candidate.ID, "error", discardErr)
			}
		}
	}
	if err != nil {
		if intent != nil {
			slog.Error("legacy restore intent publication uncertain; restarting", "restore_id", intent.ID, "error", err)
			defer restartForLegacyRestore()
			respond.Error(w, http.StatusInternalServerError, "RESTORE_FAILED",
				"restore "+intent.ID+" may be pending; the server is restarting to resolve it. Check server logs before retrying.", "")
			return
		}
		// Bad gzip / non-orva tarball / corrupt-db / wrong format
		// version / sha256 mismatch are the *client's* problem — surface
		// them as 400 so callers don't page on a malformed upload.
		// Anything else (disk I/O, rename failure) stays 500.
		if errors.Is(err, backup.ErrBadArchive) {
			respond.Error(w, http.StatusBadRequest, "BAD_ARCHIVE", err.Error(), "")
			return
		}
		if errors.Is(err, backup.ErrIncompatibleFormat) {
			respond.Error(w, http.StatusBadRequest, "INCOMPATIBLE_FORMAT", err.Error(), "")
			return
		}
		if errors.Is(err, backup.ErrLegacyRestorePending) {
			respond.Error(w, http.StatusConflict, "RESTORE_PENDING", err.Error(), "")
			return
		}
		respond.Error(w, http.StatusInternalServerError, "RESTORE_FAILED", err.Error(), "")
		return
	}

	defer restartForLegacyRestore()
	respond.JSON(w, http.StatusOK, map[string]any{
		"status":     "restore_pending",
		"restore_id": intent.ID,
		"next":       "restart",
	})
}

func restartForLegacyRestore() {
	// The next process must acquire the existing layout lock; do not
	// rely on the HTTP shutdown timeout to prove all writers stopped.
	go func() {
		time.Sleep(1 * time.Second)
		os.Exit(restoreRestartExitCode)
	}()
}
