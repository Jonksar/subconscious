package subconscious

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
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

func TestDashboardSlowScanRestsWithoutExtendingTrust(t *testing.T) {
	a, root := dashboardValidationFixture(t)
	synctest.Test(t, func(t *testing.T) {
		var scans atomic.Int32
		handler, stop := a.dashboardHandlerWithValidator("127.0.0.1", "7843", func(context.Context) cachedEstimate {
			if scans.Add(1) == 1 {
				time.Sleep(15 * time.Second)
			}
			return a.storedEstimate()
		})
		defer stop()
		if got := dashboardValidationBody(t, handler); got.Cache != "checking" {
			t.Fatalf("initial: %s", got.Cache)
		}
		time.Sleep(14 * time.Second)
		if got := dashboardValidationBody(t, handler); got.Cache != "current" {
			t.Fatalf("unchanged: %s", got.Cache)
		}
		contractFile(t, filepath.Join(root, "p", "s1.jsonl"), "{}\n")
		if got := dashboardValidationBody(t, handler); got.Cache != "checking" || scans.Load() != 1 || got.Report.System.N.Status == statusTrusted || !got.LastMatch {
			t.Fatal("lost the prior match, served trust or started a second scan during rest")
		}
		replacement := a.storedEstimate().Report
		replacement.Continuous.Pending++
		if err := writeJSON(a.estimatePath(), replacement); err != nil {
			t.Fatal(err)
		}
		if got := dashboardValidationBody(t, handler); got.LastMatch || got.Cache != "checking" {
			t.Fatal("replacement inherited a prior match")
		}
		time.Sleep(15 * time.Second)
		if got := dashboardValidationBody(t, handler); got.Cache != "current" || scans.Load() != 2 {
			t.Fatal("validation did not resume")
		}
	})
}

func TestDashboardChangingSnapshotRetriesWithoutTrust(t *testing.T) {
	a, _ := dashboardValidationFixture(t)
	busy := true
	log := filepath.Join(a.state, "runs", "busy", "codex.log")
	if err := os.MkdirAll(filepath.Dir(log), 0700); err != nil {
		t.Fatal(err)
	}
	var content string
	handler, stop := a.dashboardHandlerWithSources("127.0.0.1", "7843", func(context.Context) cachedEstimate { return a.cachedEstimate() }, func(f dashboardFilter, now time.Time, e cachedEstimate) (dashboardPayload, error) {
		data, err := a.dashboardData(f, now, e)
		if busy {
			content += "x"
			contractFile(t, log, content)
		}
		return data, err
	})
	defer stop()
	res := dashboardImmediateHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "*")
	if res.Code != http.StatusAccepted || res.Header().Get("ETag") != "" || res.Body.Len() != 0 || res.Header().Get("Retry-After") != "5" {
		t.Fatalf("busy: %d %v %d", res.Code, res.Header(), res.Body.Len())
	}
	busy = false
	if got := dashboardAwaitValidation(t, handler, "current"); got.Report.System.N.Status != statusTrusted {
		t.Fatal("stable snapshot did not recover")
	}
}

func TestDashboardChangingSnapshotExhaustsWaitBudget(t *testing.T) {
	a, _ := dashboardValidationFixture(t)
	log := filepath.Join(a.state, "runs", "busy", "codex.log")
	if err := os.MkdirAll(filepath.Dir(log), 0700); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		changed := false
		var scans atomic.Int32
		handler, stop := a.dashboardHandlerWithSources("127.0.0.1", "7843", func(context.Context) cachedEstimate {
			if scans.Add(1) == 1 {
				time.Sleep(3 * time.Second)
			}
			return a.storedEstimate()
		}, func(f dashboardFilter, now time.Time, e cachedEstimate) (dashboardPayload, error) {
			data, err := a.dashboardData(f, now, e)
			if !changed {
				changed = true
				contractFile(t, log, "x")
			}
			return data, err
		})
		defer stop()
		res := dashboardImmediateHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "*")
		if res.Code != http.StatusAccepted || res.Header().Get("ETag") != "" || res.Body.Len() != 0 || res.Header().Get("Retry-After") != "5" {
			t.Fatalf("exhausted budget: %d %v %d", res.Code, res.Header(), res.Body.Len())
		}
		if got := dashboardAwaitValidation(t, handler, "current"); got.Report.System.N.Status != statusTrusted {
			t.Fatal("stable snapshot did not recover")
		}
	})
}

