package opencode

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	opencodeprobe "github.com/davegallant/vpngate/docker/opencode-probe"
)

// Status represents the availability of OpenCode free AI models through a node.
type Status string

const (
	// StatusUnknown indicates the server has not been checked yet.
	StatusUnknown Status = "unknown"
	// StatusChecking indicates a check is currently in flight.
	StatusChecking Status = "checking"
	// StatusUsable indicates OpenCode free AI is available (quota not exceeded).
	StatusUsable Status = "usable"
	// StatusLimited indicates HTTP 429 or FreeUsageLimitError (quota reached on this IP).
	StatusLimited Status = "limited"
	// StatusBlocked indicates Cloudflare or provider block (e.g. HTTP 403).
	StatusBlocked Status = "blocked"
	// StatusError indicates a network or protocol error occurred while checking.
	StatusError Status = "error"
)

// Result represents the outcome of an OpenCode usability check.
type Result struct {
	Status    Status    `json:"status"`
	Detail    string    `json:"detail,omitempty"`
	LatencyMs int       `json:"latency_ms,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

// Fresh returns true if the check was performed within the given TTL.
func (r Result) Fresh(ttl time.Duration) bool {
	if r.Status == StatusUnknown || r.CheckedAt.IsZero() {
		return false
	}
	return time.Since(r.CheckedAt) < ttl
}

var (
	// DefaultEndpoint is the OpenAI-compatible chat completion endpoint used by OpenCode Zen.
	DefaultEndpoint = "https://opencode.ai/inference/openai/v1/chat/completions"
	// DefaultUserAgent is the official client User-Agent required by OpenCode Zen.
	DefaultUserAgent = "opencode/1.19.5 ai-sdk/provider-utils/4.0.23 runtime/bun/1.4.4"
	// DefaultModel is a lightweight free tier model.
	DefaultModel = "big-pickle"
	// DefaultProbeImage is the Docker image used to reproduce the official Bun client.
	DefaultProbeImage = "vpngate-oc-probe"
	// DefaultTTL is how long a verdict remains valid before requiring recheck (30 minutes).
	DefaultTTL = 30 * time.Minute
	// MinCheckInterval enforces a minimum cooldown between any two calls to opencode.ai to prevent blacklisting.
	MinCheckInterval = 5 * time.Second
)

// ProbeEndpoint performs a lightweight HTTP probe of OpenCode Zen.
//
// It is kept for unit tests and as a fallback. OpenCode Zen rejects non-Bun
// clients with HTTP 429, so real checks must use CheckServerDocker or
// ProbeConnectedDocker.
func ProbeEndpoint(ctx context.Context, client *http.Client, endpoint string) Result {
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	if client == nil {
		client = &http.Client{Timeout: 8 * time.Second}
	}

	payload := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"ping"}],"max_tokens":1}`, DefaultModel)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewBufferString(payload))
	if err != nil {
		return Result{
			Status:    StatusError,
			Detail:    err.Error(),
			CheckedAt: time.Now(),
		}
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", DefaultUserAgent)

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return Result{
			Status:    StatusError,
			Detail:    err.Error(),
			CheckedAt: time.Now(),
		}
	}
	defer func() { _ = resp.Body.Close() }()

	latency := int(time.Since(start).Milliseconds())
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	bodyStr := string(bodyBytes)

	// HTTP 200 means free inference completed or started successfully.
	if resp.StatusCode == http.StatusOK {
		return Result{
			Status:    StatusUsable,
			Detail:    "free AI usable (quota active)",
			LatencyMs: latency,
			CheckedAt: time.Now(),
		}
	}

	// HTTP 429 or FreeUsageLimitError means the free usage limit has been reached on this IP.
	if resp.StatusCode == http.StatusTooManyRequests ||
		strings.Contains(bodyStr, "FreeUsageLimitError") ||
		strings.Contains(bodyStr, "free_tier_limit") ||
		strings.Contains(bodyStr, "Rate limit exceeded") {
		return Result{
			Status:    StatusLimited,
			Detail:    "free usage limit reached (429)",
			LatencyMs: latency,
			CheckedAt: time.Now(),
		}
	}

	if resp.StatusCode == http.StatusForbidden {
		return Result{
			Status:    StatusBlocked,
			Detail:    "blocked by Cloudflare (403)",
			LatencyMs: latency,
			CheckedAt: time.Now(),
		}
	}

	return Result{
		Status:    StatusError,
		Detail:    fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(bodyStr)),
		LatencyMs: latency,
		CheckedAt: time.Now(),
	}
}

