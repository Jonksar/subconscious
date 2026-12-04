package subconscious

import (
	"fmt"
	"io"
	"time"
)

// A replay usage manifest contains only metering, not prompts or answers. An
// operator still verifies correctness and imports the comparison separately.
type replayUsage struct {
	Schema    int          `json:"schema"`
	Control   []replayCall `json:"control"`
	Candidate []replayCall `json:"candidate"`
}

type replayCall struct {
	Model   string    `json:"billed_model"`
	At      time.Time `json:"at"`
	Input   *int64    `json:"uncached_input"`
	Read    *int64    `json:"cache_read"`
	Write5  *int64    `json:"cache_write_5m"`
	Write60 *int64    `json:"cache_write_1h"`
	Output  *int64    `json:"output"`
}

type replayArmPrice struct {
	MainUSD float64           `json:"main_usd"`
	Calls   []replayCallPrice `json:"calls"`
}

type replayCallPrice struct {
	Usage replayCall `json:"usage"`
	Rate  priceRate  `json:"rate"`
	USD   float64    `json:"usd"`
}

func priceReplayArm(calls []replayCall, book priceBook, now time.Time) (replayArmPrice, error) {
	var arm replayArmPrice
	if len(calls) == 0 || len(calls) > 256 {
		return arm, fmt.Errorf("each arm requires 1–256 measured main-agent calls")
	}
	for i, c := range calls {
		if c.Model == "" || c.At.IsZero() || c.At.After(now) {
			return arm, fmt.Errorf("call %d needs its billed model and observed timestamp", i+1)
		}
		usd, rate, err := priceAPICall(c, book)
		if err != nil {
			return arm, fmt.Errorf("call %d %w", i+1, err)
		}
		if !money(arm.MainUSD + usd) {
			return arm, fmt.Errorf("call %d would produce an invalid cost", i+1)
		}
		arm.MainUSD += usd
		arm.Calls = append(arm.Calls, replayCallPrice{c, rate, usd})
	}
	return arm, nil
}

func quoteReplayUsage(path string, out io.Writer) error {
	var input replayUsage
	if err := readStrictFile(path, &input); err != nil {
		return err
	}
	if input.Schema != 1 {
		return fmt.Errorf("expected replay usage schema 1")
	}
	book, err := readPrices()
	if err != nil {
		return err
	}
	now := time.Now()
	control, err := priceReplayArm(input.Control, book, now)
	if err != nil {
		return fmt.Errorf("control: %w", err)
	}
	candidate, err := priceReplayArm(input.Candidate, book, now)
	if err != nil {
		return fmt.Errorf("candidate: %w", err)
	}
	return printJSON(out, map[string]any{"basis": "api", "control": control, "candidate": candidate, "main_delta_usd": control.MainUSD - candidate.MainUSD}, "  ")
}

// priceAPICall prices one call from disjoint token counts at the dated API
// rate for its exact billed model. Any missing count or rate is an error.
func priceAPICall(c replayCall, book priceBook) (float64, priceRate, error) {
	for _, n := range []*int64{c.Input, c.Read, c.Write5, c.Write60, c.Output} {
		if n == nil || *n < 0 || *n > 1e12 {
			return 0, priceRate{}, fmt.Errorf("needs every disjoint token count, including both cache-write durations")
		}
	}
	rate := book.rate(c.Model, c.At)
	if rate == nil || rate.Basis != "api" {
		return 0, priceRate{}, fmt.Errorf("has no dated API rate for billed model %q", c.Model)
	}
	write60 := 0.0
	if *c.Write60 > 0 {
		if rate.CacheWrite1h == nil {
			return 0, priceRate{}, fmt.Errorf("has one-hour cache writes but no matching rate")
		}
		write60 = *rate.CacheWrite1h
	}
	usd := (float64(*c.Input)*rate.Input + float64(*c.Read)*rate.CacheRead + float64(*c.Write5)*rate.CacheWrite + float64(*c.Write60)*write60 + float64(*c.Output)*rate.Output) / 1e6
	if !money(usd) {
		return 0, priceRate{}, fmt.Errorf("would produce an invalid cost")
	}
	return usd, *rate, nil
}
