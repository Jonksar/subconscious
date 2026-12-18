package subconscious

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const dashboardAddr = "127.0.0.1:7843"
const dashboardCSP = "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self' data:; base-uri 'none'; frame-ancestors 'none'"

func dashboardArgs(args []string) (string, bool) {
	if len(args) == 0 {
		return dashboardAddr, true
	}
	if len(args) == 2 && args[0] == "--addr" && args[1] != "" {
		return args[1], true
	}
	if len(args) == 1 && strings.HasPrefix(args[0], "--addr=") && len(args[0]) > len("--addr=") {
		return strings.TrimPrefix(args[0], "--addr="), true
	}
	return "", false
}

func dashboardListenAddr(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" || strings.Trim(port, "0123456789") != "" {
		return "", fmt.Errorf("dashboard requires a loopback HOST and numeric PORT")
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 0 || portNumber > 65535 {
		return "", fmt.Errorf("dashboard port must be between 0 and 65535")
	}
	ip := net.ParseIP(host)
	if strings.EqualFold(host, "localhost") {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil || len(addresses) == 0 {
			return "", fmt.Errorf("cannot resolve localhost to loopback")
		}
		for _, address := range addresses {
			if !address.IP.IsLoopback() || address.Zone != "" {
				return "", fmt.Errorf("localhost resolved outside loopback")
			}
		}
		ip = addresses[0].IP
	}
	if ip == nil || !ip.IsLoopback() {
		return "", fmt.Errorf("dashboard must bind to a loopback address")
	}
	return net.JoinHostPort(ip.String(), strconv.Itoa(portNumber)), nil
}

func (a app) serveDashboard(out io.Writer, addr string) error {
	addr, err := dashboardListenAddr(addr)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	handler, stopValidation := a.dashboardHandler(host, port)
	defer stopValidation()
	server := http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 20 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	shutdownDone := make(chan error, 1)
	go func() {
		<-ctx.Done()
		stopValidation()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutdownDone <- server.Shutdown(shutdown)
	}()
	fmt.Fprintf(out, "http://%s/\n", listener.Addr())
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-shutdownDone
}

type dashboardCacheEntry struct {
	body []byte
	etag string
}

func (a app) dashboardHandler(host, port string) (http.Handler, func()) {
	memo := dashboardTranscriptMemo{}
	return a.dashboardHandlerWithValidator(host, port, func(ctx context.Context) cachedEstimate {
		return a.cachedEstimateWith(func(root string, from, to time.Time, book priceBook) ([]mainStep, stepCoverage) {
			return memo.readStepsContext(ctx, root, from, to, book)
		})
	})
}

func (a app) dashboardHandlerWithValidator(host, port string, validate func(context.Context) cachedEstimate) (http.Handler, func()) {
	return a.dashboardHandlerWithSources(host, port, validate, a.dashboardData)
}

