import React, { useCallback, useEffect, useState } from "react";
import { useI18n } from "../../i18n";
import type { MessageKey } from "../../i18n/types";
import {
  fetchUsageRequests,
  fetchUsageSessions,
  type UsageRequest,
  type UsageSession,
  type UsageSessionRootOption,
  type UsageSessionSortKey,
  type UsageStatusFilter,
  type UsageWindow,
} from "../../services/providerUsage";
import { sessionPageURL } from "../../services/usagePage";
import { formatDuration, formatMoney, formatPercent, formatSubscriptionCost, formatTokens } from "./format";

const BORDER_COLOR = "var(--panel-border, rgba(148, 163, 184, 0.28))";
const DIVIDER_COLOR = "var(--menu-divider, rgba(148, 163, 184, 0.16))";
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
const FIELD_STYLE: React.CSSProperties = {
  padding: "5px 8px",
  borderRadius: 6,
  border: `1px solid ${BORDER_COLOR}`,
  background: "var(--mindfs-code-bg, #f8fafc)",
  color: "var(--text-primary, #0F172A)",
  maxWidth: "100%",
  boxSizing: "border-box",
};
const BUTTON_STYLE: React.CSSProperties = {
  padding: "5px 10px",
  borderRadius: 6,
  border: `1px solid ${BORDER_COLOR}`,
  background: "var(--mindfs-code-bg, #f8fafc)",
  color: "var(--text-primary, #0F172A)",
  cursor: "pointer",
};

const SESSION_SORTS = [
  { id: "last_seen", label: "usage.session.sort.lastSeen" },
  { id: "cost", label: "usage.session.sort.cost" },
  { id: "tokens", label: "usage.session.sort.tokens" },
  { id: "requests", label: "usage.session.sort.requests" },
  { id: "errors", label: "usage.session.sort.errors" },
] as const satisfies ReadonlyArray<{ id: UsageSessionSortKey; label: MessageKey }>;

const DETAIL_FILTERS = [
  { id: "", label: "usage.requests.filterAll" },
  { id: "error", label: "usage.requests.filter.error" },
  { id: "timeout", label: "usage.requests.filter.timeout" },
] as const satisfies ReadonlyArray<{ id: UsageStatusFilter; label: MessageKey }>;

