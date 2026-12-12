package tui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/isaiah76/irc-over-ssh/internal/client"
	"github.com/isaiah76/irc-over-ssh/internal/protocol"
)

const serverBufferName = "[server]"

// Options configures the terminal IRC client UI.
type Options struct {
	Client        *client.Client
	ServerLabel   string
	ViaSSH        bool
	AutoJoin      []string
	Renderer      *lipgloss.Renderer
	InitialWidth  int
	InitialHeight int
}

type BufferKind int

const (
	BufferServer BufferKind = iota
	BufferChannel
	BufferDM
)

type LineKind int

const (
	LineChat LineKind = iota
	LineAction
	LineNotice
	LineSystem
	LineError
)

type ChatLine struct {
	Time   time.Time
	Kind   LineKind
	Author string
	Text   string
}

type Buffer struct {
	Name    string
	Kind    BufferKind
	Topic   string
	Members []string
	Lines   []ChatLine
	Unread  int
}

type ircEventMsg struct {
	ev client.Event
}

type eventStreamClosedMsg struct{}

// Model is the Bubble Tea state model for the terminal IRC client.
type Model struct {
	client      *client.Client
	serverLabel string
	viaSSH      bool
	autoJoin    []string
	nick        string
	connected   bool

	theme     theme
	completer TabCompleter
	buffers   []*Buffer
	active    int
	viewport  viewport.Model
	input     textinput.Model
	width     int
	height    int
	ready     bool
}

// NewModel constructs a Model for the provided Options.
func NewModel(opts Options) Model {
	ti := textinput.New()
	ti.Placeholder = "Type a message or /help..."
	ti.Focus()
	ti.CharLimit = 440

	nick := "user"
	if opts.Client != nil {
		nick = opts.Client.Nick()
	}

	srvBuf := &Buffer{
		Name: serverBufferName,
		Kind: BufferServer,
		Lines: []ChatLine{{
			Time: time.Now(),
			Kind: LineSystem,
			Text: "Connecting to " + opts.ServerLabel + "...",
		}},
	}

	m := Model{
		client:      opts.Client,
		serverLabel: opts.ServerLabel,
		viaSSH:      opts.ViaSSH,
		autoJoin:    opts.AutoJoin,
		nick:        nick,
		theme:       defaultTheme(opts.Renderer),
		buffers:     []*Buffer{srvBuf},
		active:      0,
		input:       ti,
	}
	if opts.InitialWidth > 0 && opts.InitialHeight > 0 {
		m.width = opts.InitialWidth
		m.height = opts.InitialHeight
		m.resizeLayout()
		m.refreshViewport(true)
	}
	return m
}

// NewProgram constructs a Bubble Tea program without starting it.
func NewProgram(opts Options, teaOpts ...tea.ProgramOption) *tea.Program {
	allOpts := append([]tea.ProgramOption{tea.WithAltScreen()}, teaOpts...)
	return tea.NewProgram(NewModel(opts), allOpts...)
}

// Run starts the interactive Bubble Tea program.
func Run(opts Options, teaOpts ...tea.ProgramOption) error {
	_, err := NewProgram(opts, teaOpts...).Run()
	return err
}

func waitForEvent(ch <-chan client.Event) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return eventStreamClosedMsg{}
		}
		return ircEventMsg{ev: ev}
	}
}

