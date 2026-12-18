package subconscious

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
)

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
