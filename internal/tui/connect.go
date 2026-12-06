package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/davegallant/vpngate/pkg/opencode"
	"github.com/davegallant/vpngate/pkg/vpn"
)

// maxConnLines is the number of trailing openvpn output lines kept for the
// connection panel.
const maxConnLines = 400

// startConnect begins an in-TUI connection for the server under the cursor
// and returns the poll cmd that feeds output lines back as messages.
// Requires a non-nil Options.ConnectFn. Any live connection is stopped
// first; the list stays on screen and the log panel can be toggled with
// the left/right arrows.
func (m *model) startConnect() tea.Cmd {
	if m.connectFn == nil {
		return nil
	}
	list := m.displayServers()
	if len(list) == 0 {
		return nil
	}
	server := list[m.cursorIndex()]

	// If already connected to this server and active, keep it.
	if m.connect != nil && m.connect.server.HostName == server.HostName && !m.connect.canceled && m.connect.err == nil {
		return nil
	}

	m.stopConnect()

	// While a tunnel is up, probe rounds would run THROUGH it: every
	// probe then connects from the connected relay's own IP, so relays
	// effectively drop themselves and everything shows red. The verdicts
	// already on screen were measured on the real path, so keep them and
	// freeze probing until the tunnel is gone.
	if m.monitor != nil {
		m.monitor.Pause()
	}

	m.connID++
	thisID := m.connID
	oldWait := m.connWait
	doneChan := make(chan struct{})
	m.connWait = doneChan

	connCtx, cancel := context.WithCancel(m.ctx)
	pipe := make(chan connMsg, 256)
	m.connect = &connectState{server: server}
	m.connCancel = cancel
	m.connPipe = pipe
	m.connPanel = false
	m.connBottom = 0
	m.spin = 0

	go func() {
		defer close(doneChan)
		if oldWait != nil {
			// Wait for the previous connection to completely terminate before
			// starting openvpn, preventing conflicting routes or zombie processes.
			select {
			case <-oldWait:
			case <-connCtx.Done():
				return
			}
		}

		emit := func(line string) {
			select {
			case <-connCtx.Done():
				return
			default:
			}
			select {
			case pipe <- connMsg{id: thisID, line: line}:
			case <-connCtx.Done():
			}
		}
		err := m.connectFn(connCtx, server, m.results, emit)
		select {
		case pipe <- connMsg{id: thisID, done: true, err: err}:
		default:
		}
		close(pipe)
	}()

	return m.connPollCmd()
}

// connPollCmd re-arms itself until the connection pipe is closed.
func (m *model) connPollCmd() tea.Cmd {
	pipe := m.connPipe
	thisID := m.connID
	return func() tea.Msg {
		if pipe == nil {
			return connMsg{id: thisID, done: true}
		}
		select {
		case msg, ok := <-pipe:
			if !ok {
				return connMsg{id: thisID, done: true}
			}
			return msg
		case <-time.After(150 * time.Millisecond):
			return connMsg{id: thisID}
		}
	}
}

// stopConnect requests that the running connection be torn down. The list
// stays on screen; the log panel keeps showing the shutdown output until
// openvpn has fully exited.
func (m *model) stopConnect() {
	if m.connCancel == nil {
		return
	}
	if m.connect != nil && !m.connect.canceled {
		m.connect.canceled = true
	}
	m.connCancel()
}

// connScroll shifts the log panel view; negative values scroll up (older
// lines), positive down (toward the newest).
func (m *model) connScroll(delta int) {
	m.connBottom += delta
	m.connClampScroll()
}

// connClampScroll keeps the scroll offset inside the log bounds.
func (m *model) connClampScroll() {
	if m.connect == nil {
		m.connBottom = 0
		return
	}
	if m.connBottom < 0 {
		m.connBottom = 0
	}
	max := len(m.connect.lines) - 1
	if max < 0 {
		max = 0
	}
	if m.connBottom > max {
		m.connBottom = max
	}
}

// connScrollHome jumps to the oldest buffered line.
func (m *model) connScrollHome() {
	m.connBottom = len(m.connect.lines) - 1
	m.connClampScroll()
}

