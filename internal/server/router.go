package server

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/isaiah76/irc-over-ssh/internal/protocol"
)

func (s *Server) handleMessage(sess *Session, msg protocol.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clients[sess.id]; !ok {
		return
	}

	now := time.Now()
	sess.lastActivity = now

	if msg.Command != "PING" && msg.Command != "PONG" && msg.Command != "QUIT" && sess.limiter != nil {
		if !sess.limiter.allow(now) {
			sess.rateViolations++
			sess.lastRateViolation = now
			if sess.rateViolations >= 10 {
				s.disconnectSessionLocked(sess, "Excess Flood", true)
				return
			}
			if now.Sub(sess.lastRateNotice) >= 2*time.Second {
				sess.lastRateNotice = now
				target := sess.nick
				if target == "" {
					target = "*"
				}
				sess.TrySend(protocol.Message{
					Prefix:  s.cfg.ServerName,
					Command: "NOTICE",
					Params:  []string{target, "Rate limit exceeded, please slow down"},
				})
			}
			return
		}
		if sess.rateViolations > 0 && now.Sub(sess.lastRateViolation) >= 2*time.Second {
			sess.rateViolations = 0
		}
	}

	switch msg.Command {
	case "PING":
		s.handlePing(sess, msg)
	case "PONG":
		sess.pingPending = false
		sess.pingToken = ""
	case "QUIT":
		reason := "Client Quit"
		if len(msg.Params) > 0 && msg.Params[0] != "" {
			reason = msg.Params[0]
		}
		s.disconnectSessionLocked(sess, "Quit: "+reason, true)
	case "PASS":
		s.handlePass(sess, msg)
	case "NICK":
		s.handleNick(sess, msg)
	case "USER":
		s.handleUser(sess, msg)
	default:
		if !sess.registered {
			s.sendNumeric(sess, protocol.ERR_NOTREGISTERED, "You have not registered")
			return
		}
		switch msg.Command {
		case "JOIN":
			s.handleJoin(sess, msg)
		case "PART":
			s.handlePart(sess, msg)
		case "PRIVMSG":
			s.handlePrivMsg(sess, msg, false)
		case "NOTICE":
			s.handlePrivMsg(sess, msg, true)
		case "TOPIC":
			s.handleTopic(sess, msg)
		case "NAMES":
			s.handleNames(sess, msg)
		case "LIST":
			s.handleList(sess, msg)
		case "WHO":
			s.handleWho(sess, msg)
		case "MODE":
			s.handleMode(sess, msg)
		case "INVITE":
			s.handleInvite(sess, msg)
		case "KICK":
			s.handleKick(sess, msg)
		default:
			s.sendNumeric(sess, protocol.ERR_UNKNOWNCOMMAND, msg.Command, "Unknown command")
		}
	}
}

func (s *Server) sendNumeric(sess *Session, code string, params ...string) {
	target := sess.nick
	if target == "" {
		target = "*"
	}
	sess.TrySend(protocol.Numeric(s.cfg.ServerName, code, target, params...))
}

func (s *Server) handlePing(sess *Session, msg protocol.Message) {
	if len(msg.Params) == 0 || msg.Params[0] == "" {
		s.sendNumeric(sess, protocol.ERR_NEEDMOREPARAMS, "PING", "Not enough parameters")
		return
	}
	sess.TrySend(protocol.Message{
		Prefix:  s.cfg.ServerName,
		Command: "PONG",
		Params:  []string{s.cfg.ServerName, msg.Params[0]},
	})
}

func (s *Server) handlePass(sess *Session, msg protocol.Message) {
	if sess.registered {
		s.sendNumeric(sess, protocol.ERR_ALREADYREGISTRED, "You may not reregister")
		return
	}
	if len(msg.Params) < 1 {
		s.sendNumeric(sess, protocol.ERR_NEEDMOREPARAMS, "PASS", "Not enough parameters")
		return
	}
	sess.pass = msg.Params[0]
}

