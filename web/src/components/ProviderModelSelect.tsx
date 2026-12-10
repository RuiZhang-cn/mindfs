import React from "react";
import { createPortal } from "react-dom";
import { useI18n } from "../i18n";
import {
  fetchModelHealth,
  getCachedModelHealth,
  inferProviderFromLabel,
  resolveModelHealthBadge,
  type ModelHealthBadge,
  type ModelHealthResponse,
} from "../services/providerUsage";

type Props = {
  models: string[];
  value: string;
  label: string;
  onChange: (model: string) => void;
  getOptionLabel?: (value: string) => string;
  provider?: string;
  style?: React.CSSProperties;
};

function formatHealthPct(value: number | undefined): string {
  if (typeof value !== "number" || !Number.isFinite(value)) return "0";
  const rounded = Math.round(value);
  return String(Math.max(0, Math.min(100, rounded)));
}

type TranslateFn = ReturnType<typeof useI18n>["t"];

function formatQuotaWindowLabel(t: TranslateFn, windowKey?: string): string {
  switch (String(windowKey || "").toLowerCase()) {
    case "five_hour":
      return t("usage.health.windowFiveHour");
    case "seven_day":
      return t("usage.health.windowSevenDay");
    case "weekly":
      return t("usage.health.windowWeekly");
    default:
      return windowKey || t("usage.health.windowFiveHour");
  }
}

export function formatHealthBadgeText(t: TranslateFn, badge: ModelHealthBadge): string {
  if (badge.kind === "quota_low") {
    return t("usage.health.badgeQuotaLow", { pct: formatHealthPct(badge.remainingPct) });
  }
  const rate = formatHealthPct((badge.errorRate ?? 0) * 100);
  return badge.kind === "failing"
    ? t("usage.health.badgeFailing", { rate })
    : t("usage.health.badgeDegraded", { rate });
}

export function formatHealthTooltip(t: TranslateFn, baseLabel: string, badge: ModelHealthBadge | null): string {
  if (!badge) return baseLabel;
  const parts: string[] = [];
  if (typeof badge.errorRate === "number" && typeof badge.requests === "number" && badge.requests > 0) {
    let text = t("usage.health.tooltipError", {
      rate: formatHealthPct(badge.errorRate * 100),
      errors: badge.errors ?? 0,
      requests: badge.requests,
    });
    if (badge.timeouts && badge.timeouts > 0) {
      text += t("usage.health.tooltipTimeouts", { count: badge.timeouts });
    }
    if (badge.consecutiveFailures && badge.consecutiveFailures >= 2) {
      text += t("usage.health.tooltipConsecutive", { count: badge.consecutiveFailures });
    }
    parts.push(text);
  }
  if (badge.quotaLow && typeof badge.remainingPct === "number") {
    parts.push(
      t("usage.health.tooltipQuota", {
        pct: formatHealthPct(badge.remainingPct),
        window: formatQuotaWindowLabel(t, badge.quotaWindow),
      }),
    );
  }
  if (parts.length === 0) return baseLabel;
  return `${baseLabel} — ${parts.join("；")}`;
}

export function badgeColors(severity: ModelHealthBadge["severity"]): { color: string; background: string; border: string; dot: string } {
  if (severity === "danger") {
    return {
      color: "#dc2626",
      background: "rgba(239, 68, 68, 0.14)",
      border: "1px solid rgba(239, 68, 68, 0.42)",
      dot: "#ef4444",
    };
  }
  return {
    color: "#d97706",
    background: "rgba(245, 158, 11, 0.16)",
    border: "1px solid rgba(245, 158, 11, 0.45)",
    dot: "#f59e0b",
  };
}

