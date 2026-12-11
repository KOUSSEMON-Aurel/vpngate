package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	osexec "os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AlecAivazis/survey/v2"
	"github.com/rs/zerolog/log"

	"github.com/davegallant/vpngate/internal/tui"
	"github.com/davegallant/vpngate/pkg/daemon"
	"github.com/davegallant/vpngate/pkg/killswitch"
	"github.com/davegallant/vpngate/pkg/opencode"
	"github.com/davegallant/vpngate/pkg/vpn"
	"github.com/spf13/cobra"
)

var (
	flagRandom         bool
	flagReconnect      bool
	flagProxy          string
	flagSocks5Proxy    string
	flagDaemon         bool
	flagDaemonRun      bool
	flagDaemonHostname string
	flagBest           bool
	flagTUI            bool
	flagHealthTimeout  time.Duration
	flagWatch          bool
	flagWatchInterval  time.Duration
	flagTunnelHealth   bool
	flagProtocol       string
	flagTransport      string
	flagKillSwitch     bool
)

func init() {
	connectCmd.Flags().BoolVarP(&flagRandom, "random", "r", false, "connect to a random server")
	connectCmd.Flags().BoolVarP(&flagReconnect, "reconnect", "t", false, "continually attempt to connect to the server")
	connectCmd.Flags().BoolVarP(&flagKillSwitch, "kill-switch", "k", false, "activate fail-safe kill switch to block traffic outside the vpn tunnel")
	connectCmd.Flags().StringVarP(&flagProxy, "proxy", "p", "", "provide a http/https proxy server to make requests through (i.e. http://127.0.0.1:8080)")
	connectCmd.Flags().StringVarP(&flagSocks5Proxy, "socks5", "s", "", "provide a socks5 proxy server to make requests through (i.e. 127.0.0.1:1080)")
	connectCmd.Flags().StringVar(&flagCountry, "country", "", "filter by country name or country code (i.e. Japan or jp)")
	connectCmd.Flags().IntVar(&flagMaxPing, "max-ping", 0, "filter out servers with ping higher than this value")
	connectCmd.Flags().IntVar(&flagMinScore, "min-score", 0, "filter out servers with score lower than this value")
	connectCmd.Flags().StringVar(&flagProto, "proto", "", "filter by tunnel transport (tcp or udp)")
	connectCmd.Flags().StringVar(&flagProtocol, "protocol", "", "connect with the given VPN protocol (openvpn, l2tp/ipsec, or sstp; defaults to the server's primary protocol)")
	connectCmd.Flags().StringVar(&flagTransport, "transport", "", "connect vpnbook servers over the given OpenVPN transport (tcp443, tcp80, udp53, or udp25000; defaults to tcp443)")
	connectCmd.Flags().StringVar(&flagSource, "source", "", "filter by server source (vpngate, vpnbook, or warp)")
	connectCmd.Flags().BoolVar(&flagRefresh, "refresh", false, "refresh the vpn server list cache before connecting")
	connectCmd.Flags().BoolVar(&flagNoCache, "no-cache", false, "do not read from or write to the vpn server list cache")
	connectCmd.Flags().BoolVarP(&flagDaemon, "daemon", "d", false, "run the connection in the background; see 'vpngate status' and 'vpngate disconnect'")
	connectCmd.Flags().BoolVar(&flagDaemonRun, "__daemon-run", false, "internal: run as the background daemon supervisor")
	connectCmd.Flags().StringVar(&flagDaemonHostname, "__daemon-hostname", "", "internal: hostname resolved by the foreground process")
	_ = connectCmd.Flags().MarkHidden("__daemon-run")
	_ = connectCmd.Flags().MarkHidden("__daemon-hostname")
	connectCmd.Flags().BoolVar(&flagHealthCheck, "health-check", true, "probe servers with a real OpenVPN connection before selecting")
	connectCmd.Flags().IntVar(&flagHealthConcurrency, "health-concurrency", 10, "number of parallel health probes")
	connectCmd.Flags().DurationVar(&flagHealthTimeout, "health-timeout", 5*time.Second, "per-server health probe timeout")
	connectCmd.Flags().BoolVar(&flagWatch, "watch", true, "keep re-verifying server health in the background")
	connectCmd.Flags().DurationVar(&flagWatchInterval, "watch-interval", 30*time.Second, "how often to re-verify servers in the background")
	connectCmd.Flags().BoolVar(&flagTunnelHealth, "tunnel-health-check", true, "verify the live tunnel keeps carrying traffic and reconnect when it stops (disable to never drop a connected tunnel)")
	connectCmd.Flags().BoolVar(&flagBest, "best", false, "automatically select the fastest working server without prompting")
	connectCmd.Flags().BoolVar(&flagTUI, "tui", true, "use the interactive server picker instead of the plain survey")
	rootCmd.AddCommand(connectCmd)
}