func (s *Server) handleNick(sess *Session, msg protocol.Message) {
	if len(msg.Params) < 1 || msg.Params[0] == "" {
		s.sendNumeric(sess, protocol.ERR_NONICKNAMEGIVEN, "No nickname given")
		return
	}
	newNick := msg.Params[0]
	if !protocol.IsValidNick(newNick) {
		s.sendNumeric(sess, protocol.ERR_ERRONEUSNICKNAME, newNick, "Erroneous nickname")
		return
	}

	norm := protocol.Normalize(newNick)
	if existing, taken := s.nicks[norm]; taken && existing != sess {
		s.sendNumeric(sess, protocol.ERR_NICKNAMEINUSE, newNick, "Nickname is already in use")
		return
	}

	oldNick := sess.nick
	oldPrefix := sess.Prefix()
	if oldNick != "" {
		delete(s.nicks, protocol.Normalize(oldNick))
	}
	sess.nick = newNick
	s.nicks[norm] = sess

	if !sess.registered {
		s.tryRegisterLocked(sess)
		return
	}

	if oldNick != newNick {
		s.broadcastPeersLocked(sess, protocol.Message{
			Prefix:  oldPrefix,
			Command: "NICK",
			Params:  []string{newNick},
		}, true)
	}
}

func (s *Server) handleUser(sess *Session, msg protocol.Message) {
	if sess.registered {
		s.sendNumeric(sess, protocol.ERR_ALREADYREGISTRED, "You may not reregister")
		return
	}
	if len(msg.Params) < 4 || msg.Params[0] == "" {
		s.sendNumeric(sess, protocol.ERR_NEEDMOREPARAMS, "USER", "Not enough parameters")
		return
	}
	sess.user = msg.Params[0]
	sess.realName = msg.Params[3]
	s.tryRegisterLocked(sess)
}

func (s *Server) tryRegisterLocked(sess *Session) {
	if sess.registered || sess.nick == "" || sess.user == "" {
		return
	}

	if !s.auth.Authenticate(sess.user, sess.pass) {
		s.sendNumeric(sess, protocol.ERR_PASSWDMISMATCH, "Password incorrect")
		sess.TrySend(protocol.Message{
			Command: "ERROR",
			Params:  []string{"Closing Link: Authentication failed"},
		})
		s.removeSessionLocked(sess)
		sess.CloseAfterFlush()
		return
	}

	sess.registered = true
	s.sendNumeric(sess, protocol.RPL_WELCOME, fmt.Sprintf("Welcome to the IRC-over-SSH Network %s", sess.Prefix()))
	s.sendNumeric(sess, protocol.RPL_YOURHOST, fmt.Sprintf("Your host is %s, running irc-over-ssh", s.cfg.ServerName))
	s.sendNumeric(sess, protocol.RPL_CREATED, fmt.Sprintf("This server was created %s", s.createdAt.Format(time.RFC1123)))
	s.sendNumeric(sess, protocol.RPL_MYINFO, s.cfg.ServerName, "irc-over-ssh-1.0", "o", "ikt")
}

func (s *Server) handleJoin(sess *Session, msg protocol.Message) {
	if len(msg.Params) < 1 || msg.Params[0] == "" {
		s.sendNumeric(sess, protocol.ERR_NEEDMOREPARAMS, "JOIN", "Not enough parameters")
		return
	}

	if msg.Params[0] == "0" {
		names := make([]string, 0, len(sess.channels))
		for _, ch := range sess.channels {
			names = append(names, ch.Name)
		}
		sort.Strings(names)
		for _, name := range names {
			s.partChannelLocked(sess, name, "Left all channels")
		}
		return
	}

	rawChannels := strings.Split(msg.Params[0], ",")
	var keys []string
	if len(msg.Params) > 1 {
		keys = strings.Split(msg.Params[1], ",")
	}

	for i, chanName := range rawChannels {
		chanName = strings.TrimSpace(chanName)
		if !protocol.IsValidChannel(chanName) {
			s.sendNumeric(sess, protocol.ERR_NOSUCHCHANNEL, chanName, "No such channel")
			continue
		}

		norm := protocol.Normalize(chanName)
		ch, exists := s.channels[norm]
		if !exists {
			ch = newChannel(chanName)
			s.channels[norm] = ch
		}

		if ch.hasMember(sess) {
			continue
		}

		var providedKey string
		if i < len(keys) {
			providedKey = keys[i]
		}
		if ch.Key != "" && providedKey != ch.Key {
			s.sendNumeric(sess, protocol.ERR_BADCHANNELKEY, ch.Name, "Cannot join channel (+k)")
			continue
		}
		if ch.InviteOnly && !ch.isInvited(sess.nick) {
			s.sendNumeric(sess, protocol.ERR_INVITEONLYCHAN, ch.Name, "Cannot join channel (+i)")
			continue
		}

		isFirst := len(ch.Members) == 0
		ch.addMember(sess, isFirst)
		sess.channels[norm] = ch

		s.broadcastChannelLocked(ch, protocol.Message{
			Prefix:  sess.Prefix(),
			Command: "JOIN",
			Params:  []string{ch.Name},
		}, nil)

		if ch.Topic != "" {
			s.sendNumeric(sess, protocol.RPL_TOPIC, ch.Name, ch.Topic)
		} else {
			s.sendNumeric(sess, protocol.RPL_NOTOPIC, ch.Name, "No topic is set")
		}
		s.sendNamesReplyLocked(sess, ch)
		for _, entry := range ch.History {
			sess.TrySend(protocol.Message{
				Prefix:  entry.Prefix,
				Command: "PRIVMSG",
				Params:  []string{ch.Name, fmt.Sprintf("[%s] %s", entry.Time.Format("15:04"), entry.Text)},
			})
		}
	}
}