func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{textinput.Blink}
	if m.client != nil {
		cmds = append(cmds, waitForEvent(m.client.Events()))
	}
	return tea.Batch(cmds...)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.resizeLayout()
		m.refreshViewport(true)
		return m, nil

	case ircEventMsg:
		m.handleIRCEvent(msg.ev)
		m.refreshViewport(false)
		if m.client != nil {
			cmds = append(cmds, waitForEvent(m.client.Events()))
		}
		return m, tea.Batch(cmds...)

	case eventStreamClosedMsg:
		m.connected = false
		m.appendLine(serverBufferName, ChatLine{
			Time: time.Now(),
			Kind: LineError,
			Text: "Disconnected from server.",
		})
		m.refreshViewport(false)
		return m, nil

	case tea.KeyMsg:
		if msg.Type != tea.KeyTab {
			m.completer.Reset()
		}
		switch msg.Type {
		case tea.KeyTab:
			if newLine, newPos, ok := m.completer.Complete(m.input.Value(), m.input.Position(), m.activeBuffer().Members); ok {
				m.input.SetValue(newLine)
				m.input.SetCursor(newPos)
			}
			return m, nil

		case tea.KeyCtrlC:
			if m.client != nil {
				_ = m.client.Quit("Leaving")
				_ = m.client.Close()
			}
			return m, tea.Quit

		case tea.KeyCtrlN:
			m.switchBuffer(1)
			return m, nil

		case tea.KeyCtrlP:
			m.switchBuffer(-1)
			return m, nil

		case tea.KeyPgUp, tea.KeyPgDown:
			if m.ready {
				var cmd tea.Cmd
				m.viewport, cmd = m.viewport.Update(msg)
				return m, cmd
			}
			return m, nil

		case tea.KeyEnter:
			text := m.input.Value()
			m.input.SetValue("")
			if strings.TrimSpace(text) != "" {
				if quit := m.handleUserInput(text); quit {
					return m, tea.Quit
				}
				m.refreshViewport(true)
			}
			return m, nil
		}

		// Alt+Up / Alt+Down convenience bindings.
		if msg.Alt {
			switch msg.String() {
			case "alt+down":
				m.switchBuffer(1)
				return m, nil
			case "alt+up":
				m.switchBuffer(-1)
				return m, nil
			}
		}
	}

	var inputCmd tea.Cmd
	m.input, inputCmd = m.input.Update(msg)
	if inputCmd != nil {
		cmds = append(cmds, inputCmd)
	}

	if m.ready {
		var vpCmd tea.Cmd
		m.viewport, vpCmd = m.viewport.Update(msg)
		if vpCmd != nil {
			cmds = append(cmds, vpCmd)
		}
	}

	return m, tea.Batch(cmds...)
}

