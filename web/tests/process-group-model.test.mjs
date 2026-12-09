import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { createRequire } from "node:module";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import ts from "typescript";
import vm from "node:vm";

const webRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const requireFromWeb = createRequire(path.join(webRoot, "package.json"));
const moduleCache = new Map();

function loadTsModule(sourcePath) {
  const absPath = path.resolve(sourcePath);
  if (moduleCache.has(absPath)) return moduleCache.get(absPath);
  const source = fs.readFileSync(absPath, "utf8");
  const compiled = ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2020,
      esModuleInterop: true,
    },
    fileName: path.basename(absPath),
  }).outputText;

  const exports = {};
  const sandbox = {
    exports,
    module: { exports },
    require: (id) => {
      if (id.startsWith(".")) {
        const base = path.resolve(path.dirname(absPath), id);
        for (const candidate of [base, `${base}.ts`, `${base}.tsx`]) {
          if (fs.existsSync(candidate) && fs.statSync(candidate).isFile()) {
            return loadTsModule(candidate);
          }
        }
      }
      return requireFromWeb(id);
    },
    console,
  };
  vm.runInNewContext(compiled, sandbox, { filename: absPath });
  moduleCache.set(absPath, sandbox.module.exports);
  return sandbox.module.exports;
}

const {
  buildDisplayTimeline,
  extractTodoFromUpdateSteps,
  isExitPlanModeToolCall,
  isUpdateStepsToolCall,
} = loadTsModule(path.join(webRoot, "src/components/stream/processGroupModel.ts"));

const toPlain = (value) => JSON.parse(JSON.stringify(value));

test("recognizes exit_plan_mode and update_steps meta tools", () => {
  assert.equal(isExitPlanModeToolCall({ kind: "other", title: "Run exit_plan_mode" }), true);
  assert.equal(isExitPlanModeToolCall({ kind: "switch_mode", title: "exit_plan_mode" }), true);
  assert.equal(isExitPlanModeToolCall({ kind: "execute", title: "Run exit_plan_mode" }), false);

  assert.equal(isUpdateStepsToolCall({ kind: "other", title: "Run update_steps" }), true);
  assert.equal(isUpdateStepsToolCall({ kind: "todo", title: "update_steps" }), true);
  assert.equal(isUpdateStepsToolCall({ kind: "execute", title: "update_steps" }), false);

  assert.deepEqual(
    toPlain(
      extractTodoFromUpdateSteps({
        meta: {
          steps: [
            { title: "Step 1", status: "done" },
            { title: "Step 2", status: "skipped" },
            { title: "Step 3", status: "in_progress" },
            { title: "Step 4", status: "failed" },
            { title: "Step 5", status: "pending" },
          ],
        },
      }),
    ),
    {
      items: [
        { content: "Step 1", status: "completed" },
        { content: "Step 2", status: "completed" },
        { content: "Step 3", status: "in_progress" },
        { content: "Step 4", status: "failed" },
        { content: "Step 5", status: "pending" },
      ],
    },
  );
});