func TestDashboardBlockedValidationReturnsChecking(t *testing.T) {
	a, _ := dashboardValidationFixture(t)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	handler, stop := a.dashboardHandlerWithValidator("127.0.0.1", "7843", func(ctx context.Context) cachedEstimate {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return a.storedEstimate()
	})
	t.Cleanup(stop)
	started := time.Now()
	response := dashboardImmediateHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "")
	if elapsed := time.Since(started); elapsed < 1900*time.Millisecond || elapsed > 2500*time.Millisecond {
		t.Fatalf("blocked validation waited %v, want one two-second budget", elapsed)
	}
	var body dashboardPayload
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil || body.Estimate.Cache != "checking" ||
		body.Estimate.Reason != "checking the estimate against current inputs" || strings.Contains(response.Body.String(), `"status":"trusted"`) {
		t.Fatalf("blocked validation did not serve checking/untrusted: %d %s", response.Code, response.Body)
	}
	unblock()
	settled := dashboardImmediateHTTPRequest(handler, "GET", "/data.json", "localhost:7843", response.Header().Get("ETag"))
	if settled.Code != http.StatusOK || json.Unmarshal(settled.Body.Bytes(), &body) != nil || body.Estimate.Cache != "current" || body.Estimate.Report.System.N.Status != statusTrusted {
		t.Fatalf("completed validation lost trust: %d %s", settled.Code, settled.Body)
	}
	if cached := dashboardImmediateHTTPRequest(handler, "GET", "/data.json", "localhost:7843", settled.Header().Get("ETag")); cached.Code != http.StatusNotModified {
		t.Fatalf("settled conditional poll = %d: %s", cached.Code, cached.Body)
	}
}

func TestDashboardNeverTrustsOldSourceValidation(t *testing.T) {
	a, root := dashboardValidationFixture(t)
	release := make(chan struct{})
	started := make(chan int, 2)
	var calls atomic.Int32
	handler, stop := a.dashboardHandlerWithValidator("127.0.0.1", "7843", func(ctx context.Context) cachedEstimate {
		call := calls.Add(1)
		started <- int(call)
		if call == 1 {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return a.storedEstimate()
	})
	t.Cleanup(stop)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- dashboardImmediateHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "") }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("validator did not start")
	}
	contractFile(t, filepath.Join(root, "p", "later.jsonl"), stepLine("later", "m", time.Unix(1_700_000_060, 0), nil)+"\n")
	close(release)
	select {
	case response := <-done:
		var body dashboardPayload
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil || body.Estimate.Cache != "checking" || strings.Contains(response.Body.String(), `"status":"trusted"`) {
			t.Fatalf("old-source completion retained trust: %d %s", response.Code, response.Body)
		}
	case <-time.After(time.Second):
		t.Fatal("old-source completion did not finish its request")
	}
	select {
	case <-started:
		t.Fatal("validator restarted without a new request")
	case <-time.After(20 * time.Millisecond):
	}
	if got := dashboardValidationBody(t, handler); got.Cache != "current" || got.Report.System.N.Status != statusTrusted || calls.Load() != 2 {
		t.Fatalf("new request did not validate latest inputs: %+v, calls %d", got, calls.Load())
	}
}

func TestDashboardValidationIsSingleFlight(t *testing.T) {
	a, _ := dashboardValidationFixture(t)
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	handler, stop := a.dashboardHandlerWithValidator("127.0.0.1", "7843", func(ctx context.Context) cachedEstimate {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return a.storedEstimate()
	})
	t.Cleanup(stop)
	time.Sleep(20 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatal("validator started without a request")
	}
	done := make(chan *httptest.ResponseRecorder, 8)
	for range 8 {
		go func() { done <- dashboardImmediateHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "") }()
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("validator did not start")
	}
	close(release)
	for range 8 {
		select {
		case response := <-done:
			var body dashboardPayload
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil || body.Estimate.Cache != "current" || body.Estimate.Report.System.N.Status != statusTrusted {
				t.Fatalf("parallel validation response: %d %s", response.Code, response.Body)
			}
		case <-time.After(time.Second):
			t.Fatal("parallel request did not share completed validation")
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("parallel requests started %d validators", calls.Load())
	}
}

