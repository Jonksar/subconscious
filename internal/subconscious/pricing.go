package subconscious

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// All categories are disjoint. Reasoning tokens are already part of output.
type tokenUsage struct {
	Input      int64 `json:"uncached_input"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
	Output     int64 `json:"output"`
}

type priceRate struct {
	Model        string   `json:"model"`
	Version      string   `json:"version"`
	Effective    string   `json:"effective"`
	Basis        string   `json:"basis"`
	Input        float64  `json:"uncached_input_per_million"`
	CacheRead    float64  `json:"cache_read_per_million"`
	CacheWrite   float64  `json:"cache_write_per_million"`
	CacheWrite1h *float64 `json:"cache_write_1h_per_million,omitempty"`
	Output       float64  `json:"output_per_million"`
	// Logs without a named model can be priced as the requested model only
	// when its rate explicitly opts in.
	AcceptRequested bool `json:"price_unreported_as_requested,omitempty"`
}

func (rate *priceRate) UnmarshalJSON(data []byte) error {
	type rateFields priceRate
	fields := struct {
		*rateFields
		Input      *float64 `json:"uncached_input_per_million"`
		CacheRead  *float64 `json:"cache_read_per_million"`
		CacheWrite *float64 `json:"cache_write_per_million"`
		Output     *float64 `json:"output_per_million"`
	}{rateFields: (*rateFields)(rate)}
	if err := decodeStrict(data, &fields); err != nil {
		return err
	}
	if fields.Input == nil || fields.CacheRead == nil || fields.CacheWrite == nil || fields.Output == nil {
		return fmt.Errorf("all price categories must be explicit, including zero rates")
	}
	rate.Input, rate.CacheRead, rate.CacheWrite, rate.Output = *fields.Input, *fields.CacheRead, *fields.CacheWrite, *fields.Output
	return nil
}

type priceBook struct {
	Schema int         `json:"schema"`
	Rates  []priceRate `json:"rates"`
}

type pricedCall struct {
	Model     string      `json:"model,omitempty"`
	Requested string      `json:"requested_model,omitempty"`
	Identity  string      `json:"identity,omitempty"`
	PricedAt  time.Time   `json:"priced_at,omitzero"`
	Usage     *tokenUsage `json:"usage"`
	Rate      *priceRate  `json:"rate"`
	USD       *float64    `json:"usd"`
}

func money(n float64) bool    { return n >= 0 && n <= 1e9 }
func costBasis(s string) bool { return s == "api" || s == "quota_estimate" }

func readStrictFile(path string, value any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 256*1024+1))
	if err != nil {
		return err
	}
	if len(data) > 256*1024 {
		return fmt.Errorf("JSON input exceeds 256 KiB")
	}
	return decodeStrict(data, value)
}

func decodeStrict(data []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if decoder.Decode(new(json.RawMessage)) != io.EOF {
		return fmt.Errorf("expected one JSON value")
	}
	return nil
}

func priceCardPath() (string, bool, error) {
	path, set := os.LookupEnv("SUBCONSCIOUS_PRICE_CARD")
	if set {
		return path, false, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", true, err
	}
	return filepath.Join(home, ".config", "subconscious", "prices.json"), true, nil
}

func readPrices() (priceBook, error) {
	var book priceBook
	path, defaultCard, err := priceCardPath()
	if err != nil {
		return book, err
	}
	if path == "" {
		return book, nil
	}
	if !filepath.IsAbs(path) {
		return book, fmt.Errorf("price card path must be absolute")
	}
	if err := readStrictFile(path, &book); err != nil {
		if defaultCard && os.IsNotExist(err) {
			return priceBook{}, nil
		}
		return priceBook{}, err
	}
	if book.Schema != 1 || len(book.Rates) == 0 {
		return priceBook{}, fmt.Errorf("expected schema 1 with price rates")
	}
	seenDates, seenVersions := map[[2]string]bool{}, map[[2]string]bool{}
	for _, rate := range book.Rates {
		date, err := time.Parse(time.DateOnly, rate.Effective)
		key, version := [2]string{rate.Model, rate.Effective}, [2]string{rate.Model, rate.Version}
		if err != nil || date.Format(time.DateOnly) != rate.Effective || rate.Model == "" || rate.Version == "" ||
			!costBasis(rate.Basis) || !money(rate.Input) || rate.Input == 0 || !money(rate.CacheRead) || !money(rate.CacheWrite) ||
			(rate.CacheWrite1h != nil && !money(*rate.CacheWrite1h)) || !money(rate.Output) || rate.Output == 0 || seenDates[key] || seenVersions[version] {
			return priceBook{}, fmt.Errorf("invalid or duplicate price rate for model %q", rate.Model)
		}
		seenDates[key], seenVersions[version] = true, true
	}
	return book, nil
}

func (book priceBook) rate(model string, at time.Time) *priceRate {
	date := at.UTC().Format(time.DateOnly)
	var best *priceRate
	for _, rate := range book.Rates {
		if rate.Model == model && rate.Effective <= date && (best == nil || rate.Effective > best.Effective) {
			best = &rate
		}
	}
	return best
}

func priceCall(model string, usage *tokenUsage, rate *priceRate) pricedCall {
	bill := pricedCall{Model: model, Usage: usage}
	if model == "" || rate == nil || rate.Model != model {
		return bill
	}
	bill.Rate = rate
	if usage == nil || min(usage.Input, usage.CacheRead, usage.CacheWrite, usage.Output) < 0 {
		return bill
	}
	usd := (float64(usage.Input)*rate.Input + float64(usage.CacheRead)*rate.CacheRead +
		float64(usage.CacheWrite)*rate.CacheWrite + float64(usage.Output)*rate.Output) / 1e6
	if money(usd) {
		bill.USD = &usd
	}
	return bill
}

func repriceCall(bill pricedCall, book priceBook, at time.Time) pricedCall {
	if bill.USD != nil {
		return bill
	}
	if !bill.PricedAt.IsZero() {
		at = bill.PricedAt
	}
	if at.IsZero() {
		return bill
	}
	requested := book.rate(bill.Requested, at)
	switch bill.Identity {
	case "", "unreported", "requested":
		if requested == nil || !requested.AcceptRequested || bill.Model != "" && bill.Model != bill.Requested {
			return bill
		}
		bill.Model, bill.Identity = bill.Requested, "requested"
	case "reported", "different":
		if requested != nil && requested.AcceptRequested && (bill.Identity == "different" || bill.Model != bill.Requested) {
			bill.Identity = "rejected"
			return bill
		}
	default:
		return bill
	}
	priced := priceCall(bill.Model, bill.Usage, book.rate(bill.Model, at))
	bill.Rate, bill.USD = priced.Rate, priced.USD
	return bill
}

// input_tokens includes cached reads and, when reported, cache writes; the
// three classes are split so each takes its own rate.
func codexUsage(usage map[string]json.RawMessage) *tokenUsage {
	var input, cached, output *int64
	if json.Unmarshal(usage["input_tokens"], &input) != nil || json.Unmarshal(usage["cached_input_tokens"], &cached) != nil ||
		json.Unmarshal(usage["output_tokens"], &output) != nil || input == nil || cached == nil || output == nil ||
		*cached < 0 || *input < *cached || *output < 0 {
		return nil
	}
	var written int64
	if raw, ok := usage["cache_write_input_tokens"]; ok {
		var w *int64
		if json.Unmarshal(raw, &w) != nil || w == nil || *w < 0 || *w > *input-*cached {
			return nil
		}
		written = *w
	}
	return &tokenUsage{Input: *input - *cached - written, CacheRead: *cached, CacheWrite: written, Output: *output}
}

func codexBill(path, requested string, usage map[string]json.RawMessage, book priceBook, at time.Time) pricedCall {
	// The startup header reports the session model. JSON logs may instead identify it on the usage event.
	model, identity := "", "rejected"
	different := false
	if file, err := os.Open(path); err == nil {
		defer file.Close()
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 4096), 256*1024)
		header, seen, conflict := false, false, false
		var scanModels func(any)
		scanModels = func(value any) {
			switch value := value.(type) {
			case map[string]any:
				for key, child := range value {
					if name, ok := child.(string); key == "model" && ok && name != "" {
						seen = true
						different = different || name != requested
					}
					scanModels(child)
				}
			case []any:
				for _, child := range value {
					scanModels(child)
				}
			}
		}
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "OpenAI Codex v") {
				header = true
			}
			if header && strings.HasPrefix(line, "--------") && model != "" {
				header = false
			}
			var event struct {
				Type  string                     `json:"type"`
				Model string                     `json:"model"`
				Usage map[string]json.RawMessage `json:"usage"`
			}
			reported := ""
			if header {
				if name, ok := strings.CutPrefix(line, "model: "); ok {
					reported = strings.TrimSpace(name)
				}
			}
			if json.Unmarshal(scanner.Bytes(), &event) == nil && event.Usage != nil &&
				(event.Type == "turn.completed" || event.Type == "turn.failed") && event.Model != "" {
				reported = event.Model
			}
			var value any
			if json.Unmarshal(scanner.Bytes(), &value) == nil {
				scanModels(value)
			}
			if reported != "" {
				seen = true
				different = different || reported != requested
				if model != "" && model != reported {
					model = ""
					conflict = true
					break
				}
				model = reported
			}
		}
		if scanner.Err() != nil {
			model = ""
		} else if !conflict {
			switch {
			case !seen:
				identity = "unreported"
			case model != "" && different:
				identity = "different"
			case model != "":
				identity = "reported"
			}
		}
	}
	return repriceCall(pricedCall{Model: model, Requested: requested, Identity: identity,
		PricedAt: at, Usage: codexUsage(usage)}, book, at)
}

func addBills(bills []pricedCall, basis string) (float64, int) {
	if len(bills) == 0 {
		return 0, 1
	}
	var total float64
	var unknown int
	for _, bill := range bills {
		if bill.USD == nil || bill.Rate == nil || bill.Rate.Basis != basis || math.IsNaN(*bill.USD) {
			unknown++
			continue
		}
		total += *bill.USD
	}
	return total, unknown
}

type meteredAttempt struct {
	ID, Phase, Agent, Job string
	Version               *agentVersion
}

func (a app) beginMetered(phase, agent, job string, v *agentVersion) meteredAttempt {
	id, err := randomHex(16)
	attempt := meteredAttempt{id, phase, agent, job, v}
	if err == nil {
		err = a.meteredLedger("utility_attempt_started", attempt, nil)
	}
	a.reportMeteringError(err)
	return attempt
}

func (a app) endMetered(attempt meteredAttempt, bills []pricedCall) {
	if attempt.ID != "" {
		a.reportMeteringError(a.meteredLedger("utility_attempt_finished", attempt, bills))
	}
}

func (a app) reportMeteringError(err error) {
	if err != nil && a.meteringErrors != nil {
		fmt.Fprintf(a.meteringErrors, "subconscious metering: %v\n", err)
	}
}

func (a app) meteredLedger(event string, attempt meteredAttempt, bills []pricedCall) error {
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	defer lock.Close()
	return a.ledger(map[string]any{"event": event, "attempt_id": attempt.ID, "agent": attempt.Agent,
		"job": attempt.Job, "phase": attempt.Phase, "agent_version": attempt.Version, "priced_calls": bills})
}