// connScrollEnd pins the panel to the newest line.
func (m *model) connScrollEnd() {
	m.connBottom = 0
}

// connStatus returns the current connection status label and style.
func (m *model) connStatus() (string, lipgloss.Style) {
	cs := m.connect
	if cs == nil {
		return "", styleDim
	}
	switch {
	case cs.err != nil && !cs.canceled:
		return "failed", styleDown
	case cs.canceled:
		return "stopping…", styleWarn
	case cs.connected:
		return "connected", styleWorking
	default:
		return "connecting…", styleChecking
	}
}

// applyNoEgressOverlay replaces a probe verdict with the last known data-path
// failure. The monitor only verifies the OpenVPN handshake, so without this
// overlay a relay that accepts sessions but drops every packet would turn
// green again on the next probe round. The overlay disappears when the store
// entry expires.
func (m *model) applyNoEgressOverlay() {
	if m.noEgress == nil || len(m.results) == 0 {
		return
	}
	for _, host := range m.noEgress.ActiveHosts() {
		m.results[host] = vpn.ProbeResult{
			Status: vpn.ProbeNoEgress,
			Detail: "tunnel initialized but carried no traffic",
		}
	}
}

// applyConnLine interprets the structured markers the connect pipeline
// emits on top of raw openvpn output: which relay actually initialized
// the tunnel, the verified real egress (IP, country), and tunnel drops.
func (m *model) applyConnLine(line string) {
	cs := m.connect
	if cs == nil {
		return
	}
	switch {
	case strings.HasPrefix(line, "[vpngate] connected via "):
		host := strings.TrimPrefix(line, "[vpngate] connected via ")
		// A retry may have landed on a different relay than the one
		// selected in the picker; track the real one.
		if s, ok := m.serverByHost(host); ok {
			cs.server = s
		}
		cs.connected = true
		m.globeDirty = true
	case strings.HasPrefix(line, "[vpngate] exit: "):
		if ip, cc, geo, ok := parseExitLine(strings.TrimPrefix(line, "[vpngate] exit: ")); ok {
			cs.exitIP, cs.exitCC, cs.exitGeo = ip, cc, geo
			m.globeDirty = true
		}
	case strings.HasPrefix(line, "[vpngate] opencode: "):
		rest := strings.TrimPrefix(line, "[vpngate] opencode: ")
		host := cs.server.HostName
		if strings.HasPrefix(rest, "usable") {
			res := opencode.Result{
				Status:    opencode.StatusUsable,
				Detail:    rest,
				CheckedAt: time.Now(),
			}
			m.ocResults[host] = res
			if m.ocChecker != nil {
				m.ocChecker.Set(host, res)
			}
		} else if strings.HasPrefix(rest, "limit reached") {
			res := opencode.Result{
				Status:    opencode.StatusLimited,
				Detail:    rest,
				CheckedAt: time.Now(),
			}
			m.ocResults[host] = res
			if m.ocChecker != nil {
				m.ocChecker.Set(host, res)
			}
		} else if strings.HasPrefix(rest, "blocked") {
			res := opencode.Result{
				Status:    opencode.StatusBlocked,
				Detail:    rest,
				CheckedAt: time.Now(),
			}
			m.ocResults[host] = res
			if m.ocChecker != nil {
				m.ocChecker.Set(host, res)
			}
		} else if strings.HasPrefix(rest, "error") || strings.HasPrefix(rest, "unavailable") {
			res := opencode.Result{
				Status:    opencode.StatusError,
				Detail:    rest,
				CheckedAt: time.Now(),
			}
			m.ocResults[host] = res
			if m.ocChecker != nil {
				m.ocChecker.Set(host, res)
			}
		}
	case strings.Contains(line, "tunnel dropped"):
		cs.connected = false
		m.globeDirty = true
	case strings.HasPrefix(line, "[vpngate] no data path via "):
		host := strings.TrimSpace(strings.TrimPrefix(line, "[vpngate] no data path via "))
		if host != "" {
			if m.noEgress != nil {
				m.noEgress.Mark(host)
			}
			m.results[host] = vpn.ProbeResult{
				Status: vpn.ProbeNoEgress,
				Detail: "tunnel initialized but carried no traffic",
			}
			m.globeDirty = true
		}
	case strings.Contains(line, "has no data path"):
		// The relay initialized but carries no traffic; connectWithRetry
		// is already moving to the next candidate.
		cs.connected = false
		m.globeDirty = true
	}
}