var connectCmd = &cobra.Command{
	Use:   "connect",
	Short: "Connect to a vpn server (survey selection appears if hostname is not provided)",
	Long:  `Connect to a vpn from a list of relay servers. Because openvpn creates a network interface, run the connect command with 'sudo' or a user with escalated privileges.`,
	Args:  cobra.RangeArgs(0, 1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if flagDaemonRun {
			return runSupervisor()
		}

		if state, err := daemon.Load(); err == nil && daemon.IsAlive(state.PID) {
			return fmt.Errorf("already connected to %s (PID %d) in background; run 'vpngate disconnect' first", state.HostName, state.PID)
		}

		if err := validateProtoFlag(); err != nil {
			return err
		}
		if err := validateProtocolFlag(); err != nil {
			return err
		}
		if err := validateTransportFlag(); err != nil {
			return err
		}

		vpnServers, err := vpn.GetListWithOptions(flagProxy, flagSocks5Proxy, vpn.ListOptions{Refresh: flagRefresh, NoCache: flagNoCache})
		if err != nil {
			return err
		}

		vpnServers = filterServers(vpnServers)
		vpnServers = filterTransportServers(vpnServers, flagTransport)
		if len(*vpnServers) == 0 {
			if flagTransport != "" {
				return fmt.Errorf("no vpnbook servers matched the provided filters (--transport is only supported for vpnbook servers)")
			}
			return fmt.Errorf("no vpn servers matched the provided filters")
		}

		interactive := flagTUI && terminalInteractive()
		var serverSelected vpn.Server
		probeResults := make(map[string]vpn.ProbeResult)

		// The TUI probes servers live in the background, so the blocking
		// verification round is skipped for it.
		if flagHealthCheck && !interactive {
			probeResults = runProbe(cmd.Context(), *vpnServers, flagHealthConcurrency, flagHealthTimeout)
			working := workingServers(*vpnServers, probeResults)

			log.Info().Msgf("%d of %d servers verified working", len(working), len(*vpnServers))
			if len(working) == 0 {
				return fmt.Errorf("no working vpn servers found")
			}
			vpnServers = &working
		}

		switch {
		case flagBest:
			results := probeResults
			if len(results) == 0 {
				log.Info().Msgf("Probing %d servers to find the fastest working one (timeout: %s, concurrency: %d)...", len(*vpnServers), flagHealthTimeout, flagHealthConcurrency)
				results = runProbe(cmd.Context(), *vpnServers, flagHealthConcurrency, flagHealthTimeout)
			}
			working := workingServers(*vpnServers, results)
			if len(working) == 0 {
				return fmt.Errorf("no working vpn servers found")
			}
			serverSelected = working[0]

		case flagRandom && interactive:
			// select randomly from the full (or working) list inside the loop

		case len(args) > 0:
			serverMap := make(map[string]vpn.Server, len(*vpnServers))
			for _, s := range *vpnServers {
				serverMap[s.HostName] = s
			}
			selection := args[0]
			if server, exists := serverMap[selection]; exists {
				serverSelected = server
			} else if server, exists := serverMap[extractHostname(selection)]; exists {
				serverSelected = server
			} else {
				return fmt.Errorf("server %q was not found", selection)
			}

		case interactive:
			if !flagDaemon {
				return runTuiConnect(cmd.Context(), *vpnServers)
			}
			server, ok, err := runTuiPicker(cmd.Context(), *vpnServers)
			if err != nil {
				return err
			}
			if !ok {
				return nil
			}
			serverSelected = server

		default:
			serverSelection, serverMap := buildServerSelection(*vpnServers)
			selection := ""
			prompt := &survey.Select{
				Message: "Choose a server:",
				Options: serverSelection,
			}
			if err := survey.AskOne(prompt, &selection, survey.WithPageSize(10)); err != nil {
				return fmt.Errorf("unable to obtain hostname from survey: %w", err)
			}

			// Lookup server from selection using map for O(1) lookup.
			if server, exists := serverMap[selection]; exists {
				serverSelected = server
			} else if server, exists := serverMap[extractHostname(selection)]; exists {
				serverSelected = server
			} else {
				return fmt.Errorf("server %q was not found", selection)
			}
		}

		if flagDaemon {
			return startDaemon(serverSelected)
		}

		var ks killswitch.KillSwitch
		if flagKillSwitch {
			ks = killswitch.New()
			defer func() { _ = ks.Disable(context.Background()) }()
			log.Info().Msgf("killswitch: activated (%s) — blocking traffic outside tunnel", ks.Name())
		}

		noEgress := newNoEgressStore()
		for {
			if flagRandom {
				// Select a random server, preferring relays that have not
				// recently accepted a tunnel without forwarding traffic.
				serverSelected = pickRandomServer(*vpnServers, noEgress)
			}

			log.Info().Msgf("Connecting to %s (%s) in %s", serverSelected.HostName, serverSelected.IPAddr, serverSelected.CountryLong)
			cliEmit := func(msg string) {
				log.Info().Msg(msg)
			}
			logEmit, closeLog := withConnectLog(cliEmit)
			candidates := orderedCandidates(*vpnServers, serverSelected, probeResults)
			if n := noEgress.Len(); n > 0 {
				log.Info().Msgf("deprioritizing %d relay(s) recently seen without a data path (TTL %s)", n, noEgress.TTL())
			}
			candidates = noEgress.Order(candidates)
			err = connectWithRetry(cmd.Context(), candidates, withNoEgressMarking(noEgress, logEmit), tunnelHealthFromFlag(), ks)
			closeLog()

			if !flagReconnect {
				if err != nil {
					return fmt.Errorf("vpn connection failed: %w%s", err, privilegeHint(err))
				}
				return nil
			}
		}
	},
}

// connectStartupDeadline is how long a single relay attempt may take to
// reach "Initialization Sequence Completed" before it is abandoned in
// favor of the next candidate. Overridable in tests.
var connectStartupDeadline = 40 * time.Second

// daemonReadyGrace is added to connectStartupDeadline when the parent waits
// for the detached daemon to publish its first connection. It leaves room
// for the data-path check and one retry against another relay.
const daemonReadyGrace = 45 * time.Second

// maxConnectAttempts caps how many relays are tried per connect.
const maxConnectAttempts = 8

// connectLogPath is the persistent log for connection attempts, relay
// switches, and tunnel health failures. It lives beside the daemon log so
// both root-run daemon and TUI sessions use the same machine-wide location.
func connectLogPath() string {
	return filepath.Join(daemon.Dir(), "connect.log")
}

// withConnectLog tees connection output to connect.log while preserving the
// TUI/CLI emitter. Logging failures are non-fatal.
func withConnectLog(emit func(string)) (func(string), func()) {
	if emit == nil {
		emit = func(string) {}
	}
	path := connectLogPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return emit, func() {}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return emit, func() {}
	}
	var mu sync.Mutex
	wrapped := func(line string) {
		mu.Lock()
		_, _ = fmt.Fprintf(f, "%s %s\n", time.Now().Format(time.RFC3339), line)
		mu.Unlock()
		emit(line)
	}
	return wrapped, func() { _ = f.Close() }
}

