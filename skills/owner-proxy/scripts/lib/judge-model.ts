import { appendFileSync, closeSync, openSync } from "node:fs";
import { join } from "node:path";
import { asObject, field, stringField } from "./json.ts";
import type { JudgeVerdict } from "./judge-stages.ts";

export const ATTRIBUTION = "Written by the owner's proxy.";

const HOLD_CATEGORIES = new Set([
  "destructive-act", "credential", "owner-only-setting", "outside-message", "outside-account",
  "changes-these-skills", "waiting-legion-root",
]);

export function parseVerdict(value: unknown, alwaysAsk: readonly string[]): JudgeVerdict {
  const raw = asObject(value);
  if (!raw || !Array.isArray(raw.evidence)) throw new Error("A verdict must carry its evidence list");
  const evidence = raw.evidence.map((point: unknown) => {
    const link = stringField(point, "link");
    const quote = stringField(point, "quote");
    if (!link || !quote) throw new Error("Evidence requires a link and a quotation");
    return { link, quote };
  });
  switch (raw.verdict) {
    case "act": {
      const text = stringField(raw, "act_text").trim();
      const action = stringField(raw, "action");
      if (!text || !action || evidence.length === 0) throw new Error("An act requires action, text and evidence");
      const selected = raw.selected;
      if (selected !== undefined && (!Array.isArray(selected) || selected.some((label) => typeof label !== "string"))) {
        throw new Error("Selected options must be an array of labels");
      }
      return {
        verdict: "act", action, evidence,
        act_text: text.endsWith(ATTRIBUTION) ? text : `${text}\n\n${ATTRIBUTION}`,
        ...(selected === undefined ? {} : { selected: selected as string[] }),
      };
    }
    case "hold": {
      const hold_reason = stringField(raw, "hold_reason");
      if (!HOLD_CATEGORIES.has(hold_reason) && !alwaysAsk.includes(hold_reason)) {
        throw new Error("A hold must name a mandatory category or an always_ask entry");
      }
      return { verdict: "hold", hold_reason, evidence };
    }
    case "cannot_judge": {
      const cannot_judge_reason = stringField(raw, "cannot_judge_reason");
      if (!cannot_judge_reason) throw new Error("Name the unreadable fact or the rule with no clause");
      return { verdict: "cannot_judge", cannot_judge_reason, evidence };
    }
    default:
      throw new Error("Use act, hold or cannot_judge as the verdict");
  }
}

interface SessionOptions {
  directory: string;
  session: string;
  model: string;
  resume: boolean;
  timeoutMs: number;
}

async function* lines(stream: ReadableStream<Uint8Array>): AsyncGenerator<string> {
  const reader = stream.pipeThrough(new TextDecoderStream()).getReader();
  let pending = "";
  try {
    for (;;) {
      const part = await reader.read();
      if (part.done) break;
      pending += part.value;
      const complete = pending.split("\n");
      pending = complete.pop() ?? "";
      yield* complete;
    }
    if (pending) yield pending;
  } finally {
    reader.releaseLock();
  }
}

export function judgeModel(options: SessionOptions) {
  const { directory, session, model, timeoutMs } = options;
  const env = { ...process.env, OWNER_PROXY_JUDGE_DIRECTORY: directory };
  delete env.OMP_SESSION_STORAGE;
  delete env.OMP_SESSION_SQL_DSN_FILE;
  const stderr = openSync(join(directory, "omp.stderr"), "a", 0o600);
  let child: ReturnType<typeof spawn>;
  function spawn() {
    return Bun.spawn([
      process.env.OWNER_PROXY_OMP ?? "omp", "--model", model,
      "--no-tools", "--no-extensions", "--no-skills", "--no-rules", "--no-context-files", "--no-lsp",
      "--no-title", "--mode", "rpc", "--no-ui", "--session-dir", directory, "--session-id", session,
      "--extension", join(import.meta.dir, "judge-tools.ts"),
    ], { cwd: directory, env, stdin: "pipe", stdout: "pipe", stderr });
  }
  try {
    child = spawn();
  } finally {
    closeSync(stderr);
  }
  const timer = setTimeout(() => child.kill("SIGKILL"), timeoutMs);
  const stream = lines(child.stdout);
  let cost = 0;
  let turns = 0;

  async function prompt(message: string): Promise<unknown> {
    const id = `judgement-${++turns}`;
    child.stdin.write(`${JSON.stringify({ type: "prompt", id, message })}\n`);
    await child.stdin.flush();
    let answer = "";
    while (true) {
      const line = await stream.next();
      if (line.done) throw new Error(`The judgement session ended before completing ${id}`);
      appendFileSync(join(directory, "omp.jsonl"), `${line.value}\n`, { mode: 0o600 });
      let frame: unknown;
      try {
        frame = JSON.parse(line.value);
      } catch {
        continue;
      }
      const type = field(frame, "type");
      if (type === "message_end") {
        const entry = field(frame, "message");
        if (field(entry, "role") !== "assistant") continue;
        const content = field(entry, "content");
        const spent = field(field(field(entry, "usage"), "cost"), "total");
        if (typeof spent === "number") cost += spent;
        if (Array.isArray(content)) {
          const text = content.filter((block) => field(block, "type") === "text")
            .map((block) => stringField(block, "text")).join("");
          if (text) answer = text;
        }
      }
      if (field(frame, "id") === id && type === "response" && field(frame, "success") === false) {
        throw new Error(stringField(frame, "error") || "Oh My Pi refused the prompt");
      }
      if (type !== "prompt_result" || field(frame, "id") !== id) continue;
      if (field(frame, "status") !== "completed" || !answer) throw new Error("Judgement produced no completed response");
      const fence = /^```(?:json)?\s*([\s\S]*?)\s*```$/.exec(answer.trim());
      return JSON.parse(fence?.[1] ?? answer.trim());
    }
  }
  return {
    pid: child.pid,
    prompt,
    cost: () => cost,
    async close() {
      await child.stdin.end();
      await child.exited;
      clearTimeout(timer);
    },
  };
}
