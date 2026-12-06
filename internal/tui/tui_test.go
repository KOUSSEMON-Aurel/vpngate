package tui

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/davegallant/vpngate/pkg/opencode"
	"github.com/davegallant/vpngate/pkg/vpn"
	"github.com/muesli/termenv"
)

func testServer(name string) vpn.Server {
	return vpn.Server{
		HostName:     name,
		CountryLong:  "Japan",
		CountryShort: "JP",
		Score:        10,
	}
}

func TestStatusIcon(t *testing.T) {
	cases := map[vpn.ProbeStatus]string{
		vpn.ProbeWorking:     "●",
		vpn.ProbeAuthFailed:  "◐",
		vpn.ProbeNoEgress:    "⊘",
		vpn.ProbeChecking:    "…",
		vpn.ProbeUnreachable: "○",
		vpn.ProbeTimeout:     "◌",
	}
	for status, want := range cases {
		if got := statusIcon(status); got != want {
			t.Errorf("statusIcon(%v) = %q, want %q", status, got, want)
		}
	}
}

func TestCountryFlag(t *testing.T) {
	if got := countryFlag("jp"); got != "🇯🇵" {
		t.Errorf("countryFlag(jp) = %q", got)
	}
	if got := countryFlag("fr"); got != "🇫🇷" {
		t.Errorf("countryFlag(fr) = %q", got)
	}
	if got := countryFlag(""); got != "" {
		t.Errorf("countryFlag('') = %q, want empty", got)
	}
	if got := countryFlag("USA"); got != "" {
		t.Errorf("countryFlag(USA) = %q, want empty", got)
	}
}

func TestDisplayServersSortsWorkingFirstByLatency(t *testing.T) {
	a := testServer("a")
	b := testServer("b")
	c := testServer("c")
	d := testServer("d")

	m := &model{
		servers: []vpn.Server{c, a, d, b},
		results: map[string]vpn.ProbeResult{
			"b": {Status: vpn.ProbeWorking, LatencyMs: 80},
			"c": {Status: vpn.ProbeWorking, LatencyMs: 20},
			"a": {Status: vpn.ProbeAuthFailed},
			// d has no result (unknown)
		},
		mode:        ModeSelect,
		workingOnly: true,
	}

	got := m.displayServers()
	if len(got) != 2 {
		t.Fatalf("expected 2 working servers, got %d: %v", len(got), got)
	}
	if got[0].HostName != "c" || got[1].HostName != "b" {
		t.Fatalf("expected working sorted by latency [c b], got %v", got)
	}
}

func TestDisplayServersFallbackOrder(t *testing.T) {
	a := testServer("a")
	b := testServer("b")
	c := testServer("c")

	m := &model{
		servers: []vpn.Server{b, a, c},
		results: map[string]vpn.ProbeResult{
			"b": {Status: vpn.ProbeWorking, LatencyMs: 10},
			"c": {Status: vpn.ProbeAuthFailed},
		},
		workingOnly: false,
	}

	got := m.displayServers()
	if got[0].HostName != "b" {
		t.Fatalf("expected working first, got %v", got)
	}
	if got[1].HostName != "c" {
		t.Fatalf("expected auth_failed second, got %v", got)
	}
	if got[2].HostName != "a" {
		t.Fatalf("expected unknown last, got %v", got)
	}
}

func TestDisplayServersSearchMatchesSource(t *testing.T) {
	a := testServer("a")
	a.Source = vpn.SourceVpnbook
	b := testServer("b")
	b.Source = vpn.SourceVpngate

	m := &model{
		servers:     []vpn.Server{a, b},
		results:     map[string]vpn.ProbeResult{},
		workingOnly: false,
		filter:      "vpnbook",
	}

	got := m.displayServers()
	if len(got) != 1 {
		t.Fatalf("expected 1 server matching source search, got %d: %v", len(got), got)
	}
	if got[0].HostName != "a" {
		t.Fatalf("expected vpnbook server a, got %v", got)
	}
}

func TestViewRendersStatusAndFooter(t *testing.T) {
	a := testServer("a")
	m := &model{
		servers: []vpn.Server{a},
		results: map[string]vpn.ProbeResult{
			"a": {Status: vpn.ProbeWorking, LatencyMs: 42},
		},
		ocResults:  map[string]opencode.Result{},
		mode:       ModeBrowse,
		round:      3,
		cursorHost: "a",
		width:      160,
		height:     24,
		quitting:   false,
	}

	out := m.View()
	for _, want := range []string{"a", "Japan", "working", "42ms", "round 3", "[q] quit", "1 working"} {
		if !strings.Contains(out, want) {
			t.Errorf("View() missing %q in:\n%s", want, out)
		}
	}
}

func TestViewHiddenWhenQuitting(t *testing.T) {
	m := &model{quitting: true}
	if out := m.View(); out != "" {
		t.Errorf("expected empty view when quitting, got %q", out)
	}
}

func TestViewWithGeoShowsMapAndLocation(t *testing.T) {
	a := testServer("a")
	m := &model{
		servers: []vpn.Server{a},
		results: map[string]vpn.ProbeResult{
			"a": {Status: vpn.ProbeWorking, LatencyMs: 42},
		},
		mode:       ModeBrowse,
		round:      3,
		cursorHost: "a",
		width:      140,
		height:     24,
		geo: geoInfo{
			loaded: true,
			code:   "FR",
			name:   "France",
			city:   "Paris",
		},
	}

	out := m.View()
	for _, want := range []string{"YOU", "●", "France", "Paris", "🇫🇷"} {
		if !strings.Contains(out, want) {
			t.Errorf("View() missing %q in:\n%s", want, out)
		}
	}
}

