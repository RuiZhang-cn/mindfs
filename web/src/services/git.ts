import { appURL } from "./base";
import { protectedJSON } from "./api";
import { getCachedGitDiff, setCachedGitDiff, type CachedGitDiffPayload } from "./file";
import {
  gitSubRepoScopeKey,
  isGitScopeKeyForRoot,
  joinSubRepoPath,
  normalizeSubRepoName,
  normalizeVcsKind,
  type SubRepoInfo,
  type VcsKind,
} from "./gitSubRepos";

export { normalizeVcsKind, type SubRepoInfo, type VcsKind };

// "?" (unversioned), "!" (missing) and "U" (conflicted) are SVN-only codes.
export type GitStatusCode = "M" | "A" | "D" | "R" | "??" | "?" | "!" | "U";

const activeSubRepoByRoot = new Map<string, string>();

export function setGitSubRepoForRoot(rootId: string, subrepo?: string | null): void {
  const root = String(rootId || "").trim();
  if (!root) return;
  const normalized = normalizeSubRepoName(subrepo);
  if (normalized) {
    activeSubRepoByRoot.set(root, normalized);
  } else {
    activeSubRepoByRoot.delete(root);
  }
}

export function getGitSubRepoForRoot(rootId: string): string {
  return activeSubRepoByRoot.get(String(rootId || "").trim()) || "";
}

export function clearGitSubRepoForRoot(rootId: string): void {
  activeSubRepoByRoot.delete(String(rootId || "").trim());
}

function resolveSubRepoArg(rootId: string, explicitSubRepo?: string | null): string {
  if (explicitSubRepo !== undefined) {
    return normalizeSubRepoName(explicitSubRepo);
  }
  return getGitSubRepoForRoot(rootId);
}

const SVN_REVISION_PATTERN = /^r\d+$/;

/** True when a history payload/items come from an SVN working copy. */
export function isSvnHistory(vcsKind: VcsKind | undefined, items: Array<{ hash: string }>): boolean {
  if (vcsKind) {
    return vcsKind === "svn";
  }
  return items.length > 0 && items.every((item) => SVN_REVISION_PATTERN.test(item.hash));
}

export type GitStatusItem = {
  path: string;
  display_path?: string;
  old_path?: string;
  status: GitStatusCode;
  staged?: boolean;
  additions: number;
  deletions: number;
  is_dir?: boolean;
};

export type GitStatusPayload = {
  available: boolean;
  vcs_kind?: VcsKind;
  branch?: string;
  dirty_count: number;
  items: GitStatusItem[];
};

export type GitDiffPayload = CachedGitDiffPayload & {
  path: string;
  display_path?: string;
  old_path?: string;
  status: GitStatusCode | string;
  additions: number;
  deletions: number;
  content: string;
  vcs_kind?: VcsKind;
  subrepo?: string;
  commit?: string;
  base_head?: string;
  target_head?: string;
  source?: "worktree" | "commit" | "commit_range";
};

export type GitHistoryItem = {
  hash: string;
  message: string;
  commit_time: string;
  remote?: boolean;
};

export type GitHistoryPayload = {
  available: boolean;
  vcs_kind?: VcsKind;
  items: GitHistoryItem[];
  has_more: boolean;
  commit_missing?: boolean;
  remote_head?: string;
};

export type GitCommitFilesPayload = {
  commit: string;
  vcs_kind?: VcsKind;
  items: GitStatusItem[];
};

export type SvnBackupFile = {
  path: string;
  status: string;
  size: number;
};

export type SvnBackupResult = {
  vcs_kind: "svn";
  path: string;
  name: string;
  branch?: string;
  created_at: string;
  file_count: number;
  total_bytes: number;
  files: SvnBackupFile[];
  skipped?: Array<{ path: string; reason: string; size?: number }>;
};

export type SvnBackupListItem = {
  name: string;
  path: string;
  size: number;
  created_at: string;
};

export type GitBranchItem = {
  name: string;
  current: boolean;
};

export type GitBranchesPayload = {
  current?: string;
  branches: GitBranchItem[];
};

export type GitWorktreeItem = {
  path: string;
  branch?: string;
  head?: string;
  current: boolean;
};

