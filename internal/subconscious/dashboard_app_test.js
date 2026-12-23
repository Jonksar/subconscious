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
      append(...children) {
        for (const child of children) {
          child.remove();
          child.parent = this;
          this.children.push(child);
        }
      },
      appendChild(child) { this.append(child); return child; },
      replaceChildren(...children) {
        for (const child of [...this.children]) child.remove();
        this.textContent = "";
        this.append(...children);
      },
      setAttribute(key, value) { this.attributes[key] = value; },
      getAttribute(key) { return this.attributes[key]; },
      removeAttribute(key) { delete this.attributes[key]; },
      addEventListener(key, listener) { this.events[key] = listener; },
      after(...siblings) {
        const parent = this.parent;
        if (!parent) return;
        let previous = this;
        for (const sibling of siblings) {
          sibling.remove();
          sibling.parent = parent;
          parent.children.splice(parent.children.indexOf(previous) + 1, 0, sibling);
          previous = sibling;
        }
      },
      focus() { this.focused = true; },
      remove() {
        if (this.parent) {
          this.parent.children.splice(this.parent.children.indexOf(this), 1);
          this.parent = null;
        }
      },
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
  const stack = [element("document")];
  const voidTags = new Set("area base br col embed hr img input link meta param source track wbr".split(" "));
  for (const [markup, tag, text] of readFileSync(__dirname + "/dashboard_app.html", "utf8").matchAll(/<\/?([a-z][\w:-]*)\b[^>]*>|([^<]+)/gi)) {
    if (!tag) {
      stack.at(-1).textContent += text;
    } else if (markup.startsWith("</")) {
      stack.pop();
    } else {
      const el = element(tag);
      for (const [, name, value = ""] of markup.slice(tag.length + 1, -1).matchAll(/([\w:-]+)(?:="([^"]*)")?/g)) {
        el.setAttribute(name, value);
        if (name === "id" || name === "value") el[name] = value;
        if (name === "class") el.className = value;
        if (name === "hidden") el.hidden = true;
      }
      stack.at(-1).append(el);
      if (!voidTags.has(tag) && !markup.endsWith("/>")) stack.push(el);
    }
  }
  const $ = (id) => elements.find((el) => el.id === id);
  const body = elements.find((el) => el.tag === "body");
  for (const [id, value] of Object.entries({ days: "14", basis: "api", mind: "", project: "" })) $(id).value = value;
  const requests = [], windowEvents = {}, location = { hash: "", search: "", pathname: "/" };
  let poll, retry, elapsed = 0, clockSkew = 0;
  vm.runInNewContext(readFileSync(__dirname + "/dashboard_app.js", "utf8"), {
    document: {
      body, hidden: false, getElementById: $, createElement: element,
      createElementNS: (_, tag) => element(tag), querySelectorAll: () => [], querySelector: () => null,
      addEventListener() {},
    },
    window: { addEventListener: (key, listener) => { windowEvents[key] = listener; }, scrollTo() {} },
    location, history: { replaceState: (_, __, url) => { location.hash = url.slice(url.indexOf("#")); } },
    URLSearchParams, AbortController, Intl, Date, performance: { now: () => elapsed + clockSkew },
    ResizeObserver: class { observe() {} },
    setInterval: (callback) => { poll = callback; },
    setTimeout: (callback, delay) => (retry = { callback, at: elapsed + delay }),
    fetch: (url, options) => new Promise((resolve, reject) => requests.push({ url, options, resolve, reject })),
  });
  const flush = () => new Promise((resolve) => setImmediate(resolve));
  async function advance(ms) {
    elapsed += ms;
    if (retry && elapsed >= retry.at) {
      const callback = retry.callback;
      retry = null;
      callback();
    }
    await flush();
  }
  const payload = (priced, paired = 0) => ({
    spend: { priced_usd: priced ? 1 : null, tokens: { metered_runs: 1, uncached_input: 100, cache_read: 20, output: 10 } },
    utility: { scored: 0, paired, eligible: paired, inventor: {} },
  });
  async function succeed(request, priced, paired = 0, fields = {}) {
    request.resolve({ status: 200, ok: true, json: async () => ({ ...payload(priced, paired), ...fields }), headers: { get: () => "etag" } });
    await flush();
    assert.match($("connection").textContent, /^Records loaded /);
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
    assert.equal($("mind-scope").textContent, "Configured, retired, then ledger only" + (priced ? "" : " · Metered runs only"));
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


  const unmetered = { priced_usd: null, unpriced_runs: 1, tokens: { metered_runs: 0, uncached_input: 0, cache_read: 0, output: 0 } };
  const days = (spend) => ["2026-12-01", "2026-12-02", "2026-12-03"].map((day) => ({ day, runs: 1, used: 0, spend }));
  poll();
  await succeed(requests.at(-1), false, 0, {
    spend: unmetered, used: 1, trend: days(unmetered),
    spend_per_used: [{ name: "research", used: 1, spend: unmetered }, { name: "unused", used: 0, spend: unmetered }],
  });
  assert.equal($("total-spend").textContent, "Unknown");
  assert.equal($("total-spend-detail").textContent, "Runs without usage data");
  assert.equal($("per-used").textContent, "Unknown");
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




  const texts = (row) => row.children.map((cell) => cell.textContent);
  poll();
  await succeed(requests.at(-1), true, 0, { estimate: { cache: "missing", reason: "no estimate yet: run subconscious estimate --refresh" } });
  assert.equal($("estimate-cache").hidden, false);
  assert.match($("estimate-cache").textContent, /no estimate yet/);
  assert.equal($("system-n").textContent, "No saved estimate");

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
  assert.match($("estimate-cache").textContent, /ago/);
  assert.match($("system-reason").textContent, /no model fit/);
  const renderedText = (element) => [element.textContent, ...element.children.map(renderedText)].join(" ");
  assert.match(renderedText($("pricing")), /4 1 \$3.00/);
  assert.match($("pricing-note").textContent, /unlisted/);
  const costs = report({});
  const coverage = costs.acceptance.coverage;
  coverage.spend_total = {count:10, unknown_count:4, priced_usd:9};
  coverage.spend_buckets = [
    {name:"operating",count:4,unknown_count:1,priced_usd:7},
    {name:"learning",count:2,unknown_count:2,priced_usd:0},
    {name:"no cluster: research outside a cluster",count:3,unknown_count:1,priced_usd:2},
    {name:"no cluster: tune",count:1,unknown_count:0,priced_usd:0},
  ];
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"current", report:costs}});
  const costLines = () => $("pricing").children.map((row) => texts(row).filter((_, i) => i !== 1));
  assert.deepEqual(costLines(), [
    ["Main agent", "4", "1", "$3.00"], ["Measured work", "3", "1", "$2.00"], ["Outside measurement", "1", "0", "$1.00"],
    ["Sub-minds", "10", "4", "$9.00"], ["Operating", "4", "1", "$7.00"], ["Learning", "2", "2", "Unknown"],
    ["Unassigned", "4", "1", "$2.00"],
  ]);
  assert.doesNotMatch(renderedText($("pricing")), /\$0\.00/);
  const children = costLines().slice(4);
  for (const index of [1,2,3]) {
    const sum = children.filter((row) => row[index] !== "Unknown").reduce((total,row) => total + Number(row[index].replace("$", "")), 0);
    assert.equal(sum, [null,10,4,9][index]);
  }
  coverage.error = "unreconciled";
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"stale", report:costs}});
  assert.equal($("pricing").children.length, 0);
  assert.match($("pricing-note").textContent, /unreconciled/);
  const sample = report({ checks: [
    { name: "balance", scope: "system", status: "not shown", reason: "not enough" },
    { name: "workspace dependence", scope: "system", status: "fail", reason: "2 workspace(s) carry the evidence, need 5; only the exploration budget runs" },
    { name: "calibration", scope: "system", status: "pass" },
  ] });
  sample.continuous = {limit:100, pending:7, net:{off:9,on:81,gaps:2,clipped:3,low:-4,high:0,radius:12}, work:{lookup:{low:1,high:1,gaps:0}}, attention:{messages:3,priced:2,usd:0.15}, watch:{"test/prompt":0.5}};
  sample.continuous.acceptance = {anytime_95:{low:-0.125,high:0.03},gaps:6};
  sample.continuous.typical = {off:12,on:14,gaps:1,off_free:2,on_free:3,reading:"not shown",change_anytime_95:{low:-0.42,high:0.35},complete_only_anytime_95:{low:-0.4,high:0.3}};
  sample.continuous.delivery = {allowed:20,withheld:10,pending:12,invalid:0,main:{low:1,high:3,gaps:1,anytime_95:{low:-7,high:11}},work:{lookup:{low:-2,high:1,gaps:1,anytime_95:{low:-12,high:15}}}};
  sample.continuous.delivery.acceptance = {anytime_95:{low:-.2,high:.4}};
  sample.continuous.policy = {off:{zero:4,positive:5,missing:0},on:{zero:20,positive:60,missing:1},unknown_spend:2};
  sample.system.n = known(2.5, "trusted");
  sample.system.gross = known(4, "trusted");
  sample.system.mean_spend = known(1.5, "trusted");
  sample.system.status = "trusted";
  sample.rules = [{rule:"test", status:"trusted", u:known(1,"trusted"), g:known(3,"trusted"), c:known(2,"trusted"), learning_cost:known(49)}];
  sample.acceptance.coverage.spend_total = {count:5, unknown_count:5, priced_usd:0};
  sample.acceptance.coverage.spend_buckets = [{name:"operating",count:5,unknown_count:5,priced_usd:0}];
  poll();
  await succeed(requests.at(-1), true, 0, { estimate: {cache:"stale",reason:"inputs changed",report:sample},
    progress:{started:12,closed:2,collisions:2,total:9,complete:0,no_start:4,no_acceptance:3,censored:2,other:0,first_end:"2026-12-16T10:00:00Z"} });
  assert.match($("estimate-cache").textContent, /inputs changed/);
  assert.equal($("system-n").textContent, "Estimate out of date");
  assert.doesNotMatch($("trial-net").textContent, /\$/);
  assert.equal($("trial-quality").textContent, "");
  assert.equal($("trial-typical").textContent, "");
  assert.equal($("trial-bills").textContent, "");
  assert.equal($("trial-delivery").textContent, "");
  assert.doesNotMatch(renderedText($("utility-math")), /\$/);
  assert.equal($("rules").hidden, true);
  assert.match(renderedText($("failures")), /need 5/);
  assert.doesNotMatch(renderedText($("failures")), /balance|calibration/);
  assert.match($("pending-checks").textContent, /evidence/);
  assert.match($("clusters").textContent, /12 started.*2 closed.*all.*overlap/);
  assert.match($("horizon").textContent, /2026/);
  assert.match($("outcome-total").textContent, /9/);
  assert.deepEqual($("outcomes").children.map(texts), [["Complete","0"],["Task start unknown","4"],["Acceptance unreported","3"],["Observation cut short","2"]]);
  assert.match(renderedText($("pricing")), /Unknown/);
  assert.doesNotMatch(renderedText($("pricing")), /\$0\.00/);
  const scopedPassFromTrustSingleOwnerF481f77 = {
    name: "workspace dependence", scope: "system", status: "pass",
    reason: "scoped to this deployment: 1 workspace(s), the largest with 100% of clusters; the estimate is the effect here, not in other workspaces",
    evidence: { workspaces: 1, "largest workspace share": 1, "scoped to this deployment": 1 },
  };
  sample.checks = [scopedPassFromTrustSingleOwnerF481f77];
  sample.acceptance.coverage.step_total = {count:1,unknown_count:0,priced_usd:0};
  poll();
  await succeed(requests.at(-1), true, 0, { estimate: {cache:"current",report:sample} });
  assert.equal($("system-n").textContent, "+$2.50 (+$1.50 to +$3.50)");
  assert.match(renderedText($("utility-math")), /\+\$4.00.*−\$1.50/);
  assert.match($("trial-net").textContent, /-\$4.00 to \$0.00.*-\$16.00 to \+\$12.00/);
  assert.match($("trial-net").textContent, /With sampling uncertainty \(95% single-look interval\): -\$16\.00 to \+\$12\.00\. Not a verified saving\.$/);
  assert.match($("trial-coverage").textContent, /^9 off and 81 enabled.*The single-look calculation assumes independent clusters and fixed probabilities\. Lower spending/);
  assert.doesNotMatch($("trial-net").textContent, /repeated looks|bounds conflict/);
  assert.doesNotMatch($("trial-coverage").textContent, /Repeated looks/);
  assert.match($("trial-work").textContent, /Lookups: \+\$1.00/);
  assert.match($("trial-delivery").textContent, /20 allowed.*10 withheld.*-\$7.00 to \+\$11.00/);
  assert.match($("delivery-work").textContent, /Lookups: -\$12.00 to \+\$15.00/);
  assert.match($("trial-delivery").textContent, /allowed minus withheld: -20 to \+40/);
  assert.match($("trial-watch").textContent, /test\/prompt: 50%/);
  poll();
  const busy = requests.at(-1);
  assert.match($("trial-quality").textContent, /-12.5 to \+3.*percentage points.*6 incomplete/);
  assert.match($("trial-typical").textContent, /^Typical session cost, enabled against off: -42% to \+35%, not shown .*12 off, 14 enabled, 1 incomplete; no main-agent cost: 2 off, 3 enabled/);
  assert.match($("trial-bills").textContent, /4 zero.*5 positive.*20 zero.*60 positive.*2 incomplete background/);
  sample.continuous.net.anytime_95 = {low:-10,high:9};
  await advance(300);
  busy.resolve({status:202,ok:true,headers:{get: () => "5"}});
  await flush();
  assert.match($("connection").textContent, /Records changing/);
  assert.doesNotMatch($("system-n").textContent, /2\.50/);
  for (const id of ["trial-uncapped", "trial-quality", "trial-coverage", "trial-bills", "trial-work", "trial-watch"]) assert.equal($(id).textContent, "", id);
  poll();
  assert.equal(requests.at(-1), busy);
  await advance(4700);
  poll();
  assert.equal(requests.at(-1), busy);
  await advance(299);
  assert.equal(requests.at(-1), busy);
  clockSkew = -1;
  await advance(1);
  assert.notEqual(requests.at(-1), busy);
  clockSkew = 0;
  const retryRequest = requests.at(-1), requestCount = requests.length;
  poll();
  assert.equal(requests.length, requestCount);
  await advance(200);
  retryRequest.resolve({status:202,ok:true,headers:{get: () => "7"}});
  await flush();
  await advance(6999);
  poll();
  assert.equal(requests.at(-1), retryRequest);
  await advance(1);
  assert.equal(requests.length, requestCount + 1);
  assert.equal(requests.at(-1).options.headers["If-None-Match"], undefined);
  await succeed(requests.at(-1), true, 0, { estimate: {cache:"current",report:sample} });
  assert.match($("trial-net").textContent, /With sampling uncertainty \(95% interval for repeated looks\): -\$10\.00 to \+\$9\.00\. Not a verified saving\.$/);
  assert.match($("trial-coverage").textContent, /Repeated looks assume a fixed start and horizon.*Each interval covers one outcome, not all outcomes together\./);
  assert.doesNotMatch($("trial-net").textContent, /single-look|bounds conflict/);
  assert.doesNotMatch($("trial-coverage").textContent, /single-look/);
  poll();
  requests.at(-1).resolve({status:202,ok:true,headers:{get: () => "5"}});
  await flush();
  const selectionRequestCount = requests.length;
  for (const [id, value] of Object.entries({days:"7",mind:"research",project:"example",basis:"api"})) {
    $(id).value = value;
    $(id).events.change();
    assert.equal(requests.length, selectionRequestCount);
    assert.match($("connection").textContent, /Showing previous selection/);
    assert.equal(body.classList.contains("refreshing"), true);
  }
  location.hash = "#days=30&mind=latest&project=recent&basis=quota_estimate";
  windowEvents.hashchange();
  assert.equal(requests.length, selectionRequestCount);
  assert.equal(body.classList.contains("refreshing"), true);
  await advance(4999);
  poll();
  assert.equal(requests.length, selectionRequestCount);
  await advance(1);
  assert.equal(requests.length, selectionRequestCount + 1);
  const query = new URL(requests.at(-1).url, "http://localhost").searchParams;
  assert.deepEqual(Object.fromEntries(query), {days:"30",mind:"latest",project:"recent",basis:"quota_estimate"});
  assert.equal(requests.at(-1).options.headers["If-None-Match"], undefined);
  assert.equal(body.classList.contains("refreshing"), true);
  requests.at(-1).resolve({status:202,ok:true,headers:{get: () => "5"}});
  await flush();
  assert.equal(body.classList.contains("refreshing"), true);
  await advance(5000);
  assert.equal(requests.length, selectionRequestCount + 2);
  assert.equal(body.classList.contains("refreshing"), true);
  await succeed(requests.at(-1), true, 0, { estimate: {cache:"current",report:sample} });
  assert.equal(body.classList.contains("refreshing"), false);
  await advance(5000);
  assert.equal(requests.length, selectionRequestCount + 2);
  assert.match($("system-n").textContent, /2\.50/);
  assert.match(renderedText($("utility-components")), /\$0.15.*2 of 3/);
  assert.match(renderedText($("utility-components")), /Not assessed/);
  assert.match(renderedText($("utility-components")), /5 unpriced/);
  assert.deepEqual($("utility-components").children.map((r) => texts(r)[0]), ["+ Avoided research", "+ Avoided rework", "− Additional verification", "− Harm from bad advice", "− Main-agent attention", "− Operating costs", "− Learning costs"]);
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"current",report:sample},
    effects:{delivered:8,characters:42,missing_text:1,used:6,assessed:3,historical:2,signals:{rework:2,verification:1},
      costs:{rework:{calls:2,usd:8.1,benchmarks:1,benchmark_usd:52.59},verification:{calls:1,usd:0}}}});
  const evidence = () => $("utility-components").children.slice(0,4).map((row) => texts(row)[2]);
  assert.deepEqual(evidence(), ["Lookups: +$1.00 per cluster · No priced comparison", "$52.59 repeat benchmark", "$0.00 in quoted calls", "No priced calls"]);
  sample.continuous.net.uncapped = {low:null,high:-6,gaps:3,sensitivity:{off:0,on:3,off_weight:0,on_weight:0.25,recorded:-6}};
  sample.continuous.net.radius = null;
  assert.match($("effect-counts").textContent, /\$8.10.*8 delivered · 42 characters · 1 missing text/);
  assert.equal($("effect-prices").textContent, "Avoided rework: 1 distinct repeat benchmark; 2 cases recorded in total.");
  assert.match($("effect-coverage").textContent, /3 of 6.*2 retrospective, 1 automatic.*0 had no clear effect/);
  assert.match($("effect-counts").textContent, /Avoided rework: 2 signals, 2 distinct priced calls/);
  assert.match($("utility-math").textContent, /−\$2.50 to −\$0.50/);
  assert.doesNotMatch($("effect-coverage").textContent, /could not be read/);
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"current",report:sample},
    effects:{delivered:3,characters:42,missing_text:0,used:3,assessed:3,signals:{rework:3},
      costs:{rework:{calls:2,usd:8.1,benchmarks:2,benchmark_usd:50}}}});
  assert.equal(evidence()[1], "$50.00 total across 2 benchmarks");
  assert.match($("trial-uncapped").textContent, /at most -\$6.00.*3 incomplete/);
  assert.match($("trial-sensitivity").textContent,/3 incomplete enabled bills.*\$0.25/);
  sample.continuous.net.radius = 12;
  sample.continuous.net.uncapped = {low:0,high:0,gaps:0};
  assert.match($("effect-prices").textContent, /2 distinct repeat benchmarks; 3 cases recorded in total/);
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"current",report:sample},
    effects:{delivered:8,characters:42,missing_text:1,used:6,assessed:1,historical:0,signals:{none:1},history_error:true}});
  assert.match($("effect-coverage").textContent, /1 of 6.*Historical assessments could not be read\./);
  assert.equal($("trial-uncapped").textContent, "Uncapped experimental score per cluster: $0.00 before sampling uncertainty. Not a verified saving.");
  assert.doesNotMatch($("effect-prices").textContent, /52.59|8.10/);
  assert.equal(evidence()[0], "Lookups: +$1.00 per cluster · No priced comparison");
  assert.ok(evidence().slice(1).every((s) => !s.includes("$")));
  assert.equal(renderedText($("panel-estimate")).split("+$2.50").length - 1, 1);
  $("tab-activity").events.click();
  assert.equal(renderedText($("panel-activity")).split("+$2.50").length - 1, 0);
  assert.equal(renderedText($("panel-estimate")).split("+$2.50").length - 1, 1);
  $("tab-estimate").events.click();
  assert.match($("scope").textContent, /deployment/, "feat/trust-single-owner@f481f77 workspaceDependence");
  assert.equal($("pending-checks").textContent, "");
  assert.equal($("failures").children.length, 0);
  assert.match(renderedText($("pricing")), /\$0\.00/);
  assert.match(renderedText($("rule-rows")), /test.*\+\$3.00.*\$2.00.*\+\$1.00.*Not trusted/);
  assert.doesNotMatch(renderedText($("rule-rows")), /49.00/);
  sample.rules[0].learning_cost = known(0.75, "trusted");
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"current",report:sample}});
  assert.match($("rule-rows").firstChild.children[4].textContent, /\$0.75/);
  assert.equal($("horizon").textContent, "");
  for (const [uncapped, text] of [
    [{low:2.5,high:2.5,gaps:0}, "Uncapped experimental score per cluster: +$2.50 before sampling uncertainty. Not a verified saving."],
    [{low:-3,high:-3,se:7,gaps:0}, "Uncapped experimental score per cluster: -$3.00 before sampling uncertainty. Not a verified saving."],
    [{low:1,high:null,gaps:2}, "Uncapped experimental score per cluster: at least +$1.00 before sampling uncertainty · 2 incomplete bills."],
    [{low:null,high:null,gaps:4}, "Uncapped experimental score per cluster: unbounded in both directions before sampling uncertainty · 4 incomplete bills."],
  ]) {
    sample.continuous.net.uncapped = uncapped;
    poll();
    await succeed(requests.at(-1), true, 0, {estimate:{cache:"current",report:sample}});
    assert.equal($("trial-uncapped").textContent, text);
  }
  const conflict = "; bounds conflict; showing full range";
  for (const cache of ["current", "checking"]) {
    for (const [netFlag, qualityFlag] of [[false, false], [true, false], [false, true], [true, true], [false, false]]) {
      sample.continuous.net.anytime_95 = {low:-10, high:9, ...(netFlag && {empty_intersection:true})};
      sample.continuous.acceptance.anytime_95 = {low:-0.125, high:0.03, ...(qualityFlag && {empty_intersection:true})};
      poll();
      await succeed(requests.at(-1), true, 0, {estimate:{cache, report:sample}});
      const snapshot = cache === "checking" ? "Saved snapshot · validation pending. " : "";
      const label = `${cache} net=${netFlag} quality=${qualityFlag}`;
      assert.equal($("trial-net").textContent, `${snapshot}Exploratory net per cluster, bills capped at $100.00: -$4.00 to $0.00 allowing for missing costs. With sampling uncertainty (95% interval for repeated looks${netFlag ? conflict : ""}): -$10.00 to +$9.00. Not a verified saving.`, label);
      assert.equal($("trial-quality").textContent, `${snapshot}Task acceptance, enabled minus off: -12.5 to +3 percentage points (separate 95% interval for repeated looks${qualityFlag ? conflict : ""}; 6 incomplete cohorts).`, label);
      for (const id of ["trial-uncapped", "trial-coverage", "trial-bills", "trial-work", "trial-watch"]) assert.doesNotMatch($(id).textContent, /bounds conflict/, label + " " + id);
    }
  }
  for (const [label, evidence] of [
    ["numeric zero", { workspaces: 5, "largest workspace share": 0.2, "scoped to this deployment": 0 }],
    ["absent key", { workspaces: 5, "largest workspace share": 0.2 }],
  ]) {
    sample.checks = [scopedPassFromTrustSingleOwnerF481f77];
    poll();
    await succeed(requests.at(-1), true, 0, { estimate: { cache: "current", report: sample } });
    assert.match($("scope").textContent, /deployment/, label + " starts scoped");
    assert.equal($("failures").children.length, 0);
    sample.checks = [{ ...scopedPassFromTrustSingleOwnerF481f77, reason: "", evidence }];
    poll();
    await succeed(requests.at(-1), true, 0, { estimate: { cache: "current", report: sample } });
    assert.equal($("scope").textContent, "", label + " clears prior scope");
    assert.equal($("failures").children.length, 0, label + " remains a pass");
  }
  sample.system.n = known(3);
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"current",report:sample}});
  assert.equal($("system-n").textContent, "Savings not established");
  assert.equal($("observed").hidden, true);
  sample.system.n = unknown("an arm has fewer than 2 uncensored values");
  sample.checks = [{name:"censored and missing shares",scope:"system",status:"fail",reason:"censored share 66.7% above 20%; acceptance missing share failed below cap"}];
  const progress = {off:{count:1,total:0},on:{count:2,total:10,unpriced:1,background:0.5,main_with_unpriced_background:8}};
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"current",report:sample},progress});
  assert.equal($("system-n").textContent, "Observed costs across 3 clusters");
  assert.deepEqual($("cost-rows").children.map(texts), [["Off", "1", "$0.00"], ["Enabled", "2", "$5.00"]]);
  assert.equal($("cost-gap").textContent, "Background bills are incomplete for 1 of 2 enabled clusters. Only recorded subtotals count; older bills may lack them. Their $8.00 main-agent cost remains included.");
  assert.equal($("observed-spend").textContent, "Enabled clusters averaged at least $5.25 each, a conservative cost floor: all complete enabled main-agent costs ($10.00) plus known background costs ($0.50 included; 1 of 2 background totals complete), divided by all 2 complete enabled clusters.");
  assert.match(renderedText($("failures")), /observations cut short: 66.7% above 20%; too many tasks lack acceptance results/);
  assert.match($("system-reason").textContent, /at least two/);
  Object.assign(progress.on, {unpriced:0, background:0, main_with_unpriced_background:0});
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"current",report:sample},progress});
  assert.equal($("observed-spend").textContent, "Enabled clusters averaged $5.00 each: complete enabled main-agent costs ($10.00) plus fully priced background totals ($0.00 from 2 of 2 clusters), divided by 2 complete enabled clusters.");
  assert.doesNotMatch(renderedText($("observed")), /at least|floor|missing/);
  assert.equal($("cost-gap").textContent, "");
  Object.assign(progress.on, {unpriced:2, background:0, main_with_unpriced_background:10});
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"current",report:sample},progress});
  assert.equal($("observed-spend").textContent, "Enabled clusters averaged at least $5.00 each, a conservative cost floor: all complete enabled main-agent costs ($10.00) plus known background costs (0 of 2 background totals complete), divided by all 2 complete enabled clusters.");
  assert.doesNotMatch($("observed-spend").textContent, /\$0\.00/);
  assert.equal($("cost-gap").textContent, "Background bills are incomplete for 2 of 2 enabled clusters. Only recorded subtotals count; older bills may lack them. Their $10.00 main-agent cost remains included.");
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"current",report:sample},
    progress:{off:{count:1,total:0},on:{count:1,total:2,background:3,unpriced:1,main_with_unpriced_background:2}}});
  assert.match($("observed-spend").textContent, /at least \$5\.00 each/);
  assert.match($("observed-spend").textContent, /known background costs \(\$3\.00 included; 0 of 1 background total complete\)/);
  assert.match($("cost-gap").textContent, /incomplete for 1 of 1 enabled clusters\. Only recorded subtotals count; older bills may lack them\. Their \$2\.00 main-agent cost remains included\./);
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"current",report:sample},progress:{off:{count:1,total:2},on:{count:0,total:0,unpriced:0,background:0}}});
  assert.equal($("system-n").textContent, "Observed costs across 1 cluster");
  assert.equal($("cost-rows").children[1].children[2].textContent, "No complete costs");
  assert.equal($("observed-spend").textContent, "");
  assert.equal($("cost-gap").textContent, "");
  assert.doesNotMatch(renderedText($("observed")), /\$0\.00|averaged/);
  Object.assign(progress.on, {unpriced:1, background:0.5, main_with_unpriced_background:8});
  progress.off.count = 0;
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"checking",report:sample},progress});
  assert.match($("trial-net").textContent, /^Saved snapshot · validation pending\..*-\$4\.00 to \$0\.00/);
  assert.match($("trial-uncapped").textContent, /^Saved snapshot · validation pending\..*unbounded/);
  assert.match($("trial-net").textContent, /repeated looks.*-\$10.00 to \+\$9.00/);
  assert.match($("trial-quality").textContent, /^Saved snapshot · validation pending/);
  const saved = /^Saved snapshot · validation pending\. /;
  assert.match($("trial-coverage").textContent, /^Saved snapshot · validation pending\. 9 off and 81 enabled.*Repeated looks assume/);
  assert.match($("trial-bills").textContent, /^Saved snapshot · validation pending\. Main-agent bills without the cap\. Off: 4 zero/);
  assert.equal($("trial-work").textContent, "Saved snapshot · validation pending. Lookups: +$1.00 (0 incomplete).");
  assert.equal($("trial-watch").textContent, "Saved snapshot · validation pending. Watch shares: test/prompt: 50%");
  assert.equal(texts($("utility-components").children.find((row) => texts(row)[0] === "− Main-agent attention"))[2], "Not separately billed");
  assert.equal($("cost-rows").children[0].children[2].textContent, "No complete costs");
  assert.doesNotMatch(renderedText($("observed")), /\$0.00/);
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"checking",last_match:true,report:sample},progress});
  assert.match($("trial-net").textContent, /^Saved snapshot · last check matched; live changes pending/);
  assert.match(renderedText($("utility-components")), /Saved lookups: \+\$1.00/);
  assert.match(renderedText($("utility-components")), /Saved estimate: \$0.15/);
  assert.doesNotMatch($("utility-math").textContent, /\$/);
  assert.equal($("rules").hidden,true);
  const full = sample.continuous;
  sample.continuous = {...full,delivery:{...full.delivery,invalid:1},net:{...full.net,uncapped:{low:null,high:null,gaps:1,sensitivity:{off:1,on:0,off_weight:.1,on_weight:0}}}};
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"current",report:sample},progress});
  assert.match($("trial-delivery").textContent,/assignment records failed/);
  assert.equal($("delivery-work").textContent, "");
  assert.match($("trial-sensitivity").textContent,/incomplete off bills.*\$0.10/);
  sample.continuous = {...full, net:{...full.net, uncapped:undefined}, acceptance:undefined, policy:undefined, work:{}, watch:{}};
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"checking",report:sample},progress});
  for (const id of ["trial-uncapped", "trial-quality", "trial-bills", "trial-work"]) assert.equal($(id).textContent, "", id);
  assert.match($("trial-net").textContent, saved);
  assert.match($("trial-coverage").textContent, saved);
  assert.equal($("trial-watch").textContent, "Saved snapshot · validation pending. No adaptive draws in this period.");
  sample.continuous = full;
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"current",report:sample},progress});
  assert.match($("trial-net").textContent, /^Exploratory net/);
  assert.equal($("trial-work").textContent, "Lookups: +$1.00 (0 incomplete).");
  assert.equal($("trial-watch").textContent, "Watch shares: test/prompt: 50%");
  for (const id of ["trial-uncapped", "trial-quality", "trial-coverage", "trial-bills"]) assert.doesNotMatch($(id).textContent, /^Saved snapshot/, id);
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"checking",report:sample},progress});
  assert.match($("trial-work").textContent, saved);
  poll();
  await succeed(requests.at(-1), true, 0, {estimate:{cache:"stale",reason:"inputs changed",report:sample},progress});
  assert.equal($("trial-net").textContent, "Waiting for a validated comparison.");
  for (const id of ["trial-uncapped", "trial-quality", "trial-coverage", "trial-bills", "trial-work", "trial-watch"]) assert.equal($(id).textContent, "", id);
  $("tab-activity").events.click();
  assert.equal($("panel-estimate").hidden,true);
  $("tab-activity").events.keydown({ key: "ArrowRight" });
  assert.equal($("panel-activity").hidden,true);
  assert.equal($("panel-notes").hidden,false);
  const request = requests.at(-1);
  assert.equal(request.url, "/notes.json");
  assert.equal(request.options.headers["X-Dashboard-Notes"], "1");
  const notes = [{mind:"finder",project:"alpha",prompt:"original context",stimulus:"word",word:"cache",note:"<b>first</b>",delivery:"delivered",verdict:"used",effect:"rework",reason:"changed action",evidence:"step 2",sources:["guide"]},
    {mind:"other",project:"beta",stimulus:"turns",steps:25,note:"second",delivery:"withheld"}];
  request.resolve({ok:true,json:async()=>({notes:[{...notes[0], historical:true}, notes[1]],unreadable:1})});
  await flush();
  const feed = () => renderedText($("note-list"));
  for (const text of ["original context","cache","<b>first</b>","changed action","guide","step 2","25 steps","Withheld","Not reviewed"]) assert.ok(feed().includes(text),text);
  assert.match($("note-count").textContent,/1 unreadable/);
  $("note-effect").value = "rework";
  $("note-effect").events.change();
  assert.match(feed(), /Retrospective assessment.*Review signal: Avoided rework/);
  assert.doesNotMatch($("note-count").textContent, /could not be read/);
  $("note-refresh").events.click();
  requests.at(-1).resolve({ok:true,json:async()=>({notes,history_error:true})});
  await flush();
  assert.match($("note-count").textContent, /Historical assessments could not be read\./);
  assert.doesNotMatch(feed(), /Retrospective assessment/);
  assert.match(feed(), /Review signal: Avoided rework/);
  assert.doesNotMatch(feed(), /second/);
  $("note-effect").value = "";
  $("note-delivered").checked = true;
  $("note-delivered").events.change();
  assert.match(feed(), /first/);
  assert.doesNotMatch(feed(), /second/);
  $("note-delivered").checked = false;
  $("note-search").value="ALPHA";
  $("note-search").events.input();
  assert.doesNotMatch(feed(),/second/);
  $("note-review").value="ignored";
  $("note-review").events.change();
  assert.match($("note-count").textContent,/No matches/);
  $("note-search").value="";
  $("note-review").value="unreviewed";
  $("note-review").events.change();
  assert.match(feed(),/second/);
  assert.doesNotMatch(feed(),/first/);
  $("note-refresh").events.click();
  requests.at(-1).reject(new Error("offline"));
  await flush();
  assert.match($("note-status").textContent,/previous/);
  assert.match(feed(),/second/);
});
