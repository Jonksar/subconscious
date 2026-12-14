package subconscious

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"testing"
)

func featureLedger(t *testing.T, records ...map[string]any) []settleRow {
	t.Helper()
	var rows []settleRow
	for _, record := range records {
		raw, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		row, ok := parseSettleRow(len(rows), raw)
		if !ok {
			t.Fatalf("unparsable feature ledger row: %s", raw)
		}
		rows = append(rows, row)
	}
	return rows
}

func featureOutcome(cluster, kind, agent string) map[string]any {
	row := map[string]any{"event": "outcome_settled", "cluster": cluster, "kind": kind, "status": statusComplete, "usd": 1,
		"tasks": 1, "accepted": 1, "features": map[string]any{"model": "later-model", "kind": "later-kind", "open_tasks": 999}}
	if agent != "" {
		row["agent"], row["stimulus"], row["arm"] = agent, "prompt", armDelivered
	}
	return row
}

func TestSettledOutcomesUseOnlyClusterStartCovariates(t *testing.T) {
	rows := featureLedger(t,
		map[string]any{"event": "cluster_started", "cluster": "a", "features": map[string]any{"model": "alpha", "kind": "branch", "open_tasks": 0}},
		map[string]any{"event": "cluster_started", "cluster": "b", "features": map[string]any{"model": "zeta", "kind": "context", "open_tasks": 3}},
		map[string]any{"event": "cluster_started", "cluster": "c", "features": map[string]any{"model": nil, "kind": nil, "open_tasks": nil}},
		map[string]any{"event": "rule_eligible", "cluster": "a", "agent": "research", "features": map[string]any{"model": "post-treatment-model", "open_tasks": 999}},
		featureOutcome("a", "system_cost", ""), featureOutcome("a", "system_acceptance", ""), featureOutcome("a", "rule_cost", "research"), featureOutcome("a", "rule_acceptance", "research"),
		featureOutcome("b", "system_cost", ""), featureOutcome("b", "rule_cost", "research"), featureOutcome("c", "system_cost", ""), featureOutcome("legacy", "system_cost", ""),
		map[string]any{"event": "cluster_started", "cluster": "a", "features": map[string]any{"model": "replacement", "kind": "context", "open_tasks": 999}})
	want := map[string][]float64{"a": {0, 0, 0, 0, 0, 0}, "b": {1, 0, 1, 0, math.Log(4), 0},
		"c": {0, 1, 0, 1, 0, 1}, "legacy": {0, 1, 0, 1, 0, 1}}
	outcomes := settledOutcomes(rows)
	for _, row := range outcomes {
		if !reflect.DeepEqual(row.Features, want[row.Cluster]) {
			t.Errorf("cluster %s covariates = %v, want %v", row.Cluster, row.Features, want[row.Cluster])
		}
	}
	d, err := newModelDesign(outcomes)
	if err != nil {
		t.Fatal(err)
	}
	for i, row := range d.rows {
		if !reflect.DeepEqual(row.x, want[outcomes[i].Cluster]) {
			t.Errorf("model input lost cluster covariates: %v", row.x)
		}
	}
	changed := slices.Clone(outcomes)
	changed[0].Features = slices.Clone(changed[0].Features)
	changed[0].Features[4] = math.Log(2)
	if hashOutcomes(outcomes) == hashOutcomes(changed) {
		t.Fatal("input hash omitted baseline covariates")
	}
}

func TestSettledCovariateEncodingIgnoresRowArrivalOrder(t *testing.T) {
	rows := featureLedger(t,
		map[string]any{"event": "cluster_started", "cluster": "a", "features": map[string]any{"model": "zeta", "kind": "context", "open_tasks": 3}},
		map[string]any{"event": "cluster_started", "cluster": "b", "features": map[string]any{"model": "alpha", "kind": "branch", "open_tasks": 0}},
		featureOutcome("a", "system_cost", ""), featureOutcome("b", "system_cost", ""))
	want := map[string][]float64{}
	for _, row := range settledOutcomes(rows) {
		want[row.Cluster] = row.Features
	}
	slices.Reverse(rows)
	for _, row := range settledOutcomes(rows) {
		if !reflect.DeepEqual(row.Features, want[row.Cluster]) {
			t.Errorf("row order changed cluster %s covariates: %v, want %v", row.Cluster, row.Features, want[row.Cluster])
		}
	}
}

func TestSettledCovariatesDistinguishMissingFromZero(t *testing.T) {
	for _, missing := range []any{nil, -1, "bad", false} {
		rows := featureLedger(t,
			map[string]any{"event": "cluster_started", "cluster": "zero", "features": map[string]any{"model": "alpha", "kind": "branch", "open_tasks": 0}},
			map[string]any{"event": "cluster_started", "cluster": "missing", "features": map[string]any{"model": "alpha", "kind": "branch", "open_tasks": missing}},
			featureOutcome("zero", "system_cost", ""), featureOutcome("missing", "system_cost", ""))
		got := settledOutcomes(rows)
		if !reflect.DeepEqual(got[0].Features, []float64{0}) || !reflect.DeepEqual(got[1].Features, []float64{1}) {
			t.Errorf("zero/missing covariates = %v/%v", got[0].Features, got[1].Features)
		}
	}
}

func TestSettledCovariatesRemainOptionalWithoutVariation(t *testing.T) {
	for _, features := range []map[string]any{nil, {"model": "alpha", "kind": "branch", "open_tasks": 3}} {
		rows := featureLedger(t,
			map[string]any{"event": "cluster_started", "cluster": "a", "features": features},
			map[string]any{"event": "cluster_started", "cluster": "b", "features": features},
			featureOutcome("a", "system_cost", ""), featureOutcome("b", "system_cost", ""))
		for _, row := range settledOutcomes(rows) {
			if len(row.Features) != 0 {
				t.Fatalf("constant baseline manufactured regression columns: %v", row.Features)
			}
		}
	}
}

func TestSettledOutcomesWaitForARulesCost(t *testing.T) {
	rows := featureLedger(t,
		map[string]any{"event": "cluster_started", "cluster": "a", "features": map[string]any{"model": "alpha", "kind": "branch", "open_tasks": 0}},
		featureOutcome("a", "system_cost", ""), featureOutcome("a", "rule_acceptance", "research"),
		featureOutcome("a", "rule_cost", "premise"), featureOutcome("a", "rule_acceptance", "premise"))
	outcomes := settledOutcomes(rows)
	if len(outcomes) != 2 {
		t.Fatalf("outcomes = %+v, want the system and the rule with a cost", outcomes)
	}
	for _, o := range outcomes {
		if err := validOutcome(o); err != nil || o.Agent == "research" {
			t.Fatalf("acceptance without a cost reached the model: %+v, %v", o, err)
		}
	}
}
