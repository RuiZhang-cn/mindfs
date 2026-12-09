import type { ToolCall, ToolCallContentItem, ToolCallLocation } from "../../services/session";

export type ToolCallHeaderDisplay = {
  primary: string;
  secondary: string;
  tooltip: string;
};

export type ToolInputDisplay = {
  text: string;
  asMarkdown: boolean;
};

type TimelineToolCarrier = {
  type: string;
  toolCall?: ToolCall;
};

function cleanLeadingDriveSlash(value: string): string {
  return value.replace(/^\/([A-Za-z]:[\\/])/, "$1");
}

function normalizeSlashes(value: string): string {
  return cleanLeadingDriveSlash((value || "").trim()).replace(/\\/g, "/");
}

function isWindowsDrivePath(value: string): boolean {
  return /^[A-Za-z]:\//.test(value);
}

function stripRootPrefix(normalizedPath: string, normalizedRoot: string): string | null {
  if (!normalizedPath || !normalizedRoot) {
    return null;
  }
  const caseInsensitive = isWindowsDrivePath(normalizedPath) || isWindowsDrivePath(normalizedRoot);
  const pathCmp = caseInsensitive ? normalizedPath.toLowerCase() : normalizedPath;
  const rootCmp = caseInsensitive ? normalizedRoot.toLowerCase() : normalizedRoot;
  if (pathCmp === rootCmp) {
    return ".";
  }
  if (pathCmp.startsWith(`${rootCmp}/`)) {
    return normalizedPath.slice(normalizedRoot.length + 1);
  }
  return null;
}

/**
 * Normalize a tool file path into a clean workspace-relative path when it lives
 * inside `rootPath`, handling `/C:/...` ACP paths and Windows drive-letter case.
 */
export function normalizeDisplayPath(path: string, rootPath?: string): string {
  const raw = path || "";
  const normalizedPath = normalizeSlashes(raw);
  if (!normalizedPath) {
    return raw;
  }
  const normalizedRoot = normalizeSlashes(rootPath || "").replace(/\/+$/g, "");
  if (normalizedRoot) {
    const relative = stripRootPrefix(normalizedPath, normalizedRoot);
    if (relative !== null) {
      return relative;
    }
  }
  return cleanLeadingDriveSlash(raw.trim()) || raw;
}

export function basename(path: string): string {
  const normalized = (path || "").replace(/\\/g, "/");
  const parts = normalized.split("/");
  return parts[parts.length - 1] || path;
}

function dirname(path: string): string {
  const normalized = (path || "").replace(/\\/g, "/");
  const idx = normalized.lastIndexOf("/");
  if (idx <= 0) {
    return "";
  }
  return normalized.slice(0, idx);
}

function positiveIntMeta(meta: Record<string, unknown> | undefined, key: string): number | null {
  const raw = meta?.[key];
  if (typeof raw === "number" && Number.isFinite(raw) && raw > 0) {
    return Math.trunc(raw);
  }
  if (typeof raw === "string" && /^\d+$/.test(raw.trim())) {
    const parsed = Number.parseInt(raw.trim(), 10);
    return parsed > 0 ? parsed : null;
  }
  return null;
}

function formatReadLineRange(meta?: Record<string, unknown>): string {
  const start = positiveIntMeta(meta, "startLine");
  if (!start) {
    return "";
  }
  const end = positiveIntMeta(meta, "endLine");
  if (end && end >= start) {
    return `L${start}-${end}`;
  }
  return `L${start}`;
}

function extractFilePrefixedPath(title: string): string | null {
  const match = title.match(/^File\s+(\/?[A-Za-z]:[\\/].+|\/.+)$/);
  return match?.[1] ? match[1].trim() : null;
}

function looksLikePathTitle(title: string): boolean {
  const normalized = normalizeSlashes(title);
  return /^([A-Za-z]:\/|\/|\.\/|\.\.\/)/.test(normalized);
}

function firstNonEmptyLine(text: string): string {
  for (const line of text.replace(/\r\n/g, "\n").replace(/\r/g, "\n").split("\n")) {
    const trimmed = line.trim();
    if (trimmed) {
      return trimmed;
    }
  }
  return text.trim();
}

