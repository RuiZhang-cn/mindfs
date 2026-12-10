import React, { useCallback, useEffect, useMemo, useState } from "react";
import { useI18n } from "../i18n";
import {
  fetchAgyQuota,
  fetchCCRemoteQuota,
  fetchClaudeQuota,
  fetchCompactionAdvice,
  fetchUsageMeta,
  fetchUsageOverview,
  refreshCCRemoteQuota,
  type AgyQuotaResponse,
  type ClaudeQuotaResponse,
  type CompactionModelAdvice,
  fetchUsageRequests,
  refreshUsage,
  type UsageBalance,
  type UsageGroupStat,
  type UsageMeta,
  type UsageOverview,
  type UsageRequest,
  type UsageSubscriptionUsage,
  type UsageSortKey,
  type UsageStatusFilter,
  type UsageWindow,
} from "../services/providerUsage";
import { sessionPageURL } from "../services/usagePage";
import { sortProviderGroups, unrankableReason } from "../services/usageSort";
import type { MessageKey } from "../i18n/types";
import { AgyQuotaSection } from "./usage/AgyQuotaSection";
import { ClaudeQuotaSection } from "./usage/ClaudeQuotaSection";
import { UsageDonut, UsageLineChart, UsageStackedBars } from "./usage/charts";
import { CompactionAdviceSection } from "./usage/CompactionAdvice";
import { SessionsTab } from "./usage/SessionsTab";
import {
  formatDuration,
  formatMoney,
  formatPercent,
  formatSubscriptionCost,
  formatThroughput,
  formatTokens,
} from "./usage/format";

const WINDOWS = [
  { id: "24h", label: "usage.window.24h" },
  { id: "7d", label: "usage.window.7d" },
  { id: "30d", label: "usage.window.30d" },
] as const satisfies ReadonlyArray<{ id: UsageWindow; label: MessageKey }>;

const STATUS_FILTERS = [
  { id: "", label: "usage.requests.filterAll" },
  { id: "error", label: "usage.requests.filter.error" },
  { id: "timeout", label: "usage.requests.filter.timeout" },
  { id: "unpriced", label: "usage.requests.filter.unpriced" },
] as const satisfies ReadonlyArray<{ id: UsageStatusFilter; label: MessageKey }>;

const SORT_KEYS = [
  { id: "fastest", label: "usage.sort.fastest" },
  { id: "cheapest", label: "usage.sort.cheapest" },
  { id: "stable", label: "usage.sort.stable" },
  { id: "cache", label: "usage.sort.cache" },
  { id: "cost", label: "usage.sort.cost" },
  { id: "requests", label: "usage.sort.requests" },
] as const satisfies ReadonlyArray<{ id: UsageSortKey; label: MessageKey }>;

const BORDER_COLOR = "var(--panel-border, rgba(148, 163, 184, 0.28))";
const DIVIDER_COLOR = "var(--menu-divider, rgba(148, 163, 184, 0.16))";
const ACCENT_BG = "var(--accent-color, #2563eb)";
const DANGER_TEXT = "#ef4444";
const WARNING_TEXT = "#f59e0b";

const CARD: React.CSSProperties = {
  background: "var(--panel-bg, #ffffff)",
  border: `1px solid ${BORDER_COLOR}`,
  borderRadius: 12,
  padding: 16,
  minWidth: 0,
  boxSizing: "border-box",
};
const MUTED: React.CSSProperties = { color: "var(--text-secondary, #475569)", fontSize: 12 };
const LABEL: React.CSSProperties = { ...MUTED, textTransform: "uppercase", letterSpacing: 0.4 };
const VALUE: React.CSSProperties = { fontSize: 24, fontWeight: 600, lineHeight: 1.2, marginTop: 6 };
const ROW: React.CSSProperties = { display: "flex", alignItems: "baseline", justifyContent: "space-between", gap: 8, flexWrap: "wrap" };
const CONTROL_STYLE: React.CSSProperties = {
  padding: "6px 12px",
  borderRadius: 8,
  border: `1px solid ${BORDER_COLOR}`,
  background: "var(--panel-bg, #ffffff)",
  color: "var(--text-primary, #0F172A)",
  cursor: "pointer",
};
const SELECT_STYLE: React.CSSProperties = {
  padding: "4px 8px",
  borderRadius: 6,
  border: `1px solid ${BORDER_COLOR}`,
  background: "var(--mindfs-code-bg, #f8fafc)",
  color: "var(--text-primary, #0F172A)",
};

