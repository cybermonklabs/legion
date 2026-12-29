import { field } from "../../lib/json.ts";
import { CTX_READ_TIMEOUT_MS, type RunCtx } from "./ctx.ts";
import { ctxErrorText, envelopeData } from "./source.ts";

export const THREAD_MESSAGES = 40;
export const THREAD_BYTES = 60_000;
export const ISSUE_BYTES = 12_000;
export function issueText(text: string): string {
  const kept: string[] = [];
  let skipping = false;
  for (const line of text.split("\n")) {
    if (/^(References|Referenced by):/.test(line)) {
      skipping = true;
      continue;
    }
    if (skipping && (line.startsWith("- ") || line.startsWith(" "))) continue;
    skipping = false;
    kept.push(line);
  }
  const joined = kept.join("\n");
  return joined.length > ISSUE_BYTES
    ? `${joined.slice(0, ISSUE_BYTES)}\n\n[cut: the read ran to ${joined.length} characters; the first ${ISSUE_BYTES} are here]\n`
    : joined;
}

interface ThreadRead {
  text: string;
  failure: string | null;
  omitted: number;
}

export async function threadText(pointer: string, run: RunCtx): Promise<ThreadRead> {
  const failed = (why: string): ThreadRead => ({
    text: `# ${pointer}\n\nerror: ${why}\n`,
    failure: why,
    omitted: 0,
  });
  if (pointer.startsWith("-"))
    return failed('the pointer starts with "-", which ctx reads as a flag');
  const r = await run(
    ["--json", "resolve", "--thread", "--newest", String(THREAD_MESSAGES), pointer],
    {
      timeoutMs: CTX_READ_TIMEOUT_MS,
    }
  );
  const data = !r.timedOut && r.code === 0 ? envelopeData(r.stdout, "resolve") : null;
  if (data === null) {
    return failed(
      `ctx resolve ${r.timedOut ? "ran past its limit" : `exited ${r.code}${ctxErrorText(r.stdout, r.stderr)}`}`
    );
  }
  if (!Array.isArray(data.results) || data.results.length === 0) {
    return failed("ctx resolve printed no results");
  }
  let failure: string | null = null;
  let omitted = 0;
  const parts = data.results.map((result) => {
    const error = field(result, "error");
    const text = field(result, "text");
    const left = field(result, "omitted_messages");
    if (typeof left === "number") omitted += left;
    if (error !== null && error !== undefined) {
      failure ??= typeof error === "string" ? error : JSON.stringify(error);
      return `error: ${typeof error === "string" ? error : JSON.stringify(error)}`;
    }
    if (typeof text !== "string") {
      failure ??= "ctx resolve gave a result with no text";
      return "error: ctx resolve gave a result with no text";
    }
    return text;
  });
  const whole = `# ${pointer}\n\n${parts.join("\n\n")}`;
  return {
    text:
      whole.length > THREAD_BYTES
        ? `[cut: the thread ran to ${whole.length} characters; the newest ${THREAD_BYTES} are here]\n\n${whole.slice(-THREAD_BYTES)}`
        : whole,
    failure,
    omitted,
  };
}
