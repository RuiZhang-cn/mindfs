import assert from "node:assert/strict";
import { test } from "node:test";
import { resolveCopyableFilePaths } from "../src/services/filePathCopy.ts";

test("resolves Windows root and nested relative file path", () => {
  assert.deepEqual(
    resolveCopyableFilePaths({
      rootPath: "C:\\xiangmu\\road-transport-boot",
      path: "docs/AI智运-TTS文本下发-前端开发文档.md",
    }),
    {
      absolutePath: "C:\\xiangmu\\road-transport-boot\\docs\\AI智运-TTS文本下发-前端开发文档.md",
      relativePath: "docs/AI智运-TTS文本下发-前端开发文档.md",
    },
  );
});

test("resolves managed root node to absolute path only", () => {
  assert.deepEqual(
    resolveCopyableFilePaths({
      rootPath: "C:\\xiangmu\\road-transport-boot\\",
      path: "road-transport-boot",
      isRoot: true,
    }),
    {
      absolutePath: "C:\\xiangmu\\road-transport-boot",
      relativePath: null,
    },
  );
});

test("resolves Windows drive root plus relative path", () => {
  assert.deepEqual(
    resolveCopyableFilePaths({
      rootPath: "C:\\",
      path: "foo/bar.txt",
    }),
    {
      absolutePath: "C:\\foo\\bar.txt",
      relativePath: "foo/bar.txt",
    },
  );
});

test("resolves Windows UNC root plus relative path", () => {
  assert.deepEqual(
    resolveCopyableFilePaths({
      rootPath: "\\\\nas\\share\\repo",
      path: "a/b.md",
    }),
    {
      absolutePath: "\\\\nas\\share\\repo\\a\\b.md",
      relativePath: "a/b.md",
    },
  );
});

test("resolves POSIX root and relative path", () => {
  assert.deepEqual(
    resolveCopyableFilePaths({
      rootPath: "/Users/dev/mindfs/",
      path: "web/src/App.tsx",
    }),
    {
      absolutePath: "/Users/dev/mindfs/web/src/App.tsx",
      relativePath: "web/src/App.tsx",
    },
  );
});

test("resolves external absolute path outside rootPath", () => {
  assert.deepEqual(
    resolveCopyableFilePaths({
      rootPath: "C:\\xiangmu\\road-transport-boot",
      path: "C:/other/doc.md",
    }),
    {
      absolutePath: "C:\\other\\doc.md",
      relativePath: null,
    },
  );
});

test("resolves slash-prefixed Windows absolute path inside rootPath", () => {
  assert.deepEqual(
    resolveCopyableFilePaths({
      rootPath: "C:\\xiangmu\\repo",
      path: "/C:/xiangmu/repo/src/a.ts",
    }),
    {
      absolutePath: "C:\\xiangmu\\repo\\src\\a.ts",
      relativePath: "src/a.ts",
    },
  );
});

test("falls back to relative path only when rootPath is missing", () => {
  assert.deepEqual(
    resolveCopyableFilePaths({
      rootPath: "",
      path: "docs/a.md",
    }),
    {
      absolutePath: null,
      relativePath: "docs/a.md",
    },
  );
});