export function SessionsTab({
  range,
  refreshToken,
  onSelectRequest,
}: {
  range: UsageWindow;
  refreshToken: number;
  onSelectRequest: (req: UsageRequest) => void;
}) {
  const { t, formatDateTime } = useI18n();
  const [sessions, setSessions] = useState<UsageSession[]>([]);
  const [roots, setRoots] = useState<UsageSessionRootOption[]>([]);
  const [total, setTotal] = useState(0);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");

  const [rootID, setRootID] = useState("");
  const [agent, setAgent] = useState("");
  const [status, setStatus] = useState<"" | "error">("");
  const [sort, setSort] = useState<UsageSessionSortKey>("last_seen");
  const [search, setSearch] = useState("");
  const [includeExternal, setIncludeExternal] = useState(false);
  const [includeTitleJobs, setIncludeTitleJobs] = useState(false);
  const [selectedSession, setSelectedSession] = useState<UsageSession | null>(null);

  const loadSessions = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const res = await fetchUsageSessions({
        query: { window: range },
        root_id: rootID || undefined,
        agent: agent || undefined,
        status: status || undefined,
        q: search.trim() || undefined,
        include_external: includeExternal,
        include_title_jobs: includeTitleJobs,
        sort,
        limit: 100,
      });
      setSessions(res.sessions);
      setRoots(res.roots);
      setTotal(res.total);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [range, rootID, agent, status, search, includeExternal, includeTitleJobs, sort]);

  useEffect(() => {
    void loadSessions();
  }, [loadSessions, refreshToken]);

  const formatSessionCost = (session: UsageSession): string => {
    if (session.subscription_only) return formatSubscriptionCost(t, session.stat.api_equiv_cost);
    if (session.has_subscription) {
      return t("usage.subscriptionPlus", {
        cost: formatMoney(session.stat.cost),
        subscription: formatSubscriptionCost(t, session.stat.api_equiv_cost),
      });
    }
    return formatMoney(session.stat.cost);
  };

  return (
    <section style={CARD}>
      <div style={{ display: "flex", flexWrap: "wrap", gap: 8, alignItems: "center", marginBottom: 12 }}>
        <select value={rootID} onChange={(e) => setRootID(e.target.value)} style={FIELD_STYLE}>
          <option value="">{t("usage.session.allRoots")}</option>
          {roots.map((r) => (
            <option key={r.id} value={r.id}>
              {r.name} ({r.count})
            </option>
          ))}
        </select>

        <select value={agent} onChange={(e) => setAgent(e.target.value)} style={FIELD_STYLE}>
          <option value="">{t("usage.session.allAgents")}</option>
          <option value="omp">OMP</option>
          <option value="antigravity">Antigravity</option>
          <option value="cclaude">cclaude</option>
        </select>

        <select value={status} onChange={(e) => setStatus(e.target.value as "" | "error")} style={FIELD_STYLE}>
          <option value="">{t("usage.session.statusAll")}</option>
          <option value="error">{t("usage.session.statusError")}</option>
        </select>

        <select value={sort} onChange={(e) => setSort(e.target.value as UsageSessionSortKey)} style={FIELD_STYLE}>
          {SESSION_SORTS.map((item) => (
            <option key={item.id} value={item.id}>
              {t(item.label)}
            </option>
          ))}
        </select>

        <input
          type="search"
          value={search}
          onChange={(e) => setSearch(e.target.value)}
          placeholder={t("usage.session.searchPlaceholder")}
          style={{ ...FIELD_STYLE, flex: "1 1 200px", minWidth: 160 }}
        />

        <label style={{ ...MUTED, display: "inline-flex", alignItems: "center", gap: 4, cursor: "pointer" }}>
          <input type="checkbox" checked={includeExternal} onChange={(e) => setIncludeExternal(e.target.checked)} />
          {t("usage.session.includeExternal")}
        </label>

        <label style={{ ...MUTED, display: "inline-flex", alignItems: "center", gap: 4, cursor: "pointer" }}>
          <input type="checkbox" checked={includeTitleJobs} onChange={(e) => setIncludeTitleJobs(e.target.checked)} />
          {t("usage.session.includeTitleJobs")}
        </label>

        <span style={{ ...MUTED, marginLeft: "auto" }}>{t("usage.session.count", { total })}</span>
      </div>

      {error ? (
        <p role="alert" style={{ ...MUTED, color: DANGER_TEXT }}>
          {t("usage.loadFailed")}: {error}
        </p>
      ) : null}

      {sessions.length === 0 ? (
        <p style={MUTED}>{loading ? t("common.loading") : t("usage.session.empty")}</p>
      ) : (
        <div style={{ display: "grid", gap: 8 }}>
          {sessions.map((item) => {
            const href = item.bound && item.root_id && item.session_key ? sessionPageURL(item.root_id, item.session_key) : "";
            return (
              <div
                key={item.id}
                role="button"
                tabIndex={0}
                onClick={() => setSelectedSession(item)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" || e.key === " ") {
                    e.preventDefault();
                    setSelectedSession(item);
                  }
                }}
                style={{
                  background: "var(--mindfs-code-bg, #f8fafc)",
                  border: `1px solid ${BORDER_COLOR}`,
                  borderRadius: 10,
                  padding: "10px 12px",
                  cursor: "pointer",
                  display: "grid",
                  gap: 6,
                  minWidth: 0,
                  maxWidth: "100%",
                  boxSizing: "border-box",
                  overflow: "hidden",
                }}
              >
                <div style={{ display: "flex", alignItems: "flex-start", justifyContent: "space-between", gap: 8, flexWrap: "wrap", minWidth: 0 }}>
                  <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap", minWidth: 0, flex: "1 1 220px" }}>
                    <b style={{ fontSize: 14, color: "var(--text-primary, #0F172A)", overflowWrap: "anywhere", lineHeight: 1.35 }}>
                      {item.session_name}
                    </b>
                    {item.bound && item.root_name ? <Badge text={item.root_name} /> : null}
                    {!item.bound ? <Badge text={item.title_job ? t("usage.session.titleJobBadge") : t("usage.session.externalBadge")} tone="muted" /> : null}
                    {item.agents.map((a) => (
                      <Badge key={a} text={a === "antigravity" ? "Antigravity" : a === "cclaude" ? "cclaude" : a.toUpperCase()} tone={a === "omp" ? "muted" : "accent"} />
                    ))}
                    {item.task_id ? <Badge text={item.task_id} tone="muted" /> : null}
                  </div>
                  {href ? (
                    <a
                      href={href}
                      target="_blank"
                      rel="noreferrer noopener"
                      onClick={(e) => e.stopPropagation()}
                      style={{ fontSize: 12, color: ACCENT_COLOR, textDecoration: "none", whiteSpace: "nowrap", flexShrink: 0 }}
                    >
                      {t("usage.session.open")} ↗
                    </a>
                  ) : null}
                </div>

                <div style={{ display: "flex", alignItems: "baseline", gap: "4px 12px", flexWrap: "wrap", fontSize: 13 }}>
                  <span style={{ fontWeight: 600, color: "var(--text-primary, #0F172A)" }}>{formatSessionCost(item)}</span>
                  {item.subscription_five_hour_pct != null || item.subscription_seven_day_pct != null ? (
                    <span style={{ fontSize: 12, color: ACCENT_COLOR }} title={t("usage.session.subscriptionPctHint")}>
                      {t("usage.session.subscriptionPct", {
                        fiveHour: item.subscription_five_hour_pct != null ? `${item.subscription_five_hour_pct.toFixed(1)}%` : "—",
                        sevenDay: item.subscription_seven_day_pct != null ? `${item.subscription_seven_day_pct.toFixed(1)}%` : "—",
                      })}
                    </span>
                  ) : null}
                  <span style={MUTED}>{formatTokens(item.stat.tokens.input + item.stat.tokens.output)} tok</span>
                  <span style={MUTED}>{t("usage.session.callsCount", { count: item.stat.requests })}</span>
                  <span
                    style={{
                      fontSize: 12,
                      fontWeight: item.stat.errors > 0 ? 600 : 400,
                      color: item.stat.errors > 0 ? DANGER_TEXT : "#16a34a",
                    }}
                  >
                    {item.stat.errors > 0 ? t("usage.session.errorCount", { count: item.stat.errors }) : t("usage.session.ok")}
                  </span>
                  <span style={MUTED}>{formatDateTime(item.stat.last_seen_at)}</span>
                </div>

                <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap", minWidth: 0 }}>
                  {item.models.slice(0, 5).map((m) => (
                    <span
                      key={`${m.provider}/${m.model}`}
                      style={{
                        fontSize: 11,
                        padding: "2px 6px",
                        borderRadius: 6,
                        background: "rgba(148, 163, 184, 0.16)",
                        color: m.errors > 0 ? DANGER_TEXT : "var(--text-primary, #0F172A)",
                        maxWidth: "100%",
                        overflowWrap: "anywhere",
                      }}
                    >
                      {m.model} ×{m.requests}
                    </span>
                  ))}
                  {item.models.length > 5 ? <span style={MUTED}>+{item.models.length - 5}</span> : null}
                  {item.stat.tokens.cache_read > 0 ? (
                    <span style={MUTED}>
                      {t("usage.kpi.tokensHint", { cached: formatTokens(item.stat.tokens.cache_read) })} ({formatPercent(item.stat.cache_rate)})
                    </span>
                  ) : null}
                </div>

                {item.last_error ? (
                  <div style={{ ...MUTED, color: DANGER_TEXT, overflowWrap: "anywhere", lineHeight: 1.4 }}>
                    {t("usage.session.lastError")}: {item.last_error}
                  </div>
                ) : null}
              </div>
            );
          })}
        </div>
      )}

      {selectedSession ? (
        <SessionDetailDrawer
          session={selectedSession}
          range={range}
          onClose={() => setSelectedSession(null)}
          onSelectRequest={onSelectRequest}
        />
      ) : null}
    </section>
  );
}

