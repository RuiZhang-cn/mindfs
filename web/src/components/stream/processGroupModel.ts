import type { TimelineItem } from "../../hooks/useSessionStream";
import type { TodoItem, TodoUpdate, ToolCall } from "../../services/session";
import { extractToolDurationMs, formatToolCallHeader } from "./toolCallModel";

export type DisplayThoughtTimelineItem = Extract<TimelineItem, { type: "thought" }> & {
  isThoughtActive?: boolean;
};

export type ProcessChildItem =
  | DisplayThoughtTimelineItem
  | Extract<TimelineItem, { type: "tool" }>;

export type ProcessGroupTimelineItem = {
  id: string;
  type: "process_group";
  items: ProcessChildItem[];
  isGroupActive: boolean;
  toolCount: number;
  thoughtCount: number;
  executeCount: number;
  readCount: number;
  editCount: number;
  searchCount: number;
  otherToolCount: number;
  failedCount: number;
  runningCount: number;
  totalDurationMs: number | null;
  startedAtMs: number | null;
  activeStepLabel: string;
};

export type DisplayTodoTimelineItem = Extract<TimelineItem, { type: "todo" }> & {
  isTodoActive?: boolean;
};

export type DisplayTimelineItem =
  | Exclude<TimelineItem, { type: "todo" | "thought" }>
  | DisplayThoughtTimelineItem
  | DisplayTodoTimelineItem
  | ProcessGroupTimelineItem;

function normalizedToolTitle(tc: Partial<ToolCall>): string {
  return (tc.title || "").trim().toLowerCase();
}

function normalizedToolKind(tc: Partial<ToolCall>): string {
  return (tc.kind || "").trim().toLowerCase();
}

export function isExitPlanModeToolCall(tc: Partial<ToolCall>): boolean {
  const kind = normalizedToolKind(tc);
  if (kind !== "" && kind !== "other" && kind !== "switch_mode") {
    return false;
  }
  const title = normalizedToolTitle(tc);
  return title === "exit_plan_mode" || title === "run exit_plan_mode";
}

export function isUpdateStepsToolCall(tc: Partial<ToolCall>): boolean {
  const kind = normalizedToolKind(tc);
  if (kind !== "" && kind !== "other" && kind !== "todo") {
    return false;
  }
  const title = normalizedToolTitle(tc);
  return title === "update_steps" || title === "run update_steps";
}

function normalizeStepStatus(rawStatus: unknown): string {
  const status = typeof rawStatus === "string" ? rawStatus.trim().toLowerCase() : "";
  if (status === "done" || status === "completed" || status === "skipped") {
    return "completed";
  }
  if (status === "in_progress") {
    return "in_progress";
  }
  if (status === "failed") {
    return "failed";
  }
  return "pending";
}

export function extractTodoFromUpdateSteps(tc: Partial<ToolCall>): TodoUpdate | null {
  let rawSteps: unknown[] | null = Array.isArray(tc.meta?.steps) ? tc.meta.steps : null;
  if (!rawSteps && typeof tc.meta?.input === "string") {
    const rawInput = tc.meta.input.trim();
    if (rawInput.startsWith("{")) {
      try {
        const parsed = JSON.parse(rawInput) as { steps?: unknown };
        if (Array.isArray(parsed?.steps)) {
          rawSteps = parsed.steps;
        }
      } catch {
        rawSteps = null;
      }
    }
  }
  if (!rawSteps || rawSteps.length === 0) {
    return null;
  }
  const items: TodoItem[] = [];
  for (const step of rawSteps) {
    if (!step || typeof step !== "object") {
      continue;
    }
    const record = step as { title?: unknown; content?: unknown; status?: unknown };
    const title =
      typeof record.title === "string" && record.title.trim()
        ? record.title.trim()
        : typeof record.content === "string" && record.content.trim()
          ? record.content.trim()
          : "";
    if (!title) {
      continue;
    }
    items.push({
      content: title,
      status: normalizeStepStatus(record.status),
    });
  }
  return items.length > 0 ? { items } : null;
}

function isRunningToolStatus(status?: string): boolean {
  const normalized = (status || "").trim().toLowerCase();
  return normalized === "running" || normalized === "pending" || normalized === "in_progress";
}

function isFailedToolStatus(status?: string): boolean {
  const normalized = (status || "").trim().toLowerCase();
  return normalized === "failed" || normalized === "error";
}

