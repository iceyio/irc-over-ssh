package server

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/isaiah76/irc-over-ssh/internal/protocol"
	"github.com/isaiah76/irc-over-ssh/internal/transport"
)

type testConn struct {
	t    *testing.T
	conn *transport.Conn
}

func startTestServer(t *testing.T, cfg Config) *Server {
	t.Helper()
	if cfg.Addr == "" {
		cfg.Addr = "127.0.0.1:0"
	}
	srv, err := New(cfg)
	if err != nil {
		t.Fatalf("New server: %v", err)
	}
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ctx, ln)
	}()

	<-srv.Ready()

	t.Cleanup(func() {
		cancel()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutCancel()
		_ = srv.Shutdown(shutCtx)
		if err := <-errCh; err != nil {
			t.Errorf("server Serve error: %v", err)
		}
	})

	return srv
}

func dialTestClient(t *testing.T, addr string) *testConn {
	t.Helper()
	nc, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	tc := &testConn{t: t, conn: transport.NewConn(nc)}
	t.Cleanup(func() { _ = tc.conn.Close() })
	return tc
}

func (c *testConn) send(cmd string, params ...string) {
	c.t.Helper()
	if err := c.conn.WriteMessage(protocol.Message{Command: cmd, Params: params}, time.Now().Add(2*time.Second)); err != nil {
		c.t.Fatalf("send %s: %v", cmd, err)
	}
}

func (c *testConn) readUntil(pred func(protocol.Message) bool) protocol.Message {
	c.t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		msg, err := c.conn.ReadMessage(deadline)
		if err != nil {
			c.t.Fatalf("readUntil failed: %v", err)
		}
		if pred(msg) {
			return msg
		}
	}
}

func (c *testConn) register(nick, user, pass string) {
	c.t.Helper()
	if pass != "" {
		c.send("PASS", pass)
	}
	c.send("NICK", nick)
	c.send("USER", user, "0", "*", nick+" Real")
	c.readUntil(func(m protocol.Message) bool {
		return m.Command == protocol.RPL_MYINFO
	})
}

func TestRegistrationAndNickLifecycle(t *testing.T) {
	srv := startTestServer(t, Config{})
	addr := srv.Addr().String()

	c1 := dialTestClient(t, addr)
	// Pre-registration commands must fail with 451.
	c1.send("JOIN", "#test")
	errMsg := c1.readUntil(func(m protocol.Message) bool { return m.Command == protocol.ERR_NOTREGISTERED })
	if errMsg.Command != protocol.ERR_NOTREGISTERED {
		t.Fatalf("expected 451, got %#v", errMsg)
	}

	c1.register("alice", "alice", "")

	// Invalid nick and colliding nick.
	c2 := dialTestClient(t, addr)
	c2.send("NICK", "1bad")
	c2.readUntil(func(m protocol.Message) bool { return m.Command == protocol.ERR_ERRONEUSNICKNAME })
	c2.send("NICK", "Alice")
	c2.readUntil(func(m protocol.Message) bool { return m.Command == protocol.ERR_NICKNAMEINUSE })
	c2.register("bob", "bob", "")

	// Both join #general, alice renames to alice2, bob observes NICK.
	c1.send("JOIN", "#general")
	c1.readUntil(func(m protocol.Message) bool { return m.Command == protocol.RPL_ENDOFNAMES })
	c2.send("JOIN", "#general")
	c2.readUntil(func(m protocol.Message) bool { return m.Command == protocol.RPL_ENDOFNAMES })

	c1.send("NICK", "alice2")
	c1.readUntil(func(m protocol.Message) bool { return m.Command == "NICK" && m.Params[0] == "alice2" })
	nickMsg := c2.readUntil(func(m protocol.Message) bool { return m.Command == "NICK" && m.Params[0] == "alice2" })
	if !strings.HasPrefix(nickMsg.Prefix, "alice!") {
		t.Fatalf("unexpected NICK prefix: %q", nickMsg.Prefix)
	}
}

