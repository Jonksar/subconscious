package subconscious

import (
	"fmt"
	"path/filepath"
)

// Utility selection: once a sub-mind has enough scored utility decisions, money
// decides whether it persists, not how often its notes were used.
//
// The rule is asymmetric because live background research may be unpriced:
// unknown spend can only lower the net. A known subtotal below zero is therefore
// conclusive for retirement, while keeping a sub-mind needs a complete net above
// zero.

const utilityScoredMin = 10

type utilityCall struct {
	Basis  string
	Scored int
	Net    float64
	Keep   bool
}

func utilityCalls(rows []ledgerRow) map[string]utilityCall {
	since := map[string]int{}
	revived := map[string]bool{}
	agents := indexEvidence(rows).versions
	for _, row := range rows {
		switch row.Event {
		case "revived":
			since[row.Agent], revived[row.Agent] = 0, true
		case "utility_decision":
			if row.Decision != nil {
				since[agents[row.Decision.Version].Agent]++
			}
		}
	}
	calls := map[string]utilityCall{}
	for _, basis := range []string{"api", "quota_estimate"} {
		totals := map[string]*utilityTotals{}
		for _, v := range measureUtilityScope(rows, basis, utilityScope{}).Versions {
			name := v.Version.Agent
			if totals[name] == nil {
				totals[name] = &utilityTotals{}
			}
			t := totals[name]
			t.Paired += v.Paired
			t.Estimated += v.Estimated
			t.KnownNet += v.KnownNet
			t.UnknownCalls += v.UnknownCalls
			t.UnknownQuality += v.UnknownQuality
			t.UnknownEvidence += v.UnknownEvidence
		}
		for name, t := range totals {
			scored := t.Paired + t.Estimated
			_, decided := calls[name]
			// After revival, wait for fresh evidence before judging again.
			if decided || name == "" || scored < utilityScoredMin || (revived[name] && since[name] < utilityScoredMin) {
				continue
			}
			complete := t.UnknownCalls+t.UnknownQuality+t.UnknownEvidence == 0
			switch {
			case t.KnownNet < 0:
				calls[name] = utilityCall{Basis: basis, Scored: scored, Net: t.KnownNet}
			case complete && t.KnownNet > 0:
				calls[name] = utilityCall{Basis: basis, Scored: scored, Net: t.KnownNet, Keep: true}
			}
		}
	}
	return calls
}

// The caller holds the state lock.
func (a app) syncUtilitySelection(rows []ledgerRow) ([]ledgerRow, error) {
	statuses := ledgerMindStatuses(rows)
	for name, call := range utilityCalls(rows) {
		status := statuses[name]
		if status.retired || (call.Keep && status.kept) {
			continue
		}
		event := "retired"
		if call.Keep {
			event = "utility_kept"
		}
		row := map[string]any{"event": event, "agent": name, "selected_by": "utility",
			"price_basis": call.Basis, "scored": call.Scored, "net_usd": call.Net}
		if err := writeJSONAtomic(filepath.Join(a.state, retiredReadyFile), false); err != nil {
			return rows, err
		}
		if err := a.ledger(row); err != nil {
			return rows, err
		}
		net := call.Net
		rows = append(rows, ledgerRow{Event: event, Agent: name, SelectedBy: "utility", Scored: call.Scored, NetUSD: &net})
	}
	return rows, nil
}

func signedUSD(v float64) string {
	if v < 0 {
		return fmt.Sprintf("-$%.4f", -v)
	}
	return fmt.Sprintf("+$%.4f", v)
}
