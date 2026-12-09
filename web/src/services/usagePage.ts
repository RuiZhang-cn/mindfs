/** `/usage` (and `/n/<node>/usage` behind the relay prefix) renders the local
 * LLM usage dashboard instead of the chat app. */
export function isUsagePage(href = window.location.href): boolean {
  try {
    return /^\/(?:n\/[^/]+\/)?usage\/?$/.test(new URL(href).pathname);
  } catch {
    return false;
  }
}

export function usagePageURL(href = window.location.href): string {
  const url = new URL(href);
  const prefix = /^\/n\/[^/]+/.exec(url.pathname)?.[0] || "";
  return `${url.origin}${prefix}/usage`;
}

export function sessionPageURL(rootId: string, sessionKey: string, href = window.location.href): string {
  const url = new URL(href);
  const prefix = /^\/n\/[^/]+/.exec(url.pathname)?.[0] || "";
  const params = new URLSearchParams();
  if (rootId) params.set("root", rootId);
  if (sessionKey) params.set("session", sessionKey);
  const qs = params.toString();
  return `${url.origin}${prefix}/${qs ? `?${qs}` : ""}`;
}
