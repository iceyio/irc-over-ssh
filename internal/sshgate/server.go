package sshgate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/isaiah76/irc-over-ssh/internal/client"
	"github.com/isaiah76/irc-over-ssh/internal/client/tui"
	"github.com/isaiah76/irc-over-ssh/internal/protocol"
	"github.com/muesli/termenv"
	"golang.org/x/crypto/ssh"
)

// Config configures the SSH-native IRC gateway.
type Config struct {
	ListenAddr         string
	IRCAddr            string
	IRCPassword        string
	AutoJoin           []string
	HostKeyPath        string
	HostKey            ssh.Signer
	AuthorizedKeysPath string
	AuthorizedKeys     map[string]struct{}
	Logger             *slog.Logger
}

func (c Config) withDefaults() Config {
	if c.ListenAddr == "" {
		c.ListenAddr = "127.0.0.1:2222"
	}
	if c.IRCAddr == "" {
		c.IRCAddr = "127.0.0.1:6667"
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return c
}

// Gateway accepts SSH connections, authenticates users with public keys,
// and launches an interactive Bubble Tea IRC session over each SSH PTY.
type Gateway struct {
	cfg       Config
	sshCfg    *ssh.ServerConfig
	mu        sync.RWMutex
	ln        net.Listener
	addr      net.Addr
	conns     map[*ssh.ServerConn]struct{}
	stopOnce  sync.Once
	stopCh    chan struct{}
	readyOnce sync.Once
	readyCh   chan struct{}
	wg        sync.WaitGroup
}

// New initializes a Gateway using the provided Config.
func New(cfg Config) (*Gateway, error) {
	cfg = cfg.withDefaults()

	hostKey := cfg.HostKey
	if hostKey == nil {
		var err error
		hostKey, err = LoadOrGenerateHostKey(cfg.HostKeyPath)
		if err != nil {
			return nil, err
		}
	}

	authKeys := cfg.AuthorizedKeys
	if authKeys == nil {
		var err error
		authKeys, err = LoadAuthorizedKeys(cfg.AuthorizedKeysPath)
		if err != nil {
			return nil, err
		}
	}
	if len(authKeys) == 0 {
		return nil, errors.New("sshgate: at least one authorized public key is required")
	}

	sshCfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if _, ok := authKeys[string(key.Marshal())]; ok {
				return &ssh.Permissions{
					Extensions: map[string]string{
						"pubkey-fp": ssh.FingerprintSHA256(key),
					},
				}, nil
			}
			return nil, errors.New("unauthorized public key")
		},
	}
	sshCfg.AddHostKey(hostKey)

	return &Gateway{
		cfg:     cfg,
		sshCfg:  sshCfg,
		conns:   make(map[*ssh.ServerConn]struct{}),
		stopCh:  make(chan struct{}),
		readyCh: make(chan struct{}),
	}, nil
}

// Ready returns a channel closed once the SSH listener is accepting connections.
func (g *Gateway) Ready() <-chan struct{} {
	return g.readyCh
}

// Addr returns the listener's network address once Serve/ListenAndServe has started.
func (g *Gateway) Addr() net.Addr {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.addr
}

// ListenAndServe binds cfg.ListenAddr and serves SSH sessions until ctx cancels or Shutdown runs.
func (g *Gateway) ListenAndServe(ctx context.Context) error {
	ln, err := net.Listen("tcp", g.cfg.ListenAddr)
	if err != nil {
		return err
	}
	return g.Serve(ctx, ln)
}

// Serve accepts SSH connections on ln until ctx cancels or Shutdown runs.
func (g *Gateway) Serve(ctx context.Context, ln net.Listener) error {
	g.mu.Lock()
	select {
	case <-g.stopCh:
		g.mu.Unlock()
		_ = ln.Close()
		return nil
	default:
	}
	g.ln = ln
	g.addr = ln.Addr()
	g.readyOnce.Do(func() { close(g.readyCh) })
	g.mu.Unlock()

	g.cfg.Logger.Info("ssh gateway listening", "addr", ln.Addr().String(), "irc", g.cfg.IRCAddr)

	ctxDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = g.Shutdown(context.Background())
		case <-g.stopCh:
		}
		close(ctxDone)
	}()

	for {
		nc, err := ln.Accept()
		if err != nil {
			select {
			case <-g.stopCh:
				<-ctxDone
				return nil
			default:
			}
			if ne, ok := err.(net.Error); ok && ne.Temporary() {
				time.Sleep(25 * time.Millisecond)
				continue
			}
			<-ctxDone
			return err
		}

		g.wg.Add(1)
		go func(rawConn net.Conn) {
			defer g.wg.Done()
			g.handleTCPConn(ctx, rawConn)
		}(nc)
	}
}

// Shutdown closes the listener, terminates active SSH sessions, and waits for cleanup.
func (g *Gateway) Shutdown(ctx context.Context) error {
	g.mu.Lock()
	g.stopOnce.Do(func() {
		close(g.stopCh)
	})
	if g.ln != nil {
		_ = g.ln.Close()
	}
	active := make([]*ssh.ServerConn, 0, len(g.conns))
	for sc := range g.conns {
		active = append(active, sc)
	}
	g.mu.Unlock()

	for _, sc := range active {
		_ = sc.Close()
	}

	done := make(chan struct{})
	go func() {
		g.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *Gateway) handleTCPConn(ctx context.Context, rawConn net.Conn) {
	sc, chans, reqs, err := ssh.NewServerConn(rawConn, g.sshCfg)
	if err != nil {
		_ = rawConn.Close()
		g.cfg.Logger.Debug("ssh handshake failed", "remote", rawConn.RemoteAddr(), "err", err)
		return
	}

	g.mu.Lock()
	select {
	case <-g.stopCh:
		g.mu.Unlock()
		_ = sc.Close()
		return
	default:
	}
	g.conns[sc] = struct{}{}
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		delete(g.conns, sc)
		g.mu.Unlock()
		_ = sc.Close()
	}()

	g.cfg.Logger.Info("ssh user authenticated", "user", sc.User(), "remote", sc.RemoteAddr())

	go ssh.DiscardRequests(reqs)

	for newChan := range chans {
		if newChan.ChannelType() != "session" {
			_ = newChan.Reject(ssh.UnknownChannelType, "only session channels are supported")
			continue
		}
		ch, chReqs, err := newChan.Accept()
		if err != nil {
			continue
		}
		g.wg.Add(1)
		go func(c ssh.Channel, r <-chan *ssh.Request) {
			defer g.wg.Done()
			g.handleSessionChannel(ctx, sc.User(), c, r)
		}(ch, chReqs)
	}
}

