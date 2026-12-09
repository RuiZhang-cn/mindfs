import assert from "node:assert/strict";
import {
  buildDiffCodeRows,
  buildDiffLines,
  buildSideBySideRows,
  buildUnifiedRows,
  formatStructuredDiffMarkdown,
  getInlineDiffSegments,
} from "../src/components/gitDiffModel.ts";

const insertedFieldDiff = [
  "@@ -1,5 +1,6 @@",
  " err := uc.SendMessage(msgCtx, usecase.SendMessageInput{",
  "-  Content:   job.User.Content,",
  "-  ClientCtx: job.ClientCtx,",
  "+  Content:       job.User.Content,",
  "+  UserTimestamp: job.User.Timestamp,",
  "+  ClientCtx:     job.ClientCtx,",
  " })",
].join("\n");

const rows = buildSideBySideRows(buildDiffLines(insertedFieldDiff));
const changedRows = rows.filter((row) => row.kind === "change");
const sideBySideContextRows = rows.filter((row) => row.kind === "ctx");

assert.equal(changedRows.length, 1);
assert.equal(changedRows[0].left, undefined);
assert.equal(changedRows[0].right?.text.trimStart().startsWith("UserTimestamp:"), true);
assert.equal(
  sideBySideContextRows.some((row) => row.right?.text.trimStart().startsWith("Content:")),
  true,
);
assert.equal(
  sideBySideContextRows.some((row) => row.right?.text.trimStart().startsWith("ClientCtx:")),
  true,
);

const unifiedRows = buildUnifiedRows(buildDiffLines(insertedFieldDiff));
const contentRows = unifiedRows.filter((row) => row.kind !== "hunk" && row.line.kind !== "ctx");

assert.deepEqual(
  contentRows.map((row) => row.line.text.trimStart().split(/\s+/)[0]),
  ["UserTimestamp:"],
);
assert.deepEqual(
  contentRows.map((row) => row.counterpart?.text.trimStart().split(/\s+/)[0] || ""),
  [""],
);

const agentReplyDiff = [
  "--- a/session.go",
  "+++ b/session.go",
  "-  Content:   job.User.Content,",
  "-  ClientCtx: job.ClientCtx,",
  "+  Content:       job.User.Content,",
  "+  UserTimestamp: job.User.Timestamp,",
  "+  ClientCtx:     job.ClientCtx,",
].join("\n");

const agentReplyRows = buildDiffCodeRows(agentReplyDiff);
const agentReplyChangedRows = agentReplyRows.filter((row) => row.kind === "add" || row.kind === "del");

assert.deepEqual(
  agentReplyChangedRows.map((row) => row.text.trimStart().split(/\s+/)[0]),
  ["UserTimestamp:"],
);

const markdownMarkerDiff = [
  "diff --git a/README.md b/README.md",
  "--- a/README.md",
  "+++ b/README.md",
  "@@ -1,4 +1,4 @@",
  "-- old list item",
  "+- new list item",
  "-+ old positive item",
  "++ new positive item",
  "--- old separator",
  "+-- new separator",
  "-++ old operator",
  "+++ new operator",
].join("\n");

const markdownMarkerLines = buildDiffLines(markdownMarkerDiff);

assert.deepEqual(
  markdownMarkerLines.filter((line) => line.kind !== "hunk").map(({ kind, text }) => ({ kind, text })),
  [
    { kind: "del", text: "- old list item" },
    { kind: "add", text: "- new list item" },
    { kind: "del", text: "+ old positive item" },
    { kind: "add", text: "+ new positive item" },
    { kind: "del", text: "-- old separator" },
    { kind: "add", text: "-- new separator" },
    { kind: "del", text: "++ old operator" },
    { kind: "add", text: "++ new operator" },
  ],
);

assert.deepEqual(
  buildDiffCodeRows(markdownMarkerDiff)
    .filter((row) => row.kind === "add" || row.kind === "del")
    .map(({ kind, text }) => ({ kind, text })),
  [
    { kind: "del", text: "- old list item" },
    { kind: "add", text: "- new list item" },
    { kind: "del", text: "+ old positive item" },
    { kind: "add", text: "+ new positive item" },
    { kind: "del", text: "-- old separator" },
    { kind: "add", text: "-- new separator" },
    { kind: "del", text: "++ old operator" },
    { kind: "add", text: "++ new operator" },
  ],
);

