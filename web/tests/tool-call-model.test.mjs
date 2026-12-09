import assert from "node:assert/strict";
import { test } from "node:test";
import {
  buildExecuteOutputText,
  classifyTextSectionKind,
  extractToolCommand,
  extractToolDescription,
  extractToolDurationMs,
  formatCompactBytes,
  formatToolCallHeader,
  formatToolDuration,
  formatToolInputForDisplay,
  hasRenderableToolContent,
  mergeLoadedToolCallMeta,
  mergeStreamToolCallMeta,
  normalizeDisplayPath,
  settleRunningTools,
} from "../src/components/stream/toolCallModel.ts";

test("normalizeDisplayPath cleans slash-prefixed Windows paths and makes workspace paths relative", () => {
  assert.equal(
    normalizeDisplayPath("/C:/xiangmu/MindFS-OMP/src/mindfs/server/internal/llmstat/store.go", "C:\\xiangmu\\MindFS-OMP"),
    "src/mindfs/server/internal/llmstat/store.go",
  );
  assert.equal(
    normalizeDisplayPath("c:\\xiangmu\\MindFS-OMP\\README.md", "C:/xiangmu/MindFS-OMP/"),
    "README.md",
  );
  assert.equal(
    normalizeDisplayPath("C:\\xiangmu\\MindFS-OMP", "C:\\xiangmu\\MindFS-OMP"),
    ".",
  );
  assert.equal(
    normalizeDisplayPath("/C:/Windows/System32/cmd.exe", "C:\\xiangmu\\MindFS-OMP"),
    "C:/Windows/System32/cmd.exe",
  );
});

test("formatToolCallHeader formats File-prefixed absolute paths, read ranges, multiline titles, and plain titles", () => {
  assert.deepEqual(
    formatToolCallHeader({
      kind: "read",
      title: "File /C:/xiangmu/MindFS-OMP/src/mindfs/server/internal/llmstat/store.go",
      meta: { startLine: 1, endLine: 80 },
      rootPath: "C:\\xiangmu\\MindFS-OMP",
    }),
    {
      primary: "store.go",
      secondary: "src/mindfs/server/internal/llmstat · L1-80",
      tooltip: "src/mindfs/server/internal/llmstat/store.go (L1-80)",
    },
  );

  assert.deepEqual(
    formatToolCallHeader({
      kind: "read",
      title: "File /C:/xiangmu/MindFS-OMP/README.md",
      rootPath: "C:\\xiangmu\\MindFS-OMP",
    }),
    {
      primary: "README.md",
      secondary: "",
      tooltip: "README.md",
    },
  );

  assert.deepEqual(
    formatToolCallHeader({
      kind: "execute",
      title: "[py] Parsing wasm imports\nimport struct\nprint('hello')",
    }),
    {
      primary: "[py] Parsing wasm imports",
      secondary: "",
      tooltip: "[py] Parsing wasm imports\nimport struct\nprint('hello')",
    },
  );

  assert.deepEqual(
    formatToolCallHeader({
      kind: "read",
      title: "Tool 10-0",
    }),
    {
      primary: "Tool 10-0",
      secondary: "",
      tooltip: "",
    },
  );

  assert.deepEqual(
    formatToolCallHeader({
      kind: "edit",
      title: "file_change",
      isFileChange: true,
    }),
    {
      primary: "",
      secondary: "",
      tooltip: "",
    },
  );
});

test("buildExecuteOutputText strips duplicated OMP command prefix, deduplicates snapshots, and joins with newlines", () => {
  assert.equal(
    buildExecuteOutputText({
      executeCommand: "$ ls",
      content: [
        { type: "text", text: "$ ls" },
        { type: "text", text: ".mindfs\n.tmp\nREADME.md\n" },
        { type: "text", text: ".mindfs\n.tmp\nREADME.md" },
      ],
    }),
    ".mindfs\n.tmp\nREADME.md\n",
  );

  assert.equal(
    buildExecuteOutputText({
      executeCommand: "echo hi",
      content: [
        { type: "text", text: "echo hi" },
        { type: "text", text: "line 1" },
        { type: "text", text: "line 2" },
      ],
    }),
    "line 1\nline 2",
  );
});

