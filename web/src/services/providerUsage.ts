import { appPath, isRelayNodePage } from "./base";
import { e2eeService } from "./e2ee";
import { isBrowserRuntime, isNativeShellRuntime } from "./runtime";

/** Token counters as reported by the agent, mirroring llmstat.Tokens. */
export type UsageTokens = {
  input: number;
  output: number;
  cache_read: number;
  cache_write: number;
};

/** One aggregation bucket: overall, a provider, or a model. */
export type UsageStat = {
  requests: number;
  errors: number;
  timeouts: number;
  error_rate: number;
  timeout_rate: number;
  tokens: UsageTokens;
  cache_reported: boolean;
  cache_rate: number | null;
  cache_savings: number;
  saved_per_1k: number;
  cache_write_cost_share: number;
  cost: number;
  /** What the subscription rows would cost at Anthropic list price; `cost` excludes them. */
  api_equiv_cost: number;
  cost_input: number;
  cost_output: number;
  cost_cache_read: number;
  cost_cache_write: number;
  unpriced: number;
  cost_per_1k: number;
  cost_per_turn: number;
  ttft_p50: number;
  ttft_p90: number;
  duration_p50: number;
  tokens_per_second: number;
  first_seen_at: number;
  last_seen_at: number;
};

/** Subscription plan usage for cclaude / antigravity. Percents are the share
 * of each limit already used (0-100); the API equivalent covers the trailing 30 days. */
export type UsageSubscriptionUsage = {
  plan: string;
  monthly_price_usd: number;
  five_hour_pct: number | null;
  seven_day_pct: number | null;
  five_hour_resets_at_ms: number | null;
  seven_day_resets_at_ms: number | null;
  captured_at_ms: number | null;
  api_equiv_month_to_date_usd: number | null;
  value_multiple: number | null;
};

export type UsageGroupStat = UsageStat & {
  provider?: string;
  model?: string;
  api?: string;
  subscription?: boolean;
  subscription_usage?: UsageSubscriptionUsage | null;
};

export type UsageBucketStat = {
  timestamp: number;
  requests: number;
  errors: number;
  tokens: UsageTokens;
  cost: number;
  api_equiv_cost: number;
  ttft_p50: number;
};

export type UsageOverview = {
  from: number;
  to: number;
  bucket: "hour" | "day";
  overall: UsageStat;
  by_provider: UsageGroupStat[];
  by_model: UsageGroupStat[];
  time_series: UsageBucketStat[];
};

/** One upstream model call, mirroring llmstat.Request. */
export type UsageRequest = {
  id: string;
  session_file: string;
  folder?: string;
  source: "message" | "model_usage" | "antigravity" | "cclaude";
  agent?: string;
  agent_session_id?: string;
  timestamp: number;
  completed_at?: number;
  provider: string;
  model: string;
  api?: string;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  reasoning_tokens: number;
  cost_input: number;
  cost_output: number;
  cost_cache_read: number;
  cost_cache_write: number;
  cost_total: number;
  ttft_ms: number;
  duration_ms: number;
  stop_reason?: string;
  error_message?: string;
  timed_out: boolean;
  unpriced: boolean;
  subscription?: boolean;
  credential_id?: number;
  root_id?: string;
  root_name?: string;
  session_key?: string;
  session_name?: string;
};

export type UsageProviderMeta = {
  name: string;
  site_url?: string;
  group?: string;
  note?: string;
  api?: string;
  base_url?: string;
  has_key: boolean;
  subscription?: boolean;
  monthly_cost?: number;
  models: string[];
};

export type UsageSessionMember = {
  agent: string;
  agent_session_id: string;
};

export type UsageSessionModel = {
  provider: string;
  model: string;
  subscription?: boolean;
  requests: number;
  errors: number;
  tokens: UsageTokens;
  cost: number;
  api_equiv_cost: number;
};