func (s *Server) handlePart(sess *Session, msg protocol.Message) {
	if len(msg.Params) < 1 || msg.Params[0] == "" {
		s.sendNumeric(sess, protocol.ERR_NEEDMOREPARAMS, "PART", "Not enough parameters")
		return
	}
	reason := ""
	if len(msg.Params) > 1 {
		reason = msg.Params[1]
	}
	for _, chanName := range strings.Split(msg.Params[0], ",") {
		chanName = strings.TrimSpace(chanName)
		if chanName == "" {
			continue
		}
		s.partChannelLocked(sess, chanName, reason)
	}
}

func (s *Server) partChannelLocked(sess *Session, chanName, reason string) {
	norm := protocol.Normalize(chanName)
	ch, exists := s.channels[norm]
	if !exists {
		s.sendNumeric(sess, protocol.ERR_NOSUCHCHANNEL, chanName, "No such channel")
		return
	}
	if !ch.hasMember(sess) {
		s.sendNumeric(sess, protocol.ERR_NOTONCHANNEL, ch.Name, "You're not on that channel")
		return
	}

	params := []string{ch.Name}
	if reason != "" {
		params = append(params, reason)
	}
	s.broadcastChannelLocked(ch, protocol.Message{
		Prefix:  sess.Prefix(),
		Command: "PART",
		Params:  params,
	}, nil)

	ch.removeMember(sess)
	delete(sess.channels, norm)
	if len(ch.Members) == 0 {
		delete(s.channels, norm)
	}
}

func (s *Server) handlePrivMsg(sess *Session, msg protocol.Message, isNotice bool) {
	cmd := "PRIVMSG"
	if isNotice {
		cmd = "NOTICE"
	}

	if len(msg.Params) < 1 || msg.Params[0] == "" {
		if !isNotice {
			s.sendNumeric(sess, protocol.ERR_NORECIPIENT, fmt.Sprintf("No recipient given (%s)", cmd))
		}
		return
	}
	if len(msg.Params) < 2 || msg.Params[1] == "" {
		if !isNotice {
			s.sendNumeric(sess, protocol.ERR_NOTEXTTOSEND, "No text to send")
		}
		return
	}

	target := msg.Params[0]
	text := msg.Params[1]

	if strings.HasPrefix(target, "#") || strings.HasPrefix(target, "&") {
		ch, exists := s.channels[protocol.Normalize(target)]
		if !exists {
			if !isNotice {
				s.sendNumeric(sess, protocol.ERR_NOSUCHCHANNEL, target, "No such channel")
			}
			return
		}
		if !ch.hasMember(sess) {
			if !isNotice {
				s.sendNumeric(sess, protocol.ERR_CANNOTSENDTOCHAN, ch.Name, "Cannot send to channel")
			}
			return
		}
		s.broadcastChannelLocked(ch, protocol.Message{
			Prefix:  sess.Prefix(),
			Command: cmd,
			Params:  []string{ch.Name, text},
		}, sess)
		if !isNotice && s.cfg.ChannelHistorySize > 0 {
			ch.addHistory(HistoryEntry{
				Time:   time.Now(),
				Prefix: sess.Prefix(),
				Text:   text,
			}, s.cfg.ChannelHistorySize)
		}
		return
	}

	recipient, exists := s.nicks[protocol.Normalize(target)]
	if !exists || !recipient.registered {
		if !isNotice {
			s.sendNumeric(sess, protocol.ERR_NOSUCHNICK, target, "No such nick/channel")
		}
		return
	}
	recipient.TrySend(protocol.Message{
		Prefix:  sess.Prefix(),
		Command: cmd,
		Params:  []string{recipient.nick, text},
	})
}

