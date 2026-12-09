import { memo, useEffect, useRef, useState } from "react";
import { useI18n } from "../../i18n";
import type { ToolCallViewCache } from "./ToolCallCard";

type ThinkingBlockProps = {
  content: string;
  isActive?: boolean;
  defaultExpanded?: boolean;
  onExpandedChange?: (expanded: boolean) => void;
  variant?: "card" | "tree";
  viewCache?: ToolCallViewCache;
  viewCacheKey?: string;
};

export const ThinkingBlock = memo(function ThinkingBlock({
  content,
  isActive = false,
  defaultExpanded = false,
  onExpandedChange,
  variant = "card",
  viewCache,
  viewCacheKey,
}: ThinkingBlockProps) {
  const { t } = useI18n();
  const overrideKey = viewCacheKey ? `thought-override:${viewCacheKey}` : "";
  const activeSeenKey = viewCacheKey ? `thought-active-seen:${viewCacheKey}` : "";
  const [manualExpanded, setManualExpanded] = useState<boolean | undefined>(() => {
    if (!viewCache || !overrideKey || !activeSeenKey) {
      return undefined;
    }
    if (!isActive && viewCache.expanded.get(activeSeenKey)) {
      viewCache.expanded.delete(activeSeenKey);
      viewCache.expanded.delete(overrideKey);
      return undefined;
    }
    return viewCache.expanded.get(overrideKey);
  });
  const [fallbackExpanded, setFallbackExpanded] = useState(() => Boolean(isActive) || defaultExpanded);
  const prevActiveRef = useRef(Boolean(isActive));
  const prevOverrideKeyRef = useRef(overrideKey);

  useEffect(() => {
    if (!viewCache || !overrideKey) {
      return;
    }
    if (prevOverrideKeyRef.current !== overrideKey) {
      prevOverrideKeyRef.current = overrideKey;
      setManualExpanded(viewCache.expanded.get(overrideKey));
    }
  }, [overrideKey, viewCache]);

  useEffect(() => {
    if (!viewCache || !activeSeenKey || !overrideKey) {
      if (isActive) {
        setFallbackExpanded(true);
      } else if (!defaultExpanded) {
        setFallbackExpanded(false);
      }
      return;
    }
    if (isActive) {
      viewCache.expanded.set(activeSeenKey, true);
    } else if (prevActiveRef.current || viewCache.expanded.get(activeSeenKey)) {
      viewCache.expanded.delete(activeSeenKey);
      viewCache.expanded.delete(overrideKey);
      setManualExpanded(undefined);
    }
    prevActiveRef.current = Boolean(isActive);
  }, [isActive, activeSeenKey, overrideKey, viewCache, defaultExpanded]);

  if (!content) return null;

  const isTree = variant === "tree";
  const expanded = viewCache && overrideKey
    ? (manualExpanded !== undefined ? manualExpanded : (Boolean(isActive) || defaultExpanded))
    : fallbackExpanded;

  const toggleExpanded = () => {
    const next = !expanded;
    onExpandedChange?.(next);
    if (viewCache && overrideKey) {
      viewCache.expanded.set(overrideKey, next);
      setManualExpanded(next);
    } else {
      setFallbackExpanded(next);
    }
  };

  return (
    <div
      style={{
        borderRadius: isTree ? "6px" : "8px",
        border: isTree ? "none" : "1px solid rgba(148, 163, 184, 0.22)",
        background: isTree ? "transparent" : "var(--content-bg)",
        overflow: "hidden",
      }}
    >
      <button
        type="button"
        onClick={toggleExpanded}
        style={{
          width: "100%",
          display: "flex",
          alignItems: "center",
          gap: "5px",
          justifyContent: "space-between",
          padding: isTree ? "4px 6px" : "6px 8px",
          borderRadius: isTree ? "6px" : undefined,
          background: "none",
          border: "none",
          cursor: "pointer",
          fontSize: "12px",
          color: "#8b5cf6",
          fontWeight: 500,
          whiteSpace: "nowrap",
          overflow: "hidden",
        }}
      >
        <span style={{ display: "inline-flex", alignItems: "center", gap: "5px", minWidth: 0, flex: 1 }}>
          {isActive ? (
            <span
              aria-hidden="true"
              style={{
                width: "6px",
                height: "6px",
                borderRadius: "50%",
                background: "#8b5cf6",
                flexShrink: 0,
                animation: "pulse 1s infinite",
              }}
            />
          ) : null}
          <span style={{ overflow: "hidden", textOverflow: "ellipsis" }}>
            {isActive ? t("thinking.activeTitle") : t("thinking.title")}
          </span>
          <span style={{ color: "var(--text-secondary)", fontWeight: 400, flexShrink: 0 }}>
            ({t("common.characterCount", { count: content.length })})
          </span>
        </span>
        <span
          style={{
            flexShrink: 0,
            transform: expanded ? "rotate(90deg)" : "rotate(0deg)",
            transition: "transform 0.2s",
            color: "var(--text-secondary)",
            display: "inline-flex",
            alignItems: "center",
          }}
        >
          <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.25" strokeLinecap="round" strokeLinejoin="round">
            <polyline points="9 18 15 12 9 6" />
          </svg>
        </span>
      </button>

      {expanded && (
        <div
          style={{
            margin: isTree ? "2px 0 4px 18px" : undefined,
            padding: isTree ? "8px 10px" : "0 10px 10px",
            borderRadius: isTree ? "8px" : undefined,
            background: isTree ? "rgba(148, 163, 184, 0.08)" : undefined,
            border: isTree ? "1px solid rgba(148, 163, 184, 0.16)" : undefined,
            fontSize: "12px",
            lineHeight: 1.5,
            color: "var(--text-secondary)",
            whiteSpace: "pre-wrap",
            wordBreak: "break-word",
            maxHeight: "200px",
            overflow: "auto",
          }}
        >
          {content}
        </div>
      )}
    </div>
  );
});