test("classifyTextSectionKind distinguishes prose/markdown tools from raw code/search/other output", () => {
  assert.equal(classifyTextSectionKind("read"), "code");
  assert.equal(classifyTextSectionKind("search"), "code");
  assert.equal(classifyTextSectionKind("other"), "code");
  assert.equal(classifyTextSectionKind("todo"), "markdown");
  assert.equal(classifyTextSectionKind("task"), "markdown");
  assert.equal(classifyTextSectionKind("web_search"), "markdown");
});

test("formatToolInputForDisplay pretty-prints JSON, formats todo input, and skips redundant kinds", () => {
  assert.equal(formatToolInputForDisplay("read", { input: '{"Path":"a.go"}' }), null);
  assert.equal(formatToolInputForDisplay("execute", { input: '{"command":"ls"}' }), null);
  assert.equal(formatToolInputForDisplay("edit", { input: '{"oldText":"a"}' }, { hasDiff: true }), null);

  assert.deepEqual(
    formatToolInputForDisplay("other", { input: '{"foo":"bar","count":2}' }),
    { text: '{\n  "foo": "bar",\n  "count": 2\n}', asMarkdown: false },
  );

  assert.deepEqual(
    formatToolInputForDisplay("todo", {
      input: JSON.stringify({ todos: [{ content: "Inspect", status: "completed" }] }),
    }),
    { text: "- [x] Inspect", asMarkdown: true },
  );
});

test("settleRunningTools preserves active-turn running tools while settling prior turns or idle sessions", () => {
  const items = [
    { id: "u1", type: "user_text" },
    { id: "t1", type: "tool", toolCall: { callId: "c1", kind: "read", status: "running" } },
    { id: "u2", type: "user_text" },
    { id: "t2", type: "tool", toolCall: { callId: "c2", kind: "execute", status: "in_progress" } },
    { id: "t3", type: "tool", toolCall: { callId: "c3", kind: "ask_user", status: "running" } },
  ];

  const duringActiveTurn = settleRunningTools(items, true);
  assert.equal(duringActiveTurn[1].toolCall.status, "complete");
  assert.equal(duringActiveTurn[3].toolCall.status, "in_progress");
  assert.equal(duringActiveTurn[4].toolCall.status, "running");

  const whenIdle = settleRunningTools(items, false);
  assert.equal(whenIdle[1].toolCall.status, "complete");
  assert.equal(whenIdle[3].toolCall.status, "complete");
  assert.equal(whenIdle[4].toolCall.status, "running");
});

test("formatToolCallHeader prefers execute toolSummary/description and puts single-line command in secondary", () => {
  assert.deepEqual(
    formatToolCallHeader({
      kind: "execute",
      title: "$tab = '_7MKriO_2026-12-04-15-09-45'\nWrite-Output $tab",
      meta: {
        command: "$tab = '_7MKriO_2026-12-04-15-09-45'\nWrite-Output $tab",
        description: "Check active tab status on neighbor",
      },
    }),
    {
      primary: "Check active tab status on neighbor",
      secondary: "$tab = '_7MKriO_2026-12-04-15-09-45'",
      tooltip: "Check active tab status on neighbor\n$ $tab = '_7MKriO_2026-12-04-15-09-45'\nWrite-Output $tab",
    },
  );

  // When title is already semantic (e.g. cclaude) and meta.command holds raw command:
  assert.deepEqual(
    formatToolCallHeader({
      kind: "execute",
      title: "List repository status",
      meta: {
        command: "git status -sb",
      },
    }),
    {
      primary: "List repository status",
      secondary: "git status -sb",
      tooltip: "List repository status\n$ git status -sb",
    },
  );

  // Parses toolSummary/CommandLine from meta.input JSON when direct meta fields are absent:
  const rawInput = JSON.stringify({
    CommandLine: "Get-Process mindfs",
    toolSummary: "Inspect running MindFS process",
  });
  assert.equal(extractToolDescription({ input: rawInput }), "Inspect running MindFS process");
  assert.equal(extractToolCommand({ input: rawInput }), "Get-Process mindfs");
});