export type UsageSession = {
  id: string;
  bound: boolean;
  title_job?: boolean;
  root_id?: string;
  root_name?: string;
  session_key?: string;
  session_name: string;
  parent_session_key?: string;
  task_id?: string;
  folder?: string;
  agents: string[];
  has_subscription?: boolean;
  subscription_only?: boolean;
  subscription_five_hour_pct?: number;
  subscription_seven_day_pct?: number;
  stat: UsageStat;
  models: UsageSessionModel[];
  last_error?: string;
  last_error_at?: number;
  members: UsageSessionMember[];
};

export type UsageSessionRootOption = {
  id: string;
  name: string;
  count: number;
};

export type UsageSessionList = {
  from: number;
  to: number;
  total: number;
  sessions: UsageSession[];
  roots: UsageSessionRootOption[];
};

export type UsageSessionSortKey = "last_seen" | "cost" | "tokens" | "requests" | "errors";

export type AgyQuotaGroup = {
  key: string;
  label: string;
  models: string;
  weekly_remaining: number;
  weekly_reset_text: string;
  weekly_reset_at_ms?: number;
  five_hour_remaining: number;
  five_hour_reset_text: string;
  five_hour_reset_at_ms?: number;
};

export type AgyQuotaPoint = {
  timestamp: number;
  gemini_weekly?: number;
  gemini_five_hour?: number;
  claude_gpt_weekly?: number;
  claude_gpt_five_hour?: number;
};

export type AgyQuotaSummary = {
  requests: number;
  errors: number;
  tokens: UsageTokens;
  gemini_weekly_delta?: number;
  claude_gpt_weekly_delta?: number;
};

export type AgyQuotaResponse = {
  from: number;
  to: number;
  bucket: "hour" | "day";
  monthly_price_usd: number;
  can_refresh: boolean;
  in_progress: boolean;
  captured_at: number;
  last_error?: string;
  latest: AgyQuotaGroup[];
  history: AgyQuotaPoint[];
  token_series: UsageBucketStat[];
  summary: AgyQuotaSummary;
};

export type UsageBalance = {
  balance: number | null;
  unit?: string;
  text?: string;
  error?: string | null;
};

export type UsageMeta = {
  providers: Record<string, UsageProviderMeta>;
  balance?: Record<string, UsageBalance>;
};

export type UsageStatusFilter = "" | "ok" | "error" | "timeout" | "unpriced";

export type UsageWindow = "24h" | "7d" | "30d";

export type UsageQuery = {
  window: UsageWindow;
  bucket?: "hour" | "day";
  provider?: string;
};

export type UsageRefreshResult = {
  scanned_files?: number;
  parsed_files?: number;
  inserted?: number;
  pruned?: number;
  bad_lines?: number;
  in_progress?: boolean;
};

/** One trigger on the advice curve: `overhead` 0.25 = 25% more than the best. */
export type CompactionCurvePoint = { trigger: number; overhead: number };

/** Per-model compaction threshold advice, mirroring llmstat.CompactionModelAdvice. */
export type CompactionModelAdvice = {
  provider: string;
  model: string;
  requests: number;
  conversations: number;
  compactions: number;
  observed_trigger: number;
  growth_per_call: number;
  residual_tokens: number;
  reread_tokens: number;
  estimate_pooled: boolean;
  context_window: number;
  max_context: number;
  upper_bound: number;
  config_key?: string;
  config_value?: string;
  current_trigger: number;
  current_observed?: boolean;
  best_trigger: number;
  suggested_entry: string;
  current_cost_per_call: number;
  best_cost_per_call: number;
  saving_ratio: number;
  period_saved_tokens: number;
  period_saved_cost: number | null;
  priced: boolean;
  read_weight: number;
  write_weight: number;
  curve: CompactionCurvePoint[];
};

export type CompactionAdvice = { from: number; to: number; models: CompactionModelAdvice[] };

export type ModelHealthStatus = "healthy" | "degraded" | "failing" | "quota_low";

export type ModelHealthEntry = {
  provider: string;
  model?: string;
  key: string;
  status: ModelHealthStatus;
  requests: number;
  errors: number;
  timeouts: number;
  error_rate: number;
  timeout_rate: number;
  consecutive_failures: number;
  remaining_pct?: number;
  quota_low?: boolean;
  quota_window?: string;
  last_error?: string;
  last_seen_at?: number;
};

