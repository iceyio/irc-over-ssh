package client

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/isaiah76/irc-over-ssh/internal/protocol"
	"github.com/isaiah76/irc-over-ssh/internal/transport"
)

// DialFunc dials a network connection to the target IRC server address.
type DialFunc func(ctx context.Context, addr string) (net.Conn, error)

// Config configures a headless IRC Client connection.
type Config struct {
	ServerAddr        string
	Nick              string
	User              string
	RealName          string
	Password          string
	Dial              DialFunc
	WriteTimeout      time.Duration
	EventBuffer       int
	Reconnect         bool
	ReconnectMinDelay time.Duration
	ReconnectMaxDelay time.Duration
}

// Event is implemented by all typed IRC client events.
type Event interface {
	isEvent()
}

type RegisteredEvent struct {
	Nick       string
	ServerName string
	Message    string
	Time       time.Time
}

type MessageEvent struct {
	Target   string
	From     string
	Text     string
	IsNotice bool
	IsAction bool
	Time     time.Time
}

type JoinEvent struct {
	Channel string
	Nick    string
	Time    time.Time
}

type PartEvent struct {
	Channel string
	Nick    string
	Reason  string
	Time    time.Time
}

type QuitEvent struct {
	Nick   string
	Reason string
	Time   time.Time
}

type NickEvent struct {
	OldNick string
	NewNick string
	Time    time.Time
}

type TopicEvent struct {
	Channel string
	SetBy   string
	Topic   string
	Time    time.Time
}

type NamesEvent struct {
	Channel string
	Names   []string
	Time    time.Time
}

type ListEntryEvent struct {
	Channel string
	Users   string
	Topic   string
	Time    time.Time
}

type ModeEvent struct {
	Channel string
	By      string
	Modes   string
	Args    []string
	Time    time.Time
}

type KickEvent struct {
	Channel string
	Target  string
	By      string
	Reason  string
	Time    time.Time
}

type InviteEvent struct {
	Channel string
	From    string
	To      string
	Time    time.Time
}

type SystemEvent struct {
	Text string
	Time time.Time
}

type ErrorEvent struct {
	Code string
	Text string
	Time time.Time
}

type DisconnectedEvent struct {
	Err  error
	Time time.Time
}

type ReconnectingEvent struct {
	Attempt int
	Delay   time.Duration
	Err     error
	Time    time.Time
}

func (RegisteredEvent) isEvent()   {}
func (MessageEvent) isEvent()      {}
func (JoinEvent) isEvent()         {}
func (PartEvent) isEvent()         {}
func (QuitEvent) isEvent()         {}
func (NickEvent) isEvent()         {}
func (TopicEvent) isEvent()        {}
func (NamesEvent) isEvent()        {}
func (ListEntryEvent) isEvent()    {}
func (ModeEvent) isEvent()         {}
func (KickEvent) isEvent()         {}
func (InviteEvent) isEvent()       {}
func (SystemEvent) isEvent()       {}
func (ErrorEvent) isEvent()        {}
func (DisconnectedEvent) isEvent() {}
func (ReconnectingEvent) isEvent() {}

// Client is a concurrent, UI-agnostic IRC client.
type Client struct {
	cfg  Config
	dial DialFunc

	mu         sync.RWMutex
	activeConn *transport.Conn
	nick       string

	sendCh    chan protocol.Message
	events    chan Event
	done      chan struct{}
	closing   atomic.Bool
	closeOnce sync.Once
	wg        sync.WaitGroup

	pendingNames map[string][]string
}