// noEgressFileName persists relays that recently accepted a tunnel but
// forwarded no traffic. It lives beside the daemon state so the foreground
// TUI, the re-exec'd daemon, and the GUI backend all share one view.
const noEgressFileName = "noegress.json"

func noEgressStorePath() string {
	return filepath.Join(daemon.Dir(), noEgressFileName)
}

func newNoEgressStore() *vpn.NoEgressStore {
	return vpn.NewNoEgressStore(noEgressStorePath(), vpn.DefaultNoEgressTTL)
}

// markNoEgressFromLine records the structured marker emitted by
// connectWithRetry. Both the CLI and the TUI feed lines through it so a relay
// that just failed the data-path check is not immediately selected again.
func markNoEgressFromLine(store *vpn.NoEgressStore, line string) {
	if store == nil {
		return
	}
	const prefix = "[vpngate] no data path via "
	if !strings.HasPrefix(line, prefix) {
		return
	}
	store.Mark(strings.TrimSpace(strings.TrimPrefix(line, prefix)))
}

// withNoEgressMarking wraps emit so every no-data-path marker updates the
// store while preserving the original output stream. A nil store is a no-op.
func withNoEgressMarking(store *vpn.NoEgressStore, emit func(string)) func(string) {
	if store == nil || emit == nil {
		return emit
	}
	return func(line string) {
		markNoEgressFromLine(store, line)
		emit(line)
	}
}

// pickRandomServer prefers relays that are not known to carry no traffic.
// When every relay is marked, Filter falls back to the full list.
func pickRandomServer(servers []vpn.Server, store *vpn.NoEgressStore) vpn.Server {
	if len(servers) == 0 {
		return vpn.Server{}
	}
	pool := servers
	if store != nil {
		pool = store.Filter(servers)
	}
	return pool[rand.Intn(len(pool))]
}

// connectWithRetry attempts to establish a tunnel against each candidate
// relay in order and stops at the first relay that actually initializes a
// tunnel. A relay that refuses the connection (AUTH_FAILED, which vpngate
// relays commonly send when they are at capacity) or that fails to
// initialize within connectStartupDeadline is abandoned and the next
// candidate is tried. Once a tunnel is up the function blocks until ctx is
// canceled (the user stops the connection) or the tunnel drops.
func connectWithRetry(ctx context.Context, candidates []vpn.Server, emit func(string), health *tunnelHealth, ksOpt ...killswitch.KillSwitch) error {
	if len(candidates) == 0 {
		return errors.New("no servers to try")
	}

	var ks killswitch.KillSwitch
	if len(ksOpt) > 0 {
		ks = ksOpt[0]
	}

	attempts := min(len(candidates), maxConnectAttempts)
	var reasons []string

	for i := 0; i < attempts; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		s := candidates[i]

		if emit != nil {
			emit(fmt.Sprintf("Connecting to %s (%s) in %s", s.HostName, s.IPAddr, s.CountryLong))
		}
		log.Info().Msgf("Attempt %d/%d: connecting to %s (%s)", i+1, attempts, s.HostName, s.IPAddr)

		result := connectAttempt(ctx, s, emit, health, ks)

		switch {
		case result.err == nil && ctx.Err() == nil:
			// Tunnel was up and openvpn exited on its own: that is a
			// dropped tunnel, report it.
			reasons = append(reasons, fmt.Sprintf("%s: tunnel dropped", s.HostName))
			if emit != nil && i < attempts-1 {
				emit("[vpngate] tunnel dropped; reconnecting…")
			}
		case result.err == nil:
			// User stopped the connection.
			return nil
		case result.authFailed:
			reasons = append(reasons, fmt.Sprintf("%s: relay refused the connection (likely full)", s.HostName))
			if emit != nil && i < attempts-1 {
				emit(fmt.Sprintf("Relay %s refused the connection (AUTH_FAILED, likely full), trying next relay…", s.HostName))
			}
		default:
			if result.noEgress {
				if emit != nil {
					emit(fmt.Sprintf("[vpngate] no data path via %s", s.HostName))
				}
				reasons = append(reasons, fmt.Sprintf("%s: no data path through the relay", s.HostName))
				if emit != nil && i < attempts-1 {
					emit(fmt.Sprintf("Relay %s has no data path, trying next relay…", s.HostName))
				}
				break
			}
			if result.initialized && emit != nil && i < attempts-1 {
				emit("[vpngate] tunnel dropped; reconnecting…")
			}
			reasons = append(reasons, fmt.Sprintf("%s: %v", s.HostName, result.err))
			if emit != nil && i < attempts-1 {
				emit(fmt.Sprintf("Relay %s failed (%v), trying next relay…", s.HostName, result.err))
			}
		}

		if ctx.Err() != nil {
			// The user stopped mid-chain or during the last attempt: that
			// is a stop, not an all-failed report.
			return ctx.Err()
		}
	}

	return fmt.Errorf("all %d attempted relays failed: %s", attempts, strings.Join(reasons, "; "))
}

// connectAttemptResult is the outcome of a single relay attempt.
type connectAttemptResult struct {
	err        error
	authFailed bool
	// initialized is true when the tunnel reached "Initialization Sequence
	// Completed" before failing (dropped, killed by the health check, or
	// openvpn crashed). Used to tell the user the tunnel was up and lost.
	initialized bool
	// noEgress is true when the tunnel initialized but the first data-path
	// verification found no HTTPS egress. The relay accepted the session
	// and pushed its config but does not actually forward traffic, so the
	// retry chain should move on instead of waiting for the watchdog.
	noEgress bool
}

