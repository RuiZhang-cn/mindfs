import type { UsageGroupStat, UsageSortKey } from "./providerUsage";

/** Providers with fewer calls than this are shown but never ranked: a couple of
 * requests cannot make a provider "the fastest". */
export const USAGE_RANK_MIN_SAMPLES = 10;

/** Why a group cannot compete on a given axis. `null` means rankable. */
export function unrankableReason(group: UsageGroupStat, key: UsageSortKey): string | null {
  switch (key) {
    case "cost":
    case "requests":
      return null;
    case "fastest":
      if (group.requests < USAGE_RANK_MIN_SAMPLES) return "usage.provider.samples";
      return group.ttft_p50 > 0 ? null : "usage.provider.noTtft";
    case "cheapest":
      if (group.subscription || group.provider === "antigravity") return "usage.provider.subscription";
      if (group.requests < USAGE_RANK_MIN_SAMPLES) return "usage.provider.samples";
      return group.cost_per_1k > 0 ? null : "usage.provider.unpriced";
    case "stable":
      if (group.requests < USAGE_RANK_MIN_SAMPLES) return "usage.provider.samples";
      return null;
    case "cache":
      if (group.requests < USAGE_RANK_MIN_SAMPLES) return "usage.provider.samples";
      return group.cache_reported && group.cache_rate !== null ? null : "usage.cacheNotReported";
  }
}

/** Orders provider groups for the leaderboard selector.
 *
 * Groups that cannot answer the selected question (no TTFT samples, no price,
 * no cache report, or too few calls) go after every rankable group instead of
 * winning by virtue of a zero: a provider with two calls and no first-token
 * timing is not "the fastest". Within each partition the order is by the metric
 * and then by call volume. */
export function sortProviderGroups(groups: UsageGroupStat[], key: UsageSortKey): UsageGroupStat[] {
  const ranked = [...groups];
  ranked.sort((a, b) => {
    const aOut = unrankableReason(a, key) !== null;
    const bOut = unrankableReason(b, key) !== null;
    if (aOut !== bOut) return aOut ? 1 : -1;
    if (aOut && bOut) return b.requests - a.requests || b.last_seen_at - a.last_seen_at;

    switch (key) {
      case "cheapest":
        return a.cost_per_1k - b.cost_per_1k || b.requests - a.requests;
      case "stable":
        return a.error_rate - b.error_rate || b.requests - a.requests;
      case "cache": {
        const aRate = a.cache_rate ?? 0;
        const bRate = b.cache_rate ?? 0;
        return bRate - aRate || b.requests - a.requests;
      }
      case "cost":
        return b.cost - a.cost || b.requests - a.requests;
      case "requests":
        return b.requests - a.requests;
      default:
        return a.ttft_p50 - b.ttft_p50 || b.requests - a.requests;
    }
  });
  return ranked;
}
