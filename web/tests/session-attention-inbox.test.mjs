import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  attentionInboxPriority,
  countInboxSessions,
  countInboxSessionsInGroups,
  filterAndSortInboxGroups,
  filterAndSortInboxSessions,
  isAwaitingUserToolCallEvent,
  isInboxAttentionState,
  isUnreadAttentionState,
  normalizeAttentionState,
  resolveSessionAttentionState,
  shouldAutoAckSession,
} from "../src/services/sessionAttention.ts";

test("attention state normalization and pending compatibility", () => {
  assert.equal(normalizeAttentionState("waiting_input"), "waiting_input");
  assert.equal(normalizeAttentionState(" done_unread "), "done_unread");
  assert.equal(normalizeAttentionState("error_unread"), "error_unread");
  assert.equal(normalizeAttentionState("running"), "running");
  assert.equal(normalizeAttentionState("bogus"), "idle");
  assert.equal(normalizeAttentionState(undefined), "idle");

  // Legacy pending=true resolves to running unless waiting_input is active.
  assert.equal(resolveSessionAttentionState({ pending: true }), "running");
  assert.equal(
    resolveSessionAttentionState({ pending: true, attention_state: "idle" }),
    "running",
  );
  assert.equal(
    resolveSessionAttentionState({ pending: true, attention_state: "waiting_input" }),
    "waiting_input",
  );
  assert.equal(
    resolveSessionAttentionState({ pending: false, attention_state: "done_unread" }),
    "done_unread",
  );
  assert.equal(
    resolveSessionAttentionState({ pending: false, attention_state: "error_unread" }),
    "error_unread",
  );
  assert.equal(resolveSessionAttentionState({ pending: false }), "idle");

  assert.equal(isUnreadAttentionState("done_unread"), true);
  assert.equal(isUnreadAttentionState("error_unread"), true);
  assert.equal(isUnreadAttentionState("waiting_input"), false);
  assert.equal(isUnreadAttentionState("running"), false);
  assert.equal(isUnreadAttentionState("idle"), false);

  assert.equal(isInboxAttentionState("waiting_input"), true);
  assert.equal(isInboxAttentionState("error_unread"), true);
  assert.equal(isInboxAttentionState("done_unread"), true);
  assert.equal(isInboxAttentionState("running"), false);
  assert.equal(isInboxAttentionState("idle"), false);

  assert.ok(attentionInboxPriority("waiting_input") < attentionInboxPriority("error_unread"));
  assert.ok(attentionInboxPriority("error_unread") < attentionInboxPriority("done_unread"));
  assert.ok(attentionInboxPriority("done_unread") < attentionInboxPriority("running"));
  assert.ok(attentionInboxPriority("running") < attentionInboxPriority("idle"));
});

test("inbox filter counts and sorts waiting_input -> error_unread -> done_unread", () => {
  const sessions = [
    { key: "idle-1", root_id: "r1", attention_state: "idle", updated_at: "2026-12-10T10:10:00Z" },
    { key: "run-1", root_id: "r1", pending: true, attention_state: "running", updated_at: "2026-12-10T10:09:00Z" },
    { key: "done-old", root_id: "r1", attention_state: "done_unread", updated_at: "2026-12-10T10:01:00Z" },
    { key: "done-new", root_id: "r1", attention_state: "done_unread", updated_at: "2026-12-10T10:08:00Z" },
    { key: "err-1", root_id: "r1", attention_state: "error_unread", updated_at: "2026-12-10T10:02:00Z" },
    { key: "wait-old", root_id: "r1", pending: true, attention_state: "waiting_input", updated_at: "2026-12-10T10:00:00Z" },
    { key: "wait-new", root_id: "r1", pending: true, attention_state: "waiting_input", updated_at: "2026-12-10T10:05:00Z" },
  ];

  assert.equal(countInboxSessions(sessions), 5);
  const filtered = filterAndSortInboxSessions(sessions);
  assert.deepEqual(
    filtered.map((s) => s.key),
    ["wait-new", "wait-old", "err-1", "done-new", "done-old"],
  );
});