function bucketLabel(timestamp: number, bucket: "hour" | "day"): string {
  const date = new Date(timestamp);
  return bucket === "hour"
    ? `${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")} ${String(date.getHours()).padStart(2, "0")}:00`
    : `${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")}`;
}

function statusTone(request: UsageRequest): string {
  if (request.stop_reason === "error") return DANGER_TEXT;
  if (request.unpriced) return WARNING_TEXT;
  return "var(--text-primary, #0F172A)";
}

export function ProviderUsagePage() {
  const { t, formatDateTime } = useI18n();
  const [tab, setTab] = useState<"overview" | "sessions">("overview");
  const [range, setRange] = useState<UsageWindow>("7d");
  const [sortKey, setSortKey] = useState<UsageSortKey>("cost");
  const [overview, setOverview] = useState<UsageOverview | null>(null);
  const [meta, setMeta] = useState<UsageMeta | null>(null);
  const [agyQuota, setAgyQuota] = useState<AgyQuotaResponse | null>(null);
  const [agyQuotaError, setAgyQuotaError] = useState("");
  const [claudeQuota, setClaudeQuota] = useState<ClaudeQuotaResponse | null>(null);
  const [claudeQuotaError, setClaudeQuotaError] = useState("");
  const [ccRemoteQuota, setCCRemoteQuota] = useState<ClaudeQuotaResponse | null>(null);
  const [ccRemoteQuotaError, setCCRemoteQuotaError] = useState("");
  const [requests, setRequests] = useState<UsageRequest[]>([]);
  const [cursor, setCursor] = useState("");
  const [status, setStatus] = useState<UsageStatusFilter>("");
  const [selected, setSelected] = useState<UsageRequest | null>(null);
  const [loading, setLoading] = useState(false);
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");
  const [advice, setAdvice] = useState<CompactionModelAdvice[]>([]);
  const [adviceError, setAdviceError] = useState("");
  const [refreshToken, setRefreshToken] = useState(0);

  // Loaded on its own so a failing advice query never blanks the dashboard.
  const loadAdvice = useCallback(async () => {
    setAdviceError("");
    try {
      const next = await fetchCompactionAdvice({ window: range });
      setAdvice(next.models);
    } catch (err) {
      setAdvice([]);
      setAdviceError(err instanceof Error ? err.message : String(err));
    }
  }, [range]);

  const loadAgyQuota = useCallback(async () => {
    setAgyQuotaError("");
    try {
      const next = await fetchAgyQuota({ window: range });
      setAgyQuota(next);
    } catch (err) {
      setAgyQuotaError(err instanceof Error ? err.message : String(err));
    }
  }, [range]);

  const loadClaudeQuota = useCallback(async () => {
    setClaudeQuotaError("");
    try {
      setClaudeQuota(await fetchClaudeQuota({ window: range }));
    } catch (err) {
      setClaudeQuotaError(err instanceof Error ? err.message : String(err));
    }
  }, [range]);

  const loadCCRemoteQuota = useCallback(async () => {
    setCCRemoteQuotaError("");
    try {
      setCCRemoteQuota(await fetchCCRemoteQuota({ window: range }));
    } catch (err) {
      setCCRemoteQuotaError(err instanceof Error ? err.message : String(err));
    }
  }, [range]);

  const loadOverview = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const [next, nextMeta] = await Promise.all([fetchUsageOverview({ window: range }), fetchUsageMeta()]);
      setOverview(next);
      setMeta(nextMeta);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [range]);

  const loadRequests = useCallback(
    async (options: { append: boolean; nextStatus: UsageStatusFilter }) => {
      try {
        const page = await fetchUsageRequests({
          query: { window: range },
          status: options.nextStatus,
          limit: 50,
          cursor: options.append ? cursor : "",
        });
        setRequests((prev) => (options.append ? [...prev, ...page.requests] : page.requests));
        setCursor(page.next_cursor || "");
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      }
    },
    [cursor, range],
  );

  useEffect(() => {
    void loadOverview();
    void loadAdvice();
    void loadAgyQuota();
    void loadClaudeQuota();
    void loadCCRemoteQuota();
  }, [loadOverview, loadAdvice, loadAgyQuota, loadClaudeQuota, loadCCRemoteQuota]);

  useEffect(() => {
    setCursor("");
    void loadRequests({ append: false, nextStatus: status });
    // The status filter is reapplied from the first page whenever it changes.
  }, [range, status]); // eslint-disable-line react-hooks/exhaustive-deps

  const refresh = useCallback(async () => {
    setNotice("");
    try {
      const result = await refreshUsage();
      setNotice(result.in_progress
        ? t("usage.refreshBusy")
        : t("usage.refreshDone", { inserted: result.inserted ?? 0 }));
      await loadOverview();
      await loadAdvice();
      await loadAgyQuota();
      await loadClaudeQuota();
      await loadCCRemoteQuota();
      await loadRequests({ append: false, nextStatus: status });
      setRefreshToken((v) => v + 1);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }, [loadAdvice, loadAgyQuota, loadCCRemoteQuota, loadClaudeQuota, loadOverview, loadRequests, status, t]);

  const sortedProviders = useMemo(
    () => (overview ? sortProviderGroups(overview.by_provider, sortKey) : []),
    [overview, sortKey],
  );

  const labels = useMemo(
    () => (overview ? overview.time_series.map((point) => bucketLabel(point.timestamp, overview.bucket)) : []),
    [overview],
  );

  const modelSlices = useMemo(() => {
    if (!overview) return [];
    const palette = ["#2563eb", "#16a34a", "#f59e0b", "#a855f7", "#ef4444", "#0891b2", "#64748b"];
    const rows = overview.by_model.slice(0, 6);
    const rest = overview.by_model.slice(6).reduce((sum, row) => sum + row.cost, 0);
    const slices = rows.map((row, index) => ({
      label: `${row.provider ?? ""}/${row.model ?? ""}`,
      value: row.cost,
      color: palette[index % palette.length],
    }));
    if (rest > 0) slices.push({ label: t("usage.modelOther"), value: rest, color: palette[6] });
    return slices;
  }, [overview, t]);

  const overall = overview?.overall;
  const balanceFor = (provider?: string) => (provider ? meta?.balance?.[provider] : undefined);

  return (
    <main
      style={{
        height: "var(--mindfs-viewport-height, 100dvh)",
        width: "100%",
        boxSizing: "border-box",
        overflowY: "auto",
        overflowX: "hidden",
        WebkitOverflowScrolling: "touch",
        padding:
          "calc(16px + var(--mindfs-safe-area-top, 0px)) clamp(12px, 3vw, 40px) calc(56px + var(--mindfs-safe-area-bottom, 0px))",
        background: "linear-gradient(135deg, var(--bg-gradient-start, #f3f4f6), var(--bg-gradient-end, #e5e7eb))",
        backgroundColor: "var(--content-bg, #f8fafc)",
        color: "var(--text-primary, #0F172A)",
      }}
    >
      <header style={{ display: "flex", flexWrap: "wrap", gap: 12, alignItems: "center", marginBottom: 16 }}>
        <div style={{ flex: "1 1 240px", minWidth: 0 }}>
          <h1 style={{ fontSize: 22, margin: 0 }}>{t("usage.title")}</h1>
          <p style={{ ...MUTED, margin: "4px 0 0" }}>{t("usage.subtitle")}</p>
        </div>
        <div style={{ display: "flex", flexWrap: "wrap", gap: 8, alignItems: "center" }}>
          {WINDOWS.map((item) => (
            <button
              key={item.id}
              type="button"
              onClick={() => setRange(item.id)}
              aria-pressed={range === item.id}
              style={{
                ...CONTROL_STYLE,
                background: range === item.id ? ACCENT_BG : "var(--panel-bg, #ffffff)",
                color: range === item.id ? "#ffffff" : "var(--text-primary, #0F172A)",
              }}
            >
              {t(item.label)}
            </button>
          ))}
          <button
            type="button"
            onClick={() => void refresh()}
            disabled={loading}
            style={{ ...CONTROL_STYLE, opacity: loading ? 0.6 : 1 }}
          >
            {loading ? t("usage.refreshing") : t("usage.refresh")}
          </button>
        </div>
      </header>

      {error ? (
        <p role="alert" style={{ ...CARD, borderColor: DANGER_TEXT, color: DANGER_TEXT }}>
          {t("usage.loadFailed")}: {error}
        </p>
      ) : null}
      {notice ? <p style={{ ...MUTED, marginTop: -4 }}>{notice}</p> : null}

      <nav aria-label="Usage views" style={{ display: "flex", flexWrap: "wrap", gap: 8, marginBottom: 16 }}>
        {(
          [
            { id: "overview", label: "usage.tab.overview" },
            { id: "sessions", label: "usage.tab.sessions" },
          ] as const
        ).map((item) => (
          <button
            key={item.id}
            type="button"
            onClick={() => setTab(item.id)}
            aria-pressed={tab === item.id}
            style={{
              ...CONTROL_STYLE,
              padding: "6px 14px",
              background: tab === item.id ? ACCENT_BG : "var(--panel-bg, #ffffff)",
              color: tab === item.id ? "#ffffff" : "var(--text-primary, #0F172A)",
              fontWeight: tab === item.id ? 600 : 400,
            }}
          >
            {t(item.label)}
          </button>
        ))}
      </nav>

      {tab === "sessions" ? (
        <SessionsTab range={range} refreshToken={refreshToken} onSelectRequest={setSelected} />
      ) : (
        <>
          <section style={{ display: "grid", gap: 12, gridTemplateColumns: "repeat(auto-fit, minmax(min(100%, 150px), 1fr))", marginBottom: 16 }}>
            <Kpi label={t("usage.kpi.requests")} value={overall ? formatTokens(overall.requests) : "—"} hint={overall ? t("usage.kpi.errorsHint", { errors: overall.errors, rate: formatPercent(overall.error_rate) }) : ""} />
            <Kpi label={t("usage.kpi.tokens")} value={overall ? formatTokens(overall.tokens.input + overall.tokens.output) : "—"} hint={overall ? t("usage.kpi.tokensHint", { cached: formatTokens(overall.tokens.cache_read) }) : ""} />
            <Kpi label={t("usage.kpi.ttft")} value={overall ? formatDuration(overall.ttft_p50) : "—"} hint={overall ? `p90 ${formatDuration(overall.ttft_p90)}` : ""} />
            <Kpi
              label={t("usage.kpi.cache")}
              value={overall ? formatPercent(overall.cache_rate) : "—"}
              hint={overall ? (overall.cache_reported ? t("usage.kpi.cacheHint", { saved: formatMoney(overall.cache_savings) }) : t("usage.cacheNotReported")) : ""}
            />
            <Kpi label={t("usage.kpi.speed")} value={overall ? formatThroughput(overall.tokens_per_second) : "—"} hint={overall ? t("usage.kpi.turnHint", { cost: formatMoney(overall.cost_per_turn) }) : ""} />
            <Kpi
              label={t("usage.kpi.cost")}
              value={overall ? formatMoney(overall.cost) : "—"}
              hint={overall && overall.unpriced > 0 ? t("usage.unpriced", { count: overall.unpriced }) : ""}
              extra={overall && overall.api_equiv_cost > 0 ? t("usage.kpi.subscriptionApiEquiv", { cost: formatMoney(overall.api_equiv_cost) }) : ""}
            />
          </section>

          <AgyQuotaSection quota={agyQuota} error={agyQuotaError} onReload={loadAgyQuota} />
          <ClaudeQuotaSection quota={claudeQuota} error={claudeQuotaError} onReload={loadClaudeQuota} />
          <ClaudeQuotaSection
            title={t("usage.ccRemote.title")}
            quota={ccRemoteQuota}
            error={ccRemoteQuotaError}
            onReload={loadCCRemoteQuota}
            onRefresh={refreshCCRemoteQuota}
          />

          <section style={{ ...CARD, marginBottom: 16 }}>
            <div style={{ ...ROW, marginBottom: 8 }}>
              <h2 style={{ fontSize: 16, margin: 0 }}>{t("usage.providers.title")}</h2>
              <label style={{ ...MUTED, display: "flex", gap: 6, alignItems: "center" }}>
                {t("usage.sort.label")}
                <select value={sortKey} onChange={(event) => setSortKey(event.target.value as UsageSortKey)} style={SELECT_STYLE}>
                  {SORT_KEYS.map((item) => (
                    <option key={item.id} value={item.id}>
                      {t(item.label)}
                    </option>
                  ))}
                </select>
              </label>
            </div>
            {sortedProviders.length === 0 ? (
              <p style={MUTED}>{loading ? t("common.loading") : t("usage.empty")}</p>
            ) : (
              <div style={{ display: "grid", gap: 12, gridTemplateColumns: "repeat(auto-fill, minmax(min(100%, 260px), 1fr))" }}>
                {sortedProviders.map((group) => (
                  <ProviderCard
                    key={group.provider}
                    group={group}
                    sortKey={sortKey}
                    meta={meta?.providers?.[group.provider ?? ""]}
                    balance={balanceFor(group.provider)}
                  />
                ))}
              </div>
            )}
          </section>

          <CompactionAdviceSection models={advice} loading={loading} error={adviceError} />

          <section style={{ display: "grid", gap: 12, gridTemplateColumns: "repeat(auto-fit, minmax(min(100%, 280px), 1fr))", marginBottom: 16 }}>
            <div style={CARD}>
              <h2 style={{ fontSize: 16, margin: "0 0 12px" }}>{t("usage.chart.tokens")}</h2>
              <UsageStackedBars
                labels={labels}
                stacks={[
                  { label: t("usage.tokens.input"), color: "#2563eb", values: (overview?.time_series ?? []).map((point) => point.tokens.input) },
                  { label: t("usage.tokens.cacheRead"), color: "#16a34a", values: (overview?.time_series ?? []).map((point) => point.tokens.cache_read) },
                  { label: t("usage.tokens.output"), color: "#f59e0b", values: (overview?.time_series ?? []).map((point) => point.tokens.output) },
                ]}
                formatValue={formatTokens}
              />
            </div>
            <div style={CARD}>
              <h2 style={{ fontSize: 16, margin: "0 0 12px" }}>{t("usage.chart.latency")}</h2>
              <UsageLineChart
                labels={labels}
                series={[
                  { label: t("usage.kpi.ttft"), color: "#2563eb", points: (overview?.time_series ?? []).map((point) => point.ttft_p50) },
                ]}
                formatValue={(value) => formatDuration(value)}
              />
            </div>
          </section>

          <section style={{ display: "grid", gap: 12, gridTemplateColumns: "repeat(auto-fit, minmax(min(100%, 300px), 1fr))", marginBottom: 16 }}>
            <div style={CARD}>
              <h2 style={{ fontSize: 16, margin: "0 0 12px" }}>{t("usage.chart.modelShare")}</h2>
              <UsageDonut
                slices={modelSlices}
                centerLabel={t("usage.cost")}
                centerValue={formatMoney(overall?.cost ?? 0)}
                formatValue={formatMoney}
              />
            </div>
            <div style={{ ...CARD, overflowX: "auto" }}>
              <h2 style={{ fontSize: 16, margin: "0 0 12px" }}>{t("usage.model.title")}</h2>
              <ModelTable rows={overview?.by_model ?? []} totalCost={overall?.cost ?? 0} />
            </div>
          </section>

          <section style={CARD}>
            <div style={{ ...ROW, marginBottom: 12 }}>
              <h2 style={{ fontSize: 16, margin: 0 }}>{t("usage.requests.title")}</h2>
              <div style={{ display: "flex", flexWrap: "wrap", gap: 6 }}>
                {STATUS_FILTERS.map((item) => (
                  <button
                    key={item.id || "all"}
                    type="button"
                    onClick={() => setStatus(item.id)}
                    aria-pressed={status === item.id}
                    style={{
                      padding: "4px 10px",
                      borderRadius: 999,
                      border: `1px solid ${BORDER_COLOR}`,
                      background: status === item.id ? ACCENT_BG : "var(--mindfs-code-bg, #f8fafc)",
                      color: status === item.id ? "#ffffff" : "var(--text-primary, #0F172A)",
                      cursor: "pointer",
                      fontSize: 12,
                    }}
                  >
                    {t(item.label)}
                  </button>
                ))}
              </div>
            </div>
            {requests.length === 0 ? (
              <p style={MUTED}>{t("usage.requests.none")}</p>
            ) : (
              <div style={{ display: "grid", gap: 2 }}>
                {requests.map((request) => (
                  <button
                    key={request.id}
                    type="button"
                    onClick={() => setSelected(request)}
                    style={{
                      display: "grid",
                      gap: 4,
                      width: "100%",
                      minWidth: 0,
                      padding: "9px 6px",
                      background: "transparent",
                      border: "none",
                      borderBottom: `1px solid ${DIVIDER_COLOR}`,
                      cursor: "pointer",
                      textAlign: "left",
                      color: statusTone(request),
                      fontSize: 13,
                    }}
                  >
                    <div style={{ display: "flex", justifyContent: "space-between", alignItems: "baseline", gap: 8, flexWrap: "wrap" }}>
                      <span style={{ fontWeight: 500, overflowWrap: "anywhere", minWidth: 0 }}>
                        {request.provider}/{request.model}
                      </span>
                      <span style={{ fontWeight: 600, whiteSpace: "nowrap" }}>
                        {request.subscription
                          ? formatSubscriptionCost(t, request.cost_total)
                          : request.unpriced
                            ? t("usage.unpricedShort")
                            : formatMoney(request.cost_total)}
                      </span>
                    </div>
                    <div style={{ ...MUTED, display: "flex", flexWrap: "wrap", gap: "2px 10px", alignItems: "baseline" }}>
                      <span>{formatDateTime(request.timestamp)}</span>
                      {request.session_name || request.folder ? (
                        <span style={{ overflowWrap: "anywhere" }}>{request.session_name || request.folder}</span>
                      ) : null}
                      <span>{formatDuration(request.ttft_ms)}</span>
                      <span>{formatTokens(request.input_tokens + request.output_tokens)} tok</span>
                      {request.stop_reason === "error" && request.error_message ? (
                        <span style={{ color: DANGER_TEXT, overflowWrap: "anywhere" }}>{request.error_message}</span>
                      ) : null}
                    </div>
                  </button>
                ))}
              </div>
            )}
            {cursor ? (
              <button type="button" onClick={() => void loadRequests({ append: true, nextStatus: status })} style={{ ...CONTROL_STYLE, marginTop: 12 }}>
                {t("usage.requests.loadMore")}
              </button>
            ) : null}
          </section>
        </>
      )}

      {selected ? <RequestDetail request={selected} onClose={() => setSelected(null)} /> : null}
    </main>
  );
}

