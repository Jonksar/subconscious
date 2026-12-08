package subconscious

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func dashboardHTTPRequest(handler http.Handler, method, target, host, etag string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, target, nil)
	request.Host = host
	if etag != "" {
		request.Header.Set("If-None-Match", etag)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestDashboardRejectsUnboundHostsAndWrites(t *testing.T) {
	a := app{state: t.TempDir()}
	handler := a.dashboardHandler("127.0.0.1", "7843")
	for _, host := range []string{"evil.example:7843", "127.0.0.1", "127.0.0.1:7844", "localhost:7844", "127.0.0.2:7843", "127.0.0.1.evil.example:7843", "[::1]:7843", "user@127.0.0.1:7843"} {
		t.Run(host, func(t *testing.T) {
			response := dashboardHTTPRequest(handler, "GET", "/", host, "")
			if response.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403", response.Code)
			}
		})
	}
	for _, host := range []string{"127.0.0.1:7843", "localhost:7843"} {
		if response := dashboardHTTPRequest(handler, "GET", "/", host, ""); response.Code != http.StatusOK {
			t.Fatalf("%s status = %d", host, response.Code)
		}
	}
	for _, method := range []string{"HEAD", "POST", "PUT", "DELETE", "OPTIONS"} {
		response := dashboardHTTPRequest(handler, method, "/data.json", "127.0.0.1:7843", "")
		if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != "GET" {
			t.Fatalf("%s status = %d, Allow = %q", method, response.Code, response.Header().Get("Allow"))
		}
	}
	entries, err := os.ReadDir(a.state)
	if err != nil || len(entries) != 0 {
		t.Fatalf("guard requests changed state: %v, %v", entries, err)
	}
}

func TestDashboardServesAssetsWithSecurityHeaders(t *testing.T) {
	handler := (app{state: t.TempDir()}).dashboardHandler("::1", "49152")
	for _, tc := range []struct {
		path, contentType string
		status            int
	}{
		{"/", "text/html; charset=utf-8", 200},
		{"/app.css", "text/css; charset=utf-8", 200},
		{"/app.js", "text/javascript; charset=utf-8", 200},
		{"/missing", "text/plain; charset=utf-8", 404},
	} {
		t.Run(tc.path, func(t *testing.T) {
			response := dashboardHTTPRequest(handler, "GET", tc.path, "[::1]:49152", "")
			if response.Code != tc.status || response.Header().Get("Content-Type") != tc.contentType {
				t.Fatalf("status/type = %d/%q", response.Code, response.Header().Get("Content-Type"))
			}
			if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("X-Content-Type-Options") != "nosniff" || response.Header().Get("Content-Security-Policy") != dashboardCSP {
				t.Fatalf("security headers = %v", response.Header())
			}
			if response.Header().Get("Refresh") != "" {
				t.Fatalf("unexpected page refresh: %v", response.Header())
			}
		})
	}
}

func TestDashboardValidatesQueryParameters(t *testing.T) {
	handler := (app{state: t.TempDir()}).dashboardHandler("127.0.0.1", "7843")
	for _, query := range []string{"basis=", "basis=nope", "basis=api&basis=api", "days=", "days=0", "days=91", "days=-1", "days=1.5", "days=%2B1", "days=1&days=2", "days=%zz", "days=1;basis=api", "unknown=1", "days=3", "mind=a&mind=b", "mind=%FF", "project=a%2Fb", "project=..", "project=%00", "mind=" + strings.Repeat("x", 256)} {
		t.Run(query, func(t *testing.T) {
			response := dashboardHTTPRequest(handler, "GET", "/data.json?"+query, "localhost:7843", "")
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, body = %s", response.Code, response.Body)
			}
		})
	}
	for _, tc := range []struct {
		query, basis string
		days         int
	}{
		{"", "api", 14}, {"basis=quota_estimate&days=90", "quota_estimate", 90}, {"days=1", "api", 1},
	} {
		filter, err := dashboardQuery(tc.query)
		if err != nil || filter.Basis != tc.basis || filter.Days != tc.days {
			t.Fatalf("%q = %q/%d/%v", tc.query, filter.Basis, filter.Days, err)
		}
	}
}

func TestDashboardCachesReadOnlyAndInvalidatesMalformedAppend(t *testing.T) {
	testAgentsDir(t)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	a := app{state: t.TempDir()}
	ledger := filepath.Join(a.state, "ledger.jsonl")
	original := []byte("{\"event\":\"started\",\"job\":\"test\",\"agent\":\"alpha\",\"at\":1}\n")
	if err := os.WriteFile(ledger, original, 0600); err != nil {
		t.Fatal(err)
	}
	handler := a.dashboardHandler("127.0.0.1", "7843")
	first := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "")
	etag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || etag == "" {
		t.Fatalf("first status = %d, etag = %q, body = %s", first.Code, etag, first.Body)
	}
	lock, err := a.lockState()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", etag) }()
	select {
	case response := <-done:
		if response.Code != http.StatusNotModified || response.Body.Len() != 0 || response.Header().Get("ETag") != etag {
			t.Errorf("cached response = %d/%s/%v", response.Code, response.Body, response.Header())
		}
	case <-time.After(time.Second):
		lock.Close()
		<-done
		t.Fatal("cached request waited for state lock")
	}
	lock.Close()
	var requests sync.WaitGroup
	for range 8 {
		requests.Go(func() {
			response := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "")
			if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), first.Body.Bytes()) {
				t.Errorf("concurrent cache response = %d/%s", response.Code, response.Body)
			}
		})
	}
	requests.Wait()
	malformed := append(bytes.Clone(original), []byte("{\"event\":\"finished\",\"job\":\"test\",\"at\":2}\n{broken\n")...)
	if err := os.WriteFile(ledger, malformed, 0600); err != nil {
		t.Fatal(err)
	}
	response := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", etag)
	var payload dashboardPayload
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || response.Header().Get("ETag") == etag || payload.LedgerRows != 2 || payload.UnreadableLines != 1 {
		t.Fatalf("malformed append response = %d/%v", response.Code, response.Header())
	}
	after, err := os.ReadFile(ledger)
	if err != nil || !bytes.Equal(after, malformed) {
		t.Fatalf("dashboard changed malformed ledger: %q, %v", after, err)
	}
	entries, err := os.ReadDir(a.state)
	if err != nil || len(entries) != 1 || entries[0].Name() != "ledger.jsonl" {
		t.Fatalf("dashboard changed state files: %v, %v", entries, err)
	}
}

