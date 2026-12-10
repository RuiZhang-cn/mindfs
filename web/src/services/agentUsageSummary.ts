import type {
  AgyQuotaGroup,
  AgyQuotaResponse,
  ClaudeQuotaResponse,
  ClaudeQuotaWindow,
  UsageGroupStat,
  UsageOverview,
} from "./providerUsage";

export type SupportedUsageAgent = "antigravity" | "cclaude" | "cc-remote" | "omp";

export type UsageSummaryTone = "normal" | "warning" | "danger";

export type AgentUsageHeaderSummary = {
  text: string;
  tone: UsageSummaryTone;
};

/** Agents that expose quota or spend telemetry inside the selector submenu. */
export function supportsAgentUsage(agentName?: string | null): agentName is SupportedUsageAgent {
  const key = String(agentName || "").trim().toLowerCase();
  return key === "antigravity" || key === "cclaude" || key === "cc-remote" || key === "omp";
}

/** Converts Claude utilization % (used) into remaining % [0..100]. */
export function claudeRemainingPercent(utilization: number): number {
  const numeric = Number(utilization);
  if (!Number.isFinite(numeric)) {
    return 100;
  }
  const rem = Math.max(0, Math.min(100, 100 - numeric));
  return Math.round(rem * 10) / 10;
}

/** Formats remaining percentage cleanly without trailing `.0`. */
export function formatRemainingPct(remainingPct: number): string {
  const clamped = Math.max(0, Math.min(100, Number.isFinite(remainingPct) ? remainingPct : 0));
  if (clamped === 0) return "0%";
  if (clamped < 10 && !Number.isInteger(clamped)) {
    return `${clamped.toFixed(1)}%`;
  }
  return `${Math.round(clamped)}%`;
}

export function quotaRemainingColor(remainingPct: number): string {
  if (!Number.isFinite(remainingPct) || remainingPct <= 15) return "#dc2626";
  if (remainingPct <= 40) return "#d97706";
  return "#16a34a";
}

export function quotaToneFromRemaining(remainingPct: number): UsageSummaryTone {
  if (!Number.isFinite(remainingPct) || remainingPct <= 15) return "danger";
  if (remainingPct <= 25) return "warning";
  return "normal";
}

/** Formats epoch ms reset timestamp relative to `nowMs`, or empty when stale/absent. */
export function formatQuotaCountdown(resetsAtMs?: number, nowMs = Date.now()): string {
  if (typeof resetsAtMs !== "number" || !Number.isFinite(resetsAtMs) || resetsAtMs <= 0) {
    return "";
  }
  const diffMs = resetsAtMs - nowMs;
  if (diffMs <= -60_000) {
    return "";
  }
  const minutes = Math.max(0, Math.ceil(diffMs / 60_000));
  const days = Math.floor(minutes / 1440);
  const hours = Math.floor((minutes % 1440) / 60);
  const mins = minutes % 60;
  if (days > 0) return `${days}d ${hours}h`;
  if (hours > 0) return `${hours}h ${mins}m`;
  return `${mins}m`;
}

function worstTone(a: UsageSummaryTone, b: UsageSummaryTone): UsageSummaryTone {
  if (a === "danger" || b === "danger") return "danger";
  if (a === "warning" || b === "warning") return "warning";
  return "normal";
}

/** Builds compact header summary text and severity tone for cc-remote / cclaude. */
export function summarizeClaudeQuota(quota: ClaudeQuotaResponse | null): AgentUsageHeaderSummary {
  if (!quota || !Array.isArray(quota.latest) || quota.latest.length === 0) {
    return { text: "", tone: "normal" };
  }
  const byKey = new Map<string, ClaudeQuotaWindow>();
  for (const win of quota.latest) {
    byKey.set(String(win.key || "").trim(), win);
  }
  const parts: string[] = [];
  let tone: UsageSummaryTone = "normal";

  const fiveHour = byKey.get("five_hour");
  if (fiveHour) {
    const rem = claudeRemainingPercent(fiveHour.utilization);
    parts.push(`5h ${formatRemainingPct(rem)}`);
    tone = worstTone(tone, quotaToneFromRemaining(rem));
  }
  const sevenDay = byKey.get("seven_day");
  if (sevenDay) {
    const rem = claudeRemainingPercent(sevenDay.utilization);
    parts.push(`7d ${formatRemainingPct(rem)}`);
    tone = worstTone(tone, quotaToneFromRemaining(rem));
  }
  if (parts.length === 0) {
    const first = quota.latest[0]!;
    const rem = claudeRemainingPercent(first.utilization);
    parts.push(formatRemainingPct(rem));
    tone = quotaToneFromRemaining(rem);
  }
  return { text: parts.join(" · "), tone };
}

