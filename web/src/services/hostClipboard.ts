import { appURL, isRelayNodePage } from "./base";
import { e2eeService } from "./e2ee";
import { decodeHostClipboardFiles, normalizePastedFiles } from "./pasteFiles";
import { isBrowserRuntime, isNativeShellRuntime } from "./runtime";

export { decodeHostClipboardFiles };

const CLIPBOARD_FILES_CONTENT_TYPE = "application/x-mindfs-clipboard-files";
const LOOPBACK_HOSTS = new Set(["localhost", "127.0.0.1", "::1", "[::1]"]);

let inFlightHostClipboardRead: Promise<File[]> | null = null;

export function canReadHostClipboardFiles(): boolean {
  if (!isBrowserRuntime() || isNativeShellRuntime() || isRelayNodePage()) {
    return false;
  }
  return LOOPBACK_HOSTS.has(window.location.hostname.toLowerCase());
}

async function requestHostClipboardFiles(retried = false): Promise<File[]> {
  const requestURL = appURL("/api/clipboard/files");
  const headers = e2eeService.isRequired()
    ? await e2eeService.fileProofHeaders("POST", requestURL)
    : undefined;
  const response = await fetch(requestURL, { method: "POST", headers });

  if (response.status === 401 && e2eeService.isRequired() && !retried) {
    const payload = (await response.json().catch(() => ({}))) as { error?: string };
    if (e2eeService.handleServerError(String(payload.error || ""))) {
      return requestHostClipboardFiles(true);
    }
    throw new Error(payload.error || `Clipboard read failed: ${response.status}`);
  }
  if (response.status === 204 || response.status === 403 || response.status === 404) {
    return [];
  }
  if (!response.ok) {
    let message = `Clipboard read failed: ${response.status}`;
    try {
      const payload = (await response.json()) as { message?: string; error?: string };
      if (payload?.message || payload?.error) {
        message = String(payload.message || payload.error);
      }
    } catch {
    }
    throw new Error(message);
  }

  const contentType = String(response.headers.get("Content-Type") || "").toLowerCase();
  if (!contentType.includes(CLIPBOARD_FILES_CONTENT_TYPE)) {
    return [];
  }
  const buffer = await response.arrayBuffer();
  const files = decodeHostClipboardFiles(buffer);
  if (files.length === 0) {
    return [];
  }
  return normalizePastedFiles(files);
}

export async function fetchHostClipboardFiles(): Promise<File[]> {
  if (!canReadHostClipboardFiles() || inFlightHostClipboardRead) {
    return [];
  }
  const task = requestHostClipboardFiles();
  inFlightHostClipboardRead = task;
  try {
    return await task;
  } finally {
    if (inFlightHostClipboardRead === task) {
      inFlightHostClipboardRead = null;
    }
  }
}

export async function pasteHostClipboardFiles(
  onFiles: (files: File[]) => void,
  onError?: (error: unknown) => void,
): Promise<void> {
  try {
    const files = await fetchHostClipboardFiles();
    if (files.length > 0) {
      onFiles(files);
    }
  } catch (error) {
    onError?.(error);
  }
}
