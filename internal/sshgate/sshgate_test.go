package sshgate

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/isaiah76/irc-over-ssh/internal/server"
	"golang.org/x/crypto/ssh"
)

func generateSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("NewSignerFromKey: %v", err)
	}
	return s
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
		sc, c := context.WithTimeout(context.Background(), 2*time.Second)
		defer c()
		_ = srv.Shutdown(sc)
	})
	return srv.Addr().String()
}

func TestHostKeyAndAuthorizedKeysFiles(t *testing.T) {
	dir := t.TempDir()
	hkPath := filepath.Join(dir, "host_ed25519_key")

	s1, err := LoadOrGenerateHostKey(hkPath)
	if err != nil {
		t.Fatalf("LoadOrGenerateHostKey create: %v", err)
	}
	s2, err := LoadOrGenerateHostKey(hkPath)
	if err != nil {
		t.Fatalf("LoadOrGenerateHostKey reload: %v", err)
	}
	if !bytes.Equal(s1.PublicKey().Marshal(), s2.PublicKey().Marshal()) {
		t.Fatalf("reloaded host key differs from generated key")
	}

	clientSigner := generateSigner(t)
	akPath := filepath.Join(dir, "authorized_keys")
	akLine := string(ssh.MarshalAuthorizedKey(clientSigner.PublicKey()))
	if err := os.WriteFile(akPath, []byte("# comment\n"+akLine), 0o600); err != nil {
		t.Fatalf("write authorized_keys: %v", err)
	}
	keys, err := LoadAuthorizedKeys(akPath)
	if err != nil {
		t.Fatalf("LoadAuthorizedKeys: %v", err)
	}
	if _, ok := keys[string(clientSigner.PublicKey().Marshal())]; !ok {
		t.Fatalf("expected client public key in loaded authorized_keys")
	}
}

func TestSSHNativeGatewaySession(t *testing.T) {
	ircAddr := startTestIRCServer(t)
	hostSigner := generateSigner(t)
	allowedSigner := generateSigner(t)
	deniedSigner := generateSigner(t)

	gw, err := New(Config{
		ListenAddr: "127.0.0.1:0",
		IRCAddr:    ircAddr,
		AutoJoin:   []string{"#general"},
		HostKey:    hostSigner,
		AuthorizedKeys: map[string]struct{}{
			string(allowedSigner.PublicKey().Marshal()): {},
		},
	})
	if err != nil {
		t.Fatalf("sshgate.New: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- gw.Serve(ctx, ln)
	}()
	<-gw.Ready()
	defer func() {
		cancel()
		sc, c := context.WithTimeout(context.Background(), 3*time.Second)
		defer c()
		_ = gw.Shutdown(sc)
		if err := <-errCh; err != nil {
			t.Errorf("gw.Serve error: %v", err)
		}
	}()

	gwAddr := gw.Addr().String()

	// Unauthorized key must be rejected.
	_, err = ssh.Dial("tcp", gwAddr, &ssh.ClientConfig{
		User:            "intruder",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(deniedSigner)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         2 * time.Second,
	})
	if err == nil {
		t.Fatalf("expected unauthorized SSH key to be rejected")
	}

	// Authorized user opens PTY + shell and interacts with the TUI.
	sshClient, err := ssh.Dial("tcp", gwAddr, &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(allowedSigner)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         3 * time.Second,
	})
	if err != nil {
		t.Fatalf("ssh.Dial allowed: %v", err)
	}
	defer sshClient.Close()

	sess, err := sshClient.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer sess.Close()

	stdout, err := sess.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}

	if err := sess.RequestPty("xterm-256color", 30, 100, ssh.TerminalModes{}); err != nil {
		t.Fatalf("RequestPty: %v", err)
	}
	if err := sess.Shell(); err != nil {
		t.Fatalf("Shell: %v", err)
	}

	// Read rendered TUI frames until we observe the IRC over SSH header and #general.
	var capMu sync.Mutex
	var captured strings.Builder
	buf := make([]byte, 4096)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			n, rErr := stdout.Read(buf)
			if n > 0 {
				capMu.Lock()
				captured.Write(buf[:n])
				capMu.Unlock()
			}
			if rErr != nil {
				if rErr != io.EOF {
					// Ignore on teardown.
				}
				return
			}
		}
	}()

	getOutput := func() string {
		capMu.Lock()
		defer capMu.Unlock()
		return captured.String()
	}

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		out := getOutput()
		if strings.Contains(out, "IRC over SSH") && strings.Contains(out, "#general") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if out := getOutput(); !strings.Contains(out, "IRC over SSH") || !strings.Contains(out, "#general") {
		t.Fatalf("did not observe TUI header and #general in SSH PTY output")
	}

	// Trigger window-change and exit cleanly via Ctrl+C.
	if err := sess.WindowChange(36, 120); err != nil {
		t.Fatalf("WindowChange: %v", err)
	}
	_, _ = stdin.Write([]byte{0x03}) // Ctrl+C

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- sess.Wait()
	}()
	select {
	case wErr := <-waitDone:
		if wErr != nil {
			t.Fatalf("sess.Wait() failed: %v", wErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for SSH session exit after Ctrl+C")
	}
	<-readDone
}