func TestDashboardSnapshotTracksAllInputsAndCalendarDay(t *testing.T) {
	testAgentsDir(t)
	a := app{state: t.TempDir()}
	price := filepath.Join(t.TempDir(), "prices.json")
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", price)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.Local)
	before, err := a.dashboardSnapshot(now, a.cachedEstimate())
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(a.state, "ledger.jsonl"), filepath.Join(a.state, "value.json"), price} {
		if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		after, err := a.dashboardSnapshot(now, a.cachedEstimate())
		if err != nil || after == before {
			t.Fatalf("%s did not invalidate snapshot: %v", path, err)
		}
		before = after
		modified := now.Add(time.Second)
		if err := os.Chtimes(path, modified, modified); err != nil {
			t.Fatal(err)
		}
		after, err = a.dashboardSnapshot(now, a.cachedEstimate())
		if err != nil || after == before {
			t.Fatalf("%s mtime did not invalidate snapshot: %v", path, err)
		}
		before = after
	}
	sameDay, err := a.dashboardSnapshot(now.Add(time.Hour), a.cachedEstimate())
	if err != nil || sameDay != before {
		t.Fatalf("same day changed snapshot: %v", err)
	}
	nextDay, err := a.dashboardSnapshot(now.AddDate(0, 0, 1), a.cachedEstimate())
	if err != nil || nextDay == before {
		t.Fatalf("next day did not invalidate snapshot: %v", err)
	}
}

func TestDashboardCacheTracksDefaultPriceCard(t *testing.T) {
	testAgentsDir(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	if err := os.Unsetenv("SUBCONSCIOUS_PRICE_CARD"); err != nil {
		t.Fatal(err)
	}
	card := filepath.Join(home, ".config", "subconscious", "prices.json")
	if err := os.MkdirAll(filepath.Dir(card), 0700); err != nil {
		t.Fatal(err)
	}
	handler := (app{state: t.TempDir()}).dashboardHandler("127.0.0.1", "7843")
	etag := ""
	check := func(path string, invalid bool) {
		t.Helper()
		response := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", etag)
		var data dashboardPayload
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &data) != nil || response.Header().Get("ETag") == etag {
			t.Fatalf("changed price card = %d/%s/%v", response.Code, response.Body, response.Header())
		}
		if data.PriceCard != path || (data.PriceError != "") != invalid {
			t.Fatalf("price card = %q, error = %q", data.PriceCard, data.PriceError)
		}
		etag = response.Header().Get("ETag")
		if cached := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", etag); cached.Code != http.StatusNotModified {
			t.Fatalf("unchanged price card = %d/%s", cached.Code, cached.Body)
		}
	}
	check(card, false)
	if err := os.WriteFile(card, []byte("{broken"), 0600); err != nil {
		t.Fatal(err)
	}
	check(card, true)
	if err := writeJSON(card, priceBook{Schema: 1, Rates: []priceRate{{Model: "main", Version: "v1", Effective: "2026-01-01", Basis: "api", Input: 1, Output: 2}}}); err != nil {
		t.Fatal(err)
	}
	check(card, false)
	if err := os.Remove(card); err != nil {
		t.Fatal(err)
	}
	check(card, false)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	check("", false)
	if err := os.WriteFile(card, []byte("{broken again"), 0600); err != nil {
		t.Fatal(err)
	}
	if cached := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", etag); cached.Code != http.StatusNotModified {
		t.Fatalf("disabled price card changed cache = %d/%s", cached.Code, cached.Body)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	check(card, true)
}

func TestDashboardCacheTracksAgentFilesAndAdmissions(t *testing.T) {
	agents := testAgentsDir(t)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	writeAgentFile(t, agents, "alpha.md", " ")
	a := app{state: t.TempDir()}
	child := admissionFixtureCandidate("dashboard-cache")
	now := time.Now().Unix()
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"at": now, "event": "started", "job": "alpha-job", "agent": "alpha"},
		map[string]any{"at": now, "event": "started", "job": "child-job", "agent": child.Lineage.Agent},
	)
	handler := a.dashboardHandler("127.0.0.1", "7843")
	etag := ""
	check := func(alpha, invented int) {
		t.Helper()
		response := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", etag)
		var data dashboardPayload
		if response.Code != http.StatusOK || response.Header().Get("ETag") == etag || json.Unmarshal(response.Body.Bytes(), &data) != nil {
			t.Fatalf("changed sources = %d/%s", response.Code, response.Body)
		}
		groups := map[string]int{}
		for _, mind := range data.Minds {
			groups[mind.Name] = mind.Group
		}
		if groups["alpha"] != alpha || groups[child.Lineage.Agent] != invented || len(groups) != 2 {
			t.Fatalf("groups = %v, want alpha=%d child=%d", groups, alpha, invented)
		}
		etag = response.Header().Get("ETag")
		if cached := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", etag); cached.Code != http.StatusNotModified {
			t.Fatalf("unchanged sources = %d/%s", cached.Code, cached.Body)
		}
	}
	check(2, 2)
	dirInfo, err := os.Stat(agents)
	if err != nil {
		t.Fatal(err)
	}
	writeAgentFile(t, agents, "alpha.md", "Find cache facts.")
	if err := os.Chtimes(agents, dirInfo.ModTime(), dirInfo.ModTime()); err != nil {
		t.Fatal(err)
	}
	check(0, 2)
	if err := os.Remove(filepath.Join(agents, "alpha.md")); err != nil {
		t.Fatal(err)
	}
	check(2, 2)
	dir := filepath.Join(a.state, admissionDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, child.Lineage.Child+".json")
	if err := writeJSON(path, child); err != nil {
		t.Fatal(err)
	}
	check(2, 0)
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	check(2, 2)
	if err := writeJSON(path, child); err != nil {
		t.Fatal(err)
	}
	check(2, 0)
	if err := a.changeAdmission(io.Discard, child.Lineage.Child, false); err != nil {
		t.Fatal(err)
	}
	check(2, 2)
}