export type GitWorktreesPayload = {
  items: GitWorktreeItem[];
};

export type GitActionPayload = {
  output: string;
  status: GitStatusPayload;
};

function normalizeGitStatusPayload(payload: any): GitStatusPayload {
  return {
    available: payload?.available === true,
    vcs_kind: normalizeVcsKind(payload?.vcs_kind),
    branch: typeof payload?.branch === "string" ? payload.branch : undefined,
    dirty_count: Number(payload?.dirty_count) || 0,
    items: Array.isArray(payload?.items) ? payload.items as GitStatusItem[] : [],
  };
}

function normalizeGitActionPayload(payload: any): GitActionPayload {
  return {
    output: typeof payload?.output === "string" ? payload.output : "",
    status: normalizeGitStatusPayload(payload?.status || {}),
  };
}

export async function fetchGitStatus(rootId: string, subrepo?: string): Promise<GitStatusPayload> {
  const effectiveSub = resolveSubRepoArg(rootId, subrepo);
  const params = new URLSearchParams({ root: rootId });
  if (effectiveSub) {
    params.set("subrepo", effectiveSub);
  }
  const payload = await protectedJSON<any>(appURL("/api/git/status", params));
  return normalizeGitStatusPayload(payload);
}

export async function fetchGitStatusByPath(path: string): Promise<GitStatusPayload> {
  const payload = await protectedJSON<any>(appURL("/api/git/status", new URLSearchParams({ path })));
  return normalizeGitStatusPayload(payload);
}

const DEFAULT_HISTORY_LIMIT = 10;
const HISTORY_LIST_STORAGE_PREFIX = "mindfs.git.history.list:";
const COMMIT_FILES_STORAGE_PREFIX = "mindfs.git.history.files:";
const COMMIT_DIFF_STORAGE_PREFIX = "mindfs.git.history.diff.v2:";

type GitHistoryCacheEntry = {
  items: GitHistoryItem[];
  hasMore: boolean;
  remoteHead?: string;
  vcsKind?: VcsKind;
};

const gitHistoryListCache = new Map<string, GitHistoryCacheEntry>();
const gitHistoryInflight = new Map<string, Promise<GitHistoryPayload>>();
const gitCommitFilesCache = new Map<string, GitCommitFilesPayload>();
const gitCommitFilesInflight = new Map<string, Promise<GitCommitFilesPayload>>();
const gitCommitDiffCache = new Map<string, GitDiffPayload>();
const gitCommitDiffInflight = new Map<string, Promise<GitDiffPayload>>();

function canUseStorage(): boolean {
  return typeof window !== "undefined" && !!window.localStorage;
}

function readStorageJSON<T>(key: string): T | null {
  if (!canUseStorage()) return null;
  try {
    const raw = window.localStorage.getItem(key);
    return raw ? JSON.parse(raw) as T : null;
  } catch {
    return null;
  }
}

function writeStorageJSON(key: string, value: unknown): void {
  if (!canUseStorage()) return;
  try {
    window.localStorage.setItem(key, JSON.stringify(value));
  } catch {}
}

function removeStorageByPrefix(prefix: string): void {
  if (!canUseStorage()) return;
  for (const key of Array.from({ length: window.localStorage.length }, (_, index) => window.localStorage.key(index)).filter(Boolean) as string[]) {
    if (key.startsWith(prefix)) {
      window.localStorage.removeItem(key);
    }
  }
}

function historyListStorageKey(rootId: string): string {
  return `${HISTORY_LIST_STORAGE_PREFIX}${encodeURIComponent(rootId)}`;
}

function commitFilesStorageKey(rootId: string, commit: string): string {
  return `${COMMIT_FILES_STORAGE_PREFIX}${encodeURIComponent(rootId)}:${encodeURIComponent(commit)}`;
}

function commitDiffStorageKey(rootId: string, commit: string, oldPath: string, path: string): string {
  return `${COMMIT_DIFF_STORAGE_PREFIX}${encodeURIComponent(rootId)}:${encodeURIComponent(commit)}:${encodeURIComponent(oldPath)}:${encodeURIComponent(path)}`;
}