function parseToolInputObject(meta?: Record<string, unknown>): Record<string, unknown> | null {
  const rawInput = typeof meta?.input === "string" ? meta.input.trim() : "";
  if (!rawInput || rawInput[0] !== "{") {
    return null;
  }
  try {
    const parsed = JSON.parse(rawInput) as unknown;
    return parsed && typeof parsed === "object" && !Array.isArray(parsed)
      ? (parsed as Record<string, unknown>)
      : null;
  } catch {
    return null;
  }
}

function firstNonEmptyStringField(obj: Record<string, unknown> | null | undefined, keys: string[]): string {
  if (!obj) {
    return "";
  }
  for (const key of keys) {
    const val = obj[key];
    if (typeof val === "string" && val.trim()) {
      return val.trim();
    }
  }
  return "";
}

export function extractToolDescription(meta?: Record<string, unknown>): string {
  const direct = firstNonEmptyStringField(meta, ["description", "toolSummary"]);
  if (direct) {
    return direct;
  }
  return firstNonEmptyStringField(parseToolInputObject(meta), [
    "toolSummary",
    "Description",
    "description",
    "intent",
  ]);
}

export function extractToolCommand(meta?: Record<string, unknown>): string {
  const direct = firstNonEmptyStringField(meta, ["command"]);
  if (direct) {
    return direct;
  }
  return firstNonEmptyStringField(parseToolInputObject(meta), ["CommandLine", "command", "cmd"]);
}

const CREATED_COMPLETED_AT_RE = /Created At:\s*([^\r\n]+)[\r\n]+Completed At:\s*([^\r\n]+)/;

function parseCreatedCompletedDurationMs(text: string): number | null {
  if (!text) {
    return null;
  }
  const match = text.match(CREATED_COMPLETED_AT_RE);
  if (!match) {
    return null;
  }
  const start = Date.parse(match[1].trim());
  const end = Date.parse(match[2].trim());
  if (!Number.isFinite(start) || !Number.isFinite(end) || end < start) {
    return null;
  }
  return Math.round(end - start);
}

export function extractToolDurationMs(
  meta?: Record<string, unknown>,
  content?: ToolCallContentItem[],
  fallbackText?: string,
): number | null {
  const rawDuration = meta?.durationMs;
  if (typeof rawDuration === "number" && Number.isFinite(rawDuration) && rawDuration >= 0) {
    return Math.round(rawDuration);
  }
  const joinedContent = (content || [])
    .map((item) => (item.type === "text" && typeof item.text === "string" ? item.text : ""))
    .filter(Boolean)
    .join("\n");
  const candidates = [
    joinedContent,
    typeof meta?.output === "string" ? meta.output : "",
    fallbackText || "",
  ];
  for (const candidate of candidates) {
    const parsed = parseCreatedCompletedDurationMs(candidate);
    if (parsed !== null) {
      return parsed;
    }
  }
  return null;
}

export function formatToolDuration(ms: number | null | undefined): string {
  if (ms == null || !Number.isFinite(ms) || ms < 0) {
    return "";
  }
  if (ms < 60_000) {
    return `${(ms / 1000).toFixed(1)}s`;
  }
  const mins = Math.floor(ms / 60_000);
  const secs = Math.round((ms % 60_000) / 1000);
  if (secs === 60) {
    return `${mins + 1}m 0s`;
  }
  return `${mins}m ${secs}s`;
}

export function formatCompactBytes(bytes: number | null | undefined): string {
  if (bytes == null || !Number.isFinite(bytes) || bytes <= 0) {
    return "";
  }
  if (bytes < 1024) {
    return `${Math.round(bytes)} B`;
  }
  if (bytes < 1_048_576) {
    return `${(bytes / 1024).toFixed(1)} KB`;
  }
  return `${(bytes / 1_048_576).toFixed(1)} MB`;
}

/**
 * Format collapsed card header fields so filenames are preserved at the front,
 * workspace-relative directories move to secondary metadata, and multiline scripts
 * show their first meaningful line.
 */