export type QuotaHealthEntry = {
  provider: string;
  group?: string;
  label?: string;
  models?: string;
  status: "healthy" | "quota_low";
  quota_low: boolean;
  remaining_pct: number;
  window?: string;
  captured_at: number;
  resets_at_ms?: number;
};

export type ModelHealthResponse = {
  window_hours: number;
  from: number;
  to: number;
  generated_at: number;
  providers: Record<string, ModelHealthEntry>;
  models: Record<string, ModelHealthEntry>;
  quotas: Record<string, QuotaHealthEntry>;
  quota_groups: QuotaHealthEntry[];
};

export type ModelHealthBadge = {
  severity: "warning" | "danger";
  kind: "failing" | "degraded" | "quota_low";
  errorRate?: number;
  timeoutRate?: number;
  requests?: number;
  errors?: number;
  timeouts?: number;
  consecutiveFailures?: number;
  remainingPct?: number;
  quotaWindow?: string;
  quotaLow?: boolean;
  lastError?: string;
  sourceKey: string;
};

export type CompactionApplyResult = {
  ok: boolean;
  model: string;
  threshold: string;
  previous?: string;
  backed_up: boolean;
};

const WINDOW_HOURS: Record<UsageWindow, number> = { "24h": 24, "7d": 168, "30d": 720 };

function timezoneName(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "";
  } catch {
    return "";
  }
}

/** Builds the shared query string; `from`/`to` are RFC3339 so the server keeps
 * one time format for requests and responses. */
export function usageRangeParams(query: UsageQuery): string {
  const to = new Date();
  const from = new Date(to.getTime() - WINDOW_HOURS[query.window] * 3600_000);
  const params = new URLSearchParams({
    from: from.toISOString(),
    to: to.toISOString(),
  });
  if (query.bucket) params.set("bucket", query.bucket);
  if (query.provider) params.set("provider", query.provider);
  const tz = timezoneName();
  if (tz) params.set("tz", tz);
  return params.toString();
}

export async function fetchUsageOverview(query: UsageQuery): Promise<UsageOverview> {
  return e2eeService.protectedJSON<UsageOverview>(appPath(`/api/llm-usage/overview?${usageRangeParams(query)}`));
}

export async function fetchCompactionAdvice(query: UsageQuery): Promise<CompactionAdvice> {
  return e2eeService.protectedJSON<CompactionAdvice>(appPath(`/api/llm-usage/compaction?${usageRangeParams(query)}`));
}

export async function fetchUsageMeta(): Promise<UsageMeta> {
  return e2eeService.protectedJSON<UsageMeta>(appPath("/api/llm-usage/meta"));
}

export async function fetchUsageRequests(options: {
  query: UsageQuery;
  status?: UsageStatusFilter;
  session_key?: string;
  root_id?: string;
  agent?: string;
  agent_session_id?: string;
  limit?: number;
  cursor?: string;
}): Promise<{ requests: UsageRequest[]; next_cursor: string }> {
  const params = new URLSearchParams(usageRangeParams(options.query));
  if (options.status) params.set("status", options.status);
  if (options.session_key) params.set("session_key", options.session_key);
  if (options.root_id) params.set("root_id", options.root_id);
  if (options.agent) params.set("agent", options.agent);
  if (options.agent_session_id) params.set("agent_session_id", options.agent_session_id);
  if (options.limit) params.set("limit", String(options.limit));
  if (options.cursor) params.set("cursor", options.cursor);
  return e2eeService.protectedJSON<{ requests: UsageRequest[]; next_cursor: string }>(
    appPath(`/api/llm-usage/requests?${params.toString()}`),
  );
}