// serverByHost finds the server matching a relay hostname, if any.
func (m *model) serverByHost(host string) (vpn.Server, bool) {
	for _, s := range m.servers {
		if s.HostName == host {
			return s, true
		}
	}
	return vpn.Server{}, false
}

// parseExitLine splits an "[vpngate] exit:" marker payload of the form
// "<ip> · <CC> <Country>" into its parts.
func parseExitLine(rest string) (ip, cc, geo string, ok bool) {
	parts := strings.SplitN(rest, " · ", 2)
	if len(parts) != 2 {
		return "", "", "", false
	}
	ip = parts[0]
	fields := strings.Fields(parts[1])
	if len(fields) < 2 {
		return "", "", "", false
	}
	return ip, fields[0], strings.Join(fields[1:], " "), true
}

// connPanelView renders the connection log panel, which replaces the list
// body while m.connPanel is set. The title bar stays on top and the panel
// keeps the same chrome budget so it never exceeds the terminal height. When
// the terminal is wide enough the globe column stays on the right so the
// exit location stays in view while connected.
func (m *model) connPanelView(w int) string {
	cs := m.connect
	if cs == nil {
		return ""
	}

	mv := m.globeView()
	panelW := w
	if mv != nil {
		panelW = w - mv.width - 1
		if panelW < 40 {
			panelW = w
			mv = nil
		}
	}

	var b strings.Builder
	b.WriteString(m.titleBar(panelW))
	b.WriteString("\n")

	s := cs.server
	flag := countryFlag(s.CountryShort)
	status, st := m.connStatus()
	head := fmt.Sprintf(" %s %s %s %s", spinnerFrames[m.spin], s.HostName, flag, st.Render(status))
	if cs.connected && cs.exitIP != "" {
		head += fmt.Sprintf(" · exit %s", cs.exitIP)
		if cs.exitGeo != "" {
			head += fmt.Sprintf(" %s %s", countryFlag(cs.exitCC), cs.exitGeo)
		}
	}
	b.WriteString(truncate(head, panelW) + "\n")

	if cs.err != nil && !cs.canceled {
		b.WriteString(styleError.Render(truncate(" ✖ "+cs.err.Error(), panelW)) + "\n")
	}

	b.WriteString(styleSeparator.Render(strings.Repeat("─", panelW)) + "\n")

	chrome := 4 // title, head, separator, hint
	if cs.err != nil && !cs.canceled {
		chrome++
	}
	avail := m.height - chrome
	if avail < 0 {
		avail = 0
	}

	lines := cs.lines
	if len(lines) == 0 {
		b.WriteString(styleDim.Render(truncate(" waiting for openvpn output…", panelW)) + "\n")
	} else {
		m.connClampScroll()
		start := len(lines) - m.connBottom - avail
		if start < 0 {
			start = 0
		}
		for _, l := range lines[start:] {
			b.WriteString(styleDim.Render(truncate(l, panelW)) + "\n")
		}
	}

	if m.connBottom > 0 {
		b.WriteString(styleChecking.Render(truncate(fmt.Sprintf(" ↑ %d older lines hidden", m.connBottom), panelW)) + "\n")
	} else {
		b.WriteString(styleDim.Render(truncate(" "+m.connHint(), panelW)) + "\n")
	}

	panel := strings.TrimRight(b.String(), "\n")
	if mv != nil {
		return sideBySide(panel, strings.Join(mv.lines, "\n"), panelW)
	}
	return panel
}

// connHint is the key hint line for the log panel.
func (m *model) connHint() string {
	if m.connect == nil {
		return ""
	}
	if m.connect.err != nil && !m.connect.canceled {
		return "connection failed   [right] back to list   [q] clear   [ctrl+c] quit"
	}
	if m.connect.canceled {
		return "stopping openvpn…   [ctrl+c] quit"
	}
	return "[↑/↓] scroll   [right] back to list   [q] stop   [ctrl+c] quit"
}
