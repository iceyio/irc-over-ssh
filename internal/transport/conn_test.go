package transport

import (
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/isaiah76/irc-over-ssh/internal/protocol"
)

func TestConnReadWriteAndPipelining(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	tc1 := NewConn(c1)
	tc2 := NewConn(c2)

	errCh := make(chan error, 1)
	go func() {
		defer close(errCh)
		if err := tc1.WriteMessage(protocol.Message{Command: "NICK", Params: []string{"alice"}}, time.Now().Add(time.Second)); err != nil {
			errCh <- err
			return
		}
		if err := tc1.WriteMessage(protocol.Message{Command: "PRIVMSG", Params: []string{"#go", "hello pipe"}}, time.Now().Add(time.Second)); err != nil {
			errCh <- err
			return
		}
	}()

	m1, err := tc2.ReadMessage(time.Now().Add(time.Second))
	if err != nil {
		t.Fatalf("ReadMessage 1 failed: %v", err)
	}
	if m1.Command != "NICK" || len(m1.Params) != 1 || m1.Params[0] != "alice" {
		t.Fatalf("unexpected m1: %#v", m1)
	}

	m2, err := tc2.ReadMessage(time.Now().Add(time.Second))
	if err != nil {
		t.Fatalf("ReadMessage 2 failed: %v", err)
	}
	if m2.Command != "PRIVMSG" || len(m2.Params) != 2 || m2.Params[1] != "hello pipe" {
		t.Fatalf("unexpected m2: %#v", m2)
	}

	if err := <-errCh; err != nil {
		t.Fatalf("writer failed: %v", err)
	}
}

func TestConnLineTooLong(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	tc := NewConn(c2)

	go func() {
		// Exceed 512 bytes with newline.
		_, _ = c1.Write([]byte("PRIVMSG #a :" + strings.Repeat("x", 600) + "\r\n"))
	}()

	_, err := tc.ReadMessage(time.Now().Add(time.Second))
	if !errors.Is(err, protocol.ErrLineTooLong) {
		t.Fatalf("got err = %v, want ErrLineTooLong", err)
	}

	// Also test line exceeding buffer size (1024 bytes) without newline.
	c3, c4 := net.Pipe()
	defer c3.Close()
	defer c4.Close()
	tc2 := NewConn(c4)

	go func() {
		_, _ = c3.Write([]byte(strings.Repeat("y", 1200)))
	}()

	_, err = tc2.ReadMessage(time.Now().Add(time.Second))
	if !errors.Is(err, protocol.ErrLineTooLong) {
		t.Fatalf("got err = %v, want ErrLineTooLong on buffer full", err)
	}
}

func TestConnEOFAndDeadline(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	tc := NewConn(c2)
	defer tc.Close()

	// Deadline timeout.
	_, err := tc.ReadMessage(time.Now().Add(20 * time.Millisecond))
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("expected timeout error, got %v", err)
	}

	// Clear read deadline and test clean EOF when remote closes.
	_ = c2.SetReadDeadline(time.Time{})
	c3, c4 := net.Pipe()
	tc2 := NewConn(c4)
	defer tc2.Close()

	go func() {
		time.Sleep(15 * time.Millisecond)
		_ = c3.Close()
	}()
	_, err = tc2.ReadMessage(time.Now().Add(time.Second))
	if !errors.Is(err, io.EOF) {
		t.Fatalf("expected io.EOF, got %v", err)
	}
}