func TestDashboardCachesUnavailableMindSources(t *testing.T) {
	agents := testAgentsDir(t)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	a := app{state: t.TempDir()}
	for _, path := range []string{agents, filepath.Join(a.state, admissionDir)} {
		if err := os.WriteFile(path, []byte("not a directory"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	handler := a.dashboardHandler("127.0.0.1", "7843")
	response := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "")
	var data dashboardPayload
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &data) != nil {
		t.Fatalf("fallback sources = %d/%s", response.Code, response.Body)
	}
	etag := response.Header().Get("ETag")
	for _, path := range []string{agents, filepath.Join(a.state, admissionDir)} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	response = dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", etag)
	if response.Code != http.StatusOK || response.Header().Get("ETag") == etag {
		t.Fatalf("recovered sources = %d/%s", response.Code, response.Body)
	}
}

func TestDashboardRendersEmptyStateAndInvalidPricingReadOnly(t *testing.T) {
	testAgentsDir(t)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "relative-price-card.json")
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprint(missing), func(t *testing.T) {
			state := t.TempDir()
			if missing {
				state = filepath.Join(state, "absent")
			}
			handler := (app{state: state}).dashboardHandler("127.0.0.1", "7843")
			response := dashboardHTTPRequest(handler, "GET", "/data.json?basis=quota_estimate&days=1", "localhost:7843", "")
			var data dashboardPayload
			if err := json.Unmarshal(response.Body.Bytes(), &data); err != nil {
				t.Fatal(err)
			}
			if response.Code != http.StatusOK || data.Basis != "quota_estimate" || data.Days != 1 || data.PriceError == "" || data.LedgerRows != 0 {
				t.Fatalf("empty state response = %d/%s", response.Code, response.Body)
			}
			entries, err := os.ReadDir(state)
			if missing {
				if !os.IsNotExist(err) {
					t.Fatalf("dashboard created absent state: %v", err)
				}
			} else if err != nil || len(entries) != 0 {
				t.Fatalf("dashboard wrote empty state: %v, %v", entries, err)
			}
		})
	}
}

func TestDashboardRefusesUnsafeBindAndInvalidCLI(t *testing.T) {
	for _, addr := range []string{":7843", "0.0.0.0:7843", "[::]:7843", "192.0.2.1:7843", "example.com:7843", "127.0.0.1:http", "127.0.0.1:", "127.0.0.1:-1", "127.0.0.1:65536", "127.0.0.1:+1"} {
		if _, err := dashboardListenAddr(addr); err == nil {
			t.Errorf("accepted %q", addr)
		}
	}
	for _, addr := range []string{"127.0.0.1:0", "127.0.0.2:7843", "[::1]:7843", "localhost:0"} {
		if _, err := dashboardListenAddr(addr); err != nil {
			t.Errorf("rejected %q: %v", addr, err)
		}
	}
	a := app{state: t.TempDir()}
	for _, args := range [][]string{{"dashboard", "--addr"}, {"dashboard", "--addr="}, {"dashboard", "--other"}, {"dashboard", "--addr", "0.0.0.0:7843"}} {
		var out, stderr bytes.Buffer
		code := a.run(args, strings.NewReader(""), &out, &stderr)
		want := 2
		if args[len(args)-1] == "0.0.0.0:7843" {
			want = 1
		}
		if code != want || out.Len() != 0 || stderr.Len() == 0 {
			t.Fatalf("%v = %d/%q/%q", args, code, &out, &stderr)
		}
	}
	for _, args := range [][]string{nil, {"--addr", "127.0.0.1:0"}, {"--addr=127.0.0.1:0"}} {
		addr, ok := dashboardArgs(args)
		if !ok || (len(args) == 0 && addr != dashboardAddr) {
			t.Fatal(fmt.Sprintf("dashboardArgs(%v) = %q/%t", args, addr, ok))
		}
	}
}

func TestDashboardCachesEachFilteredSelection(t *testing.T) {
	testAgentsDir(t)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	a := app{state: t.TempDir()}
	now := time.Now().Unix()
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"at": now, "event": "started", "job": "one", "agent": "alpha", "cwd": "/src/project one"},
		map[string]any{"at": now, "event": "started", "job": "two", "agent": "beta"},
	)
	handler := a.dashboardHandler("127.0.0.1", "7843")
	get := func(query, etag string) *httptest.ResponseRecorder {
		return dashboardHTTPRequest(handler, "GET", "/data.json?"+query, "localhost:7843", etag)
	}
	first := get("mind=alpha&project=project+one&days=1", "")
	etag := first.Header().Get("ETag")
	second := get("mind=beta&project=unknown&days=1", etag)
	var data dashboardPayload
	if first.Code != 200 || second.Code != 200 || etag == "" || second.Header().Get("ETag") == etag ||
		json.Unmarshal(second.Body.Bytes(), &data) != nil || data.Mind != "beta" || data.Project != "unknown" || data.Funnel[0].Count != 1 {
		t.Fatalf("responses = %d / %d, selection = %s", first.Code, second.Code, second.Body)
	}
	if cached := get("project=project+one&days=1&mind=alpha", etag); cached.Code != 304 {
		t.Fatalf("filtered cache = %d", cached.Code)
	}
}