// Connect dials the IRC server, begins registration, and starts read/write loops.
func Connect(ctx context.Context, cfg Config) (*Client, error) {
	if cfg.ServerAddr == "" {
		return nil, errors.New("client: ServerAddr is required")
	}
	if cfg.Nick == "" {
		return nil, errors.New("client: Nick is required")
	}
	if cfg.User == "" {
		cfg.User = cfg.Nick
	}
	if cfg.RealName == "" {
		cfg.RealName = cfg.Nick
	}
	if cfg.WriteTimeout <= 0 {
		cfg.WriteTimeout = 10 * time.Second
	}
	if cfg.EventBuffer <= 0 {
		cfg.EventBuffer = 256
	}
	if cfg.ReconnectMinDelay <= 0 {
		cfg.ReconnectMinDelay = time.Second
	}
	if cfg.ReconnectMaxDelay <= 0 {
		cfg.ReconnectMaxDelay = 30 * time.Second
	}

	dial := cfg.Dial
	if dial == nil {
		d := net.Dialer{Timeout: 15 * time.Second}
		dial = func(ctx context.Context, addr string) (net.Conn, error) {
			return d.DialContext(ctx, "tcp", addr)
		}
	}

	nc, err := dial(ctx, cfg.ServerAddr)
	if err != nil {
		return nil, err
	}

	c := &Client{
		cfg:          cfg,
		dial:         dial,
		nick:         cfg.Nick,
		sendCh:       make(chan protocol.Message, 128),
		events:       make(chan Event, cfg.EventBuffer),
		done:         make(chan struct{}),
		pendingNames: make(map[string][]string),
	}

	c.wg.Add(1)
	go c.sessionLoop(nc)

	return c, nil
}

// Events returns the channel of typed IRC events. It closes when the connection ends.
func (c *Client) Events() <-chan Event {
	return c.events
}

// Nick returns the client's current nickname.
func (c *Client) Nick() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.nick
}

// SendRaw enqueues an IRC message for transmission.
func (c *Client) SendRaw(msg protocol.Message) error {
	select {
	case <-c.done:
		return errors.New("client: connection closed")
	default:
	}

	select {
	case c.sendCh <- msg:
		return nil
	case <-c.done:
		return errors.New("client: connection closed")
	}
}

func (c *Client) SendPrivMsg(target, text string) error {
	return c.SendRaw(protocol.Message{Command: "PRIVMSG", Params: []string{target, text}})
}

func (c *Client) SendNotice(target, text string) error {
	return c.SendRaw(protocol.Message{Command: "NOTICE", Params: []string{target, text}})
}

func (c *Client) SendAction(target, text string) error {
	return c.SendPrivMsg(target, "\x01ACTION "+text+"\x01")
}

func (c *Client) Join(channel string, key ...string) error {
	params := []string{channel}
	if len(key) > 0 && key[0] != "" {
		params = append(params, key[0])
	}
	return c.SendRaw(protocol.Message{Command: "JOIN", Params: params})
}

func (c *Client) Part(channel string, reason ...string) error {
	params := []string{channel}
	if len(reason) > 0 && reason[0] != "" {
		params = append(params, reason[0])
	}
	return c.SendRaw(protocol.Message{Command: "PART", Params: params})
}

func (c *Client) SetNick(nick string) error {
	return c.SendRaw(protocol.Message{Command: "NICK", Params: []string{nick}})
}

func (c *Client) SetTopic(channel, topic string) error {
	return c.SendRaw(protocol.Message{Command: "TOPIC", Params: []string{channel, topic}})
}

func (c *Client) Names(channel ...string) error {
	return c.SendRaw(protocol.Message{Command: "NAMES", Params: channel})
}

func (c *Client) List(channel ...string) error {
	return c.SendRaw(protocol.Message{Command: "LIST", Params: channel})
}

func (c *Client) Who(target string) error {
	return c.SendRaw(protocol.Message{Command: "WHO", Params: []string{target}})
}

func (c *Client) Mode(target string, args ...string) error {
	params := append([]string{target}, args...)
	return c.SendRaw(protocol.Message{Command: "MODE", Params: params})
}

func (c *Client) Invite(nick, channel string) error {
	return c.SendRaw(protocol.Message{Command: "INVITE", Params: []string{nick, channel}})
}

