package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"os/user"
	"strings"
	"syscall"
	"time"

	"github.com/isaiah76/irc-over-ssh/internal/client"
	"github.com/isaiah76/irc-over-ssh/internal/client/tui"
	"github.com/isaiah76/irc-over-ssh/internal/tunnel"
)

func main() {
	defaultNick := "guest"
	if u, err := user.Current(); err == nil && u.Username != "" {
		defaultNick = u.Username
	}

	var (
		serverAddr      = flag.String("server", "127.0.0.1:6667", "IRC server address (relative to SSH host when -ssh is set)")
		nick            = flag.String("nick", defaultNick, "IRC nickname")
		ircUser         = flag.String("user", "", "IRC username (defaults to nick)")
		realName        = flag.String("realname", "", "IRC real name (defaults to nick)")
		pass            = flag.String("pass", "", "IRC server password (or set IRC_PASSWORD)")
		channels        = flag.String("channels", "", "Comma-separated channels to auto-join")
		sshAddr         = flag.String("ssh", "", "SSH bastion/server address (host[:port]) for tunneling")
		sshUser         = flag.String("ssh-user", "", "SSH username (defaults to current OS user)")
		sshKey          = flag.String("ssh-key", "", "Path to SSH private key")
		sshKnownHosts   = flag.String("ssh-known-hosts", "", "Path to SSH known_hosts file (defaults to ~/.ssh/known_hosts)")
		sshInsecureHost = flag.Bool("ssh-insecure-ignore-host-key", false, "Skip SSH host key verification (insecure)")
		forwardOnly     = flag.String("forward-only", "", "Run local SSH port-forwarder on this address (e.g. 127.0.0.1:6667) without launching TUI")
		reconnect       = flag.Bool("reconnect", true, "Automatically reconnect on unexpected disconnect")
	)
	flag.Parse()

	if *pass == "" {
		*pass = os.Getenv("IRC_PASSWORD")
	}

	sshCfg := tunnel.DefaultConfig()
	sshCfg.SSHAddr = *sshAddr
	sshCfg.User = *sshUser
	sshCfg.KeyPath = *sshKey
	sshCfg.KnownHostsPath = *sshKnownHosts
	sshCfg.InsecureIgnoreHostKey = *sshInsecureHost

	if *forwardOnly != "" {
		if *sshAddr == "" {
			fmt.Fprintln(os.Stderr, "error: -forward-only requires -ssh")
			os.Exit(1)
		}
		if err := runForwardOnly(sshCfg, *forwardOnly, *serverAddr); err != nil {
			fmt.Fprintf(os.Stderr, "forwarder error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	var dialFn client.DialFunc
	viaSSH := false
	if *sshAddr != "" {
		viaSSH = true
		dialFn = func(ctx context.Context, addr string) (net.Conn, error) {
			return tunnel.DialContext(ctx, sshCfg, addr)
		}
	}

	connectCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	c, err := client.Connect(connectCtx, client.Config{
		ServerAddr: *serverAddr,
		Nick:       *nick,
		User:       *ircUser,
		RealName:   *realName,
		Password:   *pass,
		Dial:       dialFn,
		Reconnect:  *reconnect,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "connection failed: %v\n", err)
		os.Exit(1)
	}
	defer c.Close()

	var autoJoin []string
	for _, ch := range strings.Split(*channels, ",") {
		ch = strings.TrimSpace(ch)
		if ch != "" {
			autoJoin = append(autoJoin, ch)
		}
	}

	label := *serverAddr
	if viaSSH {
		label = fmt.Sprintf("%s via %s", *serverAddr, *sshAddr)
	}

	if err := tui.Run(tui.Options{
		Client:      c,
		ServerLabel: label,
		ViaSSH:      viaSSH,
		AutoJoin:    autoJoin,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "ui error: %v\n", err)
		os.Exit(1)
	}
}

func runForwardOnly(sshCfg tunnel.Config, localAddr, remoteAddr string) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	fwd, err := tunnel.StartForwarder(ctx, sshCfg, localAddr, remoteAddr)
	if err != nil {
		return err
	}
	defer fwd.Close()

	fmt.Printf("Forwarding %s -> %s via SSH (%s). Press Ctrl+C to stop.\n", fwd.Addr().String(), remoteAddr, sshCfg.SSHAddr)
	<-ctx.Done()
	return nil
}