// connectAttempt runs openvpn against one relay and reports how it went:
// nil error with authFailed=false means the tunnel came up and stayed up
// until ctx was canceled or openvpn exited on its own. authFailed is set
// when the relay sent AUTH_FAILED. Any other error means the relay never
// produced a working tunnel within the startup deadline or exited
// abnormally before doing so.
func connectAttempt(ctx context.Context, s vpn.Server, emit func(string), health *tunnelHealth, ksOpt ...killswitch.KillSwitch) connectAttemptResult {
	attemptCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var ks killswitch.KillSwitch
	if len(ksOpt) > 0 {
		ks = ksOpt[0]
	}

	if ks != nil {
		if err := ks.Enable(attemptCtx, s); err != nil && emit != nil {
			emit(fmt.Sprintf("[killswitch] WARNING: %v", err))
		}
	}

	tw := &trackedWriter{emit: emit, initDone: make(chan struct{}), authDone: make(chan struct{})}

	runErrCh := make(chan error, 1)
	go func() { runErrCh <- connectServer(attemptCtx, s, tw) }()

	timer := time.NewTimer(connectStartupDeadline)
	defer timer.Stop()

	select {
	case <-tw.initDone:
		// Tunnel established; hand over to the verification check and
		// run until openvpn exits or the user stops it. The health
		// monitor watches for a silently dead tunnel and cancels the
		// attempt so the retry chain picks the next relay.
		if ks != nil {
			_ = ks.OnTunnelUp(attemptCtx, "tun")
		}
		if emit != nil {
			emit("Tunnel up; verifying connectivity through it…")
			emit(fmt.Sprintf("[vpngate] connected via %s", s.HostName))
		}
		verifyCh := make(chan error, 1)
		go func() { verifyCh <- verifyTunnel(attemptCtx, emit) }()
		go keepTunnelAlive(attemptCtx, cancel, emit, health)

		if health != nil {
			select {
			case verr := <-verifyCh:
				if verr != nil && !health.paused() {
					cancel()
					<-runErrCh
					return connectAttemptResult{
						err:         fmt.Errorf("tunnel did not carry traffic: %w", verr),
						initialized: true,
						noEgress:    true,
					}
				}
				// The tunnel passed its first end-to-end check; wait for
				// openvpn to exit or the health watchdog to cancel it.
			case err := <-runErrCh:
				if ctx.Err() != nil {
					return connectAttemptResult{}
				}
				return connectAttemptResult{err: err, initialized: true}
			}
		}

		err := <-runErrCh
		if ctx.Err() != nil {
			// User stop: not an error.
			return connectAttemptResult{}
		}
		return connectAttemptResult{err: err, initialized: true}

	case <-tw.authDone:
		cancel()
		<-runErrCh
		return connectAttemptResult{err: errors.New("relay refused the connection"), authFailed: true}

	case <-timer.C:
		cancel()
		<-runErrCh
		return connectAttemptResult{err: fmt.Errorf("no tunnel within %s", connectStartupDeadline)}

	case <-ctx.Done():
		// User canceled while connecting. Wait for openvpn to be torn
		// down so its output can never race with the caller closing the
		// output stream.
		cancel()
		<-runErrCh
		return connectAttemptResult{err: ctx.Err()}

	case err := <-runErrCh:
		// openvpn exited before the startup deadline. Classify the exit
		// against the marker channels: connectServer only sends on
		// runErrCh after openvpn's output has been fully drained, so
		// initDone/authDone are in their final state here and the nested
		// select is race-free.
		select {
		case <-tw.authDone:
			return connectAttemptResult{err: errors.New("relay refused the connection"), authFailed: true}
		case <-tw.initDone:
			return connectAttemptResult{err: err, initialized: true}
		default:
		}
		if ctx.Err() != nil {
			return connectAttemptResult{err: ctx.Err()}
		}
		if err == nil {
			err = errors.New("the vpn client exited before initializing the tunnel")
		}
		return connectAttemptResult{err: err}
	}
}

// trackedWriter tees openvpn output lines to emit while watching for the
// markers that decide whether a relay attempt is established or refused.
type trackedWriter struct {
	emit     func(string)
	initDone chan struct{}
	authDone chan struct{}
	onceInit sync.Once
	onceAuth sync.Once
}

// Write splits p on newlines and delivers each non-empty line to emit,
// closing the init/auth signal channels when their markers appear. Each
// tunnel implementation reports readiness with its own marker: the openvpn
// "Initialization Sequence Completed" line, or the L2TP_UP / SSTP_UP
// lines printed by the l2tp/ipsec and sstp wrapper scripts.
func (w *trackedWriter) Write(p []byte) (int, error) {
	for _, l := range strings.Split(string(p), "\n") {
		if l == "" {
			continue
		}
		if w.emit != nil {
			w.emit(l)
		}
		switch {
		case strings.Contains(l, "Initialization Sequence Completed"),
			strings.Contains(l, "L2TP_UP"),
			strings.Contains(l, "SSTP_UP"):
			w.onceInit.Do(func() { close(w.initDone) })
		case strings.Contains(l, "AUTH_FAILED"):
			w.onceAuth.Do(func() { close(w.authDone) })
		}
	}
	return len(p), nil
}

// tunnelHealthInterval is how often a live tunnel health check runs.
// Overridable in tests.
var tunnelHealthInterval = 10 * time.Second

// tunnelHealthGrace is how long after the tunnel comes up before the first
// health check runs. vpngate relays are community boxes with slow, bursty
// egress: checking immediately would judge the tunnel on its very first
// seconds and kill relays that are perfectly usable once settled.
// Overridable in tests.
var tunnelHealthGrace = 30 * time.Second

// tunnelHealthMaxFails is how many consecutive failed health checks are
// tolerated before the tunnel is declared dead and the attempt restarts.
var tunnelHealthMaxFails = 5

// tunnelHealthTimeout bounds one round of probes. Overridable in tests.
var tunnelHealthTimeout = 6 * time.Second

// tunnelHealthEndpoints is the set of HTTPS probes used to decide whether a
// live tunnel still egresses. Any HTTP response (any status code) proves the
// tunnel forwards traffic, so a relay with partial egress — one ISP's network
// reachable but not another's, or DNS broken through the tunnel — is judged
// alive as long as at least one endpoint answers. The mix deliberately spans
// DNS-resolved hosts and pure-IP endpoints so a broken DNS resolver inside
// the tunnel cannot alone kill the connection. Overridable in tests.
var tunnelHealthEndpoints = []string{
	"https://www.gstatic.com/generate_204",
	"https://www.google.com/generate_204",
	"https://1.1.1.1/cdn-cgi/trace",
	"https://8.8.8.8/",
}