func TestChannelsMessagingTopicAndPart(t *testing.T) {
	srv := startTestServer(t, Config{})
	addr := srv.Addr().String()

	alice := dialTestClient(t, addr)
	bob := dialTestClient(t, addr)
	alice.register("alice", "alice", "")
	bob.register("bob", "bob", "")

	alice.send("JOIN", "#go")
	alice.readUntil(func(m protocol.Message) bool { return m.Command == protocol.RPL_ENDOFNAMES })
	bob.send("JOIN", "#go")
	bob.readUntil(func(m protocol.Message) bool { return m.Command == protocol.RPL_ENDOFNAMES })

	// Alice sets topic (she is op as channel creator).
	alice.send("TOPIC", "#go", "Concurrency in Go")
	topicMsg := bob.readUntil(func(m protocol.Message) bool { return m.Command == "TOPIC" })
	if topicMsg.Params[1] != "Concurrency in Go" {
		t.Fatalf("unexpected topic: %#v", topicMsg)
	}

	// Non-op bob cannot change topic while +t is active.
	bob.send("TOPIC", "#go", "Hacked")
	bob.readUntil(func(m protocol.Message) bool { return m.Command == protocol.ERR_CHANOPRIVSNEEDED })

	// Channel PRIVMSG delivered to bob, DM delivered to alice.
	alice.send("PRIVMSG", "#go", "hi channel")
	chMsg := bob.readUntil(func(m protocol.Message) bool { return m.Command == "PRIVMSG" && m.Params[0] == "#go" })
	if chMsg.Params[1] != "hi channel" {
		t.Fatalf("unexpected channel message: %#v", chMsg)
	}

	bob.send("PRIVMSG", "alice", "secret dm")
	dm := alice.readUntil(func(m protocol.Message) bool { return m.Command == "PRIVMSG" && m.Params[0] == "alice" })
	if dm.Params[1] != "secret dm" {
		t.Fatalf("unexpected DM: %#v", dm)
	}

	// LIST and WHO.
	alice.send("LIST")
	listEntry := alice.readUntil(func(m protocol.Message) bool { return m.Command == protocol.RPL_LIST })
	if listEntry.Params[1] != "#go" || listEntry.Params[2] != "2" {
		t.Fatalf("unexpected LIST entry: %#v", listEntry)
	}
	alice.readUntil(func(m protocol.Message) bool { return m.Command == protocol.RPL_LISTEND })

	alice.send("WHO", "#go")
	alice.readUntil(func(m protocol.Message) bool { return m.Command == protocol.RPL_ENDOFWHO })

	// Both part -> channel removed.
	alice.send("PART", "#go", "bye")
	bob.readUntil(func(m protocol.Message) bool { return m.Command == "PART" })
	bob.send("PART", "#go")
	bob.readUntil(func(m protocol.Message) bool { return m.Command == "PART" })

	srv.mu.RLock()
	numChans := len(srv.channels)
	srv.mu.RUnlock()
	if numChans != 0 {
		t.Fatalf("expected empty channel map after all part, got %d", numChans)
	}
}

func TestModesInviteAndKick(t *testing.T) {
	srv := startTestServer(t, Config{})
	addr := srv.Addr().String()

	op := dialTestClient(t, addr)
	guest := dialTestClient(t, addr)
	op.register("opuser", "op", "")
	guest.register("guest", "guest", "")

	op.send("JOIN", "#vip")
	op.readUntil(func(m protocol.Message) bool { return m.Command == protocol.RPL_ENDOFNAMES })

	op.send("MODE", "#vip", "+ik", "s3cr3t")
	op.readUntil(func(m protocol.Message) bool { return m.Command == "MODE" })

	// Wrong key -> 475.
	guest.send("JOIN", "#vip", "wrong")
	guest.readUntil(func(m protocol.Message) bool { return m.Command == protocol.ERR_BADCHANNELKEY })

	// Right key but +i and not invited -> 473.
	guest.send("JOIN", "#vip", "s3cr3t")
	guest.readUntil(func(m protocol.Message) bool { return m.Command == protocol.ERR_INVITEONLYCHAN })

	// Invite and join.
	op.send("INVITE", "guest", "#vip")
	op.readUntil(func(m protocol.Message) bool { return m.Command == protocol.RPL_INVITING })
	guest.readUntil(func(m protocol.Message) bool { return m.Command == "INVITE" })

	guest.send("JOIN", "#vip", "s3cr3t")
	guest.readUntil(func(m protocol.Message) bool { return m.Command == protocol.RPL_ENDOFNAMES })

	// Grant +o then kick.
	op.send("MODE", "#vip", "+o", "guest")
	guest.readUntil(func(m protocol.Message) bool { return m.Command == "MODE" && strings.Contains(m.Params[1], "+o") })

	op.send("KICK", "#vip", "guest", "cleanup")
	kicked := guest.readUntil(func(m protocol.Message) bool { return m.Command == "KICK" })
	if kicked.Params[1] != "guest" || kicked.Params[2] != "cleanup" {
		t.Fatalf("unexpected KICK: %#v", kicked)
	}
}