export function ProviderModelSelect({
  models,
  value,
  label,
  onChange,
  getOptionLabel = (option) => option,
  provider,
  style,
}: Props) {
  const { t } = useI18n();
  const [open, setOpen] = React.useState(false);
  const [active, setActive] = React.useState(0);
  const [position, setPosition] = React.useState<React.CSSProperties>({});
  const [health, setHealth] = React.useState<ModelHealthResponse | null>(() => getCachedModelHealth());
  const trigger = React.useRef<HTMLButtonElement>(null);
  const menu = React.useRef<HTMLDivElement>(null);
  const id = React.useId();

  React.useEffect(() => {
    if (!open) return;
    let cancelled = false;
    const cached = getCachedModelHealth();
    if (cached) {
      setHealth(cached);
      return;
    }
    void fetchModelHealth().then((data) => {
      if (!cancelled && data) {
        setHealth(data);
      }
    });
    return () => {
      cancelled = true;
    };
  }, [open]);

  React.useLayoutEffect(() => {
    if (!open) return;
    const place = () => {
      const rect = trigger.current?.getBoundingClientRect();
      if (!rect) return;
      const viewport = window.visualViewport;
      const top = viewport?.offsetTop ?? 0;
      const bottom = top + (viewport?.height ?? window.innerHeight);
      const below = bottom - rect.bottom - 8;
      const above = rect.top - top - 8;
      const upwards = below < 180 && above > below;
      const height = Math.max(0, Math.min(240, upwards ? above : below));
      setPosition({
        position: "fixed", left: rect.left, width: rect.width,
        top: upwards ? undefined : rect.bottom + 4,
        bottom: upwards ? window.innerHeight - rect.top + 4 : undefined,
        maxHeight: height,
      });
    };
    place();
    const outside = (event: PointerEvent) => {
      if (!trigger.current?.contains(event.target as Node) && !menu.current?.contains(event.target as Node)) setOpen(false);
    };
    const scroll = (event: Event) => {
      if (!menu.current?.contains(event.target as Node)) place();
    };
    document.addEventListener("pointerdown", outside);
    window.addEventListener("scroll", scroll, true);
    window.addEventListener("resize", place);
    window.visualViewport?.addEventListener("resize", place);
    window.visualViewport?.addEventListener("scroll", place);
    return () => {
      document.removeEventListener("pointerdown", outside);
      window.removeEventListener("scroll", scroll, true);
      window.removeEventListener("resize", place);
      window.visualViewport?.removeEventListener("resize", place);
      window.visualViewport?.removeEventListener("scroll", place);
    };
  }, [open]);

  React.useEffect(() => {
    if (open) menu.current?.querySelector<HTMLElement>(`[data-index="${active}"]`)?.scrollIntoView({ block: "nearest" });
  }, [open, active]);

  const effectiveProvider = React.useMemo(
    () => provider || inferProviderFromLabel(health, label),
    [health, label, provider],
  );
  const selectedBadge = React.useMemo(
    () => resolveModelHealthBadge(health, value, effectiveProvider),
    [health, value, effectiveProvider],
  );
  const selectedLabel = getOptionLabel(value);
  const selectedTitle = formatHealthTooltip(t, selectedLabel, selectedBadge);

  const show = () => {
    setActive(Math.max(0, models.indexOf(value)));
    setOpen(true);
  };
  const select = (model: string) => {
    onChange(model);
    setOpen(false);
    trigger.current?.focus();
  };

  return (
    <>
      <button
        ref={trigger}
        type="button"
        role="combobox"
        aria-label={label}
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-controls={open ? id : undefined}
        aria-activedescendant={open ? `${id}-${active}` : undefined}
        title={selectedTitle}
        onBlur={() => setOpen(false)}
        onClick={(event) => { event.stopPropagation(); if (open) setOpen(false); else show(); }}
        onKeyDown={(event) => {
          if (["ArrowDown", "ArrowUp", "Home", "End", "Escape", "Enter", " "].includes(event.key)) {
            event.stopPropagation();
            event.preventDefault();
            if (event.key === "Escape") setOpen(false);
            else if (!open) show();
            else if (event.key === "Enter" || event.key === " ") { if (models[active]) select(models[active]); }
            else if (event.key === "Home") setActive(0);
            else if (event.key === "End") setActive(models.length - 1);
            else setActive((index) => Math.max(0, Math.min(models.length - 1, index + (event.key === "ArrowDown" ? 1 : -1))));
          }
        }}
        style={{ flex: 1, minWidth: 0, height: "22px", minHeight: 0, boxSizing: "border-box", padding: "0 6px", border: "1px solid var(--border-color)", borderRadius: "6px", background: "var(--menu-bg)", color: "var(--text-primary)", display: "flex", alignItems: "center", gap: "4px", fontSize: "11px", cursor: "pointer", ...style }}
      >
        {selectedBadge ? (
          <span
            aria-hidden="true"
            style={{
              width: "6px",
              height: "6px",
              borderRadius: "999px",
              flexShrink: 0,
              background: badgeColors(selectedBadge.severity).dot,
            }}
          />
        ) : null}
        <span style={{ flex: 1, minWidth: 0, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", textAlign: "left" }}>{selectedLabel}</span>
        <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden="true" style={{ flexShrink: 0 }}><path d="m6 9 6 6 6-6" /></svg>
      </button>
      {open && createPortal(
        <div
          ref={menu} id={id} role="listbox" aria-label={label}
          onMouseDown={(event) => { event.preventDefault(); event.stopPropagation(); }}
          onClick={(event) => event.stopPropagation()}
          style={{ ...position, zIndex: 10000, boxSizing: "border-box", overflowY: "auto", overscrollBehavior: "contain", padding: "3px", border: "1px solid var(--menu-border)", borderRadius: "6px", background: "var(--menu-bg)", boxShadow: "0 6px 20px rgba(0,0,0,0.18)" }}
        >
          {models.map((model, index) => {
            const optionLabel = getOptionLabel(model);
            const badge = resolveModelHealthBadge(health, model, effectiveProvider);
            const optionTitle = formatHealthTooltip(t, optionLabel, badge);
            const colors = badge ? badgeColors(badge.severity) : null;
            return (
              <div
                key={model} id={`${id}-${index}`} role="option" aria-selected={model === value} data-index={index}
                title={optionTitle}
                onClick={() => select(model)}
                style={{
                  padding: "7px 6px",
                  fontSize: "12px",
                  lineHeight: "18px",
                  borderRadius: "4px",
                  cursor: "pointer",
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "space-between",
                  gap: "6px",
                  background: index === active ? "var(--selection-bg)" : "transparent",
                  color: model === value ? "var(--accent-color)" : "var(--text-primary)",
                }}
              >
                <span style={{ flex: 1, minWidth: 0, overflowWrap: "anywhere" }}>{optionLabel}</span>
                {badge && colors ? (
                  <span
                    title={optionTitle}
                    aria-label={optionTitle}
                    data-health-severity={badge.severity}
                    data-health-kind={badge.kind}
                    style={{
                      flexShrink: 0,
                      display: "inline-flex",
                      alignItems: "center",
                      gap: "4px",
                      padding: "1px 6px",
                      borderRadius: "999px",
                      fontSize: "10px",
                      fontWeight: 700,
                      lineHeight: "15px",
                      whiteSpace: "nowrap",
                      color: colors.color,
                      background: colors.background,
                      border: colors.border,
                    }}
                  >
                    <span style={{ width: "5px", height: "5px", borderRadius: "999px", background: colors.dot }} />
                    {formatHealthBadgeText(t, badge)}
                  </span>
                ) : null}
              </div>
            );
          })}
        </div>, document.body,
      )}
    </>
  );
}
