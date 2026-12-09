import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const app = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");

assert.doesNotMatch(
  app,
  /pendingDraftRef|suppressedAutoBindSessionByRootRef/,
  "App.tsx must not attach pending drafts or suppress auto-bind by guessing from streams",
);

const streamHandlerMatch = app.match(
  /const handleSessionStream = \(payload: any\) => \{([\s\S]*?)\r?\n    \};\r?\n    const handleSlashCommandStream/,
);
assert.ok(streamHandlerMatch, "handleSessionStream should exist in App.tsx");
const streamHandlerBody = streamHandlerMatch[1];

assert.match(
  streamHandlerBody,
  /shouldUpdateDrawerForStream\(drawerKey, streamKey\)/,
  "handleSessionStream should guard drawer updates via shouldUpdateDrawerForStream",
);
assert.doesNotMatch(
  streamHandlerBody,
  /setBoundSessionForRoot\(|promotePendingSessionForRoot\(/,
  "handleSessionStream must never rebind the root session or promote pending drafts from unrelated streams",
);

const onNewSessionMatch = app.match(
  /onNewSession=\{\(\) => \{([\s\S]*?)\r?\n              \}\}/,
);
assert.ok(onNewSessionMatch, "onNewSession handler should exist in App.tsx");
assert.match(
  onNewSessionMatch[1],
  /setBoundSessionForRoot\(root, null\)/,
  "onNewSession should clear boundSessionByRootRef for the active root",
);

const acceptedMatch = app.match(
  /case "session\.accepted": \{([\s\S]*?)\r?\n        case "session\.error": \{/,
);
assert.ok(acceptedMatch, "session.accepted case should exist in App.tsx");
const acceptedBody = acceptedMatch[1];
assert.match(
  acceptedBody,
  /promotePendingSessionForRoot\(/,
  "session.accepted should promote the pending draft session to the accepted real key",
);
assert.match(
  acceptedBody,
  /tempKey:\s*""/,
  "session.accepted should clear tempKey when registering pendingBySessionRef for the accepted session",
);