func (m *Model) handleIRCEvent(ev client.Event) {
	switch e := ev.(type) {
	case client.RegisteredEvent:
		m.connected = true
		m.nick = e.Nick
		m.appendLine(serverBufferName, ChatLine{
			Time: e.Time,
			Kind: LineSystem,
			Text: fmt.Sprintf("Registered as %s (%s)", e.Nick, e.Message),
		})
		if m.client != nil {
			joined := make(map[string]struct{})
			for _, ch := range m.autoJoin {
				ch = strings.TrimSpace(ch)
				if ch != "" {
					key := strings.ToLower(ch)
					if _, seen := joined[key]; !seen {
						joined[key] = struct{}{}
						_ = m.client.Join(ch)
					}
				}
			}
			for _, buf := range m.buffers {
				if buf.Kind == BufferChannel {
					key := strings.ToLower(buf.Name)
					if _, seen := joined[key]; !seen {
						joined[key] = struct{}{}
						_ = m.client.Join(buf.Name)
					}
				}
			}
		}

	case client.MessageEvent:
		isChan := strings.HasPrefix(e.Target, "#") || strings.HasPrefix(e.Target, "&")
		bufName := e.Target
		kind := BufferChannel
		if !isChan {
			kind = BufferDM
			if strings.EqualFold(e.From, m.nick) {
				bufName = e.Target
			} else {
				bufName = e.From
			}
			if bufName == "" {
				bufName = serverBufferName
				kind = BufferServer
			}
		}
		m.ensureBuffer(bufName, kind)
		lk := LineChat
		if e.IsAction {
			lk = LineAction
		} else if e.IsNotice {
			lk = LineNotice
		}
		m.appendLine(bufName, ChatLine{
			Time:   e.Time,
			Kind:   lk,
			Author: e.From,
			Text:   e.Text,
		})

	case client.JoinEvent:
		buf := m.ensureBuffer(e.Channel, BufferChannel)
		m.addMember(buf, e.Nick)
		m.appendLine(e.Channel, ChatLine{
			Time: e.Time,
			Kind: LineSystem,
			Text: fmt.Sprintf("--> %s joined %s", e.Nick, e.Channel),
		})
		if strings.EqualFold(e.Nick, m.nick) {
			m.focusBuffer(e.Channel)
		}

	case client.PartEvent:
		if strings.EqualFold(e.Nick, m.nick) {
			m.removeBuffer(e.Channel)
			m.appendLine(serverBufferName, ChatLine{
				Time: e.Time,
				Kind: LineSystem,
				Text: fmt.Sprintf("Left %s", e.Channel),
			})
			return
		}
		if buf := m.findBuffer(e.Channel); buf != nil {
			m.removeMember(buf, e.Nick)
			txt := fmt.Sprintf("<-- %s left %s", e.Nick, e.Channel)
			if e.Reason != "" {
				txt += " (" + e.Reason + ")"
			}
			m.appendLine(e.Channel, ChatLine{Time: e.Time, Kind: LineSystem, Text: txt})
		}

	case client.QuitEvent:
		txt := fmt.Sprintf("<-- %s quit", e.Nick)
		if e.Reason != "" {
			txt += " (" + e.Reason + ")"
		}
		for _, buf := range m.buffers {
			if buf.Kind == BufferChannel && m.hasMember(buf, e.Nick) {
				m.removeMember(buf, e.Nick)
				m.appendLine(buf.Name, ChatLine{Time: e.Time, Kind: LineSystem, Text: txt})
			}
		}

	case client.NickEvent:
		if strings.EqualFold(e.OldNick, m.nick) {
			m.nick = e.NewNick
			m.appendLine(serverBufferName, ChatLine{
				Time: e.Time,
				Kind: LineSystem,
				Text: fmt.Sprintf("You are now known as %s", e.NewNick),
			})
		}
		for _, buf := range m.buffers {
			if buf.Kind == BufferChannel && m.renameMember(buf, e.OldNick, e.NewNick) {
				m.appendLine(buf.Name, ChatLine{
					Time: e.Time,
					Kind: LineSystem,
					Text: fmt.Sprintf("%s is now known as %s", e.OldNick, e.NewNick),
				})
			} else if buf.Kind == BufferDM && strings.EqualFold(buf.Name, e.OldNick) {
				buf.Name = e.NewNick
			}
		}

	case client.TopicEvent:
		buf := m.ensureBuffer(e.Channel, BufferChannel)
		buf.Topic = e.Topic
		msg := fmt.Sprintf("Topic for %s: %s", e.Channel, e.Topic)
		if e.Topic == "" {
			msg = fmt.Sprintf("Topic for %s cleared", e.Channel)
		}
		if e.SetBy != "" {
			msg = fmt.Sprintf("%s set topic: %s", e.SetBy, e.Topic)
		}
		m.appendLine(e.Channel, ChatLine{Time: e.Time, Kind: LineSystem, Text: msg})

	case client.NamesEvent:
		buf := m.ensureBuffer(e.Channel, BufferChannel)
		buf.Members = append([]string(nil), e.Names...)
		sortMembers(buf.Members)

	case client.ListEntryEvent:
		m.appendLine(serverBufferName, ChatLine{
			Time: e.Time,
			Kind: LineSystem,
			Text: fmt.Sprintf("%s (%s users) - %s", e.Channel, e.Users, e.Topic),
		})

	case client.ModeEvent:
		argsStr := ""
		if len(e.Args) > 0 {
			argsStr = " " + strings.Join(e.Args, " ")
		}
		by := "server"
		if e.By != "" {
			by = e.By
		}
		m.appendLine(e.Channel, ChatLine{
			Time: e.Time,
			Kind: LineSystem,
			Text: fmt.Sprintf("%s sets mode %s%s", by, e.Modes, argsStr),
		})
		if m.client != nil && (strings.Contains(e.Modes, "o")) {
			_ = m.client.Names(e.Channel)
		}

	case client.KickEvent:
		if strings.EqualFold(e.Target, m.nick) {
			m.removeBuffer(e.Channel)
			m.appendLine(serverBufferName, ChatLine{
				Time: e.Time,
				Kind: LineError,
				Text: fmt.Sprintf("You were kicked from %s by %s (%s)", e.Channel, e.By, e.Reason),
			})
			return
		}
		if buf := m.findBuffer(e.Channel); buf != nil {
			m.removeMember(buf, e.Target)
			m.appendLine(e.Channel, ChatLine{
				Time: e.Time,
				Kind: LineSystem,
				Text: fmt.Sprintf("%s kicked %s (%s)", e.By, e.Target, e.Reason),
			})
		}

	case client.InviteEvent:
		m.appendLine(m.activeBuffer().Name, ChatLine{
			Time: e.Time,
			Kind: LineSystem,
			Text: fmt.Sprintf("%s invited you to %s (/join %s)", e.From, e.Channel, e.Channel),
		})

	case client.SystemEvent:
		m.appendLine(serverBufferName, ChatLine{Time: e.Time, Kind: LineSystem, Text: e.Text})

	case client.ErrorEvent:
		target := m.activeBuffer().Name
		text := e.Text
		if e.Code != "" && e.Code != "ERROR" {
			text = fmt.Sprintf("[%s] %s", e.Code, e.Text)
		}
		m.appendLine(target, ChatLine{Time: e.Time, Kind: LineError, Text: text})

	case client.DisconnectedEvent:
		m.connected = false
		txt := "Disconnected from server."
		if e.Err != nil {
			txt = fmt.Sprintf("Disconnected: %v", e.Err)
		}
		m.appendLine(serverBufferName, ChatLine{Time: e.Time, Kind: LineError, Text: txt})

	case client.ReconnectingEvent:
		m.connected = false
		m.appendLine(serverBufferName, ChatLine{
			Time: e.Time,
			Kind: LineSystem,
			Text: fmt.Sprintf("Connection lost; reconnecting in %s (attempt %d)...", e.Delay.Round(time.Millisecond), e.Attempt),
		})
	}
}

