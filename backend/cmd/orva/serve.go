package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Harsh-2002/Orva/backend/internal/config"
	"github.com/spf13/cobra"
)

func startPprof(port int) (*http.Server, error) {
	ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return nil, fmt.Errorf("listen for pprof: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /debug/pprof/", pprof.Index)
	mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("POST /debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)
	srv := &http.Server{Addr: ln.Addr().String(), Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	slog.Info("pprof listening on loopback", "addr", srv.Addr)
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			slog.Warn("pprof listener stopped", "error", err)
		}
	}()
	return srv, nil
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
	cmd.Flags().String("host", "0.0.0.0", "HTTP bind address (IP address or hostname; overrides ORVA_HOST)")
	cmd.Flags().Int("port", 8443, "HTTP listen port (1–65535; overrides ORVA_PORT)")
	cmd.Flags().Int("pprof-port", 0, "optional Go profiling port on 127.0.0.1 (0 disables profiling)")
	cmd.Flags().StringArray("cors-origin", []string{"*"}, "allowed browser origin for REST and MCP (repeat for each origin)")
	cmd.Flags().String("log-level", "info", "startup and server log level (debug, info, warn, error)")
	cmd.Flags().Bool("trusted-proxy", false, "use forwarded client IPs from a trusted reverse proxy")
	cmd.Flags().Duration("write-timeout", config.DefaultWriteTimeout, "HTTP response write timeout (positive duration, e.g. 90s or 2m)")
	return cmd
}

const exitConfig = 78

func serveListenAddr(cmd *cobra.Command) (*net.TCPAddr, error) {
	host, _ := cmd.Flags().GetString("host")
	hostSource := "--host"
	if value := os.Getenv("ORVA_HOST"); value != "" && !cmd.Flags().Changed("host") {
		host, hostSource = value, "ORVA_HOST"
	}
	if host == "" {
		return nil, fmt.Errorf("%s must be an IP address or hostname", hostSource)
	}

	port, _ := cmd.Flags().GetInt("port")
	portSource := "--port"
	if value := os.Getenv("ORVA_PORT"); value != "" && !cmd.Flags().Changed("port") {
		portSource = "ORVA_PORT"
		var err error
		port, err = strconv.Atoi(value)
		if err != nil {
			return nil, fmt.Errorf("%s must be an integer between 1 and 65535", portSource)
		}
	}
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("%s must be between 1 and 65535", portSource)
	}
	addr, err := net.ResolveTCPAddr("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, fmt.Errorf("invalid %s: %w", hostSource, err)
	}
	return addr, nil
}

func validateCORSOrigins(origins []string) error {
	if len(origins) == 0 {
		return fmt.Errorf("--cors-origin requires at least one origin")
	}
	for i, origin := range origins {
		if origin == "*" {
			if len(origins) == 1 {
				return nil
			}
			return fmt.Errorf("--cors-origin=* must be used alone")
		}
		if origin == "null" {
			continue
		}
		u, err := url.Parse(origin)
		if err != nil || u.Scheme == "" || u.Hostname() == "" || u.User != nil || u.Path != "" ||
			strings.ContainsAny(origin, "?#") || strings.HasSuffix(u.Host, ":") {
			return fmt.Errorf("--cors-origin entry %d must be an origin without credentials, path, query, or fragment", i+1)
		}
		if port := u.Port(); port != "" {
			if _, err := strconv.ParseUint(port, 10, 16); err != nil {
				return fmt.Errorf("--cors-origin entry %d has an invalid port", i+1)
			}
		}
	}
	return nil
}

func runServe(cmd *cobra.Command, _ []string) int {
	pprofPort, _ := cmd.Flags().GetInt("pprof-port")
	if pprofPort < 0 || pprofPort > 65535 {
		fmt.Fprintln(cmd.ErrOrStderr(), "--pprof-port must be between 0 and 65535")
		return exitConfig
	}
	writeTimeout, _ := cmd.Flags().GetDuration("write-timeout")
	if writeTimeout <= 0 {
		fmt.Fprintln(cmd.ErrOrStderr(), "--write-timeout must be a positive duration")
		return exitConfig
	}
	if !cmd.Flags().Changed("cors-origin") && os.Getenv("ORVA_CORS_ORIGINS") != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), "ORVA_CORS_ORIGINS no longer configures browser origins; pass --cors-origin explicitly before removing it")
		return exitConfig
	}
	origins, _ := cmd.Flags().GetStringArray("cors-origin")
	if err := validateCORSOrigins(origins); err != nil {
		fmt.Fprintln(cmd.ErrOrStderr(), err)
		return exitConfig
	}
	for _, setting := range []struct{ env, flag string }{
		{"ORVA_LOG_LEVEL", "log-level"},
		{"ORVA_TRUSTED_PROXY", "trusted-proxy"},
	} {
		if os.Getenv(setting.env) != "" && !cmd.Flags().Changed(setting.flag) {
			fmt.Fprintf(cmd.ErrOrStderr(), "%s no longer configures serve; supply --%s explicitly before removing it\n", setting.env, setting.flag)
			return exitConfig
		}
	}
	logLevel, _ := cmd.Flags().GetString("log-level")
	switch logLevel {
	case "debug", "info", "warn", "error":
	default:
		fmt.Fprintln(cmd.ErrOrStderr(), "--log-level must be debug, info, warn, or error")
		return exitConfig
	}
	trustedProxy, _ := cmd.Flags().GetBool("trusted-proxy")
	listenAddr, err := serveListenAddr(cmd)
	if err != nil {
		fmt.Fprintln(cmd.ErrOrStderr(), err)
		return exitConfig
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to load config: %v\n", err)
		return 1
	}
	cfg.Server.WriteTimeout = writeTimeout
	cfg.Security.CORSOrigins = origins
	cfg.Security.TrustedProxy = trustedProxy
	cfg.Logging.Level = logLevel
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
	return managedExit(runServeManaged(ctx, cfg, listenAddr, pprofPort))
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
