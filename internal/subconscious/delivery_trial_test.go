package subconscious

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeliveryAssignmentValidationCLI(t *testing.T) {
	rng := func(seed byte, id string, parts ...string) float64 {
		h := hmac.New(sha256.New, bytes.Repeat([]byte{seed}, 32))
		h.Write([]byte(strings.Join(append([]string{id}, parts...), "\x00")))
		return float64(binary.BigEndian.Uint64(h.Sum(nil))>>11) / float64(1<<53)
	}
	for _, tc := range []struct {
		name    string
		change  func([]map[string]any)
		invalid int
	}{
		{name: "first opportunity in later period"},
		{name: "just before admission end", change: func(rows []map[string]any) { rows[4]["at"] = 3609 }},
		{name: "at admission end", change: func(rows []map[string]any) { rows[4]["at"] = 3610 }, invalid: 1},
		{name: "after admission end", change: func(rows []map[string]any) { rows[4]["at"] = 3611 }, invalid: 1},
		{name: "just before horizon end", change: func(rows []map[string]any) {
			rows[0]["settings"].(map[string]any)["admission_hours"] = 48
			rows[4]["at"] = 86409
		}},
		{name: "at horizon end", change: func(rows []map[string]any) {
			rows[0]["settings"].(map[string]any)["admission_hours"] = 48
			rows[4]["at"] = 86410
		}, invalid: 1},
		{name: "after horizon end", change: func(rows []map[string]any) {
			rows[0]["settings"].(map[string]any)["admission_hours"] = 48
			rows[4]["at"] = 86411
		}, invalid: 1},
		{name: "origin horizon disagrees with report", change: func(rows []map[string]any) {
			rows[0]["settings"].(map[string]any)["horizon_days"] = 2
		}, invalid: 2},
		{name: "withholding signed with origin seed", change: func(rows []map[string]any) {
			u := rng(0, rows[4]["cluster"].(string), "a", "prompt")
			rows[4]["draw"], rows[4]["arm"] = u, u < .4
		}, invalid: 1},
		{name: "holdout signed with eligibility seed", change: func(rows []map[string]any) {
			rows[1]["draw"] = rng(1, rows[1]["cluster"].(string), "holdout")
		}, invalid: 1},
		{name: "watch signed with eligibility seed", change: func(rows []map[string]any) {
			rows[1]["watch_draws"].(map[string]any)["a/prompt"].(map[string]any)["draw"] = rng(1, rows[1]["cluster"].(string), "watch", "a/prompt")
		}, invalid: 1},
		{name: "skipped rule claims eligibility", change: func(rows []map[string]any) {
			rows[0]["watch"].(map[string]float64)["a/prompt"] = .1
			for _, row := range rows[1:3] {
				row["watch_draws"].(map[string]any)["a/prompt"].(map[string]any)["p"] = .1
			}
		}, invalid: 2},
		{name: "watch vector missing sibling", change: func(rows []map[string]any) {
			delete(rows[1]["watch_draws"].(map[string]any), "b/tool")
		}, invalid: 1},
		{name: "watch vector adds sibling", change: func(rows []map[string]any) {
			rows[1]["watch_draws"].(map[string]any)["c/prompt"] = map[string]any{"p": .5, "draw": .2}
		}, invalid: 1},
		{name: "watch vector changes sibling probability", change: func(rows []map[string]any) {
			rows[1]["watch_draws"].(map[string]any)["b/tool"].(map[string]any)["p"] = .4
		}, invalid: 1},
		{name: "withholding probability differs from eligibility period", change: func(rows []map[string]any) {
			rows[4]["withhold_p"] = .3
			rows[4]["arm"] = rows[4]["draw"].(float64) < .3
		}, invalid: 1},
		{name: "holdout probability differs from origin period", change: func(rows []map[string]any) {
			rows[1]["holdout_p"] = .15
		}, invalid: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []map[string]any{{"event": "period_started", "at": 1, "period": 1, "seed": strings.Repeat("00", 32),
				"settings": map[string]any{"holdout_p": .1, "withhold_p": .7, "admission_hours": 1, "horizon_days": 1},
				"watch":    map[string]float64{"a/prompt": .9, "b/tool": .5}}}
			var rules []map[string]any
			for i, withheld := range []bool{true, false} {
				id := ""
				for j := 0; ; j++ {
					id = fmt.Sprintf("later-%d-%d", i, j)
					watch := rng(0, id, "watch", "a/prompt")
					if rng(0, id, "holdout") >= .2 && rng(1, id, "holdout") >= .2 && watch >= .1 && watch < .9 && (rng(1, id, "a", "prompt") < .4) == withheld {
						break
					}
				}
				watches := map[string]any{}
				for key, p := range rows[0]["watch"].(map[string]float64) {
					watches[key] = map[string]any{"p": p, "draw": rng(0, id, "watch", key)}
				}
				rows = append(rows, map[string]any{"event": "cluster_started", "at": 10, "period": 1, "cluster": id,
					"holdout": false, "holdout_p": .1, "draw": rng(0, id, "holdout"), "watch_draws": watches})
				rules = append(rules, map[string]any{"event": "rule_eligible", "at": 21, "period": 2, "cluster": id,
					"agent": "a", "stimulus": "prompt", "watched": true, "draw": rng(1, id, "a", "prompt"), "withhold_p": .4, "arm": withheld})
			}
			rows = append(rows, map[string]any{"event": "period_started", "at": 20, "period": 2, "seed": strings.Repeat("01", 32),
				"settings": map[string]any{"holdout_p": .2, "withhold_p": .4, "admission_hours": 1, "horizon_days": 1},
				"watch":    map[string]float64{"a/prompt": .1, "b/tool": .9}})
			rows = append(rows, rules...)
			if tc.change != nil {
				tc.change(rows)
			}
			a := reportState(t, nil, 200000)
			checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), rows...)
			if err := writeJSON(filepath.Join(a.state, experimentFile), experiment{Period: 2, Settings: experimentSettings{HoldoutP: .2, WithholdP: .4, AdmissionHours: 1, HorizonDays: 1}}); err != nil {
				t.Fatal(err)
			}
			var out, errOut bytes.Buffer
			if code := a.run([]string{"estimate", "--json"}, nil, &out, &errOut); code != 0 {
				t.Fatalf("estimate exited %d: %s", code, &errOut)
			}
			var rep estimateReport
			if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
				t.Fatal(err)
			}
			d := rep.Continuous.Delivery
			if d == nil || d.Invalid != tc.invalid || d.Pending != 0 || d.Allowed+d.Withheld != 2-tc.invalid {
				t.Fatalf("assignment validation: %+v", d)
			}
			if tc.invalid == 0 {
				if d.Allowed != 1 || d.Withheld != 1 || d.Main == nil || d.Main.Gaps != 2 {
					t.Fatalf("unpriced cross-period assignments lost: %+v", d)
				}
			} else if d.Main != nil || d.Acceptance != nil || len(d.Work) != 0 {
				t.Fatalf("invalid assignment published a contrast: %+v", d)
			}
		})
	}
}