export function formatToolCallHeader(input: {
  kind?: string;
  title?: string;
  locations?: ToolCallLocation[];
  meta?: Record<string, unknown>;
  rootPath?: string;
  isUserShell?: boolean;
  isCollabTool?: boolean;
  collabToolName?: string;
  isFileChange?: boolean;
}): ToolCallHeaderDisplay {
  const normalizedKind = (input.kind || "").trim().toLowerCase();
  const rawTitle = (input.title || "").trim();
  const displayTitle = input.isFileChange && rawTitle.toLowerCase() === "file_change" ? "" : rawTitle;

  if (input.isUserShell) {
    const cmd = typeof input.meta?.command === "string" ? input.meta.command.trim() : "";
    const text = firstNonEmptyLine(cmd || displayTitle || "command");
    return { primary: text, secondary: "", tooltip: cmd || displayTitle || "" };
  }

  if (input.isCollabTool) {
    const text = displayTitle || input.collabToolName || "subagent";
    return { primary: text, secondary: "", tooltip: text };
  }

  if (normalizedKind === "execute") {
    const desc = extractToolDescription(input.meta);
    const cmd = extractToolCommand(input.meta);
    const isTitleEchoingCommand =
      Boolean(cmd) &&
      Boolean(displayTitle) &&
      (displayTitle === cmd ||
        stripLeadingShellPrompt(displayTitle) === stripLeadingShellPrompt(cmd) ||
        firstNonEmptyLine(displayTitle) === firstNonEmptyLine(cmd));

    if (desc) {
      const primary = firstNonEmptyLine(desc);
      const cmdPreview = cmd
        ? stripLeadingShellPrompt(firstNonEmptyLine(cmd))
        : !isTitleEchoingCommand && displayTitle && displayTitle !== desc
          ? firstNonEmptyLine(displayTitle)
          : "";
      const secondary = cmdPreview && cmdPreview !== primary ? cmdPreview : "";
      const tooltip = cmd ? `${desc}\n$ ${stripLeadingShellPrompt(cmd)}` : desc;
      return { primary, secondary, tooltip };
    }

    if (displayTitle && cmd && !isTitleEchoingCommand) {
      const primary = firstNonEmptyLine(displayTitle);
      const cmdPreview = stripLeadingShellPrompt(firstNonEmptyLine(cmd));
      const secondary = cmdPreview && cmdPreview !== primary ? cmdPreview : "";
      const tooltip = `${displayTitle}\n$ ${stripLeadingShellPrompt(cmd)}`;
      return { primary, secondary, tooltip };
    }

    if (!displayTitle && cmd) {
      return { primary: firstNonEmptyLine(cmd), secondary: "", tooltip: cmd };
    }
  }

  if (!displayTitle) {
    if (input.isFileChange) {
      return { primary: "", secondary: "", tooltip: "" };
    }
    return { primary: "tool", secondary: "", tooltip: "" };
  }

  const filePrefixed = extractFilePrefixedPath(displayTitle);
  const locationRel = input.locations?.[0]?.path ? normalizeDisplayPath(input.locations[0].path, input.rootPath) : "";
  const candidateRel = filePrefixed
    ? normalizeDisplayPath(filePrefixed, input.rootPath)
    : looksLikePathTitle(displayTitle)
    ? normalizeDisplayPath(displayTitle, input.rootPath)
    : locationRel && displayTitle === locationRel && locationRel.includes("/")
    ? locationRel
    : "";

  if (candidateRel) {
    const normalizedRel = normalizeSlashes(candidateRel);
    const primary = normalizedRel === "." ? "." : basename(normalizedRel);
    const dir = normalizedRel === "." ? "" : dirname(normalizedRel);
    const lineRange = normalizedKind === "read" ? formatReadLineRange(input.meta) : "";
    const secondary = [dir, lineRange].filter(Boolean).join(" · ");
    const tooltip = lineRange ? `${normalizedRel} (${lineRange})` : normalizedRel;
    return { primary, secondary, tooltip };
  }

  if (displayTitle.includes("\n") || displayTitle.includes("\r")) {
    const firstLine = firstNonEmptyLine(displayTitle);
    return { primary: firstLine, secondary: "", tooltip: displayTitle };
  }

  if (normalizedKind === "read") {
    const lineRange = formatReadLineRange(input.meta);
    return {
      primary: displayTitle,
      secondary: lineRange,
      tooltip: lineRange ? `${displayTitle} (${lineRange})` : "",
    };
  }

  return { primary: displayTitle, secondary: "", tooltip: "" };
}

