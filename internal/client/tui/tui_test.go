package tui

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/isaiah76/irc-over-ssh/internal/client"
	"github.com/muesli/termenv"
)

func TestParseCommand(t *testing.T) {
	cmd, args, ok := ParseCommand("hello world")
	if ok || cmd != "" || args != nil {
		t.Fatalf("expected non-command for plain text, got %q %v %v", cmd, args, ok)
	}

	cmd, args, ok = ParseCommand("  /JOIN #go secret ")
	if !ok || cmd != "join" || !reflect.DeepEqual(args, []string{"#go", "secret"}) {
		t.Fatalf("unexpected ParseCommand: %q %v %v", cmd, args, ok)
	}

	if got := CommandBody("/msg alice   hi there"); got != "alice   hi there" {
		t.Fatalf("CommandBody() = %q", got)
	}
}

func TestModelEventsBufferSwitchingAndView(t *testing.T) {
	m := NewModel(Options{
		ServerLabel: "127.0.0.1:6667",
		ViaSSH:      true,
	})

	// Resize to wide terminal.
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m = updated.(Model)

	now := time.Now()
	events := []client.Event{
		client.RegisteredEvent{Nick: "alice", ServerName: "irc.local", Message: "Welcome", Time: now},
		client.JoinEvent{Channel: "#general", Nick: "alice", Time: now},
		client.NamesEvent{Channel: "#general", Names: []string{"@alice", "bob"}, Time: now},
		client.TopicEvent{Channel: "#general", Topic: "Welcome to Go IRC", Time: now},
		client.MessageEvent{Target: "#general", From: "bob", Text: "hello everyone", Time: now},
		// DM arrives while #general is active -> creates DM buffer with unread=1.
		client.MessageEvent{Target: "alice", From: "bob", Text: "psst", Time: now},
		client.NickEvent{OldNick: "bob", NewNick: "bobby", Time: now},
	}

	for _, ev := range events {
		updated, _ = m.Update(ircEventMsg{ev: ev})
		m = updated.(Model)
	}

	if !m.connected || m.nick != "alice" {
		t.Fatalf("unexpected connection/nick state: connected=%v nick=%q", m.connected, m.nick)
	}
	if len(m.buffers) != 3 {
		t.Fatalf("expected 3 buffers ([server], #general, bobby), got %d", len(m.buffers))
	}
	if m.activeBuffer().Name != "#general" {
		t.Fatalf("expected active buffer #general, got %q", m.activeBuffer().Name)
	}

	dmBuf := m.findBuffer("bobby")
	if dmBuf == nil || dmBuf.Unread != 1 {
		t.Fatalf("expected renamed DM buffer 'bobby' with Unread=1, got %#v", dmBuf)
	}

	view := m.View()
	if !strings.Contains(view, "SSH") || !strings.Contains(view, "#general") || !strings.Contains(view, "hello everyone") || !strings.Contains(view, "Users (2)") {
		t.Fatalf("View() missing expected content:\n%s", view)
	}

	// Switch to next buffer (bobby DM) and verify unread cleared.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlN})
	m = updated.(Model)
	if m.activeBuffer().Name != "bobby" || m.activeBuffer().Unread != 0 {
		t.Fatalf("expected active buffer 'bobby' with Unread=0, got %#v", m.activeBuffer())
	}

	// Compact terminal width hides members pane cleanly without panic.
	updated, _ = m.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	m = updated.(Model)
	if compactView := m.View(); compactView == "" {
		t.Fatalf("expected non-empty compact view")
	}

	// Part #general removes channel buffer.
	updated, _ = m.Update(ircEventMsg{ev: client.PartEvent{Channel: "#general", Nick: "alice", Time: now}})
	m = updated.(Model)
	if m.findBuffer("#general") != nil {
		t.Fatalf("expected #general buffer to be removed after self PART")
	}
}

func TestTabCompleterAndKeyTab(t *testing.T) {
	var tc TabCompleter
	members := []string{"@alice", "alex", "bob"}

	// Slash command completion.
	out, pos, ok := tc.Complete("/jo", 3, members)
	if !ok || out != "/join " || pos != len("/join ") {
		t.Fatalf("slash completion = %q pos=%d ok=%v", out, pos, ok)
	}

	// Nick completion at start of line appends ": " and cycles candidates.
	tc.Reset()
	out, _, ok = tc.Complete("al", 2, members)
	if !ok || out != "alice: " {
		t.Fatalf("first nick completion = %q ok=%v", out, ok)
	}
	out, _, ok = tc.Complete(out, len(out), members)
	if !ok || out != "alex: " {
		t.Fatalf("second nick completion = %q ok=%v", out, ok)
	}

	// Mid-line completion appends single space.
	tc.Reset()
	out, _, ok = tc.Complete("hey b", 5, members)
	if !ok || out != "hey bob " {
		t.Fatalf("mid-line completion = %q ok=%v", out, ok)
	}

	// Model KeyTab integration.
	m := NewModel(Options{ServerLabel: "test", InitialWidth: 100, InitialHeight: 24})
	updated, _ := m.Update(ircEventMsg{ev: client.JoinEvent{Channel: "#dev", Nick: "me", Time: time.Now()}})
	m = updated.(Model)
	updated, _ = m.Update(ircEventMsg{ev: client.NamesEvent{Channel: "#dev", Names: members, Time: time.Now()}})
	m = updated.(Model)

	m.input.SetValue("/na")
	m.input.SetCursor(3)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(Model)
	if m.input.Value() != "/names " {
		t.Fatalf("Model KeyTab input = %q, want '/names '", m.input.Value())
	}
}

func TestCustomRendererAndReconnectingEvent(t *testing.T) {
	var buf bytes.Buffer
	r := lipgloss.NewRenderer(&buf)
	r.SetColorProfile(termenv.ANSI256)
	m := NewModel(Options{
		ServerLabel:   "127.0.0.1:6667",
		ViaSSH:        true,
		Renderer:      r,
		InitialWidth:  100,
		InitialHeight: 24,
	})

	updated, _ := m.Update(ircEventMsg{ev: client.ReconnectingEvent{
		Attempt: 2,
		Delay:   2 * time.Second,
		Time:    time.Now(),
	}})
	m = updated.(Model)

	view := m.View()
	if !strings.Contains(view, "reconnecting in 2s (attempt 2)") {
		t.Fatalf("expected reconnecting message in view:\n%s", view)
	}
	if !strings.Contains(view, "\x1b[") {
		t.Fatalf("expected ANSI escape sequences from custom ANSI256 renderer")
	}
}