// tunnelHealthCheck performs one liveness probe of the tunnel: it fires the
// tunnelHealthEndpoints in parallel and reports success as soon as any of
// them answers with an HTTP response. Overridable in tests.
var tunnelHealthCheck = realTunnelHealthCheck

// realTunnelHealthCheck is the production probe behind tunnelHealthCheck.
// DisableKeepAlives ensures each probe opens a fresh TCP connection over the
// current tunnel interface instead of reusing stale pooled connections from a
// torn-down tun0 interface in http.DefaultTransport.
func realTunnelHealthCheck() error {
	ctx, cancel := context.WithTimeout(context.Background(), tunnelHealthTimeout)
	defer cancel()

	client := &http.Client{
		Transport: &http.Transport{
			DisableKeepAlives: true,
		},
	}

	var wg sync.WaitGroup
	firstErr := make(chan error, len(tunnelHealthEndpoints))
	ok := make(chan struct{}, 1)

	for _, ep := range tunnelHealthEndpoints {
		ep := ep
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep, nil)
			if err != nil {
				firstErr <- err
				return
			}
			resp, err := client.Do(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			if err != nil {
				firstErr <- err
				return
			}
			select {
			case ok <- struct{}{}:
			default:
			}
		}()
	}
	wg.Wait()

	select {
	case <-ok:
		return nil
	default:
	}
	select {
	case err := <-firstErr:
		return fmt.Errorf("no response from any endpoint (%w)", err)
	default:
		return errors.New("no response from any endpoint")
	}
}

// tunnelHealth controls the live-tunnel watchdog from a single owner.
// pause, when non-nil, lets the TUI suspend checks at runtime (the p key);
// while paused the watchdog skips probes and never accumulates failures, so
// a connected tunnel is never dropped by it.
type tunnelHealth struct {
	pause *atomic.Bool
}

// paused reports whether the watchdog is currently suspended.
func (h *tunnelHealth) paused() bool {
	return h != nil && h.pause != nil && h.pause.Load()
}

// tunnelHealthFromFlag builds the watchdog policy for a connect invocation.
// A nil return disables the watchdog entirely (--tunnel-health-check=false).
func tunnelHealthFromFlag() *tunnelHealth {
	if !flagTunnelHealth {
		return nil
	}
	return &tunnelHealth{}
}

// keepTunnelAlive periodically verifies that traffic actually egresses
// through the tunnel. openvpn exiting is not the only way a tunnel dies:
// relays can drop it administratively while the process keeps running.
// After tunnelHealthMaxFails consecutive failures the attempt context is
// canceled, openvpn is torn down, and the retry chain moves to the next
// relay (emitting the "tunnel dropped; reconnecting" marker through
// connectAttempt's result path). Stops when attemptCtx is done. A nil
// health disables monitoring. Checks never run during tunnelHealthGrace,
// and are skipped (never counted) while the watchdog is paused.
func keepTunnelAlive(ctx context.Context, cancel context.CancelFunc, emit func(string), health *tunnelHealth) {
	if health == nil {
		return
	}

	// Grace period: hold off the first check so a relay that is still
	// settling its egress is not judged on its first seconds.
	select {
	case <-ctx.Done():
		return
	case <-time.After(tunnelHealthGrace):
	}

	t := time.NewTicker(tunnelHealthInterval)
	defer t.Stop()

	fails := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}

		if health.paused() {
			// Suspended by the user (TUI p key): a paused watchdog must
			// not accumulate failures, otherwise resuming would trigger
			// an immediate kill for noise collected while paused.
			fails = 0
			continue
		}

		if err := tunnelHealthCheck(); err == nil {
			fails = 0
			continue
		} else {
			fails++
			if emit != nil {
				emit(fmt.Sprintf("[vpngate] WARNING: tunnel health check failed (%d/%d): %v", fails, tunnelHealthMaxFails, err))
			}
			if fails >= tunnelHealthMaxFails {
				if emit != nil {
					emit("[vpngate] tunnel appears dead; reconnecting…")
				}
				cancel()
				return
			}
		}
	}
}

// ipwhoResult is the subset of ipwho.is's JSON answered to an IP query.
type ipwhoResult struct {
	IP          string `json:"ip"`
	Country     string `json:"country"`
	CountryCode string `json:"country_code"`
	City        string `json:"city"`
}

// geoHTTPClient is shared by the tunnel checks (verifyTunnel and the health
// monitor both need a client; a slow response must never block the other).
// DisableKeepAlives avoids reusing stale pooled sockets across tunnel switches.
var geoHTTPClient = &http.Client{
	Timeout: 20 * time.Second,
	Transport: &http.Transport{
		DisableKeepAlives: true,
	},
}