func (a app) dashboardHandlerWithSources(host, port string, validate func(context.Context) cachedEstimate, load func(dashboardFilter, time.Time, cachedEstimate) (dashboardPayload, error)) (http.Handler, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	var workers sync.WaitGroup
	cache := map[dashboardFilter]dashboardCacheEntry{}
	var snapshot, estimateSources string
	var estimate cachedEstimate
	var validating chan struct{}
	var retryValidation time.Time
	stop := func() {
		mu.Lock()
		cancel()
		mu.Unlock()
		workers.Wait()
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", dashboardCSP)
		requestHost, requestPort, err := net.SplitHostPort(r.Host)
		if err != nil || requestPort != port || (requestHost != host && !strings.EqualFold(requestHost, "localhost")) {
			http.Error(w, "Local requests only", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, dashboardHTML)
		case "/app.css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			_, _ = io.WriteString(w, dashboardCSS)
		case "/app.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			_, _ = io.WriteString(w, dashboardJS)
		case "/notes.json":
			// Require a same-origin scripted request, not a navigation or embed.
			if r.Header.Get("X-Dashboard-Notes") != "1" {
				http.Error(w, "Open the Notes tab", http.StatusForbidden)
				return
			}
			rows, unreadable, err := a.dashboardLedger()
			if err != nil {
				http.Error(w, "Cannot read notes", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			history, historyErr := a.loadHistoricalEffects()
			_ = json.NewEncoder(w).Encode(map[string]any{"notes": dashboardNotes(rows, history), "unreadable": unreadable, "history_error": historyErr != nil})
		case "/data.json":
			filter, err := dashboardQuery(r.URL.RawQuery)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			budget, stopWaiting := context.WithTimeout(r.Context(), 2*time.Second)
			defer stopWaiting()
			waited := false
			checkEstimate := func(sources string) (cachedEstimate, error) {
				if err := ctx.Err(); err != nil {
					return cachedEstimate{}, err
				}
				if err := r.Context().Err(); err != nil {
					return cachedEstimate{}, err
				}
				if sources == estimateSources && estimate.Cache != "" && !(estimate.Cache == "current" && estimate.Report != nil && estimate.Report.expired(dashboardTime(a.clock()))) {
					return estimate, nil
				}
				if !waited && !time.Now().Before(retryValidation) {
					waited = true
					if validating == nil {
						validating = make(chan struct{})
						done := validating
						workers.Add(1)
						go func() {
							defer workers.Done()
							started := time.Now()
							result := validate(ctx)
							elapsed := time.Since(started)
							mu.Lock()
							defer mu.Unlock()
							// Appending to a live transcript can invalidate every slow scan.
							// Rest between scans, never extending trust to a new signature.
							if elapsed > 10*time.Second {
								retryValidation = time.Now().Add(min(elapsed, time.Minute))
							}
							if ctx.Err() == nil {
								estimate, estimateSources = result, sources
							}
							validating = nil
							close(done)
						}()
					}
					done := validating
					mu.Unlock()
					completed := false
					select {
					case <-done:
						completed = true
					case <-budget.Done():
					case <-ctx.Done():
					}
					mu.Lock()
					if err := ctx.Err(); err != nil {
						return cachedEstimate{}, err
					}
					if err := r.Context().Err(); err != nil {
						return cachedEstimate{}, err
					}
					if completed && sources == estimateSources && sources == a.dashboardEstimateSources() {
						return estimate, nil
					}
				}
				pending := a.storedEstimate()
				reason := "checking the estimate against current inputs"
				// Check the whole saved generation before stale demotes its numbers.
				// A matching scan is historical evidence, not trust in changed files.
				if estimate.Cache == "current" && pending.Report != nil && !pending.Report.expired(dashboardTime(a.clock())) && reflect.DeepEqual(estimate.Report, pending.Report) {
					pending.LastMatch = true
					reason = "last input check matched this saved report; live files changed, revalidation pending"
				}
				pending = pending.stale(reason)
				pending.Cache = "checking"
				return pending, nil
			}
			entry, err := func() (dashboardCacheEntry, error) {
				mu.Lock()
				defer mu.Unlock()
				sources := a.dashboardEstimateSources()
				currentEstimate, err := checkEstimate(sources)
				if err != nil {
					return dashboardCacheEntry{}, err
				}
				for range 3 {
					now := time.Now()
					current, err := a.dashboardSnapshot(now, currentEstimate)
					if err != nil {
						return dashboardCacheEntry{}, err
					}
					if current != snapshot {
						clear(cache)
						snapshot = current
					}
					entry, ok := cache[filter]
					after := current
					if !ok {
						data, err := load(filter, now, currentEstimate)
						if err != nil {
							return dashboardCacheEntry{}, err
						}
						body, err := json.Marshal(data)
						if err != nil {
							return dashboardCacheEntry{}, err
						}
						after, err = a.dashboardSnapshot(time.Now(), currentEstimate)
						if err != nil {
							return dashboardCacheEntry{}, err
						}
						entry = dashboardCacheEntry{body: body, etag: `"` + contentID([]any{current, filter}) + `"`}
					}
					if after != current {
						if budget.Err() != nil {
							break
						}
						continue
					}
					if latest := a.dashboardEstimateSources(); latest != sources {
						clear(cache)
						var data dashboardPayload
						if err := json.Unmarshal(entry.body, &data); err != nil {
							return dashboardCacheEntry{}, err
						}
						data.Estimate, err = checkEstimate(latest)
						if err != nil {
							return dashboardCacheEntry{}, err
						}
						entry.body, err = json.Marshal(data)
						if err != nil {
							return dashboardCacheEntry{}, err
						}
						entry.etag = `"` + contentID(entry.body) + `"`
						return entry, nil
					}
					if !ok {
						if len(cache) >= 64 {
							clear(cache)
						}
						cache[filter] = entry
					}
					return entry, nil
				}
				// No consistent snapshot yet. Never cache or publish a mixed read.
				return dashboardCacheEntry{}, nil
			}()
			if err != nil {
				http.Error(w, "Cannot read dashboard state", http.StatusServiceUnavailable)
				return
			}
			if entry.body == nil {
				w.Header().Set("Retry-After", "5")
				w.WriteHeader(http.StatusAccepted)
				return
			}
			w.Header().Set("ETag", entry.etag)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			for _, tag := range strings.Split(r.Header.Get("If-None-Match"), ",") {
				tag = strings.TrimSpace(tag)
				if tag == "*" || strings.TrimPrefix(tag, "W/") == entry.etag {
					w.WriteHeader(http.StatusNotModified)
					return
				}
			}
			_, _ = w.Write(entry.body)
		default:
			http.NotFound(w, r)
		}
	})
	return handler, stop
}

type dashboardFilter struct {
	Basis         string
	Days          int
	Mind, Project string
}

func dashboardQuery(raw string) (dashboardFilter, error) {
	filter := dashboardFilter{Basis: "api", Days: 14}
	if len(raw) > 4096 {
		return filter, fmt.Errorf("dashboard query too long")
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return filter, fmt.Errorf("invalid dashboard query")
	}
	for key, value := range values {
		if len(value) != 1 {
			return filter, fmt.Errorf("dashboard query values must be provided once")
		}
		switch key {
		case "basis":
			if !costBasis(value[0]) {
				return filter, fmt.Errorf("unknown cost basis")
			}
			filter.Basis = value[0]
		case "days":
			switch value[0] {
			case "1", "7", "14", "30", "90":
				filter.Days, _ = strconv.Atoi(value[0])
			default:
				return filter, fmt.Errorf("days must be 1, 7, 14, 30 or 90")
			}
		case "mind", "project":
			if !dashboardDimension(value[0]) {
				return filter, fmt.Errorf("invalid dashboard dimension")
			}
			if key == "mind" {
				filter.Mind = value[0]
			} else {
				filter.Project = value[0]
			}
		default:
			return filter, fmt.Errorf("unknown dashboard query parameter")
		}
	}
	return filter, nil
}

func dashboardDimension(value string) bool {
	return len(value) <= 255 && utf8.ValidString(value) && value != "." && value != ".." &&
		!strings.Contains(value, "/") && !strings.ContainsFunc(value, unicode.IsControl)
}

func (a app) dashboardEstimateSources() string {
	var key strings.Builder
	stat := func(path string) {
		info, err := os.Stat(path)
		appendDashboardFileInfo(&key, path, info, err)
	}
	for _, path := range []string{filepath.Join(a.state, "ledger.jsonl"), a.estimatePath(), filepath.Join(a.state, experimentFile), filepath.Join(a.state, experimentOverride)} {
		stat(path)
	}
	stat(filepath.Join(a.state, priceProofFile))
	card, _, err := priceCardPath()
	fmt.Fprintf(&key, "price %q %v\n", card, err)
	if filepath.IsAbs(card) {
		stat(card)
	}
	root := transcriptRoot()
	stat(root)
	var coverage stepCoverage
	mains, subagents := discoverTranscripts(root, &coverage)
	for _, path := range mains {
		stat(path)
	}
	for _, main := range sortedKeys(subagents) {
		for _, path := range subagents[main] {
			stat(path)
		}
	}
	fmt.Fprintf(&key, "transcripts unreadable %q\n", coverage.Unreadable)
	a.appendDashboardRunSources(&key, true)
	return key.String()
}

func appendDashboardFileInfo(key *strings.Builder, path string, info os.FileInfo, err error) {
	if err != nil {
		fmt.Fprintf(key, "%q %v\n", path, err)
		return
	}
	fmt.Fprintf(key, "%q %d %d %v\n", path, info.Size(), info.ModTime().UnixNano(), info.Mode())
}

func (a app) appendDashboardRunSources(key *strings.Builder, includeJobs bool) {
	runs := filepath.Join(a.state, "runs")
	entries, err := os.ReadDir(runs)
	if includeJobs || err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(key, "runs %q %v\n", runs, err)
	}
	for _, entry := range entries {
		if !entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		dir := filepath.Join(runs, entry.Name())
		if includeJobs {
			path := filepath.Join(dir, "job.json")
			info, err := os.Stat(path)
			appendDashboardFileInfo(key, path, info, err)
		}
		for _, name := range []string{"codex.log", filepath.Join("binding", "codex.log")} {
			path := filepath.Join(dir, name)
			info, err := os.Lstat(path)
			if !includeJobs && errors.Is(err, os.ErrNotExist) {
				continue
			}
			appendDashboardFileInfo(key, path, info, err)
			if err == nil && info.Mode()&os.ModeSymlink != 0 {
				info, err := os.Stat(path)
				appendDashboardFileInfo(key, path, info, err)
			}
		}
	}
}