func TestDeliveryIntentToTreat(t *testing.T) {
	var rows []settleRow
	add := func(v map[string]any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		r, ok := parseSettleRow(len(rows), b)
		if !ok {
			t.Fatalf("bad row %s", b)
		}
		rows = append(rows, r)
	}
	add(map[string]any{"event": "period_started", "at": 1, "period": 1, "seed": strings.Repeat("00", 32), "settings": map[string]any{"holdout_p": .1, "withhold_p": .5, "admission_hours": 1, "horizon_days": 1}})
	rng := func(id, key string) float64 {
		h := hmac.New(sha256.New, make([]byte, 32))
		h.Write([]byte(id + "\x00" + key))
		return float64(binary.BigEndian.Uint64(h.Sum(nil))>>11) / float64(1<<53)
	}
	run := func() *deliveryReport {
		return continuousEstimate(rows, &settleIndex{in: settleInput{now: 100000, set: clusterSettings{Horizon: 86400}}}, 0, nil).Delivery
	}
	for i, withheld := range []bool{true, false, false} {
		id := ""
		for j := 0; ; j++ {
			id = fmt.Sprintf("case-%d-%d", i, j)
			if rng(id, "holdout") >= .1 && (rng(id, "a\x00prompt") < .5) == withheld {
				break
			}
		}
		add(map[string]any{"event": "cluster_started", "at": 10, "period": 1, "cluster": id, "holdout": false, "holdout_p": .1, "draw": rng(id, "holdout")})
		for _, agent := range []string{"a", "b"} {
			u := rng(id, agent+"\x00prompt")
			add(map[string]any{"event": "rule_eligible", "at": 11, "period": 1, "cluster": id, "agent": agent, "stimulus": "prompt", "watched": true, "draw": u, "withhold_p": .5, "arm": u < .5})
		}
		if i == 2 {
			break
		}
		// No actual delivery or review is required. Unpriced background must not hide main work.
		usd := 2.
		if withheld {
			usd = 8
		}
		add(map[string]any{"event": "outcome_settled", "cluster": id, "kind": "system_cost", "holdout": false, "window": []int{10, 86410}, "status": "complete", "usd": usd, "work_v1": map[string]any{"lookup": usd}})
		accepted := 1
		if withheld {
			accepted = 0
		}
		add(map[string]any{"event": "outcome_settled", "cluster": id, "kind": "system_acceptance", "holdout": false, "window": []int{10, 86410}, "status": "complete", "tasks": 1, "accepted": accepted, "missing_tasks": 0})
		if i == 1 {
			d := run()
			if d == nil || d.Acceptance == nil || d.Acceptance.Low != 1 || d.Acceptance.High != 1 {
				t.Fatalf("wrong assignment used for acceptance: %+v", d)
			}
			if d == nil || d.Withheld != 1 || d.Allowed != 1 || d.Main.Low != 6 || d.Main.High != 6 || d.Work["lookup"].Low != 6 || d.Work["repair"].High != 0 {
				t.Fatalf("first opportunity: %+v", d)
			}
		}
	}
	d := run()
	if d.Withheld != 1 || d.Allowed != 2 || d.Main.Gaps != 1 || math.Abs(d.Main.Low+94/1.5) > 1e-8 || d.Main.High != 4 {
		t.Fatalf("silent missing bill: %+v", d)
	}
	rows[2].At = 100001
	if d = run(); d.Invalid == 0 || d.Main != nil {
		t.Fatalf("future first draw silently replaced: %+v", d)
	}
	rows[2].At = 99999
	rows[3].At = 99999
	if d = run(); d.Pending != 1 || d.Withheld != 0 || d.Main != nil {
		t.Fatalf("second rule substituted for pending first: %+v", d)
	}
	rows[2].At = 11
	rows[3].At = 11
	rows = append(rows, rows[2])
	if d = run(); d.Invalid == 0 || d.Main != nil {
		t.Fatalf("duplicate first rule: %+v", d)
	}
	rows = rows[:len(rows)-1]
	rows[2].Draw = .99999
	if d = run(); d.Invalid == 0 || d.Main != nil || len(d.Work) > 0 {
		t.Fatalf("forged draw accepted: %+v", d)
	}
	var out strings.Builder
	if err := printEstimate(&out, estimateReport{Continuous: continuousReport{Delivery: d}}); err != nil || !strings.Contains(out.String(), "invalid delivery") {
		t.Fatal("CLI hid assignment failure", err)
	}
}