// verifyTunnel performs an end-to-end check once a tunnel is up: an HTTPS
// fetch that exercises DNS resolution and egress through the tunnel, the
// tunnel's IPv4 exit IP, the exit's real geolocation, and whether IPv6
// egress still bypasses the tunnel. Results are emitted as log lines so
// the user can see in the live output whether the connection actually
// carries traffic and where it really exits.
func verifyTunnel(ctx context.Context, emit func(string)) error {
	if emit == nil || ctx.Err() != nil {
		return nil
	}

	start := time.Now()
	var checkErr error
	for attempt := 0; attempt < 2; attempt++ {
		if ctx.Err() != nil {
			return nil
		}
		if attempt > 0 {
			time.Sleep(1 * time.Second)
		}
		if checkErr = tunnelHealthCheck(); checkErr == nil {
			break
		}
	}
	if checkErr != nil {
		if ctx.Err() != nil {
			return nil
		}
		emit(fmt.Sprintf("[vpngate] WARNING: tunnel check failed: no HTTPS through the tunnel (%v)", checkErr))
		return checkErr
	}
	ms := time.Since(start).Milliseconds()
	emit(fmt.Sprintf("[vpngate] tunnel verified: HTTPS through the tunnel in %dms", ms))

	// api4.ipify.org answers only over IPv4, so the exit IP reported is
	// the IPv4 tunnel exit regardless of host IPv6 configuration.
	ipReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api4.ipify.org", nil)
	ipResp, err := geoHTTPClient.Do(ipReq)
	if err == nil && ipResp.StatusCode == http.StatusOK {
		ip, _ := io.ReadAll(io.LimitReader(ipResp.Body, 64))
		_ = ipResp.Body.Close()
		exitIP := strings.TrimSpace(string(ip))
		if exitIP != "" {
			emit(fmt.Sprintf("[vpngate] exit IP: %s", exitIP))

			geoReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://ipwho.is/"+exitIP, nil)
			geoResp, err := geoHTTPClient.Do(geoReq)
			if err != nil {
				if ctx.Err() == nil {
					emit(fmt.Sprintf("[vpngate] WARNING: exit geolocation failed (%v)", err))
				}
			} else if geoResp.StatusCode != http.StatusOK {
				emit(fmt.Sprintf("[vpngate] WARNING: exit geolocation returned HTTP %d", geoResp.StatusCode))
				_ = geoResp.Body.Close()
			} else {
				var g ipwhoResult
				if jsonErr := json.NewDecoder(io.LimitReader(geoResp.Body, 4096)).Decode(&g); jsonErr == nil && g.CountryCode != "" {
					payload := fmt.Sprintf("%s · %s %s", g.IP, strings.ToUpper(g.CountryCode), g.Country)
					if g.City != "" {
						payload += " " + g.City
					}
					emit("[vpngate] exit: " + payload)
				}
				_ = geoResp.Body.Close()
			}
		}
	}

	// IPv6 egress is not routed through the tunnel: if the host can still
	// reach the internet over IPv6, browsers will bypass the VPN entirely.
	v6Client := &http.Client{Timeout: 3 * time.Second}
	v6Req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api6.ipify.org", nil)
	if v6Resp, err := v6Client.Do(v6Req); err == nil {
		if v6Resp.StatusCode == http.StatusOK {
			v6IP, _ := io.ReadAll(io.LimitReader(v6Resp.Body, 64))
			if s := strings.TrimSpace(string(v6IP)); s != "" {
				emit(fmt.Sprintf("[vpngate] WARNING: IPv6 egress active (%s) — traffic can bypass the tunnel; disable IPv6 for full protection", s))
			}
		}
		_ = v6Resp.Body.Close()
	}

	// Verify whether OpenCode free AI is usable through this relay concurrently
	// bound to the connection context so stopping the tunnel aborts the check immediately.
	go func() {
		if ctx.Err() != nil {
			return
		}
		emit("[vpngate] checking opencode free models...")
		ocCtx, ocCancel := context.WithTimeout(ctx, 30*time.Second)
		defer ocCancel()
		ocRes := opencode.ProbeConnectedDocker(ocCtx)
		if ocCtx.Err() != nil {
			return
		}
		switch ocRes.Status {
		case opencode.StatusUsable:
			emit(fmt.Sprintf("[vpngate] opencode: usable (%dms)", ocRes.LatencyMs))
		case opencode.StatusLimited:
			emit("[vpngate] opencode: limit reached (429)")
		default:
			emit(fmt.Sprintf("[vpngate] opencode: %s (%s)", ocRes.Status, ocRes.Detail))
		}
	}()
	return nil
}

// orderedCandidates returns the servers in connection attempt order: the
// preferred server first (when non-zero), then relays that verified
// working (lowest probe latency first), then the remaining relays ordered
// by their vpngate score so the most promising relays are tried first.
func orderedCandidates(servers []vpn.Server, preferred vpn.Server, results map[string]vpn.ProbeResult) []vpn.Server {
	cands := make([]vpn.Server, 0, len(servers))
	if preferred.HostName != "" {
		cands = append(cands, preferred)
	}

	prefIdx := len(cands)
	for _, s := range servers {
		if s.HostName == preferred.HostName {
			continue
		}
		if r, ok := results[s.HostName]; ok && r.Status == vpn.ProbeWorking {
			cands = append(cands, s)
		}
	}
	working := cands[prefIdx:]
	sort.SliceStable(working, func(i, j int) bool {
		ri, rj := results[working[i].HostName], results[working[j].HostName]
		return vpn.LatencyRank(ri.LatencyMs) < vpn.LatencyRank(rj.LatencyMs)
	})

	workEnd := len(cands)
	for _, s := range servers {
		if s.HostName == preferred.HostName {
			continue
		}
		if r, ok := results[s.HostName]; !ok || r.Status != vpn.ProbeWorking {
			cands = append(cands, s)
		}
	}
	rest := cands[workEnd:]
	sort.SliceStable(rest, func(i, j int) bool { return rest[i].Score > rest[j].Score })

	return cands
}

// validateProtocolFlag normalizes the --protocol flag (accepting the
// common aliases l2tp and ms-sstp) and rejects values the app does not
// implement. Compatibility with a specific server's source is checked
// later, at connection time, once the server is known.
func validateProtocolFlag() error {
	switch strings.ToLower(flagProtocol) {
	case "":
	case "openvpn":
		flagProtocol = vpn.ProtocolOpenVPN
	case "l2tp", "l2tp/ipsec", "ipsec":
		flagProtocol = vpn.ProtocolL2TPIPsec
	case "sstp", "ms-sstp":
		flagProtocol = vpn.ProtocolSSTP
	case "wireguard":
		flagProtocol = vpn.ProtocolWireGuard
	default:
		return fmt.Errorf("unsupported protocol %q (supported: openvpn, l2tp/ipsec, sstp)", flagProtocol)
	}
	return nil
}