function Kpi({ label, value, hint, extra }: { label: string; value: string; hint?: string; extra?: string }) {
  return (
    <div style={CARD}>
      <div style={LABEL}>{label}</div>
      <div style={VALUE}>{value}</div>
      <div style={{ ...MUTED, marginTop: 4, minHeight: 16 }}>{hint || ""}</div>
      {extra ? <div style={MUTED}>{extra}</div> : null}
    </div>
  );
}

function ProviderCard({
  group,
  sortKey,
  meta,
  balance,
}: {
  group: UsageGroupStat;
  sortKey: UsageSortKey;
  meta?: UsageMeta["providers"][string];
  balance?: UsageBalance;
}) {
  const { t } = useI18n();
  const provider = group.provider ?? "unknown";
  const isSubscription = Boolean(group.subscription || meta?.subscription || provider === "antigravity");
  const title = meta?.name || provider;
  const site = meta?.site_url || meta?.base_url || "";
  // Explains why this card sits below the ranked ones for the active order.
  const rankNote = unrankableReason(group, sortKey);
  return (
    <div style={{ ...CARD, display: "grid", gap: 6 }}>
      <div style={ROW}>
        <b style={{ fontSize: 14 }}>
          {site ? (
            <a href={site} target="_blank" rel="noreferrer noopener" style={{ color: "inherit" }}>
              {title}
            </a>
          ) : (
            title
          )}
        </b>
        <span style={{ ...MUTED, fontFamily: "ui-monospace, monospace" }}>{provider}</span>
      </div>
      {rankNote ? (
        <div style={{ ...MUTED, color: WARNING_TEXT }}>{t(rankNote as MessageKey)}</div>
      ) : null}
      {meta?.group || meta?.note ? (
        <div style={MUTED}>{[meta?.group, meta?.note].filter(Boolean).join(" · ")}</div>
      ) : null}
      <dl style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: "2px 8px", margin: 0, fontSize: 13 }}>
        <Fact label={t("usage.provider.requests")} value={formatTokens(group.requests)} />
        <Fact label={t("usage.provider.cost")} value={isSubscription ? formatSubscriptionCost(t, group.api_equiv_cost) : formatMoney(group.cost)} />
        <Fact label={t("usage.provider.ttft")} value={group.ttft_p50 > 0 ? formatDuration(group.ttft_p50) : "—"} />
        <Fact label={t("usage.provider.cache")} value={group.cache_reported ? formatPercent(group.cache_rate) : t("usage.cacheNotReported")} />
        <Fact label={t("usage.provider.errors")} value={formatPercent(group.error_rate)} tone={group.errors > 0 ? DANGER_TEXT : undefined} />
        <Fact label={t("usage.provider.speed")} value={formatThroughput(group.tokens_per_second)} />
      </dl>
      {group.subscription_usage ? <SubscriptionUsage usage={group.subscription_usage} /> : null}
      <div style={{ ...ROW, ...MUTED }}>
        {isSubscription ? (
          <span>{t("usage.provider.subscription")}</span>
        ) : (
          <>
            <span>
              {t("usage.provider.balance")}: {balance ? (balance.error ? t("usage.provider.balanceUnknown") : balance.text || "—") : "—"}
            </span>
            {!meta?.has_key ? <span>{t("usage.provider.noKey")}</span> : null}
          </>
        )}
      </div>
    </div>
  );
}

