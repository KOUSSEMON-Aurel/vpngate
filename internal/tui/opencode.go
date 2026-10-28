package tui

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/charmbracelet/bubbletea"
	"github.com/davegallant/vpngate/pkg/opencode"
	"github.com/davegallant/vpngate/pkg/vpn"
)

// ocBadge renders a compact badge for table rows.
func ocBadge(r opencode.Result) string {
	switch r.Status {
	case opencode.StatusUsable:
		return styleWorking.Render("● OK ")
	case opencode.StatusLimited:
		return styleDown.Render("✕ 429")
	case opencode.StatusChecking:
		return styleChecking.Render("…    ")
	case opencode.StatusBlocked:
		return styleWarn.Render("! CF ")
	case opencode.StatusError:
		return styleDim.Render("? err")
	default:
		return styleDim.Render("-    ")
	}
}

// ocDetailString renders a descriptive status line for the detail pane.
func (m *model) ocDetailString(host string) string {
	res, ok := m.ocResults[host]
	if !ok || res.Status == opencode.StatusUnknown {
		return styleDim.Render("unchecked · connect to test via tunnel")
	}
	switch res.Status {
	case opencode.StatusUsable:
		lat := ""
		if res.LatencyMs > 0 {
			lat = fmt.Sprintf(" (%dms)", res.LatencyMs)
		}
		return styleWorking.Render("● usable · free AI models available without limit" + lat)
	case opencode.StatusLimited:
		return styleDown.Render("✕ limit reached · HTTP 429 FreeUsageLimitError on this IP")
	case opencode.StatusChecking:
		return styleChecking.Render("… checking free model availability on this IP…")
	case opencode.StatusBlocked:
		return styleWarn.Render("! blocked · Cloudflare 403 on this IP")
	case opencode.StatusError:
		return styleDim.Render("? check error: " + res.Detail)
	default:
		return styleDim.Render("unchecked · connect to test via tunnel")
	}
}

// triggerOpenCodeCheck begins an asynchronous OpenCode test for the given server.
// If useDocker is true, it executes inside an isolated Docker container with zero impact on the host network.
// If useDocker is false, it routes through the currently connected VPN tunnel.
func (m *model) triggerOpenCodeCheck(s vpn.Server, useDocker bool) tea.Cmd {
	host := s.HostName
	if m.ocChecker == nil {
		m.ocChecker = opencode.NewChecker()
	}
	m.ocResults[host] = opencode.Result{
		Status:    opencode.StatusChecking,
		CheckedAt: time.Now(),
	}
	checker := m.ocChecker
	cfg := s.OpenVpnConfigData
	return func() tea.Msg {
		var res opencode.Result
		if useDocker {
			res = opencode.CheckServerDocker(context.Background(), cfg)
			checker.Set(host, res)
		} else {
			client := &http.Client{Timeout: 15 * time.Second}
			res = checker.CheckHost(context.Background(), client, host)
		}
		return ocResultMsg{host: host, result: res}
	}
}

// triggerOpenCodeCheckAll queues checks for all provided servers.
func (m *model) triggerOpenCodeCheckAll(servers []vpn.Server, useDocker bool) tea.Cmd {
	if len(servers) == 0 {
		return nil
	}
	if m.ocChecker == nil {
		m.ocChecker = opencode.NewChecker()
	}
	for _, s := range servers {
		m.ocResults[s.HostName] = opencode.Result{
			Status:    opencode.StatusChecking,
			CheckedAt: time.Now(),
		}
	}
	checker := m.ocChecker
	cmds := make([]tea.Cmd, len(servers))
	for i, s := range servers {
		srv := s // capture
		cmds[i] = func() tea.Msg {
			var res opencode.Result
			if useDocker {
				res = opencode.CheckServerDocker(context.Background(), srv.OpenVpnConfigData)
				checker.Set(srv.HostName, res)
			} else {
				client := &http.Client{Timeout: 15 * time.Second}
				res = checker.CheckHost(context.Background(), client, srv.HostName)
			}
			return ocResultMsg{host: srv.HostName, result: res}
		}
	}
	return tea.Batch(cmds...)
}
