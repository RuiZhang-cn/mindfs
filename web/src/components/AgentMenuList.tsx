import React, { useCallback, useEffect, useRef, useState } from "react";
import { AgentIcon } from "./AgentIcon";
import {
  fetchAgents,
  smokeAgent,
  type AgentSmokeResult,
  type AgentStatus,
} from "../services/agents";
import { useI18n } from "../i18n";

type AgentMenuListProps = {
  agents: AgentStatus[];
  selectedAgent?: string;
  maxHeight?: string;
  renderEnd?: (agent: AgentStatus) => React.ReactNode;
  onSelect: (agentName: string) => void;
  onSmokeComplete?: (result: AgentSmokeResult) => void;
};

type SmokeToastState = {
  agent: string;
  ok: boolean;
  message: string;
};

export function isAvailableACPAgent(agent: AgentStatus): boolean {
  if (!agent.installed && !agent.available) {
    return false;
  }
  const protocol = String(agent.protocol || "").trim().toLowerCase();
  if (protocol) {
    return protocol === "acp";
  }
  const name = String(agent.name || "").trim().toLowerCase();
  return name !== "claude" && name !== "codex";
}

export function parseSmokeFailure(result: AgentSmokeResult): { stage: string; detail: string } {
  const rawError = String(result.error || "").trim();
  const explicitStage = String(result.stage || "").trim();
  if (explicitStage) {
    const prefix = `${explicitStage}:`;
    const detail = rawError.toLowerCase().startsWith(prefix.toLowerCase())
      ? rawError.slice(prefix.length).trim()
      : rawError;
    return { stage: explicitStage, detail };
  }
  const match = rawError.match(/^([a-z_]+):\s*(.+)$/i);
  if (match) {
    return { stage: match[1], detail: match[2].trim() };
  }
  return { stage: "", detail: rawError };
}