/** Monthly price without trailing cents for whole-dollar plans: `$20`, `$7.50`. */
function formatPlanPrice(value: number): string {
  return Number.isInteger(value) ? `$${value}` : formatMoney(value);
}

function quotaColor(pct: number): string {
  if (pct < 70) return "#16a34a";
  if (pct < 90) return WARNING_TEXT;
  return DANGER_TEXT;
}

function SubscriptionUsage({ usage }: { usage: UsageSubscriptionUsage }) {
  const { t } = useI18n();
  const bars = [
    { label: "5h", pct: usage.five_hour_pct, resetsAt: usage.five_hour_resets_at_ms },
    { label: "7d", pct: usage.seven_day_pct, resetsAt: usage.seven_day_resets_at_ms },
  ];
  const equiv = usage.api_equiv_month_to_date_usd;
  return (
    <div style={{ display: "grid", gap: 4 }}>
      {usage.plan || usage.monthly_price_usd > 0 ? (
        <div style={MUTED}>
          {usage.monthly_price_usd > 0
            ? t("usage.provider.planMonthly", { plan: usage.plan || "—", price: formatPlanPrice(usage.monthly_price_usd) })
            : usage.plan}
        </div>
      ) : null}
      {bars.map((bar) => (bar.pct === null ? null : <QuotaBar key={bar.label} label={bar.label} pct={bar.pct} resetsAt={bar.resetsAt} />))}
      {equiv !== null ? (
        <div style={MUTED}>
          {usage.value_multiple !== null
            ? t("usage.provider.apiEquivMultiple", { cost: formatMoney(equiv), multiple: usage.value_multiple.toFixed(1) })
            : t("usage.provider.apiEquiv", { cost: formatMoney(equiv) })}
        </div>
      ) : null}
    </div>
  );
}

