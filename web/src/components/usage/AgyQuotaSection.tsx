import React, { useEffect, useMemo, useState } from "react";
import { useI18n } from "../../i18n";
import { refreshAgyQuota, type AgyQuotaGroup, type AgyQuotaResponse } from "../../services/providerUsage";
import { UsageLineChart, UsageStackedBars } from "./charts";
import { formatTokens } from "./format";

const BORDER_COLOR = "var(--panel-border, rgba(148, 163, 184, 0.28))";
const ACCENT_COLOR = "var(--accent-color, #2563eb)";
const DANGER_TEXT = "#ef4444";

const CARD: React.CSSProperties = {
  background: "var(--panel-bg, #ffffff)",
  border: `1px solid ${BORDER_COLOR}`,
  borderRadius: 12,
  padding: 16,
  color: "var(--text-primary, #0F172A)",
  minWidth: 0,
  boxSizing: "border-box",
};
const MUTED: React.CSSProperties = { color: "var(--text-secondary, #475569)", fontSize: 12 };
const ROW: React.CSSProperties = { display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8, flexWrap: "wrap" };
const SUBCARD: React.CSSProperties = {
  background: "var(--mindfs-code-bg, #f8fafc)",
  border: `1px solid ${BORDER_COLOR}`,
  borderRadius: 10,
  padding: 12,
  minWidth: 0,
  boxSizing: "border-box",
};

function bucketLabel(timestamp: number, bucket: "hour" | "day"): string {
  const date = new Date(timestamp);
  return bucket === "hour"
    ? `${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")} ${String(date.getHours()).padStart(2, "0")}:00`
    : `${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")}`;
}

function barColor(pct: number): string {
  if (pct <= 20) return "#dc2626";
  if (pct <= 50) return "#f59e0b";
  return "#16a34a";
}

function formatDelta(value: number): string {
  const sign = value > 0 ? "+" : "";
  return `${sign}${value.toFixed(2)} pp`;
}