func TestViewWithoutGeoFallsBack(t *testing.T) {
	a := testServer("a")
	m := &model{
		servers: []vpn.Server{a},
		results: map[string]vpn.ProbeResult{
			"a": {Status: vpn.ProbeWorking, LatencyMs: 42},
		},
		mode:       ModeBrowse,
		round:      1,
		cursorHost: "a",
		width:      140,
		height:     24,
	}
	out := m.View()
	if n := strings.Count(out, "locating"); n != 2 {
		t.Errorf("View() should show locating fallback twice (map + geo bar), got %d in:\n%s", n, out)
	}
	// The map column must not pin a marker before geo resolves. Status icons
	// also use "●", so scope the check to the map region (below the "YOU"
	// header, right-hand column).
	lines := strings.Split(out, "\n")
	youIdx := -1
	for i, l := range lines {
		if strings.Contains(l, "YOU") {
			youIdx = i
			break
		}
	}
	if youIdx < 0 {
		t.Fatalf("View() missing YOU header in:\n%s", out)
	}
	for _, l := range lines[youIdx+1 : youIdx+1+11] {
		mapCol := ""
		if len(l) > 30 {
			mapCol = l[len(l)-30:]
		}
		if strings.Contains(mapCol, "●") {
			t.Errorf("map column pinned a marker without geo in line %q", l)
		}
	}
}

func TestViewShowsMapAtNarrowWidth(t *testing.T) {
	a := testServer("a-long-hostname.example")
	m := &model{
		servers: []vpn.Server{a},
		results: map[string]vpn.ProbeResult{
			"a": {Status: vpn.ProbeWorking, LatencyMs: 42},
		},
		mode:       ModeBrowse,
		round:      1,
		cursorHost: "a",
		width:      80,
		height:     24,
		geo: geoInfo{
			loaded: true,
			code:   "FR",
			name:   "France",
			city:   "Paris",
		},
	}
	out := m.View()
	if !strings.Contains(out, "YOU") {
		t.Errorf("View() should show the world map at 80 columns, got:\n%s", out)
	}
	if strings.Contains(out, "SCORE") {
		t.Errorf("View() at 80 cols should drop the SCORE column (compact layout), got:\n%s", out)
	}
}

func TestLandAt(t *testing.T) {
	land := func(lat, lon float64) bool { return landAt(lat, lon) }
	cases := []struct {
		lat, lon float64
		want     bool
	}{
		{51.5, -0.1, true},   // London
		{48.8, 2.3, true},    // Paris
		{35.6, 139.7, true},  // Tokyo
		{-33.8, 151.2, true}, // Sydney
		{0, 0, false},        // Gulf of Guinea (ocean)
		{0, -130, false},     // mid-Pacific
		{-14.5, -48.2, true}, // central Brazil
		{30, 20, true},       // Sahara
		{90, 0, false},       // North Pole (Arctic ocean)
		{-90, 0, true},       // South Pole (Antarctica)
	}
	for _, c := range cases {
		if got := land(c.lat, c.lon); got != c.want {
			t.Errorf("landAt(%v, %v) = %v, want %v", c.lat, c.lon, got, c.want)
		}
	}
}

func TestGlobeRendersWithinColumnAndPinsMarker(t *testing.T) {
	a := testServer("a")
	m := &model{
		servers: []vpn.Server{a},
		results: map[string]vpn.ProbeResult{
			"a": {Status: vpn.ProbeWorking, LatencyMs: 42},
		},
		mode:       ModeBrowse,
		round:      1,
		cursorHost: "a",
		width:      140,
		height:     24,
		globeRot:   0,
		geo: geoInfo{
			loaded: true,
			code:   "JP",
			name:   "Japan",
			city:   "Tokyo",
		},
	}

	gv := m.globeView()
	if gv == nil {
		t.Fatal("globeView() returned nil at 140x24")
	}
	// 12 rows -> radius 7 -> disc 2*7+3 = 17 columns; the list body is capped
	// at its natural 90 columns, so the globe column is 140-90-1 = 49 with
	// the disc centred inside it.
	if gv.width != 49 {
		t.Errorf("globeView width = %d, want 49", gv.width)
	}
	if len(gv.lines) != 17 {
		t.Errorf("globeView has %d lines, want 17", len(gv.lines))
	}

	// Japan sits behind the globe at rotation 0, so the pin must not be
	// drawn on the front face (mirrored to a wrong spot, the pre-fix bug)
	// but as a dim rim marker at Tokyo's screen azimuth.
	pinned := false
	for _, l := range gv.lines {
		if vw := lipgloss.Width(l); vw > gv.width {
			t.Errorf("globe line exceeds column width %d: %q (%d)", gv.width, l, vw)
		}
		if strings.Contains(l, "●") {
			t.Errorf("back-side Japan marker rendered on the front face in:\n%s", strings.Join(gv.lines, "\n"))
		}
		if strings.Contains(l, "•") {
			pinned = true
		}
	}
	if !pinned {
		t.Errorf("globeView did not rim-pin the Japan marker in:\n%s", strings.Join(gv.lines, "\n"))
	}

	// The rim marker must sit on the disc rim along Japan's azimuth.
	u, v, vis := projectPoint(35.68, 139.69, 0, math.Sin(15*math.Pi/180), math.Cos(15*math.Pi/180))
	if vis {
		t.Fatalf("Japan must be behind the globe at rotation 0, got visible (u=%f v=%f)", u, v)
	}
	rx, ry := rimCell(u, v, 7)
	if rx*rx+ry*ry > 64 || math.Abs(math.Atan2(float64(ry), float64(rx))-math.Atan2(v, u)) > 8*math.Pi/180 {
		t.Errorf("rimCell(%f,%f) = (%d,%d) not on the rim along the azimuth", u, v, rx, ry)
	}
	leftPad := (gv.width - len(gv.lines[1])) / 2
	wantCol := leftPad + 1 + rx + 7 // leftPad + disc offset + i
	wantRow := 1 + ry + 7           // title line + j + r
	if l := gv.lines[wantRow]; !strings.Contains(l, "•") {
		t.Errorf("rim marker at row %d col %d missing in line %q", wantRow, wantCol, l)
	}
}

