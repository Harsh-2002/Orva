package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	_ "net/http/pprof"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/config"
	"github.com/spf13/cobra"
)

func maybeStartPprof() {
	addr := os.Getenv("ORVA_PPROF_ADDR")
	if addr == "" {
		return
	}
	slog.Warn("pprof debug listener enabled — bind to loopback only, never expose publicly", "addr", addr)
	go func() {
		srv := &http.Server{Addr: addr, ReadHeaderTimeout: 5 * time.Second}
		if err := srv.ListenAndServe(); err != nil {
			slog.Warn("pprof listener stopped", "error", err)
		}
	}()
}

func newServeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the Orva server",
		Long:  "Start the Orva API server and begin accepting requests.",
		Run: func(cmd *cobra.Command, args []string) {
			if code := runServe(cmd, args); code != 0 {
				os.Exit(code)
			}
		},
	}
	cmd.Flags().Int("port", 0, "listen port (overrides ORVA_PORT)")
	return cmd
}

const exitConfig = 78

func runServe(cmd *cobra.Command, _ []string) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to load config: %v\n", err)
		return 1
	}
	if port, _ := cmd.Flags().GetInt("port"); port != 0 {
		cfg.Server.Port = port
	}
	setupLogger(cfg.Logging)
	cfg.Data.Dir, err = filepath.Abs(cfg.Data.Dir)
	if err != nil {
		return managedExit(err)
	}
	if err := os.MkdirAll(cfg.Data.Dir, 0755); err != nil {
		return managedExit(err)
	}
	cfg.Sandbox.RootfsDir = filepath.Join(cfg.Data.Dir, "rootfs")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return managedExit(runServeManaged(ctx, cfg))
}

func setupLogger(cfg config.LoggingConfig) {
	opts := &slog.HandlerOptions{Level: parseLevel(cfg.Level)}
	if cfg.Format == "json" {
		slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, opts)))
	} else {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, opts)))
	}
}

func parseLevel(level string) slog.Level {
	switch level {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
