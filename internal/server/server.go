package server

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/isaiah76/irc-over-ssh/internal/protocol"
	"github.com/isaiah76/irc-over-ssh/internal/transport"
)

// Server is a concurrent TCP IRC server managing sessions, channels, and message routing.
type Server struct {
	cfg       Config
	auth      *Authenticator
	createdAt time.Time

	mu       sync.RWMutex
	ln       net.Listener
	addr     net.Addr
	nextID   uint64
	clients  map[uint64]*Session
	nicks    map[string]*Session
	channels map[string]*Channel
	ipConns  map[string]int

	stopOnce  sync.Once
	stopCh    chan struct{}
	readyOnce sync.Once
	readyCh   chan struct{}
	wg        sync.WaitGroup
}

// New initializes a Server with the provided Config.
func New(cfg Config) (*Server, error) {
	cfg = cfg.WithDefaults()

	users := cfg.Users
	if cfg.UsersFile != "" {
		loaded, err := LoadUsersFile(cfg.UsersFile)
		if err != nil {
			return nil, err
		}
		users = loaded
	}

	auth, err := NewAuthenticator(cfg.Password, users)
	if err != nil {
		return nil, err
	}

	return &Server{
		cfg:       cfg,
		auth:      auth,
		createdAt: time.Now(),
		clients:   make(map[uint64]*Session),
		nicks:     make(map[string]*Session),
		channels:  make(map[string]*Channel),
		ipConns:   make(map[string]int),
		stopCh:    make(chan struct{}),
		readyCh:   make(chan struct{}),
	}, nil
}

// Ready returns a channel that is closed once the server listener is bound and accepting.
func (s *Server) Ready() <-chan struct{} {
	return s.readyCh
}

// Addr returns the listener's network address once Serve/ListenAndServe has started.
func (s *Server) Addr() net.Addr {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.addr
}

// ListenAndServe binds cfg.Addr and serves incoming IRC connections until ctx is cancelled or Shutdown is called.
func (s *Server) ListenAndServe(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return err
	}
	return s.Serve(ctx, ln)
}

// Serve accepts and serves IRC connections on ln until ctx is cancelled or Shutdown is called.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	s.mu.Lock()
	select {
	case <-s.stopCh:
		s.mu.Unlock()
		_ = ln.Close()
		return nil
	default:
	}
	s.ln = ln
	s.addr = ln.Addr()
	s.readyOnce.Do(func() { close(s.readyCh) })
	s.mu.Unlock()

	s.cfg.Logger.Info("irc server listening", "addr", ln.Addr().String(), "server", s.cfg.ServerName)

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.keepaliveLoop()
	}()

	ctxDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = s.Shutdown(context.Background())
		case <-s.stopCh:
		}
		close(ctxDone)
	}()

	for {
		nc, err := ln.Accept()
		if err != nil {
			select {
			case <-s.stopCh:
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
		s.acceptConn(nc)
	}
}

func (s *Server) acceptConn(nc net.Conn) {
	conn := transport.NewConn(nc)
	sess := newSession(0, conn, s.cfg.SendQueueSize, s.cfg.RateLimitRate, s.cfg.RateLimitBurst)

	s.mu.Lock()
	if len(s.clients) >= s.cfg.MaxClients {
		s.mu.Unlock()
		_ = conn.WriteMessage(protocol.Message{
			Command: "ERROR",
			Params:  []string{"Server full"},
		}, time.Now().Add(2*time.Second))
		_ = conn.Close()
		return
	}
	if s.cfg.MaxConnsPerIP > 0 && s.ipConns[sess.remoteHost] >= s.cfg.MaxConnsPerIP {
		s.mu.Unlock()
		_ = conn.WriteMessage(protocol.Message{
			Command: "ERROR",
			Params:  []string{"Too many connections from your IP"},
		}, time.Now().Add(2*time.Second))
		_ = conn.Close()
		return
	}

	s.nextID++
	sess.id = s.nextID
	s.clients[sess.id] = sess
	s.ipConns[sess.remoteHost]++
	s.mu.Unlock()

	s.cfg.Logger.Debug("client connected", "id", sess.id, "remote", sess.remoteHost)

	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		sess.writeLoop(s.cfg.WriteTimeout)
	}()
	go func() {
		defer s.wg.Done()
		s.readLoop(sess)
	}()
}

