import React, { useEffect, useMemo, useState } from "react";
import { useI18n } from "../../i18n";
import {
  applyCompactionThreshold,
  isLocalDesktopLoopback,
  type CompactionModelAdvice,
} from "../../services/providerUsage";
import { formatMoney, formatPercent, formatTokens } from "./format";

type ApplyToast = { kind: "success" | "error"; text: string };

const VISIBLE = 6;
const VIEW_WIDTH = 360;
const VIEW_HEIGHT = 120;
const PAD = { left: 10, right: 10, top: 26, bottom: 22 };
const LABEL_GAP = 48;
const BORDER_COLOR = "var(--panel-border, rgba(148, 163, 184, 0.28))";
const WORSE = "#ef4444";
const BETTER = "#22c55e";
const MUTED: React.CSSProperties = { color: "var(--text-secondary, #475569)", fontSize: 12 };
const CARD: React.CSSProperties = {
  background: "var(--panel-bg, #ffffff)",
  border: `1px solid ${BORDER_COLOR}`,
  borderRadius: 12,
  padding: 16,
  color: "var(--text-primary, #0F172A)",
  display: "grid",
  gap: 10,
  alignContent: "start",
  minWidth: 0,
  boxSizing: "border-box",
};
const BUTTON_STYLE: React.CSSProperties = {
  padding: "4px 10px",
  borderRadius: 6,
  border: `1px solid ${BORDER_COLOR}`,
  background: "var(--mindfs-code-bg, #f8fafc)",
  color: "var(--text-primary, #0F172A)",
  cursor: "pointer",
};

function AdviceCurve({ item }: { item: CompactionModelAdvice }): React.JSX.Element | null {
  const { t } = useI18n();
  const points = item.curve;
  if (points.length < 2) return null;
  // Overhead of the current trigger over the best one, from the per-call costs.
  const current = item.current_trigger > 0 && item.best_cost_per_call > 0
    ? Math.max(0, item.current_cost_per_call / item.best_cost_per_call - 1)
    : null;
  const minX = Math.min(points[0].trigger, item.current_trigger > 0 ? item.current_trigger : Infinity);
  const maxX = Math.max(points[points.length - 1].trigger, item.current_trigger);
  // Low triggers cost many times the best; capping the axis keeps the valley
  // around the current and best triggers readable.
  const topY = Math.max(0.1, (current ?? 0) * 2);
  const plotWidth = VIEW_WIDTH - PAD.left - PAD.right;
  const plotHeight = VIEW_HEIGHT - PAD.top - PAD.bottom;
  const xAt = (trigger: number) => PAD.left + (plotWidth * (trigger - minX)) / Math.max(1, maxX - minX);
  const yAt = (overhead: number) => PAD.top + plotHeight * (1 - Math.min(1, overhead / topY));
  const path = points.map((point) => `${xAt(point.trigger).toFixed(1)},${yAt(point.overhead).toFixed(1)}`).join(" ");
  const baseline = yAt(0);
  const bestX = xAt(item.best_trigger);
  const currentX = item.current_trigger > 0 ? xAt(item.current_trigger) : null;
  const anchorFor = (x: number) => (x < PAD.left + 24 ? "start" : x > VIEW_WIDTH - PAD.right - 24 ? "end" : "middle");
  const labelY = VIEW_HEIGHT - 6;

  return (
    <svg viewBox={`0 0 ${VIEW_WIDTH} ${VIEW_HEIGHT}`} width="100%" role="img" aria-label={t("usage.compaction.curveLabel")} style={{ display: "block", overflow: "visible" }}>
      <line x1={PAD.left} x2={VIEW_WIDTH - PAD.right} y1={baseline} y2={baseline} stroke={BETTER} strokeDasharray="3 3" strokeOpacity={0.6} />
      <polyline points={path} fill="none" stroke={WORSE} strokeWidth={2} strokeLinejoin="round" strokeLinecap="round" />
      {bestX - PAD.left > LABEL_GAP ? (
        <text x={PAD.left} y={labelY} fontSize={10} fill="var(--text-secondary, #888)" textAnchor="start">
          {formatTokens(minX)}
        </text>
      ) : null}
      {VIEW_WIDTH - PAD.right - bestX > LABEL_GAP ? (
        <text x={VIEW_WIDTH - PAD.right} y={labelY} fontSize={10} fill="var(--text-secondary, #888)" textAnchor="end">
          {formatTokens(maxX)}
        </text>
      ) : null}
      {currentX !== null && current !== null && current > 0.0005 ? (
        <g>
          <circle cx={currentX} cy={yAt(current)} r={7} fill={WORSE} fillOpacity={0.2} />
          <circle cx={currentX} cy={yAt(current)} r={4} fill={WORSE} stroke="#fff" strokeWidth={1.2} />
          <text x={currentX} y={Math.max(11, yAt(current) - 10)} fontSize={11} fontWeight={700} fill={WORSE} textAnchor={anchorFor(currentX)}>
            {t("usage.compaction.nowMark", { value: formatPercent(current, 0) })}
          </text>
        </g>
      ) : null}
      <g>
        <circle cx={bestX} cy={baseline} r={7} fill={BETTER} fillOpacity={0.2} />
        <circle cx={bestX} cy={baseline} r={4} fill={BETTER} stroke="#fff" strokeWidth={1.2} />
        <text x={bestX} y={baseline - 10} fontSize={11} fontWeight={700} fill={BETTER} textAnchor={anchorFor(bestX)}>
          {t("usage.compaction.bestMark")}
        </text>
        <text x={bestX} y={labelY} fontSize={10} fill={BETTER} textAnchor={anchorFor(bestX)}>
          {formatTokens(item.best_trigger)}
        </text>
      </g>
    </svg>
  );
}