func TestAuthSharedPasswordAndUsersFile(t *testing.T) {
	// Shared password.
	srv1 := startTestServer(t, Config{Password: "topsecret"})
	bad := dialTestClient(t, srv1.Addr().String())
	bad.send("PASS", "wrong")
	bad.send("NICK", "u1")
	bad.send("USER", "u1", "0", "*", "User One")
	bad.readUntil(func(m protocol.Message) bool { return m.Command == protocol.ERR_PASSWDMISMATCH })

	good := dialTestClient(t, srv1.Addr().String())
	good.register("u2", "u2", "topsecret")

	// Users file with bcrypt hash.
	hash, err := HashPassword("hunter2")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	usersPath := filepath.Join(t.TempDir(), "users.txt")
	if err := os.WriteFile(usersPath, []byte("# test users\nalice:"+hash+"\n"), 0o600); err != nil {
		t.Fatalf("write users file: %v", err)
	}

	srv2 := startTestServer(t, Config{UsersFile: usersPath})
	uFail := dialTestClient(t, srv2.Addr().String())
	uFail.send("PASS", "badpass")
	uFail.send("NICK", "alice")
	uFail.send("USER", "alice", "0", "*", "Alice")
	uFail.readUntil(func(m protocol.Message) bool { return m.Command == protocol.ERR_PASSWDMISMATCH })

	uOK := dialTestClient(t, srv2.Addr().String())
	uOK.register("alice", "alice", "hunter2")
}

func TestKeepalivePingTimeoutAndDisconnectCleanup(t *testing.T) {
	srv := startTestServer(t, Config{
		PingInterval: 60 * time.Millisecond,
		PingTimeout:  60 * time.Millisecond,
	})
	addr := srv.Addr().String()

	observer := dialTestClient(t, addr)
	observer.register("obs", "obs", "")
	observer.send("JOIN", "#watch")
	observer.readUntil(func(m protocol.Message) bool { return m.Command == protocol.RPL_ENDOFNAMES })

	silent := dialTestClient(t, addr)
	silent.register("silent", "silent", "")
	silent.send("JOIN", "#watch")
	silent.readUntil(func(m protocol.Message) bool { return m.Command == protocol.RPL_ENDOFNAMES })

	// Observer responds to PINGs so it stays connected; silent ignores PING and times out.
	go func() {
		for {
			msg, err := observer.conn.ReadMessage(time.Now().Add(time.Second))
			if err != nil {
				return
			}
			if msg.Command == "PING" && len(msg.Params) > 0 {
				_ = observer.conn.WriteMessage(protocol.Message{Command: "PONG", Params: []string{msg.Params[0]}}, time.Now().Add(time.Second))
			}
			if msg.Command == "QUIT" && strings.HasPrefix(msg.Prefix, "silent!") {
				return
			}
		}
	}()

	// Wait until silent receives PING and then ERROR/EOF.
	silent.readUntil(func(m protocol.Message) bool { return m.Command == "PING" })
	silent.readUntil(func(m protocol.Message) bool { return m.Command == "ERROR" })

	// Nick "silent" should now be released.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		srv.mu.RLock()
		_, exists := srv.nicks["silent"]
		srv.mu.RUnlock()
		if !exists {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("silent nick still registered after ping timeout")
}

func TestConcurrentFanoutStress(t *testing.T) {
	srv := startTestServer(t, Config{})
	addr := srv.Addr().String()

	const numClients = 10
	clients := make([]*testConn, numClients)
	for i := 0; i < numClients; i++ {
		c := dialTestClient(t, addr)
		nick := fmt.Sprintf("user%d", i)
		c.register(nick, nick, "")
		c.send("JOIN", "#stress")
		c.readUntil(func(m protocol.Message) bool { return m.Command == protocol.RPL_ENDOFNAMES })
		clients[i] = c
	}

	var wg sync.WaitGroup
	for i := 0; i < numClients; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			clients[idx].send("PRIVMSG", "#stress", fmt.Sprintf("msg-from-%d", idx))
			seen := 0
			deadline := time.Now().Add(3 * time.Second)
			for seen < numClients-1 {
				msg, err := clients[idx].conn.ReadMessage(deadline)
				if err != nil {
					t.Errorf("client %d read error: %v", idx, err)
					return
				}
				if msg.Command == "PRIVMSG" && msg.Params[0] == "#stress" {
					seen++
				}
			}
		}()
	}
	wg.Wait()
}