func (m *Model) handleUserInput(raw string) (shouldQuit bool) {
	active := m.activeBuffer()

	cmd, args, isCmd := ParseCommand(raw)
	if !isCmd {
		if active.Kind == BufferServer {
			m.appendLine(serverBufferName, ChatLine{
				Time: time.Now(),
				Kind: LineError,
				Text: "Cannot send plain text to [server]. Use /join <#channel> or /msg <nick> <text>.",
			})
			return false
		}
		if m.client != nil {
			_ = m.client.SendPrivMsg(active.Name, raw)
		}
		m.appendLine(active.Name, ChatLine{
			Time:   time.Now(),
			Kind:   LineChat,
			Author: m.nick,
			Text:   raw,
		})
		return false
	}

	switch cmd {
	case "help", "h":
		for _, line := range HelpLines() {
			m.appendLine(active.Name, ChatLine{Time: time.Now(), Kind: LineSystem, Text: line})
		}
	case "join", "j":
		if len(args) < 1 {
			m.appendLine(active.Name, ChatLine{Time: time.Now(), Kind: LineError, Text: "Usage: /join <#channel> [key]"})
			return false
		}
		if m.client != nil {
			_ = m.client.Join(args[0], args[1:]...)
		}
	case "part", "leave":
		target := active.Name
		reason := ""
		if len(args) > 0 && (strings.HasPrefix(args[0], "#") || strings.HasPrefix(args[0], "&")) {
			target = args[0]
			if len(args) > 1 {
				reason = strings.Join(args[1:], " ")
			}
		} else {
			reason = strings.Join(args, " ")
		}
		if !strings.HasPrefix(target, "#") && !strings.HasPrefix(target, "&") {
			m.appendLine(active.Name, ChatLine{Time: time.Now(), Kind: LineError, Text: "Usage: /part [#channel] [reason]"})
			return false
		}
		if m.client != nil {
			_ = m.client.Part(target, reason)
		}
	case "msg", "query":
		if len(args) < 2 {
			m.appendLine(active.Name, ChatLine{Time: time.Now(), Kind: LineError, Text: "Usage: /msg <nick> <text>"})
			return false
		}
		target := args[0]
		body := CommandBody(raw)
		if _, after, ok := strings.Cut(body, " "); ok {
			body = strings.TrimLeft(after, " \t")
		}
		if m.client != nil {
			_ = m.client.SendPrivMsg(target, body)
		}
		if !strings.HasPrefix(target, "#") && !strings.HasPrefix(target, "&") {
			m.ensureBuffer(target, BufferDM)
			m.focusBuffer(target)
		}
		m.appendLine(target, ChatLine{Time: time.Now(), Kind: LineChat, Author: m.nick, Text: body})
	case "notice":
		if len(args) < 2 {
			m.appendLine(active.Name, ChatLine{Time: time.Now(), Kind: LineError, Text: "Usage: /notice <target> <text>"})
			return false
		}
		target := args[0]
		body := CommandBody(raw)
		if _, after, ok := strings.Cut(body, " "); ok {
			body = strings.TrimLeft(after, " \t")
		}
		if m.client != nil {
			_ = m.client.SendNotice(target, body)
		}
		m.appendLine(active.Name, ChatLine{Time: time.Now(), Kind: LineNotice, Author: m.nick, Text: body})
	case "me":
		body := CommandBody(raw)
		if body == "" || active.Kind == BufferServer {
			m.appendLine(active.Name, ChatLine{Time: time.Now(), Kind: LineError, Text: "Usage in a channel/DM: /me <action>"})
			return false
		}
		if m.client != nil {
			_ = m.client.SendAction(active.Name, body)
		}
		m.appendLine(active.Name, ChatLine{Time: time.Now(), Kind: LineAction, Author: m.nick, Text: body})
	case "nick":
		if len(args) < 1 {
			m.appendLine(active.Name, ChatLine{Time: time.Now(), Kind: LineError, Text: "Usage: /nick <newnick>"})
			return false
		}
		if m.client != nil {
			_ = m.client.SetNick(args[0])
		}
	case "topic":
		if active.Kind != BufferChannel {
			m.appendLine(active.Name, ChatLine{Time: time.Now(), Kind: LineError, Text: "/topic must be used in a channel"})
			return false
		}
		if m.client != nil {
			if len(args) == 0 {
				_ = m.client.SendRaw(protocol.Message{Command: "TOPIC", Params: []string{active.Name}})
			} else {
				_ = m.client.SetTopic(active.Name, CommandBody(raw))
			}
		}
	case "names":
		target := active.Name
		if len(args) > 0 {
			target = args[0]
		}
		if m.client != nil {
			if target == serverBufferName {
				_ = m.client.Names()
			} else {
				_ = m.client.Names(target)
			}
		}
	case "list":
		if m.client != nil {
			_ = m.client.List(args...)
		}
	case "who":
		target := active.Name
		if len(args) > 0 {
			target = args[0]
		}
		if m.client != nil && target != serverBufferName {
			_ = m.client.Who(target)
		}
	case "mode":
		if active.Kind != BufferChannel || len(args) < 1 {
			m.appendLine(active.Name, ChatLine{Time: time.Now(), Kind: LineError, Text: "Usage in a channel: /mode <flags> [args...]"})
			return false
		}
		if m.client != nil {
			_ = m.client.Mode(active.Name, args...)
		}
	case "invite":
		if len(args) < 1 {
			m.appendLine(active.Name, ChatLine{Time: time.Now(), Kind: LineError, Text: "Usage: /invite <nick> [#channel]"})
			return false
		}
		chName := active.Name
		if len(args) > 1 {
			chName = args[1]
		}
		if !strings.HasPrefix(chName, "#") && !strings.HasPrefix(chName, "&") {
			m.appendLine(active.Name, ChatLine{Time: time.Now(), Kind: LineError, Text: "Specify a channel for /invite"})
			return false
		}
		if m.client != nil {
			_ = m.client.Invite(args[0], chName)
		}
	case "kick":
		if active.Kind != BufferChannel || len(args) < 1 {
			m.appendLine(active.Name, ChatLine{Time: time.Now(), Kind: LineError, Text: "Usage in a channel: /kick <nick> [reason]"})
			return false
		}
		reason := ""
		if len(args) > 1 {
			reason = strings.Join(args[1:], " ")
		}
		if m.client != nil {
			_ = m.client.Kick(active.Name, args[0], reason)
		}
	case "close":
		if active.Kind == BufferDM {
			m.removeBuffer(active.Name)
		}
	case "quit", "q":
		if m.client != nil {
			_ = m.client.Quit(CommandBody(raw))
			_ = m.client.Close()
		}
		return true
	default:
		m.appendLine(active.Name, ChatLine{Time: time.Now(), Kind: LineError, Text: "Unknown command /" + cmd + " (try /help)"})
	}
	return false
}

