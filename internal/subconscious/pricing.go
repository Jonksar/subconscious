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
	// A request whose prompt is over a threshold is billed whole at these rates.
	LongContext *longContextRate `json:"long_context,omitempty"`
}

// longContextRate is the tier a model bills a request at once its prompt
// (uncached input + cache read + cache write tokens) is over Over.
type longContextRate struct {
	Over         int64    `json:"over_prompt_tokens"`
	Input        float64  `json:"uncached_input_per_million"`
	CacheRead    float64  `json:"cache_read_per_million"`
	CacheWrite   float64  `json:"cache_write_per_million"`
	CacheWrite1h *float64 `json:"cache_write_1h_per_million,omitempty"`
	Output       float64  `json:"output_per_million"`
}

func (long *longContextRate) UnmarshalJSON(data []byte) error {
	type longFields longContextRate
	fields := struct {
		*longFields
		Over       *int64   `json:"over_prompt_tokens"`
		Input      *float64 `json:"uncached_input_per_million"`
		CacheRead  *float64 `json:"cache_read_per_million"`
		CacheWrite *float64 `json:"cache_write_per_million"`
		Output     *float64 `json:"output_per_million"`
	}{longFields: (*longFields)(long)}
	if err := decodeStrict(data, &fields); err != nil {
		return err
	}
	if fields.Over == nil || fields.Input == nil || fields.CacheRead == nil || fields.CacheWrite == nil || fields.Output == nil {
		return fmt.Errorf("long_context needs its threshold and every price category")
	}
	long.Over, long.Input, long.CacheRead, long.CacheWrite, long.Output = *fields.Over, *fields.Input, *fields.CacheRead, *fields.CacheWrite, *fields.Output
	return nil
}

func (long *longContextRate) valid() bool {
	return long == nil || long.Over > 0 && money(long.Input) && long.Input > 0 && money(long.CacheRead) && money(long.CacheWrite) &&
		(long.CacheWrite1h == nil || money(*long.CacheWrite1h)) && money(long.Output) && long.Output > 0
}

// tier is the rate one request is billed at: the long-context tier when its
// prompt is over the threshold, else the base rate. Exactly at it is base.
func (rate priceRate) tier(prompt int64) priceRate {
	long := rate.LongContext
	rate.LongContext = nil
	if long != nil && prompt > long.Over {
		rate.Input, rate.CacheRead, rate.CacheWrite, rate.CacheWrite1h, rate.Output = long.Input, long.CacheRead, long.CacheWrite, long.CacheWrite1h, long.Output
	}
	return rate
}

// usd prices one request's disjoint token counts at the tier its prompt
// selects, and returns that tier. Every token-to-USD conversion goes here.
func (rate priceRate) usd(input, read, write5, write60, output int64) (float64, priceRate, error) {
	tier := rate.tier(input + read + write5 + write60)
	write1h := 0.0
	if write60 > 0 {
		if tier.CacheWrite1h == nil {
			return 0, tier, fmt.Errorf("has one-hour cache writes but no matching rate")
		}
		write1h = *tier.CacheWrite1h
	}
	usd := (float64(input)*tier.Input + float64(read)*tier.CacheRead + float64(write5)*tier.CacheWrite + float64(write60)*write1h + float64(output)*tier.Output) / 1e6
	if !money(usd) {
		return 0, tier, fmt.Errorf("would produce an invalid cost")
	}
	return usd, tier, nil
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
	proofs priceProofs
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
			(rate.CacheWrite1h != nil && !money(*rate.CacheWrite1h)) || !money(rate.Output) || rate.Output == 0 || !rate.LongContext.valid() ||
			seenDates[key] || seenVersions[version] {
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
	if usd, _, err := rate.usd(usage.Input, usage.CacheRead, usage.CacheWrite, 0, usage.Output); err == nil {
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

const legacyLogLimit = 256 * 1024

func billingScanner(r io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 8<<20)
	return scanner
}

func codexBill(path, requested string, usage map[string]json.RawMessage, book priceBook, at time.Time) pricedCall {
	file, err := os.Open(path)
	model, identity := "", "rejected"
	if err == nil {
		defer file.Close()
		model, identity = codexIdentity(file, requested)
	}
	return repriceCall(pricedCall{Model: model, Requested: requested, Identity: identity,
		PricedAt: at, Usage: codexUsage(usage)}, book, at)
}

func codexIdentity(r io.Reader, requested string) (string, string) {
	model, identity := "", "rejected"
	different := false
	scanner := billingScanner(r)
	header, seen, conflict := false, false, false
	large, malformed := false, false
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
		raw := scanner.Bytes()
		large = large || len(raw) >= legacyLogLimit
		line := ""
		if header || bytes.HasPrefix(raw, []byte("OpenAI Codex v")) {
			line = string(raw)
		}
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
		// Beyond the old limit only complete, structured tool output is
		// admissible. Never skip a large line: it may contradict the model.
		parsed := json.Unmarshal(scanner.Bytes(), &event) == nil
		if len(scanner.Bytes()) >= legacyLogLimit && (!parsed || event.Type != "item.completed" || event.Usage != nil) {
			model, conflict = "", true
			break
		}
		if parsed && event.Usage != nil &&
			(event.Type == "turn.completed" || event.Type == "turn.failed") && event.Model != "" {
			reported = event.Model
		}
		var value any
		if json.Unmarshal(scanner.Bytes(), &value) == nil {
			scanModels(value)
		} else if b := bytes.TrimSpace(raw); len(b) > 0 && (b[0] == '{' || b[0] == '[' || len(raw) >= legacyLogLimit) {
			malformed = true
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
	if scanner.Err() != nil || large && malformed {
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
	return model, identity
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
