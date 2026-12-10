import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useI18n } from "../i18n";
import { appPath } from "../services/base";
import {
  fetchAgyQuota,
  fetchCCRemoteQuota,
  fetchClaudeQuota,
  fetchUsageOverview,
  refreshAgyQuota,
  refreshCCRemoteQuota,
  refreshClaudeQuota,
  refreshUsage,
  type AgyQuotaResponse,
  type ClaudeQuotaResponse,
  type UsageOverview,
} from "../services/providerUsage";
import {
  claudeRemainingPercent,
  formatQuotaCountdown,
  formatRemainingPct,
  orderAgyGroupsForModel,
  quotaRemainingColor,
  selectActiveOmpProviders,
  summarizeAgyQuota,
  summarizeClaudeQuota,
  summarizeOmpOverview,
  supportsAgentUsage,
  type AgentUsageHeaderSummary,
  type SupportedUsageAgent,
} from "../services/agentUsageSummary";
import { formatMoney } from "./usage/format";

export { supportsAgentUsage };

const USAGE_CACHE_TTL_MS = 30_000;
const POLL_INTERVAL_MS = 1_500;

type AgentUsageData =
  | { kind: "claude"; data: ClaudeQuotaResponse }
  | { kind: "agy"; data: AgyQuotaResponse }
  | { kind: "omp"; data: UsageOverview };

type CacheEntry = {
  payload: AgentUsageData;
  fetchedAt: number;
};

const snapshotCache = new Map<string, CacheEntry>();
const autoRefreshedOnce = new Set<string>();

export type AgentUsageState = {
  agentKey: SupportedUsageAgent | null;
  payload: AgentUsageData | null;
  loading: boolean;
  refreshing: boolean;
  error: string;
};

async function fetchPayloadForAgent(agentKey: SupportedUsageAgent): Promise<AgentUsageData> {
  if (agentKey === "cc-remote") {
    return { kind: "claude", data: await fetchCCRemoteQuota({ window: "24h" }) };
  }
  if (agentKey === "cclaude") {
    return { kind: "claude", data: await fetchClaudeQuota({ window: "24h" }) };
  }
  if (agentKey === "antigravity") {
    return { kind: "agy", data: await fetchAgyQuota({ window: "24h" }) };
  }
  return { kind: "omp", data: await fetchUsageOverview({ window: "24h" }) };
}

async function triggerRefreshForAgent(agentKey: SupportedUsageAgent): Promise<void> {
  if (agentKey === "cc-remote") {
    await refreshCCRemoteQuota();
    return;
  }
  if (agentKey === "cclaude") {
    await refreshClaudeQuota();
    return;
  }
  if (agentKey === "antigravity") {
    await refreshAgyQuota();
    return;
  }
  await refreshUsage();
}

function isCaptureInProgress(payload: AgentUsageData | null): boolean {
  if (!payload || payload.kind === "omp") return false;
  return Boolean(payload.data.in_progress);
}

function shouldAutoCaptureInitial(payload: AgentUsageData | null): boolean {
  if (!payload || payload.kind === "omp") return false;
  return payload.data.captured_at === 0 && payload.data.can_refresh && !payload.data.in_progress;
}

function cacheKey(agentKey: SupportedUsageAgent): string {
  return `${appPath("/")}::${agentKey}`;
}