function AdviceCard({
  item,
  canApply,
  onToast,
}: {
  item: CompactionModelAdvice;
  canApply: boolean;
  onToast: (toast: ApplyToast) => void;
}): React.JSX.Element {
  const { t } = useI18n();
  const [copied, setCopied] = useState(false);
  const [applyState, setApplyState] = useState<"idle" | "applying" | "applied">("idle");
  const [appliedThreshold, setAppliedThreshold] = useState("");
  const keep = !item.suggested_entry;
  const modelKey = `${item.provider}/${item.model}`;
  const configLine = keep ? "" : `"${modelKey}": ${item.suggested_entry}`;
  const isApplied = applyState === "applied" && appliedThreshold === item.suggested_entry;
  const source = item.current_trigger <= 0
    ? t("usage.compaction.sourceUnknown")
    : item.current_observed
      ? t("usage.compaction.sourceObserved", { count: item.compactions })
      : item.config_key
        ? t("usage.compaction.sourceConfig", {
          key: item.config_key,
          value: item.config_value ?? "",
          trigger: formatTokens(item.current_trigger),
        })
        : t("usage.compaction.sourceDefault");
  const saved = item.period_saved_cost !== null && item.period_saved_cost !== undefined
    ? formatMoney(item.period_saved_cost)
    : t("usage.compaction.savedTokens", { tokens: formatTokens(item.period_saved_tokens) });

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(configLine);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1500);
    } catch {
      setCopied(false);
    }
  };

  const apply = async () => {
    if (!canApply || keep || applyState === "applying" || isApplied) return;
    setApplyState("applying");
    try {
      await applyCompactionThreshold(modelKey, item.suggested_entry);
      setApplyState("applied");
      setAppliedThreshold(item.suggested_entry);
      onToast({
        kind: "success",
        text: t("usage.compaction.applySuccess", { model: modelKey, threshold: item.suggested_entry }),
      });
    } catch (err) {
      setApplyState("idle");
      const message = err instanceof Error ? err.message : String(err || "unknown error");
      onToast({
        kind: "error",
        text: t("usage.compaction.applyFailed", { error: message }),
      });
    }
  };

  return (
    <article style={CARD}>
      <header style={{ display: "flex", justifyContent: "space-between", gap: 8, alignItems: "flex-start" }}>
        <div style={{ minWidth: 0 }}>
          <b style={{ fontSize: 15, wordBreak: "break-all" }}>
            {item.provider}/{item.model}
          </b>
          <div style={MUTED}>{t("usage.compaction.calls", { requests: item.requests, conversations: item.conversations })}</div>
        </div>
        <span
          style={{
            flexShrink: 0,
            padding: "3px 10px",
            borderRadius: 999,
            fontSize: 13,
            fontWeight: 700,
            color: BETTER,
            background: "rgba(74, 222, 128, 0.14)",
          }}
        >
          {item.saving_ratio > 0.0005
            ? t("usage.compaction.badge", { value: formatPercent(item.saving_ratio, 0) })
            : item.current_trigger > 0
              ? t("usage.compaction.badgeKeep")
              : t("usage.compaction.badgeUnknown")}
        </span>
      </header>

      <div style={MUTED}>{source}</div>

      <div style={{ display: "flex", alignItems: "flex-end", gap: 14 }}>
        <div>
          <div style={{ ...MUTED, fontWeight: 600 }}>{t("usage.compaction.now")}</div>
          <div style={{ fontSize: 24, fontWeight: 700, textDecoration: keep ? "none" : "line-through", opacity: keep ? 1 : 0.6 }}>
            {item.current_trigger > 0 ? formatTokens(item.current_trigger) : "—"}
          </div>
        </div>
        {keep ? null : (
          <>
            <div style={{ fontSize: 20, paddingBottom: 4, opacity: 0.6 }}>→</div>
            <div>
              <div style={{ ...MUTED, fontWeight: 600 }}>{t("usage.compaction.best")}</div>
              <div style={{ fontSize: 24, fontWeight: 700, color: BETTER }}>{formatTokens(item.best_trigger)}</div>
            </div>
          </>
        )}
      </div>

      <AdviceCurve item={item} />

      <p style={{ margin: 0, fontSize: 13, lineHeight: 1.6 }}>
        {t("usage.compaction.explain", {
          growth: formatTokens(item.growth_per_call),
          residual: formatTokens(item.residual_tokens),
          count: item.compactions,
        })}
        {item.reread_tokens > 0 ? ` ${t("usage.compaction.reread", { reread: formatTokens(item.reread_tokens) })}` : ""}
        {item.estimate_pooled ? ` ${t("usage.compaction.pooled")}` : ""}
        {item.context_window > 0 ? "" : ` ${t("usage.compaction.windowUnknown", { max: formatTokens(item.max_context) })}`}
      </p>
      <p style={{ ...MUTED, margin: 0, lineHeight: 1.5 }}>{t("usage.compaction.disclaimer")}</p>

      {configLine ? (
        <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
          <code
            style={{
              flex: "1 1 200px",
              fontSize: 12,
              padding: "6px 8px",
              borderRadius: 6,
              background: "var(--mindfs-code-bg, rgba(148, 163, 184, 0.12))",
              wordBreak: "break-all",
            }}
            title={t("usage.compaction.configHint")}
          >
            {configLine}
          </code>
          <button type="button" onClick={() => void copy()} style={BUTTON_STYLE}>
            {copied ? t("usage.compaction.copied") : t("usage.compaction.copy")}
          </button>
          {canApply ? (
            <button
              type="button"
              onClick={() => void apply()}
              disabled={applyState === "applying" || isApplied}
              style={{
                ...BUTTON_STYLE,
                borderColor: isApplied ? "rgba(34, 197, 94, 0.45)" : "var(--accent-color, #2563eb)",
                background: isApplied ? "rgba(34, 197, 94, 0.14)" : "var(--accent-color, #2563eb)",
                color: isApplied ? "#15803d" : "#ffffff",
                fontWeight: 600,
                cursor: applyState === "applying" || isApplied ? "default" : "pointer",
                opacity: applyState === "applying" ? 0.75 : 1,
              }}
            >
              {applyState === "applying"
                ? t("usage.compaction.applying")
                : isApplied
                  ? t("usage.compaction.applied")
                  : t("usage.compaction.apply")}
            </button>
          ) : null}
        </div>
      ) : null}

      {item.saving_ratio > 0.0005 ? (
        <div
          style={{
            justifySelf: "start",
            display: "flex",
            alignItems: "center",
            gap: 8,
            padding: "5px 12px",
            borderRadius: 999,
            background: "var(--mindfs-code-bg, rgba(148, 163, 184, 0.12))",
            fontSize: 14,
            fontWeight: 600,
          }}
        >
          <span style={{ width: 8, height: 8, borderRadius: 999, background: "var(--accent-color, #2563eb)" }} />
          {t("usage.compaction.saved", { value: formatPercent(item.saving_ratio, 0), saved })}
        </div>
      ) : null}
    </article>
  );
}

