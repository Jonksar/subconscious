const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { test } = require("node:test");
const vm = require("node:vm");

test("dashboard refreshes units and keeps failed or overlapping selections explicit", async () => {
  const elements = [];
  function element(tag = "div") {
    const el = {
      tag, children: [], dataset: {}, attributes: {}, events: {}, textContent: "", value: "", hidden: false,
      clientWidth: 600,
      classList: {
        names: new Set(),
        add(name) { this.names.add(name); },
        remove(name) { this.names.delete(name); },
        toggle(name, on = !this.names.has(name)) { on ? this.names.add(name) : this.names.delete(name); },
        contains(name) { return this.names.has(name); },
      },
      append(...children) { this.children.push(...children); },
      appendChild(child) { this.append(child); return child; },
      replaceChildren(...children) { this.children = children; },
      setAttribute(key, value) { this.attributes[key] = value; },
      getAttribute(key) { return this.attributes[key]; },
      removeAttribute(key) { delete this.attributes[key]; },
      addEventListener(key, listener) { this.events[key] = listener; },
      after() {},
      focus() { this.focused = true; },
      remove() { this.removed = true; },
      querySelector(selector) {
        return this.children.find((child) => selector[0] === "." ? child.className === selector.slice(1) : child.tag === selector)
          || this.children.map((child) => child.querySelector(selector)).find(Boolean);
      },
      get firstChild() { return this.children[0]; },
      get options() { return this.children; },
    };
    elements.push(el);
    return el;
  }
  for (const [, id] of readFileSync(__dirname + "/dashboard_app.html", "utf8").matchAll(/id="([^"]+)"/g))
    element().id = id;
  const $ = (id) => elements.find((el) => el.id === id);
  for (const [id, values] of Object.entries({ days: ["14", "7"], basis: ["api", "quota_estimate"], mind: [""], project: [""] })) {
    $(id).value = values[0];
    for (const value of values) {
      const option = element("option");
      option.value = value;
      $(id).append(option);
    }
  }
  const requests = [], windowEvents = {}, location = { hash: "", search: "", pathname: "/" };
  let poll;
  vm.runInNewContext(readFileSync(__dirname + "/dashboard_app.js", "utf8"), {
    document: {
      body: element(), hidden: false, getElementById: $, createElement: element,
      createElementNS: (_, tag) => element(tag), querySelectorAll: () => [], querySelector: () => null,
      addEventListener() {},
    },
    window: { addEventListener: (key, listener) => { windowEvents[key] = listener; }, scrollTo() {} },
    location, history: { replaceState: (_, __, url) => { location.hash = url.slice(url.indexOf("#")); } },
    URLSearchParams, AbortController, Intl, Date,
    ResizeObserver: class { observe() {} },
    setInterval: (callback) => { poll = callback; },
    fetch: (url, options) => new Promise((resolve, reject) => requests.push({ url, options, resolve, reject })),
  });
  const flush = () => new Promise((resolve) => setImmediate(resolve));
  const payload = (priced, paired = 0) => ({
    spend: { priced_usd: priced ? 1 : null, tokens: { metered_runs: 1, uncached_input: 100, cache_read: 20, output: 10 } },
    utility: { scored: 0, paired, eligible: paired, inventor: {} },
  });
  async function succeed(request, priced, paired = 0, fields = {}) {
    request.resolve({ status: 200, ok: true, json: async () => ({ ...payload(priced, paired), ...fields }), headers: { get: () => "etag" } });
    await flush();
    assert.match($("connection").textContent, /^Updated /);
  }
  function checkUnits(priced) {
    for (const [id, dollars, tokens] of [
      ["spend", "Daily priced spend", "Daily tokens spent on research"],
      ["spend_per_used", "Spend per used note by sub-mind", "Tokens per used note by sub-mind"],
      ["cost", "Cost per run by sub-mind", "Tokens per run by sub-mind"],
    ]) {
      const title = priced ? dollars : tokens;
      assert.equal($(id + "-chart-heading").textContent, title);
      assert.equal($(id + "-plot").querySelector("svg").getAttribute("aria-label"), title);
    }
    const perUsed = $("analytics").children.find((el) => el.attributes["aria-labelledby"] === "spend_per_used-chart-heading");
    assert.equal(perUsed.querySelector(".chart-status").textContent.includes("Metered runs only."), !priced);
    assert.equal($("mind-scope").textContent, "Active, retired, then ledger only" + (priced ? "" : " · Metered runs only"));
  }
  await succeed(requests.at(-1), true);
  checkUnits(true);
  const originalHeading = $("spend-chart-heading");
  for (const [index, id] of ["days", "mind", "project", "basis"].entries()) {
    const before = $("total-spend").textContent;
    $(id).value = { days: "7", mind: "research", project: "example", basis: "quota_estimate" }[id];
    $(id).events.change();
    assert.match($("connection").textContent, /Showing previous selection/);
    const request = requests.at(-1);
    assert.equal(new URL(request.url, "http://localhost").searchParams.get(id), $(id).value);
    assert.equal(request.options.headers["If-None-Match"], undefined);
    request.reject(new Error("offline"));
    await flush();
    assert.match($("connection").textContent, /Showing previous selection.*Disconnected/);
    assert.equal($("total-spend").textContent, before);
    poll();
    await succeed(requests.at(-1), index % 2 !== 0, 2);
    checkUnits(index % 2 !== 0);
    assert.equal($("spend-chart-heading"), originalHeading);
    assert.equal($("net-verdict").textContent, "Not measured yet");
    assert.equal($("net").textContent, "—");
  }
  location.hash = "#days=30&mind=other&project=changed&basis=api";
  windowEvents.hashchange();
  const older = requests.at(-1);
  assert.match($("connection").textContent, /Showing previous selection/);
  assert.equal(new URL(older.url, "http://localhost").searchParams.get("project"), "changed");
  $("days").value = "7";
  $("days").events.change();
  const latest = requests.at(-1);
  assert.equal(older.options.signal.aborted, true);
  await succeed(latest, false, 1);
  const status = $("connection").textContent;
  older.resolve({ status: 200, ok: true, json: async () => payload(true), headers: { get: () => "old" } });
  await flush();
  assert.equal($("connection").textContent, status);
  checkUnits(false);
  assert.equal($("net").textContent, "—");

  const unmetered = { priced_usd: null, unpriced_runs: 1, tokens: { metered_runs: 0, uncached_input: 0, cache_read: 0, output: 0 } };
  const days = (spend) => ["2026-12-01", "2026-12-02", "2026-12-03"].map((day) => ({ day, runs: 1, used: 0, spend }));
  poll();
  await succeed(requests.at(-1), false, 0, {
    spend: unmetered, used: 1, trend: days(unmetered),
    spend_per_used: [{ name: "research", used: 1, spend: unmetered }, { name: "unused", used: 0, spend: unmetered }],
  });
  assert.equal($("total-spend").textContent, "—");
  assert.equal($("total-spend-detail").textContent, "Runs without usage data");
  assert.equal($("per-used").textContent, "—");
  const spendRows = () => $("spend-table").querySelector("tbody").children;
  assert.deepEqual(spendRows()[0].children.map((cell) => cell.textContent), ["2026-12-01", "—", "—", "—", "—", "0"]);
  const perUsedRows = $("spend_per_used-table").querySelector("tbody").children;
  assert.equal(perUsedRows[0].children[3].textContent, "—");
  assert.equal(perUsedRows[1].children[3].textContent, "No used notes");
  const perUsedLabels = $("spend_per_used-plot").querySelector("svg").children.map((el) => el.textContent);
  assert.ok(perUsedLabels.includes("No usage data · — spent"));
  assert.ok(perUsedLabels.includes("No used notes · — spent"));

  const priced = payload(true).spend;
  poll();
  await succeed(requests.at(-1), true, 0, { trend: days(priced) });
  const spendSVG = $("spend-plot").querySelector("svg");
  const readout = $("spend-plot").querySelector(".chart-readout");
  spendSVG.children.find((el) => el.dataset.mark).events.pointerenter();
  assert.match(readout.textContent, /\$1/);
  const metered = { ...payload(false).spend, per_used_tokens: 130 };
  $("basis").value = "quota_estimate";
  $("basis").events.change();
  await succeed(requests.at(-1), false, 0, {
    spend: metered, used: 1,
    spend_per_used: [{ name: "research", used: 1, spend: metered }],
    trend: [...days(metered), { day: "2026-12-04", runs: 1, used: 0, spend: unmetered }],
  });
  assert.equal(spendSVG.hidden, false);
  assert.equal(readout.textContent, "Hover or focus a mark for exact values.");
  assert.equal($("total-spend").textContent, "130 tokens");
  assert.equal($("per-used").textContent, "130 tokens");
  assert.equal($("total-spend-detail").textContent, "Metered runs only · 20 cached · 100 fresh input · 10 output");
  assert.equal($("per-used-detail").textContent, "Metered runs only ÷ notes judged used");
  assert.equal($("total-spend-spark-table").querySelector("tbody").firstChild.children[1].textContent, "130 tokens");
  assert.equal($("spend_per_used-table").querySelector("tbody").firstChild.children[3].textContent, "130 tokens");
  assert.ok($("spend_per_used-plot").querySelector("svg").children.some((el) => el.textContent === "130 tokens per used note · 1 used"));
  const perUsedCard = $("analytics").children.find((el) => el.attributes["aria-labelledby"] === "spend_per_used-chart-heading");
  assert.match(perUsedCard.querySelector(".chart-status").textContent, /Metered runs only\./);
  assert.equal(perUsedCard.querySelector(".chart-status").hidden, false);
  assert.equal(spendRows()[0].children[4].textContent, "130");
  assert.equal(spendRows()[3].children[4].textContent, "—");
  assert.equal($("spend-table").querySelector("thead").firstChild.children[4].textContent, "Metered total");
  spendSVG.children.find((el) => el.dataset.mark).events.focus();
  assert.match(readout.textContent, /130 metered total/);
  const costCard = $("analytics").children.find((el) => el.attributes["aria-labelledby"] === "cost-chart-heading");
  assert.match(costCard.querySelector(".chart-status").textContent, /Metered runs only/);

  poll();
  await succeed(requests.at(-1), false, 0, { trend: days({ ...unmetered, tokens: { ...unmetered.tokens, metered_runs: 1 } }) });
  assert.deepEqual(spendRows()[0].children.map((cell) => cell.textContent), ["2026-12-01", "0", "0", "0", "0", "1"]);
  poll();
  await succeed(requests.at(-1), false, 0, { spend: { ...unmetered, unpriced_runs: 0 } });
  assert.equal($("total-spend-detail").textContent, "No runs in this range");
  poll();
  await succeed(requests.at(-1), false, 0, { missing_rate_model: "reported", basis: "api", price_card: "configured.json" });
  assert.equal($("price-warning").textContent, "No recorded API rate for reported. Price card: configured.json.");
  poll();
  await succeed(requests.at(-1), false, 0, { missing_rate_model: "reported", basis: "quota_estimate", price_card: "/home/test/.config/subconscious/prices.json" });
  assert.equal($("price-warning").textContent, "No recorded quota estimate rate for reported. Price card: /home/test/.config/subconscious/prices.json.");
  poll();
  await succeed(requests.at(-1), false, 0, { missing_rate_model: "reported", basis: "api", price_card: "" });
  assert.match($("price-warning").textContent, /SUBCONSCIOUS_PRICE_CARD is empty, so pricing is disabled\. Unset it to use the default card\./);

  poll();
  await succeed(requests.at(-1), true, 0, {
    used_rate: [{ name: "research", color: 0, points: [
      { at: 1, value: 10, used: 1, settled: 10 },
      { at: 2, value: 15, used: 3, settled: 20 },
      { at: 3, value: 30, used: 9, settled: 30 },
    ] }],
  });
  assert.equal($("probation-chart-heading"), undefined);
  assert.equal($("used_rate-chart-heading").textContent, "Cumulative used rate by mind");
  assert.equal($("used_rate-table").querySelector("tbody").children.length, 3);
  const feedbackSVG = $("used_rate-plot").querySelector("svg");
  assert.equal(feedbackSVG.hidden, false);
  assert.equal(feedbackSVG.children.some((el) => /target|needed|persists|probation/i.test(el.textContent)), false);


  const value = {
    latest: {
      generated: "2026-12-03T10:00:00Z",
      utility_usd_per_wake: .01, note_value_usd: { mean: .1, lo: 0, hi: .2 }, note_value_basis: "withheld",
      unknown: ["research cost unknown"],
      rules: [
        { sub_mind: "valued", stimulus: "prompt", utility_usd_per_wake: [0, .01, .02] },
        { sub_mind: "unpriced", stimulus: "prompt", utility_usd_per_wake: null },
      ],
    },
    history: [
      { at: "2026-12-01", utility_usd_per_wake: .01, note_value_basis: "withheld", valued_rules: 1, total_rules: 2, unknown: ["research cost unknown"] },
      { at: "2026-12-02", utility_usd_per_wake: .02, note_value_basis: "withheld", valued_rules: 2, total_rules: 2 },
      { at: "2026-12-03", utility_usd_per_wake: .03, note_value_basis: "withheld" },
    ],
  };
  poll();
  await succeed(requests.at(-1), true, 0, { value });
  assert.match($("value-summary").textContent, /per 1,000 wakes among valued rules/);
  assert.match($("value-summary").textContent, /1 of 2 rules valued, incomplete coverage/);
  assert.match($("value-summary").textContent, /Unknown: research cost unknown/);
  const valueTitles = $("value-trend").children.filter((el) => el.tag === "circle").map((el) => el.querySelector("title").textContent);
  assert.match(valueTitles[0], /among valued rules.*1 of 2 rules valued, incomplete coverage.*Unknown: research cost unknown/);
  assert.match(valueTitles[1], /among valued rules.*2 of 2 rules valued/);
  assert.doesNotMatch(valueTitles[1], /incomplete|Unknown/);
  assert.match(valueTitles[2], /among valued rules.*Rule coverage unavailable/);
  assert.equal($("value-rows").children[1].children[4].textContent, "Unknown");
  assert.equal($("value-rows").children[0].children[8].textContent, "—");
  assert.equal($("value-rows").children[1].children[8].textContent, "research, attention, judging cost");
  // The headline is the latest report's utility per 1,000 wakes, sign in words and color.
  const tones = (id) => ["gain", "loss"].filter((name) => $(id).classList.contains(name));
  assert.equal($("net-verdict").textContent, "▲ Saving money");
  assert.equal($("net").textContent, "+$10.00");
  assert.deepEqual(tones("net"), ["gain"]);
  assert.match($("net-detail").textContent, /^1 of 2 rules valued · Report /);
  assert.doesNotMatch($("net-detail").textContent, /Invalid Date/);
  poll();
  await succeed(requests.at(-1), true, 0, { value: { ...value, latest: { ...value.latest, utility_usd_per_wake: -.005 } } });
  assert.equal($("net-verdict").textContent, "▼ Costing money");
  assert.equal($("net").textContent, "-$5.00");
  assert.deepEqual(tones("net-verdict"), ["loss"]);
  // A note-value basis change starts a new trend: older reports measured a different G.
  poll();
  await succeed(requests.at(-1), true, 0, {
    value: {
      latest: { ...value.latest, note_value_basis: "randomised: withheld minus delivered" },
      history: [
        { at: "2026-11-29", utility_usd_per_wake: 1000, unknown: ["missing basis history"] },
        { at: "2026-11-30", utility_usd_per_wake: -1000, note_value_basis: "", unknown: ["empty basis history"] },
        { at: "2026-12-01", utility_usd_per_wake: .5, note_value_basis: "observational: used notes" },
        { at: "2026-12-02", utility_usd_per_wake: .02, note_value_basis: "randomised: earlier contrast" },
        { at: "2026-12-03", utility_usd_per_wake: .01, note_value_basis: "randomised: withheld minus delivered" },
      ],
    },
  });
  assert.match($("value-summary").textContent, /down from \+\$20\.00 at the first of 2 randomised reports/);
  const comparableValueDots = $("value-trend").children.filter((el) => el.tag === "circle");
  assert.equal(comparableValueDots.length, 2);
  const comparableValueTitles = comparableValueDots.map((el) => el.querySelector("title").textContent);
  assert.match(comparableValueTitles[0], /\+\$20\.00 per 1,000 wakes/);
  assert.match(comparableValueTitles[1], /\+\$10\.00 per 1,000 wakes/);
  assert.doesNotMatch(comparableValueTitles.join("\n"), /missing basis history|empty basis history/);
  poll();
  await succeed(requests.at(-1), true, 0, { value: { ...value, latest: { ...value.latest, unknown: [] } } });
  assert.match($("value-summary").textContent, /1 of 2 rules valued, incomplete coverage/);
  poll();
  await succeed(requests.at(-1), true, 0, { value: { ...value, latest: { ...value.latest, unknown: [], rules: value.latest.rules.slice(0, 1) } } });
  assert.match($("value-summary").textContent, /1 of 1 rules valued/);
  assert.doesNotMatch($("value-summary").textContent, /incomplete coverage|Unknown:/);
  poll();
  await succeed(requests.at(-1), true, 0, { value: { ...value, latest: { ...value.latest, utility_usd_per_wake: null, rules: value.latest.rules.slice(1) } } });
  assert.match($("value-summary").textContent, /Utility is unknown.*0 of 1 rules valued, incomplete coverage.*Unknown: research cost unknown/);

  // The estimate tab renders the cached report only. Unknown is "Unknown" with
  // its reason, never $0; a status chip names its class; blocked-by shows on
  // hover and in a details row.
  const texts = (row) => row.children.map((cell) => cell.textContent);
  poll();
  await succeed(requests.at(-1), true, 0, { estimate: { cache: "missing", reason: "no estimate yet: run subconscious estimate --refresh" } });
  assert.equal($("estimate-cache").hidden, false);
  assert.match($("estimate-cache").textContent, /no estimate yet/);
  assert.equal($("system-n").textContent, "Unknown");
  assert.equal($("system-status").textContent, "unknown");
  assert.equal($("rule-rows").children[0].children[0].textContent, "No estimate yet");
  const unknown = (reason) => ({ mean: null, lo: null, hi: null, status: "unknown", blocked_by: [], reason });
  const known = (mean, status = "unknown", blocked_by = []) => ({ mean, lo: mean - 1, hi: mean + 1, status, blocked_by });
  const report = (fields) => ({
    generated: new Date().toISOString(), window: ["2026-11-23T00:00:00Z", "2026-12-07T00:00:00Z"], inputs: "0123456789abcdef",
    experiment: { period: 2, learning: true, settings: { holdout_p: 0.1, withhold_p: 0.3, horizon_days: 7 } },
    model: { seed: 1 }, waiting: null, rules: [], checks: [],
    system: {
      n: unknown("no model fit"), gross: unknown("no model fit"), holdout_mean: unknown("no complete holdout outcome"),
      non_holdout_mean: unknown("no complete non-holdout outcome"), mean_spend: unknown("no model fit"), h: 0.1,
      clusters: { complete: 0, censored: 0, missing: 0 }, clusters_per_arm: { holdout: 0, "non-holdout": 0 },
      status: "unknown", blocked_by: [],
    },
    acceptance: {
      coverage: {
        files_read: 2, main_files: 1, subagent_files: 1, unreadable_files: [], assistant_lines: 5, steps: 4,
        skipped: { synthetic: 1 }, step_buckets: [{ name: "in a measured cluster window", count: 3, unknown_count: 1, priced_usd: 2 },
          { name: "session with no segment_started", count: 1, unknown_count: 0, priced_usd: 1 }],
        step_total: { name: "total", count: 4, unknown_count: 1, priced_usd: 3 }, spend_buckets: [], spend_total: { name: "total", count: 0 },
      },
      accuracy: { models: [{ model: "unlisted", steps: 2, priced_steps: 0, unknown_share: 1, priced_usd: 0 }],
        price_rows_in_use: [], models_without_row: ["unlisted"] },
      items: [{ name: "B models with a price row", status: "gap", number: 1, detail: "unlisted" },
        { name: "A4 closed clusters settled", status: "not yet measurable", detail: "0 settled" }],
    },
    ...fields,
  });
  poll();
  await succeed(requests.at(-1), true, 0, { estimate: { cache: "current", report: report({
    waiting: { reason: "no settled clusters yet", clusters_started: 2, clusters_closed: 0, first_clusters_can_close: "2026-12-15T10:00:00Z" },
  }) } });
  assert.equal($("estimate-cache").hidden, true);
  assert.equal($("estimate-empty").hidden, false);
  assert.match($("estimate-empty").textContent, /no settled clusters yet\. 2 clusters started, 0 closed\. The first clusters can close from/);
  assert.equal($("system-n").textContent, "Unknown");
  assert.equal($("system-detail").textContent, "Unknown: no model fit");
  assert.equal($("rule-rows").children[0].children[0].textContent, "No rule has become eligible yet");
  assert.deepEqual(texts($("step-buckets").children.at(-1)), ["total", "4", "1", "$3.00"]);
  assert.equal($("step-buckets").children.at(-1).className, "total");
  assert.deepEqual(texts($("model-rows").children[0]), ["unlisted", "2", "0", "100%", "$0.00"]);
  assert.equal($("acceptance-rows").children[0].children[1].children[0].className, "chip gap");
  assert.equal($("acceptance-rows").children[1].children[1].children[0].className, "chip not-yet-measurable");
  assert.match($("price-rows").textContent, /Models without a row: unlisted\./);
  poll();
  await succeed(requests.at(-1), true, 0, { estimate: { cache: "stale", reason: "the ledger changed after this estimate was generated", report: report({
    system: { ...report({}).system, n: known(2.5, "unknown", ["balance (system): not shown"]), status: "unknown", blocked_by: ["balance (system): not shown"],
      clusters: { complete: 40, censored: 2, missing: 1 } },
    rules: [
      { rule: "ma/prompt", g: known(1, "trusted"), c: known(0.5, "trusted"), u: known(0.5, "trusted"), learning_cost: known(0.1, "trusted"),
        utility_per_wake: known(0.25, "trusted"), clusters_per_arm: { delivered: 30, withheld: 31 }, status: "trusted", blocked_by: [] },
      { rule: "mb/turns", g: known(3), c: unknown("an operating cost is unknown"), u: unknown("an operating cost is unknown"),
        learning_cost: unknown("a value is unknown"), utility_per_wake: unknown("an operating cost is unknown"),
        clusters_per_arm: { delivered: 3, withheld: 2 }, status: "unknown", blocked_by: ["placebo (mb/turns): fail"] },
    ],
    checks: [
      { name: "balance", scope: "system", status: "not shown", reason: "12 and 14 outcomes per arm, need 30", evidence: { splits: 0 }, blocks: ["*"] },
      { name: "placebo", scope: "mb/turns", status: "fail", reason: "spend before eligibility differs", evidence: { p: 0.0002 }, blocks: ["G/mb/turns", "U/mb/turns"] },
      { name: "cluster size", scope: "system", status: "pass", evidence: { clusters: 43 }, blocks: ["*"] },
    ],
  }) } });
  assert.equal($("estimate-cache").hidden, false);
  assert.match($("estimate-cache").textContent, /old: the ledger changed/);
  assert.equal($("system-n").textContent, "+$2.50 (+$1.50 to +$3.50)");
  assert.equal($("system-status").className, "chip unknown");
  assert.match($("system-blocked").textContent, /Not trusted\. Blocked by balance \(system\): not shown/);
  assert.equal($("system-clusters").textContent, "40 · 2 · 1");
  const ruleRows = $("rule-rows").children;
  assert.equal(ruleRows.length, 3); // the trusted rule, then the unknown rule and its details row
  assert.equal(ruleRows[0].children[7].children[0].className, "chip trusted");
  assert.equal(ruleRows[0].attributes.title, undefined);
  assert.equal(ruleRows[1].children[2].textContent, "Unknown");
  assert.equal(ruleRows[1].children[2].children[0].textContent, "an operating cost is unknown");
  assert.doesNotMatch(texts(ruleRows[1]).join(" "), /\$0\.00/);
  assert.equal(ruleRows[1].children[7].children[0].className, "chip unknown");
  assert.equal(ruleRows[1].attributes.title, "Blocked by placebo (mb/turns): fail");
  assert.equal(ruleRows[2].className, "details");
  assert.equal(ruleRows[2].children[0].textContent, "Blocked by placebo (mb/turns): fail");
  const checkRows = $("check-rows").children;
  assert.deepEqual(checkRows.map((row) => row.children[2].children[0].className), ["chip not-shown", "chip fail", "chip pass"]);
  assert.equal(checkRows[0].children[4].textContent, "all learning decisions");
  assert.match(checkRows[1].children[3].textContent, /^p 0\.0002$/);
  assert.equal(checkRows[1].children[3].children[0].textContent, "spend before eligibility differs");
  // Tabs: Estimate first, Activity keeps the existing board.
  assert.equal($("panel-estimate").hidden, false);
  assert.equal($("panel-activity").hidden, true);
  $("tab-activity").events.click();
  assert.equal($("panel-activity").hidden, false);
  assert.equal($("panel-estimate").hidden, true);
  assert.equal($("tab-activity").attributes["aria-selected"], "true");
  $("tab-activity").events.keydown({ key: "ArrowRight" });
  assert.equal($("panel-estimate").hidden, false);
});
