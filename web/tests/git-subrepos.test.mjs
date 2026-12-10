import assert from "node:assert/strict";
import {
  gitSubRepoScopeKey,
  isGitScopeKeyForRoot,
  joinSubRepoPath,
  managedRootHasVcs,
  normalizeSubRepoName,
  normalizeSubRepos,
  resolveEffectiveSubRepo,
  resolveEffectiveVcsKind,
} from "../src/services/gitSubRepos.ts";

assert.equal(normalizeSubRepoName("  hd/ "), "hd");
assert.equal(normalizeSubRepoName("hd\\qd"), "");
assert.equal(normalizeSubRepoName("../evil"), "");
assert.equal(normalizeSubRepoName(".svn"), "");
assert.equal(normalizeSubRepoName("."), "");

const normalized = normalizeSubRepos([
  { name: "hd", path: "hd", vcs_kind: "svn", is_svn_repo: true },
  { name: "hd", path: "hd", vcs_kind: "svn", is_svn_repo: true },
  { name: "qd", path: "qd", is_svn_repo: true },
  { name: "bad", path: "../bad", is_git_repo: true },
  null,
]);
assert.equal(normalized.length, 2);
assert.equal(normalized[0].vcs_kind, "svn");
assert.equal(normalized[1].is_svn_repo, true);
assert.equal(normalized[1].vcs_kind, "svn");

// Wrapper directory (not directly a repo, but has depth-1 sub_repos).
const wrapperMeta = {
  is_git_repo: false,
  is_svn_repo: false,
  sub_repos: [
    { name: "hd", path: "hd", vcs_kind: "svn", is_svn_repo: true },
    { name: "qd", path: "qd", vcs_kind: "git", is_git_repo: true },
  ],
};
assert.equal(managedRootHasVcs(wrapperMeta), true);
assert.equal(resolveEffectiveSubRepo(wrapperMeta), "hd");
assert.equal(resolveEffectiveSubRepo(wrapperMeta, "qd"), "qd");
assert.equal(resolveEffectiveSubRepo(wrapperMeta, "missing"), "hd");
assert.equal(resolveEffectiveVcsKind(wrapperMeta, "hd"), "svn");
assert.equal(resolveEffectiveVcsKind(wrapperMeta, "qd"), "git");

// Standard root repo ignores subrepo override.
const directGitMeta = { is_git_repo: true, is_svn_repo: false, vcs_kind: "git", sub_repos: wrapperMeta.sub_repos };
assert.equal(managedRootHasVcs(directGitMeta), true);
assert.equal(resolveEffectiveSubRepo(directGitMeta, "hd"), "");
assert.equal(resolveEffectiveVcsKind(directGitMeta, "hd"), "git");

// Plain empty root.
assert.equal(managedRootHasVcs({ is_git_repo: false, is_svn_repo: false, sub_repos: [] }), false);

// Scope keys and path joining.
assert.equal(gitSubRepoScopeKey("AI智运", ""), "AI智运");
assert.equal(gitSubRepoScopeKey("AI智运", "hd"), "AI智运@@hd");
assert.equal(isGitScopeKeyForRoot("AI智运", "AI智运"), true);
assert.equal(isGitScopeKeyForRoot("AI智运@@hd", "AI智运"), true);
assert.equal(isGitScopeKeyForRoot("AI智运2@@hd", "AI智运"), false);
assert.equal(joinSubRepoPath("hd", "src/main.go"), "hd/src/main.go");
assert.equal(joinSubRepoPath("hd", "hd/src/main.go"), "hd/src/main.go");
assert.equal(joinSubRepoPath("", "src/main.go"), "src/main.go");
assert.equal(joinSubRepoPath("hd", "."), "hd");