// validateTransportFlag normalizes the --transport flag and rejects
// values vpnbook does not serve. Transports only apply to OpenVPN
// profiles, so combining --transport with another protocol is an error.
func validateTransportFlag() error {
	if flagTransport == "" {
		return nil
	}
	flagTransport = strings.ToLower(flagTransport)
	if !vpn.ValidVpnbookTransport(flagTransport) {
		return fmt.Errorf("unsupported transport %q (supported: %s)", flagTransport, strings.Join(vpn.VpnbookTransports(), ", "))
	}
	if flagProtocol != "" && flagProtocol != vpn.ProtocolOpenVPN {
		return fmt.Errorf("--transport only applies to the openvpn protocol (got --protocol %s)", flagProtocol)
	}
	return nil
}

// filterTransportServers narrows the candidate list to vpnbook servers
// when transport is set. It returns the input untouched otherwise.
func filterTransportServers(servers *[]vpn.Server, transport string) *[]vpn.Server {
	if transport == "" {
		return servers
	}
	filtered := make([]vpn.Server, 0, len(*servers))
	for _, s := range *servers {
		if s.Source == vpn.SourceVpnbook {
			filtered = append(filtered, s)
		}
	}
	return &filtered
}

// withRequestedTransport applies transport to s: it fetches the
// per-transport config from vpnbook unless the server already carries it,
// and refuses servers whose transport is not selectable.
func withRequestedTransport(s vpn.Server, transport string) (vpn.Server, error) {
	if transport == "" {
		return s, nil
	}
	if s.Source != vpn.SourceVpnbook {
		return s, fmt.Errorf("transport is only supported for vpnbook servers (got %s)", s.Source)
	}
	if transport == s.TransportLabel() {
		return s, nil
	}
	return vpn.ServerWithVpnbookTransport(s, transport)
}

// connectServer runs the tunnel for s via the Client matching its Source,
// streaming each output line to out (when non-nil) until openvpn exits or
// ctx is canceled. Debug verbosity (--verb 5) can be enabled with
// VPNGATE_DEBUG. The --protocol flag selects the tunnel implementation
// (openvpn, l2tp/ipsec or sstp; defaults to the server's primary
// protocol).
func connectServer(ctx context.Context, s vpn.Server, out io.Writer) error {
	s, err := withRequestedTransport(s, flagTransport)
	if err != nil {
		return err
	}
	client, err := vpn.ClientForProtocol(s, flagProtocol)
	if err != nil {
		return err
	}
	return client.Connect(ctx, s, out)
}

// hostRoutesIPv6 reports whether the host has a default IPv6 route, i.e.
// real IPv6 connectivity that could bypass the IPv4-only tunnel.
func hostRoutesIPv6() bool {
	return vpn.HostRoutesIPv6()
}

// runTuiConnect opens the picker and connects to the chosen server inside
// the TUI, streaming openvpn output until the user stops it or openvpn
// exits, then returns to the picker. It returns when the user quits.
func runTuiConnect(ctx context.Context, servers []vpn.Server) error {
	restore := quietLogs()
	defer restore()

	// The live-tunnel watchdog runs in the TUI like everywhere else, but
	// its pause flag is shared with the model so the p key can suspend it
	// at runtime.
	var healthPause *atomic.Bool
	var health *tunnelHealth
	if flagTunnelHealth {
		healthPause = &atomic.Bool{}
		health = &tunnelHealth{pause: healthPause}
	}

	killSwitchActive := &atomic.Bool{}
	if flagKillSwitch {
		killSwitchActive.Store(true)
	}

	noEgress := newNoEgressStore()
	connectFn := func(connCtx context.Context, s vpn.Server, results map[string]vpn.ProbeResult, emit func(string)) error {
		var ks killswitch.KillSwitch
		if killSwitchActive.Load() {
			ks = killswitch.New()
			defer func() { _ = ks.Disable(context.Background()) }()
			if emit != nil {
				emit(fmt.Sprintf("[killswitch] active (%s) — blocking traffic outside tunnel", ks.Name()))
			}
		}
		logEmit, closeLog := withConnectLog(emit)
		defer closeLog()
		// Pin to the user's chosen server in the TUI: never auto-switch to
		// another node if this one fails.
		candidates := []vpn.Server{s}
		if err := connectWithRetry(connCtx, candidates, logEmit, health, ks); err != nil {
			return fmt.Errorf("%w%s", err, privilegeHint(err))
		}
		return nil
	}

	_, _, err := tui.Run(ctx, tui.Options{
		Servers:     servers,
		Concurrency: flagHealthConcurrency,
		Timeout:     flagHealthTimeout,
		Interval:    flagWatchInterval,
		Mode:        tui.ModeSelect,
		Watch:       flagWatch,
		ConnectFn:   connectFn,
		HealthPause: healthPause,
		KillSwitch:  killSwitchActive,
		NoEgress:    noEgress,
	})
	return err
}

// startDaemon re-execs the current binary detached from the terminal so
// it can run connect in the background, then waits for it to report a
// successful connection. serverSelected is the zero value when --random
// was passed — the daemon resolves its own server in that case, possibly
// reselecting on every reconnect attempt.
func startDaemon(serverSelected vpn.Server) error {
	if state, err := daemon.Load(); err == nil {
		if daemon.IsAlive(state.PID) {
			return fmt.Errorf("already connected to %s (PID %d); run 'vpngate disconnect' first", state.HostName, state.PID)
		}
		_ = daemon.Remove()
	} else if !os.IsNotExist(err) {
		return err
	}

	selfPath, err := os.Executable()
	if err != nil {
		return err
	}

	childArgs := []string{"connect", "--__daemon-run"}
	if !flagRandom {
		childArgs = append(childArgs, "--__daemon-hostname", serverSelected.HostName)
	}
	childArgs = append(childArgs, forwardableConnectArgs()...)

	child := osexec.Command(selfPath, childArgs...)
	child.SysProcAttr = daemon.DetachAttr()

	if err := child.Start(); err != nil {
		return fmt.Errorf("starting background daemon: %w", err)
	}

	// The child is not released: waitForDaemonReady must learn when the
	// daemon dies before ever reporting a connection (e.g. openvpn cannot
	// create a tun device), so a goroutine reaps it and closes
	// daemonExited.
	daemonExited := make(chan struct{})
	go func() {
		_ = child.Wait()
		close(daemonExited)
	}()

	return waitForDaemonReady(daemonExited, connectStartupDeadline+daemonReadyGrace)
}

