// An Oh My Pi extension that types one line into the session while it runs, as pi-envoy hands a
// person's Send to the host: `pi.sendUserInput` with the message's id as its tag and no `origin`
// (`runTypedInput` in packages/pi-envoy/extensions/envoy.ts). It starts at the host's typed input,
// where pi-envoy's delivery of a Send ends; the Dispatch and NATS path before it is pi-envoy's own
// rows' to drive. The line comes from the stand-in, at the moment the case chooses: from
// `session_start` the extension reads `TYPED_LINE_ROUTE` of the pane's stand-in daemon
// (`LEGION_DAEMON_URL`), which the case holds until it types the line, and it posts the host's
// answer, or the failure that stopped the input, to `TYPED_ANSWER_ROUTE`. Shutdown cancels the read.
import type { PiApi } from "@legion/pi-shared/pi-types";

/** The stand-in route the extension reads its line from: answered with a `TypedLine` once the case
 *  types one, or with no content when the case ends without typing. */
export const TYPED_LINE_ROUTE = "/test/typed-input/line";

/** The stand-in route the extension posts the host's answer (`UserInputResult`) to, or
 *  `{ error }` with the failure that stopped the input. */
export const TYPED_ANSWER_ROUTE = "/test/typed-input/answer";

/** The line a person typed, and the tag pi-envoy would give it: the Dispatch message's id. */
export interface TypedLine {
  readonly line: string;
  readonly tag: string;
}

/** `value` as a `TypedLine`, or undefined for anything else. */
function typedLineFrom(value: unknown): TypedLine | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  if (!("line" in value) || typeof value.line !== "string") return undefined;
  if (!("tag" in value) || typeof value.tag !== "string") return undefined;
  return { line: value.line, tag: value.tag };
}

/** Reads the line, types it and posts the host's answer or the failure. A read the case answers
 *  with no content types nothing. */
async function typeOne(pi: PiApi, base: string, signal: AbortSignal): Promise<void> {
  let answer: unknown;
  try {
    const read = await fetch(`${base}${TYPED_LINE_ROUTE}`, { method: "POST", signal });
    if (read.status === 204) return;
    if (read.status !== 200) throw new Error(`${TYPED_LINE_ROUTE} answered HTTP ${read.status}`);
    const typed = typedLineFrom(await read.json());
    if (typed === undefined) throw new Error(`${TYPED_LINE_ROUTE} answered no TypedLine`);
    if (pi.sendUserInput === undefined) throw new Error("the host has no sendUserInput");
    answer = await pi.sendUserInput(typed.line, { tag: typed.tag });
  } catch (error) {
    if (signal.aborted) return;
    answer = { error: String(error) };
  }
  await fetch(`${base}${TYPED_ANSWER_ROUTE}`, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(answer),
    signal,
  });
}

export default function typedInput(pi: PiApi): void {
  const base = process.env.LEGION_DAEMON_URL;
  // Loaded only by a Legion pane, whose stand-in daemon the harness names.
  if (base === undefined) throw new Error("typed-input: LEGION_DAEMON_URL names no stand-in");
  const stop = new AbortController();
  pi.on("session_start", async () => {
    // Not awaited: the host holds its startup for a session_start handler, and the read waits for
    // the case.
    void typeOne(pi, base, stop.signal).catch((error: unknown) => {
      if (!stop.signal.aborted) console.error("typed-input:", error);
    });
  });
  pi.on("session_shutdown", async () => {
    stop.abort();
  });
}