func (s *Server) handleTopic(sess *Session, msg protocol.Message) {
	if len(msg.Params) < 1 || msg.Params[0] == "" {
		s.sendNumeric(sess, protocol.ERR_NEEDMOREPARAMS, "TOPIC", "Not enough parameters")
		return
	}
	chanName := msg.Params[0]
	ch, exists := s.channels[protocol.Normalize(chanName)]
	if !exists {
		s.sendNumeric(sess, protocol.ERR_NOSUCHCHANNEL, chanName, "No such channel")
		return
	}
	if !ch.hasMember(sess) {
		s.sendNumeric(sess, protocol.ERR_NOTONCHANNEL, ch.Name, "You're not on that channel")
		return
	}

	if len(msg.Params) == 1 {
		if ch.Topic == "" {
			s.sendNumeric(sess, protocol.RPL_NOTOPIC, ch.Name, "No topic is set")
		} else {
			s.sendNumeric(sess, protocol.RPL_TOPIC, ch.Name, ch.Topic)
		}
		return
	}

	if ch.TopicOpOnly && !ch.isOp(sess) {
		s.sendNumeric(sess, protocol.ERR_CHANOPRIVSNEEDED, ch.Name, "You're not channel operator")
		return
	}

	ch.Topic = msg.Params[1]
	ch.TopicSetBy = sess.nick
	ch.TopicSetAt = time.Now()
	s.broadcastChannelLocked(ch, protocol.Message{
		Prefix:  sess.Prefix(),
		Command: "TOPIC",
		Params:  []string{ch.Name, ch.Topic},
	}, nil)
}

func (s *Server) handleNames(sess *Session, msg protocol.Message) {
	if len(msg.Params) == 0 || msg.Params[0] == "" {
		chans := s.sortedChannelsLocked()
		for _, ch := range chans {
			s.sendNamesReplyLocked(sess, ch)
		}
		return
	}

	for _, name := range strings.Split(msg.Params[0], ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		ch, exists := s.channels[protocol.Normalize(name)]
		if !exists {
			s.sendNumeric(sess, protocol.RPL_ENDOFNAMES, name, "End of /NAMES list")
			continue
		}
		s.sendNamesReplyLocked(sess, ch)
	}
}

func (s *Server) sendNamesReplyLocked(sess *Session, ch *Channel) {
	names := ch.sortedNames()
	// Split long lists across multiple 353 lines to respect the 512-byte limit.
	const maxNamesPerLine = 20
	for i := 0; i < len(names); i += maxNamesPerLine {
		end := i + maxNamesPerLine
		if end > len(names) {
			end = len(names)
		}
		s.sendNumeric(sess, protocol.RPL_NAMREPLY, "=", ch.Name, strings.Join(names[i:end], " "))
	}
	s.sendNumeric(sess, protocol.RPL_ENDOFNAMES, ch.Name, "End of /NAMES list")
}

func (s *Server) handleList(sess *Session, msg protocol.Message) {
	s.sendNumeric(sess, protocol.RPL_LISTSTART, "Channel", "Users  Name")
	var filter map[string]struct{}
	if len(msg.Params) > 0 && msg.Params[0] != "" {
		filter = make(map[string]struct{})
		for _, name := range strings.Split(msg.Params[0], ",") {
			filter[protocol.Normalize(strings.TrimSpace(name))] = struct{}{}
		}
	}
	for _, ch := range s.sortedChannelsLocked() {
		if filter != nil {
			if _, ok := filter[protocol.Normalize(ch.Name)]; !ok {
				continue
			}
		}
		s.sendNumeric(sess, protocol.RPL_LIST, ch.Name, strconv.Itoa(len(ch.Members)), ch.Topic)
	}
	s.sendNumeric(sess, protocol.RPL_LISTEND, "End of /LIST")
}