function Badge({ text, tone = "default" }: { text: string; tone?: "default" | "accent" | "muted" }) {
  const bg =
    tone === "accent"
      ? "rgba(59, 130, 246, 0.16)"
      : tone === "muted"
        ? "rgba(148, 163, 184, 0.18)"
        : "rgba(16, 185, 129, 0.16)";
  const color =
    tone === "accent"
      ? ACCENT_COLOR
      : tone === "muted"
        ? "var(--text-secondary, #475569)"
        : "#10b981";
  return (
    <span style={{ fontSize: 11, padding: "1px 7px", borderRadius: 999, background: bg, color, whiteSpace: "nowrap" }}>
      {text}
    </span>
  );
}

function SessionDetailDrawer({
  session,
  range,
  onClose,
  onSelectRequest,
}: {
  session: UsageSession;
  range: UsageWindow;
  onClose: () => void;
  onSelectRequest: (req: UsageRequest) => void;
}) {
  const { t, formatDateTime } = useI18n();
  const [status, setStatus] = useState<UsageStatusFilter>("");
  const [requests, setRequests] = useState<UsageRequest[]>([]);
  const [cursor, setCursor] = useState("");
  const [loading, setLoading] = useState(false);

  const loadDetailRequests = useCallback(
    async (append: boolean, nextCursor: string) => {
      setLoading(true);
      try {
        const firstMember = session.members[0];
        const page = await fetchUsageRequests({
          query: { window: range },
          status,
          session_key: session.bound ? session.session_key : undefined,
          root_id: session.bound ? session.root_id : undefined,
          agent: !session.bound ? firstMember?.agent : undefined,
          agent_session_id: !session.bound ? firstMember?.agent_session_id : undefined,
          limit: 50,
          cursor: append ? nextCursor : "",
        });
        setRequests((prev) => (append ? [...prev, ...page.requests] : page.requests));
        setCursor(page.next_cursor || "");
      } finally {
        setLoading(false);
      }
    },
    [range, session, status],
  );

  useEffect(() => {
    void loadDetailRequests(false, "");
  }, [loadDetailRequests]);

  const href = session.bound && session.root_id && session.session_key ? sessionPageURL(session.root_id, session.session_key) : "";

  return (
    <div
      role="dialog"
      aria-modal="true"
      onClick={onClose}
      style={{ position: "fixed", inset: 0, background: "rgba(15, 23, 42, 0.45)", display: "grid", placeItems: "center", padding: 12, zIndex: 55 }}
    >
      <div
        onClick={(e) => e.stopPropagation()}
        style={{
          ...CARD,
          width: "min(860px, 100%)",
          maxHeight: "88dvh",
          overflowY: "auto",
          display: "grid",
          gap: 14,
          color: "var(--text-primary, #0F172A)",
        }}
      >
        <div style={ROW}>
          <div style={{ minWidth: 0, flex: "1 1 220px" }}>
            <h2 style={{ fontSize: 16, margin: 0, overflowWrap: "anywhere" }}>{session.session_name}</h2>
            <div style={{ ...MUTED, marginTop: 4 }}>
              {[session.root_name, ...session.agents, formatDateTime(session.stat.last_seen_at)].filter(Boolean).join(" · ")}
            </div>
          </div>
          <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
            {href ? (
              <a
                href={href}
                target="_blank"
                rel="noreferrer noopener"
                style={{ fontSize: 12, color: ACCENT_COLOR, textDecoration: "none", whiteSpace: "nowrap" }}
              >
                {t("usage.detail.openSession")} ↗
              </a>
            ) : null}
            <button type="button" onClick={onClose} style={BUTTON_STYLE}>
              {t("usage.detail.close")}
            </button>
          </div>
        </div>

        <div style={{ display: "grid", gap: 8, gridTemplateColumns: "repeat(auto-fit, minmax(min(100%, 130px), 1fr))", fontSize: 13 }}>
          <StatBox label={t("usage.kpi.requests")} value={formatTokens(session.stat.requests)} />
          <StatBox label={t("usage.provider.errors")} value={`${session.stat.errors} (${formatPercent(session.stat.error_rate)})`} />
          <StatBox label={t("usage.kpi.tokens")} value={formatTokens(session.stat.tokens.input + session.stat.tokens.output)} />
          <StatBox label={t("usage.tokens.cacheRead")} value={formatTokens(session.stat.tokens.cache_read)} />
          <StatBox
            label={t("usage.kpi.cost")}
            value={
              session.subscription_only
                ? formatSubscriptionCost(t, session.stat.api_equiv_cost, "usage.subscriptionMonthly")
                : session.has_subscription
                  ? t("usage.subscriptionPlus", {
                      cost: formatMoney(session.stat.cost),
                      subscription: formatSubscriptionCost(t, session.stat.api_equiv_cost),
                    })
                  : formatMoney(session.stat.cost)
            }
          />
          <StatBox label={t("usage.kpi.ttft")} value={formatDuration(session.stat.ttft_p50)} />
        </div>

        <div style={{ overflowX: "auto" }}>
          <h3 style={{ fontSize: 13, margin: "0 0 6px" }}>{t("usage.session.modelsUsed")}</h3>
          <table style={{ width: "100%", borderCollapse: "collapse", fontSize: 12 }}>
            <thead>
              <tr style={MUTED}>
                <th style={{ textAlign: "left", paddingBottom: 4 }}>{t("usage.model.model")}</th>
                <th style={{ textAlign: "right" }}>{t("usage.model.requests")}</th>
                <th style={{ textAlign: "right" }}>{t("usage.provider.errors")}</th>
                <th style={{ textAlign: "right" }}>{t("usage.model.tokens")}</th>
                <th style={{ textAlign: "right" }}>{t("usage.tokens.cacheRead")}</th>
                <th style={{ textAlign: "right" }}>{t("usage.model.cost")}</th>
              </tr>
            </thead>
            <tbody>
              {session.models.map((m) => (
                <tr key={`${m.provider}/${m.model}`} style={{ borderTop: `1px solid ${DIVIDER_COLOR}` }}>
                  <td style={{ padding: "5px 0" }}>
                    {m.model} <span style={MUTED}>{m.provider}</span>
                  </td>
                  <td style={{ textAlign: "right" }}>{formatTokens(m.requests)}</td>
                  <td style={{ textAlign: "right", color: m.errors > 0 ? DANGER_TEXT : undefined }}>{m.errors}</td>
                  <td style={{ textAlign: "right" }}>{formatTokens(m.tokens.input + m.tokens.output)}</td>
                  <td style={{ textAlign: "right" }}>{formatTokens(m.tokens.cache_read)}</td>
                  <td style={{ textAlign: "right" }}>{m.subscription ? formatSubscriptionCost(t, m.api_equiv_cost) : formatMoney(m.cost)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>

        <div>
          <div style={{ ...ROW, marginBottom: 8 }}>
            <h3 style={{ fontSize: 13, margin: 0 }}>{t("usage.session.requestsTitle")}</h3>
            <div style={{ display: "flex", flexWrap: "wrap", gap: 6 }}>
              {DETAIL_FILTERS.map((item) => (
                <button
                  key={item.id || "all"}
                  type="button"
                  onClick={() => setStatus(item.id)}
                  style={{
                    padding: "3px 9px",
                    borderRadius: 999,
                    border: `1px solid ${BORDER_COLOR}`,
                    background: status === item.id ? ACCENT_COLOR : "var(--mindfs-code-bg, #f8fafc)",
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
            <p style={MUTED}>{loading ? t("common.loading") : t("usage.requests.none")}</p>
          ) : (
            <div style={{ display: "grid", gap: 2 }}>
              {requests.map((req) => (
                <button
                  key={req.id}
                  type="button"
                  onClick={() => onSelectRequest(req)}
                  style={{
                    display: "grid",
                    gap: 4,
                    width: "100%",
                    minWidth: 0,
                    padding: "8px 4px",
                    background: "transparent",
                    border: "none",
                    borderBottom: `1px solid ${DIVIDER_COLOR}`,
                    cursor: "pointer",
                    textAlign: "left",
                    color: req.stop_reason === "error" ? DANGER_TEXT : "var(--text-primary, #0F172A)",
                    fontSize: 12,
                  }}
                >
                  <div style={{ display: "flex", justifyContent: "space-between", alignItems: "baseline", gap: 8, flexWrap: "wrap" }}>
                    <span style={{ fontWeight: 500, overflowWrap: "anywhere", minWidth: 0 }}>
                      {req.provider}/{req.model}
                    </span>
                    <span style={{ fontWeight: 600, whiteSpace: "nowrap" }}>
                      {req.subscription ? formatSubscriptionCost(t, req.cost_total) : req.unpriced ? t("usage.unpricedShort") : formatMoney(req.cost_total)}
                    </span>
                  </div>
                  <div style={{ ...MUTED, display: "flex", flexWrap: "wrap", gap: "2px 10px" }}>
                    <span>{formatDateTime(req.timestamp)}</span>
                    <span>{formatDuration(req.ttft_ms)}</span>
                    <span>{formatTokens(req.input_tokens + req.output_tokens)} tok</span>
                    {req.stop_reason === "error" && req.error_message ? (
                      <span style={{ color: DANGER_TEXT, overflowWrap: "anywhere" }}>{req.error_message}</span>
                    ) : null}
                  </div>
                </button>
              ))}
            </div>
          )}

          {cursor ? (
            <button type="button" onClick={() => void loadDetailRequests(true, cursor)} style={{ ...BUTTON_STYLE, marginTop: 8 }}>
              {t("usage.requests.loadMore")}
            </button>
          ) : null}
        </div>
      </div>
    </div>
  );
}

function StatBox({ label, value }: { label: string; value: string }) {
  return (
    <div style={{ border: `1px solid ${BORDER_COLOR}`, background: "var(--mindfs-code-bg, #f8fafc)", borderRadius: 8, padding: "8px 10px" }}>
      <div style={MUTED}>{label}</div>
      <div style={{ fontWeight: 600, marginTop: 2 }}>{value}</div>
    </div>
  );
}
