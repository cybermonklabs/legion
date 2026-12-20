import { LIVE_SOCKET_WEB_BUILD_PARAM } from "../../../packages/contracts/src/dispatch-api";

/** The build a script's signed-in live socket names: no dashboard's, so Dispatch never retires it. */
export const SCRIPT_WEB_BUILD = "dev";

/**
 * Dispatch's live socket (`/ws/live`) at the origin of `dispatch`, `wss:` for an `https:` origin
 * and `ws:` otherwise, naming the page build `webBuild` in `LIVE_SOCKET_WEB_BUILD_PARAM`: Dispatch
 * refuses a signed-in person's socket that names none (`WEB_BUILD_REQUIRED`), and an agent's
 * bearer needs none.
 */
export function liveSocketURL(dispatch: URL | string, webBuild: string | undefined): URL {
  const url = new URL("/ws/live", dispatch);
  url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
  if (webBuild !== undefined) url.searchParams.set(LIVE_SOCKET_WEB_BUILD_PARAM, webBuild);
  return url;
}
