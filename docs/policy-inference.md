# What the repeated-look comparison measures

The `continuous` report separates the uncapped experimental **score** from confidence sequences for capped cost and cohort acceptance. It includes both the policy comparison and permission to deliver. These diagnostics do not replace the predictive model or its trust checks.

## Zero is a bill, not a missing value

For assignment i let h be its recorded probability of being off. The signed score is (1−h)/h times the main bill when off and minus the combined main and background bill when enabled. Average over all mature assignments, including silent clusters. A dollar of background work still counts when the main bill was zero.

`policy` splits the main bill by arm into an assignment-weighted positive fraction and a weighted mean among positive bills. The weights are (1−h)/h off and 1 enabled. Multiply the two terms by the arm's weight divided by the total number of assignments to recover that arm's main cost contribution. An all-zero arm contributes zero without a conditional positive mean. Subtract the enabled contribution and then `mean_spend_usd`, the linked enabled spend divided by the same assignment count. This is an accounting identity, not an independent fitted model. `net_score_usd` is unavailable unless all the necessary costs are known. Point scores do not bound population effects.

A positive censored bill proves positivity but not final cost. A censored zero proves neither. Zero, positive and missing counts partition main bills by **completeness**, whereas `positive_share_low` and `positive_share_high` bound weighted positivity using any conclusive partial evidence. Unknown main or background costs suppress their corresponding means. A truncated charge remains a floor even if the shorter window was fully billed. Neither retrospective estimates nor later price proofs silently change settled rows.

These diagnostics parse `usd`, `spend_usd` and `known_spend_usd` independently, so a malformed field does not discard another field's valid amount. A valid full background total takes precedence over a known-spend floor. Without a valid full total, a valid `known_spend_usd` remains a floor, not a complete bill. This diagnostic parsing does not change adaptive watch allocation, which retains its legacy bill parser.

## Why a sequence instead of another fixed-look interval?

A dashboard invites repeated looks. For each assignment let X be the signed score after limiting the combined bill to $100 **before weighting**, then dividing by $100. Its support is [−1,(1−h)/h]. The target is the running mean of its conditional expectations m, returned in dollars. Since each potential normalized bill lies in [0,1], m lies in [−(1−h),1−h]. The uncapped effect can be very different; the interval does not cover it.

For fixed signed λ with positive factors on the entire support, (1+λX)/(1+λm) has conditional expectation one. The product is a nonnegative martingale. By Ville's inequality, with error probability at most δ, that product ever reaches 1/δ. On the complementary event, AM-GM implies that the arithmetic mean of (1+λm) is at least the geometric mean of (1+λX) times δ^(1/n). Inverting gives a lower bound for positive λ and an upper bound for negative λ. Unknown bills use the endpoint making each numerator smaller. The resulting bounds enclose the complete-data calculation regardless of why records went missing, provided the floors are valid.

Use λ = ±2^−(j+1) for j=0,…,23, with δ=0.025/((j+1)(j+2)) per sign. The union bound costs at most 5%. Discard negative bets before the first assignment for which the largest possible off score would make the factor nonpositive. This depends on h, never on the realized arm. Intersect with known support; an empty intersection is flagged and returns full support. `anytime_95` is marginal per outcome, not simultaneous across outcomes, rules, restarts or thresholds selected after inspecting results.

The policy comparison exposes `anytime_95` on `continuous.net` and `continuous.acceptance`. Its `continuous.work` comparisons retain their missing-data ranges and fixed-look radii. The [delivery comparison](#permission-to-deliver-holding-research-available) exposes separate `anytime_95` intervals for main-agent cost, activity costs and acceptance.

## Quality has its own outcome

`acceptance` compares enabled minus off, using the accepted fraction of each cluster's starting tasks. This is not a pooled task rate. The same calculation takes a fraction in [0,1] instead of normalized dollars, reverses signs, and divides by mean(1−h) to give a probability difference. `low` and `high` describe missing-task uncertainty in the realized weighted score before sampling and can exceed ±1. The repeated-look interval targets the effect, bounded by ±1. Missing, truncated or malformed cohorts receive the full [0,1] range. A complete cohort with unresolved tasks ranges from accepted/tasks to (accepted+unresolved)/tasks. A cost reduction by itself does not establish equal quality.

## Permission to deliver, holding research available

`continuous.delivery` compares **allowing** the first eligible rule to deliver with withholding it. Take the first recorded opportunity per enabled cluster in ledger order, before seeing whether research starts, produces a usable note, or changes the agent's actions. Count even silent assignments. Later opportunities can depend on that first decision. They proceed under the usual policy but never add another observation for that cluster. A rule can first become eligible in a different period from cluster start. Verify both periods' draws separately, including the original watch vector, probabilities, and admission window. Invalid mature assignments prevent publication.

Wait a full horizon from eligibility so repeated looks cover prefixes in eligibility order. Measure the same fixed **cluster-start** window on both sides, including work before the opportunity. The pre-draw work adds noise but cannot have been caused by this decision. Use the actual system main bill and starting cohort acceptance, not the combined bill. Missing background charges therefore cannot block this comparison. They still matter for net utility. Each measured activity requires a breakdown reconciling to the main bill. An absent breakdown leaves that activity unresolved unless the complete bill is zero.

Apply the capped sequence above using the withholding probability in place of h. Divide the dollar score and its interval by the average probability of allowing delivery. This estimates the permission effect weighted by that probability, not the effect among notes read. Positive amounts mean lower costs when delivery is allowed. Report acceptance with the opposite sign, allowed minus withheld. Each outcome has a separate interval. Under the assumptions below this randomization identifies changes in spending on the **recorded activities**, not unobserved errors, time saved on an individual note, or an additive breakdown of net utility. A harmful suggestion can increase repair bills without being explicitly disputed.

## Sensitivity of the uncapped score

For unpriced residuals, `uncapped.sensitivity` gives the exact linear change to the recorded score, before sampling uncertainty. If every incomplete enabled bill eventually adds x dollars and every incomplete off bill adds y dollars, the resulting score is `recorded − on_weight × x + off_weight × y`. The weights are the number of incomplete enabled bills divided by n and the sum of (1−h)/h over incomplete off bills divided by n, respectively. Equivalently x is the average enabled residual and y the assignment-weighted off residual. No missing amount is assumed to be zero. Sensitivity is not an imputed bill or a confidence interval.

## Assumptions

Interpret these diagnostics as confidence sequences only for one fixed inception and horizon with mature observations forming successive prefixes in assignment order, valid predictable probabilities, complete logging of assignments, and conditionally randomized draws without interference. In particular later assignments must not alter earlier potential outcomes. Overlapping work, retroactive corrections changing the target, or selecting a new start or cap after inspection can invalidate that interpretation. These assumptions are not certified by the arithmetic. Simulation checks coverage and sensitivity under specified designs, not in every deployment. See Howard et al., [Time-uniform, nonparametric, nonasymptotic confidence sequences](https://doi.org/10.1214/20-AOS1991).
