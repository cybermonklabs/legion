import type { PiApi } from "@legion/pi-shared/pi-types";

export const TYPED_LINE_ROUTE = "/test/typed-input/line";

export const TYPED_ANSWER_ROUTE = "/test/typed-input/answer";

export interface TypedLine {
  readonly line: string;
  readonly tag: string;
}

function typedLineFrom(value: unknown): TypedLine | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  if (!("line" in value) || typeof value.line !== "string") return undefined;
  if (!("tag" in value) || typeof value.tag !== "string") return undefined;
  return { line: value.line, tag: value.tag };
}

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
  if (base === undefined) throw new Error("typed-input: LEGION_DAEMON_URL names no stand-in");
  const stop = new AbortController();
  pi.on("session_start", async () => {
    void typeOne(pi, base, stop.signal).catch((error: unknown) => {
      if (!stop.signal.aborted) console.error("typed-input:", error);
    });
  });
  pi.on("session_shutdown", async () => {
    stop.abort();
  });
}