/** Loads and refreshes usage/quota snapshots for the currently inspected submenu agent. */
export function useAgentUsageSnapshot(
  agentName: string | null | undefined,
  enabled: boolean,
  activeModel?: string,
): AgentUsageState & { refresh: () => Promise<void>; summary: AgentUsageHeaderSummary } {
  const { locale } = useI18n();
  const agentKey = supportsAgentUsage(agentName)
    ? (String(agentName).trim().toLowerCase() as SupportedUsageAgent)
    : null;

  const [payload, setPayload] = useState<AgentUsageData | null>(() => {
    if (!agentKey) return null;
    const hit = snapshotCache.get(cacheKey(agentKey));
    return hit && Date.now() - hit.fetchedAt < USAGE_CACHE_TTL_MS ? hit.payload : null;
  });
  const [loading, setLoading] = useState(false);
  const [triggering, setTriggering] = useState(false);
  const [error, setError] = useState("");
  const requestSeqRef = useRef(0);

  const loadSnapshot = useCallback(async (target: SupportedUsageAgent, seq: number): Promise<AgentUsageData | null> => {
    try {
      const next = await fetchPayloadForAgent(target);
      if (seq !== requestSeqRef.current) return null;
      snapshotCache.set(cacheKey(target), { payload: next, fetchedAt: Date.now() });
      setPayload(next);
      setError("");
      if (!isCaptureInProgress(next)) {
        setTriggering(false);
      }
      return next;
    } catch (err) {
      if (seq !== requestSeqRef.current) return null;
      setTriggering(false);
      setError(err instanceof Error ? err.message : String(err));
      return null;
    }
  }, []);

  const refresh = useCallback(async () => {
    if (!agentKey) return;
    const seq = requestSeqRef.current;
    setTriggering(true);
    setError("");
    try {
      await triggerRefreshForAgent(agentKey);
      const updated = await loadSnapshot(agentKey, seq);
      if (updated && !isCaptureInProgress(updated)) {
        setTriggering(false);
      }
    } catch (err) {
      if (seq !== requestSeqRef.current) return;
      setTriggering(false);
      setError(err instanceof Error ? err.message : String(err));
    }
  }, [agentKey, loadSnapshot]);

  useEffect(() => {
    const seq = ++requestSeqRef.current;
    setError("");
    setTriggering(false);
    if (!enabled || !agentKey) {
      setLoading(false);
      if (!agentKey) setPayload(null);
      return;
    }

    const key = cacheKey(agentKey);
    const cached = snapshotCache.get(key);
    const cacheFresh = cached && Date.now() - cached.fetchedAt < USAGE_CACHE_TTL_MS;
    if (cached) {
      setPayload(cached.payload);
      if (cacheFresh && !isCaptureInProgress(cached.payload)) {
        setLoading(false);
        return;
      }
    } else {
      setPayload(null);
    }

    setLoading(true);
    void loadSnapshot(agentKey, seq).then((loaded) => {
      if (seq !== requestSeqRef.current) return;
      setLoading(false);
      if (loaded && shouldAutoCaptureInitial(loaded) && !autoRefreshedOnce.has(key)) {
        autoRefreshedOnce.add(key);
        void refresh();
      }
    });
  }, [agentKey, enabled, loadSnapshot, refresh]);

  const inProgress = isCaptureInProgress(payload) || triggering;

  useEffect(() => {
    if (!enabled || !agentKey || !inProgress) return;
    const seq = requestSeqRef.current;
    const timer = window.setInterval(() => {
      void loadSnapshot(agentKey, seq);
    }, POLL_INTERVAL_MS);
    return () => window.clearInterval(timer);
  }, [agentKey, enabled, inProgress, loadSnapshot]);

  const summary = useMemo<AgentUsageHeaderSummary>(() => {
    if (!payload) return { text: "", tone: "normal" };
    if (payload.kind === "claude") {
      return summarizeClaudeQuota(payload.data);
    }
    if (payload.kind === "agy") {
      const weeklyPrefix = locale.toLowerCase().startsWith("zh") ? "周 " : "W ";
      return summarizeAgyQuota(payload.data, activeModel, weeklyPrefix);
    }
    return summarizeOmpOverview(payload.data);
  }, [activeModel, locale, payload]);

  return {
    agentKey,
    payload,
    loading,
    refreshing: inProgress,
    error,
    refresh,
    summary,
  };
}

function SmallRefreshIcon({ spinning }: { spinning: boolean }) {
  return (
    <svg
      width="11"
      height="11"
      viewBox="0 0 16 16"
      fill="none"
      aria-hidden="true"
      style={{
        display: "block",
        flexShrink: 0,
        animation: spinning ? "agent-refresh-spin 0.85s linear infinite" : undefined,
      }}
    >
      <path
        d="M13.5 8a5.5 5.5 0 1 1-1.61-3.89L13.5 5.5M13.5 2.5v3h-3"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

function UsageProgressRow({
  label,
  valueText,
  pct,
  color,
  exhausted = false,
  subtitle,
  subtitleDanger = false,
}: {
  label: string;
  valueText: string;
  pct: number;
  color: string;
  exhausted?: boolean;
  subtitle?: string;
  subtitleDanger?: boolean;
}) {
  const clamped = Math.max(0, Math.min(100, Number.isFinite(pct) ? pct : 0));
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: "3px" }}>
      <div style={{ display: "flex", alignItems: "baseline", justifyContent: "space-between", gap: "6px", fontSize: "11px" }}>
        <span style={{ color: "var(--text-primary)", fontWeight: 500, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }} title={label}>
          {label}
        </span>
        <span style={{ color: exhausted ? "#dc2626" : "var(--text-primary)", fontWeight: 600, fontVariantNumeric: "tabular-nums", whiteSpace: "nowrap", flexShrink: 0 }}>
          {valueText}
        </span>
      </div>
      <div
        style={{
          height: "6px",
          borderRadius: "999px",
          background: exhausted ? "rgba(220, 38, 38, 0.16)" : "rgba(148, 163, 184, 0.22)",
          overflow: "hidden",
        }}
      >
        <div
          style={{
            width: `${clamped}%`,
            height: "100%",
            background: color,
            borderRadius: "999px",
            transition: "width 0.25s ease",
          }}
        />
      </div>
      {subtitle ? (
        <div style={{ fontSize: "10px", color: subtitleDanger ? "#dc2626" : "var(--text-secondary)", lineHeight: 1.3 }}>
          {subtitle}
        </div>
      ) : null}
    </div>
  );
}

