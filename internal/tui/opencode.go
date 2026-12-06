package tui

import (
	"context"
	"fmt"
	"strings"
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
		// Orange/warn: quota reached on this IP, not a network error.
		return styleWarn.Render("~ 429")
	case opencode.StatusChecking:
		return styleChecking.Render("…    ")
	case opencode.StatusBlocked:
		return styleWarn.Render("! CF ")
	case opencode.StatusError:
		return styleDim.Render(ocErrorBadge(r.Detail))
	default:
		return styleDim.Render("-    ")
	}
}

// ocErrorBadge turns a probe failure detail into a compact five-cell badge.
func ocErrorBadge(detail string) string {
	d := strings.ToLower(detail)
	switch {
	case strings.Contains(d, "no route"):
		return "? net"
	case strings.Contains(d, "image missing"):
		return "? img"
	case strings.Contains(d, "tunnel"):
		return "? tun"
	case strings.Contains(d, "timeout"):
		return "? t/o"
	case strings.Contains(d, "no status"):
		return "? nil"
	case strings.Contains(d, "docker"):
		return "? dkr"
	case strings.Contains(d, "http 5"):
		return "? 5xx"
	case strings.Contains(d, "http 4"):
		return "? 4xx"
	case strings.Contains(d, "probe:"):
		return "? prb"
	default:
		return "? err"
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
		return styleWarn.Render("~ limit reached · free quota 429 on this exit IP (normal for shared relays)")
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
			res = checker.CheckHostDocker(context.Background(), host)
		}
		return ocResultMsg{host: host, result: res}
	}
}

// triggerOpenCodeCheckAll queues checks for all provided servers.
//
// Checks always run in isolated Docker containers, including while a
// connection is live. Testing through the active tunnel would give every
// relay the current exit IP's verdict instead of testing each relay.
//
// The function deduplicates by IP address: multiple VPNGate relays often
// share the same public egress IP (e.g. Softether pools). Testing each one
// independently wastes containers and yields identical verdicts. Instead we
// test one representative per unique IP and propagate the result to every
// server that shares that IP.
func (m *model) triggerOpenCodeCheckAll(servers []vpn.Server) tea.Cmd {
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

	// Group servers by IP.
	// ipToHosts maps exit IP → all hostnames that share that IP.
	ipToHosts := make(map[string][]string)
	ipToServer := make(map[string]vpn.Server) // one representative per IP
	for _, s := range servers {
		ip := s.IPAddr
		if ip == "" {
			ip = s.HostName // fallback: treat each host as its own IP
		}
		ipToHosts[ip] = append(ipToHosts[ip], s.HostName)
		if _, seen := ipToServer[ip]; !seen {
			ipToServer[ip] = s
		}
	}

	// Build one cmd per unique IP; each cmd returns msgs for ALL servers sharing that IP.
	cmds := make([]tea.Cmd, 0, len(ipToServer))
	for ip, representative := range ipToServer {
		srv := representative
		hosts := append([]string(nil), ipToHosts[ip]...) // copy slice
		cmds = append(cmds, func() tea.Msg {
			res := opencode.CheckServerDocker(context.Background(), srv.OpenVpnConfigData)
			// Save result for all hosts sharing this exit IP.
			for _, h := range hosts {
				checker.Set(h, res)
			}
			// Return a batch message so the TUI updates all siblings atomically.
			if len(hosts) == 1 {
				return ocResultMsg{host: hosts[0], result: res}
			}
			return ocBatchResultMsg{hosts: hosts, result: res}
		})
	}
	return tea.Batch(cmds...)
}
