import React, { useEffect, useMemo, useState } from "react";
import { useI18n } from "../../i18n";
import type { MessageKey } from "../../i18n/types";
import { refreshClaudeQuota, type ClaudeQuotaResponse, type ClaudeQuotaWindow } from "../../services/providerUsage";
import { UsageLineChart } from "./charts";

const BORDER_COLOR = "var(--panel-border, rgba(148, 163, 184, 0.28))";
const CLAUDE_COLOR = "#d97706";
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

const WINDOW_LABELS: Record<string, MessageKey> = {
  five_hour: "usage.claude.window.five_hour",
  seven_day: "usage.claude.window.seven_day",
  seven_day_opus: "usage.claude.window.seven_day_opus",
  seven_day_sonnet: "usage.claude.window.seven_day_sonnet",
};

/** Colour by how much is used: the API reports utilization, not remaining. */
function usedColor(pct: number): string {
  if (pct >= 80) return "#dc2626";
  if (pct >= 50) return "#f59e0b";
  return "#16a34a";
}

function formatRemaining(ms: number): string {
  const minutes = Math.max(0, Math.round(ms / 60000));
  const days = Math.floor(minutes / 1440);
  const hours = Math.floor((minutes % 1440) / 60);
  const mins = minutes % 60;
  if (days > 0) return `${days}d ${hours}h`;
  if (hours > 0) return `${hours}h ${mins}m`;
  return `${mins}m`;
}

export function ClaudeQuotaSection({
  quota,
  error,
  onReload,
  title,
  onRefresh,
}: {
  quota: ClaudeQuotaResponse | null;
  error?: string;
  onReload: () => Promise<void>;
  title?: string;
  onRefresh?: () => Promise<unknown>;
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
  }, [quota?.in_progress, onReload]);

  const handleRefresh = async () => {
    setRefreshError("");
    setTriggering(true);
    try {
      await (onRefresh ? onRefresh() : refreshClaudeQuota());
      await onReload();
    } catch (err) {
      setTriggering(false);
      setRefreshError(err instanceof Error ? err.message : String(err));
    }
  };

  const labels = useMemo(
    () => (quota?.history ?? []).map((pt) => formatDateTime(pt.timestamp)),
    [quota?.history, formatDateTime],
  );

  const series = useMemo(() => {
    const history = quota?.history ?? [];
    const out = [];
    if (history.some((pt) => pt.five_hour !== undefined)) {
      out.push({ label: t("usage.claude.window.five_hour"), color: CLAUDE_COLOR, points: history.map((pt) => pt.five_hour ?? 0) });
    }
    if (history.some((pt) => pt.seven_day !== undefined)) {
      out.push({ label: t("usage.claude.window.seven_day"), color: "#7c3aed", points: history.map((pt) => pt.seven_day ?? 0) });
    }
    return out;
  }, [quota?.history, t]);

  const latest = quota?.latest ?? [];
  if (!error && (!quota || (!quota.can_refresh && latest.length === 0))) {
    return null;
  }

  return (
    <section style={{ ...CARD, marginBottom: 16 }}>
      <div style={{ ...ROW, marginBottom: 10 }}>
        <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
          <h2 style={{ fontSize: 16, margin: 0 }}>{title || t("usage.claude.title")}</h2>
          {quota?.plan ? (
            <span
              style={{
                fontSize: 11,
                padding: "2px 8px",
                borderRadius: 999,
                background: "rgba(217, 119, 6, 0.16)",
                color: CLAUDE_COLOR,
                fontWeight: 600,
                textTransform: "capitalize",
              }}
            >
              {quota.plan}
            </span>
          ) : null}
          {quota?.captured_at ? (
            <span style={MUTED}>{t("usage.agy.capturedAt", { time: formatDateTime(quota.captured_at) })}</span>
          ) : null}
        </div>
        {quota?.can_refresh ? (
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

      {latest.length === 0 ? (
        <p style={{ ...MUTED, marginBottom: 12 }}>{t("usage.claude.notCaptured")}</p>
      ) : (
        <div style={{ display: "grid", gap: 12, gridTemplateColumns: "repeat(auto-fit, minmax(min(100%, 220px), 1fr))", marginBottom: 14 }}>
          {latest.map((win) => (
            <WindowCard key={win.key} win={win} />
          ))}
        </div>
      )}

      <div style={SUBCARD}>
        <h3 style={{ fontSize: 13, margin: "0 0 8px" }}>{t("usage.claude.chart")}</h3>
        <UsageLineChart labels={labels} series={series} maxValue={100} height={180} formatValue={(val) => `${Math.round(val)}%`} />
      </div>
    </section>
  );
}

function WindowCard({ win }: { win: ClaudeQuotaWindow }) {
  const { t, formatDateTime } = useI18n();
  const labelKey = WINDOW_LABELS[win.key];
  const used = Math.max(0, Math.min(100, Number.isFinite(win.utilization) ? win.utilization : 0));
  const resetsAt = win.resets_at_ms ?? 0;
  return (
    <div style={{ ...SUBCARD, display: "grid", gap: 6 }}>
      <div style={{ display: "flex", justifyContent: "space-between", fontSize: 13 }}>
        <span style={{ fontWeight: 600 }}>{labelKey ? t(labelKey) : win.key}</span>
        <span style={{ fontWeight: 600 }}>{t("usage.claude.used", { pct: used.toFixed(0) })}</span>
      </div>
      <div style={{ height: 8, borderRadius: 999, background: "rgba(148, 163, 184, 0.2)", overflow: "hidden" }}>
        <div style={{ width: `${used}%`, height: "100%", background: usedColor(used), borderRadius: 999 }} />
      </div>
      {resetsAt > 0 ? (
        <div style={MUTED}>
          {t("usage.claude.resetsAt", {
            time: formatDateTime(resetsAt),
            remaining: formatRemaining(resetsAt - Date.now()),
          })}
        </div>
      ) : null}
    </div>
  );
}
