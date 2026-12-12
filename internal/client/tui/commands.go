package tui

import "strings"

// SlashCommands lists supported interactive slash commands for help and tab completion.
var SlashCommands = []string{
	"join", "part", "msg", "notice", "me", "nick", "topic",
	"names", "list", "who", "mode", "invite", "kick", "close", "help", "quit",
}

// TabCompleter cycles slash command and channel nick completions across Tab presses.
type TabCompleter struct {
	active     bool
	head       string
	tail       string
	suffix     string
	candidates []string
	index      int
	lastOut    string
}

// Reset clears active completion state.
func (tc *TabCompleter) Reset() {
	tc.active = false
	tc.candidates = nil
	tc.lastOut = ""
}

// Complete completes the token immediately before cursor using SlashCommands or channel members.
func (tc *TabCompleter) Complete(line string, cursor int, members []string) (string, int, bool) {
	if tc.active && line == tc.lastOut && len(tc.candidates) > 0 {
		tc.index = (tc.index + 1) % len(tc.candidates)
		cand := tc.candidates[tc.index]
		out := tc.head + cand + tc.suffix + tc.tail
		tc.lastOut = out
		return out, len([]rune(tc.head + cand + tc.suffix)), true
	}

	runes := []rune(line)
	if cursor < 0 || cursor > len(runes) {
		cursor = len(runes)
	}

	start := cursor
	for start > 0 && runes[start-1] != ' ' && runes[start-1] != '\t' {
		start--
	}

	word := string(runes[start:cursor])
	if word == "" {
		tc.Reset()
		return "", 0, false
	}

	var candidates []string
	var suffix string

	if start == 0 && strings.HasPrefix(word, "/") {
		prefix := strings.ToLower(strings.TrimPrefix(word, "/"))
		for _, cmd := range SlashCommands {
			if strings.HasPrefix(cmd, prefix) {
				candidates = append(candidates, "/"+cmd)
			}
		}
		suffix = " "
	} else {
		prefix := strings.ToLower(word)
		for _, member := range members {
			bare := strings.TrimPrefix(member, "@")
			if strings.HasPrefix(strings.ToLower(bare), prefix) {
				candidates = append(candidates, bare)
			}
		}
		if start == 0 {
			suffix = ": "
		} else {
			suffix = " "
		}
	}

	if len(candidates) == 0 {
		tc.Reset()
		return "", 0, false
	}

	tc.active = true
	tc.head = string(runes[:start])
	tc.tail = string(runes[cursor:])
	tc.suffix = suffix
	tc.candidates = candidates
	tc.index = 0

	out := tc.head + candidates[0] + tc.suffix + tc.tail
	tc.lastOut = out
	return out, len([]rune(tc.head + candidates[0] + tc.suffix)), true
}

// ParseCommand parses a slash command line into command name and arguments.
// Non-slash text returns isCmd=false.
func ParseCommand(input string) (cmd string, args []string, isCmd bool) {
	trimmed := strings.TrimSpace(input)
	if !strings.HasPrefix(trimmed, "/") {
		return "", nil, false
	}
	body := strings.TrimPrefix(trimmed, "/")
	if body == "" {
		return "", nil, false
	}
	parts := strings.Fields(body)
	if len(parts) == 0 {
		return "", nil, false
	}
	return strings.ToLower(parts[0]), parts[1:], true
}

// CommandBody extracts the raw argument substring after "/<cmd> " preserving spaces.
func CommandBody(input string) string {
	trimmed := strings.TrimSpace(input)
	idx := strings.IndexAny(trimmed, " \t")
	if idx == -1 {
		return ""
	}
	return strings.TrimLeft(trimmed[idx+1:], " \t")
}

// HelpLines returns human-readable slash command documentation.
func HelpLines() []string {
	return []string{
		"Commands:",
		"  /join <#chan> [key]         Join a channel",
		"  /part [#chan] [reason]      Leave a channel",
		"  /msg <nick> <text>          Send a direct message",
		"  /notice <target> <text>     Send a NOTICE",
		"  /me <action>                Send an action (/me waves)",
		"  /nick <newnick>             Change nickname",
		"  /topic [new topic]          View or set channel topic",
		"  /names [#chan]              List channel members",
		"  /list                       List active channels",
		"  /who <target>               Query user/channel info",
		"  /mode <flags> [args...]     Change channel modes (op)",
		"  /invite <nick> [#chan]      Invite user to channel",
		"  /kick <nick> [reason]       Kick user from channel (op)",
		"  /close                      Close current DM buffer",
		"  /quit [reason]              Disconnect and exit",
		"Keys: Ctrl+N / Ctrl+P switch buffers | PgUp / PgDn scroll | Ctrl+C quit",
	}
}
