package subconscious

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"
)

func dashboardValidationFixture(t *testing.T) (app, string) {
	t.Helper()
	testAgentsDir(t)
	a := reportState(t, nil, 1.7e9)
	root := stepsRoot(t, []string{stepLine("main", "m", time.Unix(1_699_999_999, 0), nil)}, nil)
	rep, err := a.buildEstimate(quickReportOptions())
	if err != nil {
		t.Fatal(err)
	}
	rep.System.Status, rep.System.N.Status = statusTrusted, statusTrusted
	if err := writeJSON(a.estimatePath(), rep); err != nil {
		t.Fatal(err)
	}
	return a, root
}

func dashboardValidationBody(t *testing.T, handler http.Handler) cachedEstimate {
	t.Helper()
	response := dashboardImmediateHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "")
	var body dashboardPayload
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil {
		t.Fatalf("dashboard response: %d %s", response.Code, response.Body)
	}
	return body.Estimate
}

func dashboardAwaitValidation(t *testing.T, handler http.Handler, want string) cachedEstimate {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := dashboardValidationBody(t, handler)
		if got.Cache == want {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("estimate never became %s: %+v", want, got)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestDashboardBlockedValidationReturnsChecking(t *testing.T) {
	a, _ := dashboardValidationFixture(t)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	handler := a.dashboardHandlerWithValidator("127.0.0.1", "7843", func() cachedEstimate {
		<-release
		return a.cachedEstimate()
	})
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- dashboardImmediateHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "") }()
	select {
	case response := <-done:
		var body dashboardPayload
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil || body.Estimate.Cache != "checking" ||
			body.Estimate.Reason != "checking the estimate against current inputs" || body.Estimate.Report == nil || body.Estimate.Report.System.N.Status != statusUnknown {
			t.Fatalf("blocked validation did not serve checking/untrusted: %d %s", response.Code, response.Body)
		}
	case <-time.After(time.Second):
		t.Fatal("/data.json waited more than one second for blocked estimate validation")
	}
	for range 3 {
		if got := dashboardValidationBody(t, handler); got.Cache != "checking" || got.Report.System.Status != statusUnknown {
			t.Fatalf("pending poll retained trust: %+v", got)
		}
	}
	unblock()
	if got := dashboardAwaitValidation(t, handler, "current"); got.Report.System.N.Status != statusTrusted {
		t.Fatalf("completed validation lost trust: %+v", got)
	}
}

func TestDashboardNeverTrustsOldSourceValidation(t *testing.T) {
	a, root := dashboardValidationFixture(t)
	first, second := make(chan struct{}), make(chan struct{})
	var firstOnce, secondOnce sync.Once
	releaseFirst := func() { firstOnce.Do(func() { close(first) }) }
	releaseSecond := func() { secondOnce.Do(func() { close(second) }) }
	t.Cleanup(releaseFirst)
	t.Cleanup(releaseSecond)
	started := make(chan int, 2)
	calls := 0
	handler := a.dashboardHandlerWithValidator("127.0.0.1", "7843", func() cachedEstimate {
		calls++
		call := calls
		started <- call
		if call == 1 {
			<-first
		} else {
			<-second
		}
		return a.storedEstimate()
	})
	_ = dashboardValidationBody(t, handler)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("validator did not start")
	}
	contractFile(t, filepath.Join(root, "p", "later.jsonl"), stepLine("later", "m", time.Unix(1_700_000_060, 0), nil) + "\n")
	releaseFirst()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("validator did not recheck changed sources")
	}
	for range 3 {
		if got := dashboardValidationBody(t, handler); got.Cache != "checking" || got.Report.System.N.Status != statusUnknown {
			t.Fatalf("old-source completion retained trust: %+v", got)
		}
	}
	releaseSecond()
	if got := dashboardAwaitValidation(t, handler, "current"); got.Report.System.N.Status != statusTrusted {
		t.Fatalf("latest-source validation lost trust: %+v", got)
	}
}

