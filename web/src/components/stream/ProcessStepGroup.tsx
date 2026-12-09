import { memo, useEffect, useMemo, useRef, useState } from "react";
import { useI18n } from "../../i18n";
import type { ToolCall } from "../../services/session";
import type { ProcessGroupTimelineItem } from "./processGroupModel";
import { ThinkingBlock } from "./ThinkingBlock";
import { ToolCallCard, type ToolCallViewCache } from "./ToolCallCard";
import { formatToolDuration } from "./toolCallModel";

type ProcessStepGroupProps = {
  group: ProcessGroupTimelineItem;
  rootPath?: string;
  rootId?: string | null;
  sessionKey?: string | null;
  viewCache: ToolCallViewCache;
  viewCacheKey: string;
  getFallbackResult?: (toolCall: Partial<ToolCall>) => string;
};

const RUNNING_VISIBLE_LIMIT = 5;
const RUNNING_COLLAPSE_THRESHOLD = 6;

export const ProcessStepGroup = memo(function ProcessStepGroup({
  group,
  rootPath,
  rootId,
  sessionKey,
  viewCache,
  viewCacheKey,
  getFallbackResult,
}: ProcessStepGroupProps) {
  const { t } = useI18n();
  const overrideKey = `group-override:${viewCacheKey}`;
  const activeSeenKey = `group-active-seen:${viewCacheKey}`;
  const [manualExpanded, setManualExpanded] = useState<boolean | undefined>(() => {
    if (!group.isGroupActive && viewCache.expanded.get(activeSeenKey)) {
      viewCache.expanded.delete(activeSeenKey);
      viewCache.expanded.delete(overrideKey);
      return undefined;
    }
    return viewCache.expanded.get(overrideKey);
  });
  const [showAllRunning, setShowAllRunning] = useState(false);
  const [nowMs, setNowMs] = useState<number>(() => Date.now());
  const prevActiveRef = useRef(group.isGroupActive);
  const prevOverrideKeyRef = useRef(overrideKey);

  useEffect(() => {
    if (prevOverrideKeyRef.current !== overrideKey) {
      prevOverrideKeyRef.current = overrideKey;
      setManualExpanded(viewCache.expanded.get(overrideKey));
    }
  }, [overrideKey, viewCache]);

  useEffect(() => {
    if (group.isGroupActive) {
      viewCache.expanded.set(activeSeenKey, true);
    } else if (prevActiveRef.current || viewCache.expanded.get(activeSeenKey)) {
      viewCache.expanded.delete(activeSeenKey);
      viewCache.expanded.delete(overrideKey);
      setManualExpanded(undefined);
      setShowAllRunning(false);
    }
    prevActiveRef.current = group.isGroupActive;
  }, [group.isGroupActive, activeSeenKey, overrideKey, viewCache]);

  useEffect(() => {
    if (!group.isGroupActive || !group.startedAtMs) {
      return;
    }
    setNowMs(Date.now());
    const timer = window.setInterval(() => {
      setNowMs(Date.now());
    }, 1000);
    return () => window.clearInterval(timer);
  }, [group.isGroupActive, group.startedAtMs]);

  const expanded = manualExpanded !== undefined ? manualExpanded : group.isGroupActive;

  const toggleExpanded = () => {
    const next = !expanded;
    viewCache.expanded.set(overrideKey, next);
    setManualExpanded(next);
  };

  const summaryLabel = useMemo(() => {
    if (group.toolCount > 0 && group.executeCount === group.toolCount && group.thoughtCount === 0) {
      return group.isGroupActive
        ? t("processGroup.runningCommands", { count: group.executeCount })
        : t("processGroup.ranCommands", { count: group.executeCount });
    }
    if (group.toolCount === 0) {
      return group.isGroupActive
        ? t("processGroup.thinking")
        : t("processGroup.thoughtCount", { count: group.thoughtCount });
    }
    return group.isGroupActive
      ? t("processGroup.runningSteps", { count: group.items.length })
      : t("processGroup.completedSteps", { count: group.items.length });
  }, [group.toolCount, group.executeCount, group.thoughtCount, group.isGroupActive, group.items.length, t]);

  const detailMetaLabel = useMemo(() => {
    if (group.isGroupActive && group.activeStepLabel) {
      return group.activeStepLabel;
    }
    if (group.toolCount > 0 && group.executeCount === group.toolCount && group.thoughtCount === 0) {
      return "";
    }
    if (group.toolCount === 0) {
      return "";
    }
    const parts: string[] = [];
    if (group.executeCount > 0) parts.push(t("processGroup.kindCommand", { count: group.executeCount }));
    if (group.readCount > 0) parts.push(t("processGroup.kindRead", { count: group.readCount }));
    if (group.editCount > 0) parts.push(t("processGroup.kindEdit", { count: group.editCount }));
    if (group.searchCount > 0) parts.push(t("processGroup.kindSearch", { count: group.searchCount }));
    if (group.otherToolCount > 0) parts.push(t("processGroup.kindOther", { count: group.otherToolCount }));
    if (group.thoughtCount > 0) parts.push(t("processGroup.thoughtCount", { count: group.thoughtCount }));
    return parts.join(" · ");
  }, [
    group.isGroupActive,
    group.activeStepLabel,
    group.toolCount,
    group.executeCount,
    group.readCount,
    group.editCount,
    group.searchCount,
    group.otherToolCount,
    group.thoughtCount,
    t,
  ]);

  const durationText = useMemo(() => {
    if (group.isGroupActive && group.startedAtMs) {
      const liveMs = Math.max(group.totalDurationMs ?? 0, nowMs - group.startedAtMs);
      return formatToolDuration(liveMs);
    }
    if (group.totalDurationMs !== null && group.totalDurationMs >= 100) {
      return formatToolDuration(group.totalDurationMs);
    }
    return "";
  }, [group.isGroupActive, group.startedAtMs, group.totalDurationMs, nowMs]);

  const shouldClampRunning =
    group.isGroupActive && group.items.length > RUNNING_COLLAPSE_THRESHOLD && !showAllRunning;
  const visibleItems = shouldClampRunning
    ? group.items.slice(-RUNNING_VISIBLE_LIMIT)
    : group.items;
  const hiddenCount = group.items.length - visibleItems.length;

  return (
    <div style={{ width: "100%", minWidth: 0 }}>
      <button
        type="button"
        onClick={toggleExpanded}
        aria-expanded={expanded}
        style={{
          width: "100%",
          display: "flex",
          alignItems: "center",
          justifyContent: "space-between",
          gap: "8px",
          padding: "5px 8px",
          borderRadius: "8px",
          border: "none",
          background: expanded ? "rgba(148, 163, 184, 0.06)" : "transparent",
          cursor: "pointer",
          fontSize: "12px",
          color: "var(--text-secondary)",
          minWidth: 0,
          textAlign: "left",
          transition: "background 0.15s",
        }}
        onMouseEnter={(e) => {
          e.currentTarget.style.background = "rgba(148, 163, 184, 0.1)";
        }}
        onMouseLeave={(e) => {
          e.currentTarget.style.background = expanded
            ? "rgba(148, 163, 184, 0.06)"
            : "transparent";
        }}
      >
        <span style={{ display: "flex", alignItems: "center", gap: "6px", minWidth: 0, flex: 1 }}>
          <span
            aria-hidden="true"
            style={{
              flexShrink: 0,
              transform: expanded ? "rotate(90deg)" : "rotate(0deg)",
              transition: "transform 0.18s",
              color: "var(--text-secondary)",
              display: "inline-flex",
              alignItems: "center",
            }}
          >
            <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.25" strokeLinecap="round" strokeLinejoin="round">
              <polyline points="9 18 15 12 9 6" />
            </svg>
          </span>
          {group.isGroupActive ? (
            <span
              aria-hidden="true"
              style={{
                width: "6px",
                height: "6px",
                borderRadius: "50%",
                background: "#f59e0b",
                flexShrink: 0,
                animation: "pulse 1s infinite",
              }}
            />
          ) : (
            <span
              aria-hidden="true"
              style={{
                flexShrink: 0,
                display: "inline-flex",
                alignItems: "center",
                color: group.failedCount > 0 ? "#ef4444" : "#22c55e",
              }}
            >
              {group.failedCount > 0 ? (
                <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.3" strokeLinecap="round" strokeLinejoin="round">
                  <circle cx="12" cy="12" r="9" />
                  <line x1="12" y1="8" x2="12" y2="12" />
                  <line x1="12" y1="16" x2="12.01" y2="16" />
                </svg>
              ) : (
                <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round">
                  <polyline points="20 6 9 17 4 12" />
                </svg>
              )}
            </span>
          )}
          <span
            style={{
              fontWeight: 500,
              color: "var(--text-primary)",
              whiteSpace: "nowrap",
              flexShrink: 0,
            }}
          >
            {summaryLabel}
          </span>
          {detailMetaLabel ? (
            <span
              style={{
                fontSize: "11px",
                color: "var(--text-secondary)",
                whiteSpace: "nowrap",
                overflow: "hidden",
                textOverflow: "ellipsis",
                minWidth: 0,
                flex: 1,
              }}
            >
              · {detailMetaLabel}
            </span>
          ) : null}
          {group.failedCount > 0 ? (
            <span
              style={{
                flexShrink: 0,
                fontSize: "10px",
                fontWeight: 600,
                color: "#dc2626",
                background: "rgba(239, 68, 68, 0.1)",
                padding: "1px 6px",
                borderRadius: "999px",
                whiteSpace: "nowrap",
              }}
            >
              {t("processGroup.failedCount", { count: group.failedCount })}
            </span>
          ) : null}
        </span>
        {durationText ? (
          <span
            style={{
              flexShrink: 0,
              fontSize: "11px",
              color: "var(--text-secondary)",
              fontVariantNumeric: "tabular-nums",
              whiteSpace: "nowrap",
            }}
          >
            {durationText}
          </span>
        ) : null}
      </button>

      {expanded && (
        <div
          style={{
            marginLeft: "11px",
            marginTop: "3px",
            paddingLeft: "10px",
            borderLeft: "1.5px solid rgba(148, 163, 184, 0.28)",
            display: "flex",
            flexDirection: "column",
            gap: "2px",
            minWidth: 0,
          }}
        >
          {hiddenCount > 0 ? (
            <button
              type="button"
              onClick={() => setShowAllRunning(true)}
              style={{
                alignSelf: "flex-start",
                border: "none",
                background: "rgba(148, 163, 184, 0.1)",
                color: "var(--text-secondary)",
                borderRadius: "6px",
                padding: "2px 8px",
                marginBottom: "2px",
                fontSize: "11px",
                cursor: "pointer",
              }}
            >
              {t("processGroup.showEarlierSteps", { count: hiddenCount })}
            </button>
          ) : null}
          {visibleItems.map((child, childIndex) => {
            const childKey = `${rootId}:${sessionKey}:${child.id || `${child.type}-${childIndex}`}`;
            if (child.type === "thought") {
              return (
                <ThinkingBlock
                  key={childKey}
                  content={child.content || ""}
                  isActive={Boolean(child.isThoughtActive)}
                  variant="tree"
                  viewCache={viewCache}
                  viewCacheKey={childKey}
                />
              );
            }
            const tc = child.toolCall;
            return (
              <ToolCallCard
                key={childKey}
                kind={tc.kind}
                title={
                  (tc as any).title ||
                  (tc.meta && typeof tc.meta.title === "string" ? (tc.meta.title as string) : "")
                }
                callId={tc.callId || ""}
                status={tc.status || "running"}
                content={tc.content}
                getFallbackResult={getFallbackResult}
                viewCache={viewCache}
                viewCacheKey={childKey}
                locations={tc.locations}
                meta={tc.meta}
                rootPath={rootPath}
                rootId={rootId}
                sessionKey={sessionKey}
                variant="tree"
              />
            );
          })}
        </div>
      )}
    </div>
  );
});
