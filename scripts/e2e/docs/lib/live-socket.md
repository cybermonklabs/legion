# lib/live-socket.ts

`liveSocketURL(dispatch, webBuild)` is Dispatch's live socket, `/ws/live` at the origin of `dispatch`, on `wss:` for an `https:` origin and `ws:` otherwise.
It names `webBuild` in the query parameter `LIVE_SOCKET_WEB_BUILD_PARAM` (`web_build`) of `packages/contracts`, and names none where `webBuild` is undefined.
Dispatch refuses a signed-in person's socket that names no build (`400 WEB_BUILD_REQUIRED`), and an agent's bearer needs none.
`SCRIPT_WEB_BUILD`, `dev`, is the build a script names for a person: it is no dashboard's build, so Dispatch never retires it.

[`lib/dispatch-live-events.ts`](dispatch-live-events.md#libdispatch-live-eventsts) opens its feed on it, and [`lib/live-conversation-codex.ts`](live-conversation-codex.md#liblive-conversation-codexts) the agent view it subscribes as the rig's person.
