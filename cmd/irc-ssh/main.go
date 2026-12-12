package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/isaiah76/irc-over-ssh/internal/sshgate"
)

func main() {
	var (
		addr           = flag.String("addr", "127.0.0.1:2222", "SSH listen address")
		ircAddr        = flag.String("irc-addr", "127.0.0.1:6667", "Backend IRC server address")
		ircPassword    = flag.String("irc-password", "", "Backend IRC password (or set IRCD_PASSWORD)")
		channels       = flag.String("channels", "#general", "Comma-separated channels to auto-join")
		hostKeyPath    = flag.String("host-key", "ssh_host_ed25519_key", "Path to SSH host private key (auto-generated if missing)")
		authorizedKeys = flag.String("authorized-keys", "", "Path to OpenSSH authorized_keys file (required)")
		logLevel       = flag.String("log-level", "info", "Log level (debug, info, warn, error)")
	)
	flag.Parse()

	if *authorizedKeys == "" {
		fmt.Fprintln(os.Stderr, "error: -authorized-keys is required")
		os.Exit(1)
	}
	if *ircPassword == "" {
		*ircPassword = os.Getenv("IRCD_PASSWORD")
	}

	var autoJoin []string
	for _, ch := range strings.Split(*channels, ",") {
		ch = strings.TrimSpace(ch)
		if ch != "" {
			autoJoin = append(autoJoin, ch)
		}
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: parseLogLevel(*logLevel),
	}))

	gw, err := sshgate.New(sshgate.Config{
		ListenAddr:         *addr,
		IRCAddr:            *ircAddr,
		IRCPassword:        *ircPassword,
		AutoJoin:           autoJoin,
		HostKeyPath:        *hostKeyPath,
		AuthorizedKeysPath: *authorizedKeys,
		Logger:             logger,
	})
	if err != nil {
		logger.Error("failed to initialize ssh gateway", "err", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- gw.ListenAndServe(ctx)
	}()

	select {
	case err := <-serveErr:
		if err != nil {
			logger.Error("ssh gateway exited with error", "err", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		logger.Info("shutting down ssh gateway")
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := gw.Shutdown(shutCtx); err != nil {
			logger.Error("graceful shutdown error", "err", err)
		}
		if err := <-serveErr; err != nil {
			logger.Error("ssh gateway exit error", "err", err)
			os.Exit(1)
		}
	}
}

func parseLogLevel(raw string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
