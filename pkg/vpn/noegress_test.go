package vpn

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testServers(hosts ...string) []Server {
	servers := make([]Server, 0, len(hosts))
	for _, host := range hosts {
		servers = append(servers, Server{HostName: host})
	}
	return servers
}

func hostNames(servers []Server) []string {
	hosts := make([]string, 0, len(servers))
	for _, s := range servers {
		hosts = append(hosts, s.HostName)
	}
	return hosts
}

func TestNoEgressStorePersistsAndExpires(t *testing.T) {
	path := filepath.Join(t.TempDir(), "noegress.json")
	now := time.Now().Truncate(time.Second)

	store := NewNoEgressStore(path, 30*time.Minute)
	store.now = func() time.Time { return now }
	store.Mark("vpn1")
	if !store.Is("vpn1") {
		t.Fatal("mark not visible in the same store")
	}

	reloaded := NewNoEgressStore(path, 30*time.Minute)
	reloaded.now = func() time.Time { return now.Add(29 * time.Minute) }
	if !reloaded.Is("vpn1") {
		t.Fatal("mark did not survive reload")
	}

	reloaded.now = func() time.Time { return now.Add(31 * time.Minute) }
	if reloaded.Is("vpn1") {
		t.Fatal("expired mark still active")
	}
	if got := reloaded.Len(); got != 0 {
		t.Fatalf("expired mark still counted: %d", got)
	}
}

func TestNoEgressStoreOrderKeepsFirstAndMovesMarkedBack(t *testing.T) {
	store := NewNoEgressStore("", time.Hour)
	store.Mark("b")

	got := hostNames(store.Order(testServers("a", "b", "c", "d")))
	want := []string{"a", "c", "d", "b"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestNoEgressStoreFilterFallsBackWhenAllMarked(t *testing.T) {
	store := NewNoEgressStore("", time.Hour)
	servers := testServers("a", "b")

	if got := hostNames(store.Filter(servers)); len(got) != 2 {
		t.Fatalf("unmarked filter dropped servers: %v", got)
	}

	store.Mark("a")
	store.Mark("b")
	if got := hostNames(store.Filter(servers)); len(got) != 2 {
		t.Fatalf("all-marked filter should fall back, got %v", got)
	}
}

func TestNoEgressStoreIgnoresMalformedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "noegress.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := NewNoEgressStore(path, time.Hour)
	if store.Len() != 0 {
		t.Fatalf("malformed file produced marks: %v", store.ActiveHosts())
	}
	store.Mark("vpn1")
	if !store.Is("vpn1") {
		t.Fatal("store unusable after malformed file")
	}
}

func TestNoEgressStoreEmptyPathDoesNotPersist(t *testing.T) {
	store := NewNoEgressStore("", time.Hour)
	store.Mark("vpn1")
	if !store.Is("vpn1") {
		t.Fatal("in-memory mark lost")
	}
}
