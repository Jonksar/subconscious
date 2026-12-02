package subconscious

import (
	"math/rand"
	"reflect"
	"testing"
)

func TestLocalCheckChargesOnceAndRevealsResultAfterPayment(t *testing.T) {
	e := policyEpisode{
		features: policyFeatures{Capacity: "ready"}, incumbent: actionRun,
		budget: 0.30, researchQuote: 0.20, localPrice: 0.03, localResult: localResolved,
		run:  policyOutcome{policyCost{Research: 0.20, Verify: 0.02}, qualityCorrect},
		stop: policyOutcome{policyCost{Verify: 0.01}, qualityCorrect},
	}
	env := newPolicyEnv(e)
	if env.state().local != "" || env.step(actionStop).accepted {
		t.Fatal("local result or stop was available before paying for the check")
	}
	step := env.step(actionCheck)
	if !step.accepted || step.terminal || step.reward != -0.03 || env.state().local != localResolved {
		t.Fatalf("check = %+v, state = %+v", step, env.state())
	}
	if env.step(actionCheck).accepted {
		t.Fatal("check was paid for twice")
	}
	step = env.step(actionStop)
	if !step.terminal || step.reward != -0.01 || env.spent.total() != 0.04 {
		t.Fatalf("stop = %+v, cumulative spend = %+v", step, env.spent)
	}

	e.localResult = localUnknown
	env = newPolicyEnv(e)
	if !env.step(actionCheck).accepted || env.step(actionStop).accepted {
		t.Fatal("an unknown result allowed stop")
	}
	if step = env.step(actionEscalate); !step.terminal || step.reward != -(0.20+0.02) || env.spent.Research != 0.20 || env.spent.Local != 0.03 {
		t.Fatalf("escalation = %+v, spend = %+v", step, env.spent)
	}

	e.budget = 0.20
	if newPolicyEnv(e).step(actionCheck).accepted {
		t.Fatal("check consumed the escalation reserve")
	}
	e.protected = true
	env = newPolicyEnv(e)
	if env.step(actionSkip).accepted || env.step(actionCheck).accepted || !env.step(actionRun).accepted {
		t.Fatal("protected accounting decision did not retain the run override")
	}
}

func TestBanditUsesOnlyVerifiedPairedCostAdvantage(t *testing.T) {
	f := policyFeatures{Capacity: "ready", Scope: "ui"}
	e := policyEpisode{features: f, incumbent: actionRun, budget: 1, researchQuote: 0.25,
		run:  policyOutcome{policyCost{Research: 0.25, Verify: 0.05}, qualityCorrect},
		skip: policyOutcome{policyCost{Rework: 0.1}, qualityCorrect}}
	train := []policyEpisode{e, e, e}
	b := trainBandit(train, 4)
	if d := b.distribution(f, actionRun, 0.2); d[actionSkip] != 0.9 || d[actionRun] != 0.1 {
		t.Fatalf("verified partial costs did not favor skip: %v", d)
	}
	for _, verdict := range []policyQuality{qualityFailed, qualityUnknown} {
		uncertain := e
		uncertain.skip.quality = verdict
		b = trainBandit(append(train, uncertain), 4)
		if d := b.distribution(f, actionRun, 1); d[actionRun] != 1 {
			t.Fatalf("quality veto did not prevent exploration: %v", d)
		}
	}
	f.Version = "new-version"
	if d := trainBandit(train, 0).distribution(f, actionRun, 1); d[actionRun] != 1 {
		t.Fatalf("unseen versions should use incumbent: %v", d)
	}
	f.Capacity = "busy"
	if d := b.distribution(f, actionRun, 0); len(d) != 0 {
		t.Fatalf("blocked action was proposed: %v", d)
	}
}

func TestQLearnsFromChosenTransitions(t *testing.T) {
	f := policyFeatures{Capacity: "ready"}
	e := policyEpisode{features: f, incumbent: actionRun, budget: 1, researchQuote: 0.5,
		localPrice: 0.02, localResult: localResolved,
		run:  policyOutcome{policyCost{Research: 0.5}, qualityCorrect},
		skip: policyOutcome{policyCost{}, qualityFailed},
		stop: policyOutcome{policyCost{Verify: 0.01}, qualityCorrect}}
	train := make([]policyEpisode, 100)
	for i := range train {
		train[i] = e
	}
	q := trainQ(train, 0.4, 0.3, rand.New(rand.NewSource(11)))
	for _, test := range []struct {
		local string
		want  []policyAction
	}{
		{localResolved, []policyAction{actionCheck, actionStop}},
		{localUnknown, []policyAction{actionCheck, actionEscalate}},
	} {
		env := newPolicyEnv(e)
		env.episode.localResult = test.local
		got := []policyAction{q.choose(env.state(), e.incumbent, 0, nil)}
		env.step(got[0])
		got = append(got, q.choose(env.state(), e.incumbent, 0, nil))
		if !reflect.DeepEqual(got, test.want) {
			t.Fatalf("local result %s: %v, want %v", test.local, got, test.want)
		}
	}
}

func TestQCannotLearnFromAnUnchosenArm(t *testing.T) {
	first := policyEpisode{features: policyFeatures{Capacity: "ready"}, incumbent: actionRun,
		budget: 0.1, researchQuote: 0.1, localPrice: 0.01, localResult: localResolved,
		run: policyOutcome{policyCost{Research: 0.1}, qualityCorrect}}
	second := first
	second.localResult = localUnknown
	second.skip = policyOutcome{policyCost{Rework: 300}, qualityFailed}
	second.stop = policyOutcome{policyCost{Verify: 10}, qualityUnknown}
	if newPolicyEnv(first).state() != newPolicyEnv(second).state() {
		t.Fatal("latent result changed precheck features")
	}
	fit := func(e policyEpisode) qTable {
		return trainQ([]policyEpisode{e}, 0.4, 0, rand.New(rand.NewSource(11)))
	}
	if !reflect.DeepEqual(fit(first), fit(second)) {
		t.Fatal("unchosen outcomes changed the Q table")
	}
}

func TestQDoesNotRestoreVetoedIncumbent(t *testing.T) {
	e := policyEpisode{features: policyFeatures{Capacity: "ready"}, incumbent: actionSkip,
		budget: 0.1, researchQuote: 0.1, localPrice: 0.01,
		skip: policyOutcome{quality: qualityUnknown}}
	state := newPolicyEnv(e).state()
	q := trainQ([]policyEpisode{e}, 0.4, 0, rand.New(rand.NewSource(11)))
	if got := q.choose(state, e.incumbent, 0, nil); got != actionRun {
		t.Fatalf("vetoed skip was restored: %q", got)
	}
	q[qKey{state, actionRun}] = qValue{veto: true}
	if got := q.choose(state, e.incumbent, 0, nil); got != actionUnavailable {
		t.Fatalf("no safe action remains, got %q", got)
	}
}