// HasDocker reports whether Docker is available and responsive on the system.
func HasDocker() bool {
	cmd := osexec.Command("docker", "info")
	return cmd.Run() == nil
}

// CheckServerDocker probes OpenCode inside an isolated Docker container for a given OpenVPN config.
// The host's network and routing tables remain completely untouched.
func CheckServerDocker(ctx context.Context, configBase64 string) Result {
	if configBase64 == "" {
		return Result{Status: StatusError, Detail: "no openvpn config", CheckedAt: time.Now()}
	}

	decoded, err := base64.StdEncoding.DecodeString(configBase64)
	if err != nil {
		return Result{Status: StatusError, Detail: "config decode error", CheckedAt: time.Now()}
	}

	tmpFile, err := os.CreateTemp("", "vpngate-test-*.ovpn")
	if err != nil {
		return Result{Status: StatusError, Detail: err.Error(), CheckedAt: time.Now()}
	}
	defer func() { _ = os.Remove(tmpFile.Name()) }()

	if _, err := tmpFile.Write(decoded); err != nil {
		_ = tmpFile.Close()
		return Result{Status: StatusError, Detail: err.Error(), CheckedAt: time.Now()}
	}
	_ = tmpFile.Close()

	if ready, detail := dockerProbeReady(ctx); !ready {
		return Result{Status: StatusError, Detail: detail, CheckedAt: time.Now()}
	}

	start := time.Now()
	timeoutCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	script := `
openvpn --config /etc/openvpn/client.ovpn --verb 3 --data-ciphers AES-128-CBC > /tmp/vpn.log 2>&1 &
VPN_PID=$!
TUNNEL_UP=0
for i in $(seq 1 15); do
    if grep -q "Initialization Sequence Completed" /tmp/vpn.log 2>/dev/null; then
        TUNNEL_UP=1; break
    fi
    if ! kill -0 $VPN_PID 2>/dev/null; then break; fi
    sleep 1
done
if [ "$TUNNEL_UP" != "1" ]; then
    echo "FAIL_TUNNEL:$(tail -3 /tmp/vpn.log 2>/dev/null | tr '\n' '|')"
    exit 1
fi
printf "EXIT_IP:%s\n" "$(curl -s --max-time 6 https://api4.ipify.org 2>/dev/null)"
bun /probe.ts
`

	cmd := osexec.CommandContext(timeoutCtx, "docker", "run", "--rm",
		"--cap-add=NET_ADMIN",
		"--device", "/dev/net/tun",
		"--dns", "8.8.8.8",
		"-v", tmpFile.Name()+":/etc/openvpn/client.ovpn:ro",
		DefaultProbeImage,
		"sh", "-c", script,
	)

	out, err := cmd.CombinedOutput()
	latency := int(time.Since(start).Milliseconds())
	return parseDockerProbeOutput(string(out), latency, timeoutCtx.Err(), err)
}

// ProbeConnectedDocker probes OpenCode through the host's active tunnel by
// running the same Bun client inside a Docker container sharing the host
// network namespace.
func ProbeConnectedDocker(ctx context.Context) Result {
	if ready, detail := dockerProbeReady(ctx); !ready {
		return Result{Status: StatusError, Detail: detail, CheckedAt: time.Now()}
	}

	start := time.Now()
	timeoutCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cmd := osexec.CommandContext(timeoutCtx, "docker", "run", "--rm",
		"--network", "host",
		DefaultProbeImage,
	)
	out, err := cmd.CombinedOutput()
	latency := int(time.Since(start).Milliseconds())
	return parseDockerProbeOutput(string(out), latency, timeoutCtx.Err(), err)
}

var probeImageBuildMu sync.Mutex

const probeImageBuildTimeout = 5 * time.Minute

func dockerProbeReady(ctx context.Context) (bool, string) {
	if !HasDocker() {
		return false, "docker unavailable"
	}
	if dockerImageExists(ctx, DefaultProbeImage) {
		return true, ""
	}

	probeImageBuildMu.Lock()
	defer probeImageBuildMu.Unlock()

	if dockerImageExists(ctx, DefaultProbeImage) {
		return true, ""
	}
	if err := buildProbeImage(ctx); err != nil {
		return false, fmt.Sprintf("docker image build failed: %v", err)
	}
	return true, ""
}

func dockerImageExists(ctx context.Context, image string) bool {
	cmd := osexec.CommandContext(ctx, "docker", "image", "inspect", image)
	return cmd.Run() == nil
}

