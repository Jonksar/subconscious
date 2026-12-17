package subconscious

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func dashboardTestHandler(t *testing.T, a app, host, port string) http.Handler {
	t.Helper()
	handler, stop := a.dashboardHandler(host, port)
	t.Cleanup(stop)
	return handler
}

func dashboardImmediateHTTPRequest(handler http.Handler, method, target, host, etag string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, target, nil)
	request.Host = host
	if etag != "" {
		request.Header.Set("If-None-Match", etag)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// Most HTTP assertions exercise the settled view; latency tests use the immediate request.
func dashboardHTTPRequest(handler http.Handler, method, target, host, etag string) *httptest.ResponseRecorder {
	deadline := time.Now().Add(3 * time.Second)
	for {
		response := dashboardImmediateHTTPRequest(handler, method, target, host, etag)
		var body dashboardPayload
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil || body.Estimate.Cache != "checking" || time.Now().After(deadline) {
			return response
		}
		time.Sleep(time.Millisecond)
	}
}

func TestDashboardNotes(t *testing.T) {
	a := app{state: t.TempDir()}
	contractFile(t, filepath.Join(a.state, "ledger.jsonl"), `{"event":"started","job":"legacy","prompt":"legacy request excerpt","at":1}
{"event":"finished","job":"legacy","useful":true,"note":"legacy note","at":2}
{"event":"started","job":"a","cwd":"/private/example","session":"private-id","agent":"finder","prompt":"request excerpt","word":"invoice","stimulus":"word","at":10}
{"event":"finished","job":"a","useful":true,"note":"<script>note</script>","sources":["report"],"at":20}
{"event":"delivered","job":"a","via":"prompt","at":21}
{"event":"reviewed","job":"a","verdict":"ignored","cause":"late","reason":"already done","evidence":"step","at":23}
{"event":"finished","job":"b","useful":true,"note":"second","at":30}
{"event":"withheld","job":"b","at":32}
{"event":"finished","job":"c","useful":false,"note":"not a note","at":40}
{"event":"finished","job":"d","useful":true,"note":"third","at":50}
{"event":"merged","job":"d"}
{"event":"finished","job":"e","useful":true,"note":"fourth","at":60}
{"event":"expired","job":"e"}
{"event":"finished","job":"f","useful":true,"note":"fifth","at":70}
broken
`)
	h := dashboardTestHandler(t, a, "127.0.0.1", "7843")
	if w := dashboardImmediateHTTPRequest(h, "GET", "/notes.json", "127.0.0.1:7843", ""); w.Code != 403 {
		t.Fatalf("direct navigation: %d", w.Code)
	}
	r := httptest.NewRequest("GET", "http://127.0.0.1:7843/notes.json", nil)
	r.Header.Set("X-Dashboard-Notes", "1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var feed struct {
		Notes []struct {
			Note, Prompt, Stimulus, Word, Mind, Project, Delivery, Verdict, Cause, Reason, Evidence, Via string
			Sources                                                                                      []string
		}
		Unreadable int
	}
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &feed) != nil || len(feed.Notes) != 6 || feed.Unreadable != 1 {
		t.Fatalf("feed: %d %s", w.Code, w.Body)
	}
	for i, want := range []string{"unknown", "expired", "merged", "withheld", "delivered", "unknown"} {
		if feed.Notes[i].Delivery != want {
			t.Errorf("row %d: %+v", i, feed.Notes[i])
		}
	}
	n := feed.Notes[4]
	if n.Note != "<script>note</script>" || n.Prompt != "request excerpt" || n.Stimulus != "word" || n.Word != "invoice" || n.Mind != "finder" || n.Project != "example" || n.Verdict != "ignored" || n.Cause != "late" || n.Reason != "already done" || n.Evidence != "step" || n.Via != "prompt" || len(n.Sources) != 1 || n.Sources[0] != "report" {
		t.Fatalf("note: %+v", n)
	}
	if n := feed.Notes[5]; n.Note != "legacy note" || n.Prompt != "legacy request excerpt" || n.Stimulus != "prompt" {
		t.Fatalf("legacy note: %+v", n)
	}
	for _, n := range feed.Notes[:4] {
		if n.Stimulus != "" {
			t.Fatalf("finish-only note has a stimulus: %+v", n)
		}
	}
	if strings.Contains(w.Body.String(), "private") || feed.Notes[3].Verdict != "" {
		t.Fatal("unexpected private metadata or fabricated verdict")
	}
}

