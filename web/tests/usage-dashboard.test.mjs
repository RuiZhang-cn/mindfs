import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import ts from "typescript";
import vm from "node:vm";

function loadModule(relativePath) {
  const sourcePath = path.resolve(relativePath);
  const source = fs.readFileSync(sourcePath, "utf8");
  const compiled = ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2020,
    },
  }).outputText;
  const sandbox = {
    exports: {},
    module: { exports: {} },
    URL,
    URLSearchParams,
    window: { location: { href: "http://127.0.0.1:7331/usage" } },
  };
  vm.runInNewContext(compiled, sandbox, { filename: sourcePath });
  return sandbox.exports;
}

const { formatTokens, formatMoney, formatPercent, formatDuration, formatThroughput } = loadModule(
  "src/components/usage/format.ts",
);

assert.equal(formatTokens(12_345_678), "12.3M");
assert.equal(formatTokens(45_600), "45.6K");
assert.equal(formatTokens(812), "812");
assert.equal(formatTokens(0), "0");
assert.equal(formatTokens(null), "0");

assert.equal(formatMoney(0), "$0");
assert.equal(formatMoney(0.01234), "$0.0123");
assert.equal(formatMoney(12.3456), "$12.35");
assert.equal(formatMoney(0.00001), "<$0.0001");
assert.equal(formatMoney(null), "—");

// A null cache rate must read as "not reported", never as 0%.
assert.equal(formatPercent(null), "—");
assert.equal(formatPercent(undefined), "—");
assert.equal(formatPercent(0.964), "96.4%");
assert.equal(formatPercent(0.9643, 2), "96.43%");

assert.equal(formatDuration(850), "850ms");
assert.equal(formatDuration(5900), "5.9s");
assert.equal(formatDuration(72_500), "1m13s");
assert.equal(formatDuration(0), "—");

assert.equal(formatThroughput(83.24), "83.2 tok/s");
assert.equal(formatThroughput(0), "—");

const { sortProviderGroups, unrankableReason, USAGE_RANK_MIN_SAMPLES } = loadModule(
  "src/services/usageSort.ts",
);

assert.equal(USAGE_RANK_MIN_SAMPLES, 10);

const group = (provider, overrides) => ({
  provider,
  requests: 100,
  errors: 0,
  timeouts: 0,
  error_rate: 0,
  timeout_rate: 0,
  tokens: { input: 1000, output: 500, cache_read: 0, cache_write: 0 },
  cache_reported: false,
  cache_rate: null,
  cache_savings: 0,
  saved_per_1k: 0,
  cache_write_cost_share: 0,
  cost: 1,
  cost_input: 1,
  cost_output: 0,
  cost_cache_read: 0,
  cost_cache_write: 0,
  unpriced: 0,
  cost_per_1k: 1,
  cost_per_turn: 0.01,
  ttft_p50: 1000,
  ttft_p90: 2000,
  duration_p50: 3000,
  tokens_per_second: 50,
  first_seen_at: 0,
  last_seen_at: 0,
  ...overrides,
});

const groups = [
  group("slow", { ttft_p50: 9000, cost_per_1k: 0.1, error_rate: 0.1, cost: 1 }),
  group("fast", { ttft_p50: 1000, cost_per_1k: 0.9, error_rate: 0.05, cost: 5 }),
  group("cheap", { ttft_p50: 5000, cost_per_1k: 0.01, error_rate: 0.02, cost: 2 }),
  group("no-cache", { ttft_p50: 3000, cost_per_1k: 1, cache_rate: null, error_rate: 0 }),
  group("cached", { ttft_p50: 4000, cost_per_1k: 1, cache_rate: 0.9, cache_reported: true, error_rate: 0.01 }),
  // Two calls, no first-token timing and no price: must never win a leaderboard.
  group("no-ttft", { requests: 2, ttft_p50: 0 }),
  group("unpriced", { requests: 50, ttft_p50: 2000, cost_per_1k: 0, cost: 3, error_rate: 0 }),
];

// Spread into this realm: vm arrays fail deepStrictEqual on prototype identity.
const order = (key) => [...sortProviderGroups(groups, key).map((item) => item.provider)];

assert.deepEqual(order("fastest"), ["fast", "unpriced", "no-cache", "cached", "cheap", "slow", "no-ttft"]);
assert.deepEqual(order("cheapest"), ["cheap", "slow", "fast", "no-cache", "cached", "unpriced", "no-ttft"]);
assert.deepEqual(order("stable"), ["no-cache", "unpriced", "cached", "cheap", "fast", "slow", "no-ttft"]);
assert.deepEqual(order("cost"), ["fast", "unpriced", "cheap", "slow", "no-cache", "cached", "no-ttft"]);
assert.deepEqual(order("requests"), ["slow", "fast", "cheap", "no-cache", "cached", "unpriced", "no-ttft"]);
assert.deepEqual(order("cache"), ["cached", "slow", "fast", "cheap", "no-cache", "unpriced", "no-ttft"]);

// Every order keeps the unrankable tail last.
for (const key of ["fastest", "cheapest", "stable", "cache", "cost", "requests"]) {
  const last = sortProviderGroups(groups, key).at(-1);
  assert.equal(last.provider, "no-ttft", `${key}: unrankable group must sort last`);
}

assert.equal(unrankableReason(group("x", { requests: 2 }), "fastest"), "usage.provider.samples");
assert.equal(unrankableReason(group("x", { ttft_p50: 0 }), "fastest"), "usage.provider.noTtft");
assert.equal(unrankableReason(group("x", { cost_per_1k: 0 }), "cheapest"), "usage.provider.unpriced");
assert.equal(unrankableReason(group("x"), "cache"), "usage.cacheNotReported");
assert.equal(unrankableReason(group("x"), "cost"), null);
assert.equal(unrankableReason(group("antigravity", { subscription: true, cost_per_1k: 0 }), "cheapest"), "usage.provider.subscription");

const { sessionPageURL, usagePageURL } = loadModule("src/services/usagePage.ts");
assert.equal(
  sessionPageURL("MindFS-OMP", "1795083367-cc842247c07e", "http://127.0.0.1:7331/usage"),
  "http://127.0.0.1:7331/?root=MindFS-OMP&session=1795083367-cc842247c07e",
);
assert.equal(
  sessionPageURL("MindFS-OMP", "s1", "https://relay.example.com/n/node-1/usage"),
  "https://relay.example.com/n/node-1/?root=MindFS-OMP&session=s1",
);
assert.equal(
  usagePageURL("https://relay.example.com/n/node-1/?root=MindFS-OMP"),
  "https://relay.example.com/n/node-1/usage",
);