function stripLeadingShellPrompt(text: string): string {
  return text.trim().replace(/^\$\s+/, "");
}

/**
 * Assemble command execution output text from content chunks or fallback result:
 * skips echoed command headers (e.g. OMP `$ ls`), drops adjacent identical
 * snapshots, and joins chunks with newlines instead of concatenating raw strings.
 */
export function buildExecuteOutputText(input: {
  content?: ToolCallContentItem[];
  result?: string;
  meta?: Record<string, unknown>;
  executeCommand: string;
}): string {
  const rawItems = (input.content || [])
    .map((item) => (item.type === "text" && typeof item.text === "string" ? item.text : ""))
    .filter((text) => text.length > 0);

  if (rawItems.length > 0) {
    const cmdTrimmed = (input.executeCommand || "").trim();
    const cmdWithoutPrompt = stripLeadingShellPrompt(cmdTrimmed);
    const filtered: string[] = [];

    rawItems.forEach((item, index) => {
      const trimmed = item.trim();
      if (!trimmed) {
        return;
      }
      if (index === 0 && cmdTrimmed) {
        const itemWithoutPrompt = stripLeadingShellPrompt(trimmed);
        if (trimmed === cmdTrimmed || (cmdWithoutPrompt && itemWithoutPrompt === cmdWithoutPrompt)) {
          return;
        }
      }
      const prev = filtered[filtered.length - 1];
      if (prev && prev.trim() === trimmed) {
        return;
      }
      filtered.push(item);
    });

    return filtered.join("\n");
  }

  const fallback = input.result || "";
  if (!fallback) {
    return "";
  }
  const rawInput = typeof input.meta?.input === "string" ? input.meta.input.trim() : "";
  if (fallback === rawInput || fallback === input.executeCommand) {
    return "";
  }
  return fallback;
}

export function classifyTextSectionKind(toolKind?: string): "markdown" | "code" {
  const normalized = (toolKind || "").trim().toLowerCase();
  switch (normalized) {
    case "todo":
    case "task":
    case "web_search":
    case "think":
    case "ask_user":
      return "markdown";
    default:
      return "code";
  }
}

export function formatTodoInputMarkdown(rawInput: string): string {
  try {
    const parsed = JSON.parse(rawInput) as {
      todos?: Array<{
        content?: string;
        status?: string;
        activeForm?: string;
      }>;
    };
    if (!Array.isArray(parsed?.todos) || parsed.todos.length === 0) {
      return "";
    }
    return parsed.todos
      .map((todo) => {
        const content = `${todo?.content || ""}`.trim();
        const activeForm = `${todo?.activeForm || ""}`.trim();
        const status = `${todo?.status || ""}`.trim().toLowerCase();
        if (status === "completed") {
          const label = content || activeForm;
          return label ? `- [x] ${label}` : "";
        }
        if (status === "in_progress") {
          const label = activeForm || content;
          return label ? `- [ ] ${label} _(in progress)_` : "";
        }
        const label = content || activeForm;
        return label ? `- [ ] ${label}` : "";
      })
      .filter(Boolean)
      .join("\n");
  } catch {
    return "";
  }
}

export function formatToolInputForDisplay(
  toolKind?: string,
  meta?: Record<string, unknown>,
  options?: { hasDiff?: boolean },
): ToolInputDisplay | null {
  const rawInput = typeof meta?.input === "string" ? meta.input.trim() : "";
  if (!rawInput || rawInput === "{}") {
    return null;
  }
  const normalized = (toolKind || "").trim().toLowerCase();
  if (normalized === "todo") {
    const todoMarkdown = formatTodoInputMarkdown(rawInput);
    if (todoMarkdown) {
      return { text: todoMarkdown, asMarkdown: true };
    }
  }
  if (normalized === "read" || normalized === "execute" || normalized === "ask_user") {
    return null;
  }
  if (normalized === "edit" && options?.hasDiff) {
    return null;
  }
  try {
    const parsed = JSON.parse(rawInput) as unknown;
    return { text: JSON.stringify(parsed, null, 2), asMarkdown: false };
  } catch {
    return { text: rawInput, asMarkdown: false };
  }
}