func (c *Client) Kick(channel, nick string, reason ...string) error {
	params := []string{channel, nick}
	if len(reason) > 0 && reason[0] != "" {
		params = append(params, reason[0])
	}
	return c.SendRaw(protocol.Message{Command: "KICK", Params: params})
}

func (c *Client) Quit(reason string) error {
	c.closing.Store(true)
	if reason == "" {
		reason = "Leaving"
	}
	return c.SendRaw(protocol.Message{Command: "QUIT", Params: []string{reason}})
}

// Close terminates the client connection and waits for background loops to exit.
func (c *Client) Close() error {
	c.closing.Store(true)
	c.closeOnce.Do(func() {
		close(c.done)
	})
	c.mu.RLock()
	conn := c.activeConn
	c.mu.RUnlock()
	var err error
	if conn != nil {
		err = conn.Close()
	}
	c.wg.Wait()
	return err
}

func (c *Client) sessionLoop(initial net.Conn) {
	defer c.wg.Done()
	defer close(c.events)

	nc := initial
	attempt := 0
	var lastErr error

	for {
		if nc != nil {
			tc := transport.NewConn(nc)
			c.mu.Lock()
			c.activeConn = tc
			clear(c.pendingNames)
			c.mu.Unlock()

			var regOK atomic.Bool
			discErr := c.runConnection(tc, &regOK)
			lastErr = discErr

			c.mu.Lock()
			c.activeConn = nil
			c.mu.Unlock()
			_ = tc.Close()

			if regOK.Load() {
				attempt = 0
			}
			nc = nil
		}

		if c.closing.Load() || !c.cfg.Reconnect {
			c.emit(DisconnectedEvent{Err: lastErr, Time: time.Now()})
			return
		}

		select {
		case <-c.done:
			c.emit(DisconnectedEvent{Err: lastErr, Time: time.Now()})
			return
		default:
		}

		delay := c.reconnectDelay(attempt)
		attempt++
		c.emit(ReconnectingEvent{
			Attempt: attempt,
			Delay:   delay,
			Err:     lastErr,
			Time:    time.Now(),
		})

		timer := time.NewTimer(delay)
		select {
		case <-c.done:
			timer.Stop()
			c.emit(DisconnectedEvent{Err: lastErr, Time: time.Now()})
			return
		case <-timer.C:
		}

		if c.closing.Load() {
			c.emit(DisconnectedEvent{Err: lastErr, Time: time.Now()})
			return
		}

		dialCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		go func() {
			select {
			case <-c.done:
				cancel()
			case <-dialCtx.Done():
			}
		}()
		nextConn, err := c.dial(dialCtx, c.cfg.ServerAddr)
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		nc = nextConn
	}
}

func (c *Client) reconnectDelay(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	if attempt > 10 {
		attempt = 10
	}
	delay := c.cfg.ReconnectMinDelay << attempt
	if delay > c.cfg.ReconnectMaxDelay || delay <= 0 {
		delay = c.cfg.ReconnectMaxDelay
	}
	return delay
}

func (c *Client) runConnection(tc *transport.Conn, regOK *atomic.Bool) error {
	connDone := make(chan struct{})
	var closeConnOnce sync.Once
	stopConn := func() {
		closeConnOnce.Do(func() {
			close(connDone)
			_ = tc.Close()
		})
	}

	var loopWG sync.WaitGroup
	loopWG.Add(1)
	go func() {
		defer loopWG.Done()
		defer stopConn()
		for {
			select {
			case <-c.done:
				return
			case <-connDone:
				return
			case msg := <-c.sendCh:
				deadline := time.Now().Add(c.cfg.WriteTimeout)
				if err := tc.WriteMessage(msg, deadline); err != nil {
					return
				}
			}
		}
	}()

	// Send registration handshake directly on this connection before reading.
	if err := c.sendRegistration(tc); err != nil {
		stopConn()
		loopWG.Wait()
		return err
	}

	var discErr error
	for {
		msg, err := tc.ReadMessage(time.Time{})
		if err != nil {
			if errors.Is(err, protocol.ErrEmptyMessage) {
				continue
			}
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				discErr = err
			}
			break
		}
		if msg.Command == protocol.RPL_WELCOME {
			regOK.Store(true)
		}
		c.dispatch(msg)
	}

	stopConn()
	loopWG.Wait()
	return discErr
}