test("groups consecutive thoughts and tools, keeps active group expanded while running, and collapses after trailing text or turn end", () => {
  const baseItems = [
    { id: "u1", type: "user_text", content: "Inspect bug", timestamp: "2026-12-04T08:00:00Z" },
    { id: "th1", type: "thought", content: "Thinking step 1" },
    {
      id: "t1",
      type: "tool",
      toolCall: {
        callId: "c1",
        kind: "read",
        title: "File /C:/repo/a.ts",
        status: "complete",
        meta: { startedAtMs: 1000, durationMs: 500 },
      },
    },
    {
      id: "t2",
      type: "tool",
      toolCall: {
        callId: "c2",
        kind: "execute",
        title: "Run tests",
        status: "running",
        meta: { startedAtMs: 1600, updatedAtMs: 3600 },
      },
    },
  ];

  // Active turn with no trailing assistant text: active group.
  const activeDisplay = buildDisplayTimeline(baseItems, true, "C:/repo");
  assert.equal(activeDisplay.length, 2);
  assert.equal(activeDisplay[1].type, "process_group");
  assert.equal(activeDisplay[1].id, "group:th1");
  assert.equal(activeDisplay[1].isGroupActive, true);
  assert.equal(activeDisplay[1].thoughtCount, 1);
  assert.equal(activeDisplay[1].toolCount, 2);
  assert.equal(activeDisplay[1].readCount, 1);
  assert.equal(activeDisplay[1].executeCount, 1);
  assert.equal(activeDisplay[1].activeStepLabel, "Run tests");

  // Once assistant text follows, the group becomes inactive (default collapsed) even while turn is active.
  const withAssistant = buildDisplayTimeline(
    [
      ...baseItems,
      { id: "a1", type: "assistant_text", content: "Found it" },
    ],
    true,
    "C:/repo",
  );
  assert.equal(withAssistant.length, 3);
  assert.equal(withAssistant[1].type, "process_group");
  assert.equal(withAssistant[1].isGroupActive, false);
  assert.equal(withAssistant[2].type, "assistant_text");

  // Once turn ends, even a trailing group without assistant text becomes inactive.
  const idleDisplay = buildDisplayTimeline(baseItems, false, "C:/repo");
  assert.equal(idleDisplay[1].isGroupActive, false);
});

test("hides exit_plan_mode, merges update_steps/todo to turn top without splitting groups, and keeps singletons/ask_user/userShell top-level", () => {
  const items = [
    { id: "u1", type: "user_text", content: "Do task" },
    {
      id: "exit1",
      type: "tool",
      toolCall: { callId: "cexit", kind: "other", title: "Run exit_plan_mode", status: "complete" },
    },
    {
      id: "t1",
      type: "tool",
      toolCall: { callId: "c1", kind: "execute", title: "Step A", status: "complete" },
    },
    {
      id: "upd1",
      type: "tool",
      toolCall: {
        callId: "cupd1",
        kind: "other",
        title: "Run update_steps",
        status: "complete",
        meta: {
          input: JSON.stringify({ steps: [{ title: "A", status: "in_progress" }, { title: "B", status: "pending" }] }),
        },
      },
    },
    {
      id: "t2",
      type: "tool",
      toolCall: { callId: "c2", kind: "execute", title: "Step B", status: "complete" },
    },
    {
      id: "upd2",
      type: "tool",
      toolCall: {
        callId: "cupd2",
        kind: "other",
        title: "Run update_steps",
        status: "complete",
        meta: {
          steps: [{ title: "A", status: "done" }, { title: "B", status: "in_progress" }],
        },
      },
    },
    {
      id: "shell1",
      type: "tool",
      toolCall: {
        callId: "cshell",
        kind: "execute",
        title: "ls",
        status: "complete",
        meta: { source: "userShell", command: "ls" },
      },
    },
    {
      id: "ask1",
      type: "tool",
      toolCall: {
        callId: "cask",
        kind: "ask_user",
        title: "Confirm?",
        status: "running",
      },
    },
    { id: "th_single", type: "thought", content: "Singleton thought after ask" },
  ];

  const display = toPlain(buildDisplayTimeline(items, true));
  assert.deepEqual(
    display.map((item) => item.type),
    ["user_text", "todo", "process_group", "tool", "tool", "thought"],
  );
  assert.equal(display[1].isTodoActive, true);
  assert.deepEqual(display[1].todoUpdate.items, [
    { content: "A", status: "completed" },
    { content: "B", status: "in_progress" },
  ]);
  // t1 and t2 merged across upd1 into one 2-step group!
  assert.equal(display[2].items.length, 2);
  assert.equal(display[2].isGroupActive, false); // followed by shell1/ask1
  assert.equal(display[3].id, "shell1");
  assert.equal(display[4].id, "ask1");
  assert.equal(display[5].id, "th_single");
});

