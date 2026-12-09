import assert from "node:assert/strict";
import { access, mkdtemp, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import { chromium } from "playwright-core";
import { createServer } from "vite";

let server, browser, fixtureDir;
before(async () => {
  const candidates = process.platform === "win32"
    ? ["C:/Program Files (x86)/Microsoft/Edge/Application/msedge.exe", "C:/Program Files/Google/Chrome/Application/chrome.exe"]
    : process.platform === "darwin"
      ? ["/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge"]
      : ["/opt/google/chrome/chrome", "/usr/bin/chromium", "/usr/bin/google-chrome"];
  let executablePath;
  for (const candidate of candidates) {
    try { await access(candidate); executablePath = candidate; break; } catch {}
  }
  assert.ok(executablePath, "Requires an installed Chromium browser");
  server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { host: "127.0.0.1", port: 0 },
  });
  await server.listen();
  browser = await chromium.launch({ executablePath, headless: true });
  fixtureDir = await mkdtemp(path.join(os.tmpdir(), "mindfs-attachment-test-"));
});
after(async () => {
  await browser?.close();
  await server?.close();
  if (fixtureDir) await rm(fixtureDir, { recursive: true, force: true });
});

async function openComposer() {
  const page = await browser.newPage({ locale: "en-US", viewport: { width: 1280, height: 800 } });
  page.setDefaultTimeout(5000);
  await page.addInitScript(() => localStorage.setItem("mindfs-locale", "en-US"));
  await page.route("**/api/**", route => route.fulfill({ json: { agents: [], shells: [] } }));
  await page.goto(`${server.resolvedUrls.local[0]}tests/file-attachments.html`);
  await page.locator('[data-onboarding="attachment-action"]:not([disabled])').waitFor();
  return page;
}

test("file paste beats Lexical text handling, including files-only browser payloads", async () => {
  const page = await openComposer();
  try {
    const editor = page.locator(".token-editor-input");
    await editor.fill("Keep this draft");
    await editor.evaluate(element => {
      const mixed = new DataTransfer();
      mixed.items.add(new File(["%PDF-1.7"], "report.pdf", { type: "application/pdf" }));
      mixed.setData("text/plain", "file metadata, not draft text");
      element.dispatchEvent(new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData: mixed }));
      const fallback = new DataTransfer();
      fallback.items.add(new File([], "空文件.unknown"));
      Object.defineProperty(fallback, "items", { value: [] });
      element.dispatchEvent(new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData: fallback }));
    });
    await page.getByRole("button", { name: "Remove attachment report.pdf", exact: true }).waitFor();
    await page.getByRole("button", { name: "Remove attachment 空文件.unknown", exact: true }).waitFor();
    assert.equal(await editor.innerText(), "Keep this draft");
    await editor.evaluate(element => {
      const text = new DataTransfer();
      text.setData("text/plain", " normal text");
      element.dispatchEvent(new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData: text }));
    });
    await page.waitForFunction(() => document.querySelector(".token-editor-input").innerText === "Keep this draft normal text");
  } finally { await page.close(); }
});

test("native file drag adds mixed attachments and rejects files without a selected project", async () => {
  const page = await openComposer();
  const cdp = await page.context().newCDPSession(page);
  try {
    const names = ["archive.zip", "no-extension", "空文件.unknown"];
    const files = names.map(name => path.join(fixtureDir, name));
    await Promise.all(files.map((file, i) => writeFile(file, i === 2 ? "" : "file bytes")));
    const box = await page.locator(".token-editor-input").boundingBox();
    const position = { x: box.x + 20, y: box.y + 20 };
    const data = { items: [], files, dragOperationsMask: 1 };
    await cdp.send("Input.dispatchDragEvent", { type: "dragEnter", ...position, data });
    await cdp.send("Input.dispatchDragEvent", { type: "dragOver", ...position, data });
    await page.locator('[data-file-drop-active="true"]').waitFor();
    await cdp.send("Input.dispatchDragEvent", { type: "drop", ...position, data });
    for (const name of names) {
      await page.getByRole("button", { name: `Remove attachment ${name}`, exact: true }).waitFor();
    }
    assert.equal(await page.locator('[data-file-drop-active="true"]').count(), 0);
    await page.getByRole("button", { name: "Clear project", exact: true }).click();
    await page.locator('[data-onboarding="attachment-action"][disabled]').waitFor();
    const blocked = path.join(fixtureDir, "blocked.bin");
    await writeFile(blocked, "must not attach");
    const blockedData = { items: [], files: [blocked], dragOperationsMask: 1 };
    await cdp.send("Input.dispatchDragEvent", { type: "dragEnter", ...position, data: blockedData });
    await cdp.send("Input.dispatchDragEvent", { type: "dragOver", ...position, data: blockedData });
    await cdp.send("Input.dispatchDragEvent", { type: "drop", ...position, data: blockedData });
    assert.equal(await page.getByRole("button", { name: "Remove attachment blocked.bin", exact: true }).count(), 0);
    assert.equal(await page.locator('[data-file-drop-active="true"]').count(), 0);
    assert.equal(page.url().includes("file-attachments.html"), true, "Dropping a file must not navigate away");
  } finally { await cdp.detach(); await page.close(); }
});

