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
    ["interval", "Interval"],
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
  // The learning loop: utility per wake across value reports, then each rule's standing.
  function renderValue() {
    const value = data.value || {},
      latest = value.latest,
      basis = (p) => (p.note_value_basis || "").split(":")[0],
      // Reports on another note-value basis measure a different G, so the trend skips them.
      history = (value.history || []).filter(
        (p) => p.utility_usd_per_wake != null && latest && basis(p) === basis(latest),
      ),
      chart = $("value-trend"),
      rows = $("value-rows");
    chart.replaceChildren();
    rows.replaceChildren();
    if (!latest) return write("value-summary", "No value report yet. It appears after the first research or follow-up completes, or run: subconscious value");
    const g = latest.note_value_usd,
      per1000 = (v) => signedMoney(v * 1000),
      now = latest.utility_usd_per_wake,
      first = history.length ? history[0].utility_usd_per_wake : null,
      rules = latest.rules || [],
      valued = rules.filter((r) => r.utility_usd_per_wake != null).length;
    write(
      "value-summary",
      (now == null
        ? "Utility is unknown"
        : "Utility " + per1000(now) + " per 1,000 wakes among valued rules" +
          (history.length > 1 ? ", " + (now >= first ? "up" : "down") + " from " + per1000(first) + " at the first of " + history.length + " " + basis(latest) + " reports" : "")) +
        ". " + valued + " of " + rules.length + " rules valued" + (valued < rules.length ? ", incomplete coverage" : "") +
        ((latest.unknown || []).length ? ". Unknown: " + latest.unknown.join("; ") : "") +
        ". A note is worth " + (g.mean == null ? "unknown" : signedMoney(g.mean) + " (" + signedMoney(g.lo) + " to " + signedMoney(g.hi) + ")") +
        ", " + (latest.note_value_basis || "").split(":")[0] + ".",
    );
    if (history.length > 1) {
      const values = history.map((p) => p.utility_usd_per_wake),
        low = Math.min(0, ...values),
        high = Math.max(0, ...values),
        x = (i) => 8 + (i * 704) / (history.length - 1),
        y = (v) => 118 - ((v - low) / (high - low || 1)) * 104;
      chart.append(
        svgNode("line", { x1: 8, x2: 712, y1: y(0), y2: y(0), stroke: "var(--grid)" }),
        svgNode("polyline", { points: values.map((v, i) => x(i) + "," + y(v)).join(" "), fill: "none", stroke: now >= 0 ? "var(--gain)" : "var(--loss)", "stroke-width": 2 }),
      );
      values.forEach((v, i) => {
        const dot = svgNode("circle", { cx: x(i), cy: y(v), r: 3, fill: v >= 0 ? "var(--gain)" : "var(--loss)" });
        const point = history[i];
        dot.append(svgNode("title", {}, new Date(point.at).toLocaleString() + ": " + per1000(v) + " per 1,000 wakes among valued rules. " +
          (point.total_rules == null ? "Rule coverage unavailable" : point.valued_rules + " of " + point.total_rules + " rules valued" +
            (point.valued_rules < point.total_rules ? ", incomplete coverage" : "")) +
          ((point.unknown || []).length ? ". Unknown: " + point.unknown.join("; ") : "")));
        chart.append(dot);
      });
    }
    for (const r of latest.rules || []) {
      const row = node("tr"),
        u = r.utility_usd_per_wake;
      [
        r.sub_mind + " · " + (r.stimulus || "legacy"),
        number(r.wakes),
        number(r.notes),
        r.break_even_usd_per_used_note == null ? "Unpriced" : money(r.break_even_usd_per_used_note),
        u == null ? "Unknown" : per1000(u[1]) + " (" + per1000(u[0]) + " to " + per1000(u[2]) + ")",
        r.call,
        percent(r.wake_share * 100),
        percent(r.need_for_learning * 100),
        blockedBy(r),
      ].forEach((text) => row.append(node("td", text)));
      rows.append(row);
    }
  }
  // Why a rule has no utility: the cost terms still unknown in its report row.
  function blockedBy(r) {
    if (r.utility_usd_per_wake != null) return "—";
    const missing = [
      ["research", r.research_usd_per_wake],
      ["attention", r.attention_usd_per_note],
      ["judging", r.judging_usd_per_note],
    ]
      .filter(([, v]) => v == null)
      .map(([name]) => name);
    return missing.length ? missing.join(", ") + " cost" : "note value";
  }
  function renderMinds() {
    if (!data) return;
    write("mind-scope", "Active, retired, then ledger only" + (inDollars() ? "" : " · Metered runs only"));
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
            number(mind.interval),
            unitFormat(unitValue(mind.spend)),
            mind.used ? unitFormat(unitPerUsed(mind.spend)) : "No used notes yet",
          ],
          ["name-cell", "text-cell"],
        );
        if (mind.spend.unpriced_runs) row.children[13].append(node("span", unpriced(mind.spend), "status"));
        if (mind.spend.unpriced_runs) row.children[14].append(node("span", unpriced(mind.spend), "status"));
      },
      fields.length,
    );
    for (const th of $("mind-headings").children)
      th.setAttribute("aria-sort", th.dataset.key === sortKey ? (descending ? "descending" : "ascending") : "none");
  }
  // The estimate tab: the cached report from `subconscious estimate`, never
  // computed here. A null number is unknown and shows its reason, never 0.
  const chip = (status) => node("span", status, "chip " + String(status).replace(/ /g, "-"));
  const interval = (n) =>
    n.mean == null ? "Unknown" : signedMoney(n.mean) + (n.lo == null ? "" : " (" + signedMoney(n.lo) + " to " + signedMoney(n.hi) + ")");
  const ago = (iso) => {
    const minutes = Math.max(0, Math.round((Date.now() - new Date(iso).getTime()) / 60000));
    return minutes < 60 ? minutes + " min" : minutes < 2880 ? Math.round(minutes / 60) + " h" : Math.round(minutes / 1440) + " days";
  };
  const evidenceNumber = (v) => (Math.abs(v) >= 100 || Number.isInteger(v) ? number(Math.round(v)) : round3.format(v));
  const round3 = new Intl.NumberFormat("en-US", { maximumSignificantDigits: 3 });
  function numberCell(n) {
    const cell = node("td", interval(n));
    if (n.mean == null && n.reason) cell.append(node("span", n.reason, "status"));
    return cell;
  }
  function tableRows(id, items, columns, fill, empty) {
    const body = $(id);
    if (!items.length) {
      const cell = node("td", empty, "empty");
      cell.colSpan = columns;
      const row = node("tr");
      row.append(cell);
      body.replaceChildren(row);
      return;
    }
    body.replaceChildren(...items.flatMap(fill));
  }
  function bucketRows(id, buckets, total) {
    const row = (b, className) => {
      const tr = node("tr");
      if (className) tr.className = className;
      tr.append(node("td", b.name, "text-cell"), node("td", number(b.count)), node("td", number(b.unknown_count)), node("td", money(b.priced_usd)));
      return [tr];
    };
    tableRows(id, buckets, 4, (b) => row(b), "Nothing in the window");
    if (buckets.length) $(id).append(...row(total, "total"));
  }
  function renderEstimate() {
    const cached = data.estimate || {},
      rep = cached.report;
    $("estimate-cache").hidden = cached.cache === "current";
    write(
      "estimate-cache",
      cached.cache === "stale"
        ? "This estimate is " + ago(rep.generated) + " old: " + cached.reason + ". Settlement refreshes it, or run: subconscious estimate --refresh"
        : cached.reason || "",
    );
    const system = rep?.system,
      n = system?.n || { mean: null, reason: "no estimate yet" };
    write("system-status", system?.status || "unknown");
    $("system-status").className = chip(system?.status || "unknown").className;
    write("system-n", interval(n));
    write("system-detail", n.mean == null ? "Unknown: " + n.reason : "Per cluster, 90% interval · h " + system.h);
    write(
      "system-blocked",
      system && system.status !== "trusted" && system.blocked_by.length ? "Not trusted. Blocked by " + system.blocked_by.join("; ") : "",
    );
    write(
      "system-arms",
      system ? interval(system.holdout_mean) + " vs " + interval(system.non_holdout_mean) : "Unknown",
    );
    write("system-spend", system ? interval(system.mean_spend) : "Unknown");
    write("system-spend-detail", system?.mean_spend.mean == null && system ? "Unknown: " + system.mean_spend.reason : "Per cluster, holdouts at zero");
    const c = system?.clusters || {};
    write("system-clusters", system ? number(c.complete) + " · " + number(c.censored) + " · " + number(c.missing) : "None");
    write(
      "system-clusters-detail",
      system ? "Complete · censored · missing; " + number(system.clusters_per_arm.holdout) + " holdout, " + number(system.clusters_per_arm["non-holdout"]) + " non-holdout" : "Complete, censored, missing",
    );
    const waiting = rep?.waiting;
    $("estimate-empty").hidden = !waiting;
    if (waiting)
      write(
        "estimate-empty",
        "Waiting: " + waiting.reason + ". " + number(waiting.clusters_started) + " clusters started, " + number(waiting.clusters_closed) + " closed." +
          (waiting.first_clusters_can_close
            ? " The first clusters can close from " + new Date(waiting.first_clusters_can_close).toLocaleString() + " (admission and horizon after the first cluster started)."
            : " A cluster starts with the first task step in a new segment while learning is on."),
      );
    tableRows("rule-rows", rep?.rules || [], 8, (r) => {
      const row = node("tr"),
        blocked = r.status === "trusted" ? "" : r.reason || (r.blocked_by.length ? "Blocked by " + r.blocked_by.join("; ") : r.u.reason || "");
      row.append(node("td", r.rule, "name-cell"), numberCell(r.g), numberCell(r.c), numberCell(r.u), numberCell(r.learning_cost),
        numberCell(r.utility_per_wake), node("td", number(r.clusters_per_arm.delivered) + " / " + number(r.clusters_per_arm.withheld)));
      const status = node("td");
      status.append(chip(r.status));
      row.append(status);
      if (!blocked) return [row];
      row.setAttribute("title", blocked);
      row.className = "has-details";
      const details = node("tr"),
        cell = node("td", blocked);
      details.className = "details";
      cell.colSpan = 8;
      details.append(cell);
      return [row, details];
    }, rep ? "No rule has become eligible yet" : "No estimate yet");
    tableRows("check-rows", rep?.checks || [], 5, (check) => {
      const row = node("tr"),
        status = node("td"),
        evidence = node(
          "td",
          Object.entries(check.evidence || {}).map(([key, value]) => key + " " + evidenceNumber(value)).join(" · ") || "No evidence yet",
          "evidence",
        );
      status.append(chip(check.status));
      if (check.reason) evidence.append(node("span", check.reason, "status"));
      row.append(node("td", check.name, "text-cell"), node("td", check.scope, "text-cell"), status, evidence,
        node("td", check.blocks.map((b) => (b === "*" ? "all learning decisions" : b)).join(", "), "text-cell"));
      return [row];
    }, rep ? "No settled outcomes to check yet" : "No estimate yet");
    const acc = rep?.acceptance;
    tableRows("acceptance-rows", acc?.items || [], 3, (item) => {
      const row = node("tr"),
        status = node("td");
      status.append(chip(item.status));
      row.append(node("td", item.name, "text-cell"), status, node("td", item.detail || "—", "text-cell"));
      return [row];
    }, "No estimate yet");
    bucketRows("step-buckets", acc?.coverage.step_buckets || [], acc?.coverage.step_total);
    bucketRows("spend-buckets", acc?.coverage.spend_buckets || [], acc?.coverage.spend_total);
    tableRows("model-rows", acc?.accuracy.models || [], 5, (m) => {
      const row = node("tr");
      row.append(node("td", m.model, "text-cell"), node("td", number(m.steps)), node("td", number(m.priced_steps)),
        node("td", round1.format(m.unknown_share * 100) + "%"), node("td", money(m.priced_usd)));
      return [row];
    }, "No steps in the window");
    write(
      "price-rows",
      acc
        ? "Price rows in use: " + (acc.accuracy.price_rows_in_use.map((r) => r.model + " " + r.version + " from " + r.effective).join(", ") || "none") +
            ". Models without a row: " + (acc.accuracy.models_without_row.join(", ") || "none") + "."
        : "",
    );
    const cov = acc?.coverage;
    write(
      "transcript-coverage",
      cov
        ? "Transcript files: " + number(cov.files_read) + " read (" + number(cov.main_files) + " main, " + number(cov.subagent_files) + " subagent), " +
            number(cov.unreadable_files.length) + " unreadable. Assistant lines " + number(cov.assistant_lines) + " = " + number(cov.steps) + " steps + " +
            Object.entries(cov.skipped).map(([reason, count]) => number(count) + " " + reason.replace(/_/g, " ")).join(", ") + "."
        : "",
    );
    write(
      "acceptance-window",
      rep ? new Date(rep.window[0]).toLocaleDateString() + " to " + new Date(rep.window[1]).toLocaleDateString() : "Coverage and accuracy",
    );
    write(
      "estimate-meta",
      rep
        ? "Generated " + new Date(rep.generated).toLocaleString() + ", " + ago(rep.generated) + " ago · period " + rep.experiment.period +
            ", learning " + (rep.experiment.learning ? "on" : "off") + " · holdout " + rep.experiment.settings.holdout_p + ", withhold " +
            rep.experiment.settings.withhold_p + ", horizon " + rep.experiment.settings.horizon_days + " days · inputs " + rep.inputs.slice(0, 12) +
            " · model seed " + rep.model.seed + (rep.model.error ? " · model: " + rep.model.error : "")
        : "",
    );
  }
  const tabs = ["estimate", "activity"];
  function selectTab(name, focus = false) {
    for (const tab of tabs) {
      const on = tab === name;
      $("tab-" + tab).setAttribute("aria-selected", String(on));
      $("tab-" + tab).setAttribute("tabindex", on ? "0" : "-1");
      $("panel-" + tab).hidden = !on;
      if (on && focus) $("tab-" + tab).focus();
    }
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
  function tone(el, value) {
    el.classList.toggle("gain", value === "gain");
    el.classList.toggle("loss", value === "loss");
  }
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
    write("total-spend", cost(spend));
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
    write("per-used-label", priced ? "Spend per used note" : "Tokens per used note");
    write("per-used", data.used ? costPerUsed(spend) : "No used notes yet");
    $("per-used").classList.toggle("words", !data.used);
    write("per-used-detail", priced ? unpriced(spend) : data.used ? "Metered runs only ÷ notes judged used" : "");
    // Headline: the latest value report, the same number the learning loop acts on.
    const latest = data.value?.latest,
      rules = latest?.rules || [],
      valued = rules.filter((r) => r.utility_usd_per_wake != null).length,
      now = latest?.utility_usd_per_wake;
    const call =
      now == null ? { tone: "", text: latest ? "No rule valued yet" : "Not measured yet" }
      : now > 0 ? { tone: "gain", text: "▲ Saving money" }
      : now < 0 ? { tone: "loss", text: "▼ Costing money" }
      : { tone: "", text: "Break-even" };
    write("net-verdict", call.text);
    tone($("net-verdict"), call.tone);
    write("net", now != null ? signedMoney(now * 1000) : latest ? valued + " of " + rules.length + " rules valued" : "—");
    tone($("net"), call.tone);
    $("net").classList.toggle("words", now == null);
    write(
      "net-detail",
      !latest
        ? "Waiting for the first value report"
        : (now == null ? "" : valued + " of " + rules.length + " rules valued · ") +
            "Report " + new Date(latest.generated).toLocaleString(),
    );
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
    renderValue();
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
        const option = node("option", value || (id === "mind" ? "All sub-minds" : "All projects"));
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
        "Wake-to-use funnel",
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
        const value = day.spend.priced_usd || 0,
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
    if (document.hidden) return;
    if (pending && !changed) return;
    if (pending) pending.abort();
    const controller = new AbortController();
    pending = controller;
    const version = generation;
    if (changed) document.body.classList.add("refreshing");
    try {
      const response = await fetch("/data.json?" + filterQuery(), {
        headers: etag ? { "If-None-Match": etag } : {},
        signal: controller.signal,
        cache: "no-store",
      });
      if (version !== generation || document.hidden) return;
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
        "Updated " +
        new Date().toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23" });
      write("connection", lastUpdate);
    } catch (error) {
      if (error.name !== "AbortError" && version === generation)
        write("connection", (data && renderedGeneration !== generation ? "Showing previous selection · " : "") + "Disconnected, retrying");
    } finally {
      if (pending === controller) {
        pending = null;
        document.body.classList.remove("refreshing");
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
  setInterval(refresh, 5000);
})();