func TestGlobePinsExactCoordsAndVpnMarker(t *testing.T) {
	a := testServer("a")
	base := func() *model {
		return &model{
			servers: []vpn.Server{a},
			results: map[string]vpn.ProbeResult{
				"a": {Status: vpn.ProbeWorking, LatencyMs: 42},
			},
			mode:       ModeBrowse,
			round:      1,
			cursorHost: "a",
			width:      140,
			height:     24,
			globeRot:   0,
		}
	}

	// Exact API coordinates win over the country table fallback.
	m := base()
	m.geo = geoInfo{loaded: true, code: "BJ", name: "Benin", city: "Abomey-Calavi", lat: 6.4485, lon: 2.3557}
	out := strings.Join(m.globeView().lines, "\n")
	if !strings.Contains(out, "YOU") || !strings.Contains(out, "●") {
		t.Errorf("globe with exact coords missing YOU marker in:\n%s", out)
	}

	// A VPN exit is labelled VPN and pinned with the VPN colour. Force a
	// colour profile so lipgloss emits ANSI codes and the two markers
	// actually differ (without a profile every style renders plain).
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)
	m = base()
	m.geo = geoInfo{loaded: true, code: "NL", name: "Netherlands", city: "Amsterdam", lat: 52.37, lon: 4.89, vpn: true}
	gv := m.globeView()
	out = strings.Join(gv.lines, "\n")
	if !strings.Contains(out, "VPN") {
		t.Errorf("globe with vpn geo missing VPN label in:\n%s", out)
	}
	vpnDot := styleMarkerVpn.Render("●")
	youDot := styleMarker.Render("●")
	if !strings.Contains(out, vpnDot) {
		t.Errorf("globe with vpn geo missing VPN-coloured marker (have YOU dot %q) in:\n%s", youDot, out)
	}
	if strings.Contains(out, youDot) {
		t.Errorf("globe with vpn geo must not use the plain YOU marker in:\n%s", out)
	}

	// The cache is reused while nothing changed and rebuilt when dirtied.
	m = base()
	m.geo = geoInfo{loaded: true, code: "JP", name: "Japan", lat: 36.2, lon: 138.3}
	first := m.globeView()
	if second := m.globeView(); second != first {
		t.Error("globeView() rebuilt while clean; cache must be reused")
	}
	m.globeDirty = true
	if second := m.globeView(); second == first {
		t.Error("globeView() reused cache while dirty")
	}
}

func TestGlobeHiddenWhenShort(t *testing.T) {
	a := testServer("a")
	m := &model{
		servers: []vpn.Server{a},
		results: map[string]vpn.ProbeResult{
			"a": {Status: vpn.ProbeWorking, LatencyMs: 42},
		},
		width:  140,
		height: 12, // visibleRows = 6 < 7 -> no globe
	}
	if gv := m.globeView(); gv != nil {
		t.Errorf("globeView() should be nil at height 12, got width %d", gv.width)
	}
}

// The globe and the bottom location bar must follow the tunnel exit once a
// connection is up, not keep pinning the location resolved at startup.
func TestViewShowsTunnelExitWhileConnected(t *testing.T) {
	a := testServer("a")
	m := &model{
		servers: []vpn.Server{a},
		results: map[string]vpn.ProbeResult{
			"a": {Status: vpn.ProbeWorking, LatencyMs: 42},
		},
		mode:       ModeBrowse,
		round:      1,
		cursorHost: "a",
		width:      140,
		height:     24,
		geo: geoInfo{
			loaded: true,
			code:   "BJ",
			name:   "Benin",
			city:   "Abomey-Calavi",
		},
		connect: &connectState{
			server:    a, // JP in the server table
			connected: true,
			exitIP:    "185.250.249.92",
			exitCC:    "DE",
			exitGeo:   "Germany Neu-Anspach",
		},
	}
	out := m.View()
	for _, want := range []string{"YOU", "VPN", "🇩🇪", "🇧🇯", "Germany Neu-Anspach", "via VPN"} {
		if !strings.Contains(out, want) {
			t.Errorf("View() while connected missing %q in:\n%s", want, out)
		}
	}
	// The home pin stays red, the exit pin turns blue, and the startup
	// location is only a pin, never the label of the current location.
	if !strings.Contains(out, styleMarker.Render("●")) {
		t.Errorf("View() while connected missing the red home pin in:\n%s", out)
	}
	if !strings.Contains(out, styleMarkerVpn.Render("●")) {
		t.Errorf("View() while connected missing the blue exit pin in:\n%s", out)
	}
	for _, forbid := range []string{"Benin", "Abomey-Calavi"} {
		if strings.Contains(out, forbid) {
			t.Errorf("View() while connected still shows %q (startup location) in:\n%s", forbid, out)
		}
	}
}

// Without a verified exit marker the connected UI falls back to the relay's
// declared country, still labelled as a VPN exit.
func TestViewShowsRelayCountryFallbackWhileConnected(t *testing.T) {
	a := testServer("a") // JP / Japan
	m := &model{
		servers: []vpn.Server{a},
		results: map[string]vpn.ProbeResult{
			"a": {Status: vpn.ProbeWorking, LatencyMs: 42},
		},
		mode:       ModeBrowse,
		round:      1,
		cursorHost: "a",
		width:      140,
		height:     24,
		connect: &connectState{
			server:    a,
			connected: true,
		},
	}
	out := m.View()
	for _, want := range []string{"VPN", "🇯🇵", "Japan", "via VPN"} {
		if !strings.Contains(out, want) {
			t.Errorf("View() fallback missing %q in:\n%s", want, out)
		}
	}
}

