package vpn

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultNoEgressTTL keeps a relay out of automatic fallback candidates for
// a while after it accepted an OpenVPN session but carried no traffic. The
// TTL is deliberately finite: free relays recover, and a stale mark must not
// hide a working relay forever.
const DefaultNoEgressTTL = 30 * time.Minute

type noEgressFile struct {
	Hosts map[string]time.Time `json:"hosts"`
}

// NoEgressStore records relays whose tunnel reached the connected state but
// failed the first end-to-end HTTPS check. It is safe for concurrent use and
// persists across processes (foreground TUI, re-exec'd daemon, GUI backend)
// so a relay that just wasted a connection attempt is not picked again
// immediately. All I/O errors are non-fatal: a broken or missing file simply
// disables persistence, never the connection path.
type NoEgressStore struct {
	mu    sync.Mutex
	path  string
	ttl   time.Duration
	hosts map[string]time.Time
	now   func() time.Time
}

// NewNoEgressStore loads the store at path and prunes expired entries. An
// empty path disables persistence. A missing or malformed file is treated as
// an empty store.
func NewNoEgressStore(path string, ttl time.Duration) *NoEgressStore {
	if ttl <= 0 {
		ttl = DefaultNoEgressTTL
	}
	s := &NoEgressStore{
		path:  path,
		ttl:   ttl,
		hosts: make(map[string]time.Time),
		now:   time.Now,
	}
	s.load()
	return s
}

// Mark records host as carrying no traffic at the current time.
func (s *NoEgressStore) Mark(host string) {
	host = strings.TrimSpace(host)
	if host == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hosts[host] = s.now()
	s.pruneLocked()
	s.saveLocked()
}

// Is reports whether host is currently marked. Expired marks are pruned on
// read so a relay becomes eligible again as soon as its TTL elapses.
func (s *NoEgressStore) Is(host string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked()
	_, ok := s.hosts[host]
	return ok
}

// TTL returns the configured retention duration.
func (s *NoEgressStore) TTL() time.Duration {
	return s.ttl
}

// Len returns the number of active marks.
func (s *NoEgressStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked()
	return len(s.hosts)
}

// ActiveHosts returns the currently marked hostnames, sorted for stable
// display and tests.
func (s *NoEgressStore) ActiveHosts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked()
	hosts := make([]string, 0, len(s.hosts))
	for host := range s.hosts {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	return hosts
}

// Order keeps the first candidate exactly where the caller put it (an
// explicit pick or the preferred relay) and moves marked relays behind the
// rest of the fallback list. This retains user intent while making automatic
// fallback skip relays known to waste an attempt.
func (s *NoEgressStore) Order(servers []Server) []Server {
	if len(servers) < 2 {
		return servers
	}
	s.mu.Lock()
	s.pruneLocked()
	marked := make(map[string]bool, len(s.hosts))
	for host := range s.hosts {
		marked[host] = true
	}
	s.mu.Unlock()
	if len(marked) == 0 {
		return servers
	}

	out := make([]Server, 0, len(servers))
	out = append(out, servers[0])
	for _, srv := range servers[1:] {
		if !marked[srv.HostName] {
			out = append(out, srv)
		}
	}
	for _, srv := range servers[1:] {
		if marked[srv.HostName] {
			out = append(out, srv)
		}
	}
	return out
}

// Filter returns only unmarked servers. When every server is marked it falls
// back to the original list so a stale cache can never leave the user with
// nothing to connect to.
func (s *NoEgressStore) Filter(servers []Server) []Server {
	if len(servers) == 0 {
		return servers
	}
	s.mu.Lock()
	s.pruneLocked()
	marked := make(map[string]bool, len(s.hosts))
	for host := range s.hosts {
		marked[host] = true
	}
	s.mu.Unlock()
	if len(marked) == 0 {
		return servers
	}

	out := make([]Server, 0, len(servers))
	for _, srv := range servers {
		if !marked[srv.HostName] {
			out = append(out, srv)
		}
	}
	if len(out) == 0 {
		return servers
	}
	return out
}

func (s *NoEgressStore) load() {
	if s.path == "" {
		return
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var f noEgressFile
	if err := json.Unmarshal(data, &f); err != nil || f.Hosts == nil {
		return
	}
	s.mu.Lock()
	for host, at := range f.Hosts {
		if host = strings.TrimSpace(host); host != "" {
			s.hosts[host] = at
		}
	}
	s.pruneLocked()
	s.mu.Unlock()
}

func (s *NoEgressStore) pruneLocked() {
	now := s.now()
	for host, at := range s.hosts {
		if now.Sub(at) >= s.ttl {
			delete(s.hosts, host)
		}
	}
}

func (s *NoEgressStore) saveLocked() {
	if s.path == "" {
		return
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	data, err := json.Marshal(noEgressFile{Hosts: s.hosts})
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".noegress-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	_ = os.Chmod(tmpName, 0o644)
	_ = os.Rename(tmpName, s.path)
}