// TestDashboardServesTheEstimateFromItsCache: /data.json carries estimate.json
// as written; missing and stale model inputs are reported without fitting or
// writing the cache in the request.
func TestDashboardServesTheEstimateFromItsCache(t *testing.T) {
	testAgentsDir(t)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	a := reportState(t, nil, 1.7e9)
	ledger := filepath.Join(a.state, "ledger.jsonl")
	if err := os.WriteFile(ledger, []byte("{\"event\":\"started\",\"job\":\"j\",\"agent\":\"alpha\",\"at\":1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	handler := a.dashboardHandler("127.0.0.1", "7843")
	estimate := func() cachedEstimate {
		t.Helper()
		response := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "")
		var body struct {
			Estimate cachedEstimate `json:"estimate"`
		}
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil {
			t.Fatalf("status %d: %s", response.Code, response.Body)
		}
		return body.Estimate
	}
	if e := estimate(); e.Cache != "missing" || e.Report != nil || !strings.Contains(e.Reason, "estimate --refresh") {
		t.Fatalf("missing cache: %+v", e)
	}
	if _, err := os.Stat(a.estimatePath()); !os.IsNotExist(err) {
		t.Fatalf("the request wrote the cache: %v", err)
	}
	mean := 1.25
	cached, err := a.buildEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	cached.System = reportSystem{N: reportNumber{Mean: &mean, Status: statusUnknown, BlockedBy: []string{"balance (system): not shown"}}}
	if err := writeJSON(a.estimatePath(), cached); err != nil {
		t.Fatal(err)
	}
	e := estimate()
	if e.Cache != "current" || e.Report == nil || e.Report.Inputs != cached.Inputs || e.Report.System.N.Mean == nil || *e.Report.System.N.Mean != mean {
		t.Fatalf("current cache: %+v", e)
	}
	checkinRows(t, ledger, map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": "c", "status": statusComplete, "usd": 1})
	if e := estimate(); e.Cache != "stale" || e.Report == nil {
		t.Fatalf("stale cache: %+v", e)
	}
}

func TestDashboardInvalidatesEstimateBodyForExternalInputsAndExpiry(t *testing.T) {
	for _, name := range []string{"experiment", "experiment override", "eligibility", "window spend", "price card", "transcript root", "main transcript", "subagent transcript", "expired window"} {
		t.Run(name, func(t *testing.T) {
			testAgentsDir(t)
			a := reportState(t, nil, 1.7e9)
			now := a.clock()
			a.now = func() float64 { return now }
			rep, err := a.buildEstimate(quickReportOptions())
			if err != nil {
				t.Fatal(err)
			}
			rep.System.Status, rep.System.N.Status = statusTrusted, statusTrusted
			if err := writeJSON(a.estimatePath(), rep); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(a.estimatePath())
			if err != nil {
				t.Fatal(err)
			}
			handler := a.dashboardHandler("127.0.0.1", "7843")
			first := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "")
			var body dashboardPayload
			if first.Code != http.StatusOK || json.Unmarshal(first.Body.Bytes(), &body) != nil || body.Estimate.Cache != "current" {
				t.Fatalf("initial estimate response = %d: %s", first.Code, first.Body)
			}
			switch name {
			case "experiment":
				if err := writeJSON(filepath.Join(a.state, experimentFile), experiment{Period: 2}); err != nil {
					t.Fatal(err)
				}
			case "eligibility":
				checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), map[string]any{"event": "rule_eligible", "agent": "alpha", "stimulus": "prompt", "at": now - 10})
			case "window spend":
				checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), map[string]any{"event": "inventor_call_finished", "at": now - 10, "priced_calls": bill(.25)})
			case "price card":
				path := filepath.Join(t.TempDir(), "prices.json")
				if err := writeJSON(path, valueBook); err != nil {
					t.Fatal(err)
				}
				t.Setenv("SUBCONSCIOUS_PRICE_CARD", path)
			case "transcript root":
				path := filepath.Join(t.TempDir(), "not-a-directory")
				contractFile(t, path, "unreadable as a directory")
				t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", path)
			case "experiment override":
				if err := writeJSON(filepath.Join(a.state, experimentOverride), map[string]any{"settings": map[string]float64{"holdout_p": .25}}); err != nil {
					t.Fatal(err)
				}
			case "main transcript":
				contractFile(t, filepath.Join(os.Getenv("SUBCONSCIOUS_TRANSCRIPTS"), "p", "s.jsonl"), "malformed transcript\n")
			case "subagent transcript":
				contractFile(t, filepath.Join(os.Getenv("SUBCONSCIOUS_TRANSCRIPTS"), "p", "s", "subagents", "agent-new.jsonl"), "malformed subagent\n")
			case "expired window":
				now = seconds(rep.Generated.Add(rep.Window[1].Sub(rep.Window[0])))
			}
			second := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", first.Header().Get("ETag"))
			if second.Code != http.StatusOK || json.Unmarshal(second.Body.Bytes(), &body) != nil || body.Estimate.Cache != "stale" ||
				body.Estimate.Report == nil || body.Estimate.Report.System.N.Status != statusUnknown {
				t.Fatalf("changed %s retained cached trust: %d %s", name, second.Code, second.Body)
			}
			third := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", second.Header().Get("ETag"))
			if third.Code != http.StatusNotModified {
				t.Fatalf("stable stale report was not cached: %d %s", third.Code, third.Body)
			}
			after, err := os.ReadFile(a.estimatePath())
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("request rewrote estimate: %v", err)
			}
		})
	}
}

