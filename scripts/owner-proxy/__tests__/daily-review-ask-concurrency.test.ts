import { expect, test } from "bun:test";
import { mkdtemp, rm, symlink } from "node:fs/promises";
import { join } from "node:path";
import { Worker } from "node:worker_threads";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import type {
  PublisherMessage,
  PublisherOptions,
  PublisherResult,
} from "./fixtures/daily-ask-concurrency-publisher.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const path = "/api/v1/issues/FIXTURE-7/asks";
const recipient = "owner@example.test";
const key = "daily-review-2026-11-06";
const publisher = new URL("./fixtures/daily-ask-concurrency-publisher.ts", import.meta.url);

async function fixture({ simultaneous = false, loseReceipt = false } = {}) {
  const flock = Bun.which("flock");
  if (!flock) throw new Error("Missing flock for the isolated review publishers");
  const directory = await mkdtemp(join(memoryRoot(), "owner-proxy-open-review-"));
  await symlink(flock, join(directory, "flock"));
  const asks = [
    {
      id: "unrelated",
      author: { kind: "session", id: "other-session" },
      question: `A different ask <!-- owner-proxy:${key} -->`,
      asked_of: recipient,
    },
  ];
  const workers = new Set<Worker>();
  const contenders: string[] = [];
  const requests: string[] = [];
  let creates = 0;
  let hideNextRead = false;
  const firstPost = Promise.withResolvers<void>();
  const releaseFirstPost = Promise.withResolvers<void>();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const route = new URL(request.url).pathname;
      if (route === "/ready" && simultaneous) {
        await firstPost.promise;
        return new Response();
      }
      if (route !== path) return new Response(null, { status: 404 });
      const session = request.headers.get("x-fixture-session") ?? "";
      requests.push(`${session} ${request.method}`);
      if (request.method === "GET") {
        if (hideNextRead) {
          hideNextRead = false;
          return Response.json(asks.slice(0, 1));
        }
        return Response.json(asks);
      }
      if (request.method !== "POST") return new Response(null, { status: 405 });
      const input = (await request.json()) as { question: string; asked_of: string };
      const number = ++creates;
      if (simultaneous && number === 1) {
        firstPost.resolve();
        await releaseFirstPost.promise;
      } else {
        releaseFirstPost.resolve();
      }
      const row = {
        id: `ask-${number}`,
        issue_key: "FIXTURE-7",
        author: { kind: "session", id: session },
        question: input.question,
        asked_of: input.asked_of,
      };
      asks.push(row);
      if (loseReceipt && number === 1) {
        hideNextRead = true;
        return Response.json({ error: "receipt lost" }, { status: 503 });
      }
      return Response.json(row);
    },
  });
  const origin = server.url.origin;
  const environment = attestDispatchFixture(directory, origin);
  return {
    contenders,
    requests,
    get creates() {
      return creates;
    },
    async invoke(session: string) {
      const waitForFirst = simultaneous && session === "review-two";
      const child = new Worker(publisher, {
        workerData: { path, recipient, key, waitForFirst } satisfies PublisherOptions,
        env: {
          ...environment,
          OMP_SESSION_ID: session,
          PATH: directory,
          XDG_STATE_HOME: directory,
        },
      });
      workers.add(child);
      const exited = Promise.withResolvers<number>();
      let receipt: PublisherResult | undefined;
      child.on("message", (message: PublisherMessage) => {
        if ("contended" in message) {
          contenders.push(session);
          releaseFirstPost.resolve();
        } else {
          receipt = message.result;
        }
      });
      child.once("error", exited.reject);
      child.once("exit", (code) => {
        workers.delete(child);
        exited.resolve(code);
      });
      try {
        const code = await exited.promise;
        if (code !== 0 || !receipt) throw new Error(`Review publisher ${session} exited ${code}`);
        return receipt;
      } finally {
        if (waitForFirst) releaseFirstPost.resolve();
        else firstPost.resolve();
      }
    },
    async close() {
      firstPost.resolve();
      releaseFirstPost.resolve();
      await Promise.all([...workers].map((child) => child.terminate()));
      await server.stop(true);
      await rm(directory, { recursive: true, force: true });
    },
  };
}

const receipt = { id: "ask-1", link: "dispatch://FIXTURE-7/ask/ask-1" };

test("overlapping review publishers from distinct sessions post one ask and read its receipt", async () => {
  const f = await fixture({ simultaneous: true });
  try {
    const results = await Promise.all([f.invoke("review-one"), f.invoke("review-two")]);
    expect(f.creates).toBe(1);
    expect(results).toEqual([receipt, receipt]);
    expect(f.contenders).toEqual(["review-two"]);
  } finally {
    await f.close();
  }
});

test("a new session reads an accepted ask after its predecessor lost both immediate receipts", async () => {
  const f = await fixture({ loseReceipt: true });
  try {
    expect(await f.invoke("first-review")).toEqual({
      error: `Cannot confirm daily proxy ask ${key}`,
    });
    expect(await f.invoke("restarted-review")).toEqual(receipt);
    expect(f.creates).toBe(1);
    expect(f.requests).toEqual(["first-review POST", "first-review GET", "restarted-review GET"]);
  } finally {
    await f.close();
  }
});