func (m *Model) activeBuffer() *Buffer {
	if m.active < 0 || m.active >= len(m.buffers) {
		m.active = 0
	}
	return m.buffers[m.active]
}

func (m *Model) findBuffer(name string) *Buffer {
	for _, b := range m.buffers {
		if strings.EqualFold(b.Name, name) {
			return b
		}
	}
	return nil
}

func (m *Model) ensureBuffer(name string, kind BufferKind) *Buffer {
	if b := m.findBuffer(name); b != nil {
		return b
	}
	b := &Buffer{Name: name, Kind: kind}
	m.buffers = append(m.buffers, b)
	return b
}

func (m *Model) focusBuffer(name string) {
	for i, b := range m.buffers {
		if strings.EqualFold(b.Name, name) {
			m.active = i
			b.Unread = 0
			return
		}
	}
}

func (m *Model) removeBuffer(name string) {
	if strings.EqualFold(name, serverBufferName) {
		return
	}
	for i, b := range m.buffers {
		if strings.EqualFold(b.Name, name) {
			m.buffers = append(m.buffers[:i], m.buffers[i+1:]...)
			if m.active >= len(m.buffers) {
				m.active = len(m.buffers) - 1
			}
			m.buffers[m.active].Unread = 0
			return
		}
	}
}