func TestDashboardRevalidatesEstimateAfterInputsChangeDuringRequest(t *testing.T) {
	for _, target := range []string{"/data.json", "/data.json?days=7"} {
		t.Run(target, func(t *testing.T) {
			testAgentsDir(t)
			a := reportState(t, nil, 1.7e9)
			original := stepLine("main", "m", time.Unix(1_699_999_999, 0), nil)
			root := stepsRoot(t, []string{original}, nil)
			rep, err := a.buildEstimate(quickReportOptions())
			if err != nil {
				t.Fatal(err)
			}
			rep.System.Status, rep.System.N.Status = statusTrusted, statusTrusted
			if err := writeJSON(a.estimatePath(), rep); err != nil {
				t.Fatal(err)
			}
			var changes []string
			a.now = func() float64 {
				if len(changes) > 0 {
					contractFile(t, filepath.Join(root, "p", "s1.jsonl"), changes[0])
					changes = changes[1:]
				}
				return 1.7e9
			}
			handler := a.dashboardHandler("127.0.0.1", "7843")
			first := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "")
			var body dashboardPayload
			if first.Code != http.StatusOK || json.Unmarshal(first.Body.Bytes(), &body) != nil || body.Estimate.Cache != "current" ||
				body.Estimate.Report == nil || body.Estimate.Report.System.N.Status != statusTrusted {
				t.Fatalf("initial estimate response = %d: %s", first.Code, first.Body)
			}
			outside := original + "\n" + stepLine("outside", "m", time.Unix(1_700_000_060, 0), nil) + "\n"
			changes = []string{outside, outside + stepLine("changed", "other", time.Unix(1_699_999_999, 0), nil) + "\n"}
			second := dashboardHTTPRequest(handler, "GET", target, "localhost:7843", first.Header().Get("ETag"))
			if len(changes) != 0 {
				t.Fatal("request did not reach both input mutations")
			}
			if second.Code != http.StatusOK || json.Unmarshal(second.Body.Bytes(), &body) != nil || body.Estimate.Cache != "stale" ||
				body.Estimate.Report == nil || body.Estimate.Report.System.N.Status != statusUnknown {
				t.Fatalf("changed inputs retained cached trust: %d %s", second.Code, second.Body)
			}
			third := dashboardHTTPRequest(handler, "GET", target, "localhost:7843", first.Header().Get("ETag"))
			if third.Code != http.StatusOK || json.Unmarshal(third.Body.Bytes(), &body) != nil || body.Estimate.Cache != "stale" ||
				body.Estimate.Report == nil || body.Estimate.Report.System.N.Status != statusUnknown {
				t.Fatalf("later poll retained cached trust: %d %s", third.Code, third.Body)
			}
			if fourth := dashboardHTTPRequest(handler, "GET", target, "localhost:7843", third.Header().Get("ETag")); fourth.Code != http.StatusNotModified {
				t.Fatalf("stable stale report was not cached: %d %s", fourth.Code, fourth.Body)
			}
		})
	}
}

func TestDashboardServesEstimateDuringContinuousSourceChanges(t *testing.T) {
	for _, target := range []string{"/data.json", "/data.json?days=7"} {
		t.Run(target, func(t *testing.T) {
			testAgentsDir(t)
			a := reportState(t, nil, 1.7e9)
			original := stepLine("main", "m", time.Unix(1_699_999_999, 0), nil)
			root := stepsRoot(t, []string{original}, nil)
			rep, err := a.buildEstimate(quickReportOptions())
			if err != nil {
				t.Fatal(err)
			}
			mean, lo, hi := 1.25, .25, 2.25
			number := reportNumber{Mean: &mean, Lo: &lo, Hi: &hi, Status: statusTrusted,
				BlockedBy: []string{"quantity blocker"}, Reason: "quantity reason"}
			rep.System = reportSystem{N: number, Gross: number, HoldoutMean: number, NonHoldoutMean: number, Spend: number,
				Status: statusTrusted, BlockedBy: []string{"system blocker"}}
			rep.Rules = []reportRule{{Rule: "mind/prompt", G: number, C: number, U: number, Learning: number, UtilityPerWake: number,
				Status: statusTrusted, BlockedBy: []string{"rule blocker"}, Reason: "rule reason"}}
			rep.System.Spend.Status, rep.Rules[0].Learning.Status = statusUnknown, statusUnknown
			rep.Checks = []checkResult{{Name: "audit", Status: checkPass, Blocks: []string{allDecisions}}}
			if err := writeJSON(a.estimatePath(), rep); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(a.estimatePath())
			if err != nil {
				t.Fatal(err)
			}
			active, appends := false, 0
			transcript := original + "\n"
			a.now = func() float64 {
				if active {
					appends++
					at := time.Unix(1_700_000_060, 0)
					if appends == 3 {
						at = time.Unix(1_699_999_999, 0)
					}
					transcript += stepLine(fmt.Sprintf("append-%d", appends), "m", at, nil) + "\n"
					contractFile(t, filepath.Join(root, "p", "s1.jsonl"), transcript)
				}
				return 1.7e9
			}
			handler := a.dashboardHandler("127.0.0.1", "7843")
			first := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "")
			var body dashboardPayload
			if first.Code != http.StatusOK || json.Unmarshal(first.Body.Bytes(), &body) != nil || body.Estimate.Cache != "current" ||
				body.Estimate.Report == nil || body.Estimate.Report.System.N.Status != statusTrusted {
				t.Fatalf("initial estimate response = %d: %s", first.Code, first.Body)
			}
			active = true
			second := dashboardHTTPRequest(handler, "GET", target, "localhost:7843", first.Header().Get("ETag"))
			if appends != 3 {
				t.Fatalf("source changes did not reach final in-window mutation: %d", appends)
			}
			if second.Code != http.StatusOK || json.Unmarshal(second.Body.Bytes(), &body) != nil || body.Estimate.Cache != "stale" ||
				body.Estimate.Reason != "report inputs changed since this estimate was generated" || body.Estimate.Report == nil || len(body.Estimate.Report.Rules) != 1 ||
				second.Header().Get("ETag") == first.Header().Get("ETag") {
				t.Fatalf("active transcripts retained response trust: %d %s", second.Code, second.Body)
			}
			got := body.Estimate.Report
			blocker := "estimate cache is stale: report inputs changed since this estimate was generated"
			for _, n := range []reportNumber{got.System.N, got.System.Gross, got.System.HoldoutMean, got.System.NonHoldoutMean, got.System.Spend,
				got.Rules[0].G, got.Rules[0].C, got.Rules[0].U, got.Rules[0].Learning, got.Rules[0].UtilityPerWake} {
				if n.Status != statusUnknown || n.Reason != "quantity reason" || !slices.Equal(n.BlockedBy, []string{"quantity blocker", blocker}) ||
					n.Mean == nil || *n.Mean != mean || n.Lo == nil || *n.Lo != lo || n.Hi == nil || *n.Hi != hi {
					t.Errorf("churn response lost historical quantity or retained trust: %+v", n)
				}
			}
			if got.System.Status != statusUnknown || got.Rules[0].Status != statusUnknown || got.Rules[0].Reason != "rule reason" ||
				!slices.Equal(got.System.BlockedBy, []string{"system blocker", blocker}) || !slices.Equal(got.Rules[0].BlockedBy, []string{"rule blocker", blocker}) {
				t.Fatalf("churn response lost summary reasons or retained trust: system %+v, rule %+v", got.System, got.Rules[0])
			}
			active = false
			third := dashboardHTTPRequest(handler, "GET", target, "localhost:7843", second.Header().Get("ETag"))
			if third.Code != http.StatusOK || json.Unmarshal(third.Body.Bytes(), &body) != nil || body.Estimate.Cache != "stale" ||
				body.Estimate.Report == nil || body.Estimate.Report.System.N.Status != statusUnknown {
				t.Fatalf("active transcript response retained cached trust: %d %s", third.Code, third.Body)
			}
			contractFile(t, filepath.Join(root, "p", "s1.jsonl"), original+"\n")
			fourth := dashboardHTTPRequest(handler, "GET", target, "localhost:7843", third.Header().Get("ETag"))
			if fourth.Code != http.StatusOK || json.Unmarshal(fourth.Body.Bytes(), &body) != nil || body.Estimate.Cache != "current" ||
				body.Estimate.Report == nil || body.Estimate.Report.System.N.Status != statusTrusted || body.Estimate.Report.Rules[0].U.Status != statusTrusted ||
				!slices.Equal(body.Estimate.Report.System.N.BlockedBy, []string{"quantity blocker"}) {
				t.Fatalf("stable inputs retained churn demotion: %d %s", fourth.Code, fourth.Body)
			}
			if fifth := dashboardHTTPRequest(handler, "GET", target, "localhost:7843", fourth.Header().Get("ETag")); fifth.Code != http.StatusNotModified {
				t.Fatalf("stable estimate was not cached: %d %s", fifth.Code, fifth.Body)
			}
			after, err := os.ReadFile(a.estimatePath())
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("churn response changed persisted estimate: %v", err)
			}
		})
	}
}

