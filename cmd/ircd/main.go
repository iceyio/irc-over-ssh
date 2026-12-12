package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/isaiah76/irc-over-ssh/internal/server"
	"golang.org/x/term"
)

func main() {
	var (
		addr         = flag.String("addr", "127.0.0.1:6667", "TCP listen address")
		serverName   = flag.String("name", "irc-over-ssh.local", "IRC server name")
		password     = flag.String("password", "", "Shared server password (or set IRCD_PASSWORD)")
		usersFile    = flag.String("users-file", "", "Path to username:bcrypt_hash credentials file")
		hashPassword = flag.Bool("hash-password", false, "Read a password from stdin/TTY, print its bcrypt hash, and exit")
		pingInterval  = flag.Duration("ping-interval", 60*time.Second, "Idle interval before sending PING")
		pingTimeout   = flag.Duration("ping-timeout", 30*time.Second, "Time to wait for PONG before disconnecting")
		maxClients    = flag.Int("max-clients", 256, "Maximum concurrent client connections")
		maxConnsPerIP = flag.Int("max-conns-per-ip", 32, "Maximum concurrent connections per IP (<0 disables)")
		rateLimit     = flag.Float64("rate-limit", 15, "Allowed commands per second per client (<0 disables)")
		rateBurst     = flag.Int("rate-burst", 30, "Command burst allowance per client")
		historySize   = flag.Int("history", 50, "Recent channel messages replayed on JOIN (<0 disables)")
		logLevel      = flag.String("log-level", "info", "Log level (debug, info, warn, error)")
	)
	flag.Parse()

	if *hashPassword {
		if err := runHashPassword(); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if *password == "" {
		*password = os.Getenv("IRCD_PASSWORD")
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: parseLogLevel(*logLevel),
	}))

	srv, err := server.New(server.Config{
		Addr:               *addr,
		ServerName:         *serverName,
		Password:           *password,
		UsersFile:          *usersFile,
		PingInterval:       *pingInterval,
		PingTimeout:        *pingTimeout,
		MaxClients:         *maxClients,
		MaxConnsPerIP:      *maxConnsPerIP,
		RateLimitRate:      *rateLimit,
		RateLimitBurst:     *rateBurst,
		ChannelHistorySize: *historySize,
		Logger:             logger,
	})
	if err != nil {
		logger.Error("failed to initialize server", "err", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.ListenAndServe(ctx)
	}()

	select {
	case err := <-serveErr:
		if err != nil {
			logger.Error("server exited with error", "err", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		logger.Info("shutting down server")
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutCtx); err != nil {
			logger.Error("graceful shutdown error", "err", err)
		}
		if err := <-serveErr; err != nil {
			logger.Error("server exit error", "err", err)
			os.Exit(1)
		}
	}
}

func runHashPassword() error {
	fd := int(os.Stdin.Fd())
	var plain string
	if term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, "Enter password: ")
		raw, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return err
		}
		plain = string(raw)
	} else {
		reader := bufio.NewReader(os.Stdin)
		line, err := reader.ReadString('\n')
		if err != nil && line == "" {
			return err
		}
		plain = strings.TrimRight(line, "\r\n")
	}
	if plain == "" {
		return fmt.Errorf("password cannot be empty")
	}
	hash, err := server.HashPassword(plain)
	if err != nil {
		return err
	}
	fmt.Println(hash)
	return nil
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
