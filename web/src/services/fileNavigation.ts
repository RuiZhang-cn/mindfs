function stripLeadingSlashBeforeWindowsDrive(value: string): string {
  return /^\/([A-Za-z]:(?:\/|$))/.test(value) ? value.slice(1) : value;
}

export function normalizePathForRoot(value: string, rootPath?: string): string {
  const path = stripLeadingSlashBeforeWindowsDrive(
    String(value || "").replace(/\\/g, "/").replace(/\/+$/g, ""),
  );
  const root = stripLeadingSlashBeforeWindowsDrive(
    String(rootPath || "").replace(/\\/g, "/").replace(/\/+$/g, ""),
  );
  if (!root) return path;
  const windowsRoot = /^[A-Za-z]:(?:\/|$)/.test(root) && /^[A-Za-z]:(?:\/|$)/.test(path);
  const normalizedPath = windowsRoot ? path.toLowerCase() : path;
  const normalizedRoot = windowsRoot ? root.toLowerCase() : root;
  if (normalizedPath === normalizedRoot) return "";
  if (normalizedPath.startsWith(`${normalizedRoot}/`)) return path.slice(root.length + 1);
  return path;
}

export async function shouldRedirectToRelayNodes(
  status: number,
  errorCode: string,
  probeNodeStatus: () => Promise<number>,
): Promise<boolean> {
  // Connector outages are recoverable. Keep the page and its reconnect loop.
  if (["node_offline", "connector_unavailable"].includes(errorCode)) return false;
  if (["forbidden", "node_not_found"].includes(errorCode)) {
    return true;
  }
  if (![403, 404].includes(status)) return false;
  // A file or directory error does not establish that the node is unavailable.
  try {
    return [403, 404].includes(await probeNodeStatus());
  } catch {
    return false;
  }
}