// buildProbeImage materializes the embedded Docker build context into a
// temporary directory and builds DefaultProbeImage.
func buildProbeImage(ctx context.Context) error {
	tmpDir, err := os.MkdirTemp("", "vpngate-oc-probe-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	err = fs.WalkDir(opencodeprobe.Files, ".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		data, readErr := opencodeprobe.Files.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		return os.WriteFile(filepath.Join(tmpDir, filepath.Base(path)), data, 0o644)
	})
	if err != nil {
		return err
	}

	buildCtx, cancel := context.WithTimeout(ctx, probeImageBuildTimeout)
	defer cancel()

	cmd := osexec.CommandContext(buildCtx, "docker", "build", "-t", DefaultProbeImage, tmpDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 200 {
			msg = msg[len(msg)-200:]
		}
		if msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

func parseDockerProbeOutput(outStr string, latency int, ctxErr error, runErr error) Result {
	exitIP := ""
	statusCode := ""
	body := ""
	model := ""
	probeErr := ""
	failReason := ""

	for _, line := range strings.Split(outStr, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "EXIT_IP:"):
			exitIP = strings.TrimSpace(strings.TrimPrefix(line, "EXIT_IP:"))
		case strings.HasPrefix(line, "STATUS:"):
			statusCode = strings.TrimSpace(strings.TrimPrefix(line, "STATUS:"))
		case strings.HasPrefix(line, "BODY:"):
			body = strings.TrimPrefix(line, "BODY:")
		case strings.HasPrefix(line, "MODEL:"):
			model = strings.TrimSpace(strings.TrimPrefix(line, "MODEL:"))
		case strings.HasPrefix(line, "ERR:"):
			probeErr = strings.TrimSpace(strings.TrimPrefix(line, "ERR:"))
		case strings.HasPrefix(line, "FAIL_TUNNEL:"):
			failReason = strings.TrimSpace(strings.TrimPrefix(line, "FAIL_TUNNEL:"))
		}
	}

	where := ""
	if exitIP != "" {
		where = " (" + exitIP + ")"
	}

	if failReason != "" && statusCode == "" {
		return Result{
			Status:    StatusError,
			Detail:    "tunnel: " + strings.ReplaceAll(failReason, "|", " / "),
			LatencyMs: latency,
			CheckedAt: time.Now(),
		}
	}

	if statusCode == "" {
		detail := "probe: no status"
		switch {
		case ctxErr != nil:
			detail = "timeout"
		case probeErr != "":
			detail = "probe: " + probeErr
		case runErr != nil:
			detail = "docker: " + runErr.Error()
		}
		return Result{
			Status:    StatusError,
			Detail:    detail,
			LatencyMs: latency,
			CheckedAt: time.Now(),
		}
	}

	switch statusCode {
	case "200":
		detail := "free AI usable" + where
		if model != "" {
			detail += " · " + model
		}
		return Result{
			Status:    StatusUsable,
			Detail:    detail,
			LatencyMs: latency,
			CheckedAt: time.Now(),
		}
	case "429":
		return Result{
			Status:    StatusLimited,
			Detail:    "limit reached 429" + where,
			LatencyMs: latency,
			CheckedAt: time.Now(),
		}
	case "403":
		return Result{
			Status:    StatusBlocked,
			Detail:    "Cloudflare 403" + where,
			LatencyMs: latency,
			CheckedAt: time.Now(),
		}
	case "000":
		return Result{
			Status:    StatusError,
			Detail:    "no route via tunnel" + where,
			LatencyMs: latency,
			CheckedAt: time.Now(),
		}
	}

	if strings.Contains(body, "FreeUsageLimitError") || strings.Contains(body, "free_tier_limit") {
		return Result{
			Status:    StatusLimited,
			Detail:    "limit reached 429" + where,
			LatencyMs: latency,
			CheckedAt: time.Now(),
		}
	}

	return Result{
		Status:    StatusError,
		Detail:    fmt.Sprintf("HTTP %s%s", statusCode, where),
		LatencyMs: latency,
		CheckedAt: time.Now(),
	}
}

// Checker manages cached results and protects against over-requesting OpenCode.
type Checker struct {
	mu           sync.RWMutex
	results      map[string]Result
	cachePath    string
	endpoint     string
	ttl          time.Duration
	minInterval  time.Duration
	lastCheckReq time.Time
}

// CacheFilename is the current versioned cache file name.
const CacheFilename = "opencode.v2.json"

// NewChecker builds an OpenCode status checker with disk caching and rate limiting.
func NewChecker(customCachePath ...string) *Checker {
	cPath := ""
	if len(customCachePath) > 0 && customCachePath[0] != "" {
		cPath = customCachePath[0]
	} else if home, err := os.UserHomeDir(); err == nil {
		cPath = filepath.Join(home, ".vpngate", "cache", CacheFilename)
	}

	c := &Checker{
		results:     make(map[string]Result),
		cachePath:   cPath,
		endpoint:    DefaultEndpoint,
		ttl:         DefaultTTL,
		minInterval: MinCheckInterval,
	}
	c.load()
	return c
}