func TestDashboardInvalidatesEstimateBodyForPersistedWakeCount(t *testing.T) {
	testAgentsDir(t)
	f := newSettleFixture(t)
	f.clock = settleT + day
	c := clusterID("s1", 1, settleT)
	f.rows(map[string]any{"event": "period_started", "period": 1, "at": settleT},
		segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT, "s1"), taskSeen(taskA, "s1", 1, settleT),
		map[string]any{"event": "cluster_started", "cluster": c, "at": settleT, "learning": true},
		map[string]any{"event": "outcome_settled", "kind": "rule_cost", "cluster": c, "agent": "mind", "stimulus": "prompt", "window": []float64{settleT, settleT + 2*day}, "status": statusComplete, "usd": 1},
		map[string]any{"event": "started", "job": "first", "cluster": c, "session": "s1", "agent": "mind", "stimulus": "prompt", "at": settleT + 100})
	rep, err := f.a.buildEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	mean := 12.0
	rep.Rules[0].UtilityPerWake = reportNumber{Mean: &mean, Status: statusTrusted}
	// The hand-set utility stands for a report whose spend support passed.
	rep.Checks = []checkResult{{Name: "audit", Status: checkPass, Blocks: []string{allDecisions}}}
	if err := writeJSON(f.a.estimatePath(), rep); err != nil {
		t.Fatal(err)
	}
	handler := f.a.dashboardHandler("127.0.0.1", "7843")
	first := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "")
	var body dashboardPayload
	if first.Code != http.StatusOK || json.Unmarshal(first.Body.Bytes(), &body) != nil || body.Estimate.Cache != "current" {
		t.Fatalf("initial estimate response = %d: %s", first.Code, first.Body)
	}
	saved := job{ID: "second", Session: "s1", Agent: "mind", Stimulus: "prompt", Cluster: c, Created: f.clock + 10}
	path := filepath.Join(f.a.state, "runs", saved.ID, "job.json")
	if err := f.a.writeState(path, saved); err != nil {
		t.Fatal(err)
	}
	orphan := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", first.Header().Get("ETag"))
	if orphan.Code != http.StatusNotModified {
		t.Fatalf("unlaunched saved job changed dashboard: %d %s", orphan.Code, orphan.Body)
	}
	f.rows(map[string]any{"event": "utility_attempt_started", "phase": "judge", "job": saved.ID, "attempt_id": saved.ID, "at": f.clock + 10})
	second := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", first.Header().Get("ETag"))
	if second.Code != http.StatusOK || json.Unmarshal(second.Body.Bytes(), &body) != nil || body.Estimate.Cache != "stale" ||
		body.Estimate.Report == nil || body.Estimate.Report.Rules[0].UtilityPerWake.Status != statusUnknown {
		t.Fatalf("saved wake retained cached trust: %d %s", second.Code, second.Body)
	}
	saved.Agent = "other"
	if err := f.a.writeState(path, saved); err != nil {
		t.Fatal(err)
	}
	third := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", second.Header().Get("ETag"))
	if third.Code != http.StatusOK || json.Unmarshal(third.Body.Bytes(), &body) != nil || body.Estimate.Cache != "current" ||
		body.Estimate.Report == nil || body.Estimate.Report.Rules[0].UtilityPerWake.Status != statusTrusted {
		t.Fatalf("corrected saved metadata retained stale response: %d %s", third.Code, third.Body)
	}
}

