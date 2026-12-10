import assert from "node:assert/strict";
import { access } from "node:fs/promises";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import { chromium } from "playwright-core";
import { createServer } from "vite";

let server, browser;

before(async () => {
  const candidates = process.platform === "darwin"
    ? ["/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge"]
    : process.platform === "win32"
      ? [
          "C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe",
          "C:\\Program Files\\Microsoft\\Edge\\Application\\msedge.exe",
          "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe",
          "C:\\Program Files (x86)\\Google\\Chrome\\Application\\chrome.exe",
        ]
      : ["/opt/google/chrome/chrome", "/usr/bin/chromium", "/usr/bin/google-chrome"];
  let executablePath;
  for (const path of candidates) {
    try {
      await access(path);
      executablePath = path;
      break;
    } catch {}
  }
  assert.ok(executablePath, "Requires an installed Chromium browser");
  server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { host: "127.0.0.1", port: 0 },
  });
  await server.listen();
  browser = await chromium.launch({ executablePath, headless: true });
});

after(async () => {
  await browser?.close();
  await server?.close();
});

test("copies absolute and relative paths across FileTree, DefaultListView, and FileViewer", async () => {
  const page = await browser.newPage({ viewport: { width: 1280, height: 800 }, locale: "zh-CN" });
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));

  await page.addInitScript(() => {
    window.__copiedTexts = [];
    const origExecCommand = document.execCommand.bind(document);
    document.execCommand = (cmd, ...rest) => {
      if (String(cmd).toLowerCase() === "copy") {
        const active = document.activeElement;
        if (active && typeof active.value === "string") {
          window.__copiedTexts.push(active.value);
          return true;
        }
      }
      return origExecCommand(cmd, ...rest);
    };
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: {
        writeText: async (text) => {
          window.__copiedTexts.push(text);
        },
      },
    });
  });

  await page.route("**/api/**", (route) => {
    const path = new URL(route.request().url()).pathname;
    const json = path.endsWith("idle-session-resource-release")
      ? { hours: 72 }
      : path.endsWith("new-project-meta-location")
        ? { location: "project" }
        : path.includes("web-push")
          ? { enabled: false, supported: false }
          : [];
    return route.fulfill({ json });
  });

  const copied = () => page.evaluate(() => window.__copiedTexts);

  try {
    await page.goto(`${server.resolvedUrls.local[0]}tests/file-path-copy.html`);
    const treePanel = page.getByTestId("tree-panel");
    const listPanel = page.getByTestId("list-panel");
    const viewerPanel = page.getByTestId("viewer-panel");
    const contextMenu = page.getByTestId("file-path-context-menu");

    // 1. FileTree root node right-click -> copies absolute path only
    await treePanel.getByRole("button", { name: "road-transport-boot" }).click({ button: "right" });
    await contextMenu.waitFor();
    assert.equal(await contextMenu.getByRole("menuitem", { name: "复制绝对路径" }).count(), 1);
    assert.equal(await contextMenu.getByRole("menuitem", { name: "复制相对路径" }).count(), 0);
    await contextMenu.getByRole("menuitem", { name: "复制绝对路径" }).click();
    assert.deepEqual(await copied(), ["C:\\xiangmu\\road-transport-boot"]);
    assert.equal(await page.getByTestId("tree-select-count").textContent(), "0");

    // 2. FileTree nested file right-click -> copies absolute & relative paths without selecting file
    await treePanel.getByRole("button", { name: "AI智运-TTS文本下发-前端开发文档.md" }).click({ button: "right" });
    await contextMenu.waitFor();
    await contextMenu.getByRole("menuitem", { name: "复制绝对路径" }).click();
    await page.getByRole("status").filter({ hasText: "已复制绝对路径" }).waitFor();
    assert.deepEqual(await copied(), [
      "C:\\xiangmu\\road-transport-boot",
      "C:\\xiangmu\\road-transport-boot\\docs\\AI智运-TTS文本下发-前端开发文档.md",
    ]);

    await treePanel.getByRole("button", { name: "AI智运-TTS文本下发-前端开发文档.md" }).click({ button: "right" });
    await contextMenu.waitFor();
    await contextMenu.getByRole("menuitem", { name: "复制相对路径" }).click();
    assert.deepEqual(await copied(), [
      "C:\\xiangmu\\road-transport-boot",
      "C:\\xiangmu\\road-transport-boot\\docs\\AI智运-TTS文本下发-前端开发文档.md",
      "docs/AI智运-TTS文本下发-前端开发文档.md",
    ]);
    assert.equal(await page.getByTestId("tree-select-count").textContent(), "0");

    // 3. DefaultListView header menu (subdirectory) & row ⋮ button
    await listPanel.getByRole("button", { name: "打开目录菜单", exact: true }).click();
    await listPanel.getByRole("menuitem", { name: "复制绝对路径" }).click();
    await listPanel.getByRole("button", { name: "打开目录菜单", exact: true }).click();
    await listPanel.getByRole("menuitem", { name: "复制相对路径" }).click();
    await listPanel.getByRole("button", { name: "文件操作", exact: true }).click();
    await contextMenu.waitFor();
    await contextMenu.getByRole("menuitem", { name: "复制绝对路径" }).click();
    assert.equal(await page.getByTestId("list-click-count").textContent(), "0");
    assert.deepEqual((await copied()).slice(-3), [
      "C:\\xiangmu\\road-transport-boot\\docs",
      "docs",
      "C:\\xiangmu\\road-transport-boot\\docs\\AI智运-TTS文本下发-前端开发文档.md",
    ]);

    // DefaultListView root-view header menu -> copies root absolute path
    await page.getByTestId("toggle-list-root").click();
    await listPanel.getByRole("button", { name: "打开目录菜单", exact: true }).click();
    assert.equal(await listPanel.getByRole("menuitem", { name: "复制绝对路径" }).count(), 1);
    assert.equal(await listPanel.getByRole("menuitem", { name: "复制相对路径" }).count(), 0);
    await listPanel.getByRole("menuitem", { name: "复制绝对路径" }).click();
    assert.equal((await copied()).at(-1), "C:\\xiangmu\\road-transport-boot");

    // 4. FileViewer header ⋮ menu -> copies absolute & relative paths
    await viewerPanel.getByRole("button", { name: "文件操作", exact: true }).click();
    await viewerPanel.getByRole("menuitem", { name: "复制绝对路径" }).click();
    await viewerPanel.getByRole("button", { name: "文件操作", exact: true }).click();
    await viewerPanel.getByRole("menuitem", { name: "复制相对路径" }).click();
    assert.deepEqual((await copied()).slice(-2), [
      "C:\\xiangmu\\road-transport-boot\\docs\\AI智运-TTS文本下发-前端开发文档.md",
      "docs/AI智运-TTS文本下发-前端开发文档.md",
    ]);

    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
});
