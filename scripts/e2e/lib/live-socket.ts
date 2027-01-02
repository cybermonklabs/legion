import type { LIVE_SOCKET_WEB_BUILD_PARAM } from "../../../packages/contracts/src/dispatch-api";

const webBuildParam: typeof LIVE_SOCKET_WEB_BUILD_PARAM = "web_build";

export const SCRIPT_WEB_BUILD = "dev";

export function liveSocketURL(dispatch: URL | string, webBuild: string | undefined): URL {
  const url = new URL("/ws/live", dispatch);
  url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
  if (webBuild !== undefined) url.searchParams.set(webBuildParam, webBuild);
  return url;
}
