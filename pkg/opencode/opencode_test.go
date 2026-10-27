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