func TestDashboardRejectsUnboundHostsAndWrites(t *testing.T) {
	a := app{state: t.TempDir()}
	handler := dashboardTestHandler(t, a, "127.0.0.1", "7843")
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
	handler := dashboardTestHandler(t, (app{state: t.TempDir()}), "::1", "49152")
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
	handler := dashboardTestHandler(t, (app{state: t.TempDir()}), "127.0.0.1", "7843")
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
	handler := dashboardTestHandler(t, a, "127.0.0.1", "7843")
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
	if err := os.WriteFile(filepath.Join(a.state, "value.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if after, err := a.dashboardSnapshot(now, a.cachedEstimate()); err != nil || after != before {
		t.Fatalf("retired value report changed snapshot: %v", err)
	}
	for _, path := range []string{filepath.Join(a.state, "ledger.jsonl"), price} {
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
	handler := dashboardTestHandler(t, (app{state: t.TempDir()}), "127.0.0.1", "7843")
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

func TestDashboardCacheTracksBillingEvidence(t *testing.T) {
	testAgentsDir(t)
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", t.TempDir())
	a := app{state: t.TempDir()}
	card := filepath.Join(a.state, "prices.json")
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	book := priceBook{Schema: 1, Rates: []priceRate{{Model: "m", Version: "v1", Basis: "api", Effective: "2025-01-01", Input: 1, CacheRead: .1, Output: 2, AcceptRequested: true}}}
	if err := writeJSON(card, book); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(a.state, "runs", "one")
	research := filepath.Join(dir, "codex.log")
	binding := filepath.Join(dir, "binding", "codex.log")
	legacy := filepath.Join(a.state, "runs", "old", "codex.log")
	log := `{"type":"thread.started"}` + "\n" + `{"type":"item.completed","item":{"text":"` + strings.Repeat("a", legacyLogLimit) + `"}}` + "\n" + `{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":0,"output_tokens":10}}` + "\n"
	contractFile(t, research, log)
	contractFile(t, binding, invalidPluginTransport)
	if err := writeJSON(filepath.Join(dir, "job.json"), job{ID: "one", Agent: "a", Session: "s"}); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	for _, path := range []string{research, binding} {
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	r := pricedCall{Requested: "m", Identity: "rejected", PricedAt: at, Usage: &tokenUsage{Input: 100, Output: 10}}
	b := pricedCall{Requested: "m", Model: "m", Identity: "requested", PricedAt: at}
	old := pricedCall{Requested: "m", Identity: "unreported", PricedAt: at, Usage: &tokenUsage{Input: 100}}
	ledger := filepath.Join(a.state, "ledger.jsonl")
	checkinRows(t, ledger,
		map[string]any{"event": "finished", "agent": "a", "model": "m", "session": "s", "job": "one", "exit": 0, "at": seconds(at), "priced_calls": []pricedCall{r}},
		map[string]any{"event": "utility_attempt_finished", "agent": "a", "job": "one", "phase": "binding", "attempt_id": "attempt", "at": seconds(at), "priced_calls": []pricedCall{b}},
		map[string]any{"event": "finished", "agent": "a", "model": "m", "job": "old", "at": seconds(at), "priced_calls": []pricedCall{old}},
	)
	original := workerRead(t, ledger)
	if err := a.utilityCLI([]string{"recover-prices", "--apply"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	handler := dashboardTestHandler(t, a, "127.0.0.1", "7843")
	etag := ""
	checkSpend := func(wantUSD *float64, wantUnpriced int) {
		t.Helper()
		response := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", etag)
		next := response.Header().Get("ETag")
		var data dashboardPayload
		if response.Code != http.StatusOK || next == "" || next == etag || json.Unmarshal(response.Body.Bytes(), &data) != nil {
			t.Fatalf("billing evidence response = %d/%s/%v", response.Code, response.Body, response.Header())
		}
		got := data.Spend.PricedUSD
		if data.Spend.UnpricedRuns != wantUnpriced || (got == nil) != (wantUSD == nil) || got != nil && !near(*got, *wantUSD) {
			t.Fatalf("spend after evidence change: %s", response.Body)
		}
		etag = next
		if cached := dashboardHTTPRequest(handler, "GET", "/data.json", "localhost:7843", etag); cached.Code != http.StatusNotModified {
			t.Fatalf("unchanged billing evidence response = %d/%s", cached.Code, cached.Body)
		}
	}
	checkSpend(new(.00022), 0)
	contractFile(t, research, log+"changed\n")
	checkSpend(new(.00010), 1)
	contractFile(t, binding, "timeout")
	checkSpend(new(.00010), 2)
	contractFile(t, legacy, `{"type":"thread.started","model":"different"}`+"\n")
	checkSpend(nil, 3)
	if err := os.RemoveAll(filepath.Dir(legacy)); err != nil {
		t.Fatal(err)
	}
	checkSpend(new(.00010), 2)
	if workerRead(t, ledger) != original {
		t.Fatal("billing recovery or dashboard changed the ledger")
	}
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
	handler := dashboardTestHandler(t, a, "127.0.0.1", "7843")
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
	handler := dashboardTestHandler(t, a, "127.0.0.1", "7843")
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
			handler := dashboardTestHandler(t, (app{state: state}), "127.0.0.1", "7843")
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
	handler := dashboardTestHandler(t, a, "127.0.0.1", "7843")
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
	handler := dashboardTestHandler(t, a, "127.0.0.1", "7843")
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
			handler := dashboardTestHandler(t, a, "127.0.0.1", "7843")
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
	handler := dashboardTestHandler(t, f.a, "127.0.0.1", "7843")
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

func TestDashboardPreservesStaleEstimateReasonAfterValidation(t *testing.T) {
	a, _ := dashboardValidationFixture(t)
	rep := a.storedEstimate().Report
	rep.Generated = rep.Generated.Add(-rep.Window[1].Sub(rep.Window[0]))
	if err := writeJSON(a.estimatePath(), rep); err != nil {
		t.Fatal(err)
	}
	handler := dashboardTestHandler(t, a, "127.0.0.1", "7843")
	got := dashboardAwaitValidation(t, handler, "stale")
	if got.Reason != "estimate generation falls outside the report window" || got.Report.System.N.Status != statusUnknown {
		t.Fatalf("validation replaced specific stale reason: %+v", got)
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
			handler := dashboardTestHandler(t, f.a, "127.0.0.1", "7843")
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
			handler := dashboardTestHandler(t, a, "127.0.0.1", "7843")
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
