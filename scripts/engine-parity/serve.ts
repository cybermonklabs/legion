// serve.ts - the protocol of a long-lived step process of the production read (production.ts):
// engine-dump.ts and compare.ts with --serve, and dump_test.go with ENGINE_PARITY_SERVE=1.
//
// The process starts once, builds its engine once, and prints `engine-parity-ready <usage>`. Then
// each line of its standard input is one request, a JSON object naming the files of one chunk;
// it answers each with `engine-parity-done <usage>` once the request's output file is written
// and closed. <usage> is {"cpu": <microseconds>, "rss": <bytes>}: the process's CPU time since it
// started and its peak resident memory. A Go dump adds "held": the bytes its caches kept of the
// chunk's texts at the chunk's end, which it then drops, so the next chunk is read with nothing
// kept of an earlier one while its engine stays built. Standard input's end ends the process; a
// failure ends it with a non-zero status, which production.ts reads as the step's failure. A line
// that does not start with `engine-parity-` is no answer: the coordinator never prints it.

import { writeSync } from "node:fs";
import type { Subprocess } from "bun";

export const READY = "engine-parity-ready ";
export const DONE = "engine-parity-done ";

export interface Usage {
  cpu: number;
  rss: number;
  held?: number;
}

/** The lines of a process's output, as they come. */
export async function* linesOf(stream: ReadableStream<Uint8Array>): AsyncGenerator<string> {
  const decoder = new TextDecoder();
  let buffered = "";
  for await (const chunk of stream) {
    buffered += decoder.decode(chunk, { stream: true });
    for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
      yield buffered.slice(0, end);
      buffered = buffered.slice(end + 1);
    }
  }
}

/** A test's client of one step process: started and ready, then one call a chunk. */
export async function startServer(command: string[], env: Record<string, string | undefined> = {}) {
  const proc = Bun.spawn(command, {
    env: {
      ...process.env,
      ENGINE_PARITY_SERVE: "1",
      DISPATCH_TEST_DATABASE_URL: undefined,
      DISPATCH_TEST_DATABASE_URL_FROM: undefined,
      ...env,
    },
    stdin: "pipe",
    stdout: "pipe",
    stderr: "inherit",
  }) as Subprocess<"pipe", "pipe">;
  const lines = linesOf(proc.stdout);
  const next = async (prefix: string): Promise<Usage> => {
    for (;;) {
      const line = await lines.next();
      if (line.done) throw Error("the step's protocol ended before its answer");
      if (line.value.startsWith(prefix))
        return JSON.parse(line.value.slice(prefix.length)) as Usage;
    }
  };
  const ready = await next(READY);
  return {
    ready,
    async call(request: Record<string, string>): Promise<Usage> {
      proc.stdin.write(`${JSON.stringify(request)}\n`);
      await proc.stdin.flush();
      return next(DONE);
    },
    async close() {
      proc.stdin.end();
      if ((await proc.exited) !== 0) throw Error("the step process failed");
    },
  };
}

/** This process's CPU time and peak memory. */
export function usage(): { cpu: number; rss: number } {
  const cpu = process.cpuUsage();
  const peak =
    typeof process.resourceUsage === "function"
      ? process.resourceUsage().maxRSS * 1024
      : process.memoryUsage().rss;
  return { cpu: cpu.user + cpu.system, rss: peak };
}

function answer(prefix: string) {
  writeSync(1, `${prefix}${JSON.stringify(usage())}\n`);
}

/** Answers each request line of standard input with `handle`, in order, until its end. */
export async function serve(handle: (request: Record<string, string>) => void | Promise<void>) {
  answer(READY);
  for await (const line of console) {
    if (line.trim() === "") continue;
    await handle(JSON.parse(line) as Record<string, string>);
    answer(DONE);
  }
}