test("multi-project grouped inbox hides empty groups and prioritizes waiting_input groups", () => {
  const groups = [
    {
      rootId: "proj-clean",
      rootName: "Clean Project",
      totalCount: 2,
      sessions: [
        { key: "c1", root_id: "proj-clean", attention_state: "idle", updated_at: "2026-12-10T12:00:00Z" },
        { key: "c2", root_id: "proj-clean", pending: true, attention_state: "running", updated_at: "2026-12-10T12:01:00Z" },
      ],
    },
    {
      rootId: "proj-done",
      rootName: "Done Project",
      totalCount: 2,
      sessions: [
        { key: "d1", root_id: "proj-done", attention_state: "done_unread", updated_at: "2026-12-10T12:05:00Z" },
        { key: "d2", root_id: "proj-done", attention_state: "idle", updated_at: "2026-12-10T12:06:00Z" },
      ],
    },
    {
      rootId: "proj-wait",
      rootName: "Waiting Project",
      totalCount: 3,
      sessions: [
        { key: "w-done", root_id: "proj-wait", attention_state: "done_unread", updated_at: "2026-12-10T12:08:00Z" },
        { key: "w-wait", root_id: "proj-wait", pending: true, attention_state: "waiting_input", updated_at: "2026-12-10T11:50:00Z" },
        { key: "w-err", root_id: "proj-wait", attention_state: "error_unread", updated_at: "2026-12-10T11:55:00Z" },
      ],
    },
    {
      rootId: "proj-err",
      rootName: "Error Project",
      totalCount: 1,
      sessions: [
        { key: "e1", root_id: "proj-err", attention_state: "error_unread", updated_at: "2026-12-10T12:02:00Z" },
      ],
    },
  ];

  assert.equal(countInboxSessionsInGroups(groups), 5);
  const filteredGroups = filterAndSortInboxGroups(groups);
  assert.deepEqual(
    filteredGroups.map((g) => g.rootId),
    ["proj-wait", "proj-err", "proj-done"],
    "empty project group must be hidden and groups ordered by top attention priority",
  );
  assert.deepEqual(
    filteredGroups[0].sessions.map((s) => s.key),
    ["w-wait", "w-err", "w-done"],
  );
});

test("auto-ack rules and awaiting-user tool call detection", () => {
  assert.equal(
    shouldAutoAckSession({
      sessionKey: "s1",
      rootId: "r1",
      activeSessionKey: "s1",
      activeRootId: "r1",
      state: "done_unread",
      mainView: "session",
    }),
    true,
  );
  assert.equal(
    shouldAutoAckSession({
      sessionKey: "s1",
      rootId: "r1",
      activeSessionKey: "s1",
      activeRootId: "r1",
      state: "error_unread",
      mainView: "session",
    }),
    true,
  );
  assert.equal(
    shouldAutoAckSession({
      sessionKey: "s1",
      rootId: "r1",
      activeSessionKey: "s1",
      activeRootId: "r1",
      state: "waiting_input",
      mainView: "session",
    }),
    false,
    "waiting_input must not be auto-acked",
  );
  assert.equal(
    shouldAutoAckSession({
      sessionKey: "s2",
      rootId: "r1",
      activeSessionKey: "s1",
      activeRootId: "r1",
      state: "done_unread",
      mainView: "session",
    }),
    false,
  );
  assert.equal(
    shouldAutoAckSession({
      sessionKey: "s1",
      rootId: "r1",
      activeSessionKey: "s1",
      activeRootId: "r1",
      state: "done_unread",
      mainView: "file",
    }),
    false,
  );

  assert.equal(isAwaitingUserToolCallEvent({ kind: "ask_user", status: "running" }), true);
  assert.equal(isAwaitingUserToolCallEvent({ kind: "ask_user", status: "complete" }), false);
  assert.equal(
    isAwaitingUserToolCallEvent({ kind: "execute", status: "pending", meta: { permission_request: true } }),
    true,
  );
  assert.equal(
    isAwaitingUserToolCallEvent({ kind: "execute", status: "completed", meta: { permission_request: true } }),
    false,
  );
  assert.equal(isAwaitingUserToolCallEvent({ kind: "other", title: "ask_question", status: "running" }), true);
  assert.equal(isAwaitingUserToolCallEvent({ kind: "read", status: "running" }), false);
});