// The globe grows with the terminal: a taller and wider terminal gets a
// bigger disc, and a narrow one still keeps the globe as long as the list
// keeps its minimum width.
func TestGlobeGrowsWithTerminal(t *testing.T) {
	big := &model{
		width:   200,
		height:  36, // rows 24 -> radius 13 -> disc 29
		servers: []vpn.Server{testServer("a")},
		results: map[string]vpn.ProbeResult{"a": {Status: vpn.ProbeWorking, LatencyMs: 42}},
	}
	gv := big.globeView()
	if gv == nil {
		t.Fatal("globeView() nil at 200x36")
	}
	// Long rows outgrow the list's natural width, so every extra column up
	// to the frame height becomes globe column: 200-90-1.
	if gv.width != 109 {
		t.Errorf("globeView width = %d, want 109 at 200x36", gv.width)
	}
	if len(gv.lines) != 29 { // body height at 36 rows
		t.Errorf("globeView has %d lines, want 29 at 200x36", len(gv.lines))
	}

	reallyBig := &model{
		width:   210,
		height:  50, // rows 40 -> disc fills the whole body height
		servers: []vpn.Server{testServer("a")},
		results: map[string]vpn.ProbeResult{"a": {Status: vpn.ProbeWorking, LatencyMs: 42}},
	}
	if gv := reallyBig.globeView(); gv == nil {
		t.Error("globeView() nil at 210x50")
	} else if gv.width != 119 { // 210-90-1
		t.Errorf("globeView width = %d, want 119 at 210x50", gv.width)
	}

	narrow := &model{
		width:   70,
		height:  24,
		servers: []vpn.Server{testServer("a")},
		results: map[string]vpn.ProbeResult{"a": {Status: vpn.ProbeWorking, LatencyMs: 42}},
	}
	if gv := narrow.globeView(); gv == nil {
		t.Error("globeView() nil at 70x24, radius should still fit")
	} else if gv.width != 17 {
		t.Errorf("globeView width = %d, want 17 at 70x24", gv.width)
	}
}

// truncate must count display columns, not runes: a flag emoji is two
// columns, so cutting at a tight width must never overflow.
func TestTruncateRespectsDisplayWidth(t *testing.T) {
	jp := "\U0001F1EF\U0001F1F5" // 🇯🇵, 2 columns
	out := truncate(jp+jp+"X", 4)
	if w := lipgloss.Width(out); w > 4 {
		t.Errorf("truncate(%q, 4) = %q with %d columns, want <= 4", jp+jp+"X", out, w)
	}
	if !strings.Contains(out, "…") {
		t.Errorf("truncate(%q, 4) should end with ellipsis, got %q", jp+jp+"X", out)
	}
	for _, s := range []string{jp, jp + jp, jp + "a"} {
		if out := truncate(s, lipgloss.Width(s)); out != s {
			t.Errorf("truncate(%q, %d) altered the string: %q", s, lipgloss.Width(s), out)
		}
	}
}

// The title bar pads its content with one space per side; it must never
// exceed the terminal width after rendering.
func TestTitleBarNeverExceedsWidth(t *testing.T) {
	m := &model{
		width:   60,
		height:  24,
		servers: []vpn.Server{testServer("a")},
		results: map[string]vpn.ProbeResult{"a": {Status: vpn.ProbeWorking, LatencyMs: 42}},
	}
	for _, w := range []int{40, 60, 80, 100, 140} {
		m.width = w
		if vw := lipgloss.Width(m.titleBar(w)); vw > w {
			t.Errorf("titleBar at width %d renders %d columns: %q", w, vw, m.titleBar(w))
		}
	}
}

// The connection log panel keeps the globe column on the right and never
// exceeds the terminal width.
func TestConnPanelKeepsGlobeColumn(t *testing.T) {
	a := testServer("a")
	m := &model{
		servers: []vpn.Server{a},
		results: map[string]vpn.ProbeResult{
			"a": {Status: vpn.ProbeWorking, LatencyMs: 42},
		},
		mode:       ModeBrowse,
		round:      1,
		cursorHost: "a",
		width:      140,
		height:     24,
		geo: geoInfo{
			loaded: true,
			code:   "FR",
			name:   "France",
			city:   "Paris",
		},
		connect: &connectState{
			server:    a,
			connected: true,
			exitIP:    "185.250.249.92",
			exitCC:    "DE",
			exitGeo:   "Germany Neu-Anspach",
			lines:     []string{"[vpngate] connected via " + a.HostName, "[vpngate] exit IP: 185.250.249.92"},
		},
		connPanel: true,
	}
	out := m.View()
	for _, want := range []string{"VPN", "🇩🇪", "Germany Neu-Anspach", "exit IP: 185.250.249.92"} {
		if !strings.Contains(out, want) {
			t.Errorf("connPanel View() missing %q in:\n%s", want, out)
		}
	}
	for _, l := range strings.Split(out, "\n") {
		if vw := lipgloss.Width(l); vw > 140 {
			t.Errorf("connPanel line exceeds 140 columns: %d -> %q", vw, l)
		}
	}
}