export function CompactionAdviceSection({
  models,
  loading,
  error,
}: {
  models: CompactionModelAdvice[];
  loading: boolean;
  error: string;
}): React.JSX.Element {
  const { t } = useI18n();
  const [expanded, setExpanded] = useState(false);
  const [toast, setToast] = useState<ApplyToast | null>(null);
  const canApply = useMemo(() => isLocalDesktopLoopback(), []);
  const shown = expanded ? models : models.slice(0, VISIBLE);

  useEffect(() => {
    if (!toast) return;
    const timer = window.setTimeout(() => setToast(null), toast.kind === "error" ? 5000 : 3500);
    return () => window.clearTimeout(timer);
  }, [toast]);

  return (
    <section style={{ ...CARD, display: "block", marginBottom: 16 }}>
      {toast ? (
        <div
          role={toast.kind === "error" ? "alert" : "status"}
          onClick={() => setToast(null)}
          style={{
            position: "fixed",
            right: 20,
            bottom: 20,
            zIndex: 10001,
            maxWidth: "min(420px, calc(100vw - 40px))",
            padding: "10px 14px",
            borderRadius: 10,
            fontSize: 13,
            fontWeight: 600,
            lineHeight: 1.45,
            color: "#ffffff",
            background: toast.kind === "error" ? "rgba(220, 38, 38, 0.96)" : "rgba(22, 163, 74, 0.96)",
            boxShadow: "0 10px 28px rgba(15, 23, 42, 0.25)",
            cursor: "pointer",
            wordBreak: "break-word",
          }}
        >
          {toast.text}
        </div>
      ) : null}
      <div style={{ display: "flex", justifyContent: "space-between", alignItems: "baseline", gap: 8, marginBottom: 4, flexWrap: "wrap" }}>
        <h2 style={{ fontSize: 16, margin: 0 }}>{t("usage.compaction.title")}</h2>
        {models.length > VISIBLE ? (
          <button type="button" onClick={() => setExpanded((value) => !value)} style={BUTTON_STYLE}>
            {expanded ? t("usage.compaction.collapse") : t("usage.compaction.expand", { count: models.length })}
          </button>
        ) : null}
      </div>
      <p style={{ ...MUTED, margin: "0 0 12px" }}>{t("usage.compaction.subtitle")}</p>
      {error ? (
        <p role="alert" style={{ ...MUTED, color: WORSE }}>
          {t("usage.loadFailed")}: {error}
        </p>
      ) : models.length === 0 ? (
        <p style={MUTED}>{loading ? t("common.loading") : t("usage.compaction.empty")}</p>
      ) : (
        <div style={{ display: "grid", gap: 12, gridTemplateColumns: "repeat(auto-fill, minmax(min(100%, 280px), 1fr))" }}>
          {shown.map((item) => (
            <AdviceCard key={`${item.provider}/${item.model}`} item={item} canApply={canApply} onToast={setToast} />
          ))}
        </div>
      )}
    </section>
  );
}
