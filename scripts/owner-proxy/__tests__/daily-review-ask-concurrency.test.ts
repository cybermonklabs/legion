import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const delivery = new URL(
  "../../../skills/owner-proxy/scripts/lib/daily-review-dispatch.ts",
  import.meta.url
).pathname;
const path = "/api/v1/issues/FIXTURE-7/asks";
const recipient = "owner@example.test";
const key = "daily-review-2026-11-06";

async function fixture({ simultaneous = false, loseReceipt = false } = {}) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-open-review-"));
  const asks = [
    {
      id: "unrelated",
      author: { kind: "session", id: "other-session" },
      question: `A different ask <!-- owner-proxy:${key} -->`,
      asked_of: recipient,
    },
  ];
  let joined = 0;
  let creates = 0;
  let hideNextRead = false;
  const bothReady = Promise.withResolvers<void>();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const route = new URL(request.url).pathname;
      if (route === "/ready" && simultaneous) {
        if (++joined === 2) bothReady.resolve();
        await bothReady.promise;
        return new Response();
      }
      if (route !== path) return new Response(null, { status: 404 });
      if (request.method === "GET") {
        if (hideNextRead) {
          hideNextRead = false;
          return Response.json(asks.slice(0, 1));
        }
        return Response.json(asks);
      }
      if (request.method !== "POST") return new Response(null, { status: 405 });
      const input = (await request.json()) as { question: string; asked_of: string };
      const row = {
        id: `ask-${++creates}`,
        author: { kind: "session", id: request.headers.get("x-fixture-session") ?? "" },
        question: input.question,
        asked_of: input.asked_of,
      };
      asks.push(row);
      if (loseReceipt && creates === 1) {
        hideNextRead = true;
        return Response.json({ error: "receipt lost" }, { status: 503 });
      }
      return Response.json(row);
    },
  });
  const origin = server.url.origin;
  const environment = attestDispatchFixture(directory, origin);
  const entry = join(directory, "review.ts");
  await writeFile(
    join(directory, "dispatch"),
    `#!${process.execPath}
const flags = process.argv.slice(2);
const path = flags[flags.indexOf('--path') + 1];
const method = flags.includes('--method') ? flags[flags.indexOf('--method') + 1] : 'GET';
const response = await fetch(process.env.DISPATCH_URL + path, {
  method,
  headers: { 'x-fixture-session': process.env.OMP_SESSION_ID },
  body: method === 'POST' ? await Bun.stdin.text() : undefined,
});
if (response.ok) console.log(await response.text());
else console.error('dispatch: status: ' + response.status);
process.exitCode = response.ok ? 0 : 1;
`,
    { mode: 0o700 }
  );
  await writeFile(
    entry,
    `import { dailyReviewDispatch } from ${JSON.stringify(delivery)};
${simultaneous ? "await fetch(process.env.DISPATCH_URL + '/ready');" : ""}
const client = dailyReviewDispatch({ report_to: 'dispatch://FIXTURE-7', owner: { email: ${JSON.stringify(recipient)} } }, process.env.OMP_SESSION_ID, []);
try {
  const result = await client.openAsk({ key: ${JSON.stringify(key)}, question: 'Review the isolated fixture.' });
  console.log(JSON.stringify(result));
} catch (error) {
  console.log(JSON.stringify({ error: error.message }));
}
`
  );
  return {
    get creates() {
      return creates;
    },
    async invoke(session: string) {
      const child = Bun.spawn([process.execPath, entry], {
        env: {
          ...process.env,
          ...environment,
          OMP_SESSION_ID: session,
          PATH: `${directory}:/usr/bin:/bin`,
          XDG_STATE_HOME: directory,
        },
        stdout: "pipe",
        stderr: "pipe",
        timeout: 100_000,
      });
      const [code, out, err] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      if (code !== 0) throw new Error(`Review publisher exited ${code}: ${err}`);
      return JSON.parse(out);
    },
    async close() {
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
  } finally {
    await f.close();
  }
}, 120_000);

test("a new session reads an accepted ask after its predecessor lost both immediate receipts", async () => {
  const f = await fixture({ loseReceipt: true });
  try {
    expect(await f.invoke("first-review")).toEqual({
      error: `Cannot confirm daily proxy ask ${key}`,
    });
    expect(await f.invoke("restarted-review")).toEqual(receipt);
    expect(f.creates).toBe(1);
  } finally {
    await f.close();
  }
}, 120_000);
