import { protectedJSON } from "./api";
import { appURL } from "./base";

export type OpenFileInIDEAParams = {
  root?: string;
  path: string;
  line?: number;
  column?: number;
};

export type OpenFileInIDEAResult = {
  ok: boolean;
  path?: string;
  line?: number;
  column?: number;
};

export async function openFileInIDEA(params: OpenFileInIDEAParams): Promise<OpenFileInIDEAResult> {
  return protectedJSON<OpenFileInIDEAResult>(appURL("/api/file/open-in-idea"), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      root: params.root || "",
      path: params.path,
      line: params.line && params.line > 0 ? Math.trunc(params.line) : undefined,
      column: params.column && params.column > 0 ? Math.trunc(params.column) : undefined,
    }),
  });
}
