import { appPath } from "./base";
import { e2eeService } from "./e2ee";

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

export async function refreshUsage(): Promise<UsageRefreshResult> {
  return e2eeService.protectedJSON<UsageRefreshResult>(appPath("/api/llm-usage/refresh"), { method: "POST" });
}

export type UsageSortKey = "fastest" | "cheapest" | "stable" | "cache" | "cost" | "requests";
