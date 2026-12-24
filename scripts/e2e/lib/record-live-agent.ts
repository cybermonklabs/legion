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
const url = new URL("/ws/live?web_build=dev", dispatch);
url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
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