function windowLabelKey(key: string, t: ReturnType<typeof useI18n>["t"]): string {
  switch (key) {
    case "five_hour":
      return t("agent.usageFiveHour");
    case "seven_day":
      return t("agent.usageSevenDay");
    case "seven_day_opus":
      return "Opus 7d";
    case "seven_day_sonnet":
      return "Sonnet 7d";
    default:
      return key;
  }
}

export function AgentUsagePanel({
  activeModel,
  state,
}: {
  activeModel?: string;
  state: AgentUsageState & { refresh: () => Promise<void> };
}) {
  const { t, formatTime } = useI18n();
  const { payload, loading, refreshing, error, refresh } = state;

  const canManualRefresh =
    payload?.kind === "claude"
      ? payload.data.can_refresh
      : payload?.kind === "agy"
        ? payload.data.can_refresh
        : true;

  const headerMeta = useMemo(() => {
    if (!payload) return "";
    if (payload.kind === "claude") {
      const plan = String(payload.data.plan || "").trim();
      const timeText = payload.data.captured_at ? formatTime(payload.data.captured_at) : "";
      return [plan, timeText ? t("agent.usageUpdatedAt", { time: timeText }) : ""].filter(Boolean).join(" · ");
    }
    if (payload.kind === "agy") {
      return payload.data.captured_at ? t("agent.usageUpdatedAt", { time: formatTime(payload.data.captured_at) }) : "";
    }
    const { cost, requests } = payload.data.overall;
    return t("agent.usage24hTotal", { cost: formatMoney(cost), count: requests });
  }, [formatTime, payload, t]);

  const upstreamError =
    error ||
    (payload && payload.kind !== "omp" ? String(payload.data.last_error || "").trim() : "");

  return (
    <div
      style={{
        padding: "6px 12px 10px",
        display: "flex",
        flexDirection: "column",
        gap: "8px",
        borderTop: "1px solid var(--menu-divider)",
      }}
    >
      <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: "6px" }}>
        <span
          style={{
            fontSize: "10px",
            color: "var(--text-secondary)",
            minWidth: 0,
            overflow: "hidden",
            textOverflow: "ellipsis",
            whiteSpace: "nowrap",
          }}
          title={headerMeta}
        >
          {headerMeta || (loading ? t("common.loading") : "")}
        </span>
        {canManualRefresh ? (
          <button
            type="button"
            disabled={refreshing || loading}
            onClick={(event) => {
              event.preventDefault();
              event.stopPropagation();
              void refresh();
            }}
            style={{
              display: "inline-flex",
              alignItems: "center",
              gap: "4px",
              height: "22px",
              padding: "0 7px",
              borderRadius: "6px",
              border: "1px solid var(--menu-divider)",
              background: "transparent",
              color: refreshing ? "var(--accent-color, #3b82f6)" : "var(--text-secondary)",
              fontSize: "10px",
              fontWeight: 600,
              cursor: refreshing ? "wait" : "pointer",
              flexShrink: 0,
              whiteSpace: "nowrap",
            }}
          >
            <SmallRefreshIcon spinning={refreshing || loading} />
            <span>{t(refreshing ? "agent.usageRefreshing" : "agent.usageRefresh")}</span>
          </button>
        ) : null}
      </div>

      {upstreamError ? (
        <div style={{ fontSize: "10px", color: "#dc2626", lineHeight: 1.35, wordBreak: "break-word" }}>
          {upstreamError}
        </div>
      ) : null}

      {!payload ? (
        loading ? null : (
          <div style={{ fontSize: "11px", color: "var(--text-secondary)" }}>
            {t("agent.usageEmpty")}
          </div>
        )
      ) : payload.kind === "claude" ? (
        payload.data.latest.length === 0 ? (
          <div style={{ fontSize: "11px", color: "var(--text-secondary)" }}>
            {t("agent.usageEmpty")}
          </div>
        ) : (
          <div style={{ display: "flex", flexDirection: "column", gap: "7px" }}>
            {payload.data.latest.map((win) => {
              const rem = claudeRemainingPercent(win.utilization);
              const exhausted = rem <= 0;
              const countdown = formatQuotaCountdown(win.resets_at_ms);
              const valueText = exhausted
                ? `${t("agent.usageExhausted")} · 0%`
                : t("agent.usageRemaining", { pct: formatRemainingPct(rem).replace(/%$/, "") });
              return (
                <UsageProgressRow
                  key={win.key}
                  label={windowLabelKey(win.key, t)}
                  valueText={valueText}
                  pct={rem}
                  color={quotaRemainingColor(rem)}
                  exhausted={exhausted}
                  subtitle={countdown ? t("agent.usageResetIn", { remaining: countdown }) : undefined}
                />
              );
            })}
          </div>
        )
      ) : payload.kind === "agy" ? (
        payload.data.latest.length === 0 ? (
          <div style={{ fontSize: "11px", color: "var(--text-secondary)" }}>
            {t("agent.usageEmpty")}
          </div>
        ) : (
          <div style={{ display: "flex", flexDirection: "column", gap: "9px" }}>
            {orderAgyGroupsForModel(payload.data.latest, activeModel).map((group) => {
              const groupTitle =
                group.key === "gemini"
                  ? t("usage.agy.group.gemini")
                  : group.key === "claude_gpt"
                    ? t("usage.agy.group.claude_gpt")
                    : group.label;
              const fiveRem = Math.max(0, Math.min(100, Number(group.five_hour_remaining ?? 0)));
              const weekRem = Math.max(0, Math.min(100, Number(group.weekly_remaining ?? 0)));
              const fiveCountdown = formatQuotaCountdown(group.five_hour_reset_at_ms) || group.five_hour_reset_text;
              const weekCountdown = formatQuotaCountdown(group.weekly_reset_at_ms) || group.weekly_reset_text;
              return (
                <div key={group.key} style={{ display: "flex", flexDirection: "column", gap: "6px" }}>
                  <div style={{ fontSize: "10px", fontWeight: 700, color: "var(--text-secondary)", textTransform: "uppercase", letterSpacing: "0.04em" }}>
                    {groupTitle}
                  </div>
                  <UsageProgressRow
                    label={t("agent.usageFiveHour")}
                    valueText={fiveRem <= 0 ? `${t("agent.usageExhausted")} · 0%` : formatRemainingPct(fiveRem)}
                    pct={fiveRem}
                    color={quotaRemainingColor(fiveRem)}
                    exhausted={fiveRem <= 0}
                    subtitle={fiveCountdown}
                  />
                  <UsageProgressRow
                    label={t("agent.usageWeekly")}
                    valueText={weekRem <= 0 ? `${t("agent.usageExhausted")} · 0%` : formatRemainingPct(weekRem)}
                    pct={weekRem}
                    color={quotaRemainingColor(weekRem)}
                    exhausted={weekRem <= 0}
                    subtitle={weekCountdown}
                  />
                </div>
              );
            })}
          </div>
        )
      ) : (
        <OmpProviderBars overview={payload.data} />
      )}
    </div>
  );
}

