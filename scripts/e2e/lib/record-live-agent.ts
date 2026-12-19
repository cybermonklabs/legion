/**
 * Records what Dispatch's live socket hands a page for each agent view it names: the responder
 * verdict, the replay and every live frame, one JSON line each, as `scripts/e2e/envoy-session-delivery.sh
 * --serve` serves them. A fixture recorded this way holds the frames a session's real publisher
 * sent through the real relay, never frames a test wrote.
 *
 *   bun scripts/e2e/lib/record-live-agent.ts --dispatch <url> --user <person> --out <dir>
 *       --session <id> [--session <id> ...] [--seconds <n>] [--no-state-frames]
 *
 * `--user` is the person the served Dispatch takes from `X-Dispatch-User`. Each view names the
 * `plan` and `subagents` state frames, as a page of this build does, unless `--no-state-frames`
 * asks as an older page. It writes `<dir>/<session>.jsonl` and stops after `--seconds` (default
 * 600) or on SIGINT.
 */
import { appendFileSync, mkdirSync } from "node:fs";
import { join } from "node:path";
import { parseArgs } from "node:util";

const { values } = parseArgs({
  options: {
    dispatch: { type: "string" },
    "no-state-frames": { type: "boolean" },
    out: { type: "string" },
    seconds: { type: "string" },
    session: { multiple: true, type: "string" },
    user: { type: "string" },
  },
});
const dispatch = values.dispatch;
const user = values.user;
const out = values.out;
const sessions = values.session ?? [];
if (dispatch === undefined || user === undefined || out === undefined || sessions.length === 0) {
  throw new Error("give --dispatch, --user, --out and at least one --session");
}
mkdirSync(out, { recursive: true });
// A signed-in caller names its page's build; `dev` is no entry chunk, so no retirement applies.
const url = new URL("/ws/live?web_build=dev", dispatch);
url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
// Bun's WebSocket takes request headers (https://bun.sh/docs/api/websockets#connect-to-a-websocket-server),
// and the served Dispatch knows its person only from this one; the global type is the DOM's,
// which knows only protocols.
const options = { headers: { "X-Dispatch-User": user } } as unknown as string[];
const socket = new WebSocket(url, options);
socket.addEventListener("open", () => {
  for (const session of sessions) {
    socket.send(
      JSON.stringify({
        sub: session,
        type: "subscribe",
        view: {
          kind: "agent",
          session_id: session,
          ...(values["no-state-frames"] ? {} : { frames: ["plan", "subagents"] }),
        },
      })
    );
  }
});
socket.addEventListener("message", (event) => {
  const frame: unknown = JSON.parse(String(event.data));
  const sub =
    typeof frame === "object" && frame !== null && "sub" in frame && typeof frame.sub === "string"
      ? frame.sub
      : "socket";
  appendFileSync(
    join(out, `${sub}.jsonl`),
    `${JSON.stringify({ frame, receivedAt: Date.now() })}\n`
  );
});
socket.addEventListener("close", (event) => {
  console.error(`the live socket closed: ${event.code} ${event.reason}`);
  process.exit(event.code === 1000 ? 0 : 1);
});
const stop = () => socket.close(1000, "recorded");
process.on("SIGINT", stop);
setTimeout(stop, Number(values.seconds ?? "600") * 1000);
