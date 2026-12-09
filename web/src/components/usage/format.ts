import type { MessageKey, MessageParams } from "../../i18n/types";

const EMPTY = "—";

function toNumber(value: number | null | undefined): number | null {
  // `Number(null)` is 0, so null must be rejected before coercion.
  if (value === null || value === undefined) {
    return null;
  }
  const num = Number(value);
  return Number.isFinite(num) ? num : null;
}

/** Compact token label: `812`, `45.6K`, `12.3M`. Never empty, so totals read as `0`. */
export function formatTokens(value: number | null | undefined): string {
  const num = toNumber(value);
  if (num === null || num <= 0) {
    return "0";
  }
  if (num >= 1_000_000) {
    return `${(num / 1_000_000).toFixed(1)}M`;
  }
  if (num >= 1_000) {
    // 999_950 would otherwise render as `1000.0K`.
    if (num >= 999_950) {
      return `${(num / 1_000_000).toFixed(1)}M`;
    }
    return `${(num / 1_000).toFixed(1)}K`;
  }
  return `${Math.round(num)}`;
}

/**
 * Money label with a fixed USD symbol: `$0`, `$0.50`, `$0.0123`, `$12.35`.
 * Positive amounts below the display floor stay meaningful as `<$0.0001`.
 */
export function formatMoney(value: number | null | undefined): string {
  const num = toNumber(value);
  if (num === null) {
    return EMPTY;
  }
  if (num <= 0) {
    return "$0";
  }
  if (num >= 1) {
    return `$${num.toFixed(2)}`;
  }
  if (num < 0.0001) {
    return "<$0.0001";
  }
  // Four decimals keep sub-cent spend visible; trailing zeros beyond two drop off.
  const text = num.toFixed(4).replace(/(\.\d{2}\d*?)0+$/, "$1");
  return `$${text}`;
}

/**
 * Cost label for subscription spend: `订阅 · API≈$1.23`, where the amount is what
 * the same tokens would cost at list price. Without an equivalent it stays the bare label.
 */
export function formatSubscriptionCost(
  t: (key: MessageKey, params?: MessageParams) => string,
  apiEquiv: number | null | undefined,
  label: "usage.subscriptionShort" | "usage.subscriptionMonthly" = "usage.subscriptionShort",
): string {
  const num = toNumber(apiEquiv);
  if (num === null || num <= 0) {
    return t(label);
  }
  return t("usage.subscriptionApiEquiv", { label: t(label), cost: formatMoney(num) });
}

/**
 * Percent label from a 0..1 ratio. `null` stays `—` on purpose: a cache metric
 * the provider did not report must not read as a real 0%.
 */
export function formatPercent(
  value: number | null | undefined,
  digits = 1,
): string {
  const num = toNumber(value);
  if (num === null) {
    return EMPTY;
  }
  const places = Math.min(4, Math.max(0, Math.trunc(digits)));
  return `${(num * 100).toFixed(places)}%`;
}

/** Duration label: `850ms`, `5.9s`, `1m13s`, `1h02m`. Zero and unknowns are `—`. */
export function formatDuration(ms: number | null | undefined): string {
  const num = toNumber(ms);
  if (num === null || num <= 0) {
    return EMPTY;
  }
  if (num < 1_000) {
    return `${Math.round(num)}ms`;
  }
  if (num < 59_950) {
    return `${(num / 1_000).toFixed(1)}s`;
  }
  const totalSeconds = Math.round(num / 1_000);
  const hours = Math.floor(totalSeconds / 3_600);
  const minutes = Math.floor((totalSeconds % 3_600) / 60);
  const seconds = totalSeconds % 60;
  if (hours > 0) {
    return `${hours}h${`${minutes}`.padStart(2, "0")}m`;
  }
  return `${minutes}m${`${seconds}`.padStart(2, "0")}s`;
}

/** Throughput label: `83.2 tok/s`. Zero and unknowns are `—`. */
export function formatThroughput(value: number | null | undefined): string {
  const num = toNumber(value);
  if (num === null || num <= 0) {
    return EMPTY;
  }
  return `${num.toFixed(1)} tok/s`;
}