func (a app) dashboardSnapshot(now time.Time, estimate cachedEstimate) (string, error) {
	paths := []string{filepath.Join(a.state, "ledger.jsonl"), a.estimatePath(), filepath.Join(a.state, historicalEffectsFile), filepath.Join(a.state, effectPricesFile), filepath.Join(a.state, priceProofFile),
		filepath.Join(a.state, experimentFile), filepath.Join(a.state, experimentOverride)}
	agents, err := agentsPath()
	if err != nil {
		return "", err
	}
	priceCard, _, err := priceCardPath()
	if err != nil {
		return "", err
	}
	if path := priceCard; filepath.IsAbs(path) {
		paths = append(paths, path)
	}
	var key strings.Builder
	fmt.Fprintf(&key, "%s\nprice %q\n", now.Local().Format(time.DateOnly), priceCard)
	fmt.Fprintf(&key, "estimate %q %q\n", estimate.Cache, estimate.Reason)
	for _, path := range paths {
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(&key, "%q missing\n", path)
			continue
		}
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&key, "%q %d %d %v\n", path, info.Size(), info.ModTime().UnixNano(), info.Mode())
	}
	a.appendDashboardRunSources(&key, false)
	entries, err := os.ReadDir(agents)
	fmt.Fprintf(&key, "agents %q read %v\n", agents, err)
	for _, entry := range entries {
		name, markdown := strings.CutSuffix(entry.Name(), ".md")
		if !markdown || !validAgent.MatchString(name) || entry.IsDir() {
			continue
		}
		info, err := os.Stat(filepath.Join(agents, entry.Name()))
		if err != nil {
			fmt.Fprintf(&key, "%q unavailable %v\n", entry.Name(), err)
			continue
		}
		fmt.Fprintf(&key, "%q %d %d\n", entry.Name(), info.Size(), info.ModTime().UnixNano())
	}
	root, err := os.OpenRoot(a.state)
	fmt.Fprintf(&key, "admission root %v\n", err)
	if err != nil {
		return key.String(), nil
	}
	defer root.Close()
	dir, err := root.Open(admissionDir)
	fmt.Fprintf(&key, "admissions read %v\n", err)
	if err != nil {
		return key.String(), nil
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		fmt.Fprintf(&key, "admissions stat %v\n", err)
		return key.String(), nil
	}
	fmt.Fprintf(&key, "%q %d %d\n", admissionDir, info.Size(), info.ModTime().UnixNano())
	if !info.IsDir() {
		return key.String(), nil
	}
	entries, err = dir.ReadDir(64)
	if err != nil && err != io.EOF {
		fmt.Fprintf(&key, "admissions entries %v\n", err)
		return key.String(), nil
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	attempted := 0
	for _, entry := range entries {
		if attempted >= maxInventorCandidates {
			break
		}
		id, jsonFile := strings.CutSuffix(entry.Name(), ".json")
		if !jsonFile || !strictChildID.MatchString(id) || !entry.Type().IsRegular() {
			continue
		}
		attempted++
		info, err := root.Stat(filepath.Join(admissionDir, entry.Name()))
		if err != nil {
			fmt.Fprintf(&key, "%q unavailable %v\n", entry.Name(), err)
			continue
		}
		fmt.Fprintf(&key, "%q %d %d\n", entry.Name(), info.Size(), info.ModTime().UnixNano())
	}
	return key.String(), nil
}