func TestDashboardRequestCancellationLeavesSharedValidation(t *testing.T) {
	a, _ := dashboardValidationFixture(t)
	started, release := make(chan struct{}), make(chan struct{})
	handler, stop := a.dashboardHandlerWithValidator("127.0.0.1", "7843", func(ctx context.Context) cachedEstimate {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return a.storedEstimate()
	})
	t.Cleanup(stop)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request := httptest.NewRequest("GET", "http://localhost:7843/data.json", nil).WithContext(ctx)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		done <- response
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("validator did not start")
	}
	cancel()
	select {
	case response := <-done:
		if response.Code != http.StatusServiceUnavailable {
			t.Fatalf("cancelled request = %d", response.Code)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled request kept waiting")
	}
	close(release)
	if got := dashboardValidationBody(t, handler); got.Cache != "current" || got.Report.System.N.Status != statusTrusted {
		t.Fatalf("request cancellation stopped shared validation: %+v", got)
	}
}

func TestDashboardStopCancelsAndJoinsValidation(t *testing.T) {
	a, _ := dashboardValidationFixture(t)
	started, exited := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	handler, stop := a.dashboardHandlerWithValidator("127.0.0.1", "7843", func(ctx context.Context) cachedEstimate {
		calls.Add(1)
		close(started)
		<-ctx.Done()
		close(exited)
		return a.storedEstimate()
	})
	t.Cleanup(stop)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- dashboardImmediateHTTPRequest(handler, "GET", "/data.json", "localhost:7843", "") }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("validator did not start")
	}
	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("stop did not cancel and join validation")
	}
	select {
	case <-exited:
	default:
		t.Fatal("validator survived stop")
	}
	select {
	case response := <-done:
		if response.Code != http.StatusServiceUnavailable {
			t.Fatalf("stopped request = %d", response.Code)
		}
	case <-time.After(time.Second):
		t.Fatal("server cancellation kept request waiting")
	}
	if response := dashboardImmediateHTTPRequest(handler, "GET", "/data.json", "localhost:7843", ""); response.Code != http.StatusServiceUnavailable || calls.Load() != 1 {
		t.Fatalf("stopped handler restarted validation: %d, calls %d", response.Code, calls.Load())
	}
}

func TestDashboardValidationStatesAndLateSourceGuard(t *testing.T) {
	for _, state := range []string{"current", "stale", "missing", "unreadable"} {
		for _, late := range []bool{false, true} {
			t.Run(state+"/late="+strconv.FormatBool(late), func(t *testing.T) {
				a, root := dashboardValidationFixture(t)
				switch state {
				case "stale":
					rep := a.storedEstimate().Report
					rep.Generated = rep.Generated.Add(-rep.Window[1].Sub(rep.Window[0]))
					if err := writeJSON(a.estimatePath(), rep); err != nil {
						t.Fatal(err)
					}
				case "missing":
					if err := os.Remove(a.estimatePath()); err != nil {
						t.Fatal(err)
					}
				case "unreadable":
					contractFile(t, a.estimatePath(), "not json")
				}
				var once sync.Once
				handler, stop := a.dashboardHandlerWithValidator("127.0.0.1", "7843", func(ctx context.Context) cachedEstimate {
					result := a.cachedEstimate()
					if late {
						once.Do(func() {
							contractFile(t, filepath.Join(root, "p", "late.jsonl"), stepLine("later", "m", time.Unix(1_700_000_060, 0), nil)+"\n")
						})
					}
					return result
				})
				t.Cleanup(stop)
				got := dashboardValidationBody(t, handler)
				if late {
					if got.Cache != "checking" {
						t.Fatalf("late source retained %s result: %+v", state, got)
					}
					got = dashboardValidationBody(t, handler)
				}
				if got.Cache != state || state == "current" && got.Report.System.N.Status != statusTrusted || state == "stale" && got.Report.System.N.Status != statusUnknown {
					t.Fatalf("validated %s result = %+v", state, got)
				}
			})
		}
	}
}

func TestDashboardLateSourceGuardWaitsForFastValidation(t *testing.T) {
	for _, inWindow := range []bool{false, true} {
		t.Run(strconv.FormatBool(inWindow), func(t *testing.T) {
			a, root := dashboardValidationFixture(t)
			change := false
			a.now = func() float64 {
				if change {
					change = false
					at := time.Unix(1_700_000_060, 0)
					if inWindow {
						at = time.Unix(1_699_999_999, 0)
					}
					contractFile(t, filepath.Join(root, "p", "late.jsonl"), stepLine("later", "m", at, nil)+"\n")
				}
				return 1.7e9
			}
			handler := dashboardTestHandler(t, a, "127.0.0.1", "7843")
			if got := dashboardValidationBody(t, handler); got.Cache != "current" {
				t.Fatalf("initial estimate = %+v", got)
			}
			change = true
			got := dashboardValidationBody(t, handler)
			want := "current"
			if inWindow {
				want = "stale"
			}
			if got.Cache != want || inWindow && got.Reason != "report inputs changed since this estimate was generated" || !inWindow && got.Report.System.N.Status != statusTrusted {
				t.Fatalf("late source validation = %+v, want %s", got, want)
			}
		})
	}
}

