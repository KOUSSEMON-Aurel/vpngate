package opencode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	opencodeprobe "github.com/davegallant/vpngate/docker/opencode-probe"
)

func TestProbeEndpointUsable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.Equal(t, DefaultUserAgent, r.Header.Get("User-Agent"))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"chatcmpl-123","choices":[{"message":{"content":"hello"}}]}`))
	}))
	defer server.Close()

	res := ProbeEndpoint(context.Background(), server.Client(), server.URL)
	assert.Equal(t, StatusUsable, res.Status)
	assert.Contains(t, res.Detail, "usable")
}

func TestProbeEndpointRateLimited(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"FreeUsageLimitError","message":"Free usage limit reached."}}`))
	}))
	defer server.Close()

	res := ProbeEndpoint(context.Background(), server.Client(), server.URL)
	assert.Equal(t, StatusLimited, res.Status)
	assert.Contains(t, res.Detail, "429")
}

func TestProbeEndpointBlocked(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`Just a moment... Enable JavaScript and cookies to continue`))
	}))
	defer server.Close()

	res := ProbeEndpoint(context.Background(), server.Client(), server.URL)
	assert.Equal(t, StatusBlocked, res.Status)
	assert.Contains(t, res.Detail, "403")
}

func TestCheckerCacheAndTTL(t *testing.T) {
	tmpDir := t.TempDir()
	cacheFile := filepath.Join(tmpDir, "opencode.json")

	c := NewChecker(cacheFile)
	c.SetTTL(50 * time.Millisecond)

	host := "vpn123.opengw.net"
	c.Set(host, Result{
		Status:    StatusUsable,
		Detail:    "test",
		CheckedAt: time.Now(),
	})

	// Immediate get is fresh
	res, fresh := c.Get(host)
	assert.True(t, fresh)
	assert.Equal(t, StatusUsable, res.Status)

	// After TTL expires, fresh is false
	time.Sleep(60 * time.Millisecond)
	res, fresh = c.Get(host)
	assert.False(t, fresh)
	assert.Equal(t, StatusUsable, res.Status)

	// Persistence reload
	c2 := NewChecker(cacheFile)
	res2, _ := c2.Get(host)
	assert.Equal(t, StatusUsable, res2.Status)
}

func TestCheckerThrottle(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	tmpDir := t.TempDir()
	c := NewChecker(filepath.Join(tmpDir, "oc.json"))
	c.SetEndpoint(server.URL)
	c.SetMinInterval(50 * time.Millisecond)
	c.SetTTL(1 * time.Millisecond) // expire immediately to test interval wait

	start := time.Now()
	_ = c.CheckHost(context.Background(), server.Client(), "host1")
	_ = c.CheckHost(context.Background(), server.Client(), "host2")
	elapsed := time.Since(start)

	assert.Equal(t, 2, requests)
	assert.GreaterOrEqual(t, elapsed, 45*time.Millisecond)
}

func TestCheckerLoadDiscardsNegativeResultsAndCleansLegacy(t *testing.T) {
	tmpDir := t.TempDir()
	legacyFile := filepath.Join(tmpDir, "opencode.json")
	v2File := filepath.Join(tmpDir, CacheFilename)

	// Create legacy file
	_ = os.WriteFile(legacyFile, []byte(`{"dummy":{"status":"limited"}}`), 0o600)
	assert.FileExists(t, legacyFile)

	// Initialize checker pointing to v2File in the same dir
	c := NewChecker(v2File)
	// Legacy file should have been cleaned up
	assert.NoFileExists(t, legacyFile)

	// Save one usable result and one limited result
	c.Set("good.vpn", Result{
		Status:    StatusUsable,
		Detail:    "ok",
		CheckedAt: time.Now(),
	})
	c.Set("bad.vpn", Result{
		Status:    StatusLimited,
		Detail:    "rate limited",
		CheckedAt: time.Now(),
	})

	// Reload in a new checker instance
	c2 := NewChecker(v2File)

	// Usable should be loaded
	resGood, okGood := c2.Get("good.vpn")
	assert.True(t, okGood)
	assert.Equal(t, StatusUsable, resGood.Status)

	// Limited should NOT be loaded (discarded on startup so nodes start clean)
	resBad, okBad := c2.Get("bad.vpn")
	assert.False(t, okBad)
	assert.Equal(t, StatusUnknown, resBad.Status)

	// GetAll only contains good.vpn
	all := c2.GetAll()
	assert.Contains(t, all, "good.vpn")
	assert.NotContains(t, all, "bad.vpn")
}

func TestParseDockerProbeOutput(t *testing.T) {
	tests := []struct {
		name     string
		out      string
		ctxErr   error
		runErr   error
		status   Status
		contains string
	}{
		{
			name:     "usable",
			out:      "EXIT_IP:203.0.113.7\nSTATUS:200\nMODEL:big-pickle\nBODY:data: {}",
			status:   StatusUsable,
			contains: "203.0.113.7",
		},
		{
			name:     "limited",
			out:      "EXIT_IP:203.0.113.8\nSTATUS:429\nBODY:FreeUsageLimitError",
			status:   StatusLimited,
			contains: "429",
		},
		{
			name:     "blocked",
			out:      "EXIT_IP:203.0.113.9\nSTATUS:403\nBODY:Just a moment",
			status:   StatusBlocked,
			contains: "403",
		},
		{
			name:     "tunnel failure",
			out:      "FAIL_TUNNEL:AUTH_FAILED|SIGTERM",
			status:   StatusError,
			contains: "AUTH_FAILED",
		},
		{
			name:     "probe error",
			out:      "EXIT_IP:203.0.113.10\nERR:TimeoutError request timed out",
			status:   StatusError,
			contains: "TimeoutError",
		},
		{
			name:     "no route",
			out:      "EXIT_IP:203.0.113.11\nSTATUS:000",
			status:   StatusError,
			contains: "no route",
		},
		{
			name:     "timeout",
			out:      "",
			ctxErr:   context.Canceled,
			status:   StatusError,
			contains: "timeout",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := parseDockerProbeOutput(tt.out, 12, tt.ctxErr, tt.runErr)
			assert.Equal(t, tt.status, res.Status)
			assert.Contains(t, res.Detail, tt.contains)
			assert.Equal(t, 12, res.LatencyMs)
		})
	}
}

func TestEmbeddedProbeContext(t *testing.T) {
	for _, name := range []string{"Dockerfile", "probe.ts", "probe_body.json"} {
		data, err := opencodeprobe.Files.ReadFile(name)
		assert.NoError(t, err)
		assert.NotEmpty(t, data)
	}
}