function isGroupableProcessItem(item: TimelineItem): item is ProcessChildItem {
  if (item.type === "thought") {
    return true;
  }
  if (item.type !== "tool") {
    return false;
  }
  const kind = normalizedToolKind(item.toolCall);
  if (kind === "ask_user") {
    return false;
  }
  if (item.toolCall.meta?.source === "userShell") {
    return false;
  }
  return true;
}

function finiteTimestampMs(value: unknown): number | null {
  return typeof value === "number" && Number.isFinite(value) && value > 0 ? value : null;
}

function buildProcessGroupItem(
  run: ProcessChildItem[],
  isGroupActive: boolean,
  rootPath?: string,
): ProcessGroupTimelineItem {
  let toolCount = 0;
  let thoughtCount = 0;
  let executeCount = 0;
  let readCount = 0;
  let editCount = 0;
  let searchCount = 0;
  let otherToolCount = 0;
  let failedCount = 0;
  let runningCount = 0;
  let minStartedAtMs: number | null = null;
  const intervals: Array<[number, number]> = [];
  let unboundedDurationMs = 0;
  let hasAnyDuration = false;

  let lastRunningTool: ToolCall | null = null;
  let lastTool: ToolCall | null = null;

  for (const child of run) {
    if (child.type === "thought") {
      thoughtCount += 1;
      continue;
    }
    const tc = child.toolCall;
    toolCount += 1;
    lastTool = tc;

    const kind = normalizedToolKind(tc);
    if (kind === "execute") {
      executeCount += 1;
    } else if (kind === "read") {
      readCount += 1;
    } else if (kind === "edit" || kind === "delete" || kind === "move") {
      editCount += 1;
    } else if (kind === "search" || kind === "web_search") {
      searchCount += 1;
    } else {
      otherToolCount += 1;
    }

    if (isFailedToolStatus(tc.status)) {
      failedCount += 1;
    }
    if (isRunningToolStatus(tc.status)) {
      runningCount += 1;
      lastRunningTool = tc;
    }

    const meta = tc.meta;
    const startedAt = finiteTimestampMs(meta?.startedAtMs);
    if (startedAt !== null && (minStartedAtMs === null || startedAt < minStartedAtMs)) {
      minStartedAtMs = startedAt;
    }
    const durationMs = extractToolDurationMs(meta, tc.content);
    const updatedAt = finiteTimestampMs(meta?.updatedAtMs);

    if (startedAt !== null) {
      const endAt =
        durationMs !== null
          ? startedAt + durationMs
          : updatedAt !== null && updatedAt >= startedAt
            ? updatedAt
            : null;
      if (endAt !== null) {
        intervals.push([startedAt, endAt]);
        hasAnyDuration = true;
      }
    } else if (durationMs !== null) {
      unboundedDurationMs += durationMs;
      hasAnyDuration = true;
    }
  }

  let mergedIntervalMs = 0;
  if (intervals.length > 0) {
    intervals.sort((a, b) => a[0] - b[0] || a[1] - b[1]);
    let [curStart, curEnd] = intervals[0];
    for (let i = 1; i < intervals.length; i += 1) {
      const [nextStart, nextEnd] = intervals[i];
      if (nextStart <= curEnd) {
        if (nextEnd > curEnd) {
          curEnd = nextEnd;
        }
      } else {
        mergedIntervalMs += curEnd - curStart;
        curStart = nextStart;
        curEnd = nextEnd;
      }
    }
    mergedIntervalMs += curEnd - curStart;
  }

  const labelTarget = lastRunningTool || lastTool;
  let activeStepLabel = "";
  if (labelTarget) {
    const isCollabTool =
      labelTarget.meta?.rawType === "collabToolCall" ||
      labelTarget.meta?.type === "collabAgentToolCall";
    const collabToolName =
      typeof labelTarget.meta?.tool === "string" ? labelTarget.meta.tool.trim() : "";
    const kind = normalizedToolKind(labelTarget);
    const isFileChange = kind === "edit" || kind === "delete" || kind === "move";
    activeStepLabel = formatToolCallHeader({
      kind: labelTarget.kind,
      title: labelTarget.title,
      locations: labelTarget.locations,
      meta: labelTarget.meta,
      rootPath,
      isUserShell: false,
      isCollabTool,
      collabToolName,
      isFileChange,
    }).primary;
  }

  return {
    id: `group:${run[0].id}`,
    type: "process_group",
    items: run,
    isGroupActive,
    toolCount,
    thoughtCount,
    executeCount,
    readCount,
    editCount,
    searchCount,
    otherToolCount,
    failedCount,
    runningCount,
    totalDurationMs: hasAnyDuration ? Math.round(mergedIntervalMs + unboundedDurationMs) : null,
    startedAtMs: minStartedAtMs,
    activeStepLabel,
  };
}