export function SmokeSpinnerIcon({ spinning }: { spinning: boolean }) {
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
        animation: spinning ? "agent-menu-smoke-spin 0.8s linear infinite" : undefined,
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

export function AgentMenuList({
  agents,
  selectedAgent = "",
  maxHeight = "180px",
  renderEnd,
  onSelect,
  onSmokeComplete,
}: AgentMenuListProps) {
  const { t } = useI18n();
  const [smokingAgents, setSmokingAgents] = useState<Record<string, boolean>>({});
  const [smokeResults, setSmokeResults] = useState<Record<string, AgentSmokeResult>>({});
  const [toast, setToast] = useState<SmokeToastState | null>(null);
  const mountedRef = useRef(true);
  const toastTimerRef = useRef<number | null>(null);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      if (toastTimerRef.current !== null) {
        window.clearTimeout(toastTimerRef.current);
      }
    };
  }, []);

  const formatSmokeSummary = useCallback(
    (agentName: string, result: AgentSmokeResult): string => {
      if (result.ok) {
        const parts: string[] = [t("agent.smokeSuccess", { name: agentName })];
        const cleanVersion = String(result.version || "").trim().replace(/^v/i, "");
        if (cleanVersion) {
          parts.push(t("agent.smokeVersion", { version: cleanVersion }));
        }
        parts.push(t("agent.smokeLatency", { ms: Math.max(0, Math.round(result.latency_ms || 0)) }));
        parts.push(t("agent.smokeRecycled", { count: result.recycled_idle_count || 0 }));
        if ((result.active_kept_count || 0) > 0) {
          parts.push(t("agent.smokeActiveKept", { count: result.active_kept_count }));
        }
        if ((result.model_count || 0) > 0) {
          parts.push(t("agent.smokeModels", { count: result.model_count }));
        }
        return parts.join(" · ");
      }
      const { stage, detail } = parseSmokeFailure(result);
      const reason = detail || t("agent.smokeUnknownError");
      const base = stage
        ? t("agent.smokeFailedStage", { name: agentName, stage, error: reason })
        : t("agent.smokeFailedReason", { name: agentName, error: reason });
      const extras: string[] = [];
      if ((result.latency_ms || 0) > 0) {
        extras.push(t("agent.smokeLatency", { ms: Math.round(result.latency_ms) }));
      }
      if ((result.recycled_idle_count || 0) > 0) {
        extras.push(t("agent.smokeRecycled", { count: result.recycled_idle_count }));
      }
      return extras.length > 0 ? `${base} (${extras.join(" · ")})` : base;
    },
    [t],
  );

  const showToast = useCallback((next: SmokeToastState) => {
    setToast(next);
    if (toastTimerRef.current !== null) {
      window.clearTimeout(toastTimerRef.current);
    }
    toastTimerRef.current = window.setTimeout(() => {
      if (mountedRef.current) {
        setToast((current) => (current === next ? null : current));
      }
    }, 8000);
  }, []);

  const handleSmoke = useCallback(
    async (agentName: string) => {
      if (smokingAgents[agentName]) {
        return;
      }
      setSmokingAgents((prev) => ({ ...prev, [agentName]: true }));
      try {
        const result = await smokeAgent(agentName);
        if (!mountedRef.current) {
          return;
        }
        setSmokeResults((prev) => ({ ...prev, [agentName]: result }));
        showToast({
          agent: agentName,
          ok: result.ok,
          message: formatSmokeSummary(agentName, result),
        });
        onSmokeComplete?.(result);
        void fetchAgents(true);
      } catch (err) {
        if (!mountedRef.current) {
          return;
        }
        const message = err instanceof Error ? err.message : String(err || "");
        const fallback: AgentSmokeResult = {
          ok: false,
          agent: agentName,
          version: "",
          latency_ms: 0,
          model_count: 0,
          recycled_idle_count: 0,
          active_kept_count: 0,
          stage: "request",
          error: message || t("agent.smokeUnknownError"),
        };
        setSmokeResults((prev) => ({ ...prev, [agentName]: fallback }));
        showToast({
          agent: agentName,
          ok: false,
          message: formatSmokeSummary(agentName, fallback),
        });
        onSmokeComplete?.(fallback);
      } finally {
        if (mountedRef.current) {
          setSmokingAgents((prev) => {
            if (!prev[agentName]) {
              return prev;
            }
            const next = { ...prev };
            delete next[agentName];
            return next;
          });
        }
      }
    },
    [formatSmokeSummary, onSmokeComplete, showToast, smokingAgents, t],
  );

  return (
    <div
      style={{
        display: "flex",
        flexDirection: "column",
        gap: "4px",
      }}
    >
      <style>{`
        @keyframes agent-menu-smoke-spin {
          from { transform: rotate(0deg); }
          to { transform: rotate(360deg); }
        }
      `}</style>
      {toast ? (
        <div
          role={toast.ok ? "status" : "alert"}
          style={{
            fontSize: "11px",
            lineHeight: 1.4,
            padding: "6px 8px",
            borderRadius: "7px",
            border: toast.ok
              ? "1px solid rgba(22, 163, 74, 0.28)"
              : "1px solid rgba(220, 38, 38, 0.32)",
            background: toast.ok
              ? "rgba(22, 163, 74, 0.08)"
              : "rgba(220, 38, 38, 0.08)",
            color: toast.ok ? "#15803d" : "#dc2626",
            wordBreak: "break-word",
          }}
        >
          {toast.message}
        </div>
      ) : null}
      <div
        style={{
          display: "flex",
          flexDirection: "column",
          gap: "4px",
          maxHeight,
          overflow: "auto",
        }}
      >
        {agents.map((item) => {
          const selected = item.name === selectedAgent;
          const canSmoke = isAvailableACPAgent(item);
          const smoking = !!smokingAgents[item.name];
          const smokeResult = smokeResults[item.name];
          return (
            <div
              key={item.name}
              style={{
                display: "flex",
                flexDirection: "column",
                gap: "3px",
              }}
            >
              <div
                role="button"
                tabIndex={0}
                onClick={() => onSelect(item.name)}
                onKeyDown={(event) => {
                  if (event.key === "Enter" || event.key === " ") {
                    event.preventDefault();
                    onSelect(item.name);
                  }
                }}
                style={{
                  display: "flex",
                  alignItems: "center",
                  gap: "8px",
                  width: "100%",
                  border: "1px solid transparent",
                  background: selected ? "rgba(59, 130, 246, 0.1)" : "transparent",
                  color: selected ? "var(--accent-color)" : "var(--text-primary)",
                  borderRadius: "8px",
                  padding: "8px 10px",
                  cursor: "pointer",
                  textAlign: "left",
                  opacity: 1,
                }}
              >
                <AgentIcon
                  agentName={item.name}
                  style={{ width: "14px", height: "14px", display: "block" }}
                />
                <span
                  style={{
                    flex: 1,
                    minWidth: 0,
                    fontSize: "12px",
                    fontWeight: 500,
                    overflow: "hidden",
                    textOverflow: "ellipsis",
                    whiteSpace: "nowrap",
                  }}
                >
                  {item.name}
                </span>
                {!item.available ? (
                  <span
                    aria-label={t("agent.notReady")}
                    title={t("agent.notReady")}
                    style={{
                      minWidth: "11px",
                      height: "11px",
                      padding: "0 2px",
                      borderRadius: "50%",
                      background: "#d97706",
                      color: "#fff",
                      fontSize: "9px",
                      lineHeight: "11px",
                      textAlign: "center",
                      flexShrink: 0,
                      fontWeight: 700,
                    }}
                  >
                    !
                  </span>
                ) : null}
                {canSmoke ? (
                  <button
                    type="button"
                    disabled={smoking}
                    title={t("agent.smokeRefreshTitle", { name: item.name })}
                    aria-label={t("agent.smokeRefreshTitle", { name: item.name })}
                    onClick={(event) => {
                      event.stopPropagation();
                      void handleSmoke(item.name);
                    }}
                    onKeyDown={(event) => {
                      event.stopPropagation();
                    }}
                    style={{
                      display: "inline-flex",
                      alignItems: "center",
                      gap: "3px",
                      padding: "2px 6px",
                      height: "20px",
                      borderRadius: "5px",
                      border: "1px solid var(--border-color)",
                      background: "transparent",
                      color: smoking ? "var(--accent-color)" : "var(--text-secondary)",
                      fontSize: "10px",
                      lineHeight: "12px",
                      cursor: smoking ? "wait" : "pointer",
                      opacity: smoking ? 0.75 : 1,
                      flexShrink: 0,
                      whiteSpace: "nowrap",
                    }}
                  >
                    <SmokeSpinnerIcon spinning={smoking} />
                    <span>{t(smoking ? "agent.smokeRefreshing" : "agent.smokeRefresh")}</span>
                  </button>
                ) : null}
                {renderEnd ? renderEnd(item) : null}
              </div>
              {smokeResult ? (
                <div
                  role={smokeResult.ok ? "status" : "alert"}
                  style={{
                    fontSize: "10px",
                    lineHeight: 1.35,
                    padding: "3px 8px",
                    marginLeft: "6px",
                    marginRight: "4px",
                    borderRadius: "6px",
                    background: smokeResult.ok
                      ? "rgba(22, 163, 74, 0.08)"
                      : "rgba(220, 38, 38, 0.08)",
                    color: smokeResult.ok ? "#15803d" : "#dc2626",
                    wordBreak: "break-word",
                  }}
                >
                  {formatSmokeSummary(item.name, smokeResult)}
                </div>
              ) : null}
            </div>
          );
        })}
      </div>
    </div>
  );
}
