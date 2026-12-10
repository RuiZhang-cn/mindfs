export type VcsKind = "git" | "svn";

export type SubRepoInfo = {
  name: string;
  path: string;
  vcs_kind?: VcsKind;
  is_git_repo?: boolean;
  is_svn_repo?: boolean;
  is_git_worktree?: boolean;
};

export type ManagedRootVcsLike = {
  is_git_repo?: boolean;
  is_svn_repo?: boolean;
  vcs_kind?: VcsKind;
  sub_repos?: SubRepoInfo[];
};

const SUB_REPO_SCOPE_SEP = "@@";

export function normalizeVcsKind(value: unknown): VcsKind | undefined {
  return value === "git" || value === "svn" ? value : undefined;
}

export function normalizeSubRepoName(value?: string | null): string {
  const cleaned = String(value || "")
    .trim()
    .replace(/\\/g, "/")
    .replace(/^\/+|\/+$/g, "");
  if (!cleaned || cleaned === "." || cleaned === ".." || cleaned.startsWith(".") || cleaned.includes("/")) {
    return "";
  }
  return cleaned;
}

export function normalizeSubRepos(value: unknown): SubRepoInfo[] {
  if (!Array.isArray(value)) {
    return [];
  }
  const seen = new Set<string>();
  const out: SubRepoInfo[] = [];
  for (const raw of value) {
    if (!raw || typeof raw !== "object") {
      continue;
    }
    const candidate = raw as Record<string, unknown>;
    const path = normalizeSubRepoName(
      typeof candidate.path === "string"
        ? candidate.path
        : typeof candidate.name === "string"
          ? candidate.name
          : "",
    );
    if (!path || seen.has(path)) {
      continue;
    }
    seen.add(path);
    const isGitRepo = candidate.is_git_repo === true || candidate.vcs_kind === "git";
    const isSvnRepo = !isGitRepo && (candidate.is_svn_repo === true || candidate.vcs_kind === "svn");
    const vcsKind: VcsKind | undefined = normalizeVcsKind(candidate.vcs_kind) || (isGitRepo ? "git" : isSvnRepo ? "svn" : undefined);
    out.push({
      name: typeof candidate.name === "string" && candidate.name.trim() ? candidate.name.trim() : path,
      path,
      vcs_kind: vcsKind,
      is_git_repo: isGitRepo,
      is_svn_repo: isSvnRepo,
      is_git_worktree: candidate.is_git_worktree === true,
    });
  }
  return out;
}

export function managedRootHasVcs(meta?: ManagedRootVcsLike | null): boolean {
  if (!meta) {
    return false;
  }
  if (meta.is_git_repo === true || meta.is_svn_repo === true) {
    return true;
  }
  return normalizeSubRepos(meta.sub_repos).length > 0;
}

export function resolveEffectiveSubRepo(
  meta?: ManagedRootVcsLike | null,
  preferred?: string | null,
): string {
  if (!meta || meta.is_git_repo === true || meta.is_svn_repo === true) {
    return "";
  }
  const subRepos = normalizeSubRepos(meta.sub_repos);
  if (subRepos.length === 0) {
    return "";
  }
  const normalizedPreferred = normalizeSubRepoName(preferred);
  if (normalizedPreferred && subRepos.some((item) => item.path === normalizedPreferred)) {
    return normalizedPreferred;
  }
  return subRepos[0].path;
}

export function resolveEffectiveVcsKind(
  meta?: ManagedRootVcsLike | null,
  activeSubRepo?: string | null,
): VcsKind | undefined {
  if (!meta) {
    return undefined;
  }
  if (meta.is_git_repo === true || meta.is_svn_repo === true) {
    return normalizeVcsKind(meta.vcs_kind) || (meta.is_git_repo === true ? "git" : "svn");
  }
  const subRepos = normalizeSubRepos(meta.sub_repos);
  if (subRepos.length === 0) {
    return normalizeVcsKind(meta.vcs_kind);
  }
  const effectiveSub = resolveEffectiveSubRepo(meta, activeSubRepo);
  const matched = subRepos.find((item) => item.path === effectiveSub) || subRepos[0];
  return matched?.vcs_kind;
}

export function gitSubRepoScopeKey(rootId: string, subrepo?: string | null): string {
  const root = String(rootId || "").trim();
  const sub = normalizeSubRepoName(subrepo);
  if (!root || !sub) {
    return root;
  }
  return `${root}${SUB_REPO_SCOPE_SEP}${sub}`;
}

export function isGitScopeKeyForRoot(key: string, rootId: string): boolean {
  const root = String(rootId || "").trim();
  if (!root) {
    return false;
  }
  return key === root || key.startsWith(`${root}${SUB_REPO_SCOPE_SEP}`);
}

export function joinSubRepoPath(subrepo: string | undefined | null, relPath: string): string {
  const sub = normalizeSubRepoName(subrepo);
  const cleanRel = String(relPath || "").trim().replace(/\\/g, "/").replace(/^\/+/, "");
  if (!sub) {
    return cleanRel;
  }
  if (!cleanRel || cleanRel === ".") {
    return sub;
  }
  if (cleanRel === sub || cleanRel.startsWith(`${sub}/`)) {
    return cleanRel;
  }
  return `${sub}/${cleanRel}`;
}
