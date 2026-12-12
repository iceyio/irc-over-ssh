package tunnel

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/isaiah76/irc-over-ssh/internal/protocol"
	"github.com/isaiah76/irc-over-ssh/internal/server"
	"github.com/isaiah76/irc-over-ssh/internal/transport"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

type testSSHServer struct {
	addr       string
	hostPubKey ssh.PublicKey
	ln         net.Listener
	wg         sync.WaitGroup
}

func startTestSSHServer(t *testing.T, allowedClientPub ssh.PublicKey) *testSSHServer {
	t.Helper()

	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate host key: %v", err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatalf("host signer: %v", err)
	}

	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if string(key.Marshal()) == string(allowedClientPub.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, fmt.Errorf("unauthorized key")
		},
	}
	cfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ssh listen: %v", err)
	}

	s := &testSSHServer{
		addr:       ln.Addr().String(),
		hostPubKey: hostSigner.PublicKey(),
		ln:         ln,
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			s.wg.Add(1)
			go func(c net.Conn) {
				defer s.wg.Done()
				s.handleConn(c, cfg)
			}(nc)
		}
	}()

	t.Cleanup(func() {
		_ = ln.Close()
		s.wg.Wait()
	})
	return s
}

func (s *testSSHServer) handleConn(nc net.Conn, cfg *ssh.ServerConfig) {
	defer nc.Close()
	sc, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		return
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)

	for newChan := range chans {
		if newChan.ChannelType() != "direct-tcpip" {
			_ = newChan.Reject(ssh.UnknownChannelType, "unsupported channel type")
			continue
		}
		targetAddr, ok := parseDirectTCPIP(newChan.ExtraData())
		if !ok {
			_ = newChan.Reject(ssh.Prohibited, "invalid direct-tcpip payload")
			continue
		}
		targetConn, err := net.DialTimeout("tcp", targetAddr, 2*time.Second)
		if err != nil {
			_ = newChan.Reject(ssh.ConnectionFailed, err.Error())
			continue
		}
		ch, chReqs, err := newChan.Accept()
		if err != nil {
			_ = targetConn.Close()
			continue
		}
		go ssh.DiscardRequests(chReqs)

		go func() {
			defer ch.Close()
			defer targetConn.Close()
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, _ = io.Copy(targetConn, ch)
			}()
			go func() {
				defer wg.Done()
				_, _ = io.Copy(ch, targetConn)
			}()
			wg.Wait()
		}()
	}
}

func parseDirectTCPIP(extra []byte) (string, bool) {
	readStr := func(b []byte) (string, []byte, bool) {
		if len(b) < 4 {
			return "", nil, false
		}
		n := binary.BigEndian.Uint32(b[:4])
		if uint32(len(b)-4) < n {
			return "", nil, false
		}
		return string(b[4 : 4+n]), b[4+n:], true
	}
	host, rest, ok := readStr(extra)
	if !ok || len(rest) < 4 {
		return "", false
	}
	port := binary.BigEndian.Uint32(rest[:4])
	return fmt.Sprintf("%s:%d", host, port), true
}