test("duration and byte helpers extract Created At/Completed At and format concisely", () => {
  assert.equal(extractToolDurationMs({ durationMs: 8420 }), 8420);
  assert.equal(
    extractToolDurationMs(undefined, [
      {
        type: "text",
        text: "Created At: 2026-12-04T15:38:58+08:00\nCompleted At: 2026-12-04T15:39:06.500+08:00\nCommand exited with code 0.",
      },
    ]),
    8500,
  );
  assert.equal(formatToolDuration(8000), "8.0s");
  assert.equal(formatToolDuration(75_000), "1m 15s");
  assert.equal(formatToolDuration(119_900), "2m 0s");
  assert.equal(formatToolDuration(null), "");
  assert.equal(formatCompactBytes(512), "512 B");
  assert.equal(formatCompactBytes(1536), "1.5 KB");
  assert.equal(formatCompactBytes(2 * 1024 * 1024), "2.0 MB");
  assert.equal(formatCompactBytes(0), "");
});

test("mergeStreamToolCallMeta clears stale partial input when inputCompacted arrives and mergeLoadedToolCallMeta restores full input", () => {
  const partialMeta = {
    cwd: "/repos/road-transport-boot",
    timeout: 600000,
    input: '{"cwd":"/repos/road-transport-boot","timeout":600000}',
    startedAtMs: 1000,
  };
  const compactedUpdateMeta = {
    inputCompacted: true,
    updatedAtMs: 2000,
    receivedBytes: 3300,
  };
  const streamMerged = mergeStreamToolCallMeta(partialMeta, compactedUpdateMeta);
  assert.equal("input" in streamMerged, false);
  assert.equal(streamMerged.inputCompacted, true);
  assert.equal(streamMerged.updatedAtMs, 2000);

  const fullTask = "x".repeat(3175);
  const fullInput = JSON.stringify({
    cwd: "/repos/road-transport-boot",
    task: fullTask,
    timeout: 600000,
  });

  // 1) Current backend before restart: stale 53B partial input stays on streamMeta while loadedMeta holds full 3.3KB input.
  const livePartialMerged = mergeLoadedToolCallMeta(
    { ...partialMeta, updatedAtMs: 3000, durationMs: 12000 },
    { input: fullInput, cwd: "/repos/road-transport-boot" },
  );
  assert.equal(livePartialMerged?.input, fullInput);
  assert.equal(livePartialMerged?.updatedAtMs, 3000);
  assert.equal(livePartialMerged?.durationMs, 12000);

  // 2) Updated backend with inputCompacted: true: restores full input and clears inputCompacted while keeping live metrics.
  const compactedMerged = mergeLoadedToolCallMeta(
    { ...streamMerged, updatedAtMs: 4000, durationMs: 15000 },
    { input: fullInput, output: "ok" },
  );
  assert.equal(compactedMerged?.input, fullInput);
  assert.equal(compactedMerged?.output, "ok");
  assert.equal("inputCompacted" in (compactedMerged || {}), false);
  assert.equal(compactedMerged?.updatedAtMs, 4000);
  assert.equal(compactedMerged?.durationMs, 15000);
});

test("hasRenderableToolContent ignores empty placeholder diffs and whitespace text", () => {
  assert.equal(hasRenderableToolContent(undefined), false);
  assert.equal(hasRenderableToolContent([]), false);
  assert.equal(hasRenderableToolContent([{ type: "diff", path: "work/a.py", newText: "" }]), false);
  assert.equal(hasRenderableToolContent([{ type: "text", text: "   \n" }]), false);
  assert.equal(hasRenderableToolContent([{ type: "diff", path: "work/a.py", newText: "print(1)\n" }]), true);
  assert.equal(hasRenderableToolContent([{ type: "diff", path: "work/a.py", oldText: "x", newText: "" }]), true);
  assert.equal(hasRenderableToolContent([{ type: "text", text: "done" }]), true);
});