test("merges overlapping tool execution intervals when computing group totalDurationMs", () => {
  const items = [
    { id: "u1", type: "user_text", content: "Parallel tools" },
    {
      id: "t1",
      type: "tool",
      toolCall: {
        callId: "c1",
        kind: "execute",
        title: "Cmd 1",
        status: "complete",
        meta: { startedAtMs: 1000, durationMs: 4000 }, // [1000, 5000]
      },
    },
    {
      id: "t2",
      type: "tool",
      toolCall: {
        callId: "c2",
        kind: "execute",
        title: "Cmd 2",
        status: "complete",
        meta: { startedAtMs: 2000, durationMs: 2500 }, // [2000, 4500] overlaps completely
      },
    },
    {
      id: "t3",
      type: "tool",
      toolCall: {
        callId: "c3",
        kind: "read",
        title: "Read 3",
        status: "complete",
        meta: { startedAtMs: 7000, durationMs: 1500 }, // [7000, 8500] disjoint
      },
    },
  ];
  const display = buildDisplayTimeline(items, false);
  assert.equal(display[1].type, "process_group");
  assert.equal(display[1].totalDurationMs, 5500);
  assert.equal(display[1].startedAtMs, 1000);
});

test("marks only the latest trailing thought as isThoughtActive during an active turn", () => {
  const withTrailingThought = [
    { id: "u1", type: "user_text", content: "Analyze" },
    { id: "th1", type: "thought", content: "First thought" },
    {
      id: "t1",
      type: "tool",
      toolCall: { callId: "c1", kind: "read", title: "Read a", status: "complete" },
    },
    { id: "th2", type: "thought", content: "Currently thinking..." },
  ];

  const activeDisplay = toPlain(buildDisplayTimeline(withTrailingThought, true));
  assert.equal(activeDisplay[1].type, "process_group");
  assert.equal(activeDisplay[1].isGroupActive, true);
  assert.equal(activeDisplay[1].items[0].isThoughtActive, false);
  assert.equal(activeDisplay[1].items[2].isThoughtActive, true);

  const idleDisplay = toPlain(buildDisplayTimeline(withTrailingThought, false));
  assert.equal(idleDisplay[1].items[0].isThoughtActive, false);
  assert.equal(idleDisplay[1].items[2].isThoughtActive, false);

  const standaloneActive = toPlain(
    buildDisplayTimeline(
      [
        { id: "u1", type: "user_text", content: "Think" },
        { id: "th_only", type: "thought", content: "Solo active thought" },
      ],
      true,
    ),
  );
  assert.equal(standaloneActive[1].type, "thought");
  assert.equal(standaloneActive[1].isThoughtActive, true);

  const afterReply = toPlain(
    buildDisplayTimeline(
      [...withTrailingThought, { id: "a1", type: "assistant_text", content: "Here is my answer." }],
      true,
    ),
  );
  assert.equal(afterReply[1].type, "process_group");
  assert.equal(afterReply[1].items[2].isThoughtActive, false);
});

test("keeps steered mid-turn user messages in the same turn without resetting todo", () => {
  const items = [
    { id: "u1", type: "user_text", content: "Refactor backend" },
    {
      id: "todo1",
      type: "todo",
      todoUpdate: {
        items: [
          { content: "Inspect server", status: "completed" },
          { content: "Update handlers", status: "in_progress" },
        ],
      },
    },
    {
      id: "t1",
      type: "tool",
      toolCall: { callId: "c1", kind: "read", title: "server.go", status: "complete" },
    },
    { id: "th1", type: "thought", content: "Planning edit" },
    { id: "u_steer", type: "user_text", content: "Also keep existing metrics", steered: true },
    { id: "th2", type: "thought", content: "Incorporating metrics note" },
    {
      id: "t2",
      type: "tool",
      toolCall: { callId: "c2", kind: "edit", title: "handlers.go", status: "running" },
    },
  ];

  const display = toPlain(buildDisplayTimeline(items, true));
  assert.deepEqual(
    display.map((entry) => entry.type),
    ["user_text", "todo", "process_group", "user_text", "process_group"],
  );
  assert.equal(display[1].isTodoActive, true);
  assert.equal(display[2].items.length, 2);
  assert.equal(display[3].steered, true);
  assert.equal(display[3].content, "Also keep existing metrics");
  assert.equal(display[4].items.length, 2);
  assert.equal(display[4].isGroupActive, true);
});