func (g *Gateway) handleSessionChannel(ctx context.Context, sshUser string, ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer ch.Close()

	sessCtx, sessCancel := context.WithCancel(ctx)
	defer sessCancel()

	// Cancel session if gateway stops.
	go func() {
		select {
		case <-g.stopCh:
			sessCancel()
		case <-sessCtx.Done():
		}
	}()

	var (
		mu       sync.Mutex
		termName = "xterm-256color"
		cols     = defaultCols
		rows     = defaultRows
		hasPTY   bool
		started  bool
		prog     *tea.Program
	)

	var shellWG sync.WaitGroup
	defer shellWG.Wait()

	for req := range reqs {
		switch req.Type {
		case "pty-req":
			t, c, r, ok := parsePTYRequest(req.Payload)
			if !ok {
				if req.WantReply {
					_ = req.Reply(false, nil)
				}
				continue
			}
			mu.Lock()
			if t != "" {
				termName = t
			}
			cols, rows = c, r
			hasPTY = true
			mu.Unlock()
			if req.WantReply {
				_ = req.Reply(true, nil)
			}

		case "window-change":
			c, r, ok := parseWindowChange(req.Payload)
			if ok {
				mu.Lock()
				cols, rows = c, r
				activeProg := prog
				mu.Unlock()
				if activeProg != nil {
					activeProg.Send(tea.WindowSizeMsg{Width: c, Height: r})
				}
			}
			if req.WantReply {
				_ = req.Reply(ok, nil)
			}

		case "shell":
			mu.Lock()
			if started || !hasPTY {
				mu.Unlock()
				if !hasPTY {
					_, _ = fmt.Fprint(ch.Stderr(), "A PTY is required (try: ssh -t ...)\r\n")
				}
				if req.WantReply {
					_ = req.Reply(false, nil)
				}
				if !hasPTY {
					sendExitStatus(ch, 1)
					return
				}
				continue
			}
			started = true
			tName, w, h := termName, cols, rows
			mu.Unlock()

			if req.WantReply {
				_ = req.Reply(true, nil)
			}

			shellWG.Add(1)
			go func() {
				defer shellWG.Done()
				defer ch.Close()

				nick := sanitizeNick(sshUser)
				dialCtx, dialCancel := context.WithTimeout(sessCtx, 15*time.Second)
				ircClient, err := client.Connect(dialCtx, client.Config{
					ServerAddr: g.cfg.IRCAddr,
					Nick:       nick,
					User:       nick,
					RealName:   sshUser,
					Password:   g.cfg.IRCPassword,
					Reconnect:  true,
				})
				dialCancel()
				if err != nil {
					_, _ = fmt.Fprintf(ch.Stderr(), "Failed to connect to IRC server: %v\r\n", err)
					sendExitStatus(ch, 1)
					return
				}
				defer ircClient.Close()

				out := newCRLFWriter(ch)
				renderer := lipgloss.NewRenderer(out)
				renderer.SetColorProfile(termenv.ANSI256)

				p := tui.NewProgram(
					tui.Options{
						Client:        ircClient,
						ServerLabel:   g.cfg.IRCAddr,
						ViaSSH:        true,
						AutoJoin:      g.cfg.AutoJoin,
						Renderer:      renderer,
						InitialWidth:  w,
						InitialHeight: h,
					},
					tea.WithContext(sessCtx),
					tea.WithInput(ch),
					tea.WithOutput(out),
					tea.WithoutSignalHandler(),
					tea.WithEnvironment([]string{"TERM=" + tName, "COLORTERM=truecolor"}),
				)

				mu.Lock()
				prog = p
				curW, curH := cols, rows
				mu.Unlock()
				if curW != w || curH != h {
					p.Send(tea.WindowSizeMsg{Width: curW, Height: curH})
				}

				_, runErr := p.Run()
				if runErr != nil && !errors.Is(runErr, tea.ErrProgramKilled) {
					g.cfg.Logger.Debug("ssh tui ended with error", "user", sshUser, "err", runErr)
				}
				sendExitStatus(ch, 0)
			}()

		default:
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		}
	}
}

func sanitizeNick(raw string) string {
	var b strings.Builder
	for i := 0; i < len(raw) && b.Len() < 30; i++ {
		c := raw[i]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		isSpecial := (c >= '[' && c <= '`') || (c >= '{' && c <= '}')
		isDigit := c >= '0' && c <= '9'
		if b.Len() == 0 {
			if isLetter || isSpecial {
				b.WriteByte(c)
			} else if isDigit {
				b.WriteByte('_')
				b.WriteByte(c)
			}
		} else if isLetter || isSpecial || isDigit || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	nick := b.String()
	if !protocol.IsValidNick(nick) {
		return "guest"
	}
	return nick
}