function getHistoryCacheEntry(rootId: string): GitHistoryCacheEntry | null {
  const cached = gitHistoryListCache.get(rootId);
  if (cached) {
    return cached;
  }
  const persisted = readStorageJSON<GitHistoryCacheEntry>(historyListStorageKey(rootId));
  if (persisted && Array.isArray(persisted.items)) {
    const normalized = {
      items: persisted.items.filter((item) => !!item?.hash),
      hasMore: persisted.hasMore === true,
      remoteHead: typeof persisted.remoteHead === "string" ? persisted.remoteHead : undefined,
      vcsKind: normalizeVcsKind(persisted.vcsKind),
    };
    normalized.items = applyRemoteHead(normalized.items, normalized.remoteHead);
    gitHistoryListCache.set(rootId, normalized);
    return normalized;
  }
  return null;
}

function setHistoryCacheEntry(rootId: string, entry: GitHistoryCacheEntry): void {
  gitHistoryListCache.set(rootId, entry);
  writeStorageJSON(historyListStorageKey(rootId), entry);
}

function normalizeGitHistoryPayload(payload: any): GitHistoryPayload {
  return {
    available: payload?.available === true,
    vcs_kind: normalizeVcsKind(payload?.vcs_kind),
    items: Array.isArray(payload?.items)
      ? payload.items
          .map((item: any) => ({
            hash: typeof item?.hash === "string" ? item.hash : "",
            message: typeof item?.message === "string" ? item.message : "",
            commit_time: typeof item?.commit_time === "string" ? item.commit_time : "",
            remote: item?.remote === true,
          }))
          .filter((item: GitHistoryItem) => !!item.hash)
      : [],
    has_more: payload?.has_more === true,
    commit_missing: payload?.commit_missing === true,
    remote_head: typeof payload?.remote_head === "string" ? payload.remote_head : undefined,
  };
}

function applyRemoteHead(items: GitHistoryItem[], remoteHead?: string): GitHistoryItem[] {
  if (!remoteHead) {
    return items;
  }
  const remoteHeadIndex = items.findIndex((item) => item.hash === remoteHead);
  if (remoteHeadIndex < 0) {
    return items;
  }
  return items.map((item, index) => (
    index >= remoteHeadIndex ? { ...item, remote: true } : item
  ));
}

function mergeHistoryItems(existing: GitHistoryItem[], next: GitHistoryItem[]): GitHistoryItem[] {
  const seen = new Set(existing.map((item) => item.hash));
  const merged = existing.slice();
  next.forEach((item) => {
    if (!seen.has(item.hash)) {
      seen.add(item.hash);
      merged.push(item);
    }
  });
  return merged;
}

export function getCachedGitHistory(rootId: string, subrepo?: string): GitHistoryPayload | null {
  const scopeKey = gitSubRepoScopeKey(rootId, resolveSubRepoArg(rootId, subrepo));
  const cached = getHistoryCacheEntry(scopeKey);
  if (!cached) {
    return null;
  }
  return {
    available: true,
    vcs_kind: cached.vcsKind,
    items: cached.items.slice(),
    has_more: cached.hasMore,
    remote_head: cached.remoteHead,
  };
}

export function getCachedGitHistoryHead(
  rootId: string,
  limit = DEFAULT_HISTORY_LIMIT,
  subrepo?: string,
): GitHistoryPayload | null {
  const scopeKey = gitSubRepoScopeKey(rootId, resolveSubRepoArg(rootId, subrepo));
  const cached = getHistoryCacheEntry(scopeKey);
  if (!cached) {
    return null;
  }
  return {
    available: true,
    vcs_kind: cached.vcsKind,
    items: cached.items.slice(0, limit),
    has_more: cached.items.length > limit || cached.hasMore,
    remote_head: cached.remoteHead,
  };
}

