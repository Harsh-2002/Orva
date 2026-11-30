package commands

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"
)

// backupCmd surfaces the dashboard's Settings → Backup & Restore card
// to the terminal. Both subcommands hit the same authenticated REST
// endpoints the dashboard uses, so the behavior is byte-faithful:
// `orva backup download` produces a tarball restorable via either
// `orva backup restore` or the dashboard, and vice versa.
var backupCmd = &cobra.Command{
	Use:   "backup",
	Short: "Download or restore a point-in-time snapshot",
	Long: `Download a complete snapshot of the running Orva instance, or restore one.

A snapshot contains SQLite and available instance keys in a gzip-tar.
Legacy snapshots include deployed versions; managed snapshots include current
authored source but not sealed stores or the host witness.`,
}

var backupDownloadCmd = &cobra.Command{
	Use:   "download [path]",
	Short: "Download a snapshot to a local file",
	Long: `Download a point-in-time snapshot from the connected Orva instance.

The default output filename matches the dashboard's: orva-backup-<RFC3339>.tar.gz
in the current directory. Supply a path or use --file / -f.`,
	Args: cobra.MaximumNArgs(1),
	RunE: runBackupDownload,
}

var backupRestoreCmd = &cobra.Command{
	Use:   "restore [archive]",
	Short: "Restore a legacy snapshot into the connected Orva instance",
	Long: `Restore a snapshot previously produced by ` + "`orva backup download`" + `
(or the dashboard's "Download backup" button).

Managed archives must be restored offline with the server binary's
orva managed restore command.

After verifying the archive, the legacy server records a pending restore
and exits. The next start applies the archive before serving requests.
Check the server log if it does not come back.`,
	Args: cobra.ExactArgs(1),
	RunE: runBackupRestore,
}

func init() {
	backupDownloadCmd.Flags().StringP("file", "f", "",
		"output path (default: orva-backup-<RFC3339>.tar.gz in cwd)")

	backupCmd.AddCommand(backupDownloadCmd, backupRestoreCmd)
}

func runBackupDownload(cmd *cobra.Command, args []string) error {
	out, _ := cmd.Flags().GetString("file")
	if len(args) == 1 {
		if cmd.Flags().Changed("file") {
			return fmt.Errorf("specify the output path or --file, not both")
		}
		out = args[0]
	}
	client, err := getClient(cmd)
	if err != nil {
		return err
	}
	if out == "" {
		stamp := time.Now().UTC().Format("2006-01-02T15-04-05Z")
		out = fmt.Sprintf("orva-backup-%s.tar.gz", stamp)
	}
	// Refuse to clobber — an existing backup at the target path probably
	// means the operator typed the wrong name. They can `rm` and retry.
	if _, err := os.Stat(out); err == nil {
		return fmt.Errorf("%s already exists; pick a different path or remove it first", out)
	}

	resp, err := sendLong(baseContext(cmd), client, http.MethodGet, "/api/v1/backup", nil, "")
	if err != nil {
		return fmt.Errorf("backup request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("backup failed: HTTP %d: %s", resp.StatusCode, string(body))
	}

	// The archive contains credential material; never make it world-readable.
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, resp.Body)
	if err != nil {
		f.Close()
		// A truncated archive that looks like a backup is worse than none.
		_ = os.Remove(out)
		return fmt.Errorf("write archive: %w", err)
	}
	// Surface the close error. A short write that only fails on flush --
	// ENOSPC being the obvious one -- otherwise printed "Saved" and exited 0
	// with a truncated disaster-recovery archive.
	if err := f.Close(); err != nil {
		return fmt.Errorf("finalize archive: %w", err)
	}

	abs, _ := filepath.Abs(out)
	if outputJSON(cmd) {
		return emitJSON(map[string]any{"path": abs, "bytes": n})
	}
	if isQuiet(cmd) {
		return nil
	}
	fmt.Printf("Saved %s (%s)\n", abs, formatBytes(n))
	return nil
}

func runBackupRestore(cmd *cobra.Command, args []string) error {
	archivePath := args[0]
	st, err := os.Stat(archivePath)
	if err != nil {
		return fmt.Errorf("archive: %w", err)
	}
	if st.Size() == 0 {
		return fmt.Errorf("archive is empty")
	}

	infof(cmd, "This will overwrite the live database, function code, "+
		"secrets master key, and admin key.\n"+
		"The orvad process will exit so its supervisor can reopen the "+
		"restored files.\nArchive: %s (%s)", archivePath, formatBytes(st.Size()))
	if err := confirm(cmd, "Restore this snapshot over the live instance?"); err != nil {
		return err
	}

	client, err := getClient(cmd)
	if err != nil {
		return err
	}

	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer f.Close()

	// Build the multipart body in-memory. Restore archives are big
	// (potentially hundreds of MB if a function bundle includes
	// node_modules) but the Go HTTP layer streams the body, so we
	// pipe through io.Pipe to avoid loading the whole file at once.
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	contentType := mw.FormDataContentType()

	go func() {
		defer pw.Close()
		defer mw.Close()
		part, err := mw.CreateFormFile("archive", filepath.Base(archivePath))
		if err != nil {
			pw.CloseWithError(err)
			return
		}
		if _, err := io.Copy(part, f); err != nil {
			pw.CloseWithError(err)
		}
	}()

	resp, err := sendLong(baseContext(cmd), client, http.MethodPost, "/api/v1/restore?confirm=1", pr, contentType)
	if err != nil {
		return fmt.Errorf("restore acceptance could not be confirmed: %w; check the server log before retrying", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("restore failed: HTTP %d: %s", resp.StatusCode, string(body))
	}

	fmt.Println(string(bytes.TrimSpace(body)))
	fmt.Fprintln(os.Stderr, "\nRestore request accepted. Reconnect after the server restarts; check its log to confirm application.")
	return nil
}

// formatBytes is a tiny pretty-printer for archive sizes.
func formatBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