export async function fetchUsageSessions(options: {
  query: UsageQuery;
  root_id?: string;
  agent?: string;
  status?: "" | "error";
  q?: string;
  include_external?: boolean;
  include_title_jobs?: boolean;
  sort?: UsageSessionSortKey;
  limit?: number;
  offset?: number;
}): Promise<UsageSessionList> {
  const params = new URLSearchParams(usageRangeParams(options.query));
  if (options.root_id) params.set("root_id", options.root_id);
  if (options.agent) params.set("agent", options.agent);
  if (options.status) params.set("status", options.status);
  if (options.q) params.set("q", options.q);
  if (options.include_external) params.set("include_external", "true");
  if (options.include_title_jobs) params.set("include_title_jobs", "true");
  if (options.sort) params.set("sort", options.sort);
  if (options.limit) params.set("limit", String(options.limit));
  if (options.offset) params.set("offset", String(options.offset));
  return e2eeService.protectedJSON<UsageSessionList>(appPath(`/api/llm-usage/sessions?${params.toString()}`));
}

export async function fetchAgyQuota(query: UsageQuery): Promise<AgyQuotaResponse> {
  return e2eeService.protectedJSON<AgyQuotaResponse>(appPath(`/api/llm-usage/agy-quota?${usageRangeParams(query)}`));
}

export async function refreshAgyQuota(): Promise<{ started: boolean; in_progress: boolean }> {
  return e2eeService.protectedJSON<{ started: boolean; in_progress: boolean }>(appPath("/api/llm-usage/agy-quota/refresh"), {
    method: "POST",
  });
}

export type ClaudeQuotaWindow = {
  key: string;
  utilization: number;
  resets_at_ms?: number;
};

export type ClaudeQuotaPoint = {
  timestamp: number;
  five_hour?: number;
  seven_day?: number;
};

export type ClaudeQuotaResponse = {
  can_refresh: boolean;
  in_progress: boolean;
  last_error?: string;
  captured_at: number;
  plan: string;
  tier: string;
  latest: ClaudeQuotaWindow[];
  history: ClaudeQuotaPoint[];
};

export async function fetchClaudeQuota(query: UsageQuery): Promise<ClaudeQuotaResponse> {
  return e2eeService.protectedJSON<ClaudeQuotaResponse>(appPath(`/api/llm-usage/claude-quota?${usageRangeParams(query)}`));
}

export async function refreshClaudeQuota(): Promise<{ started: boolean; in_progress: boolean }> {
  return e2eeService.protectedJSON<{ started: boolean; in_progress: boolean }>(appPath("/api/llm-usage/claude-quota/refresh"), {
    method: "POST",
  });
}

export async function fetchCCRemoteQuota(query: UsageQuery): Promise<ClaudeQuotaResponse> {
  return e2eeService.protectedJSON<ClaudeQuotaResponse>(appPath(`/api/llm-usage/cc-remote-quota?${usageRangeParams(query)}`));
}

export async function refreshCCRemoteQuota(): Promise<{ started: boolean; in_progress: boolean }> {
  return e2eeService.protectedJSON<{ started: boolean; in_progress: boolean }>(appPath("/api/llm-usage/cc-remote-quota/refresh"), {
    method: "POST",
  });
}

export async function refreshUsage(): Promise<UsageRefreshResult> {
  return e2eeService.protectedJSON<UsageRefreshResult>(appPath("/api/llm-usage/refresh"), { method: "POST" });
}

const MODEL_HEALTH_CACHE_TTL_MS = 60_000;
const LOOPBACK_HOSTS = new Set(["localhost", "127.0.0.1", "::1", "[::1]"]);

let modelHealthCache: { scope: string; data: ModelHealthResponse; fetchedAt: number } | null = null;
let modelHealthInFlight: { scope: string; promise: Promise<ModelHealthResponse | null> } | null = null;

export function getCachedModelHealth(): ModelHealthResponse | null {
  const scope = appPath("/");
  if (modelHealthCache && modelHealthCache.scope === scope && Date.now() - modelHealthCache.fetchedAt < MODEL_HEALTH_CACHE_TTL_MS) {
    return modelHealthCache.data;
  }
  return null;
}