func (c *Client) sendRegistration(tc *transport.Conn) error {
	nick := c.Nick()
	deadline := time.Now().Add(c.cfg.WriteTimeout)
	if c.cfg.Password != "" {
		if err := tc.WriteMessage(protocol.Message{Command: "PASS", Params: []string{c.cfg.Password}}, deadline); err != nil {
			return err
		}
	}
	if err := tc.WriteMessage(protocol.Message{Command: "NICK", Params: []string{nick}}, deadline); err != nil {
		return err
	}
	return tc.WriteMessage(protocol.Message{Command: "USER", Params: []string{c.cfg.User, "0", "*", c.cfg.RealName}}, deadline)
}

func (c *Client) emit(ev Event) {
	select {
	case c.events <- ev:
	default:
		// Drop oldest event if consumer lags, keeping newest state flowing.
		select {
		case <-c.events:
		default:
		}
		select {
		case c.events <- ev:
		default:
		}
	}
}

func (c *Client) dispatch(msg protocol.Message) {
	now := time.Now()
	fromNick, _, _ := protocol.ParsePrefix(msg.Prefix)

	switch msg.Command {
	case "PING":
		if len(msg.Params) > 0 {
			_ = c.SendRaw(protocol.Message{Command: "PONG", Params: []string{msg.Params[0]}})
		}
	case "PONG":
		// Keepalive acknowledgement; no UI noise needed.
	case protocol.RPL_WELCOME:
		nick := c.Nick()
		if len(msg.Params) > 0 && msg.Params[0] != "" {
			nick = msg.Params[0]
			c.mu.Lock()
			c.nick = nick
			c.mu.Unlock()
		}
		welcome := ""
		if len(msg.Params) > 1 {
			welcome = msg.Params[1]
		}
		c.emit(RegisteredEvent{
			Nick:       nick,
			ServerName: msg.Prefix,
			Message:    welcome,
			Time:       now,
		})
	case "PRIVMSG", "NOTICE":
		if len(msg.Params) < 2 {
			return
		}
		text := msg.Params[1]
		isAction := false
		if msg.Command == "PRIVMSG" && strings.HasPrefix(text, "\x01ACTION ") && strings.HasSuffix(text, "\x01") && len(text) > 9 {
			isAction = true
			text = text[len("\x01ACTION ") : len(text)-1]
		}
		c.emit(MessageEvent{
			Target:   msg.Params[0],
			From:     fromNick,
			Text:     text,
			IsNotice: msg.Command == "NOTICE",
			IsAction: isAction,
			Time:     now,
		})
	case "JOIN":
		if len(msg.Params) < 1 {
			return
		}
		c.emit(JoinEvent{Channel: msg.Params[0], Nick: fromNick, Time: now})
	case "PART":
		if len(msg.Params) < 1 {
			return
		}
		reason := ""
		if len(msg.Params) > 1 {
			reason = msg.Params[1]
		}
		c.emit(PartEvent{Channel: msg.Params[0], Nick: fromNick, Reason: reason, Time: now})
	case "QUIT":
		reason := ""
		if len(msg.Params) > 0 {
			reason = msg.Params[0]
		}
		c.emit(QuitEvent{Nick: fromNick, Reason: reason, Time: now})
	case "NICK":
		if len(msg.Params) < 1 {
			return
		}
		newNick := msg.Params[0]
		c.mu.Lock()
		if strings.EqualFold(fromNick, c.nick) {
			c.nick = newNick
		}
		c.mu.Unlock()
		c.emit(NickEvent{OldNick: fromNick, NewNick: newNick, Time: now})
	case "TOPIC":
		if len(msg.Params) < 2 {
			return
		}
		c.emit(TopicEvent{Channel: msg.Params[0], SetBy: fromNick, Topic: msg.Params[1], Time: now})
	case protocol.RPL_TOPIC:
		if len(msg.Params) >= 3 {
			c.emit(TopicEvent{Channel: msg.Params[1], Topic: msg.Params[2], Time: now})
		}
	case protocol.RPL_NOTOPIC:
		if len(msg.Params) >= 2 {
			c.emit(TopicEvent{Channel: msg.Params[1], Topic: "", Time: now})
		}
	case protocol.RPL_NAMREPLY:
		if len(msg.Params) >= 4 {
			chKey := protocol.Normalize(msg.Params[2])
			fields := strings.Fields(msg.Params[3])
			c.pendingNames[chKey] = append(c.pendingNames[chKey], fields...)
		}
	case protocol.RPL_ENDOFNAMES:
		if len(msg.Params) >= 2 {
			chName := msg.Params[1]
			chKey := protocol.Normalize(chName)
			names := c.pendingNames[chKey]
			delete(c.pendingNames, chKey)
			c.emit(NamesEvent{Channel: chName, Names: names, Time: now})
		}
	case protocol.RPL_LIST:
		if len(msg.Params) >= 4 {
			c.emit(ListEntryEvent{Channel: msg.Params[1], Users: msg.Params[2], Topic: msg.Params[3], Time: now})
		}
	case protocol.RPL_LISTEND:
		c.emit(SystemEvent{Text: "End of /LIST", Time: now})
	case protocol.RPL_WHOREPLY:
		if len(msg.Params) >= 7 {
			c.emit(SystemEvent{
				Text: msg.Params[5] + " (" + msg.Params[2] + "@" + msg.Params[3] + ") in " + msg.Params[1] + " [" + msg.Params[6] + "]",
				Time: now,
			})
		}
	case protocol.RPL_CHANNELMODEIS:
		if len(msg.Params) >= 3 {
			c.emit(ModeEvent{Channel: msg.Params[1], Modes: msg.Params[2], Args: msg.Params[3:], Time: now})
		}
	case "MODE":
		if len(msg.Params) >= 2 {
			c.emit(ModeEvent{Channel: msg.Params[0], By: fromNick, Modes: msg.Params[1], Args: msg.Params[2:], Time: now})
		}
	case "KICK":
		if len(msg.Params) >= 2 {
			reason := ""
			if len(msg.Params) > 2 {
				reason = msg.Params[2]
			}
			c.emit(KickEvent{Channel: msg.Params[0], Target: msg.Params[1], By: fromNick, Reason: reason, Time: now})
		}
	case "INVITE":
		if len(msg.Params) >= 2 {
			c.emit(InviteEvent{Channel: msg.Params[1], From: fromNick, To: msg.Params[0], Time: now})
		}
	case protocol.RPL_INVITING:
		if len(msg.Params) >= 3 {
			c.emit(SystemEvent{Text: "Invited " + msg.Params[1] + " to " + msg.Params[2], Time: now})
		}
	case "ERROR":
		text := strings.Join(msg.Params, " ")
		c.emit(ErrorEvent{Code: "ERROR", Text: text, Time: now})
	default:
		if len(msg.Command) == 3 && msg.Command[0] >= '4' && msg.Command[0] <= '5' {
			text := strings.Join(msg.Params, " ")
			if len(msg.Params) > 1 {
				text = strings.Join(msg.Params[1:], " ")
			}
			c.emit(ErrorEvent{Code: msg.Command, Text: text, Time: now})
		} else if len(msg.Params) > 1 {
			c.emit(SystemEvent{Text: strings.Join(msg.Params[1:], " "), Time: now})
		}
	}
}
