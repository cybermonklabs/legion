import { readlinkSync } from "node:fs";
import { parentPort, workerData } from "node:worker_threads";
import type { ProxyConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import { dailyReviewDispatch } from "../../../../skills/owner-proxy/scripts/lib/daily-review-dispatch.ts";
import { installFixtureCommandSpawn } from "./fixture-command-spawn.ts";

export interface PublisherOptions {
  path: string;
  recipient: string;
  key: string;
  waitForFirst: boolean;
}

export type PublisherResult = { id: string; link: string } | { error: string };

export type PublisherMessage = { contended: true } | { result: PublisherResult };

const { path, recipient, key, waitForFirst } = workerData as PublisherOptions;
const { DISPATCH_URL: origin, OMP_SESSION_ID: session } = process.env;
const port = parentPort;
if (!origin || !session || !port) throw new Error("Review publisher needs its fixture environment");

if (waitForFirst) {
  Bun.spawn = new Proxy(Bun.spawn, {
    apply(spawn, receiver, args) {
      const child = Reflect.apply(spawn, receiver, args);
      const [command, options] = args;
      if (
        Array.isArray(command) &&
        command[0] === "flock" &&
        typeof options?.stdin === "number" &&
        readlinkSync(`/proc/self/fd/${options.stdin}`).endsWith("/reports.jsonl.ask-delivery.jsonl")
      ) {
        port.postMessage({ contended: true } satisfies PublisherMessage);
      }
      return child;
    },
  });
}

installFixtureCommandSpawn({
  async dispatch([command, ...flags], stdin, env) {
    const destination = flags[flags.indexOf("--path") + 1];
    if (command !== "api" || !flags.includes("--path") || destination !== path) {
      throw new Error("Unexpected Dispatch command");
    }
    const method = flags.includes("--method") ? flags[flags.indexOf("--method") + 1] : "GET";
    const response = await fetch(`${origin}${path}`, {
      method,
      headers: { "x-fixture-session": env.OMP_SESSION_ID ?? "" },
      body: method === "POST" ? stdin : undefined,
    });
    if (response.ok) return { code: 0, stdout: await response.text() };
    return { code: 1, stderr: `dispatch: status: ${response.status}` };
  },
});

if (waitForFirst) await fetch(`${origin}/ready`);
const client = dailyReviewDispatch(
  { report_to: "dispatch://FIXTURE-7", owner: { email: recipient } } as ProxyConfig,
  session
);
try {
  const result = await client.openAsk({ key, question: "Review the isolated fixture." });
  if (!result) throw new Error("Review publisher returned no receipt");
  port.postMessage({ result } satisfies PublisherMessage);
} catch (error) {
  const message = error instanceof Error ? error.message : String(error);
  port.postMessage({ result: { error: message } } satisfies PublisherMessage);
}