export async function fetchModelHealth(force = false): Promise<ModelHealthResponse | null> {
  const scope = appPath("/");
  const now = Date.now();
  if (!force && modelHealthCache && modelHealthCache.scope === scope && now - modelHealthCache.fetchedAt < MODEL_HEALTH_CACHE_TTL_MS) {
    return modelHealthCache.data;
  }
  if (!force && modelHealthInFlight && modelHealthInFlight.scope === scope) {
    return modelHealthInFlight.promise;
  }
  const promise = e2eeService
    .protectedJSON<ModelHealthResponse>(appPath("/api/llm-usage/model-health"))
    .then((data) => {
      modelHealthCache = { scope, data, fetchedAt: Date.now() };
      return data;
    })
    .catch(() => (modelHealthCache && modelHealthCache.scope === scope ? modelHealthCache.data : null))
    .finally(() => {
      if (modelHealthInFlight?.promise === promise) {
        modelHealthInFlight = null;
      }
    });
  modelHealthInFlight = { scope, promise };
  return promise;
}

function findMapValueInsensitive<T>(record: Record<string, T> | undefined, key: string): T | undefined {
  if (!record || !key) return undefined;
  if (Object.prototype.hasOwnProperty.call(record, key)) return record[key];
  const lower = key.toLowerCase();
  for (const [k, v] of Object.entries(record)) {
    if (k.toLowerCase() === lower) return v;
  }
  return undefined;
}

function healthSeverityRank(entry: ModelHealthEntry | undefined): number {
  if (!entry) return 0;
  if (entry.status === "failing") return 3;
  if (entry.status === "degraded") return 2;
  if (entry.status === "quota_low" || entry.quota_low) return 1;
  return 0;
}

function matchAgyQuotaGroup(health: ModelHealthResponse, modelPart: string): QuotaHealthEntry | undefined {
  const lower = modelPart.toLowerCase();
  const groups = (health.quota_groups || []).filter((g) => g.provider.toLowerCase() === "antigravity");
  if (lower.includes("gemini")) {
    const g = groups.find((item) => item.group === "gemini");
    if (g) return g;
  }
  if (lower.includes("claude") || lower.includes("gpt") || lower.includes("sonnet") || lower.includes("opus")) {
    const g = groups.find((item) => item.group === "claude_gpt");
    if (g) return g;
  }
  return findMapValueInsensitive(health.quotas, "antigravity");
}

export function inferProviderFromLabel(health: ModelHealthResponse | null, label: string): string | undefined {
  if (!health || !label) return undefined;
  const lower = label.toLowerCase();
  const names = new Set<string>([
    ...Object.keys(health.providers || {}),
    ...Object.keys(health.quotas || {}),
  ]);
  let best = "";
  for (const name of names) {
    const trimmed = name.trim();
    if (!trimmed || trimmed.toLowerCase() === "codex") continue;
    if (lower.includes(trimmed.toLowerCase()) && trimmed.length > best.length) {
      best = trimmed;
    }
  }
  return best || undefined;
}