export function AgyQuotaSection({
  quota,
  error,
  onReload,
}: {
  quota: AgyQuotaResponse | null;
  error?: string;
  onReload: () => Promise<void>;
}) {
  const { t, formatDateTime } = useI18n();
  const [refreshError, setRefreshError] = useState("");
  const [triggering, setTriggering] = useState(false);

  const inProgress = Boolean(quota?.in_progress || triggering);

  useEffect(() => {
    if (!quota?.in_progress) {
      setTriggering(false);
      return;
    }
    const timer = window.setInterval(() => {
      void onReload();
    }, 2500);
    return () => window.clearInterval(timer);
  }, [quota?.in_progress, quota?.captured_at, quota?.last_error, onReload]);

  const handleRefresh = async () => {
    setRefreshError("");
    setTriggering(true);
    try {
      const res = await refreshAgyQuota();
      await onReload();
      if (!res.in_progress) {
        setTriggering(false);
      }
    } catch (err) {
      setTriggering(false);
      setRefreshError(err instanceof Error ? err.message : String(err));
    }
  };

  const quotaLabels = useMemo(
    () => (quota?.history ?? []).map((pt) => formatDateTime(pt.timestamp)),
    [quota?.history, formatDateTime],
  );

  const quotaSeries = useMemo(() => {
    const history = quota?.history ?? [];
    if (history.length === 0) return [];
    const series = [];
    if (history.some((pt) => pt.gemini_weekly !== undefined)) {
      series.push({
        label: t("usage.agy.geminiWeekly"),
        color: "#2563eb",
        points: history.map((pt) => pt.gemini_weekly ?? 0),
      });
    }
    if (history.some((pt) => pt.gemini_five_hour !== undefined)) {
      series.push({
        label: t("usage.agy.gemini5h"),
        color: "#0891b2",
        points: history.map((pt) => pt.gemini_five_hour ?? 0),
      });
    }
    if (history.some((pt) => pt.claude_gpt_weekly !== undefined)) {
      series.push({
        label: t("usage.agy.claudeWeekly"),
        color: "#a855f7",
        points: history.map((pt) => pt.claude_gpt_weekly ?? 0),
      });
    }
    if (history.some((pt) => pt.claude_gpt_five_hour !== undefined)) {
      series.push({
        label: t("usage.agy.claude5h"),
        color: "#16a34a",
        points: history.map((pt) => pt.claude_gpt_five_hour ?? 0),
      });
    }
    return series;
  }, [quota?.history, t]);

  const tokenLabels = useMemo(
    () => (quota ? quota.token_series.map((pt) => bucketLabel(pt.timestamp, quota.bucket)) : []),
    [quota],
  );

  if (!quota && !error) {
    return null;
  }

  const latest = quota?.latest ?? [];
  const summary = quota?.summary;
  const hasAnyAgyData = latest.length > 0 || (summary?.requests ?? 0) > 0 || Boolean(quota?.can_refresh);
  if (!hasAnyAgyData && !error) {
    return null;
  }

  return (
    <section style={{ ...CARD, marginBottom: 16 }}>
      <div style={{ ...ROW, marginBottom: 10 }}>
        <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
          <h2 style={{ fontSize: 16, margin: 0 }}>{t("usage.agy.title")}</h2>
          <span
            style={{
              fontSize: 11,
              padding: "2px 8px",
              borderRadius: 999,
              background: "rgba(59, 130, 246, 0.16)",
              color: ACCENT_COLOR,
              fontWeight: 600,
            }}
          >
            {t("usage.agy.planBadge")}
          </span>
          {quota?.captured_at ? (
            <span style={MUTED}>{t("usage.agy.capturedAt", { time: formatDateTime(quota.captured_at) })}</span>
          ) : null}
        </div>
        {quota ? (
          <button
            type="button"
            onClick={() => void handleRefresh()}
            disabled={inProgress}
            style={{
              padding: "5px 12px",
              borderRadius: 8,
              border: `1px solid ${BORDER_COLOR}`,
              background: "var(--mindfs-code-bg, #f8fafc)",
              color: "var(--text-primary, #0F172A)",
              cursor: inProgress ? "wait" : "pointer",
              fontSize: 12,
            }}
          >
            {inProgress ? t("usage.agy.refreshing") : t("usage.agy.refresh")}
          </button>
        ) : null}
      </div>

      {error || refreshError || quota?.last_error ? (
        <p style={{ ...MUTED, color: DANGER_TEXT, marginTop: 0, marginBottom: 8 }}>
          {error || refreshError || quota?.last_error}
        </p>
      ) : null}

      {summary ? (
        <div style={{ ...MUTED, marginBottom: 12, display: "flex", gap: 12, flexWrap: "wrap" }}>
          <span>
            {t("usage.agy.windowStats", {
              requests: formatTokens(summary.requests),
              errors: summary.errors,
              input: formatTokens(summary.tokens.input),
              cached: formatTokens(summary.tokens.cache_read),
              output: formatTokens(summary.tokens.output),
            })}
          </span>
          {summary.gemini_weekly_delta !== undefined ? (
            <span>{t("usage.agy.weeklyDelta", { delta: formatDelta(summary.gemini_weekly_delta) })}</span>
          ) : null}
          {summary.claude_gpt_weekly_delta !== undefined ? (
            <span>{t("usage.agy.claudeWeeklyDelta", { delta: formatDelta(summary.claude_gpt_weekly_delta) })}</span>
          ) : null}
        </div>
      ) : null}

      {latest.length === 0 ? (
        <p style={{ ...MUTED, marginBottom: 12 }}>{t("usage.agy.notCaptured")}</p>
      ) : (
        <div style={{ display: "grid", gap: 12, gridTemplateColumns: "repeat(auto-fit, minmax(min(100%, 260px), 1fr))", marginBottom: 14 }}>
          {latest.map((group) => (
            <QuotaGroupCard key={group.key} group={group} />
          ))}
        </div>
      )}

      <div style={{ display: "grid", gap: 12, gridTemplateColumns: "repeat(auto-fit, minmax(min(100%, 280px), 1fr))" }}>
        <div style={SUBCARD}>
          <h3 style={{ fontSize: 13, margin: "0 0 8px" }}>{t("usage.agy.quotaChart")}</h3>
          <UsageLineChart
            labels={quotaLabels}
            series={quotaSeries}
            maxValue={100}
            height={180}
            formatValue={(val) => `${Math.round(val)}%`}
          />
        </div>
        <div style={SUBCARD}>
          <h3 style={{ fontSize: 13, margin: "0 0 8px" }}>{t("usage.agy.tokenChart")}</h3>
          <UsageStackedBars
            labels={tokenLabels}
            stacks={[
              { label: t("usage.tokens.input"), color: "#2563eb", values: (quota?.token_series ?? []).map((pt) => pt.tokens.input) },
              { label: t("usage.tokens.cacheRead"), color: "#16a34a", values: (quota?.token_series ?? []).map((pt) => pt.tokens.cache_read) },
              { label: t("usage.tokens.output"), color: "#f59e0b", values: (quota?.token_series ?? []).map((pt) => pt.tokens.output) },
            ]}
            height={180}
            formatValue={formatTokens}
          />
        </div>
      </div>
    </section>
  );
}

function QuotaGroupCard({ group }: { group: AgyQuotaGroup }) {
  const { t } = useI18n();
  const title =
    group.key === "gemini"
      ? t("usage.agy.group.gemini")
      : group.key === "claude_gpt"
        ? t("usage.agy.group.claude_gpt")
        : group.label;

  return (
    <div style={{ ...SUBCARD, display: "grid", gap: 8 }}>
      <div>
        <div style={{ fontSize: 14, fontWeight: 600 }}>{title}</div>
        {group.models ? <div style={{ ...MUTED, marginTop: 2 }}>{group.models}</div> : null}
      </div>
      <QuotaMeter label={t("usage.agy.weekly")} pct={group.weekly_remaining} resetText={group.weekly_reset_text} />
      <QuotaMeter label={t("usage.agy.fiveHour")} pct={group.five_hour_remaining} resetText={group.five_hour_reset_text} />
    </div>
  );
}

function QuotaMeter({ label, pct, resetText }: { label: string; pct: number; resetText: string }) {
  const clamped = Math.max(0, Math.min(100, Number.isFinite(pct) ? pct : 0));
  const color = barColor(clamped);
  return (
    <div style={{ display: "grid", gap: 4 }}>
      <div style={{ display: "flex", justifyContent: "space-between", fontSize: 12 }}>
        <span>{label}</span>
        <span style={{ fontWeight: 600 }}>{clamped.toFixed(2)}%</span>
      </div>
      <div style={{ height: 8, borderRadius: 999, background: "rgba(148, 163, 184, 0.2)", overflow: "hidden" }}>
        <div style={{ width: `${clamped}%`, height: "100%", background: color, borderRadius: 999 }} />
      </div>
      {resetText ? <div style={MUTED}>{resetText}</div> : null}
    </div>
  );
}