function OmpProviderBars({ overview }: { overview: UsageOverview }) {
  const { t } = useI18n();
  const rows = selectActiveOmpProviders(overview, 5);
  if (rows.length === 0) {
    return (
      <div style={{ fontSize: "11px", color: "var(--text-secondary)" }}>
        {t("agent.usageEmpty")}
      </div>
    );
  }
  const useCostScale = rows.some((row) => row.cost > 0);
  const maxMetric = Math.max(
    1e-9,
    ...rows.map((row) => (useCostScale ? row.cost : row.requests)),
  );
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: "7px" }}>
      {rows.map((row) => {
        const provider = row.provider || "unknown";
        const metric = useCostScale ? row.cost : row.requests;
        const pct = Math.max(4, Math.min(100, Math.round((metric / maxMetric) * 100)));
        const highError = row.requests >= 3 && row.error_rate >= 0.25;
        const color = highError
          ? row.error_rate >= 0.5 ? "#dc2626" : "#d97706"
          : "#3b82f6";
        const valueText =
          row.cost > 0
            ? `${formatMoney(row.cost)} · ${t("agent.usageCalls", { count: row.requests })}`
            : t("agent.usageCalls", { count: row.requests });
        const subtitle = highError
          ? t(row.error_rate >= 0.5 ? "usage.health.badgeFailing" : "usage.health.badgeDegraded", {
              rate: Math.round(row.error_rate * 100),
            })
          : undefined;
        return (
          <UsageProgressRow
            key={provider}
            label={provider}
            valueText={valueText}
            pct={pct}
            color={color}
            subtitle={subtitle}
            subtitleDanger={highError}
          />
        );
      })}
    </div>
  );
}
