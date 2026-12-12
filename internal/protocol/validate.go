package protocol

import "strings"

const (
	maxNickLen    = 30
	maxChannelLen = 50
)

// IsValidNick checks whether s is a valid RFC-compatible IRC nickname.
// First character must be an ASCII letter or special IRC nick symbol ([]\`_^{|}).
// Subsequent characters may also include digits and '-'.
func IsValidNick(s string) bool {
	if len(s) == 0 || len(s) > maxNickLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		isSpecial := (c >= '[' && c <= '`') || (c >= '{' && c <= '}')
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isLetter && !isSpecial {
				return false
			}
		} else {
			if !isLetter && !isSpecial && !isDigit && c != '-' {
				return false
			}
		}
	}
	return true
}

// IsValidChannel checks whether s is a valid IRC channel name starting with '#' or '&'.
func IsValidChannel(s string) bool {
	if len(s) < 2 || len(s) > maxChannelLen {
		return false
	}
	if s[0] != '#' && s[0] != '&' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case ' ', ',', '\a', '\r', '\n', ':', 0:
			return false
		}
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

// Normalize canonicalizes IRC nicknames and channel names for case-insensitive lookup.
func Normalize(s string) string {
	return strings.ToLower(s)
}