func TestDashboardExpiredEstimateTimeoutRemovesTrust(t *testing.T) {
	a, _ := dashboardValidationFixture(t)
	now := a.clock()
	a.now = func() float64 { return now }
	release := make(chan struct{})
	var calls atomic.Int32
	handler, stop := a.dashboardHandlerWithValidator("127.0.0.1", "7843", func(ctx context.Context) cachedEstimate {
		if calls.Add(1) > 1 {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return a.cachedEstimate()
	})
	t.Cleanup(stop)
	if got := dashboardValidationBody(t, handler); got.Cache != "current" {
		t.Fatalf("initial estimate = %+v", got)
	}
	rep := a.storedEstimate().Report
	now = seconds(rep.Generated.Add(rep.Window[1].Sub(rep.Window[0])))
	got := dashboardValidationBody(t, handler)
	if got.Cache != "checking" || got.Report.System.N.Status != statusUnknown || got.LastMatch {
		t.Fatalf("expired validation timeout retained trust or a match: %+v", got)
	}
	close(release)
	if got := dashboardValidationBody(t, handler); got.Cache != "stale" || got.Reason != "estimate generation falls outside the report window" {
		t.Fatalf("completed expiry validation = %+v", got)
	}
}

func TestDashboardMemoExpandingBothEdges(t *testing.T) {
	at := valueT0.Add(time.Hour)
	root := stepsRoot(t, []string{stepLine("a", "m", at.Add(-time.Minute), nil), stepLine("b", "m", at, nil), stepLine("c", "m", at.Add(time.Minute), nil)}, nil)
	var memo dashboardTranscriptMemo
	for _, window := range [][2]time.Time{{at, at.Add(time.Minute)}, {at.Add(-time.Minute), at.Add(time.Minute)}, {at.Add(-time.Minute), at.Add(2 * time.Minute)}, {at, at.Add(time.Minute)}} {
		steps, cov := memo.readSteps(root, window[0], window[1], valueBook)
		want, wantCov := readStepsWith(root, window[0], window[1], valueBook)
		if !reflect.DeepEqual(steps, want) || !reflect.DeepEqual(cov, wantCov) {
			t.Fatalf("memo differs from fresh read for %v", window)
		}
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
	contractFile(t, outside, stepLine("outside", "m", at.Add(time.Hour), nil)+"\n")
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
	// Real validation alternates the rolling and contract-lifetime windows.
	for range 2 {
		memo.readSteps(root, from.Add(-24*time.Hour), to, valueBook)
		memo.readSteps(root, from, to, valueBook)
	}
	book := valueBook
	book.Rates = slices.Clone(valueBook.Rates)
	book.Rates[0].CacheWrite *= 2
	repriced, _ := memo.readSteps(root, from, to, book)
	if repriced[0].cost.usd != 2 {
		t.Fatalf("memo retained old prices: %+v", repriced[0].cost)
	}
	changed := filepath.Join(root, "p", "s1.jsonl")
	contractFile(t, changed, stepLine("main", "m", at, nil)+"\n"+stepLine("extra", "m", at, nil)+"\n")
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
	handler := dashboardTestHandler(t, a, "127.0.0.1", "7843")
	if got := dashboardAwaitValidation(t, handler, "current"); got.Report.System.N.Status != statusTrusted {
		t.Fatal("initial estimate is not trusted")
	}
	path := filepath.Join(root, "p", "s1.jsonl")
	transcript := stepLine("main", "m", time.Unix(1_699_999_999, 0), nil) + "\n"
	for i := range 5 {
		transcript += stepLine(string(rune('a'+i)), "m", time.Unix(1_700_000_060, 0), nil) + "\n"
		contractFile(t, path, transcript)
		if got := dashboardValidationBody(t, handler); got.Cache != "current" || got.Report.System.N.Status != statusTrusted {
			t.Fatalf("outside-window append did not retain current trust in the same response: %+v", got)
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