func TestDashboardTranscriptMemoReadsOnlyChangedFilesAndReprices(t *testing.T) {
	at := valueT0
	duplicate := stepLine("main", "m", at.Add(time.Hour), map[string]any{
		"isSidechain": true, "agentId": "x", "message": map[string]any{"id": "main", "model": "m",
			"content": []map[string]any{{"type": "tool_use", "id": "outside-tool"}}},
	})
	root := stepsRoot(t, []string{stepLine("main", "m", at, nil)}, []string{subagentLine("sub", "m", at), duplicate})
	outside := filepath.Join(root, "p", "outside.jsonl")
	contractFile(t, outside, stepLine("outside", "m", at.Add(time.Hour), nil) + "\n")
	opens := map[string]int{}
	memo := dashboardTranscriptMemo{readFile: func(path string) transcriptFile {
		opens[path]++
		return readTranscriptFile(path)
	}}
	from, to := at.Add(-time.Hour), at.Add(time.Second)
	steps, coverage := memo.readSteps(root, from, to, valueBook)
	if len(steps) != 2 || !steps[0].cost.known || steps[0].cost.usd != 1 {
		t.Fatalf("initial memo steps: %+v", steps)
	}
	original, originalCoverage := readStepsWith(root, from, to, valueBook)
	if !reflect.DeepEqual(steps, original) || !reflect.DeepEqual(coverage, originalCoverage) || !slices.Equal(steps[0].toolUses, []string{"outside-tool"}) {
		t.Fatal("memo changed duplicate/coverage behavior across the window boundary")
	}
	for range 2 {
		again, c := memo.readSteps(root, from, to, valueBook)
		if !reflect.DeepEqual(steps, again) || !reflect.DeepEqual(coverage, c) {
			t.Fatal("memo changed transcript semantics on repeated read")
		}
	}
	book := valueBook
	book.Rates = slices.Clone(valueBook.Rates)
	book.Rates[0].CacheWrite *= 2
	repriced, _ := memo.readSteps(root, from, to, book)
	if repriced[0].cost.usd != 2 {
		t.Fatalf("memo retained old prices: %+v", repriced[0].cost)
	}
	changed := filepath.Join(root, "p", "s1.jsonl")
	contractFile(t, changed, stepLine("main", "m", at, nil) + "\n"+stepLine("extra", "m", at, nil) + "\n")
	updated, _ := memo.readSteps(root, from, to, valueBook)
	if len(updated) != 3 {
		t.Fatalf("changed transcript not read: %d steps", len(updated))
	}
	for path, count := range opens {
		want := 1
		if path == changed {
			want = 2
		}
		if count != want {
			t.Errorf("transcript %s opened %d times, want %d", path, count, want)
		}
	}
	moved, _ := memo.readSteps(root, at.Add(30*time.Minute), at.Add(2*time.Hour), valueBook)
	if len(moved) != 1 || moved[0].id != "outside" || moved[0].cost.usd != 1 {
		t.Fatalf("moved window did not recover outside-file usage: %+v", moved)
	}
}

func TestDashboardServesEstimateDuringOutsideWindowTranscriptAppends(t *testing.T) {
	a, root := dashboardValidationFixture(t)
	handler := a.dashboardHandler("127.0.0.1", "7843")
	if got := dashboardAwaitValidation(t, handler, "current"); got.Report.System.N.Status != statusTrusted {
		t.Fatal("initial estimate is not trusted")
	}
	path := filepath.Join(root, "p", "s1.jsonl")
	transcript := stepLine("main", "m", time.Unix(1_699_999_999, 0), nil) + "\n"
	for i := range 5 {
		transcript += stepLine(string(rune('a' + i)), "m", time.Unix(1_700_000_060, 0), nil) + "\n"
		contractFile(t, path, transcript)
		if got := dashboardValidationBody(t, handler); got.Cache != "checking" || got.Report.System.N.Status != statusUnknown {
			t.Fatalf("append did not trigger untrusted checking: %+v", got)
		}
	}
	if got := dashboardAwaitValidation(t, handler, "current"); got.Report.System.N.Status != statusTrusted {
		t.Fatalf("outside-window append prevented trusted validation: %+v", got)
	}
}

func TestDashboardTranscriptMemoPreservesUnknownUsage(t *testing.T) {
	var lines []string
	for i, usage := range []any{nil, "malformed usage", []any{}} {
		lines = append(lines, stepLine("usage-"+string(rune('a'+i)), "m", valueT0, map[string]any{
			"message": map[string]any{"id": "usage-" + string(rune('a'+i)), "model": "m", "usage": usage},
		}))
	}
	lines = append(lines, stepLine("missing", "m", valueT0, map[string]any{"message": map[string]any{"id": "missing", "model": "m"}}))
	root := stepsRoot(t, lines, nil)
	memo := dashboardTranscriptMemo{}
	for range 2 {
		steps, coverage := memo.readSteps(root, valueT0.Add(-time.Second), valueT0.Add(time.Second), valueBook)
		if len(steps) != 4 || coverage.NoUsage != 2 || coverage.BadLines != 0 {
			t.Fatalf("unknown usage changed coverage: %+v", coverage)
		}
		for _, step := range steps {
			if step.cost.known {
				t.Fatalf("unknown usage was priced: %+v", step)
			}
		}
	}
}