func (s *Server) handleWho(sess *Session, msg protocol.Message) {
	target := "*"
	if len(msg.Params) > 0 && msg.Params[0] != "" {
		target = msg.Params[0]
	}

	if strings.HasPrefix(target, "#") || strings.HasPrefix(target, "&") {
		if ch, exists := s.channels[protocol.Normalize(target)]; exists {
			for m := range ch.Members {
				flags := "H"
				if ch.isOp(m) {
					flags = "H@"
				}
				s.sendNumeric(sess, protocol.RPL_WHOREPLY, ch.Name, m.user, m.remoteHost, s.cfg.ServerName, m.nick, flags, "0 "+m.realName)
			}
		}
	} else if u, exists := s.nicks[protocol.Normalize(target)]; exists && u.registered {
		s.sendNumeric(sess, protocol.RPL_WHOREPLY, "*", u.user, u.remoteHost, s.cfg.ServerName, u.nick, "H", "0 "+u.realName)
	}

	s.sendNumeric(sess, protocol.RPL_ENDOFWHO, target, "End of /WHO list")
}

func (s *Server) handleMode(sess *Session, msg protocol.Message) {
	if len(msg.Params) < 1 || msg.Params[0] == "" {
		s.sendNumeric(sess, protocol.ERR_NEEDMOREPARAMS, "MODE", "Not enough parameters")
		return
	}
	target := msg.Params[0]
	if !strings.HasPrefix(target, "#") && !strings.HasPrefix(target, "&") {
		return
	}

	ch, exists := s.channels[protocol.Normalize(target)]
	if !exists {
		s.sendNumeric(sess, protocol.ERR_NOSUCHCHANNEL, target, "No such channel")
		return
	}

	if len(msg.Params) == 1 {
		modes, args := ch.modeString()
		params := append([]string{ch.Name, modes}, args...)
		s.sendNumeric(sess, protocol.RPL_CHANNELMODEIS, params...)
		return
	}

	if !ch.hasMember(sess) {
		s.sendNumeric(sess, protocol.ERR_NOTONCHANNEL, ch.Name, "You're not on that channel")
		return
	}
	if !ch.isOp(sess) {
		s.sendNumeric(sess, protocol.ERR_CHANOPRIVSNEEDED, ch.Name, "You're not channel operator")
		return
	}

	modeSpec := msg.Params[1]
	argIdx := 2
	adding := true
	var appliedFlags strings.Builder
	var appliedArgs []string
	var lastSign byte

	appendFlag := func(sign byte, flag byte) {
		if lastSign != sign {
			appliedFlags.WriteByte(sign)
			lastSign = sign
		}
		appliedFlags.WriteByte(flag)
	}

	for i := 0; i < len(modeSpec); i++ {
		c := modeSpec[i]
		switch c {
		case '+':
			adding = true
		case '-':
			adding = false
		case 'i':
			ch.InviteOnly = adding
			sign := byte('-')
			if adding {
				sign = '+'
			}
			appendFlag(sign, 'i')
		case 't':
			ch.TopicOpOnly = adding
			sign := byte('-')
			if adding {
				sign = '+'
			}
			appendFlag(sign, 't')
		case 'k':
			if adding {
				if argIdx >= len(msg.Params) {
					s.sendNumeric(sess, protocol.ERR_NEEDMOREPARAMS, "MODE", "Not enough parameters")
					continue
				}
				ch.Key = msg.Params[argIdx]
				argIdx++
				appendFlag('+', 'k')
				appliedArgs = append(appliedArgs, ch.Key)
			} else {
				ch.Key = ""
				appendFlag('-', 'k')
			}
		case 'o':
			if argIdx >= len(msg.Params) {
				s.sendNumeric(sess, protocol.ERR_NEEDMOREPARAMS, "MODE", "Not enough parameters")
				continue
			}
			nickArg := msg.Params[argIdx]
			argIdx++
			targetSess, ok := s.nicks[protocol.Normalize(nickArg)]
			if !ok || !ch.hasMember(targetSess) {
				s.sendNumeric(sess, protocol.ERR_USERNOTINCHANNEL, nickArg, ch.Name, "They aren't on that channel")
				continue
			}
			if adding {
				ch.Operators[targetSess] = struct{}{}
				appendFlag('+', 'o')
			} else {
				delete(ch.Operators, targetSess)
				appendFlag('-', 'o')
			}
			appliedArgs = append(appliedArgs, targetSess.nick)
		}
	}

	if appliedFlags.Len() > 0 {
		outParams := append([]string{ch.Name, appliedFlags.String()}, appliedArgs...)
		s.broadcastChannelLocked(ch, protocol.Message{
			Prefix:  sess.Prefix(),
			Command: "MODE",
			Params:  outParams,
		}, nil)
	}
}

