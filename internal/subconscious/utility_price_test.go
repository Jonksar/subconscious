package subconscious

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestQuoteReplayUsagePricesBothArmsAndCacheDurations(t *testing.T) {
	d := t.TempDir()
	card := filepath.Join(d, "rates.json")
	price := priceBook{Schema: 1, Rates: []priceRate{{Model: "main", Version: "v1", Basis: "api", Effective: "2026-01-01", Input: 4, CacheRead: .2, CacheWrite: 5, CacheWrite1h: usdPtr(8), Output: 20}}}
	if err := writeJSON(card, price); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	ptr := func(v int64) *int64 { return &v }
	at := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	call := replayCall{Model: "main", At: at, Input: ptr(10000), Read: ptr(10000), Write5: ptr(10000), Write60: ptr(10000), Output: ptr(1000)}
	candidate := call
	candidate.Input = ptr(5000)
	file := filepath.Join(d, "usage.json")
	if err := writeJSON(file, replayUsage{1, []replayCall{call}, []replayCall{candidate}}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := quoteReplayUsage(file, &out); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Basis              string
		Control, Candidate replayArmPrice
		Delta              float64 `json:"main_delta_usd"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Basis != "api" || !near(result.Control.MainUSD, .192) || !near(result.Candidate.MainUSD, .172) || !near(result.Delta, .02) || result.Control.Calls[0].Rate.Version != "v1" {
		t.Fatalf("unexpected result: %s", &out)
	}
}

func TestPriceReplayArmRejectsIncompleteEvidence(t *testing.T) {
	ptr := func(v int64) *int64 { return &v }
	now := time.Now()
	at := now.Add(-time.Hour)
	valid := replayCall{Model: "main", At: at, Input: ptr(10), Read: ptr(0), Write5: ptr(0), Write60: ptr(0), Output: ptr(10)}
	book := priceBook{Rates: []priceRate{{Model: "main", Version: "v1", Basis: "api", Effective: "2000-01-01", Input: 4, CacheWrite: 5, Output: 20}}}
	for _, tc := range []struct {
		name   string
		change func(*replayCall)
	}{
		{"unknown model", func(c *replayCall) { c.Model = "main-alias" }},
		{"ambiguous cache duration", func(c *replayCall) { c.Write60 = nil }},
		{"unpriced one-hour write", func(c *replayCall) { c.Write60 = ptr(1) }},
		{"negative tokens", func(c *replayCall) { c.Input = ptr(-1) }},
		{"future usage", func(c *replayCall) { c.At = now.Add(time.Hour) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := valid
			tc.change(&call)
			if _, err := priceReplayArm([]replayCall{call}, book, now); err == nil {
				t.Fatal("expected rejection")
			}
		})
	}
	book.Rates[0].Basis = "quota_estimate"
	if _, err := priceReplayArm([]replayCall{valid}, book, now); err == nil {
		t.Fatal("quota rate accepted")
	}
}

func TestQuoteReplayUsageResolvesDefaultAndExplicitPriceCards(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	card := filepath.Join(home, ".config", "subconscious", "prices.json")
	if err := os.MkdirAll(filepath.Dir(card), 0700); err != nil {
		t.Fatal(err)
	}
	book := priceBook{Schema: 1, Rates: []priceRate{{Model: "main", Version: "default", Effective: "2026-01-01", Basis: "api", Input: 1, Output: 2}}}
	if err := writeJSON(card, book); err != nil {
		t.Fatal(err)
	}
	zero, million := int64(0), int64(1_000_000)
	call := replayCall{Model: "main", At: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), Input: &million, Read: &zero, Write5: &zero, Write60: &zero, Output: &zero}
	manifest := filepath.Join(t.TempDir(), "usage.json")
	if err := writeJSON(manifest, replayUsage{1, []replayCall{call}, []replayCall{call}}); err != nil {
		t.Fatal(err)
	}
	quote := func(wantVersion, wantError string) {
		t.Helper()
		var out bytes.Buffer
		err := quoteReplayUsage(manifest, &out)
		if wantError != "" {
			if err == nil || !strings.Contains(err.Error(), wantError) || out.Len() != 0 {
				t.Fatalf("quote = %s, error = %v, want %q", &out, err, wantError)
			}
			return
		}
		var result struct{ Control replayArmPrice }
		if err != nil || json.Unmarshal(out.Bytes(), &result) != nil || len(result.Control.Calls) != 1 || result.Control.Calls[0].Rate.Version != wantVersion {
			t.Fatalf("quote = %s, error = %v", &out, err)
		}
	}
	if err := os.Unsetenv("SUBCONSCIOUS_PRICE_CARD"); err != nil {
		t.Fatal(err)
	}
	quote("default", "")
	override := filepath.Join(t.TempDir(), "override.json")
	book.Rates[0].Version = "override"
	if err := writeJSON(override, book); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", override)
	quote("override", "")
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	quote("", "no dated API rate")
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "relative.json")
	quote("", "price card path must be absolute")
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", filepath.Join(t.TempDir(), "missing.json"))
	quote("", "missing.json")
	if err := os.Unsetenv("SUBCONSCIOUS_PRICE_CARD"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(card); err != nil {
		t.Fatal(err)
	}
	quote("", "no dated API rate")
	if err := os.Remove(filepath.Dir(card)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Dir(card), []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	quote("", "prices.json")
}