func TestViewLinesNeverExceedWidth(t *testing.T) {
	a := testServer("a-long-hostname.example.com")
	for _, width := range []int{60, 80, 100, 140, 200} {
		m := &model{
			servers: []vpn.Server{a},
			results: map[string]vpn.ProbeResult{
				"a": {Status: vpn.ProbeWorking, LatencyMs: 1234},
			},
			mode:       ModeBrowse,
			round:      3,
			cursorHost: "a",
			width:      width,
			height:     24,
			geo: geoInfo{
				loaded: true,
				code:   "FR",
				name:   "France",
				city:   "Paris",
			},
		}
		for i, l := range strings.Split(m.View(), "\n") {
			if vw := lipgloss.Width(l); vw > width {
				t.Errorf("width %d: line %d is %d visible columns wide:\n%q", width, i, vw, l)
			}
		}
	}
}

func TestDisplayServersOrderStableWithinRound(t *testing.T) {
	a, b, c, d := testServer("a"), testServer("b"), testServer("c"), testServer("d")
	m := &model{
		servers: []vpn.Server{c, a, d, b},
		results: map[string]vpn.ProbeResult{
			"b": {Status: vpn.ProbeWorking, LatencyMs: 80},
			"c": {Status: vpn.ProbeWorking, LatencyMs: 20},
			"a": {Status: vpn.ProbeAuthFailed},
		},
		round: 7,
	}

	first := m.displayServers()

	// Same round: latency flips and a new result appears, but the row order
	// must stay frozen so the cursor does not jump mid-round.
	m.results["b"] = vpn.ProbeResult{Status: vpn.ProbeWorking, LatencyMs: 10}
	m.results["d"] = vpn.ProbeResult{Status: vpn.ProbeWorking, LatencyMs: 5}

	second := m.displayServers()
	if len(first) != len(second) {
		t.Fatalf("length changed: %v vs %v", first, second)
	}
	for i := range first {
		if first[i].HostName != second[i].HostName {
			t.Fatalf("order changed mid-round at %d: %v vs %v", i, first, second)
		}
	}

	// Advancing the round lets the new order through.
	m.round = 8
	third := m.displayServers()
	if third[0].HostName != "d" {
		t.Fatalf("expected new fastest first after round advance, got %v", third)
	}
}

// TestViewFitsHeightEverySize asserts the responsive invariant: at any real
// terminal height the rendered frame is never taller than the terminal, the
// title bar always stays on line 0, and at least one list row is visible. As
// the terminal shrinks the least important chrome (geo bar, footer, detail,
// blank, header, separator, status) is hidden rather than overflowed.
func TestViewFitsHeightEverySize(t *testing.T) {
	servers := []vpn.Server{}
	for i := 0; i < 30; i++ {
		servers = append(servers, testServer(string(rune('a'+i))))
	}
	results := map[string]vpn.ProbeResult{}
	for _, s := range servers {
		results[s.HostName] = vpn.ProbeResult{Status: vpn.ProbeWorking, LatencyMs: 42}
	}

	for height := 3; height <= 40; height++ {
		for _, width := range []int{30, 50, 80, 140} {
			m := &model{
				servers:    servers,
				results:    results,
				mode:       ModeBrowse,
				round:      1,
				cursorHost: "a",
				width:      width,
				height:     height,
				globeRot:   0,
				geo: geoInfo{
					loaded: true,
					code:   "JP",
					name:   "Japan",
					city:   "Tokyo",
				},
			}
			fl := m.frameLayout()
			if got := fl.rows; got < 1 {
				t.Errorf("%dx%d: rows %d < 1", width, height, got)
			}
			frameH := frameHeight(fl)
			if frameH > height {
				t.Errorf("%dx%d: frame height %d > terminal %d (\n%+v)", width, height, frameH, height, fl)
			}

			lines := strings.Split(strings.TrimRight(m.View(), "\n"), "\n")
			if len(lines) > height {
				t.Errorf("%dx%d: View() emitted %d lines, terminal is %d", width, height, len(lines), height)
			}
			if got := lines[0]; !strings.Contains(got, "vpngate") {
				t.Errorf("%dx%d: title lost from line 0: %q", width, height, got)
			}
		}
	}
}

// buildModel returns a select-mode model with two working servers and one
// down server, sized 80x24, ready for key tests.
func buildModel(connectFn func(ctx context.Context, server vpn.Server, results map[string]vpn.ProbeResult, emit func(string)) error) *model {
	return &model{
		servers: []vpn.Server{testServer("good"), testServer("bad")},
		results: map[string]vpn.ProbeResult{
			"good": {Status: vpn.ProbeWorking, LatencyMs: 20},
			"bad":  {Status: vpn.ProbeUnreachable},
		},
		mode:       ModeSelect,
		cursorHost: "good",
		width:      80,
		height:     24,
		round:      1,
		ctx:        context.Background(),
		connectFn:  connectFn,
	}
}

func TestEnterBlockedOnDownServer(t *testing.T) {
	started := false
	m := buildModel(func(ctx context.Context, server vpn.Server, results map[string]vpn.ProbeResult, emit func(string)) error {
		started = true
		return nil
	})

	// Move the cursor to the down server.
	m.move(1)
	m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})

	if started {
		t.Error("connection started on a down server")
	}
	if m.blockMsg == "" {
		t.Error("expected a block message for a down server")
	}
	if m.connect != nil {
		t.Error("no connection state expected")
	}
}

func TestEnterBlockedWhileChecking(t *testing.T) {
	started := false
	m := buildModel(func(ctx context.Context, server vpn.Server, results map[string]vpn.ProbeResult, emit func(string)) error {
		started = true
		return nil
	})
	m.results["good"] = vpn.ProbeResult{Status: vpn.ProbeChecking}

	m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})

	if started {
		t.Error("connection started while the server is still being evaluated")
	}
	if m.blockMsg == "" {
		t.Error("expected a block message while checking")
	}
}