function buildMFCFBuffer(items) {
  const encoder = new TextEncoder();
  const chunks = [];
  const header = new Uint8Array(9);
  header.set([0x4d, 0x46, 0x43, 0x46, 1], 0);
  new DataView(header.buffer).setUint32(5, items.length, false);
  chunks.push(header);
  for (const item of items) {
    const nameBytes = encoder.encode(item.name);
    const meta = new Uint8Array(4 + nameBytes.length + 16);
    const view = new DataView(meta.buffer);
    view.setUint32(0, nameBytes.length, false);
    meta.set(nameBytes, 4);
    view.setBigInt64(4 + nameBytes.length, BigInt(item.modTime || 0), false);
    view.setBigUint64(4 + nameBytes.length + 8, BigInt(item.data.byteLength), false);
    chunks.push(meta, item.data);
  }
  const total = chunks.reduce((sum, c) => sum + c.byteLength, 0);
  const out = new Uint8Array(total);
  let offset = 0;
  for (const c of chunks) {
    out.set(c, offset);
    offset += c.byteLength;
  }
  return Buffer.from(out);
}

test("RDP virtual file paste works via empty paste event and Zen keydown fallback", async () => {
  const pngBytes = Uint8Array.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d]);
  const mfcfBody = buildMFCFBuffer([
    { name: "wechat_rdp.dat", modTime: 1700000000123, data: pngBytes },
    { name: "报价单.pdf", modTime: 0, data: new TextEncoder().encode("%PDF-1.7") },
  ]);

  let clipboardRequests = 0;
  const page1 = await openComposer();
  try {
    await page1.route("**/api/clipboard/files", (route) => {
      clipboardRequests += 1;
      return route.fulfill({
        status: 200,
        headers: { "Content-Type": "application/x-mindfs-clipboard-files" },
        body: mfcfBody,
      });
    });

    const editor = page1.locator(".token-editor-input");
    await editor.fill("Keep draft");

    // Normal text paste after Ctrl+V must NOT query host clipboard backend.
    await editor.evaluate((element) => {
      element.dispatchEvent(new KeyboardEvent("keydown", { key: "v", code: "KeyV", ctrlKey: true, bubbles: true, cancelable: true }));
      const text = new DataTransfer();
      text.setData("text/plain", " normal");
      element.dispatchEvent(new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData: text }));
    });
    await page1.waitForFunction(() => document.querySelector(".token-editor-input")?.innerText === "Keep draft normal");
    await page1.waitForTimeout(80);
    assert.equal(clipboardRequests, 0);

    // Chrome/Edge path: empty DataTransfer paste event falls back to /api/clipboard/files.
    await editor.evaluate((element) => {
      element.dispatchEvent(new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData: new DataTransfer() }));
    });
    await page1.getByRole("button", { name: "Remove attachment wechat_rdp.png", exact: true }).waitFor();
    await page1.getByRole("button", { name: "Remove attachment 报价单.pdf", exact: true }).waitFor();
    assert.equal(clipboardRequests, 1);
    assert.equal(await editor.innerText(), "Keep draft normal");
  } finally {
    await page1.close();
  }

  // Zen/Firefox path: Ctrl+V keydown without subsequent paste event triggers fallback after 40ms.
  const page2 = await openComposer();
  try {
    let zenRequests = 0;
    await page2.route("**/api/clipboard/files", (route) => {
      zenRequests += 1;
      return route.fulfill({
        status: 200,
        headers: { "Content-Type": "application/x-mindfs-clipboard-files" },
        body: mfcfBody,
      });
    });
    const editor = page2.locator(".token-editor-input");
    await editor.fill("Zen draft");
    await editor.evaluate((element) => {
      element.dispatchEvent(new KeyboardEvent("keydown", { key: "v", code: "KeyV", ctrlKey: true, bubbles: true, cancelable: true }));
    });
    await page2.getByRole("button", { name: "Remove attachment wechat_rdp.png", exact: true }).waitFor();
    await page2.getByRole("button", { name: "Remove attachment 报价单.pdf", exact: true }).waitFor();
    assert.equal(zenRequests, 1);
    assert.equal(await editor.innerText(), "Zen draft");
  } finally {
    await page2.close();
  }
});
