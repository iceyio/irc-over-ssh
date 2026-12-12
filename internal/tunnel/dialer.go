package tunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

const defaultTimeout = 15 * time.Second

// Config configures an SSH tunnel connection.
type Config struct {
	SSHAddr               string
	User                  string
	KeyPath               string
	KeyPassphrase         string
	Password              string
	UseAgent              bool
	KnownHostsPath        string
	HostKeyCallback       ssh.HostKeyCallback
	InsecureIgnoreHostKey bool
	Timeout               time.Duration
}

// DefaultConfig returns a Config with safe defaults enabled.
func DefaultConfig() Config {
	return Config{
		UseAgent: true,
		Timeout:  defaultTimeout,
	}
}

type sshSession struct {
	client     *ssh.Client
	extraClose []io.Closer
}

func (s *sshSession) closeAll() {
	if s.client != nil {
		_ = s.client.Close()
	}
	for _, c := range s.extraClose {
		_ = c.Close()
	}
}

// DialContext opens an SSH connection using cfg and tunnels a TCP connection to remoteIRCAddr.
// Closing the returned net.Conn closes both the tunneled stream and the underlying SSH session.
func DialContext(ctx context.Context, cfg Config, remoteIRCAddr string) (net.Conn, error) {
	sess, err := dialSSH(ctx, cfg)
	if err != nil {
		return nil, err
	}

	remoteConn, err := sess.client.DialContext(ctx, "tcp", remoteIRCAddr)
	if err != nil {
		sess.closeAll()
		return nil, fmt.Errorf("ssh tunnel dial %s: %w", remoteIRCAddr, err)
	}

	return &tunneledConn{
		Conn: remoteConn,
		sess: sess,
	}, nil
}

func dialSSH(ctx context.Context, cfg Config) (*sshSession, error) {
	if cfg.SSHAddr == "" {
		return nil, errors.New("ssh: empty SSHAddr")
	}
	sshAddr := normalizeSSHAddr(cfg.SSHAddr)

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}

	sshUser := cfg.User
	if sshUser == "" {
		if u, err := user.Current(); err == nil && u.Username != "" {
			sshUser = u.Username
		}
	}
	if sshUser == "" {
		return nil, errors.New("ssh: unable to determine SSH username")
	}

	hostKeyCB, err := resolveHostKeyCallback(cfg)
	if err != nil {
		return nil, err
	}

	authMethods, closers, err := buildAuthMethods(cfg)
	if err != nil {
		for _, c := range closers {
			_ = c.Close()
		}
		return nil, err
	}

	clientCfg := &ssh.ClientConfig{
		User:            sshUser,
		Auth:            authMethods,
		HostKeyCallback: hostKeyCB,
		Timeout:         timeout,
	}

	dialer := net.Dialer{Timeout: timeout}
	rawConn, err := dialer.DialContext(ctx, "tcp", sshAddr)
	if err != nil {
		for _, c := range closers {
			_ = c.Close()
		}
		return nil, fmt.Errorf("ssh tcp dial %s: %w", sshAddr, err)
	}

	// Cancel blocked handshake if ctx is cancelled.
	handshakeDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = rawConn.Close()
		case <-handshakeDone:
		}
	}()

	cc, chans, reqs, err := ssh.NewClientConn(rawConn, sshAddr, clientCfg)
	close(handshakeDone)
	if err != nil {
		_ = rawConn.Close()
		for _, c := range closers {
			_ = c.Close()
		}
		return nil, fmt.Errorf("ssh handshake %s: %w", sshAddr, err)
	}

	return &sshSession{
		client:     ssh.NewClient(cc, chans, reqs),
		extraClose: closers,
	}, nil
}

func normalizeSSHAddr(addr string) string {
	if _, _, err := net.SplitHostPort(addr); err == nil {
		return addr
	}
	return net.JoinHostPort(strings.Trim(addr, "[]"), "22")
}