function QuotaBar({ label, pct, resetsAt }: { label: string; pct: number; resetsAt: number | null }) {
  const { t, formatDateTime } = useI18n();
  const fill = Math.min(100, Math.max(0, pct));
  return (
    <div style={{ display: "grid", gridTemplateColumns: "24px 1fr auto", gap: 6, alignItems: "center", fontSize: 12 }}>
      <span style={MUTED}>{label}</span>
      <div style={{ height: 6, borderRadius: 999, background: DIVIDER_COLOR, overflow: "hidden" }}>
        <div style={{ width: `${fill}%`, height: "100%", background: quotaColor(pct) }} />
      </div>
      <span style={{ ...MUTED, whiteSpace: "nowrap" }}>
        {Math.round(pct)}%
        {resetsAt ? ` · ${t("usage.provider.quotaResets", { time: formatDateTime(resetsAt) })}` : ""}
      </span>
    </div>
  );
}

function Fact({ label, value, tone }: { label: string; value: string; tone?: string }) {
  return (
    <div style={{ display: "contents" }}>
      <dt style={MUTED}>{label}</dt>
      <dd style={{ margin: 0, textAlign: "right", color: tone }}>{value}</dd>
    </div>
  );
}

function ModelTable({ rows, totalCost }: { rows: UsageGroupStat[]; totalCost: number }) {
  const { t } = useI18n();
  return (
    <table style={{ width: "100%", borderCollapse: "collapse", fontSize: 13 }}>
      <thead>
        <tr style={MUTED}>
          <th style={{ textAlign: "left", paddingBottom: 6 }}>{t("usage.model.model")}</th>
          <th style={{ textAlign: "right" }}>{t("usage.model.requests")}</th>
          <th style={{ textAlign: "right" }}>{t("usage.model.tokens")}</th>
          <th style={{ textAlign: "right" }}>{t("usage.model.cost")}</th>
          <th style={{ textAlign: "right" }}>{t("usage.model.share")}</th>
        </tr>
      </thead>
      <tbody>
        {rows.map((row) => (
          <tr key={`${row.provider}/${row.model}`} style={{ borderTop: `1px solid ${DIVIDER_COLOR}` }}>
            <td style={{ padding: "6px 0" }}>
              {row.model}
              <span style={{ ...MUTED, marginLeft: 6 }}>{row.provider}</span>
            </td>
            <td style={{ textAlign: "right" }}>{formatTokens(row.requests)}</td>
            <td style={{ textAlign: "right" }}>{formatTokens(row.tokens.input + row.tokens.output)}</td>
            <td style={{ textAlign: "right" }}>
              {row.subscription || row.provider === "antigravity" ? formatSubscriptionCost(t, row.api_equiv_cost) : formatMoney(row.cost)}
            </td>
            <td style={{ textAlign: "right" }}>
              {row.subscription || row.provider === "antigravity"
                ? "—"
                : totalCost > 0
                  ? formatPercent(row.cost / totalCost)
                  : "—"}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function RequestDetail({ request, onClose }: { request: UsageRequest; onClose: () => void }) {
  const { t, formatDateTime } = useI18n();
  const sessionHref = request.root_id && request.session_key ? sessionPageURL(request.root_id, request.session_key) : "";
  return (
    <div
      role="dialog"
      aria-modal="true"
      onClick={onClose}
      style={{ position: "fixed", inset: 0, background: "rgba(15, 23, 42, 0.45)", display: "grid", placeItems: "center", padding: 16, zIndex: 60 }}
    >
      <div
        onClick={(event) => event.stopPropagation()}
        style={{
          ...CARD,
          width: "min(560px, 100%)",
          maxHeight: "80dvh",
          overflowY: "auto",
          color: "var(--text-primary, #0F172A)",
        }}
      >
        <div style={ROW}>
          <h2 style={{ fontSize: 16, margin: 0 }}>{t("usage.detail.title")}</h2>
          <button type="button" onClick={onClose} style={CONTROL_STYLE}>
            {t("usage.detail.close")}
          </button>
        </div>
        <p style={MUTED}>{formatDateTime(request.timestamp)}</p>
        <dl style={{ display: "grid", gridTemplateColumns: "auto 1fr", gap: "4px 12px", fontSize: 13, margin: 0 }}>
          <dt style={MUTED}>{t("usage.detail.provider")}</dt>
          <dd style={{ margin: 0 }}>{request.provider}</dd>
          <dt style={MUTED}>{t("usage.detail.model")}</dt>
          <dd style={{ margin: 0, overflowWrap: "anywhere" }}>{request.model}</dd>
          <dt style={MUTED}>{t("usage.detail.source")}</dt>
          <dd style={{ margin: 0 }}>{request.source}</dd>
          {request.session_name ? (
            <>
              <dt style={MUTED}>{t("usage.detail.session")}</dt>
              <dd style={{ margin: 0, display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
                <span style={{ overflowWrap: "anywhere" }}>{request.session_name}</span>
                {sessionHref ? (
                  <a href={sessionHref} target="_blank" rel="noreferrer noopener" style={{ color: ACCENT_BG, fontSize: 12 }}>
                    {t("usage.detail.openSession")} ↗
                  </a>
                ) : null}
              </dd>
            </>
          ) : null}
          <dt style={MUTED}>{t("usage.detail.input")}</dt>
          <dd style={{ margin: 0 }}>{formatTokens(request.input_tokens)}</dd>
          <dt style={MUTED}>{t("usage.detail.output")}</dt>
          <dd style={{ margin: 0 }}>{formatTokens(request.output_tokens)}</dd>
          <dt style={MUTED}>{t("usage.detail.cacheRead")}</dt>
          <dd style={{ margin: 0 }}>{formatTokens(request.cache_read_tokens)}</dd>
          <dt style={MUTED}>{t("usage.detail.cacheWrite")}</dt>
          <dd style={{ margin: 0 }}>{formatTokens(request.cache_write_tokens)}</dd>
          <dt style={MUTED}>{t("usage.detail.cost")}</dt>
          <dd style={{ margin: 0 }}>
            {request.subscription
              ? formatSubscriptionCost(t, request.cost_total, "usage.subscriptionMonthly")
              : request.unpriced
                ? t("usage.unpricedShort")
                : formatMoney(request.cost_total)}
          </dd>
          <dt style={MUTED}>{t("usage.detail.ttft")}</dt>
          <dd style={{ margin: 0 }}>{formatDuration(request.ttft_ms)}</dd>
          <dt style={MUTED}>{t("usage.detail.duration")}</dt>
          <dd style={{ margin: 0 }}>{formatDuration(request.duration_ms)}</dd>
          <dt style={MUTED}>{t("usage.detail.stopReason")}</dt>
          <dd style={{ margin: 0 }}>{request.stop_reason || "—"}</dd>
          {request.folder ? (
            <>
              <dt style={MUTED}>{t("usage.detail.folder")}</dt>
              <dd style={{ margin: 0, wordBreak: "break-all" }}>{request.folder}</dd>
            </>
          ) : null}
        </dl>
        {request.error_message ? (
          <pre style={{ marginTop: 12, whiteSpace: "pre-wrap", wordBreak: "break-word", fontSize: 12, color: DANGER_TEXT }}>
            {request.error_message}
          </pre>
        ) : null}
      </div>
    </div>
  );
}