export function clearGitHistoryCache(rootId?: string, subrepo?: string): void {
  const scopeKey = rootId ? gitSubRepoScopeKey(rootId, resolveSubRepoArg(rootId, subrepo)) : undefined;
  if (scopeKey) {
    gitHistoryListCache.delete(scopeKey);
    if (canUseStorage()) {
      window.localStorage.removeItem(historyListStorageKey(scopeKey));
    }
    removeStorageByPrefix(`${COMMIT_FILES_STORAGE_PREFIX}${encodeURIComponent(scopeKey)}:`);
    removeStorageByPrefix(`${COMMIT_DIFF_STORAGE_PREFIX}${encodeURIComponent(scopeKey)}:`);
  } else {
    gitHistoryListCache.clear();
    removeStorageByPrefix(HISTORY_LIST_STORAGE_PREFIX);
    removeStorageByPrefix(COMMIT_FILES_STORAGE_PREFIX);
    removeStorageByPrefix(COMMIT_DIFF_STORAGE_PREFIX);
  }
  const clearMap = (cache: Map<string, unknown>) => {
    for (const key of Array.from(cache.keys())) {
      if (!scopeKey || key.startsWith(`${scopeKey}:`)) {
        cache.delete(key);
      }
    }
  };
  clearMap(gitHistoryInflight as Map<string, unknown>);
  clearMap(gitCommitFilesCache as Map<string, unknown>);
  clearMap(gitCommitFilesInflight as Map<string, unknown>);
  clearMap(gitCommitDiffCache as Map<string, unknown>);
  clearMap(gitCommitDiffInflight as Map<string, unknown>);
}

export function clearGitHistoryCacheForRoot(rootId: string): void {
  const root = String(rootId || "").trim();
  if (!root) {
    return;
  }
  for (const key of Array.from(gitHistoryListCache.keys())) {
    if (isGitScopeKeyForRoot(key, root)) {
      gitHistoryListCache.delete(key);
    }
  }
  removeStorageByPrefix(`${HISTORY_LIST_STORAGE_PREFIX}${encodeURIComponent(root)}`);
  removeStorageByPrefix(`${COMMIT_FILES_STORAGE_PREFIX}${encodeURIComponent(root)}`);
  removeStorageByPrefix(`${COMMIT_DIFF_STORAGE_PREFIX}${encodeURIComponent(root)}`);
  const clearMap = (cache: Map<string, unknown>) => {
    for (const key of Array.from(cache.keys())) {
      const scopePart = key.split(":")[0] || "";
      if (isGitScopeKeyForRoot(scopePart, root)) {
        cache.delete(key);
      }
    }
  };
  clearMap(gitHistoryInflight as Map<string, unknown>);
  clearMap(gitCommitFilesCache as Map<string, unknown>);
  clearMap(gitCommitFilesInflight as Map<string, unknown>);
  clearMap(gitCommitDiffCache as Map<string, unknown>);
  clearMap(gitCommitDiffInflight as Map<string, unknown>);
}

