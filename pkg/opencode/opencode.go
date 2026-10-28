package opencode

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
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
	DefaultUserAgent = "opencode/1.19.4"
	// DefaultModel is a lightweight free tier model.
	DefaultModel = "big-pickle"
	// DefaultTTL is how long a verdict remains valid before requiring recheck (30 minutes).
	DefaultTTL = 30 * time.Minute
	// MinCheckInterval enforces a minimum cooldown between any two calls to opencode.ai to prevent blacklisting.
	MinCheckInterval = 5 * time.Second
)

// ProbeEndpoint queries OpenCode Zen through client and evaluates if free AI can be used.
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

	script := `
openvpn --config /etc/openvpn/client.ovpn --verb 3 --data-ciphers AES-128-CBC > /tmp/vpn.log 2>&1 &
for i in $(seq 1 10); do
    if grep -q "Initialization Sequence Completed" /tmp/vpn.log 2>/dev/null; then break; fi
    sleep 1
done
if ! grep -q "Initialization Sequence Completed" /tmp/vpn.log 2>/dev/null; then
    echo "FAIL_TUNNEL"
    exit 1
fi
EXIT_IP=$(curl -s --max-time 5 https://api4.ipify.org)
echo "EXIT_IP:$EXIT_IP"
RESP=$(curl -s --max-time 8 -w "\nSTATUS:%{http_code}" -X POST "https://opencode.ai/inference/openai/v1/chat/completions" \
  -H "Content-Type: application/json" \
  -H "User-Agent: opencode/1.19.4" \
  -d '{"model":"big-pickle","messages":[{"role":"user","content":"ping"}],"max_tokens":1}')
echo "$RESP"
`

	start := time.Now()
	timeoutCtx, cancel := context.WithTimeout(ctx, 22*time.Second)
	defer cancel()

	cmd := osexec.CommandContext(timeoutCtx, "docker", "run", "--rm",
		"--cap-add=NET_ADMIN",
		"--device", "/dev/net/tun",
		"--dns", "8.8.8.8",
		"-v", tmpFile.Name()+":/etc/openvpn/client.ovpn:ro",
		"vpngate-tester",
		"sh", "-c", script,
	)

	out, err := cmd.CombinedOutput()
	latency := int(time.Since(start).Milliseconds())

	outStr := string(out)
	if err != nil && !strings.Contains(outStr, "STATUS:") {
		if timeoutCtx.Err() != nil {
			return Result{Status: StatusError, Detail: "timeout (22s)", LatencyMs: latency, CheckedAt: time.Now()}
		}
		return Result{Status: StatusError, Detail: "tunnel failed", LatencyMs: latency, CheckedAt: time.Now()}
	}

	exitIP := ""
	statusCode := ""
	body := ""
	for _, line := range strings.Split(outStr, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "EXIT_IP:") {
			exitIP = strings.TrimPrefix(line, "EXIT_IP:")
		} else if strings.HasPrefix(line, "STATUS:") {
			statusCode = strings.TrimPrefix(line, "STATUS:")
		} else if line != "" && !strings.Contains(line, "DEPRECATED OPTION") {
			body = line
		}
	}

	if statusCode == "200" {
		return Result{
			Status:    StatusUsable,
			Detail:    fmt.Sprintf("free AI usable (%s)", exitIP),
			LatencyMs: latency,
			CheckedAt: time.Now(),
		}
	} else if statusCode == "429" || strings.Contains(body, "FreeUsageLimitError") {
		return Result{
			Status:    StatusLimited,
			Detail:    fmt.Sprintf("limit reached 429 (%s)", exitIP),
			LatencyMs: latency,
			CheckedAt: time.Now(),
		}
	} else if statusCode == "403" {
		return Result{
			Status:    StatusBlocked,
			Detail:    fmt.Sprintf("Cloudflare 403 (%s)", exitIP),
			LatencyMs: latency,
			CheckedAt: time.Now(),
		}
	}

	return Result{
		Status:    StatusError,
		Detail:    fmt.Sprintf("HTTP %s", statusCode),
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

	// 1. Check fresh cache
	if res, fresh := c.Get(host); fresh {
		return res
	}

	// 2. Enforce minimum interval between network queries to opencode.ai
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

	res := ProbeEndpoint(ctx, client, endpoint)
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