func TestEnterAllowsWorkingServer(t *testing.T) {
	startedCh := make(chan struct{}, 1)
	m := buildModel(func(ctx context.Context, server vpn.Server, results map[string]vpn.ProbeResult, emit func(string)) error {
		startedCh <- struct{}{}
		<-ctx.Done()
		return nil
	})

	m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})

	select {
	case <-startedCh:
	case <-time.After(2 * time.Second):
		t.Error("connection not started on a working server")
	}
	if m.connect == nil || m.connect.server.HostName != "good" {
		t.Errorf("connect state missing or wrong server: %+v", m.connect)
	}
	if m.connPanel {
		t.Error("list must stay the base view after Enter")
	}
}

func TestLeftRightTogglesLogPanel(t *testing.T) {
	m := buildModel(func(ctx context.Context, server vpn.Server, results map[string]vpn.ProbeResult, emit func(string)) error {
		<-ctx.Done()
		return nil
	})
	m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})

	// Left opens the panel.
	m.handleKey(tea.KeyMsg{Type: tea.KeyLeft})
	if !m.connPanel {
		t.Error("left arrow did not open the log panel")
	}

	// The panel view shows the log content; the list view does not.
	m.connect.lines = []string{"Initialization Sequence Completed", "tunnel verified: HTTPS 204"}
	if !strings.Contains(m.View(), "Initialization Sequence Completed") {
		t.Error("panel view does not render log lines")
	}

	// Right closes the panel back to the list.
	m.handleKey(tea.KeyMsg{Type: tea.KeyRight})
	if m.connPanel {
		t.Error("right arrow did not close the log panel")
	}
	if strings.Contains(m.View(), "Initialization Sequence Completed") {
		t.Error("list view must not render log lines")
	}
	if !strings.Contains(m.View(), "good") {
		t.Error("list view must remain visible after closing the panel")
	}
}

func TestConnectedRowGetsMarker(t *testing.T) {
	m := buildModel(func(ctx context.Context, server vpn.Server, results map[string]vpn.ProbeResult, emit func(string)) error {
		<-ctx.Done()
		return nil
	})
	m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	m.connect.connected = true
	m.connect.lines = []string{"Initialization Sequence Completed"}

	view := m.View()
	if !strings.Contains(view, "▶") {
		t.Error("connected row should show the ▶ marker")
	}
	if !strings.Contains(view, "connected") {
		t.Error("footer should show the connected status")
	}
}

func TestStopClearsConnectionState(t *testing.T) {
	m := buildModel(func(ctx context.Context, server vpn.Server, results map[string]vpn.ProbeResult, emit func(string)) error {
		<-ctx.Done()
		return nil
	})
	m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	m.connect.connected = true
	m.connPanel = true

	m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})

	if m.connect == nil || !m.connect.canceled {
		t.Error("q should request a stop and keep state until openvpn exits")
	}

	// Once openvpn has exited, the done message clears the state and the
	// panel, returning the user to the bare list.
	nm, _ := m.Update(connMsg{done: true})
	if nm.(*model).connect != nil {
		t.Error("done message must clear the connection state")
	}
	if nm.(*model).connPanel {
		t.Error("done message must close the log panel")
	}
}

func TestPanelScrollClamps(t *testing.T) {
	m := buildModel(func(ctx context.Context, server vpn.Server, results map[string]vpn.ProbeResult, emit func(string)) error {
		<-ctx.Done()
		return nil
	})
	m.connect = &connectState{server: m.servers[0]}
	m.connect.lines = []string{"l1", "l2", "l3"}

	m.connScroll(5)
	if m.connBottom != 2 {
		t.Errorf("scroll past top clamped to %d, want 2", m.connBottom)
	}
	m.connScroll(-10)
	if m.connBottom != 0 {
		t.Errorf("scroll past bottom clamped to %d, want 0", m.connBottom)
	}
	m.connScrollHome()
	if m.connBottom != 2 {
		t.Errorf("home should jump to the oldest line, got %d", m.connBottom)
	}
	m.connScrollEnd()
	if m.connBottom != 0 {
		t.Errorf("end should pin to the newest line, got %d", m.connBottom)
	}
}

// TestApplyConnLineTracksRealRelay verifies the streamed markers update the
// connection state: which relay really initialized the tunnel, the verified
// exit geolocation, and tunnel drops.
func TestApplyConnLineTracksRealRelay(t *testing.T) {
	m := buildModel(func(ctx context.Context, server vpn.Server, results map[string]vpn.ProbeResult, emit func(string)) error {
		return nil
	})
	m.connect = &connectState{server: m.servers[0]}
	m.connect.connected = false

	m.applyConnLine("[vpngate] connected via bad")
	if !m.connect.connected {
		t.Error("connected marker did not flag the tunnel as up")
	}
	if m.connect.server.HostName != "bad" {
		t.Errorf("relay not tracked: connection shows %s", m.connect.server.HostName)
	}

	m.applyConnLine("[vpngate] exit: 219.100.37.63 · JP Japan")
	if m.connect.exitIP != "219.100.37.63" || m.connect.exitCC != "JP" || m.connect.exitGeo != "Japan" {
		t.Errorf("exit geo not parsed: %+v", m.connect)
	}

	m.applyConnLine("[vpngate] tunnel dropped; reconnecting…")
	if m.connect.connected {
		t.Error("tunnel still flagged up after drop marker")
	}

	m.noEgress = vpn.NewNoEgressStore("", time.Minute)
	m.applyConnLine("[vpngate] connected via bad")
	m.applyConnLine("[vpngate] no data path via bad")
	if !m.noEgress.Is("bad") {
		t.Error("no-data-path marker was not stored")
	}
	if got := m.results["bad"].Status; got != vpn.ProbeNoEgress {
		t.Errorf("no-data-path marker did not set status: %q", got)
	}
	m.applyConnLine("Relay bad has no data path, trying next relay…")
	if m.connect.connected {
		t.Error("tunnel still flagged up after no-data-path marker")
	}
}

