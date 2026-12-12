// serve.ts - the protocol of a long-lived step process of the production read (production.ts):
// engine-dump.ts and compare.ts with --serve, and dump_test.go with ENGINE_PARITY_SERVE=1.
//
// The process starts once, builds its engine once, and prints `engine-parity-ready <usage>`. Then
// each line of its standard input is one request, a JSON object naming the files of one chunk;
// it answers each with `engine-parity-done <usage>` once the request's output file is written
// and closed. <usage> is {"cpu": <microseconds>, "rss": <bytes>}: the process's CPU time since it
// started and its peak resident memory. Standard input's end ends the process; a failure ends it
// with a non-zero status, which production.ts reads as the step's failure. A line that does not
// start with `engine-parity-` is no answer: the coordinator never prints it.
import { writeSync } from "node:fs";

export const READY = "engine-parity-ready ";
export const DONE = "engine-parity-done ";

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
