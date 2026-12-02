const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { test } = require("node:test");
const vm = require("node:vm");

test("dashboard refreshes units and keeps failed or overlapping selections explicit", async () => {
  const elements = [];
  function element(tag = "div") {
    const el = {
      tag, children: [], dataset: {}, attributes: {}, events: {}, textContent: "", value: "", hidden: false,
      clientWidth: 600, classList: { add() {}, remove() {}, toggle() {} },
      append(...children) { this.children.push(...children); },
      appendChild(child) { this.append(child); return child; },
      replaceChildren(...children) { this.children = children; },
      setAttribute(key, value) { this.attributes[key] = value; },
      getAttribute(key) { return this.attributes[key]; },
      removeAttribute(key) { delete this.attributes[key]; },
      addEventListener(key, listener) { this.events[key] = listener; },
      after() {},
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
    utility: { scored: 0, paired, eligible: paired, inventor: {} }, shadow: { percent: 0 },
  });
  async function succeed(request, priced, paired = 0) {
    request.resolve({ status: 200, ok: true, json: async () => payload(priced, paired), headers: { get: () => "etag" } });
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
    assert.equal($("net").textContent, "Not measured yet · 2 paired decisions");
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
  assert.equal($("net").textContent, "Not measured yet · 1 paired decisions");
});