// TestParseExitLine verifies the exit marker payload split.
func TestParseExitLine(t *testing.T) {
	ip, cc, geo, ok := parseExitLine("219.100.37.63 · JP Japan")
	if !ok || ip != "219.100.37.63" || cc != "JP" || geo != "Japan" {
		t.Fatalf("bad parse: %q %q %q %v", ip, cc, geo, ok)
	}
	if _, _, _, ok := parseExitLine("garbage"); ok {
		t.Fatal("garbage accepted")
	}
}

// TestPinTracksGeographyAcrossRotation verifies the home pin never wanders:
// at every rotation it either sits on the exact front-face cell of its
// location, or on the rim along its azimuth when the location has rotated
// behind the globe. The pre-cached position must also match after dirtying.
func TestPinTracksGeographyAcrossRotation(t *testing.T) {
	const (
		lat, lon = 6.4485, 2.3557
	) // Benin
	newModel := func() *model {
		return &model{
			width:   210, // rows 40 -> radius 21 -> disc 45
			height:  50,
			servers: []vpn.Server{testServer("a")},
			results: map[string]vpn.ProbeResult{"a": {Status: vpn.ProbeWorking, LatencyMs: 42}},
			mode:    ModeBrowse, round: 1, cursorHost: "a",
			geo: geoInfo{loaded: true, code: "BJ", name: "Benin", lat: lat, lon: lon},
		}
	}
	for _, rot := range []int{0, 30, 90, 135, 180, 225, 270, 315} {
		m := newModel()
		m.globeRot = rot
		m.globeDirty = true
		gv := m.globeView()
		if gv == nil {
			t.Fatalf("globeView nil at rotation %d", rot)
		}
		r := m.globeRadius()
		width := 2*r + 3
		leftPad := (gv.width - width) / 2
		phi0, lam0 := 15*math.Pi/180, float64(rot)*math.Pi/180
		sinP0, cosP0 := math.Sin(phi0), math.Cos(phi0)
		u, v, vis := projectPoint(lat, lon, lam0, sinP0, cosP0)

		found := 0
		for row, l := range gv.lines {
			// Disc lines carry ANSI colour codes, so measure the marker's
			// display column with lipgloss.Width instead of a byte index.
			col := -1
			for i, r := range l {
				if r == '●' || r == '•' {
					col = lipgloss.Width(l[:i])
					break
				}
			}
			if col < 0 {
				continue
			}
			found++
			i := col - leftPad - 1 - r
			j := row - 1 - r
			if vis {
				if i != int(math.Round(u*float64(r))) || j != int(math.Round(v*float64(r))) {
					t.Errorf("rot %d: front pin at (%d,%d), want (%d,%d)", rot, i, j, int(math.Round(u*float64(r))), int(math.Round(v*float64(r))))
				}
				w := math.Sqrt(1 - float64(i*i+j*j)/float64(r*r))
				px := float64(i)/float64(r)*sinP0 + w*cosP0
				pz := -float64(i)/float64(r)*cosP0 + w*sinP0
				gotLat := math.Asin(pz) * 180 / math.Pi
				gotLon := math.Atan2(float64(j)/float64(r), px)*180/math.Pi + float64(rot)
				if math.Abs(gotLat-lat) > 3 || math.Abs(gotLon-(lon-360*math.Round((lon-float64(rot))/360))) > 3 {
					t.Errorf("rot %d: pin at (%d,%d) unprojects to (%.2f, %.2f), want (%.2f, %.2f)", rot, i, j, gotLat, gotLon, lat, lon)
				}
			} else {
				rx, ry := rimCell(u, v, r)
				if i != rx || j != ry {
					t.Errorf("rot %d: rim marker at (%d,%d), want (%d,%d)", rot, i, j, rx, ry)
				}
			}
		}
		if found != 1 {
			t.Errorf("rot %d: expected exactly one pin marker, found %d\n%s", rot, found, strings.Join(gv.lines, "\n"))
		}
		if vis && !strings.Contains(strings.Join(gv.lines, "\n"), "YOU") {
			t.Errorf("rot %d: front pin without YOU title", rot)
		}
	}
}

// TestSortModes verifies the s key ordering: default keeps working relays
// first by real latency, best puts the lowest latency/score match first,
// and worst inverts it with unmeasured relays on top.
func TestSortModes(t *testing.T) {
	fastLow := vpn.Server{HostName: "a", Score: 10}   // 100ms/10 = 10.0
	slowHigh := vpn.Server{HostName: "b", Score: 100} // 200ms/100 = 2.0
	unprobed := vpn.Server{HostName: "c", Score: 50}
	m := &model{
		servers:    []vpn.Server{fastLow, slowHigh, unprobed},
		results:    map[string]vpn.ProbeResult{"a": {Status: vpn.ProbeWorking, LatencyMs: 100}, "b": {Status: vpn.ProbeWorking, LatencyMs: 200}},
		mode:       ModeBrowse,
		round:      1,
		orderRound: 0,
	}
	names := func() []string {
		got := []string{}
		for _, s := range m.displayServers() {
			got = append(got, s.HostName)
		}
		return got
	}
	want := func(exp ...string) {
		got := names()
		if strings.Join(got, ",") != strings.Join(exp, ",") {
			t.Errorf("sortMode %d: got %v, want %v", m.sortMode, got, exp)
		}
	}

	// The s key resets orderRound so the freeze is bypassed; emulate that
	// between mode changes.
	m.sortMode = sortModeDefault
	m.orderRound = ^uint64(0)
	want("a", "b", "c")
	m.sortMode = sortModeBest
	m.orderRound = ^uint64(0)
	want("b", "a", "c")
	m.sortMode = sortModeWorst
	m.orderRound = ^uint64(0)
	want("c", "a", "b")
}

