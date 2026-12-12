package server

import (
	"io"
	"log/slog"
	"time"
)

// Config configures an IRC Server instance.
type Config struct {
	Addr          string
	ServerName    string
	Password      string
	UsersFile     string
	Users         map[string]string // Optional username -> bcrypt hash map.
	PingInterval  time.Duration
	PingTimeout   time.Duration
	WriteTimeout  time.Duration
	MaxClients    int
	SendQueueSize int
	Logger        *slog.Logger
}

// WithDefaults returns a copy of Config with zero values populated by safe defaults.
func (c Config) WithDefaults() Config {
	if c.Addr == "" {
		c.Addr = "127.0.0.1:6667"
	}
	if c.ServerName == "" {
		c.ServerName = "irc-over-ssh.local"
	}
	if c.PingInterval <= 0 {
		c.PingInterval = 60 * time.Second
	}
	if c.PingTimeout <= 0 {
		c.PingTimeout = 30 * time.Second
	}
	if c.WriteTimeout <= 0 {
		c.WriteTimeout = 10 * time.Second
	}
	if c.MaxClients <= 0 {
		c.MaxClients = 256
	}
	if c.SendQueueSize <= 0 {
		c.SendQueueSize = 128
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return c
}
