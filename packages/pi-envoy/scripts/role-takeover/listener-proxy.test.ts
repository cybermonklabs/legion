import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { settled, until } from "@legion/test-fixtures/wait";

const proxy = join(import.meta.dir, "listener-proxy.ts");
const scratch = temporaryDirectories("listener-proxy");
// The suite's other files replace `globalThis.fetch` for the rest of the `bun test` process
// (test/listener-stand-in.ts), so this file reaches its proxy through Bun's own fetch.
const request = Bun.fetch;
const running: Array<() => Promise<void>> = [];
afterEach(async () => {
  for (const close of running.splice(0)) await close();
});

/** The listener's stand-in: it answers every request 200 and keeps the order it saw them in. */
function listener() {
  const seen: string[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const body = request.method === "GET" ? "" : await request.text();
      seen.push(`${request.method} ${new URL(request.url).pathname} ${body}`.trimEnd());
      return Response.json({ ok: true });
    },
  });
  running.push(async () => {
    await server.stop(true);
  });
  return { url: server.url.href, seen };
}

interface Entry {
  readonly at: number;
  readonly path: string;
  readonly status: number;
  readonly held_ms?: number;
}

async function startProxy(upstream: string, hold?: string) {
  const directory = scratch();
  const log = join(directory, "proxy.jsonl");
  const child = Bun.spawn(
    [
      process.execPath,
      proxy,
      "--upstream",
      upstream,
      "--log",
      log,
      "--label",
      "claimant",
      ...(hold === undefined ? [] : ["--hold", hold]),
    ],
    {
      env: { ...bunCacheOff, PATH: process.env.PATH ?? "", HOME: directory, TMPDIR: directory },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  let stdout = "";
  const output = (async () => {
    for await (const chunk of child.stdout.pipeThrough(new TextDecoderStream())) stdout += chunk;
  })();
  running.push(async () => {
    child.kill("SIGKILL");
    await settled("the proxy and its output to close", Promise.all([child.exited, output]));
  });
  const port = await until(
    "the proxy to report its port",
    () => /^listener-proxy claimant ready on (\d+)$/m.exec(stdout)?.[1]
  );
  return {
    url: `http://127.0.0.1:${port}`,
    heldLines: () => completeLines(stdout).filter((line) => line.includes(" held ")),
    entries: (): Entry[] =>
      completeLines(readFileSync(log, "utf8")).map((line) => JSON.parse(line) as Entry),
  };
}

function claim(url: string, n: number): Promise<Response> {
  return request(`${url}/v1/roles/set`, { method: "POST", body: JSON.stringify({ n }) });
}

test("a request on the held path waits at the proxy until the release, in the order it came, while every other request passes", async () => {
  const upstream = listener();
  const held = await startProxy(upstream.url, "/v1/roles/set");

  const first = claim(held.url, 1);
  await until("the proxy to hold the first claim", () => held.heldLines().length === 1);
  const second = claim(held.url, 2);
  await until("the proxy to hold the second claim", () => held.heldLines().length === 2);
  // Both claims reached the proxy before this registration was sent: a proxy that forwarded them
  // on arrival would have shown them to the listener first.
  const registration = await request(`${held.url}/v1/interests/subscribe`, {
    method: "POST",
    body: JSON.stringify({ n: 3 }),
  });
  expect(registration.status).toBe(200);
  expect(upstream.seen).toEqual(['POST /v1/interests/subscribe {"n":3}']);

  const releasedAt = Date.now();
  const release = await request(`${held.url}/__smoke/release`, { method: "POST" });
  expect(release.status).toBe(200);
  expect(await release.json()).toEqual({ released: 2 });
  expect((await settled("the first claim's answer", first)).status).toBe(200);
  expect((await settled("the second claim's answer", second)).status).toBe(200);
  expect(upstream.seen).toEqual([
    'POST /v1/interests/subscribe {"n":3}',
    'POST /v1/roles/set {"n":1}',
    'POST /v1/roles/set {"n":2}',
  ]);

  // Once released, a claim is held no longer.
  expect((await claim(held.url, 4)).status).toBe(200);
  expect(upstream.seen.at(-1)).toBe('POST /v1/roles/set {"n":4}');

  // A held request is logged at the moment the listener was asked, which is what the smoke orders
  // one client's requests against another's by, and says how long it was held.
  const claims = held.entries().filter((entry) => entry.path === "/v1/roles/set");
  expect(claims.map((entry) => entry.held_ms !== undefined)).toEqual([true, true, false]);
  for (const entry of claims) expect(entry.at).toBeGreaterThanOrEqual(releasedAt);
});

test("a proxy given no path to hold forwards every request at once, and answers the release itself", async () => {
  const upstream = listener();
  const plain = await startProxy(upstream.url);

  expect((await claim(plain.url, 1)).status).toBe(200);
  const release = await request(`${plain.url}/__smoke/release`, { method: "POST" });
  expect(release.status).toBe(404);
  expect(upstream.seen).toEqual(['POST /v1/roles/set {"n":1}']);
  expect(plain.heldLines()).toEqual([]);
});
