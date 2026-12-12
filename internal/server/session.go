package server

import (
	"net"
	"sync"
	"time"

	"github.com/isaiah76/irc-over-ssh/internal/protocol"
	"github.com/isaiah76/irc-over-ssh/internal/transport"
)

// Session represents a connected IRC client and its outbound send queue.
// Protocol state fields (nick, user, channels, etc.) are guarded by Server.mu.
type Session struct {
	id         uint64
	conn       *transport.Conn
	remoteHost string

	nick              string
	user              string
	realName          string
	pass              string
	registered        bool
	lastActivity      time.Time
	pingPending       bool
	pingToken         string
	channels          map[string]*Channel
	limiter           *tokenBucket
	rateViolations    int
	lastRateViolation time.Time
	lastRateNotice    time.Time

	sendCh    chan protocol.Message
	drainCh   chan struct{}
	done      chan struct{}
	drainOnce sync.Once
	closeOnce sync.Once
}

func newSession(id uint64, conn *transport.Conn, sendQueueSize int, rate float64, burst int) *Session {
	host := "unknown"
	if addr := conn.RemoteAddr(); addr != nil {
		h, _, err := net.SplitHostPort(addr.String())
		if err == nil && h != "" {
			host = h
		} else {
			host = addr.String()
		}
	}

	now := time.Now()
	var limiter *tokenBucket
	if rate > 0 {
		limiter = newTokenBucket(rate, burst, now)
	}

	return &Session{
		id:           id,
		conn:         conn,
		remoteHost:   host,
		lastActivity: now,
		channels:     make(map[string]*Channel),
		limiter:      limiter,
		sendCh:       make(chan protocol.Message, sendQueueSize),
		drainCh:      make(chan struct{}),
		done:         make(chan struct{}),
	}
}

// Prefix returns the client's IRC hostmask prefix ("nick!user@host").
func (s *Session) Prefix() string {
	return protocol.FormatPrefix(s.nick, s.user, s.remoteHost)
}

// TrySend enqueues a message without blocking.
// If the send queue is full, the slow client session is closed immediately.
func (s *Session) TrySend(msg protocol.Message) bool {
	select {
	case <-s.done:
		return false
	case <-s.drainCh:
		return false
	default:
	}

	select {
	case s.sendCh <- msg:
		return true
	case <-s.done:
		return false
	case <-s.drainCh:
		return false
	default:
		s.CloseNow()
		return false
	}
}

// CloseAfterFlush signals the write loop to flush queued messages and then close.
func (s *Session) CloseAfterFlush() {
	s.drainOnce.Do(func() {
		close(s.drainCh)
	})
}

// CloseNow immediately closes the session and underlying connection.
func (s *Session) CloseNow() {
	s.closeOnce.Do(func() {
		close(s.done)
		_ = s.conn.Close()
	})
}

func (s *Session) writeLoop(writeTimeout time.Duration) {
	defer s.CloseNow()
	for {
		select {
		case <-s.done:
			return
		case msg := <-s.sendCh:
			if err := s.writeWithTimeout(msg, writeTimeout); err != nil {
				return
			}
		case <-s.drainCh:
			for {
				select {
				case <-s.done:
					return
				case msg := <-s.sendCh:
					if err := s.writeWithTimeout(msg, writeTimeout); err != nil {
						return
					}
				default:
					return
				}
			}
		}
	}
}

func (s *Session) writeWithTimeout(msg protocol.Message, timeout time.Duration) error {
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	return s.conn.WriteMessage(msg, deadline)
}