func resolveHostKeyCallback(cfg Config) (ssh.HostKeyCallback, error) {
	if cfg.HostKeyCallback != nil {
		return cfg.HostKeyCallback, nil
	}
	if cfg.InsecureIgnoreHostKey {
		return ssh.InsecureIgnoreHostKey(), nil
	}

	khPath := cfg.KnownHostsPath
	if khPath == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("ssh: locate home directory for known_hosts: %w", err)
		}
		khPath = filepath.Join(home, ".ssh", "known_hosts")
	}

	cb, err := knownhosts.New(khPath)
	if err != nil {
		return nil, fmt.Errorf("ssh: load known_hosts %q: %w", khPath, err)
	}
	return cb, nil
}

func buildAuthMethods(cfg Config) ([]ssh.AuthMethod, []io.Closer, error) {
	var methods []ssh.AuthMethod
	var closers []io.Closer

	if cfg.UseAgent {
		if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
			if agConn, err := net.Dial("unix", sock); err == nil {
				ag := agent.NewClient(agConn)
				methods = append(methods, ssh.PublicKeysCallback(ag.Signers))
				closers = append(closers, agConn)
			}
		}
	}

	if cfg.KeyPath != "" {
		signer, err := loadPrivateKey(expandHome(cfg.KeyPath), cfg.KeyPassphrase)
		if err != nil {
			return nil, closers, err
		}
		methods = append(methods, ssh.PublicKeys(signer))
	} else if cfg.Password == "" && len(methods) == 0 {
		if home, err := os.UserHomeDir(); err == nil {
			for _, name := range []string{"id_ed25519", "id_rsa"} {
				p := filepath.Join(home, ".ssh", name)
				if _, statErr := os.Stat(p); statErr == nil {
					if signer, keyErr := loadPrivateKey(p, cfg.KeyPassphrase); keyErr == nil {
						methods = append(methods, ssh.PublicKeys(signer))
					}
				}
			}
		}
	}

	if cfg.Password != "" {
		methods = append(methods, ssh.Password(cfg.Password))
	}

	if len(methods) == 0 {
		return nil, closers, errors.New("ssh: no authentication methods available (set KeyPath, Password, or SSH agent)")
	}
	return methods, closers, nil
}

func loadPrivateKey(path, passphrase string) (ssh.Signer, error) {
	pemBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("ssh: read key %s: %w", path, err)
	}
	if passphrase != "" {
		signer, err := ssh.ParsePrivateKeyWithPassphrase(pemBytes, []byte(passphrase))
		if err != nil {
			return nil, fmt.Errorf("ssh: parse encrypted key %s: %w", path, err)
		}
		return signer, nil
	}
	signer, err := ssh.ParsePrivateKey(pemBytes)
	if err != nil {
		return nil, fmt.Errorf("ssh: parse key %s: %w", path, err)
	}
	return signer, nil
}

func expandHome(p string) string {
	if !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(home, p[2:])
}

type tunneledConn struct {
	net.Conn
	sess      *sshSession
	closeOnce sync.Once
	closeErr  error
}

func (c *tunneledConn) Close() error {
	c.closeOnce.Do(func() {
		c.closeErr = c.Conn.Close()
		c.sess.closeAll()
	})
	return c.closeErr
}

// SetDeadline ignores unsupported deadline errors from multiplexed SSH channels.
func (c *tunneledConn) SetDeadline(t time.Time) error {
	return ignoreUnsupportedDeadline(c.Conn.SetDeadline(t))
}

// SetReadDeadline ignores unsupported deadline errors from multiplexed SSH channels.
func (c *tunneledConn) SetReadDeadline(t time.Time) error {
	return ignoreUnsupportedDeadline(c.Conn.SetReadDeadline(t))
}

// SetWriteDeadline ignores unsupported deadline errors from multiplexed SSH channels.
func (c *tunneledConn) SetWriteDeadline(t time.Time) error {
	return ignoreUnsupportedDeadline(c.Conn.SetWriteDeadline(t))
}

func ignoreUnsupportedDeadline(err error) error {
	if err != nil && strings.Contains(err.Error(), "deadline not supported") {
		return nil
	}
	return err
}