/** Orders Antigravity groups so the currently selected model's group appears first. */
export function orderAgyGroupsForModel(groups: AgyQuotaGroup[], activeModel?: string): AgyQuotaGroup[] {
  if (!Array.isArray(groups) || groups.length <= 1) {
    return Array.isArray(groups) ? groups : [];
  }
  const lower = String(activeModel || "").toLowerCase();
  const preferClaudeGpt =
    lower.includes("claude") || lower.includes("gpt") || lower.includes("opus") || lower.includes("sonnet");
  const preferredKey = preferClaudeGpt ? "claude_gpt" : "gemini";
  return [...groups].sort((a, b) => {
    if (a.key === preferredKey && b.key !== preferredKey) return -1;
    if (b.key === preferredKey && a.key !== preferredKey) return 1;
    return a.key.localeCompare(b.key);
  });
}

/** Builds compact header summary for Antigravity, favoring the active model family's group. */
export function summarizeAgyQuota(
  quota: AgyQuotaResponse | null,
  activeModel?: string,
  weeklyLabel = "W",
): AgentUsageHeaderSummary {
  if (!quota || !Array.isArray(quota.latest) || quota.latest.length === 0) {
    return { text: "", tone: "normal" };
  }
  const ordered = orderAgyGroupsForModel(quota.latest, activeModel);
  const primary = ordered[0]!;
  const five = Math.max(0, Math.min(100, Number(primary.five_hour_remaining ?? 0)));
  const week = Math.max(0, Math.min(100, Number(primary.weekly_remaining ?? 0)));
  const minVal = quota.latest.reduce((acc, g) => {
    const gf = Number(g.five_hour_remaining ?? 100);
    const gw = Number(g.weekly_remaining ?? 100);
    return Math.min(acc, Number.isFinite(gf) ? gf : 100, Number.isFinite(gw) ? gw : 100);
  }, 100);
  return {
    text: `5h ${formatRemainingPct(five)} · ${weeklyLabel}${formatRemainingPct(week)}`,
    tone: quotaToneFromRemaining(minVal),
  };
}

/** Active non-subscription providers sorted by 24h cost desc, then requests desc. */
export function selectActiveOmpProviders(overview: UsageOverview | null, limit = 5): UsageGroupStat[] {
  if (!overview || !Array.isArray(overview.by_provider)) {
    return [];
  }
  return overview.by_provider
    .filter((item) => !item.subscription && item.requests > 0)
    .sort((a, b) => {
      if (b.cost !== a.cost) return b.cost - a.cost;
      return b.requests - a.requests;
    })
    .slice(0, Math.max(1, limit));
}

export function summarizeOmpOverview(overview: UsageOverview | null): AgentUsageHeaderSummary {
  if (!overview || !overview.overall || overview.overall.requests <= 0) {
    return { text: "", tone: "normal" };
  }
  const { cost, requests, error_rate } = overview.overall;
  const costText = cost > 0 ? `$${cost >= 10 ? cost.toFixed(1) : cost.toFixed(2)}` : `${requests}`;
  let tone: UsageSummaryTone = "normal";
  if (requests >= 3) {
    if (error_rate >= 0.5) tone = "danger";
    else if (error_rate >= 0.25) tone = "warning";
  }
  return { text: cost > 0 ? `24h ${costText}` : `24h ${requests}x`, tone };
}
