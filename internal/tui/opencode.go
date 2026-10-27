package tui

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/charmbracelet/bubbletea"
	"github.com/davegallant/vpngate/pkg/opencode"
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

// triggerOpenCodeCheck begins an asynchronous OpenCode test for the given host.
func (m *model) triggerOpenCodeCheck(host string) tea.Cmd {
	if m.ocChecker == nil {
		m.ocChecker = opencode.NewChecker()
	}
	m.ocResults[host] = opencode.Result{
		Status:    opencode.StatusChecking,
		CheckedAt: time.Now(),
	}
	checker := m.ocChecker
	return func() tea.Msg {
		// Use standard client with timeout
		client := &http.Client{Timeout: 15 * time.Second}
		res := checker.CheckHost(context.Background(), client, host)
		return ocResultMsg{host: host, result: res}
	}
}

// triggerOpenCodeCheckAll queues a check for every host in the list.
// Checks run concurrently in separate goroutines; the Checker's MinCheckInterval
// throttle serializes the actual HTTP requests to opencode.ai so we don't
// hammer the endpoint regardless of how many nodes are in the list.
func (m *model) triggerOpenCodeCheckAll(hosts []string) tea.Cmd {
	if len(hosts) == 0 {
		return nil
	}
	if m.ocChecker == nil {
		m.ocChecker = opencode.NewChecker()
	}
	// Mark all as checking immediately so the UI shows activity.
	for _, h := range hosts {
		if r, ok := m.ocResults[h]; !ok || r.Status == opencode.StatusUnknown {
			m.ocResults[h] = opencode.Result{
				Status:    opencode.StatusChecking,
				CheckedAt: time.Now(),
			}
		}
	}
	checker := m.ocChecker
	cmds := make([]tea.Cmd, len(hosts))
	for i, h := range hosts {
		host := h // capture
		cmds[i] = func() tea.Msg {
			client := &http.Client{Timeout: 15 * time.Second}
			res := checker.CheckHost(context.Background(), client, host)
			return ocResultMsg{host: host, result: res}
		}
	}
	return tea.Batch(cmds...)
}
