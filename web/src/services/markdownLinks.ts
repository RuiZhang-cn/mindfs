import { defaultSchema } from "rehype-sanitize";

export function safeDecodeURIComponent(value: string): string {
  try {
    return decodeURIComponent(value);
  } catch {
    return value;
  }
}

export function stripWindowsLeadingSlash(value: string): string {
  return /^\/([A-Za-z]:(?:\/|$))/.test(value) ? value.slice(1) : value;
}

function normalizePosixPath(input: string): string {
  const absolute = input.startsWith("/");
  const parts = input.split("/").filter((part) => part && part !== ".");
  const normalized: string[] = [];
  for (const part of parts) {
    if (part === "..") {
      normalized.pop();
      continue;
    }
    normalized.push(part);
  }
  return absolute ? `/${normalized.join("/")}` : normalized.join("/");
}

function dirnamePosix(input: string): string {
  const normalized = normalizePosixPath(input.replace(/\\/g, "/"));
  if (!normalized || !normalized.includes("/")) return ".";
  const parts = normalized.split("/");
  parts.pop();
  return parts.join("/") || ".";
}

export function normalizeLocalFileHref(href: string): string {
  const trimmed = href.trim();
  if (!trimmed) return href;
  if (/^file:\/\//i.test(trimmed)) {
    return `file://${trimmed.slice("file://".length)}`;
  }
  if (/^[A-Za-z]:[\\/]/.test(trimmed)) {
    return `file:///${trimmed.replace(/\\/g, "/")}`;
  }
  return href;
}

const SAFE_URL_PROTOCOL = /^(https?|ircs?|mailto|xmpp|file)$/i;

export function markdownUrlTransform(value: string): string {
  const colon = value.indexOf(":");
  const questionMark = value.indexOf("?");
  const numberSign = value.indexOf("#");
  const slash = value.indexOf("/");

  if (
    colon === -1 ||
    (slash !== -1 && colon > slash) ||
    (questionMark !== -1 && colon > questionMark) ||
    (numberSign !== -1 && colon > numberSign) ||
    SAFE_URL_PROTOCOL.test(value.slice(0, colon))
  ) {
    return value;
  }

  return "";
}

function splitFragment(input: string): { pathPart: string; fragment: string; hasHash: boolean } {
  const hashIndex = input.indexOf("#");
  if (hashIndex === -1) {
    return { pathPart: input, fragment: "", hasHash: false };
  }
  return {
    pathPart: input.slice(0, hashIndex),
    fragment: input.slice(hashIndex + 1),
    hasHash: true,
  };
}

export function resolveMarkdownHref(currentPath: string, href: string): string {
  const trimmed = href.trim();
  if (!trimmed) return "";
  const { pathPart, fragment, hasHash } = splitFragment(trimmed);
  let resolved = "";
  if (/^file:\/\//i.test(pathPart)) {
    let rest = pathPart.slice("file://".length);
    if (/^localhost\//i.test(rest)) {
      rest = rest.slice("localhost".length);
    }
    resolved = stripWindowsLeadingSlash(safeDecodeURIComponent(rest).replace(/\\/g, "/"));
  } else if (/^[A-Za-z]:[\\/]/.test(pathPart)) {
    resolved = safeDecodeURIComponent(pathPart.replace(/\\/g, "/"));
  } else if (pathPart.startsWith("/")) {
    resolved = stripWindowsLeadingSlash(safeDecodeURIComponent(pathPart));
  } else {
    const baseDir = currentPath ? dirnamePosix(currentPath) : ".";
    resolved = safeDecodeURIComponent(normalizePosixPath(`${baseDir}/${pathPart}`));
  }
  if (!resolved) return "";
  return hasHash ? `${resolved}#${fragment}` : resolved;
}

export function parseFileLocation(path: string): {
  path: string;
  targetLine?: number;
  targetColumn?: number;
} {
  const raw = String(path || "");
  const hashIndex = raw.indexOf("#");
  const base = hashIndex === -1 ? raw : raw.slice(0, hashIndex);
  const fragment = hashIndex === -1 ? "" : raw.slice(hashIndex + 1);
  if (fragment) {
    const match = /^L(\d+)(?:C(\d+))?(?:-L?(\d+)(?:C(\d+))?)?$/i.exec(fragment.trim());
    if (match) {
      const targetLine = Number.parseInt(match[1], 10);
      const targetColumn = match[2] ? Number.parseInt(match[2], 10) : undefined;
      return {
        path: base,
        targetLine:
          Number.isFinite(targetLine) && targetLine > 0 ? targetLine : undefined,
        targetColumn:
          targetColumn && Number.isFinite(targetColumn) && targetColumn > 0
            ? targetColumn
            : undefined,
      };
    }
  }

  const colonMatch = /^(.*?):(\d+)(?::(\d+)|-\d+)?$/.exec(base.trim());
  if (!colonMatch || /^[A-Za-z]$/.test(colonMatch[1])) {
    return { path: base };
  }
  const targetLine = Number.parseInt(colonMatch[2], 10);
  const targetColumn = colonMatch[3]
    ? Number.parseInt(colonMatch[3], 10)
    : undefined;
  return {
    path: colonMatch[1],
    targetLine:
      Number.isFinite(targetLine) && targetLine > 0 ? targetLine : undefined,
    targetColumn:
      targetColumn && Number.isFinite(targetColumn) && targetColumn > 0
        ? targetColumn
        : undefined,
  };
}

function normalizeHastLocalFileUrls(node: unknown): void {
  if (!node || typeof node !== "object") return;
  const element = node as {
    type?: unknown;
    tagName?: unknown;
    properties?: Record<string, unknown>;
    children?: unknown[];
  };
  if (element.type === "element" && element.properties && typeof element.properties === "object") {
    if (element.tagName === "a" && typeof element.properties.href === "string") {
      element.properties.href = normalizeLocalFileHref(element.properties.href);
    }
    if (element.tagName === "img" && typeof element.properties.src === "string") {
      element.properties.src = normalizeLocalFileHref(element.properties.src);
    }
  }
  if (Array.isArray(element.children)) {
    for (const child of element.children) {
      normalizeHastLocalFileUrls(child);
    }
  }
}

export function rehypeNormalizeLocalFileHrefs() {
  return (tree: unknown) => {
    normalizeHastLocalFileUrls(tree);
  };
}

export const markdownSanitizeSchema = {
  ...defaultSchema,
  protocols: {
    ...defaultSchema.protocols,
    href: [...(defaultSchema.protocols?.href || []), "file"],
    src: [...(defaultSchema.protocols?.src || []), "file"],
  },
  attributes: {
    ...defaultSchema.attributes,
    p: [...(defaultSchema.attributes?.p || []), "align"],
    img: [...(defaultSchema.attributes?.img || []), "alt", "title", "width"],
  },
};