// forwardableConnectArgs reproduces the subset of connect's own flags
// that the re-exec'd daemon supervisor needs to repeat the same server
// selection and connection behavior.
func forwardableConnectArgs() []string {
	var args []string
	if flagReconnect {
		args = append(args, "--reconnect")
	}
	if flagRandom {
		args = append(args, "--random")
	}
	if flagProxy != "" {
		args = append(args, "--proxy", flagProxy)
	}
	if flagSocks5Proxy != "" {
		args = append(args, "--socks5", flagSocks5Proxy)
	}
	if flagCountry != "" {
		args = append(args, "--country", flagCountry)
	}
	if flagMaxPing != 0 {
		args = append(args, "--max-ping", strconv.Itoa(flagMaxPing))
	}
	if flagMinScore != 0 {
		args = append(args, "--min-score", strconv.Itoa(flagMinScore))
	}
	if flagProto != "" {
		args = append(args, "--proto", flagProto)
	}
	if flagProtocol != "" {
		args = append(args, "--protocol", flagProtocol)
	}
	if flagTransport != "" {
		args = append(args, "--transport", flagTransport)
	}
	if flagRefresh {
		args = append(args, "--refresh")
	}
	if flagNoCache {
		args = append(args, "--no-cache")
	}
	if flagHealthCheck {
		args = append(args, "--health-check")
	}
	if flagHealthConcurrency != 10 {
		args = append(args, "--health-concurrency", strconv.Itoa(flagHealthConcurrency))
	}
	if flagHealthTimeout != 5*time.Second {
		args = append(args, "--health-timeout", flagHealthTimeout.String())
	}
	if flagKillSwitch {
		args = append(args, "--kill-switch")
	}
	return args
}

// waitForDaemonReady waits for the daemon's state file to appear,
// signalling a successful first connection. If the daemon process exits
// before that (daemonExited closes) or the timeout elapses, the tail of
// the daemon log is surfaced so the underlying failure reason (e.g.
// openvpn cannot create a tun device) is visible instead of a bare
// timeout.
func waitForDaemonReady(daemonExited <-chan struct{}, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		state, err := daemon.Load()
		if err == nil {
			fmt.Printf("Connected in background to %s (PID %d)\n", state.HostName, state.PID)
			return nil
		}
		if !os.IsNotExist(err) {
			return err
		}
		select {
		case <-daemonExited:
			tail := tailLog()
			msg := fmt.Sprintf("background connection failed; see %s", daemon.LogPath())
			if tail != "" {
				msg += "\n" + tail + privilegeHint(errors.New(tail))
			}
			return errors.New(msg)
		case <-time.After(200 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for background connection; see %s\n%s", daemon.LogPath(), tailLog())
		}
	}
}

// tailLog returns the last few lines of the daemon log for error
// messages, or an empty string if it can't be read.
func tailLog() string {
	data, err := os.ReadFile(daemon.LogPath())
	if err != nil {
		return ""
	}
	return strings.TrimRight(lastLines(data, 10), "\n")
}

func buildServerSelection(servers []vpn.Server) ([]string, map[string]vpn.Server) {
	serverSelection := make([]string, len(servers))
	serverMap := make(map[string]vpn.Server, len(servers)*2)
	for i, server := range servers {
		label := formatServerSelection(server)
		serverSelection[i] = label
		serverMap[label] = server
		serverMap[server.HostName] = server
	}

	return serverSelection, serverMap
}

func formatServerSelection(server vpn.Server) string {
	flag := countryFlag(server.CountryShort)
	var label string
	if flag == "" {
		label = fmt.Sprintf("%s (%s)", server.CountryLong, server.IPAddr)
	} else {
		label = fmt.Sprintf("%s %s (%s)", flag, server.CountryLong, server.IPAddr)
	}

	if server.LatencyMs > 0 {
		return fmt.Sprintf("%s - %dms", label, server.LatencyMs)
	}
	return label
}

// countryFlag converts an ISO 3166-1 alpha-2 country code (e.g. "jp") into
// its regional indicator flag emoji (e.g. "🇯🇵"). It returns "" for codes
// that aren't exactly two ASCII letters.
func countryFlag(countryShort string) string {
	letters := []rune(strings.ToUpper(countryShort))
	if len(letters) != 2 {
		return ""
	}

	var flag strings.Builder
	for _, r := range letters {
		if r < 'A' || r > 'Z' {
			return ""
		}
		flag.WriteRune(0x1F1E6 + (r - 'A'))
	}
	return flag.String()
}

// privilegeHint returns a hint about running with elevated privileges when
// the failure looks like openvpn could not create the tun interface, or an
// empty string otherwise.
func privilegeHint(err error) string {
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "tunsetiff"), strings.Contains(msg, "not permitted"), strings.Contains(msg, "permission denied"):
		return " (openvpn needs elevated privileges to create a tun interface; re-run with sudo, e.g. 'sudo vpngate connect')"
	case strings.Contains(msg, "cannot open tun/tap"), strings.Contains(msg, "no such device"):
		return " (openvpn could not create the tun interface: the 'tun' kernel module is probably not loaded; run 'sudo modprobe tun' to load it)"
	}
	return ""
}

// extractHostname extracts the hostname from a manually provided argument or legacy selection string.
func extractHostname(selection string) string {
	selection = strings.TrimSpace(selection)

	parts := strings.Split(selection, " | ")
	if len(parts) > 0 {
		selection = strings.TrimSpace(parts[0])
	}

	parts = strings.Split(selection, " (")
	if len(parts) > 0 {
		selection = strings.TrimSpace(parts[0])
	}

	parts = strings.Fields(selection)
	if len(parts) > 0 {
		return parts[0]
	}

	return selection
}