export async function fetchGitHistory(
  rootId: string,
  options?: { beforeCommit?: string; afterCommit?: string; limit?: number; force?: boolean; subrepo?: string },
): Promise<GitHistoryPayload> {
  const limit = options?.limit || DEFAULT_HISTORY_LIMIT;
  const beforeCommit = options?.beforeCommit || "";
  const afterCommit = options?.afterCommit || "";
  const effectiveSub = resolveSubRepoArg(rootId, options?.subrepo);
  const scopeKey = gitSubRepoScopeKey(rootId, effectiveSub);
  const cached = getHistoryCacheEntry(scopeKey);
  if (!options?.force && !beforeCommit && !afterCommit && cached) {
    return {
      available: true,
      vcs_kind: cached.vcsKind,
      items: cached.items.slice(0, limit),
      has_more: cached.items.length > limit || cached.hasMore,
      remote_head: cached.remoteHead,
    };
  }
  if (!options?.force && beforeCommit && cached) {
    const index = cached.items.findIndex((item) => item.hash === beforeCommit);
    if (index >= 0) {
      const cachedPage = cached.items.slice(index + 1, index + 1 + limit);
      if (cachedPage.length > 0 || !cached.hasMore) {
        return { available: true, vcs_kind: cached.vcsKind, items: cachedPage, has_more: cached.hasMore, remote_head: cached.remoteHead };
      }
    }
  }

  const key = `${scopeKey}:${beforeCommit}:${afterCommit}:${limit}`;
  const inflight = gitHistoryInflight.get(key);
  if (inflight) {
    return inflight;
  }
  const params = new URLSearchParams({
    root: rootId,
    limit: String(limit),
    ...(beforeCommit ? { before_commit: beforeCommit } : {}),
    ...(afterCommit ? { after_commit: afterCommit } : {}),
  });
  if (effectiveSub) {
    params.set("subrepo", effectiveSub);
  }
  const promise = protectedJSON<any>(
    appURL("/api/git/history", params),
  ).then((payload) => {
    const normalized = normalizeGitHistoryPayload(payload);
    if (normalized.commit_missing) {
      clearGitHistoryCache(rootId, effectiveSub);
      return normalized;
    }
    const existing = getHistoryCacheEntry(scopeKey);
    if (!normalized.available) {
      return normalized;
    }
    if (!beforeCommit && !afterCommit) {
      const remoteHead = normalized.remote_head;
      setHistoryCacheEntry(scopeKey, {
        items: applyRemoteHead(normalized.items.slice(), remoteHead),
        hasMore: normalized.has_more,
        remoteHead,
        vcsKind: normalized.vcs_kind,
      });
    } else if (beforeCommit) {
      const remoteHead = normalized.remote_head || existing?.remoteHead;
      setHistoryCacheEntry(scopeKey, {
        items: applyRemoteHead(mergeHistoryItems(existing?.items || [], normalized.items), remoteHead),
        hasMore: normalized.has_more,
        remoteHead,
        vcsKind: normalized.vcs_kind || existing?.vcsKind,
      });
    } else if (afterCommit) {
      // afterCommit is a change probe. A reset/rebase can leave afterCommit as an
      // existing object that is no longer in the current HEAD history, so blindly
      // prepending new commits to the cached list can show stale commits.
    }
    return {
      ...normalized,
      items: applyRemoteHead(normalized.items, normalized.remote_head),
    };
  }).finally(() => {
    gitHistoryInflight.delete(key);
  });
  gitHistoryInflight.set(key, promise);
  return promise;
}

export async function fetchGitCommitFiles(
  rootId: string,
  commit: string,
  subrepo?: string,
): Promise<GitCommitFilesPayload> {
  const effectiveSub = resolveSubRepoArg(rootId, subrepo);
  const scopeKey = gitSubRepoScopeKey(rootId, effectiveSub);
  const key = `${scopeKey}:${commit}`;
  const cached = gitCommitFilesCache.get(key);
  if (cached) {
    return cached;
  }
  const persisted = readStorageJSON<GitCommitFilesPayload>(commitFilesStorageKey(scopeKey, commit));
  if (persisted && Array.isArray(persisted.items)) {
    gitCommitFilesCache.set(key, persisted);
    return persisted;
  }
  const inflight = gitCommitFilesInflight.get(key);
  if (inflight) {
    return inflight;
  }
  const params = new URLSearchParams({ root: rootId, commit });
  if (effectiveSub) {
    params.set("subrepo", effectiveSub);
  }
  const promise = protectedJSON<any>(
    appURL("/api/git/commit/files", params),
  ).then((payload) => {
    const normalized: GitCommitFilesPayload = {
      commit: typeof payload?.commit === "string" ? payload.commit : commit,
      vcs_kind: normalizeVcsKind(payload?.vcs_kind),
      items: Array.isArray(payload?.items) ? payload.items as GitStatusItem[] : [],
    };
    gitCommitFilesCache.set(key, normalized);
    writeStorageJSON(commitFilesStorageKey(scopeKey, commit), normalized);
    return normalized;
  }).finally(() => {
    gitCommitFilesInflight.delete(key);
  });
  gitCommitFilesInflight.set(key, promise);
  return promise;
}

export async function fetchGitBranches(rootId: string, subrepo?: string): Promise<GitBranchesPayload> {
  const effectiveSub = resolveSubRepoArg(rootId, subrepo);
  const params = new URLSearchParams({ root: rootId });
  if (effectiveSub) {
    params.set("subrepo", effectiveSub);
  }
  const payload = await protectedJSON<any>(appURL("/api/git/branches", params));
  return {
    current: typeof payload?.current === "string" ? payload.current : undefined,
    branches: Array.isArray(payload?.branches)
      ? payload.branches
          .map((item: any) => ({
            name: typeof item?.name === "string" ? item.name : "",
            current: item?.current === true,
          }))
          .filter((item: GitBranchItem) => !!item.name)
      : [],
  };
}