func TestOpenCodeBadgeAndDetail(t *testing.T) {
	usableRes := opencode.Result{Status: opencode.StatusUsable, LatencyMs: 45, CheckedAt: time.Now()}
	limitedRes := opencode.Result{Status: opencode.StatusLimited, LatencyMs: 50, CheckedAt: time.Now()}
	unknownRes := opencode.Result{Status: opencode.StatusUnknown}

	assertBadgeUsable := ocBadge(usableRes)
	if !strings.Contains(assertBadgeUsable, "● OK") {
		t.Errorf("expected usable badge to contain ● OK, got %q", assertBadgeUsable)
	}

	assertBadgeLimited := ocBadge(limitedRes)
	if !strings.Contains(assertBadgeLimited, "~ 429") {
		t.Errorf("expected limited badge to contain ~ 429, got %q", assertBadgeLimited)
	}

	assertBadgeUnknown := ocBadge(unknownRes)
	if !strings.Contains(assertBadgeUnknown, "-") {
		t.Errorf("expected unknown badge to contain -, got %q", assertBadgeUnknown)
	}

	m := &model{
		servers: []vpn.Server{testServer("node1")},
		ocResults: map[string]opencode.Result{
			"node1": usableRes,
		},
		results: map[string]vpn.ProbeResult{
			"node1": {Status: vpn.ProbeWorking, LatencyMs: 40},
		},
	}
	detail := m.ocDetailString("node1")
	if !strings.Contains(detail, "usable") {
		t.Errorf("expected detail to contain usable, got %q", detail)
	}
}

func TestOpenCodeErrorBadges(t *testing.T) {
	cases := map[string]string{
		"tunnel: TLS handshake failed":  "? tun",
		"timeout":                       "? t/o",
		"no route via tunnel (1.2.3.4)": "? net",
		"probe image missing: run just": "? img",
		"docker: exit status 1":         "? dkr",
		"probe: no status":              "? nil",
		"HTTP 503 (1.2.3.4)":            "? 5xx",
		"HTTP 418 (1.2.3.4)":            "? 4xx",
		"probe: EOF":                    "? prb",
		"something else":                "? err",
	}
	for detail, want := range cases {
		got := ocBadge(opencode.Result{Status: opencode.StatusError, Detail: detail})
		if !strings.Contains(got, want) {
			t.Errorf("detail %q: expected badge %q, got %q", detail, want, got)
		}
	}
}

func TestOpenCodeSortAndFilter(t *testing.T) {
	s1 := testServer("node1")
	s2 := testServer("node2")
	m := &model{
		servers: []vpn.Server{s1, s2},
		results: map[string]vpn.ProbeResult{
			"node1": {Status: vpn.ProbeWorking, LatencyMs: 100},
			"node2": {Status: vpn.ProbeWorking, LatencyMs: 50},
		},
		ocResults: map[string]opencode.Result{
			"node1": {Status: opencode.StatusUsable, CheckedAt: time.Now()},
			"node2": {Status: opencode.StatusLimited, CheckedAt: time.Now()},
		},
		mode:       ModeBrowse,
		sortMode:   sortModeOpenCode,
		round:      1,
		orderRound: ^uint64(0),
	}

	// In sortModeOpenCode, node1 (usable) must come before node2 even though node2 has lower ping
	servers := m.displayServers()
	if len(servers) != 2 || servers[0].HostName != "node1" {
		t.Errorf("expected node1 first under sortModeOpenCode, got %+v", servers)
	}

	// Filter by "oc" must keep only node1
	m.filter = "oc"
	filtered := m.displayServers()
	if len(filtered) != 1 || filtered[0].HostName != "node1" {
		t.Errorf("expected only node1 when filtering by 'oc', got %+v", filtered)
	}
}

func TestOpenCodeApplyConnLine(t *testing.T) {
	s := testServer("target-relay")
	m := &model{
		servers:   []vpn.Server{s},
		ocResults: make(map[string]opencode.Result),
		connect:   &connectState{server: s},
	}

	m.applyConnLine("[vpngate] opencode: usable (45ms)")
	res, ok := m.ocResults["target-relay"]
	if !ok || res.Status != opencode.StatusUsable {
		t.Errorf("expected target-relay to be marked usable, got %+v", res)
	}

	m.applyConnLine("[vpngate] opencode: limit reached (429)")
	res = m.ocResults["target-relay"]
	if res.Status != opencode.StatusLimited {
		t.Errorf("expected target-relay to be marked limited, got %+v", res)
	}
}

func TestOpenCodeKeys(t *testing.T) {
	s := testServer("test-server")
	m := &model{
		servers:   []vpn.Server{s},
		results:   map[string]vpn.ProbeResult{"test-server": {Status: vpn.ProbeWorking}},
		ocResults: make(map[string]opencode.Result),
		mode:      ModeBrowse,
	}

	// 'o' triggers check on selected server
	_, cmd := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'o'}})
	if cmd == nil && !opencode.HasDocker() {
		// Expected if docker not installed
	} else if cmd == nil {
		t.Error("expected non-nil cmd from 'o' key")
	}

	// 'O' triggers batch check on working servers
	_, cmdAll := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}})
	if cmdAll == nil && !opencode.HasDocker() {
		// Expected if docker not installed
	} else if cmdAll == nil {
		t.Error("expected non-nil cmd from 'O' key")
	}
}
