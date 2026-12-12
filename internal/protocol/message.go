package protocol

import (
	"errors"
	"strings"
)

const (
	// MaxMessageLength is the maximum RFC 1459/2812 IRC message length including CRLF.
	MaxMessageLength = 512
	// MaxParams is the maximum number of command parameters allowed by RFC 1459/2812.
	MaxParams = 15
)

var (
	// ErrEmptyMessage is returned when parsing an empty or whitespace-only IRC line.
	ErrEmptyMessage = errors.New("protocol: empty message")
	// ErrLineTooLong is returned when an IRC line exceeds MaxMessageLength bytes.
	ErrLineTooLong = errors.New("protocol: line exceeds 512 bytes")
	// ErrMalformedMessage is returned when an IRC message cannot be parsed.
	ErrMalformedMessage = errors.New("protocol: malformed message")
)

// Message represents a parsed or outbound IRC protocol message.
type Message struct {
	Prefix  string
	Command string
	Params  []string
}

// ParseMessage parses a single IRC line (with or without trailing CRLF/LF).
func ParseMessage(line string) (Message, error) {
	if len(line) > MaxMessageLength {
		return Message{}, ErrLineTooLong
	}

	line = strings.TrimRight(line, "\r\n")
	if strings.ContainsAny(line, "\r\n\x00") {
		return Message{}, ErrMalformedMessage
	}

	rest := strings.TrimLeft(line, " ")
	if rest == "" {
		return Message{}, ErrEmptyMessage
	}

	var msg Message
	if strings.HasPrefix(rest, ":") {
		idx := strings.IndexByte(rest, ' ')
		if idx == -1 || idx == 1 {
			return Message{}, ErrMalformedMessage
		}
		msg.Prefix = rest[1:idx]
		rest = strings.TrimLeft(rest[idx+1:], " ")
		if rest == "" {
			return Message{}, ErrMalformedMessage
		}
	}

	// Parse command.
	if idx := strings.IndexByte(rest, ' '); idx != -1 {
		msg.Command = strings.ToUpper(rest[:idx])
		rest = strings.TrimLeft(rest[idx+1:], " ")
	} else {
		msg.Command = strings.ToUpper(rest)
		rest = ""
	}
	if msg.Command == "" {
		return Message{}, ErrMalformedMessage
	}

	// Parse parameters up to trailing ':' parameter.
	for rest != "" {
		if len(msg.Params) >= MaxParams {
			return Message{}, ErrMalformedMessage
		}
		if strings.HasPrefix(rest, ":") {
			msg.Params = append(msg.Params, rest[1:])
			break
		}
		if idx := strings.IndexByte(rest, ' '); idx != -1 {
			msg.Params = append(msg.Params, rest[:idx])
			rest = strings.TrimLeft(rest[idx+1:], " ")
		} else {
			msg.Params = append(msg.Params, rest)
			break
		}
	}

	return msg, nil
}

// String formats the message as a wire-ready IRC line ending in CRLF.
// Embedded CR, LF, and NUL bytes are stripped to prevent CRLF injection.
func (m Message) String() string {
	var b strings.Builder
	b.Grow(64)

	if prefix := sanitizeField(m.Prefix); prefix != "" {
		b.WriteByte(':')
		b.WriteString(prefix)
		b.WriteByte(' ')
	}

	b.WriteString(strings.ToUpper(sanitizeField(m.Command)))

	for i, rawParam := range m.Params {
		param := sanitizeField(rawParam)
		b.WriteByte(' ')
		isLast := i == len(m.Params)-1
		if isLast && (param == "" || strings.HasPrefix(param, ":") || strings.ContainsRune(param, ' ')) {
			b.WriteByte(':')
			b.WriteString(param)
		} else {
			b.WriteString(param)
		}
	}

	b.WriteString("\r\n")
	return b.String()
}

// Bytes returns the formatted IRC line as a byte slice.
func (m Message) Bytes() []byte {
	return []byte(m.String())
}

// ParsePrefix splits a prefix of the form "nick!user@host" into its components.
func ParsePrefix(prefix string) (nick, user, host string) {
	if bang := strings.IndexByte(prefix, '!'); bang != -1 {
		nick = prefix[:bang]
		rest := prefix[bang+1:]
		if at := strings.IndexByte(rest, '@'); at != -1 {
			user = rest[:at]
			host = rest[at+1:]
		} else {
			user = rest
		}
		return nick, user, host
	}
	if at := strings.IndexByte(prefix, '@'); at != -1 {
		return prefix[:at], "", prefix[at+1:]
	}
	return prefix, "", ""
}

// FormatPrefix formats nick, user, and host into a standard IRC prefix.
func FormatPrefix(nick, user, host string) string {
	if user == "" && host == "" {
		return nick
	}
	if user == "" {
		return nick + "@" + host
	}
	if host == "" {
		return nick + "!" + user
	}
	return nick + "!" + user + "@" + host
}

func sanitizeField(s string) string {
	if !strings.ContainsAny(s, "\r\n\x00") {
		return s
	}
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == 0 {
			return -1
		}
		return r
	}, s)
}
