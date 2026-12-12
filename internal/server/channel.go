package server

import (
	"sort"
	"strings"
	"time"

	"github.com/isaiah76/irc-over-ssh/internal/protocol"
)

// HistoryEntry stores a recent channel message for replay on JOIN.
type HistoryEntry struct {
	Time   time.Time
	Prefix string
	Text   string
}

// Channel represents an IRC chat channel and its membership/mode state.
// All fields are guarded by Server.mu.
type Channel struct {
	Name        string
	Topic       string
	TopicSetBy  string
	TopicSetAt  time.Time
	Key         string
	InviteOnly  bool
	TopicOpOnly bool
	Members     map[*Session]struct{}
	Operators   map[*Session]struct{}
	Invited     map[string]struct{} // Normalized nicks.
	History     []HistoryEntry
}

func newChannel(name string) *Channel {
	return &Channel{
		Name:        name,
		TopicOpOnly: true,
		Members:     make(map[*Session]struct{}),
		Operators:   make(map[*Session]struct{}),
		Invited:     make(map[string]struct{}),
	}
}

func (ch *Channel) hasMember(sess *Session) bool {
	_, ok := ch.Members[sess]
	return ok
}

func (ch *Channel) isOp(sess *Session) bool {
	_, ok := ch.Operators[sess]
	return ok
}

func (ch *Channel) isInvited(nick string) bool {
	_, ok := ch.Invited[protocol.Normalize(nick)]
	return ok
}

func (ch *Channel) addMember(sess *Session, asOp bool) {
	ch.Members[sess] = struct{}{}
	if asOp {
		ch.Operators[sess] = struct{}{}
	}
	delete(ch.Invited, protocol.Normalize(sess.nick))
}

func (ch *Channel) removeMember(sess *Session) {
	delete(ch.Members, sess)
	delete(ch.Operators, sess)
}

func (ch *Channel) addHistory(entry HistoryEntry, maxEntries int) {
	if maxEntries <= 0 {
		return
	}
	ch.History = append(ch.History, entry)
	if len(ch.History) > maxEntries {
		ch.History = ch.History[len(ch.History)-maxEntries:]
	}
}

func (ch *Channel) modeString() (modes string, args []string) {
	var b strings.Builder
	b.WriteByte('+')
	if ch.TopicOpOnly {
		b.WriteByte('t')
	}
	if ch.InviteOnly {
		b.WriteByte('i')
	}
	if ch.Key != "" {
		b.WriteByte('k')
		args = append(args, ch.Key)
	}
	return b.String(), args
}

func (ch *Channel) sortedNames() []string {
	names := make([]string, 0, len(ch.Members))
	for sess := range ch.Members {
		prefix := ""
		if ch.isOp(sess) {
			prefix = "@"
		}
		names = append(names, prefix+sess.nick)
	}
	sort.Slice(names, func(i, j int) bool {
		ni := strings.TrimPrefix(names[i], "@")
		nj := strings.TrimPrefix(names[j], "@")
		return strings.ToLower(ni) < strings.ToLower(nj)
	})
	return names
}