func (m *Model) switchBuffer(delta int) {
	if len(m.buffers) <= 1 {
		return
	}
	m.active = (m.active + delta + len(m.buffers)) % len(m.buffers)
	m.buffers[m.active].Unread = 0
	m.resizeLayout()
	m.refreshViewport(true)
}

func (m *Model) appendLine(bufName string, line ChatLine) {
	buf := m.findBuffer(bufName)
	if buf == nil {
		buf = m.buffers[0]
	}
	buf.Lines = append(buf.Lines, line)
	const maxHistory = 500
	if len(buf.Lines) > maxHistory {
		buf.Lines = buf.Lines[len(buf.Lines)-maxHistory:]
	}
	if buf != m.activeBuffer() {
		buf.Unread++
	}
}

func (m *Model) addMember(buf *Buffer, nick string) {
	if m.hasMember(buf, nick) {
		return
	}
	buf.Members = append(buf.Members, nick)
	sortMembers(buf.Members)
}

func (m *Model) removeMember(buf *Buffer, nick string) {
	for i, member := range buf.Members {
		if strings.EqualFold(strings.TrimPrefix(member, "@"), nick) {
			buf.Members = append(buf.Members[:i], buf.Members[i+1:]...)
			return
		}
	}
}

func (m *Model) hasMember(buf *Buffer, nick string) bool {
	for _, member := range buf.Members {
		if strings.EqualFold(strings.TrimPrefix(member, "@"), nick) {
			return true
		}
	}
	return false
}

func (m *Model) renameMember(buf *Buffer, oldNick, newNick string) bool {
	for i, member := range buf.Members {
		prefix := ""
		bare := member
		if strings.HasPrefix(member, "@") {
			prefix = "@"
			bare = member[1:]
		}
		if strings.EqualFold(bare, oldNick) {
			buf.Members[i] = prefix + newNick
			sortMembers(buf.Members)
			return true
		}
	}
	return false
}

func sortMembers(members []string) {
	sort.Slice(members, func(i, j int) bool {
		opI := strings.HasPrefix(members[i], "@")
		opJ := strings.HasPrefix(members[j], "@")
		if opI != opJ {
			return opI
		}
		return strings.ToLower(strings.TrimPrefix(members[i], "@")) < strings.ToLower(strings.TrimPrefix(members[j], "@"))
	})
}

func (m *Model) sidebarWidth() int {
	if m.width < 55 {
		return 15
	}
	return 20
}

func (m *Model) membersWidth() int {
	if m.width >= 90 && m.activeBuffer().Kind == BufferChannel {
		return 18
	}
	return 0
}

func (m *Model) resizeLayout() {
	if m.width <= 0 || m.height <= 0 {
		return
	}
	mainHeight := m.height - 4 // header + topic + input border/line
	if mainHeight < 3 {
		mainHeight = 3
	}
	chatWidth := m.width - m.sidebarWidth() - m.membersWidth() - 2
	if chatWidth < 16 {
		chatWidth = 16
	}

	if !m.ready {
		m.viewport = viewport.New(chatWidth, mainHeight)
		m.ready = true
	} else {
		m.viewport.Width = chatWidth
		m.viewport.Height = mainHeight
	}

	inputWidth := m.width - 14
	if inputWidth < 10 {
		inputWidth = 10
	}
	m.input.Width = inputWidth
}