export function resolveModelHealthBadge(
  health: ModelHealthResponse | null,
  option: string,
  providerHint?: string,
): ModelHealthBadge | null {
  if (!health) return null;
  const raw = String(option || "").trim();
  if (!raw) return null;
  const lowerRaw = raw.toLowerCase();
  if (lowerRaw === "codex" || lowerRaw.startsWith("codex/")) return null;

  let providerPart = "";
  let modelPart = raw;
  const slashIdx = raw.indexOf("/");
  if (slashIdx > 0) {
    providerPart = raw.slice(0, slashIdx).trim();
    modelPart = raw.slice(slashIdx + 1).trim();
  } else if (providerHint && providerHint.trim()) {
    providerPart = providerHint.trim();
  }

  let errorEntry: ModelHealthEntry | undefined;
  let quotaEntry: QuotaHealthEntry | undefined;

  if (providerPart) {
    const modelEntry = findMapValueInsensitive(health.models, `${providerPart}/${modelPart}`);
    const providerEntry = findMapValueInsensitive(health.providers, providerPart);
    if (modelEntry && (modelEntry.status === "failing" || modelEntry.status === "degraded")) {
      errorEntry = modelEntry;
    } else if (providerEntry && (providerEntry.status === "failing" || providerEntry.status === "degraded")) {
      errorEntry = providerEntry;
    }
    if (providerPart.toLowerCase() === "antigravity") {
      quotaEntry = matchAgyQuotaGroup(health, modelPart);
    } else {
      quotaEntry = findMapValueInsensitive(health.quotas, providerPart);
    }
  } else {
    const directProvider = findMapValueInsensitive(health.providers, raw);
    if (directProvider && (directProvider.status === "failing" || directProvider.status === "degraded")) {
      errorEntry = directProvider;
    }
    quotaEntry = findMapValueInsensitive(health.quotas, raw);
    for (const entry of Object.values(health.models || {})) {
      if (entry.provider.toLowerCase() === "codex") continue;
      if ((entry.model || "").toLowerCase() === lowerRaw || entry.key.toLowerCase() === lowerRaw) {
        if (healthSeverityRank(entry) > healthSeverityRank(errorEntry)) {
          if (entry.status === "failing" || entry.status === "degraded") {
            errorEntry = entry;
          }
        }
      }
    }
  }

  const hasError = !!errorEntry && (errorEntry.status === "failing" || errorEntry.status === "degraded");
  const hasLowQuota = !!quotaEntry && quotaEntry.quota_low;
  if (!hasError && !hasLowQuota) {
    return null;
  }

  let kind: ModelHealthBadge["kind"];
  let severity: ModelHealthBadge["severity"];
  if (hasError && errorEntry!.status === "failing") {
    kind = "failing";
    severity = "danger";
  } else if (hasLowQuota && quotaEntry!.remaining_pct <= 5) {
    kind = "quota_low";
    severity = "danger";
  } else if (hasError) {
    kind = "degraded";
    severity = "warning";
  } else {
    kind = "quota_low";
    severity = "warning";
  }

  return {
    severity,
    kind,
    errorRate: hasError ? errorEntry!.error_rate : undefined,
    timeoutRate: hasError ? errorEntry!.timeout_rate : undefined,
    requests: hasError ? errorEntry!.requests : undefined,
    errors: hasError ? errorEntry!.errors : undefined,
    timeouts: hasError ? errorEntry!.timeouts : undefined,
    consecutiveFailures: hasError ? errorEntry!.consecutive_failures : undefined,
    remainingPct: hasLowQuota ? quotaEntry!.remaining_pct : undefined,
    quotaWindow: hasLowQuota ? quotaEntry!.window : undefined,
    quotaLow: hasLowQuota || undefined,
    lastError: hasError ? errorEntry!.last_error : undefined,
    sourceKey: (hasError ? errorEntry!.key : quotaEntry!.provider) || raw,
  };
}

export function isLocalDesktopLoopback(): boolean {
  if (!isBrowserRuntime() || isNativeShellRuntime() || isRelayNodePage()) {
    return false;
  }
  return LOOPBACK_HOSTS.has(window.location.hostname.toLowerCase());
}

export async function applyCompactionThreshold(
  model: string,
  threshold: string,
  retried = false,
): Promise<CompactionApplyResult> {
  const requestURL = appPath("/api/llm-usage/compaction/apply");
  const headers = e2eeService.isRequired()
    ? await e2eeService.fileProofHeaders("POST", requestURL, { "Content-Type": "application/json" })
    : new Headers({ "Content-Type": "application/json" });
  const response = await fetch(requestURL, {
    method: "POST",
    headers,
    body: JSON.stringify({ model, threshold }),
  });
  if (response.status === 401 && e2eeService.isRequired() && !retried) {
    const payload = (await response.json().catch(() => ({}))) as { error?: string };
    if (e2eeService.handleServerError(String(payload.error || ""))) {
      return applyCompactionThreshold(model, threshold, true);
    }
    throw new Error(payload.error || `request failed: ${response.status}`);
  }
  if (!response.ok) {
    const payload = (await response.json().catch(() => ({}))) as { error?: string; message?: string };
    throw new Error(String(payload.message || payload.error || `request failed: ${response.status}`));
  }
  return response.json() as Promise<CompactionApplyResult>;
}

export type UsageSortKey = "fastest" | "cheapest" | "stable" | "cache" | "cost" | "requests";