// SetEndpoint overrides the API endpoint (useful for testing with httptest.Server).
func (c *Checker) SetEndpoint(ep string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.endpoint = ep
}

// SetTTL overrides the cache validity duration.
func (c *Checker) SetTTL(ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ttl = ttl
}

// SetMinInterval overrides the minimum interval between consecutive API queries.
func (c *Checker) SetMinInterval(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.minInterval = d
}

// Get returns the cached result for a host and whether it is still fresh.
func (c *Checker) Get(host string) (Result, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	res, ok := c.results[host]
	if !ok {
		return Result{Status: StatusUnknown}, false
	}
	return res, res.Fresh(c.ttl)
}

// GetAll returns a snapshot copy of all fresh cached results.
func (c *Checker) GetAll() map[string]Result {
	c.mu.RLock()
	defer c.mu.RUnlock()
	cp := make(map[string]Result, len(c.results))
	for k, v := range c.results {
		if v.Fresh(c.ttl) {
			cp[k] = v
		}
	}
	return cp
}

// Set saves a result for a host into memory and disk cache.
func (c *Checker) Set(host string, res Result) {
	c.mu.Lock()
	c.results[host] = res
	c.mu.Unlock()
	c.save()
}

// CanCheck returns whether enough time has elapsed since the last API query,
// and if not, how long to wait.
func (c *Checker) CanCheck() (bool, time.Duration) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.lastCheckReq.IsZero() {
		return true, 0
	}
	elapsed := time.Since(c.lastCheckReq)
	if elapsed < c.minInterval {
		return false, c.minInterval - elapsed
	}
	return true, 0
}

// CheckHost probes OpenCode through the provided client, respecting TTL and minimum interval throttling.
func (c *Checker) CheckHost(ctx context.Context, client *http.Client, host string) Result {
	if host == "" {
		return Result{Status: StatusUnknown}
	}
	return c.check(ctx, host, func(endpoint string) Result {
		return ProbeEndpoint(ctx, client, endpoint)
	})
}

// CheckHostDocker probes OpenCode through the active host tunnel using the Bun Docker probe.
func (c *Checker) CheckHostDocker(ctx context.Context, host string) Result {
	if host == "" {
		return Result{Status: StatusUnknown}
	}
	return c.check(ctx, host, func(string) Result {
		return ProbeConnectedDocker(ctx)
	})
}

func (c *Checker) check(ctx context.Context, host string, probe func(endpoint string) Result) Result {
	if res, fresh := c.Get(host); fresh {
		return res
	}

	c.mu.Lock()
	if !c.lastCheckReq.IsZero() {
		elapsed := time.Since(c.lastCheckReq)
		if elapsed < c.minInterval {
			wait := c.minInterval - elapsed
			c.mu.Unlock()
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return Result{Status: StatusError, Detail: "context canceled", CheckedAt: time.Now()}
			}
			c.mu.Lock()
		}
	}
	c.lastCheckReq = time.Now()
	endpoint := c.endpoint
	c.mu.Unlock()

	res := probe(endpoint)
	c.Set(host, res)
	return res
}

func (c *Checker) load() {
	if c.cachePath == "" {
		return
	}

	// Clean up legacy unversioned opencode.json cache file if it exists in the directory.
	legacyPath := filepath.Join(filepath.Dir(c.cachePath), "opencode.json")
	if legacyPath != c.cachePath {
		_ = os.Remove(legacyPath)
	}

	data, err := os.ReadFile(c.cachePath)
	if err != nil {
		return
	}
	var loaded map[string]Result
	if err := json.Unmarshal(data, &loaded); err == nil {
		c.mu.Lock()
		for k, v := range loaded {
			// On startup, only retain fresh, usable (verified) results.
			// Discard negative results (limited/blocked/error) so stale
			// rate limits from previous runs or local-IP tests do not persist.
			if v.Fresh(c.ttl) && v.Status == StatusUsable {
				c.results[k] = v
			}
		}
		c.mu.Unlock()
	}
}

func (c *Checker) save() {
	if c.cachePath == "" {
		return
	}
	c.mu.RLock()
	data, err := json.MarshalIndent(c.results, "", "  ")
	c.mu.RUnlock()
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(c.cachePath), 0o700)
	_ = os.WriteFile(c.cachePath, data, 0o600)
}