export async function checkoutGitBranch(rootId: string, branch: string, subrepo?: string): Promise<GitStatusPayload> {
  const effectiveSub = resolveSubRepoArg(rootId, subrepo);
  const payload = await protectedJSON<any>(appURL("/api/git/checkout"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: rootId, branch, ...(effectiveSub ? { subrepo: effectiveSub } : {}) }),
  });
  return normalizeGitStatusPayload(payload?.status || {});
}

export async function pullGit(rootId: string, subrepo?: string): Promise<GitActionPayload> {
  const effectiveSub = resolveSubRepoArg(rootId, subrepo);
  const payload = await protectedJSON<any>(appURL("/api/git/pull"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: rootId, ...(effectiveSub ? { subrepo: effectiveSub } : {}) }),
  });
  return normalizeGitActionPayload(payload);
}

export async function pushGit(rootId: string, subrepo?: string): Promise<GitActionPayload> {
  const effectiveSub = resolveSubRepoArg(rootId, subrepo);
  const payload = await protectedJSON<any>(appURL("/api/git/push"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: rootId, ...(effectiveSub ? { subrepo: effectiveSub } : {}) }),
  });
  return normalizeGitActionPayload(payload);
}

export async function commitGit(rootId: string, message: string, subrepo?: string): Promise<GitActionPayload> {
  const effectiveSub = resolveSubRepoArg(rootId, subrepo);
  const payload = await protectedJSON<any>(appURL("/api/git/commit"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: rootId, message, ...(effectiveSub ? { subrepo: effectiveSub } : {}) }),
  });
  return normalizeGitActionPayload(payload);
}

export async function stageGitItem(rootId: string, item: Pick<GitStatusItem, "path">, subrepo?: string): Promise<GitActionPayload> {
  const effectiveSub = resolveSubRepoArg(rootId, subrepo);
  const payload = await protectedJSON<any>(appURL("/api/git/stage"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: rootId, path: item.path, ...(effectiveSub ? { subrepo: effectiveSub } : {}) }),
  });
  return normalizeGitActionPayload(payload);
}

export async function unstageGitItem(rootId: string, item: Pick<GitStatusItem, "path">, subrepo?: string): Promise<GitActionPayload> {
  const effectiveSub = resolveSubRepoArg(rootId, subrepo);
  const payload = await protectedJSON<any>(appURL("/api/git/unstage"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: rootId, path: item.path, ...(effectiveSub ? { subrepo: effectiveSub } : {}) }),
  });
  return normalizeGitActionPayload(payload);
}

export async function discardGitItem(rootId: string, item: Pick<GitStatusItem, "path" | "status">, subrepo?: string): Promise<GitActionPayload> {
  const effectiveSub = resolveSubRepoArg(rootId, subrepo);
  const payload = await protectedJSON<any>(appURL("/api/git/discard"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: rootId, path: item.path, status: item.status, ...(effectiveSub ? { subrepo: effectiveSub } : {}) }),
  });
  return normalizeGitActionPayload(payload);
}

export async function fetchGitWorktrees(rootId: string): Promise<GitWorktreesPayload> {
  const payload = await protectedJSON<any>(appURL("/api/git/worktrees", new URLSearchParams({ root: rootId })));
  return {
    items: Array.isArray(payload?.items)
      ? payload.items
          .map((item: any) => ({
            path: typeof item?.path === "string" ? item.path : "",
            branch: typeof item?.branch === "string" ? item.branch : undefined,
            head: typeof item?.head === "string" ? item.head : undefined,
            current: item?.current === true,
          }))
          .filter((item: GitWorktreeItem) => !!item.path)
      : [],
  };
}

export async function createGitWorktree(input: {
  rootId: string;
  parentPath: string;
  name: string;
  branchMode: "new" | "existing";
  branch?: string;
}): Promise<any> {
  return protectedJSON<any>(appURL("/api/git/worktrees"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      root: input.rootId,
      parent_path: input.parentPath,
      name: input.name,
      branch_mode: input.branchMode,
      branch: input.branch || "",
    }),
  });
}

