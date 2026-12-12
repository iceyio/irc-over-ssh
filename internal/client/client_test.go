package client

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/isaiah76/irc-over-ssh/internal/server"
)

func startTestServer(t *testing.T, cfg server.Config) string {
	t.Helper()
	srv, err := server.New(cfg)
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

func waitEvent[T Event](t *testing.T, ch <-chan Event, pred func(T) bool) T {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("event channel closed waiting for %T", *new(T))
			}
			if typed, ok := ev.(T); ok && (pred == nil || pred(typed)) {
				return typed
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %T", *new(T))
		}
	}
}

func TestClientConnectJoinMessageNickAndQuit(t *testing.T) {
	addr := startTestServer(t, server.Config{})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	alice, err := Connect(ctx, Config{ServerAddr: addr, Nick: "alice"})
	if err != nil {
		t.Fatalf("Connect alice: %v", err)
	}
	defer alice.Close()
	waitEvent(t, alice.Events(), func(e RegisteredEvent) bool { return e.Nick == "alice" })

	bob, err := Connect(ctx, Config{ServerAddr: addr, Nick: "bob"})
	if err != nil {
		t.Fatalf("Connect bob: %v", err)
	}
	defer bob.Close()
	waitEvent(t, bob.Events(), func(e RegisteredEvent) bool { return e.Nick == "bob" })

	if err := alice.Join("#dev"); err != nil {
		t.Fatalf("alice Join: %v", err)
	}
	waitEvent(t, alice.Events(), func(e NamesEvent) bool { return e.Channel == "#dev" })

	if err := bob.Join("#dev"); err != nil {
		t.Fatalf("bob Join: %v", err)
	}
	waitEvent(t, bob.Events(), func(e NamesEvent) bool { return e.Channel == "#dev" })

	if err := alice.SendPrivMsg("#dev", "hello bob"); err != nil {
		t.Fatalf("alice SendPrivMsg: %v", err)
	}
	msgEv := waitEvent(t, bob.Events(), func(e MessageEvent) bool { return e.Target == "#dev" && e.Text == "hello bob" })
	if msgEv.From != "alice" || msgEv.IsAction {
		t.Fatalf("unexpected MessageEvent: %#v", msgEv)
	}

	if err := bob.SendAction("#dev", "waves"); err != nil {
		t.Fatalf("bob SendAction: %v", err)
	}
	actEv := waitEvent(t, alice.Events(), func(e MessageEvent) bool { return e.IsAction && e.Text == "waves" })
	if actEv.From != "bob" {
		t.Fatalf("unexpected action event: %#v", actEv)
	}

	if err := bob.SendPrivMsg("alice", "dm hi"); err != nil {
		t.Fatalf("bob DM: %v", err)
	}
	dmEv := waitEvent(t, alice.Events(), func(e MessageEvent) bool { return e.Target == "alice" && e.Text == "dm hi" })
	if dmEv.From != "bob" {
		t.Fatalf("unexpected DM event: %#v", dmEv)
	}

	if err := alice.SetNick("alice2"); err != nil {
		t.Fatalf("SetNick: %v", err)
	}
	waitEvent(t, alice.Events(), func(e NickEvent) bool { return e.NewNick == "alice2" })
	if alice.Nick() != "alice2" {
		t.Fatalf("Nick() = %q, want alice2", alice.Nick())
	}

	if err := bob.Quit("done"); err != nil {
		t.Fatalf("bob Quit: %v", err)
	}
	waitEvent(t, bob.Events(), func(e DisconnectedEvent) bool { return true })
}

func TestClientAutoPongKeepalive(t *testing.T) {
	addr := startTestServer(t, server.Config{
		PingInterval: 50 * time.Millisecond,
		PingTimeout:  80 * time.Millisecond,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c, err := Connect(ctx, Config{ServerAddr: addr, Nick: "keeper"})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()
	waitEvent(t, c.Events(), func(e RegisteredEvent) bool { return e.Nick == "keeper" })

	// Stay idle longer than PingInterval + PingTimeout; auto-PONG should keep connection alive.
	select {
	case ev := <-c.Events():
		if _, isDisc := ev.(DisconnectedEvent); isDisc {
			t.Fatalf("client disconnected unexpectedly during keepalive: %#v", ev)
		}
	case <-time.After(220 * time.Millisecond):
	}
}

func TestClientAutoReconnect(t *testing.T) {
	ln1, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln1.Addr().String()

	srv1, err := server.New(server.Config{Addr: addr})
	if err != nil {
		t.Fatalf("server1.New: %v", err)
	}
	ctx1, cancel1 := context.WithCancel(context.Background())
	go func() { _ = srv1.Serve(ctx1, ln1) }()
	<-srv1.Ready()

	connCtx, connCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer connCancel()

	c, err := Connect(connCtx, Config{
		ServerAddr:        addr,
		Nick:              "reconn",
		Reconnect:         true,
		ReconnectMinDelay: 40 * time.Millisecond,
		ReconnectMaxDelay: 120 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()

	waitEvent(t, c.Events(), func(e RegisteredEvent) bool { return e.Nick == "reconn" })

	// Shut down server1 and restart server2 on the same address.
	cancel1()
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = srv1.Shutdown(shutCtx)
	shutCancel()

	waitEvent(t, c.Events(), func(e ReconnectingEvent) bool { return e.Attempt >= 1 })

	ln2, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("re-listen %s: %v", addr, err)
	}
	srv2, err := server.New(server.Config{Addr: addr})
	if err != nil {
		t.Fatalf("server2.New: %v", err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	go func() { _ = srv2.Serve(ctx2, ln2) }()
	<-srv2.Ready()
	defer func() {
		sc, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv2.Shutdown(sc)
	}()

	waitEvent(t, c.Events(), func(e RegisteredEvent) bool { return e.Nick == "reconn" })

	if err := c.Join("#back"); err != nil {
		t.Fatalf("Join after reconnect: %v", err)
	}
	waitEvent(t, c.Events(), func(e NamesEvent) bool { return e.Channel == "#back" })
}
