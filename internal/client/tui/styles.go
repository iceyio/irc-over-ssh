package tui

import (
	"hash/fnv"

	"github.com/charmbracelet/lipgloss"
)

var nickPalette = []lipgloss.Color{
	lipgloss.Color("81"),
	lipgloss.Color("114"),
	lipgloss.Color("179"),
	lipgloss.Color("141"),
	lipgloss.Color("216"),
	lipgloss.Color("79"),
	lipgloss.Color("117"),
	lipgloss.Color("210"),
}

type theme struct {
	renderer     *lipgloss.Renderer
	header       lipgloss.Style
	sshBadge     lipgloss.Style
	tcpBadge     lipgloss.Style
	sidebar      lipgloss.Style
	membersPane  lipgloss.Style
	paneTitle    lipgloss.Style
	activeItem   lipgloss.Style
	inactiveItem lipgloss.Style
	unreadBadge  lipgloss.Style
	timestamp    lipgloss.Style
	systemText   lipgloss.Style
	errorText    lipgloss.Style
	actionText   lipgloss.Style
	noticeText   lipgloss.Style
	topicBar     lipgloss.Style
	inputBox     lipgloss.Style
	helpHint     lipgloss.Style
}

func defaultTheme(r *lipgloss.Renderer) theme {
	if r == nil {
		r = lipgloss.DefaultRenderer()
	}
	return theme{
		renderer: r,
		header: r.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("255")).
			Background(lipgloss.Color("236")).
			Padding(0, 1),
		sshBadge: r.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("232")).
			Background(lipgloss.Color("78")).
			Padding(0, 1),
		tcpBadge: r.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("255")).
			Background(lipgloss.Color("62")).
			Padding(0, 1),
		sidebar: r.NewStyle().
			Border(lipgloss.NormalBorder(), false, true, false, false).
			BorderForeground(lipgloss.Color("239")).
			Padding(0, 1),
		membersPane: r.NewStyle().
			Border(lipgloss.NormalBorder(), false, false, false, true).
			BorderForeground(lipgloss.Color("239")).
			Padding(0, 1),
		paneTitle: r.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("248")).
			MarginBottom(1),
		activeItem: r.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("81")),
		inactiveItem: r.NewStyle().
			Foreground(lipgloss.Color("250")),
		unreadBadge: r.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("220")),
		timestamp: r.NewStyle().
			Foreground(lipgloss.Color("242")),
		systemText: r.NewStyle().
			Foreground(lipgloss.Color("245")),
		errorText: r.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("203")),
		actionText: r.NewStyle().
			Italic(true).
			Foreground(lipgloss.Color("183")),
		noticeText: r.NewStyle().
			Foreground(lipgloss.Color("179")),
		topicBar: r.NewStyle().
			Foreground(lipgloss.Color("248")).
			Background(lipgloss.Color("235")).
			Padding(0, 1),
		inputBox: r.NewStyle().
			Border(lipgloss.NormalBorder(), true, false, false, false).
			BorderForeground(lipgloss.Color("239")).
			Padding(0, 1),
		helpHint: r.NewStyle().
			Foreground(lipgloss.Color("243")),
	}
}

func (t theme) nickStyle(nick string) lipgloss.Style {
	h := fnv.New32a()
	_, _ = h.Write([]byte(nick))
	idx := int(h.Sum32()) % len(nickPalette)
	r := t.renderer
	if r == nil {
		r = lipgloss.DefaultRenderer()
	}
	return r.NewStyle().Bold(true).Foreground(nickPalette[idx])
}