func (s *Server) handleInvite(sess *Session, msg protocol.Message) {
	if len(msg.Params) < 2 {
		s.sendNumeric(sess, protocol.ERR_NEEDMOREPARAMS, "INVITE", "Not enough parameters")
		return
	}
	targetNick := msg.Params[0]
	chanName := msg.Params[1]

	targetSess, ok := s.nicks[protocol.Normalize(targetNick)]
	if !ok || !targetSess.registered {
		s.sendNumeric(sess, protocol.ERR_NOSUCHNICK, targetNick, "No such nick/channel")
		return
	}
	ch, exists := s.channels[protocol.Normalize(chanName)]
	if !exists {
		s.sendNumeric(sess, protocol.ERR_NOSUCHCHANNEL, chanName, "No such channel")
		return
	}
	if !ch.hasMember(sess) {
		s.sendNumeric(sess, protocol.ERR_NOTONCHANNEL, ch.Name, "You're not on that channel")
		return
	}
	if ch.InviteOnly && !ch.isOp(sess) {
		s.sendNumeric(sess, protocol.ERR_CHANOPRIVSNEEDED, ch.Name, "You're not channel operator")
		return
	}
	if ch.hasMember(targetSess) {
		s.sendNumeric(sess, protocol.ERR_USERONCHANNEL, targetSess.nick, ch.Name, "is already on channel")
		return
	}

	ch.Invited[protocol.Normalize(targetSess.nick)] = struct{}{}
	s.sendNumeric(sess, protocol.RPL_INVITING, targetSess.nick, ch.Name)
	targetSess.TrySend(protocol.Message{
		Prefix:  sess.Prefix(),
		Command: "INVITE",
		Params:  []string{targetSess.nick, ch.Name},
	})
}

func (s *Server) handleKick(sess *Session, msg protocol.Message) {
	if len(msg.Params) < 2 {
		s.sendNumeric(sess, protocol.ERR_NEEDMOREPARAMS, "KICK", "Not enough parameters")
		return
	}
	chanName := msg.Params[0]
	targetNick := msg.Params[1]
	reason := sess.nick
	if len(msg.Params) > 2 && msg.Params[2] != "" {
		reason = msg.Params[2]
	}

	ch, exists := s.channels[protocol.Normalize(chanName)]
	if !exists {
		s.sendNumeric(sess, protocol.ERR_NOSUCHCHANNEL, chanName, "No such channel")
		return
	}
	if !ch.hasMember(sess) {
		s.sendNumeric(sess, protocol.ERR_NOTONCHANNEL, ch.Name, "You're not on that channel")
		return
	}
	if !ch.isOp(sess) {
		s.sendNumeric(sess, protocol.ERR_CHANOPRIVSNEEDED, ch.Name, "You're not channel operator")
		return
	}

	targetSess, ok := s.nicks[protocol.Normalize(targetNick)]
	if !ok || !ch.hasMember(targetSess) {
		s.sendNumeric(sess, protocol.ERR_USERNOTINCHANNEL, targetNick, ch.Name, "They aren't on that channel")
		return
	}

	s.broadcastChannelLocked(ch, protocol.Message{
		Prefix:  sess.Prefix(),
		Command: "KICK",
		Params:  []string{ch.Name, targetSess.nick, reason},
	}, nil)

	ch.removeMember(targetSess)
	delete(targetSess.channels, protocol.Normalize(ch.Name))
	if len(ch.Members) == 0 {
		delete(s.channels, protocol.Normalize(ch.Name))
	}
}

func (s *Server) broadcastChannelLocked(ch *Channel, msg protocol.Message, exclude *Session) {
	for member := range ch.Members {
		if member == exclude {
			continue
		}
		member.TrySend(msg)
	}
}

func (s *Server) broadcastPeersLocked(sess *Session, msg protocol.Message, includeSelf bool) {
	seen := make(map[*Session]struct{})
	if includeSelf {
		seen[sess] = struct{}{}
		sess.TrySend(msg)
	}
	for _, ch := range sess.channels {
		for member := range ch.Members {
			if member == sess {
				continue
			}
			if _, ok := seen[member]; ok {
				continue
			}
			seen[member] = struct{}{}
			member.TrySend(msg)
		}
	}
}

func (s *Server) sortedChannelsLocked() []*Channel {
	chans := make([]*Channel, 0, len(s.channels))
	for _, ch := range s.channels {
		chans = append(chans, ch)
	}
	sort.Slice(chans, func(i, j int) bool {
		return strings.ToLower(chans[i].Name) < strings.ToLower(chans[j].Name)
	})
	return chans
}
