(() => {
  "use strict";
  const $ = (id) => document.getElementById(id);
  const integers = new Intl.NumberFormat("en-US");
  const dollars = new Intl.NumberFormat("en-US", {
    style: "currency",
    currency: "USD",
    minimumFractionDigits: 2,
    maximumFractionDigits: 4,
  });
  const number = (value) => integers.format(value || 0);
  const exact = (value) => new Intl.NumberFormat("en-US", { maximumFractionDigits: 12 }).format(value);
  const preciseMoney = (value) => (value == null ? "Unpriced" : "$" + exact(value));
  const round1 = new Intl.NumberFormat("en-US", { maximumFractionDigits: 1 });
  const percent = (value) => (value == null ? "No settled notes" : round1.format(value) + "%");
  // Token counts stand in for cost while no price card prices the runs.
  const compact = new Intl.NumberFormat("en-US", { notation: "compact", maximumFractionDigits: 1 });
  const tokens = (value) => (value == null ? "No usage" : compact.format(value) + " tokens");
  const hasPrice = (spend) => spend.priced_usd != null;
  const hasTokens = (spend) => spend.tokens && spend.tokens.metered_runs > 0;
  const tokenTotal = (spend) => spend.tokens.uncached_input + spend.tokens.cache_read + spend.tokens.output;
  const cost = (spend) => (hasPrice(spend) ? money(spend.priced_usd) : hasTokens(spend) ? tokens(tokenTotal(spend)) : "—");
  // One unit per page: dollars when any run in the selection is priced, tokens otherwise.
  const inDollars = () => hasPrice(data.spend);
  const unitValue = (spend) => (inDollars() ? spend.priced_usd : hasTokens(spend) ? tokenTotal(spend) : null);
  const unitPerUsed = (spend) => (inDollars() ? spend.per_used_usd : spend.per_used_tokens);
  const unitFormat = (value) => (value == null ? "—" : inDollars() ? money(value) : tokens(value));
  const unitAxis = (value) => (inDollars() ? money(value) : compact.format(value));
  const costPerUsed = (spend) =>
    spend.per_used_usd != null ? money(spend.per_used_usd) : spend.per_used_tokens != null ? tokens(spend.per_used_tokens) : "—";
  const money = (value) => (value == null ? "Unpriced" : dollars.format(value));
  const signedMoney = (value) => (value > 0 ? "+" : "") + money(value === 0 ? 0 : value);
  const unpriced = (spend) => (spend.unpriced_runs ? number(spend.unpriced_runs) + " runs unpriced" : "");
  const write = (id, value) => {
    $(id).textContent = value;
  };
  const node = (tag, text, className) => {
    const el = document.createElement(tag);
    if (text != null) el.textContent = text;
    if (className) el.className = className;
    return el;
  };
  const svgNode = (tag, attrs, text) => {
    const el = document.createElementNS("http://www.w3.org/2000/svg", tag);
    for (const [key, value] of Object.entries(attrs)) el.setAttribute(key, value);
    if (text != null) el.textContent = text;
    return el;
  };
  const fields = [
    ["name", "Sub-mind"],
    ["status", "Status"],
    ["prompt", "Prompt"],
    ["word", "Word"],
    ["turns", "Turns"],
    ["declined", "Declined"],
    ["notes", "Notes"],
    ["delivered", "Delivered"],
    ["used", "Used"],
    ["ignored", "Ignored"],
    ["unclear", "Unclear"],
    ["used_rate", "Used rate"],

    ["spend", "Priced spend"],
    ["per_used", "Spend / used"],
  ];
  let data = null,
    sortKey = "spend",
    descending = true,
    etag = "",
    generation = 0,
    renderedGeneration = 0,
    pending = null,
    retryTimer = 0,
    lastUpdate = "";
  const filterIDs = ["days", "mind", "project", "basis"];
  const initial = new URLSearchParams(location.hash.slice(1) || location.search);
  if (["1", "7", "14", "30", "90"].includes(initial.get("days"))) $("days").value = initial.get("days");
  if (initial.get("basis") === "quota_estimate") $("basis").value = "quota_estimate";
  for (const id of ["mind", "project"])
    if (initial.get(id)) {
      const option = node("option", initial.get(id));
      option.value = initial.get(id);
      $(id).append(option);
      $(id).value = option.value;
    }
  for (const [key, label] of fields) {
    const th = node("th");
    th.dataset.key = key;
    th.setAttribute("aria-sort", key === sortKey ? "descending" : "none");
    const button = node("button", label);
    button.type = "button";
    button.addEventListener("click", () => {
      descending = key === sortKey ? !descending : key !== "name" && key !== "status";
      sortKey = key;
      renderMinds();
    });
    th.append(button);
    $("mind-headings").append(th);
  }
  function cells(row, values, classes = []) {
    values.forEach((value, index) => {
      const cell = row.children[index] || row.appendChild(node("td"));
      cell.textContent = value;
      cell.className = classes[index] || "";
    });
  }
  function rows(id, values, key, fill, columns) {
    const body = $(id),
      existing = new Map(Array.from(body.children).map((row) => [row.dataset.key, row]));
    if (!values.length) {
      let row = existing.get(undefined);
      if (!row) {
        row = node("tr");
        const cell = node("td", "No records in this range.", "empty");
        cell.colSpan = columns;
        row.append(cell);
      }
      body.replaceChildren(row);
      return;
    }
    for (const item of values) {
      const idValue = String(key(item));
      const row = existing.get(idValue) || node("tr");
      row.dataset.key = idValue;
      fill(row, item);
      body.append(row);
      existing.delete(idValue);
    }
    for (const row of existing.values()) row.remove();
  }
  function renderMinds() {
    if (!data) return;
    write("mind-scope", "Configured, retired, then ledger only" + (inDollars() ? "" : " · Metered runs only"));
    for (const [key, label] of [
      ["spend", inDollars() ? "Priced spend" : "Tokens"],
      ["per_used", inDollars() ? "Spend / used" : "Tokens / used"],
    ]) {
      const button = document.querySelector('#mind-headings th[data-key="' + key + '"] button');
      if (button) button.textContent = label;
    }
    const value = (mind) =>
      sortKey === "spend" ? unitValue(mind.spend) : sortKey === "per_used" ? unitPerUsed(mind.spend) : mind[sortKey];
    const minds = [...(data.minds || [])].sort((a, b) => {
      if (a.group !== b.group) return a.group - b.group;
      const av = value(a),
        bv = value(b);
      if (av == null || bv == null)
        return av == null && bv == null ? a.name.localeCompare(b.name) : av == null ? 1 : -1;
      const result = typeof av === "number" && typeof bv === "number" ? av - bv : String(av).localeCompare(String(bv));
      return (descending ? -result : result) || a.name.localeCompare(b.name);
    });
    let group = -1;
    rows(
      "mind-rows",
      minds,
      (mind) => mind.name,
      (row, mind) => {
        row.className = group !== -1 && group !== mind.group ? "group-start" : "";
        group = mind.group;
        cells(
          row,
          [
            mind.name,
            mind.status,
            number(mind.prompt),
            number(mind.word),
            number(mind.turns),
            number(mind.declined),
            number(mind.notes),
            number(mind.delivered),
            number(mind.used),
            number(mind.ignored),
            number(mind.unclear),
            mind.used_rate == null ? "—" : mind.used_rate.toFixed(1) + "%",

            unitFormat(unitValue(mind.spend)),
            mind.used ? unitFormat(unitPerUsed(mind.spend)) : "No used notes yet",
          ],
          ["name-cell", "text-cell"],
        );
        if (mind.spend.unpriced_runs) row.children[12].append(node("span", unpriced(mind.spend), "status"));

      },
      fields.length,
    );
    for (const th of $("mind-headings").children)
      th.setAttribute("aria-sort", th.dataset.key === sortKey ? (descending ? "descending" : "ascending") : "none");
  }
  // Only publish numbers that both the report and its validation support.
  const trusted = (q) => q?.status === "trusted" && Number.isFinite(q.mean);
  const interval = (q) => signedMoney(q.mean) + (q.lo == null || q.hi == null ? "" : ` (${signedMoney(q.lo)} to ${signedMoney(q.hi)})`);
  const count = (n) => Number.isInteger(n) ? number(n) : "Unknown";
  const date = (iso) => new Date(iso).toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" });
  function record(...values) {
    const row = node("tr");
    row.append(...values.map((v) => node("td", v)));
    return row;
  }
  function renderAge() {
    const { report, reason, cache } = data?.estimate || {};
    if (!report) return write("estimate-cache", reason || "No saved estimate yet.");
    const when = new Date(report.generated), minutes = Math.floor((Date.now() - when.getTime()) / 60000);
    const age = !(minutes >= 0) ? "age unknown" : minutes < 1 ? "less than a minute ago" : minutes < 60 ? minutes + " min ago" :
      Math.floor(minutes / 60) + " h " + minutes % 60 + " min ago";
    const state = cache === "current" ? "" : " · " + (reason || "Not validated");
    write("estimate-cache", `Estimate saved ${age} (${when.toLocaleString()})${state}. Refreshes when outcomes settle.`);
  }
  function renderProgress(p) {
    const early = p?.collisions === p?.closed ? "all" : count(p?.collisions);
    write("clusters", !p ? "Cluster counts unknown" : `Clusters: ${count(p.started)} started, ${count(p.closed)} closed` +
      (p.collisions ? ` (${early} closed early because work overlapped)` : "") + ".");
    write("horizon", p?.first_end ? "First scheduled end date for an open cluster: " + date(p.first_end) + "." : "");
    write("outcome-total", p ? `${count(p.total)} settled outcome records` : "Outcome count unknown");
    $("outcomes").replaceChildren(...(!p?.total ? [] : [record("Complete", count(p.complete)),
      record("Task start unknown", count(p.no_start)), record("Acceptance unreported", count(p.no_acceptance)),
      record("Observation cut short", count(p.censored)), ...(p.other ? [record("Other or unknown", count(p.other))] : [])]));
  }
  const effects = {
    research: ["+ Avoided research", "A lookup or investigation the agent could skip."],
    rework: ["+ Avoided rework", "Catching a wrong assumption before repeating work, checks or review."],
    verification: ["− Additional verification", "Extra work to check a note’s claims."],
    harm: ["− Harm from bad advice", "Correcting a wrong turn caused by a note."],
  };
  for (const [key, [title]] of Object.entries(effects)) {
    const option = node("option", title.slice(2));
    option.value = key;
    $("note-effect").append(option);
  }
  function pricedSubtotal(item) {
    if (!item || !item.count) return "No records";
    return item.count > item.unknown_count && Number.isFinite(item.priced_usd) ? money(item.priced_usd) : "Unknown";
  }
  const range = ({low, high}) => low === high ? signedMoney(low) : `${signedMoney(low)} to ${signedMoney(high)}`;
  const valid = q => Number.isFinite(q?.low) && Number.isFinite(q.high) && q.low <= q.high;
  const conflict = q => q.empty_intersection ? "; bounds conflict; showing full range" : "";
  const markers = {research:["lookup","Lookups"],rework:["repair","Self-corrections"],verification:["check","Checks"],harm:["advice","Disputed advice"]};
  function uncappedScore(u) {
    if (!u) return "";
    if (valid(u) && u.low === u.high && !u.gaps) {
      return `Uncapped experimental score per cluster: ${signedMoney(u.low)} before sampling uncertainty. Not a verified saving.`;
    }
    const bound = Number.isFinite(u.high) ? `at most ${signedMoney(u.high)}` : Number.isFinite(u.low) ? `at least ${signedMoney(u.low)}` : "unbounded in both directions";
    return `Uncapped experimental score per cluster: ${bound} before sampling uncertainty · ${count(u.gaps)} incomplete bills.`;
  }
  function renderTrial(trial, checking, matched) {
    const net = trial?.net;
    const uncapped = uncappedScore(net?.uncapped);
    const sequence = net?.anytime_95;
    const repeated = valid(sequence);
    const available = valid(net) && (repeated || (Number.isFinite(net.radius) && net.radius >= 0));
    const estimate = repeated ? range(sequence) : available ? range({low:net.low-net.radius,high:net.high+net.radius}) : "";
    const method = repeated ? "95% interval for repeated looks" + conflict(sequence) : "95% single-look interval";
    const prefix = matched ? "Saved snapshot · last check matched; live changes pending. " :
      checking ? "Saved snapshot · validation pending. " : "";
    const detail = (id, text) => write(id, text && prefix + text);
    detail("trial-uncapped", uncapped);
    write("trial-net", available ? `${prefix}Exploratory net per cluster, bills capped at ${money(trial.limit)}: ${range(net)} allowing for missing costs. With sampling uncertainty (${method}): ${estimate}. Not a verified saving.` :
      !trial ? "Waiting for a validated comparison." : trial.invalid ? "Invalid assignments prevent comparison." : "Waiting for mature clusters in both groups.");
    const quality = trial?.acceptance, ci = quality?.anytime_95;
    const points = x => (x > 0 ? "+" : "") + round1.format(100*x);
    detail("trial-quality", valid(ci) ? `Task acceptance, enabled minus off: ${points(ci.low)} to ${points(ci.high)} percentage points (separate 95% interval for repeated looks${conflict(ci)}; ${count(quality.gaps)} incomplete cohorts).` : "");
    const typical = trial?.typical, change = typical?.change_anytime_95;
    const percent = x => (x > 0 ? "+" : "") + Math.round(100*x) + "%";
    detail("trial-typical", valid(change) ? `Typical session cost, enabled against off: ${percent(change.low)} to ${percent(change.high)}, ${typical.reading} (95% interval for repeated looks${conflict(change)}; ${count(typical.off)} off, ${count(typical.on)} enabled, ${count(typical.gaps)} incomplete; no main-agent cost: ${count(typical.off_free)} off, ${count(typical.on_free)} enabled). Distrust it if those shares differ much. Every session counts the same, so this is not a dollar saving.` : "");
    const assumptions = repeated ? "Repeated looks assume a fixed start and horizon, randomized assignments with known probabilities, and no effects across clusters. Each interval covers one outcome, not all outcomes together." : "The single-look calculation assumes independent clusters and fixed probabilities.";
    detail("trial-coverage", available ? `${count(net.off)} off and ${count(net.on)} enabled across completed observation windows; ${count(trial.pending)} still open. ${count(net.gaps)} incomplete bills, ${count(net.clipped)} at the cap. The estimate weights each group by its assignment probability. ${assumptions} Lower spending alone does not establish equal quality.` : "");
    const policy = trial?.policy;
    const bills = a => `${count(a.zero)} zero, ${count(a.positive)} positive, ${count(a.missing)} incomplete`;
    detail("trial-bills", policy?.off && policy.on ? `Main-agent bills without the cap. Off: ${bills(policy.off)}. Enabled: ${bills(policy.on)}. ${count(policy.unknown_spend)} incomplete background totals. Background charges count even when the main bill is zero.` : "");
    const sensitivity = net?.uncapped?.sensitivity;
    const shifts = [];
    if (sensitivity?.on > 0) shifts.push(`$1 more on each of ${count(sensitivity.on)} incomplete enabled bills lowers the uncapped score by ${money(sensitivity.on_weight)} per cluster.`);
    if (sensitivity?.off > 0) shifts.push(`$1 more on each of ${count(sensitivity.off)} incomplete off bills raises it by ${money(sensitivity.off_weight)} per cluster.`);
    detail("trial-sensitivity", shifts.length ? `Missing-charge sensitivity, not a price estimate: ${shifts.join(" ")}` : "");
    const labels = {lookup:"Lookups",repair:"Self-corrections",check:"Checks",advice:"Disputed advice",other:"Other calls"};
    const d = trial?.delivery;
    const hasDelivery = d && !d.invalid && valid(d.main?.anytime_95);
    let summary = "";
    if (d) {
      summary = d.invalid ? "Delivery comparison unavailable: assignment records failed validation." :
        `First eligible rule per cluster: ${count(d.allowed)} allowed to deliver, ${count(d.withheld)} withheld, ${count(d.pending)} pending. ` +
        (hasDelivery ? `Main-agent cost reduction: ${range(d.main.anytime_95)} per eligible cluster (95% interval for repeated looks${conflict(d.main.anytime_95)}; ${count(d.main.gaps)} incomplete after capping). Both groups can research. This measures permission to deliver, even when no note arrives. It excludes background spending.` : "Waiting for mature observations in both groups.");
      const quality = d.acceptance?.anytime_95;
      if (hasDelivery && valid(quality)) summary += ` Task acceptance, allowed minus withheld: ${points(quality.low)} to ${points(quality.high)} percentage points (separate 95% interval${conflict(quality)}).`;
    }
    detail("trial-delivery", summary);
    const changes = hasDelivery ? Object.entries(labels).flatMap(([key,label]) => {
      const interval = d.work?.[key]?.anytime_95;
      return valid(interval) ? [`${label}: ${range(interval)}${conflict(interval)}.`] : [];
    }) : [];
    detail("delivery-work", changes.length ? `Delivery comparison, separate 95% intervals for repeated looks, each cost capped at ${money(trial.limit)}. ${changes.join(" ")} Positive means less spending when delivery is allowed. These activities do not identify individual mistakes or savings.` : "");
    detail("trial-work", Object.entries(labels).flatMap(([key,label]) => {
      const q = trial?.work?.[key];
      return valid(q) ? [`${label}: ${range(q)} (${count(q.gaps)} incomplete).`] : [];
    }).join(" "));
    const shares = Object.entries(trial?.watch || {}).map(([key,p]) => `${key}: ${Math.round(100*p)}%`);
    detail("trial-watch", !trial ? "" : shares.length ? `Watch shares: ${shares.join(" · ")}` : "No adaptive draws in this period.");
  }
  function renderUtility(rep, current) {
    const checking = data.estimate?.cache === "checking";
    const trial = current || checking ? rep?.continuous : null;
    const matched = checking && data.estimate.last_match === true;
    renderTrial(trial, checking, matched);
    const system = rep?.system, cov = rep?.acceptance?.coverage, notes = data.effects;
    const days = rep?.experiment?.settings?.horizon_days, arms = system?.clusters_per_arm;
    write("utility-window", arms && days ? `Saved comparison · ${days}-day horizon · ${count(arms.holdout)} off / ${count(arms["non-holdout"])} enabled` : "");
    const gross = system?.gross, spend = system?.mean_spend;
    const saving = current && trusted(gross) ? interval(gross) : "not established";
    let charge = "not established";
    if (current && trusted(spend)) {
      charge = interval({mean: -spend.mean, lo: spend.hi == null ? null : -spend.hi, hi: spend.lo == null ? null : -spend.lo}).replaceAll("-", "−");
    }
    write("utility-math", system ? `Per cluster: main-agent saving ${saving} · background deduction ${charge}` : "");
    const context = [], coverage = [];
    const rows = Object.entries(effects).map(([key, [title, detail]]) => {
      const prices = notes?.costs?.[key];
      const signals = notes?.signals?.[key] ?? 0;
      const calls = prices?.calls ?? 0;
      const benefit = key === "research" || key === "rework";
      const label = title.slice(2);
      let amount = benefit ? "No priced comparison" : "No priced calls";
      if (benefit && prices?.benchmarks > 0) {
        amount = prices.benchmarks === 1 ? `${money(prices.benchmark_usd)} repeat benchmark` :
          `${money(prices.benchmark_usd)} total across ${count(prices.benchmarks)} benchmarks`;
        context.push(`${label}: ${count(prices.benchmarks)} distinct repeat ${prices.benchmarks === 1 ? "benchmark" : "benchmarks"}; ${count(signals)} ${signals === 1 ? "case" : "cases"} recorded in total.`);
      }
      if (calls > 0) {
        if (benefit) coverage.push(`${label}: ${money(prices.usd)} in responses containing the quotes, not savings.`);
        else amount = `${money(prices.usd)} in quoted calls`;
      }
      const bills = `${number(calls)} distinct priced ${calls === 1 ? "call" : "calls"}`;
      coverage.push(`${label}: ${number(signals)} ${signals === 1 ? "signal" : "signals"}, ${bills}.`);
      if (!benefit && calls && calls < signals) context.push(`${label}: ${bills}; ${number(signals)} cases recorded in total.`);
      const [bucket, activity] = markers[key];
      const q = (current || matched) && trial?.work?.[bucket];
      const name = matched ? `Saved ${activity.toLowerCase()}` : activity;
      const review = notes?.assessed ? amount : "Not assessed";
      return record(title, detail, valid(q) ? `${name}: ${range(q)} per cluster · ${review}` : review);
    });
    if (notes?.price_error) context.push("Historical dollar evidence could not be read.");
    write("effect-prices", context.join(" "));

    function costEvidence(name) {
      if (!cov || cov.error) return "No reliable breakdown";
      const item = cov.spend_buckets?.find((b) => b.name === name);
      if (item?.count && item.count === item.unknown_count) return `${count(item.count)} unpriced`;
      return pricedSubtotal(item) + (item?.unknown_count ? ` · ${count(item.unknown_count)} unpriced` : "");
    }
    let attention = "No delivery data";
    if (notes) {
      attention = `${count(notes.delivered)} delivered`;
      if (notes.delivered > notes.missing_text) attention += ` · ${count(notes.characters)} characters`;
      if (notes.missing_text) attention += ` · ${count(notes.missing_text)} missing text`;
    }
    write("effect-counts", `${notes?.assessed ? coverage.join(" ") + " " : ""}Note length: ${attention}.`);
    const first = current || matched ? trial?.attention : null;
    const insertion = first?.priced > 0 ? `${matched ? "Saved estimate: " : ""}${money(first.usd)} estimated · ${count(first.priced)} of ${count(first.messages)} messages` : "Not separately billed";
    rows.push(record("− Main-agent attention", "First insertion in the saved window, already in main-agent spend.", insertion),
      record("− Operating costs", "Watching triggers, researching and combining notes for delivery.", costEvidence("operating")),
      record("− Learning costs", "Linked reviews, withheld research and late binding.", costEvidence("learning")));
    $("utility-components").replaceChildren(...rows);
    if (!notes) return write("effect-coverage", "");
    const { assessed, used, historical, signals } = notes;
    write("effect-coverage", [
      `All recorded deliveries: ${count(assessed)} of ${count(used)} notes judged used were assessed for an effect.`,
      historical ? `${count(historical)} retrospective, ${count(assessed - historical)} automatic.` : "",
      assessed ? `${count(signals?.none ?? 0)} had no clear effect.` : "New reviews classify effects when there is supporting evidence.",
      notes.history_error ? "Historical assessments could not be read." : "",
      data.unreadable_lines ? `${count(data.unreadable_lines)} ledger lines unreadable.` : "",
    ].filter(Boolean).join(" "));
  }
  function renderPricing(rep) {
    const cov = rep?.acceptance?.coverage, accuracy = rep?.acceptance?.accuracy;
    write("pricing-window", rep ? `Saved estimate · ${date(rep.window[0])} to ${date(rep.window[1])}` : "Unknown without a saved estimate");
    const lines = [];
    function add(label, description, item, isTotal = false) {
      const row = record(label, description, count(item.count), count(item.unknown_count), pricedSubtotal(item));
      if (isTotal) row.className = "cost-total";
      lines.push(row);
    }
    function group(label, description, total, buckets, categories) {
      if (!total) return;
      add(label, description, total, true);
      for (const [name, detail, matches] of categories) {
        const parts = (buckets || []).filter((b) => matches(b.name));
        if (!parts.length) continue;
        const sum = (field) => parts.reduce((s, b) => s + b[field], 0);
        add(name, detail, {count: sum("count"), unknown_count: sum("unknown_count"), priced_usd: sum("priced_usd")});
      }
    }
    if (cov && !cov.error) {
      const measured = "in a measured cluster window";
      group("Main agent", "All recorded steps, including tokens used to read notes.", cov.step_total, cov.step_buckets, [
        ["Measured work", "Steps inside an experiment window, including verification and rework.", (name) => name === measured],
        ["Outside measurement", "Steps before recording began or outside the measured windows.", (name) => name !== measured],
      ]);
      group("Sub-minds", "Background calls across all projects, including unassigned work.", cov.spend_total, cov.spend_buckets, [
        ["Operating", "Research and combining notes for delivery within a cluster window.", (name) => name === "operating"],
        ["Learning", "Cluster-linked reviews, withheld research and late binding.", (name) => name === "learning"],
        ["Unassigned", "Other calls, including reviews outside measured work and variant writing.", (name) => name.startsWith("no cluster:")],
      ]);
    }
    $("pricing").replaceChildren(...lines);
    // One step may use more than one model, so these counts are not additive.
    const gaps = accuracy?.models?.filter((m) => m.steps > m.priced_steps).map((m) => m.model || "unknown model");
    write("pricing-note", [cov?.error ? "Coverage unknown: " + cov.error : cov ? "Window totals, not per-cluster savings. Indented rows are included in the totals." : "", accuracy?.price_card_error,
      cov && !cov.error && (cov.spend_total?.unknown_count || cov.step_total?.unknown_count) ? "Unpriced records have unknown cost. Subtotals exclude them." : "",
      gaps?.length ? "Models with unpriced usage: " + gaps.join(", ") + "." : "",
      accuracy?.models_without_row?.length ? "No price listed for " + accuracy.models_without_row.join(", ") + "." : "",
      cov?.unreadable_files?.length || cov?.unparsed_lines ? "Some transcript data could not be read." : ""].filter(Boolean).join(" "));
  }
  function renderSavings(cached, ready) {
    const { off, on } = data.progress || {};
    const complete = off?.count + on?.count;
    const showCosts = !ready && complete > 0;
    $("observed").hidden = !showCosts;
    write("system-label", ready ? "Net savings per cluster: " : "");
    if (ready) return write("system-n", interval(cached.report.system.n));
    if (!showCosts) {
      const fallback = { missing: "No saved estimate", unreadable: "Cannot read saved estimate", stale: "Estimate out of date", checking: "Checking saved estimate" };
      return write("system-n", fallback[cached.cache] || "Savings not established");
    }
    write("system-n", `Observed costs across ${number(complete)} ${complete === 1 ? "cluster" : "clusters"}`);
    const row = (label, group) => record(label, count(group.count), group.count === 0 ? "No complete costs" :
      Number.isFinite(group.total) ? money(group.total / group.count) : "Cost not recorded");
    $("cost-rows").replaceChildren(row("Off", off), row("Enabled", on));
    const priced = on.count > 0 && Number.isFinite(on.background) && Number.isFinite(on.total);
    const covered = on.count - on.unpriced;
    const sum = on.total + on.background;
    const clusters = `${number(on.count)} complete enabled ${on.count === 1 ? "cluster" : "clusters"}`;
    const bg = `${money(on.background)} from ${number(covered)} of ${number(on.count)} clusters`;
    // A $0.00 subtotal with no complete totals is unknown, not zero, so it stays hidden.
    const known = (covered || on.background ? `${money(on.background)} included; ` : "") +
      `${number(covered)} of ${number(on.count)} background ${on.count === 1 ? "total" : "totals"} complete`;
    write("observed-spend", priced ? (on.unpriced ? `Enabled clusters averaged at least ${money(sum / on.count)} each, a conservative cost floor: all complete enabled main-agent costs (${money(on.total)}) plus known background costs (${known}), divided by all ${clusters}.` : `Enabled clusters averaged ${money(sum / on.count)} each: complete enabled main-agent costs (${money(on.total)}) plus fully priced background totals (${bg}), divided by ${clusters}.`) : "");
    const missing = Number.isFinite(on.main_with_unpriced_background) ? ` Their ${money(on.main_with_unpriced_background)} main-agent cost remains included.` : "";
    write("cost-gap", on.unpriced ? `Background bills are incomplete for ${number(on.unpriced)} of ${number(on.count)} enabled clusters. Only recorded subtotals count; older bills may lack them.${missing}` : "");
  }
  function renderEstimate() {
    const cached = data.estimate || {}, rep = cached.report, system = rep?.system, checks = rep?.checks || [];
    const current = cached.cache === "current";
    const ready = current && system?.status === "trusted" && trusted(system.n);
    renderAge();
    renderSavings(cached, ready);
    renderUtility(rep, current);
    const reason = system?.n?.reason;
    write("system-reason", ready ? "Trusted estimate in USD, with a 90% interval." : !rep ? "" :
      reason === "an arm has fewer than 2 uncensored values" ? "The saved estimate needs at least two complete costs in each group before it can compare them. Other checks still apply." :
      reason || rep.waiting?.reason || (current ? "The evidence does not support a trusted estimate." : "The saved result has not been validated against current records."));
    const workspace = checks.find((c) => c.name === "workspace dependence");
    const local = workspace?.evidence?.["scoped to this deployment"] === 1;
    write("scope", local ? "This estimate applies only to this deployment. Repositories that share memory count as one workspace." : "");
    $("failures").replaceChildren(...checks.filter((c) => c.status === "fail").map((c) => {
      const label = c.scope === "system" ? c.name : `${c.name} (${c.scope})`;
      const limit = c === workspace && /^(\d+) workspace\(s\) carry the evidence, need (\d+); only the exploration budget runs$/.exec(c.reason);
      if (limit) return node("p", `The saved check counted ${limit[1]} workspaces but would need ${limit[2]}. Repositories that share memory count as one workspace. Under that rule only the exploration budget runs.`);
      const explanation = (c.reason || "No reason recorded")
        .replace("acceptance missing share failed below cap", "too many tasks lack acceptance results")
        .replace("censored share ", "observations cut short: ");
      return node("p", `Failed check in saved estimate: ${label}. ${explanation}`);
    }));
    write("pending-checks", checks.some((c) => c.status === "not shown") ? "Some checks still lack evidence." : "");
    const rules = (rep?.rules || []).filter((r) => current && r.status === "trusted" && trusted(r.u));
    $("rules").hidden = !rules.length;
    const quantity = (q) => trusted(q) ? interval(q) : "Not trusted";
    $("rule-rows").replaceChildren(...rules.map((r) => record(r.rule, quantity(r.g), quantity(r.c), interval(r.u), quantity(r.learning_cost))));
    renderProgress(data.progress);
    renderPricing(rep);
  }
  // Hold a snapshot while reading. Polling should never reorder the list or
  // close a disclosure while someone is inspecting the evidence.
  let feed;
  const reviewNames = { used: "Used", ignored: "Ignored", unclear: "Unclear" };
  const deliveryNames = { delivered: "Delivered", withheld: "Withheld", merged: "Merged into another note", expired: "Expired" };
  function trigger(n) {
    if (n.stimulus === "word") return n.word ? `Mention of “${n.word}”` : "Word match";
    if (n.stimulus === "turns") return n.steps ? `After ${number(n.steps)} steps` : "Step interval";
    return n.stimulus === "prompt" ? "New request" : "Trigger unknown";
  }
  function noteEntry(n) {
    const article = node("article"), header = node("div", null, "note-header");
    const when = n.at > 0 && n.at < 253402300800 ? new Date(n.at * 1000).toLocaleString() : "Time unknown";
    header.append(node("h3", n.mind), node("span", n.project), node("span", trigger(n)), node("time", when));
    const context = node("div"), body = node("div"), review = node("div");
    context.append(node("strong", n.stimulus === "prompt" ? "Request excerpt" : "Recent context"));
    const prompt = n.prompt || "No context recorded";
    if (prompt.length > 240) {
      const details = node("details");
      details.append(node("summary", "Read more context"), node("p", prompt));
      context.append(node("p", Array.from(prompt).slice(0, 220).join("") + "…", "excerpt"), details);
    } else context.append(node("p", prompt));
    if (n.when) {
      const rule = node("details");
      rule.append(node("summary", "Trigger rule"), node("p", n.when));
      context.append(rule);
    }
    body.append(node("strong", "Note"), node("p", n.note));
    if (n.sources?.length || n.model) {
      const sources = node("details");
      sources.append(node("summary", n.sources?.length ? "Sources and model" : "Model"));
      for (const source of n.sources || []) sources.append(node("p", source));
      if (n.model) sources.append(node("p", "Model: " + n.model));
      body.append(sources);
    }
    const delivery = deliveryNames[n.delivery] || "Delivery unknown";
    review.append(node("strong", reviewNames[n.verdict] || "Not reviewed"),
      node("p", n.via ? `${delivery} via ${n.via}` : delivery, "delivery"));
    if (n.historical) review.append(node("p", "Retrospective assessment"));
    if (Object.hasOwn(effects, n.effect)) review.append(node("p", "Review signal: " + effects[n.effect][0].slice(2)));
    if (n.cause || n.reason) review.append(node("p", [n.cause, n.reason].filter(Boolean).join(" · ")));
    if (n.evidence) {
      const evidence = node("details");
      evidence.append(node("summary", "Review evidence"), node("p", n.evidence));
      review.append(evidence);
    }
    article.append(header, context, body, review);
    return article;
  }
  function showNotes(append = false) {
    if (!feed) return;
    const query = $("note-search").value.trim().toLowerCase(), mind = $("note-mind").value, review = $("note-review").value;
    const deliveredOnly = $("note-delivered").checked, effect = $("note-effect").value;
    const matches = feed.notes.filter((n) => (!deliveredOnly || n.delivery === "delivered") &&
      (!mind || n.mind === mind) && (!review || (n.verdict || "unreviewed") === review) && (!effect || n.effect === effect) &&
      (!query || [n.prompt, n.project, n.mind, n.note, trigger(n), n.when, n.reason, n.cause, n.evidence, n.model, ...(n.sources || [])]
        .join("\n").toLowerCase().includes(query)));
    const list = $("note-list");
    if (!append) {
      list.replaceChildren();
      if (!$("panel-notes").hidden) window.scrollTo(0, 0);
    }
    const offset = list.children.length;
    list.append(...matches.slice(offset, offset + 30).map(noteEntry));
    $("note-more").hidden = list.children.length >= matches.length;
    const countText = matches.length ? `Showing ${number(list.children.length)} of ${number(matches.length)} notes` :
      feed.notes.length ? "No matches" : "No notes recorded";
    write("note-count", countText + (feed.unreadable ? ` · ${number(feed.unreadable)} unreadable ledger lines` : "") +
      (feed.history_error ? " · Historical assessments could not be read." : ""));
  }
  async function loadNotes() {
    const button = $("note-refresh");
    if (button.disabled) return;
    button.disabled = true;
    write("note-status", "Loading notes…");
    try {
      const response = await fetch("/notes.json", { cache: "no-store", headers: { "X-Dashboard-Notes": "1" } });
      if (!response.ok) throw new Error("Notes unavailable");
      feed = await response.json();
      updateOptions("note-mind", [...new Set(feed.notes.map((n) => n.mind))].sort());
      showNotes();
      write("note-status", "Notes loaded " + new Date().toLocaleTimeString());
    } catch {
      write("note-status", feed ? "Refresh failed. Showing previous notes." : "Could not load notes. Try Refresh notes.");
    } finally {
      button.disabled = false;
    }
  }
  $("note-refresh").addEventListener("click", loadNotes);
  $("note-more").addEventListener("click", () => showNotes(true));
  $("note-search").addEventListener("input", () => showNotes());
  for (const id of ["note-review", "note-mind", "note-delivered", "note-effect"]) $(id).addEventListener("change", () => showNotes());
  const tabs = ["estimate", "activity", "notes"];
  function selectTab(name, focus = false) {
    for (const tab of tabs) {
      const on = tab === name;
      $("tab-" + tab).setAttribute("aria-selected", String(on));
      $("tab-" + tab).setAttribute("tabindex", on ? "0" : "-1");
      $("panel-" + tab).hidden = !on;
      if (on && focus) $("tab-" + tab).focus();
    }
    $("connection").hidden = $("activity-footer").hidden = name === "notes";
    if (name === "notes" && !feed) loadNotes();
    if (name === "activity" && data) {
      renderAnalytics();
      renderSparks();
    }
  }
  tabs.forEach((tab, index) => {
    $("tab-" + tab).addEventListener("click", () => selectTab(tab));
    $("tab-" + tab).addEventListener("keydown", (event) => {
      if (event.key === "ArrowRight" || event.key === "ArrowLeft")
        selectTab(tabs[(index + (event.key === "ArrowRight" ? 1 : tabs.length - 1)) % tabs.length], true);
    });
  });
  selectTab("estimate");

  function render() {
    const focusMark = document.activeElement?.dataset.mark;
    const positions = Array.from(document.querySelectorAll(".table-scroll")).map((el) => [
      el,
      el.scrollLeft,
      el.scrollTop,
    ]);
    const pageX = window.scrollX,
      pageY = window.scrollY;
    const spend = data.spend;
    const priced = hasPrice(spend);
    write("total-spend-label", priced ? "Priced background spend" : "Background tokens");
    write("total-spend", !priced && !hasTokens(spend) && spend.unpriced_runs ? "Unknown" : cost(spend));
    write(
      "total-spend-detail",
      priced
        ? unpriced(spend)
        : hasTokens(spend)
          ? "Metered runs only · " + compact.format(spend.tokens.cache_read) +
            " cached · " +
            compact.format(spend.tokens.uncached_input) +
            " fresh input · " +
            compact.format(spend.tokens.output) +
            " output"
          : spend.unpriced_runs ? "Runs without usage data" : "No runs in this range",
    );
    write("total-used", number(data.used));
    write("per-used-label", priced ? "Priced spend per used note" : "Tokens per used note");
    write("per-used", !data.used ? "No used notes yet" : !priced && !hasTokens(spend) ? "Unknown" : costPerUsed(spend));
    $("per-used").classList.toggle("words", !data.used);

    write("per-used-detail", priced ? "Priced runs only ÷ notes judged used" : data.used ? "Metered runs only ÷ notes judged used" : "");
    const warnings = [];
    if (data.missing_rate_model)
      warnings.push(
        "No recorded " +
          (data.basis === "api" ? "API" : "quota estimate") +
          " rate for " +
          data.missing_rate_model +
          ". " +
          (data.price_card
            ? "Price card: " + data.price_card + "."
            : "Costs are shown in tokens. SUBCONSCIOUS_PRICE_CARD is empty, so pricing is disabled. Unset it to use the default card."),
      );
    if (data.price_error) warnings.push("Price card: " + data.price_error);
    $("price-warning").hidden = !warnings.length;
    write("price-warning", warnings.join(" "));
    renderEstimate();
    renderAnalytics();
    renderMinds();
    renderSparks();
    updateOptions("mind", data.mind_options || []);
    updateOptions("project", data.project_options || []);
    write(
      "records",
      number(data.ledger_rows) + " records read · " + number(data.unreadable_lines) + " unreadable lines",
    );
    write(
      "latest",
      "Latest event " +
        (data.latest_event ? data.latest_event.replace("T", " ").replace(/\.\d+/, "").replace(/Z$/, " UTC") : "—"),
    );
    write("state-dir", "State directory " + data.state_dir);
    write("price-source", "Price card " + (data.price_card || "unavailable"));
    for (const [el, x, y] of positions) {
      el.scrollLeft = x;
      el.scrollTop = y;
    }
    if (focusMark) {
      const target = Array.from(document.querySelectorAll("[data-mark]")).find((el) => el.dataset.mark === focusMark);
      if (target) target.focus({ preventScroll: true });
    }
    window.scrollTo(pageX, pageY);
  }
  const outcomes = [
    ["declined", "Declined", 0],
    ["silent", "Silent", 1],
    ["note_not_used", "Note not used", 2],
    ["note_used", "Note used", 3],
  ];
  const cards = new Map();
  const seriesClass = (color) => (color < 0 ? "series-neutral" : "series-" + color);
  function updateOptions(id, options) {
    const select = $(id),
      value = select.value;
    const values = ["", ...options];
    if (value && !values.includes(value)) values.push(value);
    if (
      values.join("\n") ===
      Array.from(select.options)
        .map((option) => option.value)
        .join("\n")
    )
      return;
    select.replaceChildren(
      ...values.map((value) => {
        const option = node("option", value || (id === "project" ? "All projects" : "All sub-minds"));
        option.value = value;
        return option;
      }),
    );
    select.value = value;
  }
  function chart(id, title, headings, values, sample, empty, container = "analytics") {
    let card = cards.get(id);
    if (!card) {
      const section = node("section", null, "chart-card"),
        heading = node("div", null, "section-heading"),
        h = node("h2", title),
        button = node("button", "Show as table");
      h.id = id + "-chart-heading";
      section.setAttribute("aria-labelledby", h.id);
      button.type = "button";
      button.setAttribute("aria-pressed", "false");
      button.setAttribute("aria-controls", id + "-plot " + id + "-table");
      heading.append(h, button);
      const takeaway = node("p", null, "detail takeaway"),
        status = node("p", null, "chart-status"),
        wrap = node("div", null, "chart-wrap"),
        svg = svgNode("svg", { role: "group", "aria-label": title }),
        readout = node("p", "Hover or focus a mark for exact values.", "chart-readout"),
        legend = node("div", null, "legend"),
        tableWrap = node("div", null, "table-scroll"),
        table = node("table"),
        head = node("thead"),
        body = node("tbody");
      wrap.id = id + "-plot";
      tableWrap.id = id + "-table";
      readout.setAttribute("aria-live", "polite");
      tableWrap.hidden = true;
      head.append(node("tr"));
      table.append(head, body);
      tableWrap.append(table);
      wrap.append(svg, legend, readout);
      section.append(heading, takeaway, status, wrap, tableWrap);
      $(container).append(section);
      card = { section, h, button, takeaway, status, wrap, svg, readout, legend, tableWrap, head: head.firstChild, body };
      cards.set(id, card);
      button.addEventListener("click", () => {
        const showTable = card.tableWrap.hidden;
        card.tableWrap.hidden = !showTable;
        card.wrap.hidden = showTable;
        button.setAttribute("aria-pressed", String(showTable));
        button.textContent = showTable ? "Show as chart" : "Show as table";
        if (!showTable) renderAnalytics();
      });
    }
    card.h.textContent = title;
    card.svg.setAttribute("aria-label", title);
    card.head.replaceChildren(...headings.map((label) => node("th", label)));
    rowsForChart(card.body, values, headings.length);
    card.takeaway.textContent = (data.takeaways || {})[id] || "";
    card.takeaway.hidden = !card.takeaway.textContent;
    card.status.textContent =
      sample === 0
        ? empty
        : sample < 3
          ? "Not enough data · " + number(sample) + " observations. At least 3 are needed to draw a chart."
          : "";
    card.status.hidden = !card.status.textContent;
    card.svg.hidden = sample < 3;
    card.legend.replaceChildren();
    card.readout.hidden = sample < 3;
    card.svg.replaceChildren();
    card.width = Math.max(280, Math.round(card.svg.clientWidth || card.section.clientWidth - 30 || 600));
    card.height = 240;
    card.svg.setAttribute("viewBox", "0 0 " + card.width + " " + card.height);
    card.readout.textContent = "Hover or focus a mark for exact values.";
    return card;
  }
  function rowsForChart(body, values, columns) {
    body.replaceChildren(
      ...values.map((values) => {
        const row = node("tr");
        values.forEach((value) => row.append(node("td", value)));
        return row;
      }),
    );
    if (!values.length) {
      const row = node("tr"),
        cell = node("td", "No records in this slice.", "empty");
      cell.colSpan = columns;
      row.append(cell);
      body.append(row);
    }
  }
  function legend(card, entries, lines = false) {
    card.legend.classList.toggle("line-legend", lines);
    for (const [label, color] of entries) {
      const item = node("span");
      item.append(node("i", null, typeof color === "string" ? color : seriesClass(color)), node("span", label));
      card.legend.append(item);
    }
  }
  function mark(card, el, description, key) {
    el.setAttribute("tabindex", "0");
    el.setAttribute("role", "img");
    el.setAttribute("aria-label", description);
    el.dataset.mark = key;
    el.classList.add("mark");
    el.append(svgNode("title", {}, description));
    const show = () => {
      card.readout.textContent = description;
    };
    el.addEventListener("pointerenter", show);
    el.addEventListener("pointermove", show);
    el.addEventListener("focus", show);
    card.svg.append(el);
    return el;
  }
  function text(card, x, y, label, anchor = "start", className = "chart-label") {
    card.svg.append(svgNode("text", { x, y, "text-anchor": anchor, class: className }, label));
  }
  function line(card, x1, y1, x2, y2, className = "gridline") {
    card.svg.append(svgNode("line", { x1, y1, x2, y2, class: className }));
  }
  function bar(card, x, y, width, height, color, description, key, vertical = false) {
    if (!(width > 0 && height > 0)) return;
    const r = Math.min(4, width / 2, height / 2);
    const d = vertical
      ? "M" +
        x +
        " " +
        (y + height) +
        "V" +
        (y + r) +
        "Q" +
        x +
        " " +
        y +
        " " +
        (x + r) +
        " " +
        y +
        "H" +
        (x + width - r) +
        "Q" +
        (x + width) +
        " " +
        y +
        " " +
        (x + width) +
        " " +
        (y + r) +
        "V" +
        (y + height) +
        "Z"
      : "M" +
        x +
        " " +
        y +
        "H" +
        (x + width - r) +
        "Q" +
        (x + width) +
        " " +
        y +
        " " +
        (x + width) +
        " " +
        (y + r) +
        "V" +
        (y + height - r) +
        "Q" +
        (x + width) +
        " " +
        (y + height) +
        " " +
        (x + width - r) +
        " " +
        (y + height) +
        "H" +
        x +
        "Z";
    return mark(
      card,
      svgNode("path", { d, class: typeof color === "string" ? color : seriesClass(color) }),
      description,
      key,
    );
  }
  function niceMax(value, minimum = 1) {
    const raw = Math.max(minimum, value / 4),
      power = 10 ** Math.floor(Math.log10(raw)),
      part = raw / power;
    return Math.max(minimum, (part <= 1 ? 1 : part <= 2 ? 2 : part <= 5 ? 5 : 10) * power) * 4;
  }
  function axis(card, max, { left = 46, right = 16, top = 22, bottom = 202, format = number } = {}) {
    for (let i = 0; i <= 4; i++) {
      const y = bottom - ((bottom - top) * i) / 4;
      line(card, left, y, card.width - right, y, i ? "gridline" : "baseline");
      text(card, left - 9, y + 4, format((max * i) / 4), "end");
    }
    return { left, right, top, bottom, width: card.width - left - right, height: bottom - top };
  }
  function dateLabels(card, days, plot) {
    const step = Math.max(1, Math.ceil(days.length / Math.max(2, Math.floor(plot.width / 85))));
    days.forEach((day, i) => {
      if (i % step === 0 || (i === days.length - 1 && i % step >= step / 2))
        text(card, plot.left + (plot.width * (i + 0.5)) / days.length, plot.bottom + 23, day.slice(5), "middle");
    });
  }
  function horizontal(card, items, max, draw, labelWidth = 112) {
    const rowHeight = 40;
    card.height = Math.max(128, items.length * rowHeight + 30);
    card.svg.setAttribute("viewBox", "0 0 " + card.width + " " + card.height);
    const left = Math.min(labelWidth, card.width * 0.35),
      width = card.width - left - 66;
    line(card, left, 8, left, items.length * rowHeight + 8, "baseline");
    items.forEach((item, i) => {
      const y = 14 + i * rowHeight;
      text(card, 0, y + 14, item.name.length > 22 ? item.name.slice(0, 20) + "…" : item.name);
      draw(item, { x: left, y, width, max, row: i });
    });
    return { left, width };
  }
  function renderSparks() {
    const days = data.trend || [];
    const values = [
      days.map((day) => unitValue(day.spend)),
      days.map((day) => day.used || 0),
      days.map((day) => unitPerUsed(day.spend)),
    ];
    const counts = [
      days.filter((day) => unitValue(day.spend) != null).length,
      days.filter((day) => day.used).length,
      days.filter((day) => unitPerUsed(day.spend) != null).length,
    ];
    ["total-spend", "total-used", "per-used"].forEach((id, index) => {
      const svg = $(id + "-spark"),
        series = values[index],
        present = series.filter((value) => value != null);
      let button = $(id + "-table-toggle");
      if (!button) {
        button = node("button", "Show as table", "spark-toggle");
        button.type = "button";
        button.id = id + "-table-toggle";
        button.setAttribute("aria-controls", id + "-spark-table");
        button.setAttribute("aria-pressed", "false");
        const tableWrap = node("div", null, "table-scroll spark-table");
        tableWrap.id = id + "-spark-table";
        tableWrap.hidden = true;
        const table = node("table"),
          head = node("thead"),
          row = node("tr");
        row.append(node("th", "Day"), node("th", "Value"));
        head.append(row);
        table.append(head, node("tbody"));
        tableWrap.append(table);
        const readout = node("p", "", "detail spark-readout");
        readout.id = id + "-spark-readout";
        readout.setAttribute("aria-live", "polite");
        svg.after(readout, button, tableWrap);
        button.addEventListener("click", () => {
          const show = tableWrap.hidden;
          tableWrap.hidden = !show;
          svg.hidden = show || Number(svg.dataset.samples) < 3;
          button.textContent = show ? "Show as chart" : "Show as table";
          button.setAttribute("aria-pressed", String(show));
        });
      }
      const tableWrap = $(id + "-spark-table"),
        readout = $(id + "-spark-readout");
      const format = (value) =>
        value == null ? "—" : index === 1 ? exact(value) : index === 3 || inDollars() ? preciseMoney(value) : tokens(value);
      rowsForChart(
        tableWrap.querySelector("tbody"),
        days.map((day, i) => [day.day, format(series[i])]),
        2,
      );
      svg.dataset.samples = counts[index];
      svg.removeAttribute("aria-hidden");
      svg.setAttribute("role", "group");
      svg.setAttribute("aria-label", "Selected calendar days. Values in table.");
      svg.replaceChildren();
      svg.hidden = !tableWrap.hidden || counts[index] < 3;
      readout.textContent =
        counts[index] < 3
          ? "Not enough data for a trend · " + number(counts[index]) + " active days."
          : "Last " + days.length + " calendar days";
      if (!present.length || counts[index] < 3) return;
      const min = Math.min(0, ...present),
        max = Math.max(...present),
        range = max - min || 1;
      let d = "",
        open = false;
      series.forEach((value, i) => {
        if (value == null) {
          open = false;
          return;
        }
        const x = 5 + (i * 170) / Math.max(1, series.length - 1),
          y = 32 - ((value - min) / range) * 26;
        d += (open ? "L" : "M") + x + " " + y;
        open = true;
      });
      svg.append(svgNode("path", { d }));
      const last = series.findLastIndex((value) => value != null);
      series.forEach((value, i) => {
        if (value == null) return;
        const x = 5 + (i * 170) / Math.max(1, series.length - 1),
          y = 32 - ((value - min) / range) * 26;
        if (i === last) svg.append(svgNode("circle", { cx: x, cy: y, r: 4 }));
        const target = svgNode("circle", {
          cx: x,
          cy: y,
          r: 12,
          class: "spark-hit",
          tabindex: "0",
          role: "img",
          "aria-label": days[i].day + " · " + format(value),
        });
        target.dataset.mark = id + "-spark-" + days[i].day;
        target.append(svgNode("title", {}, target.getAttribute("aria-label")));
        const show = () => {
          readout.textContent = target.getAttribute("aria-label");
        };
        target.addEventListener("focus", show);
        target.addEventListener("pointerenter", show);
        svg.append(target);
      });
    });
  }
  function renderFunnel() {
    const items = data.funnel || [],
      card = chart(
        "funnel",
        "Outcomes of runs started in range",
        ["Stage", "Count", "Share of previous stage"],
        items.map((item, index) => [
          item.name,
          number(item.count),
          item.share == null ? (index ? "—" : "First stage") : percent(item.share),
        ]),
        Math.max(0, ...items.map((item) => item.count)),
        "No wakes in this slice.",
      );
    horizontal(card, items, Math.max(1, ...items.map((item) => item.count)), (item, p) => {
      bar(
        card,
        p.x,
        p.y,
        (item.count / p.max) * p.width,
        20,
        "ordinal-" + Math.min(4, p.row),
        number(item.count) +
          " " +
          item.name +
          " · " +
          (item.share == null
            ? p.row
              ? "No previous stage observations"
              : "First stage"
            : percent(item.share) + " of previous stage"),
        "funnel-" + p.row,
      );
      text(card, p.x + p.width + 8, p.y + 14, number(item.count));
      text(
        card,
        p.x,
        p.y + 33,
        item.share == null ? (p.row ? "—" : "First stage") : percent(item.share) + " of previous stage",
      );
    });
  }
  function renderTrend() {
    const days = data.trend || [],
      card = chart(
        "trend",
        "Daily research outcomes",
        ["Day", ...outcomes.map((item) => item[1]), "Runs"],
        days.map((day) => [day.day, ...outcomes.map(([key]) => number(day[key])), number(day.runs)]),
        days.filter((day) => day.runs).length,
        "No completed research runs in this slice.",
      );
    const max = niceMax(Math.max(0, ...days.map((day) => day.runs))),
      p = axis(card, max),
      slot = p.width / Math.max(1, days.length),
      width = Math.min(24, slot * 0.65);
    days.forEach((day, i) => {
      let y = p.bottom;
      const present = outcomes.filter(([key]) => day[key] > 0),
        totalHeight = (day.runs / max) * p.height,
        gap = Math.min(2, totalHeight / Math.max(1, present.length * 2));
      present.forEach(([key, label, color]) => {
        const height = (day[key] / day.runs) * Math.max(0, totalHeight - gap * (present.length - 1));
        y -= height;
        bar(
          card,
          p.left + slot * (i + 0.5) - width / 2,
          y,
          width,
          height,
          color,
          day.day + " · " + number(day[key]) + " " + label.toLowerCase() + " · " + number(day.runs) + " runs",
          day.day + key,
          true,
        );
        y -= gap;
      });
    });
    dateLabels(
      card,
      days.map((day) => day.day),
      p,
    );
    legend(
      card,
      outcomes.map(([, label, color]) => [label, color]),
    );
  }
  const tokenParts = [
    ["cache_read", "Cached input", 0],
    ["uncached_input", "Fresh input", 1],
    ["output", "Output", 3],
  ];
  function renderSpend() {
    const days = data.trend || [],
      usd = inDollars();
    if (usd) {
      const card = chart(
        "spend",
        "Daily priced spend",
        ["Day", "Priced spend", "Unpriced runs"],
        days.map((day) => [day.day, preciseMoney(day.spend.priced_usd), number(day.spend.unpriced_runs)]),
        days.filter((day) => day.spend.priced_usd != null).length,
        "No priced runs in this slice.",
      );
      const max = niceMax(Math.max(0, ...days.map((day) => day.spend.priced_usd || 0)), 0.0001),
        p = axis(card, max, { format: money, left: 64 }),
        slot = p.width / Math.max(1, days.length),
        width = Math.min(24, slot * 0.65);
      days.forEach((day, i) => {
        if (!hasPrice(day.spend)) return;
        const value = day.spend.priced_usd,
          height = (value / max) * p.height;
        bar(
          card,
          p.left + slot * (i + 0.5) - width / 2,
          p.bottom - height,
          width,
          height,
          0,
          day.day + " · " + preciseMoney(day.spend.priced_usd) + " · " + number(day.spend.unpriced_runs) + " runs unpriced",
          day.day + "spend",
          true,
        );
      });
      dateLabels(
        card,
        days.map((day) => day.day),
        p,
      );
      return;
    }
    // No price card: draw tokens, split by billing class so the cached share is visible.
    const card = chart(
      "spend",
      "Daily tokens spent on research",
      ["Day", ...tokenParts.map((part) => part[1]), "Metered total", "Metered runs"],
      days.map((day) => [
        day.day,
        ...tokenParts.map(([key]) => hasTokens(day.spend) ? number(day.spend.tokens[key]) : "—"),
        hasTokens(day.spend) ? number(tokenTotal(day.spend)) : "—",
        number(day.spend.tokens.metered_runs),
      ]),
      days.filter((day) => hasTokens(day.spend)).length,
      "No runs with token usage in this slice.",
    );
    const max = niceMax(Math.max(0, ...days.map((day) => tokenTotal(day.spend))), 1000),
      p = axis(card, max, { format: (value) => compact.format(value), left: 56 }),
      slot = p.width / Math.max(1, days.length),
      width = Math.min(24, slot * 0.65);
    days.forEach((day, i) => {
      const total = tokenTotal(day.spend);
      if (!total) return;
      const present = tokenParts.filter(([key]) => day.spend.tokens[key] > 0),
        totalHeight = (total / max) * p.height,
        gap = Math.min(2, totalHeight / Math.max(1, present.length * 2));
      let y = p.bottom;
      present.forEach(([key, label, color]) => {
        const height = (day.spend.tokens[key] / total) * Math.max(0, totalHeight - gap * (present.length - 1));
        y -= height;
        bar(
          card,
          p.left + slot * (i + 0.5) - width / 2,
          y,
          width,
          height,
          color,
          day.day + " · " + number(day.spend.tokens[key]) + " " + label.toLowerCase() + " tokens · " + number(total) + " metered total",
          day.day + "tokens" + key,
          true,
        );
        y -= gap;
      });
    });
    dateLabels(
      card,
      days.map((day) => day.day),
      p,
    );
    legend(
      card,
      tokenParts.map(([, label, color]) => [label, color]),
    );
  }
  function renderSpendPerUsed() {
    const items = data.spend_per_used || [],
      usd = inDollars(),
      perUsed = (item) => unitPerUsed(item.spend),
      total = (item) => unitFormat(unitValue(item.spend)),
      card = chart(
        "spend_per_used",
        usd ? "Spend per used note by sub-mind" : "Tokens per used note by sub-mind",
        ["Sub-mind", "Used", usd ? "Priced spend" : "Tokens", usd ? "Spend per used note" : "Tokens per used note"],
        items.map((item) => [
          item.name,
          number(item.used),
          total(item),
          item.used ? unitFormat(perUsed(item)) : "No used notes",
        ]),
        items.filter((item) => item.used && perUsed(item) != null).length,
        usd ? "No used notes in this slice yet." : "No token usage for used notes in this slice.",
      );
    if (!usd) {
      card.status.textContent += (card.status.textContent ? " " : "") + "Metered runs only.";
      card.status.hidden = false;
    }
    // Cheapest first: the sub-mind that turns the least cost into a used note leads.
    const ranked = [...items].sort((a, b) => {
      const x = a.used ? perUsed(a) : null,
        y = b.used ? perUsed(b) : null;
      return x == null ? (y == null ? 0 : 1) : y == null ? -1 : x - y;
    });
    horizontal(card, ranked, Math.max(usd ? 0.0001 : 1, ...ranked.map((item) => (item.used ? perUsed(item) || 0 : 0))), (item, p) => {
      const value = item.used ? perUsed(item) : null;
      const missing = item.used ? (usd ? "Unpriced" : "No usage data") : "No used notes";
      const desc =
        item.name +
        " · " +
        number(item.used) +
        " used · " +
        total(item) +
        " in total · " +
        (value != null ? unitFormat(value) + " per used note" : missing);
      if (value != null) bar(card, p.x, p.y, (value / p.max) * p.width, 20, 0, desc, "per-used-" + item.name);
      text(
        card,
        p.x,
        p.y + 34,
        value == null
          ? missing + " · " + total(item) + " spent"
          : unitFormat(value) + " per used note · " + number(item.used) + " used",
      );
    });
  }
  function renderTimeline(id, title, items) {
    const all = items.flatMap((item) => item.points || []),
      card = chart(
        id,
        title,
        ["Sub-mind", "Date and time", "Used rate", "Used", "Settled"],
        items.flatMap((item) =>
          (item.points || []).map((point) => [
            item.name,
            new Date(point.at * 1000).toLocaleString(),
            percent(point.value),
            number(point.used),
            number(point.settled),
          ]),
        ),
        all.length,
        "No settled verdicts recorded in this slice.",
      );
    const max = 100,
      p = axis(card, max, { format: (value) => number(value) + "%", left: 54 });
    const minAt = Math.min(...all.map((point) => point.at)),
      maxAt = Math.max(...all.map((point) => point.at)),
      span = maxAt - minAt || 86400;
    const x = (at) => p.left + p.width * (all.length === 1 ? 0.5 : (at - minAt) / span),
      y = (value) => p.bottom - (p.height * value) / max;

    items.forEach((item) => {
      const points = item.points || [];
      if (!points.length) return;
      let d = "";
      points.forEach((point, i) => {
        d += (i ? "L" : "M") + x(point.at) + " " + y(point.value);
      });
      card.svg.append(svgNode("path", { d, class: "line-mark " + seriesClass(item.color) }));
      points.forEach((point) =>
        card.svg.append(
          svgNode("circle", { cx: x(point.at), cy: y(point.value), r: 4, class: "point " + seriesClass(item.color) }),
        ),
      );
    });
    const times = [...new Set(all.map((point) => point.at))].sort((a, b) => a - b);
    const cursor = items.map(() => -1);
    times.forEach((at, index) => {
      const cx = x(at),
        prev = index ? x(times[index - 1]) : p.left,
        next = index + 1 < times.length ? x(times[index + 1]) : card.width - p.right;
      const values = items.flatMap((item, index) => {
        const points = item.points || [];
        while (points[cursor[index] + 1]?.at <= at) cursor[index]++;
        const point = points[cursor[index]];
        return point
          ? [
              item.name +
                " · " +
                percent(point.value) +
                " · " +
                number(point.used) +
                " used / " +
                number(point.settled) +
                " settled",
            ]
          : [];
      });
      const target = svgNode("g", { class: "timeline-target" });
      target.append(
        svgNode("rect", {
          x: index ? (prev + cx) / 2 : p.left,
          y: p.top,
          width: Math.max(
            1,
            (index + 1 < times.length ? (next + cx) / 2 : card.width - p.right) - (index ? (prev + cx) / 2 : p.left),
          ),
          height: p.height,
          class: "hit",
        }),
        svgNode("line", { x1: cx, x2: cx, y1: p.top, y2: p.bottom, class: "crosshair" }),
      );
      mark(card, target, new Date(at * 1000).toLocaleString() + " · " + values.join(" | "), id + at);
    });
    if (all.length) {
      text(
        card,
        p.left,
        p.bottom + 23,
        new Date(minAt * 1000).toLocaleDateString(undefined, { month: "short", day: "numeric" }),
      );
      if (minAt !== maxAt)
        text(
          card,
          card.width - p.right,
          p.bottom + 23,
          new Date(maxAt * 1000).toLocaleDateString(undefined, { month: "short", day: "numeric" }),
          "end",
        );
    }
    legend(
      card,
      items.map((item) => [item.name, item.color]),
      true,
    );
  }
  function renderStimuli() {
    const items = data.stimuli || [],
      series = [
        ["wakes", "Wakes", 0],
        ["notes", "Notes", 2],
        ["used", "Used", 3],
      ],
      card = chart(
        "stimuli",
        "Stimulus yield",
        ["Stimulus", "Wakes", "Notes", "Used", "Used per 100 wakes"],
        items.map((item) => [
          item.name,
          number(item.wakes),
          number(item.notes),
          number(item.used),
          item.used_per_100 == null ? "No wakes" : round1.format(item.used_per_100),
        ]),
        items.reduce((sum, item) => sum + item.wakes, 0),
        "No stimulus wakes in this slice.",
      );
    const max = niceMax(Math.max(0, ...items.map((item) => item.wakes))),
      p = axis(card, max),
      slot = p.width / Math.max(1, items.length),
      barWidth = Math.min(18, slot / 5);
    items.forEach((item, i) => {
      const center = p.left + slot * (i + 0.5);
      series.forEach(([key, label, color], index) => {
        const height = (item[key] / max) * p.height;
        bar(
          card,
          center + (index - 1.5) * (barWidth + 2),
          p.bottom - height,
          barWidth,
          height,
          color,
          item.name +
            " · " +
            number(item[key]) +
            " " +
            label.toLowerCase() +
            " · " +
            (item.used_per_100 == null ? "No wakes" : round1.format(item.used_per_100) + " used per 100 wakes"),
          "stimuli-" + item.name + key,
          true,
        );
      });
      text(card, center, p.bottom + 20, item.name, "middle");
      text(
        card,
        center,
        p.bottom + 36,
        item.used_per_100 == null ? "No wakes" : round1.format(item.used_per_100) + " used per 100",
        "middle",
      );
    });
    card.svg.setAttribute("viewBox", "0 0 " + card.width + " 250");
    legend(
      card,
      series.map(([, label, color]) => [label, color]),
    );
  }
  function renderWords() {
    const items = data.words || [],
      series = [
        ["used", "Used", 3],
        ["note_not_used", "Note not used", 2],
        ["nothing", "No note", 1],
      ],
      card = chart(
        "words",
        "Wake words by volume",
        ["Word", "Wakes", "Used", "Note not used", "No note"],
        items.map((item) => [
          item.name,
          number(item.wakes),
          number(item.used),
          number(item.note_not_used),
          number(item.nothing),
        ]),
        items.reduce((sum, item) => sum + item.wakes, 0),
        "No word-triggered wakes in this slice.",
      );
    horizontal(card, items, Math.max(1, ...items.map((item) => item.wakes)), (item, p) => {
      let x = p.x;
      const total = series.reduce((sum, [key]) => sum + item[key], 0),
        present = series.filter(([key]) => item[key] > 0),
        width = (item.wakes / p.max) * p.width,
        gap = Math.min(2, width / Math.max(1, present.length * 2));
      present.forEach(([key, label, color]) => {
        const w = (item[key] / Math.max(1, total)) * Math.max(0, width - gap * (present.length - 1));
        bar(
          card,
          x,
          p.y,
          w,
          20,
          color,
          item.name + " · " + number(item[key]) + " " + label.toLowerCase() + " · " + number(item.wakes) + " wakes",
          "word-" + item.name + key,
        );
        x += w + gap;
      });
      text(card, p.x + p.width + 8, p.y + 14, number(item.wakes));
    });
    legend(
      card,
      series.map(([, label, color]) => [label, color]),
    );
  }
  function renderCauses() {
    const groups = data.cause_groups || [
        { name: "Delivery", causes: (data.causes || []).filter((item) => ["late", "unseen"].includes(item.name)) },
        { name: "Research", causes: (data.causes || []).filter((item) => !["late", "unseen"].includes(item.name)) },
      ],
      items = groups.flatMap((group) => (group.causes || []).map((item) => ({ ...item, group: group.name }))),
      total = items.reduce((sum, item) => sum + item.count, 0),
      card = chart(
        "causes",
        "Ignored note causes",
        ["Problem", "Cause", "Count"],
        items.map((item) => [item.group, item.name, number(item.count)]),
        total,
        "No ignored note causes in this slice.",
      );
    horizontal(card, items, Math.max(1, ...items.map((item) => item.count)), (item, p) => {
      bar(
        card,
        p.x,
        p.y,
        (item.count / p.max) * p.width,
        20,
        0,
        item.group + " · " + item.name + " · " + number(item.count),
        "cause-" + item.name,
      );
      text(card, p.x + p.width + 8, p.y + 14, number(item.count));
    });
    card.status.textContent = groups
      .map(
        (group) =>
          group.name + " · " + number(group.count ?? (group.causes || []).reduce((sum, item) => sum + item.count, 0)),
      )
      .join(" | ");
    card.status.hidden = false;
  }
  function renderLag() {
    const items = data.lag || [],
      series = [
        ["used", "Used", 3],
        ["not_used", "Not used", 2],
      ],
      card = chart(
        "lag",
        "Delivery lag and use",
        ["Delivery lag", "Used", "Not used", "Used rate"],
        items.map((item) => [item.name, number(item.used), number(item.not_used), percent(item.used_rate)]),
        items.reduce((sum, item) => sum + item.used + item.not_used, 0),
        "No delivered or expired notes in this slice.",
      );
    const max = niceMax(Math.max(0, ...items.map((item) => item.used + item.not_used))),
      p = axis(card, max),
      slot = p.width / Math.max(1, items.length),
      width = Math.min(24, slot * 0.62);
    items.forEach((item, i) => {
      let y = p.bottom;
      const total = item.used + item.not_used,
        hasBoth = item.used && item.not_used,
        gap = hasBoth ? Math.min(2, ((total / max) * p.height) / 4) : 0;
      series.forEach(([key, label, color]) => {
        const height = total ? (item[key] / total) * Math.max(0, (total / max) * p.height - gap) : 0;
        y -= height;
        bar(
          card,
          p.left + slot * (i + 0.5) - width / 2,
          y,
          width,
          height,
          color,
          item.name +
            " · " +
            number(item[key]) +
            " " +
            label.toLowerCase() +
            " · " +
            percent(item.used_rate) +
            " used rate",
          "lag-" + item.name + key,
          true,
        );
        if (height) y -= gap;
      });
      const x = p.left + slot * (i + 0.5);
      const label = svgNode("text", { x, y: p.bottom + 20, "text-anchor": "middle", class: "chart-label" });
      const words = item.name.split(" ");
      words.forEach((word, index) => label.append(svgNode("tspan", { x, dy: index ? 13 : 0 }, word)));
      card.svg.append(label);
      text(
        card,
        x,
        Math.max(14, p.bottom - (total / max) * p.height - 7),
        item.used_rate == null ? "—" : Math.round(item.used_rate) + "%",
        "middle",
      );
    });
    legend(
      card,
      series.map(([, label, color]) => [label, color]),
    );
  }
  function renderCost() {
    const usd = inDollars(),
      kinds = usd ? [["research", "research"], ["declined", "declined"]] : [["research_tokens", "research"], ["declined_tokens", "declined"]],
      fmt = usd ? preciseMoney : (value) => number(Math.round(value)) + " tokens",
      main = kinds[0][0],
      items = data.cost || [],
      sample = items.reduce((sum, item) => sum + kinds.reduce((n, [key]) => n + (item[key]?.count || 0), 0), 0),
      card = chart(
        "cost",
        usd ? "Cost per run by sub-mind" : "Tokens per run by sub-mind",
        ["Sub-mind", "Run type", "Runs", "Q1", "Median", "Q3"],
        items.flatMap((item) =>
          kinds.flatMap(([key, label]) =>
            item[key]
              ? [
                  [
                    item.name,
                    label,
                    number(item[key].count),
                    fmt(item[key].q1),
                    fmt(item[key].median),
                    fmt(item[key].q3),
                  ],
                ]
              : [],
          ),
        ),
        sample,
        "No runs with usage in this slice.",
      );
    const max = Math.max(usd ? 0.0001 : 1, ...items.flatMap((item) => kinds.map(([key]) => item[key]?.q3 || 0)));
    horizontal(card, items, max, (item, p) => {
      kinds.forEach(([key, label], index) => {
        const q = item[key];
        if (!q) return;
        const y = p.y + 6 + index * 14,
          height = index ? 5 : 10,
          x1 = p.x + (q.q1 / max) * p.width,
          x2 = p.x + (q.q3 / max) * p.width,
          median = p.x + (q.median / max) * p.width;
        card.svg.append(svgNode("line", { x1, y1: y, x2, y2: y, class: "line-mark " + seriesClass(item.color) }));
        const g = svgNode("g", {});
        g.append(
          svgNode("rect", {
            x: x1,
            y: y - height / 2,
            width: Math.max(1, x2 - x1),
            height,
            rx: Math.min(4, height / 2),
            class: seriesClass(item.color),
          }),
          svgNode("line", { x1: median, x2: median, y1: y - 8, y2: y + 8, class: "threshold" }),
          svgNode("rect", { x: x1 - 10, y: y - 12, width: Math.max(24, x2 - x1 + 20), height: 24, class: "hit" }),
        );
        mark(
          card,
          g,
          item.name +
            " · " +
            label +
            " · " +
            number(q.count) +
            " runs · Q1 " +
            fmt(q.q1) +
            " · Median " +
            fmt(q.median) +
            " · Q3 " +
            fmt(q.q3),
          "cost-" + item.name + key,
        );
      });
      text(card, p.x + p.width + 8, p.y + 14, item[main] ? (usd ? money(item[main].median) : compact.format(item[main].median)) : "—");
    });
    legend(
      card,
      items.map((item) => [item.name, item.color]),
    );
    const forms = node("p", "Thick range · Research | Thin range · Declined | Tick · Median", "detail");
    card.legend.append(forms);
    card.status.textContent =
      (card.status.textContent ? card.status.textContent + " " : "") +
      (usd ? "Priced runs only. " : "Metered runs only. ") + "Range boxes show the middle 50% of runs.";
    card.status.hidden = false;
  }
  function renderHeatmap() {
    const items = data.heatmap || [],
      weekdays = ["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"],
      card = chart(
        "heatmap",
        "Local wake timing",
        ["Weekday", "Hour", "Wakes"],
        items.map((item) => [weekdays[item.weekday], String(item.hour).padStart(2, "0") + ":00", number(item.count)]),
        items.reduce((sum, item) => sum + item.count, 0),
        "No wakes with local timestamps in this slice.",
      );
    const left = 34,
      top = 22,
      width = (card.width - left - 6) / 24,
      height = 22;
    for (let hour = 0; hour < 24; hour += 3)
      text(card, left + width * (hour + 0.5), 12, String(hour).padStart(2, "0"), "middle");
    weekdays.forEach((day, index) => text(card, 0, top + index * height + 14, day));
    items.forEach((item) => {
      const cell = svgNode("rect", {
        x: left + item.hour * width + 1,
        y: top + item.weekday * height + 1,
        width: Math.max(1, width - 2),
        height: height - 2,
        rx: 2,
        class: "heat-" + item.level,
      });
      mark(
        card,
        cell,
        weekdays[item.weekday] +
          " · " +
          String(item.hour).padStart(2, "0") +
          ":00 local · " +
          number(item.count) +
          " wakes",
        "heat-" + item.weekday + "-" + item.hour,
      );
    });
    card.svg.setAttribute("viewBox", "0 0 " + card.width + " 190");
    const key = node("div", null, "heat-legend");
    key.append(node("span", "Fewer"));
    for (let level = 0; level <= 5; level++) key.append(node("span", null, "heat-key heat-" + level));
    key.append(node("span", "More"));
    card.legend.append(key);
  }
  function renderProjects() {
    const items = data.projects || [],
      card = chart(
        "projects",
        "Projects by research volume",
        ["Project", ...outcomes.map((item) => item[1]), "Runs", "Used notes"],
        items.map((item) => [
          item.name,
          ...outcomes.map(([key]) => number(item[key])),
          number(item.runs),
          number(item.note_used),
        ]),
        items.reduce((sum, item) => sum + item.runs, 0),
        "No project-linked runs in this slice.",
      );
    horizontal(
      card,
      items,
      Math.max(1, ...items.map((item) => item.runs)),
      (item, p) => {
        let x = p.x;
        const present = outcomes.filter(([key]) => item[key] > 0),
          width = (item.runs / p.max) * p.width,
          gap = Math.min(2, width / Math.max(1, present.length * 2));
        present.forEach(([key, label, color]) => {
          const w = (item[key] / Math.max(1, item.runs)) * Math.max(0, width - gap * (present.length - 1));
          bar(
            card,
            x,
            p.y,
            w,
            20,
            color,
            item.name + " · " + number(item[key]) + " " + label.toLowerCase() + " · " + number(item.runs) + " runs",
            "project-" + item.name + key,
          );
          x += w + gap;
        });
        text(card, p.x, p.y + 34, number(item.note_used) + " used notes");
        text(card, p.x + p.width + 8, p.y + 14, number(item.runs));
      },
      130,
    );
    legend(
      card,
      outcomes.map(([, label, color]) => [label, color]),
    );
  }
  function renderAnalytics() {
    if (!data) return;
    const focus = document.activeElement?.dataset.mark;
    renderFunnel();
    renderTrend();
    renderTimeline("used_rate", "Cumulative used rate by mind", data.used_rate || []);
    renderSpend();
    renderSpendPerUsed();
    renderStimuli();
    renderWords();
    renderCauses();
    renderLag();
    renderCost();
    renderHeatmap();

    renderProjects();

    if (focus) {
      const target = Array.from(document.querySelectorAll("[data-mark]")).find((el) => el.dataset.mark === focus);
      if (target) target.focus({ preventScroll: true });
    }
  }
  function filterQuery() {
    return new URLSearchParams(filterIDs.map((id) => [id, $(id).value]).filter(([, value]) => value !== ""));
  }
  async function refresh(changed = false) {
    if (renderedGeneration !== generation) document.body.classList.add("refreshing");
    if (document.hidden) return;
    if (retryTimer || (pending && !changed)) return;
    if (pending) pending.abort();
    const controller = new AbortController();
    pending = controller;
    const version = generation;
    try {
      const response = await fetch("/data.json?" + filterQuery(), {
        headers: etag ? { "If-None-Match": etag } : {},
        signal: controller.signal,
        cache: "no-store",
      });
      if (version !== generation || document.hidden) return;
      if (response.status === 202) {
        const delay = 1000 * (Number(response.headers.get("Retry-After")) || 5);
        retryTimer = setTimeout(() => {
          retryTimer = 0;
          refresh();
        }, delay);
        etag = "";
        if (data) {
          data.estimate = { cache: "stale", reason: "Waiting for a consistent snapshot." };
          renderEstimate();
        }
        const previous = !data ? "" : renderedGeneration !== generation ? "Showing previous selection · " : "Showing previous records · ";
        write("connection", previous + "Records changing, retrying");
        return;
      }
      if (response.status === 304) {
        if ($("connection").textContent === "Disconnected, retrying") write("connection", lastUpdate);
        return;
      }
      if (!response.ok) throw new Error("HTTP " + response.status);
      const next = await response.json();
      if (version !== generation || document.hidden) return;
      data = next;
      render();
      renderedGeneration = version;
      etag = response.headers.get("ETag") || "";
      lastUpdate =
        "Records loaded " +
        new Date().toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23" });
      write("connection", lastUpdate);
    } catch (error) {
      if (error.name !== "AbortError" && version === generation)
        write("connection", (data && renderedGeneration !== generation ? "Showing previous selection · " : "") + "Disconnected, retrying");
    } finally {
      if (pending === controller) {
        pending = null;
        document.body.classList.toggle("refreshing", renderedGeneration !== generation && !!retryTimer);
      }
    }
  }
  function changed() {
    generation++;
    etag = "";
    write("connection", (data ? "Showing previous selection · " : "") + "Loading selection");
    history.replaceState(null, "", location.pathname + "#" + filterQuery());
    refresh(true);
  }
  for (const id of filterIDs) $(id).addEventListener("change", changed);
  window.addEventListener("hashchange", () => {
    const params = new URLSearchParams(location.hash.slice(1));
    for (const id of filterIDs) {
      const value = params.get(id) || (id === "days" ? "14" : id === "basis" ? "api" : "");
      if (!Array.from($(id).options).some((option) => option.value === value)) {
        const option = node("option", value);
        option.value = value;
        $(id).append(option);
      }
      $(id).value = value;
    }
    changed();
  });
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) {
      if (pending) pending.abort();
    } else refresh();
  });
  let resizeFrame = 0;
  new ResizeObserver(() => {
    cancelAnimationFrame(resizeFrame);
    resizeFrame = requestAnimationFrame(() => {
      if (data) {
        renderAnalytics();
        renderSparks();
      }
    });
  }).observe($("analytics"));
  refresh();
  setInterval(() => {
    if (data) renderAge();
    refresh();
  }, 5000);
})();