/**
 * Settle unfinished non-interactive tool calls to `complete` for historical turns.
 * While an active turn is streaming/pending, tools in that latest turn keep their
 * live `running` / `in_progress` / `pending` status.
 */
export function settleRunningTools<T extends TimelineToolCarrier>(items: T[], activeTurn = false): T[] {
  let settleBeforeIndex = items.length;
  if (activeTurn) {
    let lastUserIndex = -1;
    for (let i = items.length - 1; i >= 0; i -= 1) {
      if (items[i].type === "user_text") {
        lastUserIndex = i;
        break;
      }
    }
    settleBeforeIndex = lastUserIndex;
  }

  let changed = false;
  const next = items.map((item, index) => {
    if (index >= settleBeforeIndex || item.type !== "tool" || !item.toolCall) {
      return item;
    }
    const kind = (item.toolCall.kind || "").toLowerCase();
    if (kind === "ask_user" || kind === "task") {
      return item;
    }
    const status = (item.toolCall.status || "").toLowerCase();
    if (status === "running" || status === "in_progress" || status === "pending") {
      changed = true;
      return {
        ...item,
        toolCall: {
          ...item.toolCall,
          status: "complete",
        },
      };
    }
    return item;
  });

  return changed ? next : items;
}

/**
 * Merges streaming/incremental tool call meta without letting a stale partial `input`
 * survive once a compacted full update (`inputCompacted: true`) has stripped oversized input.
 */
export function mergeStreamToolCallMeta(
  existingMeta?: Record<string, unknown>,
  incomingMeta?: Record<string, unknown>,
): Record<string, unknown> {
  const nextMeta: Record<string, unknown> = { ...(existingMeta || {}), ...(incomingMeta || {}) };
  if (incomingMeta?.inputCompacted === true && incomingMeta.input === undefined) {
    delete nextMeta.input;
  }
  if (typeof incomingMeta?.input === "string") {
    delete nextMeta.inputCompacted;
  }
  return nextMeta;
}

/**
 * Merges lazy-loaded full tool call meta with live stream meta so compacted or stale partial
 * stream `input` never clobbers the complete `loadedMeta.input`, while preserving live timing fields.
 */
export function mergeLoadedToolCallMeta(
  streamMeta?: Record<string, unknown>,
  loadedMeta?: Record<string, unknown>,
): Record<string, unknown> | undefined {
  if (!streamMeta && !loadedMeta) {
    return undefined;
  }
  const merged: Record<string, unknown> = { ...(loadedMeta || {}), ...(streamMeta || {}) };
  const loadedInput = typeof loadedMeta?.input === "string" ? loadedMeta.input : "";
  const streamInput = typeof streamMeta?.input === "string" ? streamMeta.input : "";
  if (
    loadedInput.trim() &&
    (streamMeta?.inputCompacted === true ||
      typeof streamMeta?.input !== "string" ||
      loadedInput.length >= streamInput.length)
  ) {
    merged.input = loadedInput;
    delete merged.inputCompacted;
  }
  for (const key of ["output", "prompt", "questions"] as const) {
    const loadedValue = loadedMeta?.[key];
    const streamValue = streamMeta?.[key];
    if (loadedValue !== undefined && (streamValue === undefined || streamValue === "")) {
      merged[key] = loadedValue;
    }
  }
  return merged;
}

/**
 * Returns true only when tool call content carries renderable text or a non-empty diff body,
 * ignoring streaming placeholder diffs where both oldText and newText are empty.
 */
export function hasRenderableToolContent(content?: ToolCallContentItem[]): boolean {
  if (!Array.isArray(content) || content.length === 0) {
    return false;
  }
  return content.some((item) => {
    if (!item || typeof item !== "object") return false;
    if (item.type === "diff") {
      return (
        (typeof item.oldText === "string" && item.oldText.length > 0) ||
        (typeof item.newText === "string" && item.newText.length > 0)
      );
    }
    if (item.type === "text") {
      return typeof item.text === "string" && item.text.trim().length > 0;
    }
    return false;
  });
}