export async function createSvnBackup(rootId: string, subrepo?: string): Promise<SvnBackupResult> {
  const effectiveSub = resolveSubRepoArg(rootId, subrepo);
  const payload = await protectedJSON<any>(appURL("/api/git/svn-backup"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: rootId, ...(effectiveSub ? { subrepo: effectiveSub } : {}) }),
  });
  return {
    vcs_kind: "svn",
    path: typeof payload?.path === "string" ? payload.path : "",
    name: typeof payload?.name === "string" ? payload.name : "",
    branch: typeof payload?.branch === "string" ? payload.branch : undefined,
    created_at: typeof payload?.created_at === "string" ? payload.created_at : "",
    file_count: Number(payload?.file_count) || 0,
    total_bytes: Number(payload?.total_bytes) || 0,
    files: Array.isArray(payload?.files) ? payload.files as SvnBackupFile[] : [],
    skipped: Array.isArray(payload?.skipped) ? payload.skipped : [],
  };
}

export async function fetchSvnBackups(rootId: string, subrepo?: string): Promise<SvnBackupListItem[]> {
  const effectiveSub = resolveSubRepoArg(rootId, subrepo);
  const params = new URLSearchParams({ root: rootId });
  if (effectiveSub) {
    params.set("subrepo", effectiveSub);
  }
  const payload = await protectedJSON<any>(appURL("/api/git/svn-backups", params));
  return Array.isArray(payload?.items) ? payload.items as SvnBackupListItem[] : [];
}

export async function removeGitWorktree(rootId: string): Promise<any> {
  return protectedJSON<any>(appURL("/api/git/worktrees"), {
    method: "DELETE",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: rootId }),
  });
}

export function buildGitDiffCacheSignature(item?: Partial<GitStatusItem> | null): string {
  if (!item) {
    return "";
  }
  return [
    item.status || "",
    item.old_path || "",
    Number(item.additions) || 0,
    Number(item.deletions) || 0,
  ].join(":");
}

export async function fetchGitDiff(
  rootId: string,
  path: string,
  options?: { cacheSignature?: string; repoPath?: string; subrepo?: string },
): Promise<GitDiffPayload> {
  const cacheSignature = options?.cacheSignature || "";
  const repoPath = String(options?.repoPath || "").trim();
  const effectiveSub = repoPath ? "" : resolveSubRepoArg(rootId, options?.subrepo);
  const diffCachePath = effectiveSub ? joinSubRepoPath(effectiveSub, path) : path;
  if (!repoPath) {
    const cached = await getCachedGitDiff(rootId, diffCachePath, cacheSignature);
    if (cached) {
      return {
        ...(cached as GitDiffPayload),
        ...(effectiveSub ? { subrepo: effectiveSub } : {}),
      };
    }
  }

  const params = new URLSearchParams({ root: rootId, path });
  if (repoPath) {
    params.set("repo_path", repoPath);
  } else if (effectiveSub) {
    params.set("subrepo", effectiveSub);
  }
  const payload = await protectedJSON<any>(appURL("/api/git/diff", params));
  const resolvedPath = typeof payload?.path === "string" ? payload.path : path;
  const displayPath = typeof payload?.display_path === "string" && payload.display_path
    ? payload.display_path
    : (effectiveSub ? joinSubRepoPath(effectiveSub, resolvedPath) : undefined);
  const diff: GitDiffPayload = {
    path: resolvedPath,
    display_path: displayPath,
    old_path: typeof payload?.old_path === "string" ? payload.old_path : undefined,
    status: typeof payload?.status === "string" ? payload.status : "M",
    additions: Number(payload?.additions) || 0,
    deletions: Number(payload?.deletions) || 0,
    content: typeof payload?.content === "string" ? payload.content : "",
    vcs_kind: normalizeVcsKind(payload?.vcs_kind),
    ...(effectiveSub ? { subrepo: effectiveSub } : {}),
    file_meta: Array.isArray(payload?.file_meta) ? payload.file_meta : [],
    source: "worktree" as const,
  };
  if (!repoPath) {
    await setCachedGitDiff(rootId, diffCachePath, diff, cacheSignature);
  }
  return diff;
}

