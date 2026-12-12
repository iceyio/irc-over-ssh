package tui

import "strings"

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