test("frontend components, stream hook, App, service, and i18n wiring", () => {
  const sessionList = readFileSync(new URL("../src/components/SessionList.tsx", import.meta.url), "utf8");
  const streamHook = readFileSync(new URL("../src/hooks/useSessionStream.ts", import.meta.url), "utf8");
  const app = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");
  const sessionSvc = readFileSync(new URL("../src/services/session.ts", import.meta.url), "utf8");
  const zhCN = readFileSync(new URL("../src/i18n/locales/zh-CN.ts", import.meta.url), "utf8");
  const enUS = readFileSync(new URL("../src/i18n/locales/en-US.ts", import.meta.url), "utf8");

  // Four-state badges in SessionList
  for (const badge of ["waiting_input", "running", "done_unread", "error_unread"]) {
    assert.match(sessionList, new RegExp(`data-attention-badge="${badge}"`), `missing badge for ${badge}`);
  }
  assert.match(sessionList, /mindfs-amber-pulse/, "waiting_input badge should pulse amber");
  assert.match(sessionList, /data-testid="session-inbox-filter"/, "inbox filter pill must exist");
  assert.match(sessionList, /filterAndSortInboxGroups/, "grouped multi-project view must hide empty groups via filterAndSortInboxGroups");
  assert.match(sessionList, /filterAndSortInboxSessions/, "single and flat views must sort inbox sessions");

  // Stream hook tracks attentionState
  assert.match(streamHook, /attentionState:\s*AttentionState/, "useSessionStream must expose attentionState");
  assert.match(streamHook, /event\.type !== "session\.attention"/, "useSessionStream must subscribe to session.attention");

  // Service exposes ack endpoint and GET ack=1
  assert.match(sessionSvc, /\/api\/sessions\/\$\{encodeURIComponent\(sessionKey\)\}\/ack/, "sessionService must call POST /api/sessions/{key}/ack");
  assert.match(sessionSvc, /params\.set\("ack",\s*"1"\)/, "getSession must support ack=1");

  // App wires WS session.attention, silent auto-ack, select ack, and inbox filter props
  assert.match(app, /case "session\.attention":/, "App must handle session.attention WS events");
  assert.match(app, /shouldAutoAckSession\(/, "App must silently auto-ack active open session");
  assert.match(app, /ackSessionAttentionSilently\(/, "App must ack unread sessions on select/completion");
  assert.match(app, /inboxOnly=\{sessionInboxOnly\}/, "App must pass inboxOnly to session list views");
  assert.match(app, /countInboxSessionsInGroups\(multiProjectSessionGroups\)/, "MultiProjectSessionList must receive inbox count");
  assert.match(app, /countInboxSessions\(sessions\)/, "SessionList must receive inbox count");

  // i18n coverage
  for (const key of [
    "sessionList.inboxFilter",
    "sessionList.inboxEmpty",
    "sessionList.attention.waitingInput",
    "sessionList.attention.doneUnread",
    "sessionList.attention.errorUnread",
  ]) {
    assert.match(zhCN, new RegExp(`"${key.replace(/\./g, "\\.")}"`), `zh-CN missing ${key}`);
    assert.match(enUS, new RegExp(`"${key.replace(/\./g, "\\.")}"`), `en-US missing ${key}`);
  }
});