func (s *Server) readLoop(sess *Session) {
	defer func() {
		s.mu.Lock()
		s.disconnectSessionLocked(sess, "Connection closed", false)
		s.mu.Unlock()
		sess.CloseNow()
	}()

	for {
		select {
		case <-sess.done:
			return
		default:
		}

		msg, err := sess.conn.ReadMessage(time.Time{})
		if err != nil {
			if errors.Is(err, protocol.ErrEmptyMessage) {
				continue
			}
			if errors.Is(err, protocol.ErrLineTooLong) || errors.Is(err, protocol.ErrMalformedMessage) {
				s.cfg.Logger.Debug("protocol error from client", "id", sess.id, "err", err)
				continue
			}
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				s.cfg.Logger.Debug("client read error", "id", sess.id, "err", err)
			}
			return
		}

		s.handleMessage(sess, msg)
	}
}

func (s *Server) keepaliveLoop() {
	interval := s.cfg.PingInterval / 2
	if interval > 5*time.Second {
		interval = 5 * time.Second
	}
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-s.stopCh:
			return
		case now := <-ticker.C:
			s.checkKeepalive(now)
		}
	}
}

func (s *Server) checkKeepalive(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, sess := range s.clients {
		idle := now.Sub(sess.lastActivity)
		if sess.pingPending && idle > s.cfg.PingInterval+s.cfg.PingTimeout {
			s.disconnectSessionLocked(sess, "Ping timeout", true)
			continue
		}
		if !sess.pingPending && idle > s.cfg.PingInterval {
			sess.pingPending = true
			sess.pingToken = s.cfg.ServerName
			sess.TrySend(protocol.Message{
				Command: "PING",
				Params:  []string{sess.pingToken},
			})
		}
	}
}

func (s *Server) disconnectSessionLocked(sess *Session, reason string, flush bool) {
	if _, ok := s.clients[sess.id]; !ok {
		return
	}

	if sess.registered {
		s.broadcastPeersLocked(sess, protocol.Message{
			Prefix:  sess.Prefix(),
			Command: "QUIT",
			Params:  []string{reason},
		}, false)
	}

	if flush {
		sess.TrySend(protocol.Message{
			Command: "ERROR",
			Params:  []string{"Closing Link: " + reason},
		})
	}

	s.removeSessionLocked(sess)
	if flush {
		sess.CloseAfterFlush()
	} else {
		sess.CloseNow()
	}
}

func (s *Server) removeSessionLocked(sess *Session) {
	if _, ok := s.clients[sess.id]; ok {
		delete(s.clients, sess.id)
		if count := s.ipConns[sess.remoteHost] - 1; count > 0 {
			s.ipConns[sess.remoteHost] = count
		} else {
			delete(s.ipConns, sess.remoteHost)
		}
	}
	if sess.nick != "" {
		norm := protocol.Normalize(sess.nick)
		if s.nicks[norm] == sess {
			delete(s.nicks, norm)
		}
	}
	for norm, ch := range sess.channels {
		ch.removeMember(sess)
		if len(ch.Members) == 0 {
			delete(s.channels, norm)
		}
	}
	clear(sess.channels)
}

// Shutdown gracefully stops the listener, notifies connected clients, and waits for goroutines to exit.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.stopOnce.Do(func() {
		close(s.stopCh)
	})
	if s.ln != nil {
		_ = s.ln.Close()
	}
	remaining := make([]*Session, 0, len(s.clients))
	for _, sess := range s.clients {
		remaining = append(remaining, sess)
		sess.TrySend(protocol.Message{
			Command: "ERROR",
			Params:  []string{"Server shutting down"},
		})
		s.removeSessionLocked(sess)
		sess.CloseAfterFlush()
	}
	s.mu.Unlock()

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		for _, sess := range remaining {
			sess.CloseNow()
		}
		return ctx.Err()
	}
}