assert.deepEqual(
  buildDiffCodeRows(markdownMarkerDiff)
    .filter((row) => row.kind === "meta")
    .map((row) => row.text),
  [
    "diff --git a/README.md b/README.md",
    "--- a/README.md",
    "+++ b/README.md",
  ],
);

const insertedArgument = getInlineDiffSegments(
  "streamHub.BroadcastSessionUserMessage(rootID, key, job.User.Content, job.ExcludeClientID)",
  "streamHub.BroadcastSessionUserMessageAt(rootID, key, job.User.Content, job.User.Timestamp, job.ExcludeClientID)",
);

assert.equal(
  insertedArgument.some((segment) => segment.kind === "add" && segment.text.includes("job.User.Timestamp")),
  true,
);
assert.equal(
  insertedArgument.some((segment) => segment.kind === "ctx" && segment.text.includes("job.User.Content")),
  true,
);

{
  // Large full-file edit (16,000 lines, 2 lines inserted in the middle) must emit only compact hunks quickly.
  const baseLines = Array.from({ length: 16_000 }, (_, i) => `const line_${i + 1} = ${i + 1};`);
  const oldText = baseLines.join("\n");
  const nextLines = [...baseLines];
  nextLines.splice(8_000, 0, "const added_a = true;", "const added_b = false;");
  const newText = nextLines.join("\n");

  const start = performance.now();
  const markdown = formatStructuredDiffMarkdown("web/src/App.tsx", oldText, newText);
  const body = markdown.replace(/^~+diff\n/, "").replace(/\n~+$/, "");
  const codeRows = buildDiffCodeRows(body);
  const elapsedMs = performance.now() - start;

  assert.equal(elapsedMs < 500, true, `expected compact hunk diff under 500ms, got ${elapsedMs}ms`);
  assert.equal(body.split("\n").length < 25, true);
  assert.equal(body.includes("added_a"), true);
  assert.equal(body.includes("line_1 = 1"), false);
  assert.deepEqual(
    codeRows.filter((row) => row.kind === "add").map((row) => row.text),
    ["const added_a = true;", "const added_b = false;"],
  );
}

{
  // Oversized contiguous delete+add block (> 40,000 cells) must bypass quadratic DP without OOM.
  const delBlock = Array.from({ length: 500 }, (_, i) => `-old_${i}`);
  const addBlock = Array.from({ length: 500 }, (_, i) => `+new_${i}`);
  const giantDiff = ["@@ -1,500 +1,500 @@", ...delBlock, ...addBlock].join("\n");

  const start = performance.now();
  const sideRows = buildSideBySideRows(buildDiffLines(giantDiff));
  const codeRows = buildDiffCodeRows(giantDiff);
  const elapsedMs = performance.now() - start;

  assert.equal(elapsedMs < 200, true, `expected bounded fallback under 200ms, got ${elapsedMs}ms`);
  assert.equal(sideRows.filter((row) => row.kind === "change").length, 500);
  assert.equal(codeRows.filter((row) => row.kind === "add").length, 500);
}

{
  // Very long single lines fall back immediately in inline diffing.
  const longOld = "a".repeat(5_000);
  const longNew = "b".repeat(5_000);
  assert.deepEqual(getInlineDiffSegments(longOld, longNew), [
    { kind: "del", text: longOld },
    { kind: "add", text: longNew },
  ]);
}

{
  // Content containing ~~~ must use a longer tilde fence so markdown blocks stay intact.
  const markdown = formatStructuredDiffMarkdown(
    "README.md",
    "title\n~~~md\nhello\n~~~\n",
    "title\n~~~md\nhello world\n~~~\n",
  );
  assert.equal(markdown.startsWith("~~~~diff\n"), true);
  assert.equal(markdown.endsWith("\n~~~~"), true);
}