func generateTestClientKeyFile(t *testing.T) (keyPath string, pub ssh.PublicKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate client key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("client signer: %v", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	keyPath = filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	return keyPath, signer.PublicKey()
}

func writeKnownHostsFile(t *testing.T, addr string, pub ssh.PublicKey) string {
	t.Helper()
	khPath := filepath.Join(t.TempDir(), "known_hosts")
	line := knownhosts.Line([]string{addr}, pub) + "\n"
	if err := os.WriteFile(khPath, []byte(line), 0o600); err != nil {
		t.Fatalf("write known_hosts: %v", err)
	}
	return khPath
}

func startTestIRCServer(t *testing.T) string {
	t.Helper()
	srv, err := server.New(server.Config{Addr: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = srv.Serve(ctx, ln) }()
	<-srv.Ready()
	t.Cleanup(func() {
		cancel()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutCancel()
		_ = srv.Shutdown(shutCtx)
	})
	return srv.Addr().String()
}

func TestE2EIRCOverSSHTunnel(t *testing.T) {
	ircAddr := startTestIRCServer(t)
	keyPath, clientPub := generateTestClientKeyFile(t)
	sshSrv := startTestSSHServer(t, clientPub)
	khPath := writeKnownHostsFile(t, sshSrv.addr, sshSrv.hostPubKey)

	cfg := Config{
		SSHAddr:        sshSrv.addr,
		User:           "alice",
		KeyPath:        keyPath,
		KnownHostsPath: khPath,
		Timeout:        5 * time.Second,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	nc1, err := DialContext(ctx, cfg, ircAddr)
	if err != nil {
		t.Fatalf("DialContext 1: %v", err)
	}
	defer nc1.Close()

	nc2, err := DialContext(ctx, cfg, ircAddr)
	if err != nil {
		t.Fatalf("DialContext 2: %v", err)
	}
	defer nc2.Close()

	c1 := transport.NewConn(nc1)
	c2 := transport.NewConn(nc2)

	register := func(c *transport.Conn, nick string) {
		_ = c.WriteMessage(protocol.Message{Command: "NICK", Params: []string{nick}}, time.Now().Add(time.Second))
		_ = c.WriteMessage(protocol.Message{Command: "USER", Params: []string{nick, "0", "*", nick}}, time.Now().Add(time.Second))
		for {
			m, err := c.ReadMessage(time.Now().Add(2 * time.Second))
			if err != nil {
				t.Fatalf("register %s read: %v", nick, err)
			}
			if m.Command == protocol.RPL_MYINFO {
				break
			}
		}
	}

	register(c1, "alice")
	register(c2, "bob")

	_ = c1.WriteMessage(protocol.Message{Command: "JOIN", Params: []string{"#ssh"}}, time.Now().Add(time.Second))
	_ = c2.WriteMessage(protocol.Message{Command: "JOIN", Params: []string{"#ssh"}}, time.Now().Add(time.Second))

	for {
		m, err := c2.ReadMessage(time.Now().Add(2 * time.Second))
		if err != nil {
			t.Fatalf("c2 join wait: %v", err)
		}
		if m.Command == protocol.RPL_ENDOFNAMES {
			break
		}
	}

	_ = c1.WriteMessage(protocol.Message{Command: "PRIVMSG", Params: []string{"#ssh", "hello over ssh"}}, time.Now().Add(time.Second))
	for {
		m, err := c2.ReadMessage(time.Now().Add(2 * time.Second))
		if err != nil {
			t.Fatalf("c2 msg read: %v", err)
		}
		if m.Command == "PRIVMSG" && len(m.Params) == 2 && m.Params[1] == "hello over ssh" {
			break
		}
	}
}

func TestHostKeyMismatchRejected(t *testing.T) {
	ircAddr := startTestIRCServer(t)
	keyPath, clientPub := generateTestClientKeyFile(t)
	sshSrv := startTestSSHServer(t, clientPub)

	// Generate a different host key for known_hosts.
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	otherSigner, _ := ssh.NewSignerFromKey(otherPriv)
	badKH := writeKnownHostsFile(t, sshSrv.addr, otherSigner.PublicKey())

	cfg := Config{
		SSHAddr:        sshSrv.addr,
		User:           "alice",
		KeyPath:        keyPath,
		KnownHostsPath: badKH,
		Timeout:        3 * time.Second,
	}

	_, err := DialContext(context.Background(), cfg, ircAddr)
	if err == nil {
		t.Fatalf("expected DialContext to fail on host key mismatch")
	}
}

func TestForwarderRoundTrip(t *testing.T) {
	ircAddr := startTestIRCServer(t)
	keyPath, clientPub := generateTestClientKeyFile(t)
	sshSrv := startTestSSHServer(t, clientPub)
	khPath := writeKnownHostsFile(t, sshSrv.addr, sshSrv.hostPubKey)

	cfg := Config{
		SSHAddr:        sshSrv.addr,
		User:           "alice",
		KeyPath:        keyPath,
		KnownHostsPath: khPath,
		Timeout:        5 * time.Second,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	fwd, err := StartForwarder(ctx, cfg, "127.0.0.1:0", ircAddr)
	if err != nil {
		t.Fatalf("StartForwarder: %v", err)
	}
	defer fwd.Close()

	nc, err := net.DialTimeout("tcp", fwd.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial forwarder: %v", err)
	}
	defer nc.Close()

	tc := transport.NewConn(nc)
	_ = tc.WriteMessage(protocol.Message{Command: "PING", Params: []string{"fwdtest"}}, time.Now().Add(time.Second))
	m, err := tc.ReadMessage(time.Now().Add(2 * time.Second))
	if err != nil {
		t.Fatalf("read pong: %v", err)
	}
	if m.Command != "PONG" || len(m.Params) < 2 || m.Params[1] != "fwdtest" {
		t.Fatalf("unexpected reply: %#v", m)
	}
}