func (m *Model) refreshViewport(forceBottom bool) {
	if !m.ready {
		return
	}
	wasAtBottom := forceBottom || m.viewport.AtBottom()
	buf := m.activeBuffer()
	wrapStyle := m.theme.renderer.NewStyle().Width(m.viewport.Width)

	var rendered []string
	for _, line := range buf.Lines {
		rendered = append(rendered, wrapStyle.Render(m.formatLine(line)))
	}
	m.viewport.SetContent(strings.Join(rendered, "\n"))
	if wasAtBottom {
		m.viewport.GotoBottom()
	}
}

func (m *Model) formatLine(line ChatLine) string {
	ts := m.theme.timestamp.Render(line.Time.Format("15:04"))
	switch line.Kind {
	case LineSystem:
		return ts + " " + m.theme.systemText.Render("* "+line.Text)
	case LineError:
		return ts + " " + m.theme.errorText.Render("! "+line.Text)
	case LineAction:
		return ts + " " + m.theme.actionText.Render("* "+line.Author+" "+line.Text)
	case LineNotice:
		return ts + " " + m.theme.noticeText.Render("-"+line.Author+"- "+line.Text)
	default:
		author := m.theme.nickStyle(line.Author).Render("<" + line.Author + ">")
		return ts + " " + author + " " + line.Text
	}
}

func (m Model) View() string {
	if m.width == 0 || m.height == 0 {
		return "Initializing terminal UI..."
	}

	active := m.activeBuffer()

	// Top header bar.
	badge := m.theme.tcpBadge.Render("TCP")
	if m.viaSSH {
		badge = m.theme.sshBadge.Render("SSH")
	}
	status := "connecting"
	if m.connected {
		status = "connected"
	}
	headerText := fmt.Sprintf(" IRC over SSH | %s | nick: %s | %s ", m.serverLabel, m.nick, status)
	header := lipgloss.JoinHorizontal(lipgloss.Center, badge, m.theme.header.Width(max(0, m.width-lipgloss.Width(badge))).Render(headerText))

	// Topic / buffer bar.
	topicText := active.Name
	if active.Topic != "" {
		topicText += " — " + active.Topic
	}
	topicBar := m.theme.topicBar.Width(m.width).Render(topicText)

	// Sidebar.
	sw := m.sidebarWidth()
	var sideItems []string
	sideItems = append(sideItems, m.theme.paneTitle.Render("Buffers"))
	for i, b := range m.buffers {
		label := b.Name
		if b.Unread > 0 {
			label += m.theme.unreadBadge.Render(fmt.Sprintf(" (%d)", b.Unread))
		}
		if i == m.active {
			sideItems = append(sideItems, m.theme.activeItem.Render("> "+label))
		} else {
			sideItems = append(sideItems, m.theme.inactiveItem.Render("  "+label))
		}
	}
	mainHeight := m.viewport.Height
	sidebar := m.theme.sidebar.Width(sw).Height(mainHeight).Render(strings.Join(sideItems, "\n"))

	// Center viewport.
	center := m.theme.renderer.NewStyle().Width(m.viewport.Width).Height(mainHeight).Padding(0, 1).Render(m.viewport.View())

	// Optional right-hand member list.
	parts := []string{sidebar, center}
	if mw := m.membersWidth(); mw > 0 {
		memberLines := []string{m.theme.paneTitle.Render(fmt.Sprintf("Users (%d)", len(active.Members)))}
		for _, member := range active.Members {
			memberLines = append(memberLines, m.theme.nickStyle(strings.TrimPrefix(member, "@")).Render(member))
		}
		membersPane := m.theme.membersPane.Width(mw).Height(mainHeight).Render(strings.Join(memberLines, "\n"))
		parts = append(parts, membersPane)
	}
	body := lipgloss.JoinHorizontal(lipgloss.Top, parts...)

	// Bottom input bar.
	prompt := fmt.Sprintf("[%s] ", active.Name)
	inputRow := m.theme.inputBox.Width(m.width).Render(prompt + m.input.View())

	return lipgloss.JoinVertical(lipgloss.Left, header, topicBar, body, inputRow)
}