export async function fetchGitCommitDiff(
  rootId: string,
  commit: string,
  item: Pick<GitStatusItem, "path" | "old_path" | "status" | "additions" | "deletions">,
  subrepo?: string,
): Promise<GitDiffPayload> {
  const path = item.path;
  const effectiveSub = resolveSubRepoArg(rootId, subrepo);
  const scopeKey = gitSubRepoScopeKey(rootId, effectiveSub);
  const key = `${scopeKey}:${commit}:${item.old_path || ""}:${path}`;
  const cached = gitCommitDiffCache.get(key);
  if (cached) {
    return cached;
  }
  const persisted = readStorageJSON<GitDiffPayload>(commitDiffStorageKey(scopeKey, commit, item.old_path || "", path));
  if (persisted && typeof persisted.content === "string") {
    gitCommitDiffCache.set(key, persisted);
    return persisted;
  }
  const inflight = gitCommitDiffInflight.get(key);
  if (inflight) {
    return inflight;
  }
  const params = new URLSearchParams({ root: rootId, commit, path });
  if (effectiveSub) {
    params.set("subrepo", effectiveSub);
  }
  const promise = protectedJSON<any>(
    appURL("/api/git/commit/diff", params),
  ).then((payload) => {
    const resolvedPath = typeof payload?.path === "string" ? payload.path : path;
    const displayPath = typeof payload?.display_path === "string" && payload.display_path
      ? payload.display_path
      : (effectiveSub ? joinSubRepoPath(effectiveSub, resolvedPath) : undefined);
    const diff: GitDiffPayload = {
      path: resolvedPath,
      display_path: displayPath,
      old_path: typeof payload?.old_path === "string" ? payload.old_path : item.old_path,
      status: typeof payload?.status === "string" ? payload.status : item.status,
      additions: Number(payload?.additions) || Number(item.additions) || 0,
      deletions: Number(payload?.deletions) || Number(item.deletions) || 0,
      content: typeof payload?.content === "string" ? payload.content : "",
      vcs_kind: normalizeVcsKind(payload?.vcs_kind),
      ...(effectiveSub ? { subrepo: effectiveSub } : {}),
      file_meta: Array.isArray(payload?.file_meta) ? payload.file_meta : [],
      commit,
      source: "commit" as const,
    };
    gitCommitDiffCache.set(key, diff);
    writeStorageJSON(commitDiffStorageKey(scopeKey, commit, item.old_path || "", path), diff);
    return diff;
  }).finally(() => {
    gitCommitDiffInflight.delete(key);
  });
  gitCommitDiffInflight.set(key, promise);
  return promise;
}

export async function fetchGitRelatedFileDiff(
  rootId: string,
  file: { path: string; head?: string; repo_path?: string; repo_kind?: string },
): Promise<GitDiffPayload> {
  const path = file.path;
  const head = file.head || "";
  const params = new URLSearchParams({ root: rootId, path });
  if (head) {
    params.set("head", head);
  }
  if (file.repo_path) {
    params.set("repo_path", file.repo_path);
  }
  if (file.repo_kind) {
    params.set("repo_kind", file.repo_kind);
  }
  const payload = await protectedJSON<any>(appURL("/api/git/related-file/diff", params));
  return {
    path: typeof payload?.path === "string" ? payload.path : path,
    display_path: typeof payload?.display_path === "string" ? payload.display_path : undefined,
    old_path: typeof payload?.old_path === "string" ? payload.old_path : undefined,
    status: typeof payload?.status === "string" ? payload.status : "M",
    additions: Number(payload?.additions) || 0,
    deletions: Number(payload?.deletions) || 0,
    content: typeof payload?.content === "string" ? payload.content : "",
    vcs_kind: normalizeVcsKind(payload?.vcs_kind),
    file_meta: Array.isArray(payload?.file_meta) ? payload.file_meta : [],
    base_head: typeof payload?.base_head === "string" ? payload.base_head : head,
    target_head: typeof payload?.target_head === "string" ? payload.target_head : undefined,
    source: payload?.source === "commit_range" ? "commit_range" : "worktree",
  };
}