func TestDashboardServesEstimateDuringOutsideWindowTranscriptAppends(t *testing.T) {
	testAgentsDir(t)
	a := reportState(t, nil, 1.7e9)
	root := stepsRoot(t, []string{stepLine("main", "m", time.Unix(1_699_999_999, 0), nil)}, nil)
	if _, err := a.refreshEstimate(quickReportOptions()); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(root, "p", "s1.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	appends := 0
	a.now = func() float64 {
		appends++
		if _, err := file.WriteString(stepLine(fmt.Sprintf("append-%d", appends), "m", time.Unix(1_700_000_060, 0), nil) + "\n"); err != nil {
			t.Fatal(err)
		}
		return 1.7e9
	}
	handler := a.dashboardHandler("127.0.0.1", "7843")
	first := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "")
	var body dashboardPayload
	if first.Code != http.StatusOK || json.Unmarshal(first.Body.Bytes(), &body) != nil || body.Estimate.Cache != "current" || body.Estimate.Reason != "" {
		t.Fatalf("active outside-window transcript prevented response: %d %s", first.Code, first.Body)
	}
	for _, added := range []string{filepath.Join(root, "p", "later.jsonl"), filepath.Join(root, "p", "s1", "subagents", "agent-later.jsonl")} {
		contractFile(t, added, stepLine(added, "m", time.Unix(1_700_000_060, 0), nil)+"\n")
	}
	second := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", first.Header().Get("ETag"))
	if second.Code != http.StatusNotModified {
		t.Fatalf("active transcript cache = %d, appends %d", second.Code, appends)
	}
}

func TestDashboardPreservesStaleEstimateReasonDuringSourceChanges(t *testing.T) {
	testAgentsDir(t)
	a := reportState(t, nil, 1.7e9)
	original := stepLine("main", "m", time.Unix(1_699_999_999, 0), nil)
	root := stepsRoot(t, []string{original}, nil)
	rep, err := a.buildEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	rep.Generated = rep.Generated.Add(-rep.Window[1].Sub(rep.Window[0]))
	if err := writeJSON(a.estimatePath(), rep); err != nil {
		t.Fatal(err)
	}
	appends := 0
	transcript := original + "\n"
	a.now = func() float64 {
		appends++
		transcript += stepLine(fmt.Sprintf("append-%d", appends), "m", time.Unix(1_700_000_060, 0), nil) + "\n"
		contractFile(t, filepath.Join(root, "p", "s1.jsonl"), transcript)
		return 1.7e9
	}
	response := dashboardHTTPRequest(a.dashboardHandler("127.0.0.1", "7843"), "GET", "/data.json", "localhost:7843", "")
	if appends < 3 {
		t.Fatalf("source changes did not reach repeated validation: %d", appends)
	}
	var body dashboardPayload
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil || body.Estimate.Cache != "stale" ||
		body.Estimate.Reason != "estimate generation falls outside the report window" || body.Estimate.Report == nil || body.Estimate.Report.System.N.Status != statusUnknown {
		t.Fatalf("source churn replaced specific stale reason: %d %s", response.Code, response.Body)
	}
}

func TestDashboardReadsEstimateTranscriptsOnceAndReusesUnchangedPolls(t *testing.T) {
	mkfifo, err := exec.LookPath("mkfifo")
	if err != nil {
		t.Skip("mkfifo unavailable")
	}
	testAgentsDir(t)
	a := reportState(t, nil, 1.7e9)
	line := stepLine("main", "m", time.Unix(1_699_999_999, 0), nil) + "\n"
	root := stepsRoot(t, []string{strings.TrimSpace(line)}, nil)
	if _, err := a.refreshEstimate(quickReportOptions()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "p", "s1.jsonl")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(mkfifo, "-m", "600", path).CombinedOutput(); err != nil {
		t.Fatalf("mkfifo: %v: %s", err, out)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if file, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {
			_ = file.Close()
		}
	})
	written := make(chan error, 1)
	go func() {
		file, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err == nil {
			_, err = file.WriteString(line)
			if err == nil {
				err = os.Chtimes(path, info.ModTime(), info.ModTime())
			}
			_ = file.Close()
		}
		written <- err
	}()
	handler := a.dashboardHandler("127.0.0.1", "7843")
	request := func(target, etag string) *httptest.ResponseRecorder {
		t.Helper()
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- dashboardHTTPRequest(handler, "GET", target, "localhost:7843", etag) }()
		select {
		case response := <-done:
			return response
		case <-time.After(2 * time.Second):
			t.Fatalf("dashboard request %s (conditional %t) reopened the transcript after its single supplied read", target, etag != "")
			return nil
		}
	}
	first := request("/data.json", "")
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) || after.Mode() != info.Mode() {
		t.Fatalf("FIFO fixture changed source metadata: before %v, after %v, error %v", info, after, err)
	}
	var body dashboardPayload
	if first.Code != http.StatusOK || json.Unmarshal(first.Body.Bytes(), &body) != nil || body.Estimate.Cache != "current" {
		t.Fatalf("initial estimate response = %d: %s", first.Code, first.Body)
	}
	if second := request("/data.json", first.Header().Get("ETag")); second.Code != http.StatusNotModified {
		t.Fatalf("unchanged poll = %d: %s", second.Code, second.Body)
	}
	other := request("/data.json?days=7", "")
	if other.Code != http.StatusOK || json.Unmarshal(other.Body.Bytes(), &body) != nil || body.Estimate.Cache != "current" {
		t.Fatalf("new filter reread estimate inputs: %d %s", other.Code, other.Body)
	}
}