export function buildDisplayTimeline(
  items: TimelineItem[],
  activeTurn = false,
  rootPath?: string,
): DisplayTimelineItem[] {
  if (!items.length) {
    return [];
  }

  type TextTimelineItem = Extract<TimelineItem, { type: "user_text" | "assistant_text" }>;
  type TurnSegment = {
    userItem: TextTimelineItem | null;
    bodyItems: TimelineItem[];
  };

  const segments: TurnSegment[] = [];
  let currentSegment: TurnSegment = { userItem: null, bodyItems: [] };

  for (const item of items) {
    if (item.type === "user_text" && !item.steered) {
      if (currentSegment.userItem || currentSegment.bodyItems.length > 0) {
        segments.push(currentSegment);
      }
      currentSegment = { userItem: item, bodyItems: [] };
    } else {
      currentSegment.bodyItems.push(item);
    }
  }
  if (currentSegment.userItem || currentSegment.bodyItems.length > 0) {
    segments.push(currentSegment);
  }

  const out: DisplayTimelineItem[] = [];

  segments.forEach((segment, segIdx) => {
    const isLatestTurn = segIdx === segments.length - 1;
    const filteredItems: TimelineItem[] = [];
    let latestTodo: TodoUpdate | null = null;
    let latestTodoTimestamp: string | undefined;

    for (const item of segment.bodyItems) {
      if (item.type === "todo") {
        if (Array.isArray(item.todoUpdate?.items) && item.todoUpdate.items.length > 0) {
          latestTodo = item.todoUpdate;
          if (item.timestamp) {
            latestTodoTimestamp = item.timestamp;
          }
        }
        continue;
      }
      if (item.type === "tool") {
        if (isExitPlanModeToolCall(item.toolCall)) {
          continue;
        }
        if (isUpdateStepsToolCall(item.toolCall)) {
          const converted = extractTodoFromUpdateSteps(item.toolCall);
          if (converted && converted.items.length > 0) {
            latestTodo = converted;
          }
          continue;
        }
      }
      filteredItems.push(item);
    }

    if (segment.userItem) {
      out.push(segment.userItem);
    }

    if (latestTodo) {
      const turnAnchorId = segment.userItem?.id || `pre-${segIdx}`;
      const hasIncomplete = latestTodo.items.some(
        (entry) =>
          !["completed", "done", "skipped"].includes((entry?.status || "").trim().toLowerCase()),
      );
      out.push({
        id: `todo:turn:${turnAnchorId}`,
        type: "todo",
        todoUpdate: latestTodo,
        timestamp: latestTodoTimestamp,
        isTodoActive: activeTurn && isLatestTurn && hasIncomplete,
      });
    }

    let i = 0;
    while (i < filteredItems.length) {
      const item = filteredItems[i];
      if (!isGroupableProcessItem(item)) {
        out.push(item as DisplayTimelineItem);
        i += 1;
        continue;
      }

      const toProcessChild = (entry: ProcessChildItem, entryIdx: number): ProcessChildItem => {
        if (entry.type !== "thought") {
          return entry;
        }
        return {
          ...entry,
          isThoughtActive:
            activeTurn && isLatestTurn && entryIdx === filteredItems.length - 1,
        };
      };

      const run: ProcessChildItem[] = [toProcessChild(item, i)];
      let j = i + 1;
      while (j < filteredItems.length) {
        const nextItem = filteredItems[j];
        if (!isGroupableProcessItem(nextItem)) {
          break;
        }
        run.push(toProcessChild(nextItem, j));
        j += 1;
      }

      if (run.length === 1) {
        out.push(run[0]);
      } else {
        const hasTrailingItems = j < filteredItems.length;
        const isGroupActive = activeTurn && isLatestTurn && !hasTrailingItems;
        out.push(buildProcessGroupItem(run, isGroupActive, rootPath));
      }
      i = j;
    }
  });

  return out;
}
