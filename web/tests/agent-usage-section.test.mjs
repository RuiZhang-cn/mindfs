import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import ts from "typescript";
import vm from "node:vm";

function loadTsModule(relativePath, stubs = {}) {
  const sourcePath = path.resolve(relativePath);
  const source = fs.readFileSync(sourcePath, "utf8");
  const compiled = ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2020,
    },
  }).outputText;
  const mod = { exports: {} };
  const sandbox = {
    exports: mod.exports,
    module: mod,
    require: (spec) => {
      if (Object.prototype.hasOwnProperty.call(stubs, spec)) {
        return stubs[spec];
      }
      throw new Error(`unexpected require(${spec}) in ${relativePath}`);
    },
    URL,
    URLSearchParams,
    console,
  };
  vm.runInNewContext(compiled, sandbox, { filename: sourcePath });
  return mod.exports;
}

const usageHelpers = loadTsModule("src/services/agentUsageSummary.ts");
const agentService = loadTsModule("src/services/agents.ts", {
  "./base": { appPath: (p) => p },
  "./api": { protectedAPIReady: () => true, protectedJSON: async () => ({}) },
  "./preferences": {
    getModelPinsRevision: () => 0,
    hydrateModelPins: () => {},
  },
});

test("supportsAgentUsage enables quota/usage submenu only for supported agents", () => {
  assert.equal(usageHelpers.supportsAgentUsage("cc-remote"), true);
  assert.equal(usageHelpers.supportsAgentUsage("cclaude"), true);
  assert.equal(usageHelpers.supportsAgentUsage("antigravity"), true);
  assert.equal(usageHelpers.supportsAgentUsage("omp"), true);
  assert.equal(usageHelpers.supportsAgentUsage("codex"), false);
  assert.equal(usageHelpers.supportsAgentUsage("claude"), false);
});

test("claudeRemainingPercent and summarizeClaudeQuota handle exhausted 5h and healthy 7d windows", () => {
  assert.equal(usageHelpers.claudeRemainingPercent(100), 0);
  assert.equal(usageHelpers.claudeRemainingPercent(7), 93);
  assert.equal(usageHelpers.claudeRemainingPercent(125), 0);
  assert.equal(usageHelpers.claudeRemainingPercent(-5), 100);

  const exhaustedSummary = usageHelpers.summarizeClaudeQuota({
    can_refresh: true,
    in_progress: false,
    captured_at: 1796919651461,
    plan: "Pro",
    tier: "default_claude_ai",
    latest: [
      { key: "five_hour", utilization: 100, resets_at_ms: 1796936400115 },
      { key: "seven_day", utilization: 10, resets_at_ms: 1797361200115 },
    ],
    history: [],
  });
  assert.equal(exhaustedSummary.text, "5h 0% · 7d 90%");
  assert.equal(exhaustedSummary.tone, "danger");

  const healthySummary = usageHelpers.summarizeClaudeQuota({
    can_refresh: true,
    in_progress: false,
    captured_at: 1796919651461,
    plan: "Pro",
    tier: "default_claude_ai",
    latest: [
      { key: "five_hour", utilization: 7 },
      { key: "seven_day", utilization: 10 },
    ],
    history: [],
  });
  assert.equal(healthySummary.text, "5h 93% · 7d 90%");
  assert.equal(healthySummary.tone, "normal");
});

test("orderAgyGroupsForModel and summarizeAgyQuota prioritize active model group", () => {
  const agyQuota = {
    from: 0,
    to: 0,
    bucket: "hour",
    monthly_price_usd: 199,
    can_refresh: true,
    in_progress: false,
    captured_at: 1796745171623,
    latest: [
      {
        key: "gemini",
        label: "GEMINI MODELS",
        models: "Gemini 4 Neon",
        weekly_remaining: 65.3,
        weekly_reset_text: "4d",
        five_hour_remaining: 100,
        five_hour_reset_text: "Quota available",
      },
      {
        key: "claude_gpt",
        label: "CLAUDE AND GPT MODELS",
        models: "Claude Opus 5.5",
        weekly_remaining: 95.4,
        weekly_reset_text: "4d",
        five_hour_remaining: 100,
        five_hour_reset_text: "Quota available",
      },
    ],
    history: [],
    token_series: [],
    summary: { requests: 10, errors: 0, tokens: { input: 0, output: 0, cache_read: 0, cache_write: 0 } },
  };

  assert.equal(
    usageHelpers.orderAgyGroupsForModel(agyQuota.latest, "claude-opus-5-5")[0].key,
    "claude_gpt",
  );
  assert.equal(
    usageHelpers.summarizeAgyQuota(agyQuota, "claude-opus-5-5", "周 ").text,
    "5h 100% · 周 95%",
  );
  assert.equal(
    usageHelpers.summarizeAgyQuota(agyQuota, "gemini-4-neon", "周 ").text,
    "5h 100% · 周 65%",
  );
});

test("selectActiveOmpProviders skips subscriptions and ranks by spend", () => {
  const overview = {
    overall: { requests: 65, errors: 0, timeouts: 0, error_rate: 0, cost: 0.32 },
    by_provider: [
      { provider: "antigravity", subscription: true, requests: 400, cost: 0, error_rate: 0 },
      { provider: "deepseek", subscription: false, requests: 10, cost: 0.05, error_rate: 0 },
      { provider: "minekuai-paid", subscription: false, requests: 55, cost: 0.27, error_rate: 0 },
      { provider: "unused", subscription: false, requests: 0, cost: 0, error_rate: 0 },
    ],
  };
  const active = usageHelpers.selectActiveOmpProviders(overview, 5);
  assert.deepEqual(
    active.map((p) => p.provider),
    ["minekuai-paid", "deepseek"],
  );
  assert.deepStrictEqual(
    { ...usageHelpers.summarizeOmpOverview(overview) },
    {
      text: "24h $0.32",
      tone: "normal",
    },
  );
});

test("resolveAgentRestartOutcome extracts JSON error messages and model count", () => {
  const okOutcome = agentService.resolveAgentRestartOutcome({
    restarting: false,
    agent: "omp",
    ok: true,
    available: true,
    installed: true,
    model_count: 18,
    error: "",
  });
  assert.deepStrictEqual(
    { ...okOutcome },
    {
      ok: true,
      agent: "omp",
      modelCount: 18,
      errorMessage: "",
    },
  );

  const failOutcome = agentService.resolveAgentRestartOutcome({
    restarting: false,
    agent: "cc-remote",
    ok: false,
    available: false,
    installed: true,
    model_count: 0,
    error: JSON.stringify({ code: -32000, message: "ssh timeout after 10s" }),
  });
  assert.deepStrictEqual(
    { ...failOutcome },
    {
      ok: false,
      agent: "cc-remote",
      modelCount: 0,
      errorMessage: "ssh timeout after 10s",
    },
  );
});
