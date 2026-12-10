export type AttentionState =
  | "idle"
  | "running"
  | "waiting_input"
  | "done_unread"
  | "error_unread";

export type AttentionAwareSession = {
  key?: string;
  session_key?: string;
  root_id?: string;
  updated_at?: string;
  created_at?: string;
  pinned_at?: string | null;
  pending?: boolean;
  attention_state?: AttentionState | string | null;
};

export type AttentionAwareGroup<T extends AttentionAwareSession = AttentionAwareSession> = {
  rootId: string;
  rootName: string;
  latestSessionTime?: string;
  sessions: T[];
  totalCount: number;
};

export function normalizeAttentionState(value: unknown): AttentionState {
  if (typeof value !== "string") {
    return "idle";
  }
  switch (value.trim()) {
    case "running":
      return "running";
    case "waiting_input":
      return "waiting_input";
    case "done_unread":
      return "done_unread";
    case "error_unread":
      return "error_unread";
    default:
      return "idle";
  }
}

export function isUnreadAttentionState(state: AttentionState): boolean {
  return state === "done_unread" || state === "error_unread";
}

export function isInboxAttentionState(state: AttentionState): boolean {
  return (
    state === "waiting_input" ||
    state === "error_unread" ||
    state === "done_unread"
  );
}

export function resolveSessionAttentionState(
  session: Pick<AttentionAwareSession, "attention_state" | "pending"> | null | undefined,
): AttentionState {
  if (!session) {
    return "idle";
  }
  const normalized = normalizeAttentionState(session.attention_state);
  if (normalized === "waiting_input") {
    return "waiting_input";
  }
  if (session.pending === true) {
    return "running";
  }
  return normalized;
}

export function attentionInboxPriority(state: AttentionState): number {
  switch (state) {
    case "waiting_input":
      return 0;
    case "error_unread":
      return 1;
    case "done_unread":
      return 2;
    case "running":
      return 3;
    default:
      return 4;
  }
}

function sessionTimestamp(session: AttentionAwareSession): number {
  return (
    Date.parse(String(session.updated_at || "")) ||
    Date.parse(String(session.created_at || "")) ||
    0
  );
}

function sessionIdentity(session: AttentionAwareSession): string {
  return String(session.key || session.session_key || "");
}

export function compareInboxSessions(
  left: AttentionAwareSession,
  right: AttentionAwareSession,
): number {
  const leftPriority = attentionInboxPriority(resolveSessionAttentionState(left));
  const rightPriority = attentionInboxPriority(resolveSessionAttentionState(right));
  if (leftPriority !== rightPriority) {
    return leftPriority - rightPriority;
  }
  const timeDelta = sessionTimestamp(right) - sessionTimestamp(left);
  if (timeDelta !== 0) {
    return timeDelta;
  }
  const rootCompare = String(left.root_id || "").localeCompare(String(right.root_id || ""));
  if (rootCompare !== 0) {
    return rootCompare;
  }
  return sessionIdentity(left).localeCompare(sessionIdentity(right));
}

export function countInboxSessions(
  sessions: ReadonlyArray<Pick<AttentionAwareSession, "attention_state" | "pending">>,
): number {
  let count = 0;
  for (const session of sessions) {
    if (isInboxAttentionState(resolveSessionAttentionState(session))) {
      count += 1;
    }
  }
  return count;
}

export function countInboxSessionsInGroups(
  groups: ReadonlyArray<{ sessions: ReadonlyArray<Pick<AttentionAwareSession, "attention_state" | "pending">> }>,
): number {
  let count = 0;
  for (const group of groups) {
    count += countInboxSessions(group.sessions);
  }
  return count;
}

export function filterAndSortInboxSessions<T extends AttentionAwareSession>(
  sessions: ReadonlyArray<T>,
): T[] {
  return sessions
    .filter((session) => isInboxAttentionState(resolveSessionAttentionState(session)))
    .slice()
    .sort(compareInboxSessions);
}

export function filterAndSortInboxGroups<
  T extends AttentionAwareSession,
  G extends AttentionAwareGroup<T>,
>(groups: ReadonlyArray<G>): G[] {
  const filtered: G[] = [];
  for (const group of groups) {
    const matching = filterAndSortInboxSessions(group.sessions);
    if (matching.length === 0) {
      continue;
    }
    filtered.push({
      ...group,
      sessions: matching,
    });
  }
  return filtered.sort((left, right) => {
    const leftTop = left.sessions[0];
    const rightTop = right.sessions[0];
    if (leftTop && rightTop) {
      const cmp = compareInboxSessions(leftTop, rightTop);
      if (cmp !== 0) {
        return cmp;
      }
    }
    return left.rootId.localeCompare(right.rootId);
  });
}

export function shouldAutoAckSession(params: {
  sessionKey: string;
  rootId?: string;
  activeSessionKey?: string;
  activeRootId?: string;
  state: AttentionState;
  mainView?: string;
}): boolean {
  const key = String(params.sessionKey || "").trim();
  const activeKey = String(params.activeSessionKey || "").trim();
  if (!key || !activeKey || key !== activeKey) {
    return false;
  }
  if (!isUnreadAttentionState(params.state)) {
    return false;
  }
  const root = String(params.rootId || "").trim();
  const activeRoot = String(params.activeRootId || "").trim();
  if (root && activeRoot && root !== activeRoot) {
    return false;
  }
  if (params.mainView && params.mainView !== "session") {
    return false;
  }
  return true;
}

export function isAwaitingUserToolCallEvent(toolCall: {
  kind?: string;
  status?: string;
  title?: string;
  rawType?: string;
  meta?: Record<string, unknown>;
} | null | undefined): boolean {
  if (!toolCall) {
    return false;
  }
  const status = String(toolCall.status || "").trim().toLowerCase();
  const isTerminal =
    status === "complete" ||
    status === "completed" ||
    status === "failed" ||
    status === "error" ||
    status === "canceled" ||
    status === "cancelled" ||
    status === "rejected" ||
    status === "denied" ||
    status === "done" ||
    status === "success";
  if (isTerminal) {
    return false;
  }
  if (toolCall.kind === "ask_user") {
    return true;
  }
  if (
    status === "waiting_input" ||
    status === "awaiting_approval" ||
    status === "awaiting_input" ||
    status === "permission_required"
  ) {
    return true;
  }
  const labels = [toolCall.title, toolCall.rawType].map((v) =>
    String(v || "").trim().toLowerCase(),
  );
  if (
    labels.some(
      (label) =>
        label === "ask_user" ||
        label === "ask-user" ||
        label === "ask_question" ||
        label === "askuserquestion" ||
        label === "permission_request" ||
        label === "request_permission",
    )
  ) {
    return true;
  }
  const meta = toolCall.meta;
  if (meta && typeof meta === "object") {
    for (const key of [
      "permission_request",
      "permissionRequest",
      "awaiting_approval",
      "awaitingApproval",
      "awaiting_user_input",
      "awaitingUserInput",
    ]) {
      if (meta[key] === true) {
        return true;
      }
    }
  }
  return false;
}
