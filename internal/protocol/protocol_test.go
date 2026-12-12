package protocol

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestParseMessage(t *testing.T) {
	tests := []struct {
		name    string
		line    string
		want    Message
		wantErr error
	}{
		{
			name: "simple command no params",
			line: "QUIT\r\n",
			want: Message{Command: "QUIT"},
		},
		{
			name: "lowercase command uppercased",
			line: "nick alice\n",
			want: Message{Command: "NICK", Params: []string{"alice"}},
		},
		{
			name: "prefix and trailing spaces",
			line: ":alice!user@host PRIVMSG #general :hello world!\r\n",
			want: Message{
				Prefix:  "alice!user@host",
				Command: "PRIVMSG",
				Params:  []string{"#general", "hello world!"},
			},
		},
		{
			name: "empty trailing param preserved",
			line: "TOPIC #general :\r\n",
			want: Message{
				Command: "TOPIC",
				Params:  []string{"#general", ""},
			},
		},
		{
			name: "trailing param starting with colon",
			line: "PRIVMSG bob ::-) hi\r\n",
			want: Message{
				Command: "PRIVMSG",
				Params:  []string{"bob", ":-) hi"},
			},
		},
		{
			name: "multiple spaces between tokens",
			line: ":srv   001   alice   :Welcome to IRC  ",
			want: Message{
				Prefix:  "srv",
				Command: "001",
				Params:  []string{"alice", "Welcome to IRC  "},
			},
		},
		{
			name:    "empty line",
			line:    "\r\n",
			wantErr: ErrEmptyMessage,
		},
		{
			name:    "spaces only",
			line:    "   \r\n",
			wantErr: ErrEmptyMessage,
		},
		{
			name:    "prefix only",
			line:    ":srv\r\n",
			wantErr: ErrMalformedMessage,
		},
		{
			name:    "empty prefix",
			line:    ": PING\r\n",
			wantErr: ErrMalformedMessage,
		},
		{
			name:    "embedded CR",
			line:    "PRIVMSG #a :hi\rthere\r\n",
			wantErr: ErrMalformedMessage,
		},
		{
			name:    "exceeds max length",
			line:    strings.Repeat("a", MaxMessageLength+1),
			wantErr: ErrLineTooLong,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseMessage(tc.line)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ParseMessage() error = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseMessage() unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ParseMessage() = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestMessageStringAndRoundTrip(t *testing.T) {
	cases := []Message{
		{Command: "PING", Params: []string{"token"}},
		{Prefix: "alice!a@h", Command: "PRIVMSG", Params: []string{"#go", "hello world"}},
		{Command: "TOPIC", Params: []string{"#go", ""}},
		{Command: "PRIVMSG", Params: []string{"bob", ":colon"}},
		{Prefix: "irc.local", Command: RPL_WELCOME, Params: []string{"alice", "Welcome!"}},
	}

	for _, msg := range cases {
		wire := msg.String()
		if !strings.HasSuffix(wire, "\r\n") {
			t.Fatalf("wire %q missing CRLF", wire)
		}
		parsed, err := ParseMessage(wire)
		if err != nil {
			t.Fatalf("ParseMessage(%q) failed: %v", wire, err)
		}
		if !reflect.DeepEqual(parsed, msg) {
			t.Fatalf("round-trip mismatch: got %#v, want %#v", parsed, msg)
		}
	}
}

func TestMessageCRLFInjectionSanitized(t *testing.T) {
	msg := Message{
		Prefix:  "bad\r\nprefix",
		Command: "privmsg\r\n",
		Params:  []string{"#chan\n", "hello\r\nQUIT :injected"},
	}
	wire := msg.String()
	trimmed := strings.TrimSuffix(wire, "\r\n")
	if strings.ContainsAny(trimmed, "\r\n\x00") {
		t.Fatalf("sanitization failed, wire contains control chars: %q", wire)
	}
}

func TestPrefixHelpers(t *testing.T) {
	nick, user, host := ParsePrefix("alice!ali@127.0.0.1")
	if nick != "alice" || user != "ali" || host != "127.0.0.1" {
		t.Fatalf("unexpected ParsePrefix: %q %q %q", nick, user, host)
	}
	if got := FormatPrefix(nick, user, host); got != "alice!ali@127.0.0.1" {
		t.Fatalf("unexpected FormatPrefix: %q", got)
	}
	if n, u, h := ParsePrefix("irc.local"); n != "irc.local" || u != "" || h != "" {
		t.Fatalf("unexpected server ParsePrefix: %q %q %q", n, u, h)
	}
}

func TestValidators(t *testing.T) {
	validNicks := []string{"alice", "bob_1", "[Guest]", "a-b", "`nick"}
	for _, n := range validNicks {
		if !IsValidNick(n) {
			t.Errorf("IsValidNick(%q) = false, want true", n)
		}
	}
	invalidNicks := []string{"", "1bad", "-bad", "bad nick", "a@b", "a!b", strings.Repeat("x", 31)}
	for _, n := range invalidNicks {
		if IsValidNick(n) {
			t.Errorf("IsValidNick(%q) = true, want false", n)
		}
	}

	validChans := []string{"#general", "&local", "#go-lang_1"}
	for _, c := range validChans {
		if !IsValidChannel(c) {
			t.Errorf("IsValidChannel(%q) = false, want true", c)
		}
	}
	invalidChans := []string{"", "#", "&", "general", "#bad chan", "#a,b", "#a:b", strings.Repeat("#", 51)}
	for _, c := range invalidChans {
		if IsValidChannel(c) {
			t.Errorf("IsValidChannel(%q) = true, want false", c)
		}
	}

	if Normalize("#GoLang") != "#golang" {
		t.Fatalf("unexpected Normalize result")
	}
}

func TestNumericHelper(t *testing.T) {
	m := Numeric("srv.local", RPL_WELCOME, "alice", "Welcome to IRC")
	want := ":srv.local 001 alice :Welcome to IRC\r\n"
	if m.String() != want {
		t.Fatalf("Numeric().String() = %q, want %q", m.String(), want)
	}
	m2 := Numeric("srv.local", ERR_NONICKNAMEGIVEN, "", "No nickname given")
	want2 := ":srv.local 431 * :No nickname given\r\n"
	if m2.String() != want2 {
		t.Fatalf("Numeric().String() = %q, want %q", m2.String(), want2)
	}
}