func TestDashboardRuleWakesUsePersistedCostWindow(t *testing.T) {
	for _, status := range []string{statusComplete, statusCensored} {
		t.Run(status, func(t *testing.T) {
			testAgentsDir(t)
			f := newSettleFixture(t)
			f.clock = settleT + day
			c := clusterID("s1", 1, settleT)
			from, to := settleT+100, settleT+200
			f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT, "s1"), taskSeen(taskA, "s1", 1, settleT),
				map[string]any{"event": "cluster_started", "cluster": c, "at": settleT, "learning": true},
				map[string]any{"event": "outcome_settled", "kind": "rule_cost", "cluster": c, "agent": "mind", "stimulus": "prompt", "status": status, "window": []float64{from, to}, "usd": 1},
				map[string]any{"event": "outcome_settled", "kind": "rule_acceptance", "cluster": c, "agent": "acceptance-only", "stimulus": "prompt", "accepted": 1, "task_count": 1})
			for id, at := range map[string]float64{"before": from - 1, "start": from, "last": to - 1, "end": to, "failed": from + 1} {
				f.rows(map[string]any{"event": "started", "job": id, "cluster": c, "session": "s1", "agent": "mind", "stimulus": "prompt", "at": at})
			}
			f.rows(map[string]any{"event": "finished", "job": "failed", "cause": "launch_failed", "woke": false, "at": from + 1},
				map[string]any{"event": "started", "job": "accepted", "cluster": c, "session": "s1", "agent": "acceptance-only", "stimulus": "prompt", "at": from + 1})
			if _, err := f.a.refreshEstimate(quickReportOptions()); err != nil {
				t.Fatal(err)
			}
			handler := f.a.dashboardHandler("127.0.0.1", "7843")
			response := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "")
			var body dashboardPayload
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil || body.Estimate.Report == nil {
				t.Fatalf("estimate response = %d: %s", response.Code, response.Body)
			}
			rules := map[string]reportRule{}
			for _, rule := range body.Estimate.Report.Rules {
				rules[rule.Rule] = rule
			}
			mind, ok := rules["mind/prompt"]
			if !ok || rules["acceptance-only/prompt"].Wakes != 0 {
				t.Fatalf("persisted [%v,%v) rules = %v", from, to, rules)
			}
			if status == statusComplete {
				if mind.Wakes != 2 || mind.WakeRatePeriod == nil {
					t.Fatalf("complete [%v,%v) wake rate = %+v", from, to, mind)
				}
			} else if mind.Wakes != 0 || mind.WakeRatePeriod != nil || mind.UtilityPerWake.Mean != nil ||
				mind.UtilityPerWake.Lo != nil || mind.UtilityPerWake.Hi != nil || mind.UtilityPerWake.Status != statusUnknown ||
				mind.UtilityPerWake.Reason != "no complete settled rule-cost period for wake rate" {
				t.Fatalf("censored [%v,%v) supplied a wake rate: %+v", from, to, mind)
			}
			f.rows(map[string]any{"event": "started", "job": "later", "cluster": c, "session": "s1", "agent": "mind", "stimulus": "prompt", "at": f.clock + 10})
			after := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "")
			if after.Code != http.StatusOK || json.Unmarshal(after.Body.Bytes(), &body) != nil || body.Estimate.Cache != "current" {
				t.Fatalf("outside-cost-window wake invalidated report: %d %s", after.Code, after.Body)
			}
			f.rows(map[string]any{"event": "started", "job": "in-window", "cluster": c, "session": "s1", "agent": "mind", "stimulus": "prompt", "at": from + 2},
				map[string]any{"event": "finished", "job": "in-window", "priced_calls": bill(0), "at": f.clock})
			after = dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "")
			wantCache := "stale"
			if status == statusCensored {
				wantCache = "current"
			}
			if after.Code != http.StatusOK || json.Unmarshal(after.Body.Bytes(), &body) != nil || body.Estimate.Cache != wantCache {
				t.Fatalf("in-cost-window wake cache, want %s: %d %s", wantCache, after.Code, after.Body)
			}
		})
	}
}

func TestDashboardEstimateTracksResearchAndBindingPriceEvidence(t *testing.T) {
	for _, phase := range []string{"research", "binding"} {
		t.Run(phase, func(t *testing.T) {
			testAgentsDir(t)
			a := reportState(t, nil, settleT+day)
			book := priceBook{Schema: 1, Rates: []priceRate{valueBook.Rates[0]}}
			book.Rates[0].AcceptRequested = true
			card := filepath.Join(t.TempDir(), "prices.json")
			if err := writeJSON(card, book); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
			ledger := filepath.Join(a.state, "ledger.jsonl")
			checkinRows(t, ledger, map[string]any{"event": "started", "job": "job", "agent": "alpha", "stimulus": "prompt", "at": settleT})
			row := map[string]any{"event": "finished", "job": "job", "at": settleT + 10,
				"priced_calls": []pricedCall{{Requested: "m", Usage: &tokenUsage{Input: 1_000_000}}}}
			log := filepath.Join(a.state, "runs", "job", "codex.log")
			if phase == "binding" {
				checkinRows(t, ledger, map[string]any{"event": "utility_attempt_started", "job": "job", "phase": phase, "attempt_id": "attempt", "at": settleT + 1})
				row["event"], row["phase"], row["attempt_id"] = "utility_attempt_finished", phase, "attempt"
				log = filepath.Join(a.state, "runs", "job", "binding", "codex.log")
			}
			checkinRows(t, ledger, row)
			if _, err := a.refreshEstimate(quickReportOptions()); err != nil {
				t.Fatal(err)
			}
			handler := a.dashboardHandler("127.0.0.1", "7843")
			read := func(want string) {
				t.Helper()
				response := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "")
				var body dashboardPayload
				if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil || body.Estimate.Cache != want {
					t.Fatalf("%s evidence estimate, want %s: %d %s", phase, want, response.Code, response.Body)
				}
			}
			read("current")
			contractFile(t, log, "{\"model\":\"other\"}\n")
			read("stale")
			if err := os.Remove(log); err != nil {
				t.Fatal(err)
			}
			read("current")
		})
	}
}
