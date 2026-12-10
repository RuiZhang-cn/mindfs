export type CopyableFilePaths = {
  absolutePath: string | null;
  relativePath: string | null;
};

function stripLeadingSlashBeforeWindowsDrive(value: string): string {
  return /^\/([A-Za-z]:(?:[\\/]|$))/.test(value) ? value.slice(1) : value;
}

function isWindowsDrivePath(value: string): boolean {
  return /^[A-Za-z]:(?:[\\/]|$)/.test(value);
}

function isUncPath(value: string): boolean {
  return /^(?:\\\\|\/\/)[^\\/]+[\\/]+[^\\/]+/.test(value);
}

function isWindowsStyle(value: string): boolean {
  return isWindowsDrivePath(value) || isUncPath(value) || value.includes("\\");
}

function isPosixAbsolutePath(value: string): boolean {
  return value.startsWith("/") && !isWindowsDrivePath(value) && !isUncPath(value);
}

function formatAbsolutePath(raw: string, preferWindows = false): string {
  if (isUncPath(raw)) {
    const body = raw.replace(/^[\\/]+/, "").replace(/\//g, "\\").replace(/\\+/g, "\\");
    const trimmed = body.replace(/\\+$/, "");
    if (!trimmed) {
      return "\\\\";
    }
    const segments = trimmed.split("\\").filter(Boolean);
    if (segments.length <= 2 && /[\\/]$/.test(raw)) {
      return `\\\\${trimmed}\\`;
    }
    return `\\\\${trimmed}`;
  }
  if (isWindowsDrivePath(raw) || (preferWindows && isWindowsStyle(raw))) {
    const win = raw.replace(/\//g, "\\").replace(/\\+/g, "\\");
    const bareDrive = /^([A-Za-z]):\\?$/.exec(win);
    if (bareDrive) {
      return `${bareDrive[1]}:\\`;
    }
    return win.replace(/\\+$/, "");
  }
  const posix = raw.replace(/\/+/g, "/");
  return posix === "/" ? "/" : posix.replace(/\/+$/, "");
}

function normalizeForCompare(formattedAbs: string, caseInsensitive: boolean): string {
  const slash = formattedAbs.replace(/\\/g, "/");
  const trimmed = slash === "/" ? "/" : slash.replace(/\/+$/, "");
  return caseInsensitive ? trimmed.toLowerCase() : trimmed;
}

export function resolveCopyableFilePaths(input: {
  rootPath?: string | null;
  path?: string | null;
  isRoot?: boolean;
}): CopyableFilePaths {
  const rawRoot = stripLeadingSlashBeforeWindowsDrive(String(input.rootPath || "").trim());
  const winRoot = rawRoot ? isWindowsStyle(rawRoot) : false;
  const formattedRoot = rawRoot ? formatAbsolutePath(rawRoot, winRoot) : null;

  if (input.isRoot) {
    return {
      absolutePath: formattedRoot,
      relativePath: null,
    };
  }

  const rawPath = stripLeadingSlashBeforeWindowsDrive(String(input.path || "").trim());
  if (!rawPath || rawPath === ".") {
    return {
      absolutePath: formattedRoot,
      relativePath: null,
    };
  }

  if (isWindowsDrivePath(rawPath) || isUncPath(rawPath) || isPosixAbsolutePath(rawPath)) {
    const abs = formatAbsolutePath(rawPath, winRoot);
    if (formattedRoot) {
      const bothWindows = (isWindowsDrivePath(formattedRoot) || isUncPath(formattedRoot))
        && (isWindowsDrivePath(abs) || isUncPath(abs));
      const cmpRoot = normalizeForCompare(formattedRoot, bothWindows);
      const cmpAbs = normalizeForCompare(abs, bothWindows);
      if (cmpAbs === cmpRoot) {
        return {
          absolutePath: abs,
          relativePath: null,
        };
      }
      const prefix = cmpRoot === "/" ? "/" : `${cmpRoot}/`;
      if (cmpAbs.startsWith(prefix)) {
        const absSlash = abs.replace(/\\/g, "/");
        const rel = absSlash.slice(prefix.length).replace(/^\/+|\/+$/g, "");
        return {
          absolutePath: abs,
          relativePath: rel || null,
        };
      }
    }
    return {
      absolutePath: abs,
      relativePath: null,
    };
  }

  const cleanRel = rawPath
    .replace(/\\/g, "/")
    .replace(/\/+/g, "/")
    .replace(/^(?:\.\/)+/, "")
    .replace(/^\/+|\/+$/g, "");

  if (!cleanRel || cleanRel === ".") {
    return {
      absolutePath: formattedRoot,
      relativePath: null,
    };
  }

  if (!formattedRoot) {
    return {
      absolutePath: null,
      relativePath: cleanRel,
    };
  }

  let abs: string;
  if (winRoot) {
    const winRel = cleanRel.replace(/\//g, "\\");
    abs = formattedRoot.endsWith("\\") ? `${formattedRoot}${winRel}` : `${formattedRoot}\\${winRel}`;
  } else {
    abs = formattedRoot === "/" ? `/${cleanRel}` : `${formattedRoot}/${cleanRel}`;
  }

  return {
    absolutePath: abs,
    relativePath: cleanRel,
  };
}