func TestPerIPConnectionLimit(t *testing.T) {
	srv := startTestServer(t, Config{MaxConnsPerIP: 2})
	addr := srv.Addr().String()

	c1 := dialTestClient(t, addr)
	c1.register("u1", "u1", "")
	c2 := dialTestClient(t, addr)
	c2.register("u2", "u2", "")

	c3 := dialTestClient(t, addr)
	errMsg := c3.readUntil(func(m protocol.Message) bool { return m.Command == "ERROR" })
	if len(errMsg.Params) == 0 || !strings.Contains(errMsg.Params[0], "Too many connections") {
		t.Fatalf("unexpected ERROR on 3rd IP connection: %#v", errMsg)
	}

	// Closing c1 frees a slot so a new connection succeeds.
	c1.send("QUIT", "bye")
	c1.readUntil(func(m protocol.Message) bool { return m.Command == "ERROR" })
	_ = c1.conn.Close()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		srv.mu.RLock()
		count := srv.ipConns["127.0.0.1"]
		srv.mu.RUnlock()
		if count < 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	c4 := dialTestClient(t, addr)
	c4.register("u4", "u4", "")
}

func TestSessionRateLimitingAndFloodDisconnect(t *testing.T) {
	srv := startTestServer(t, Config{
		RateLimitRate:  5,
		RateLimitBurst: 4,
	})
	addr := srv.Addr().String()

	c := dialTestClient(t, addr)
	c.register("flooder", "flooder", "")
	c.send("JOIN", "#spam")
	c.readUntil(func(m protocol.Message) bool { return m.Command == protocol.RPL_ENDOFNAMES })

	// Exhaust burst + trigger >=10 violations to force "Excess Flood" disconnect.
	for i := 0; i < 20; i++ {
		if err := c.conn.WriteMessage(protocol.Message{
			Command: "PRIVMSG",
			Params:  []string{"#spam", fmt.Sprintf("spam-%d", i)},
		}, time.Now().Add(time.Second)); err != nil {
			break
		}
	}

	var gotNotice, gotFloodError bool
	deadline := time.Now().Add(2 * time.Second)
	for !gotNotice || !gotFloodError {
		msg, err := c.conn.ReadMessage(deadline)
		if err != nil {
			t.Fatalf("read failed before flood disconnect (notice=%v error=%v): %v", gotNotice, gotFloodError, err)
		}
		if msg.Command == "NOTICE" && len(msg.Params) >= 2 && strings.Contains(msg.Params[1], "Rate limit") {
			gotNotice = true
		}
		if msg.Command == "ERROR" && len(msg.Params) >= 1 && strings.Contains(msg.Params[0], "Excess Flood") {
			gotFloodError = true
		}
	}
}

func TestChannelHistoryReplayOnJoin(t *testing.T) {
	srv := startTestServer(t, Config{ChannelHistorySize: 3})
	addr := srv.Addr().String()

	alice := dialTestClient(t, addr)
	alice.register("alice", "alice", "")
	alice.send("JOIN", "#hist")
	alice.readUntil(func(m protocol.Message) bool { return m.Command == protocol.RPL_ENDOFNAMES })

	for i := 1; i <= 4; i++ {
		alice.send("PRIVMSG", "#hist", fmt.Sprintf("msg-%d", i))
	}

	// Ensure server has processed all 4 messages by sending a PING round-trip.
	alice.send("PING", "sync")
	alice.readUntil(func(m protocol.Message) bool { return m.Command == "PONG" })

	bob := dialTestClient(t, addr)
	bob.register("bob", "bob", "")
	bob.send("JOIN", "#hist")
	bob.readUntil(func(m protocol.Message) bool { return m.Command == protocol.RPL_ENDOFNAMES })

	// Should replay only the last 3 messages: msg-2, msg-3, msg-4.
	var replayed []string
	for i := 0; i < 3; i++ {
		msg := bob.readUntil(func(m protocol.Message) bool { return m.Command == "PRIVMSG" && m.Params[0] == "#hist" })
		replayed = append(replayed, msg.Params[1])
	}
	if !strings.Contains(replayed[0], "msg-2") || !strings.Contains(replayed[1], "msg-3") || !strings.Contains(replayed[2], "msg-4") {
		t.Fatalf("unexpected history replay order/content: %#v", replayed)
	}
}
