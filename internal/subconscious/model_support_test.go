package subconscious

import (
	"strings"
	"testing"
)

// A censored value is only a lower bound. Data with no uncensored value in an
// arm (the first days of an experiment, when only clusters cut short have
// settled) must leave the cost quantities unknown with a reason: no error, and
// no draws that are the prior alone.
func TestModelLeavesCensoredOnlyCostsUnknown(t *testing.T) {
	t.Parallel()
	p := fixedSim(60, 1, testRules(4, 0.5), 0.1)
	p.Missing = [2]float64{0.3, 0.3}
	p.OperatingUSD, p.SpendUSD = 0.02, 0.2
	rows := simulate(p, 7)
	for i := range rows {
		if rows[i].Status == statusComplete {
			rows[i].Status = statusCensored // every observed cost becomes a lower bound
		}
	}
	for seed := uint64(1); seed <= 3; seed++ {
		o := testModelOptions(seed)
		o.SkipAcceptance = true
		fit, err := fitModel(rows, o)
		if err != nil {
			t.Fatalf("seed %d: censored-only data is an error: %v", seed, err)
		}
		for name := range fit.Draws {
			if name == "N/gross" || strings.HasPrefix(name, "G/") {
				t.Errorf("seed %d: %s has draws from censored-only data", seed, name)
			}
		}
		if got := fit.Unknown["N"]; got != thinArmReason {
			t.Errorf("seed %d: N reason = %q, want %q", seed, got, thinArmReason)
		}
		for _, rule := range p.ruleNames() {
			if got := fit.Unknown["G/"+rule]; got != thinArmReason {
				t.Errorf("seed %d: G/%s reason = %q, want %q", seed, rule, got, thinArmReason)
			}
		}
	}
}

// Below minUncensoredUnits units the sampler diverged in about one fit in ten
// on simulated data, so nothing is fitted and the reason says how thin it is.
func TestModelWaitsForEnoughUncensoredUnits(t *testing.T) {
	t.Parallel()
	p := fixedSim(24, 1, testRules(2, 0.9), 0.5)
	p.OperatingUSD, p.SpendUSD = 0.02, 0.2
	rows := simulate(p, 11)
	d, err := newModelDesign(rows)
	if err != nil {
		t.Fatal(err)
	}
	if d.requireUncensored(); d.unsupported[""] != "" {
		reason := d.unsupported[""]
		t.Fatalf("fixture's overall comparison is unsupported (%s): it would not reach the unit rule", reason)
	}
	o := testModelOptions(1)
	o.SkipAcceptance = true
	fit, err := fitModel(rows, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(fit.Draws["N/gross"]) != 0 || fit.Unknown["N"] != thinModelReason {
		t.Errorf("24 units: %d draws, reason %q, want none and %q", len(fit.Draws["N/gross"]), fit.Unknown["N"], thinModelReason)
	}
}

func TestDesignNeedsUncensoredValuesInBothArms(t *testing.T) {
	row := func(unit string, treated, censored bool) obsRow {
		return obsRow{Unit: unit, Child: "c", Parent: "p", Treated: treated, Censored: censored, Value: 1}
	}
	rows := []obsRow{row("a", false, false), row("b", false, false), row("c", true, false), row("d", true, true)}
	d, err := newDesign(rows)
	if err != nil {
		t.Fatal(err)
	}
	if d.requireUncensored(); d.unsupported["c"] != thinArmReason || !d.rows[0].unsupported {
		got := d.unsupported["c"]
		t.Errorf("one uncensored treated value: reason %q, want %q", got, thinArmReason)
	}
	rows = append(rows, row("e", true, false))
	if d, err = newDesign(rows); err != nil {
		t.Fatal(err)
	}
	if got := d.requireUncensored(); d.unsupported["c"] != "" || got != thinModelReason {
		t.Errorf("two uncensored values per arm: unsupported %q, model reason %q", d.unsupported["c"], got)
	}
	// A comparison with no observed value keeps its own reason downstream.
	missing := obsRow{Unit: "f", Child: "m", Parent: "p", Missing: true}
	if d, err = newDesign(append(rows, missing)); err != nil {
		t.Fatal(err)
	}
	if d.requireUncensored(); d.unsupported["m"] != "" {
		t.Errorf("all-missing comparison: unsupported %q", d.unsupported["m"])
	}
}
