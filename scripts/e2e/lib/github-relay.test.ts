import { expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const scratch = temporaryDirectories("github-relay");
const executableDirectories = temporaryDirectories("github-relay-gh", { root: bunModuleRoot() });

test("the relay delivers a new failure after all earlier checks at the same head completed", async () => {
  const dir = scratch("late-failure");
  const bin = executableDirectories("late-failure");
  const log = join(dir, "deliveries.jsonl");
  const repo = "example/fixture";
  const pull = {
    number: 7,
    state: "open",
    head: { ref: "legion/RELAY-1", sha: "a".repeat(40), repo: { full_name: repo } },
    user: { login: "fixture-operator" },
  };
  const prior = { id: 1, name: "fixture-ci", status: "completed", conclusion: "success" };
  const late = { ...prior, id: 2, conclusion: "failure" };
  const priorTag = 'W/"checks-1"';
  const lateTag = 'W/"checks-2"';
  const checkReads: { ifNoneMatch: string | null; status: number }[] = [];
  const received: {
    action: string;
    check_run: typeof prior;
    repository: { full_name: string };
    sender: { login: string };
  }[] = [];
  const polled = Promise.withResolvers<void>();
  let passes = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const { pathname } = new URL(request.url);
      if (pathname === "/webhook/github") {
        if (request.headers.get("X-GitHub-Event") === "check_run") {
          const delivery = (await request.json()) as (typeof received)[number];
          received.push(delivery);
        }
        return new Response(null, { status: 200 });
      }
      if (pathname === `/repos/${repo}`) return Response.json({ full_name: repo });
      if (pathname === `/repos/${repo}/pulls`) {
        if (++passes < 5) return Response.json([pull]);
        polled.resolve();
        return Response.json([]);
      }
      if (pathname === `/repos/${repo}/pulls/${pull.number}`) return Response.json(pull);
      if (pathname === `/repos/${repo}/commits/${pull.head.sha}/check-runs`) {
        const hasLateCheck = checkReads.length >= 2;
        const etag = hasLateCheck ? lateTag : priorTag;
        const ifNoneMatch = request.headers.get("If-None-Match");
        const status = ifNoneMatch === etag ? 304 : 200;
        checkReads.push({ ifNoneMatch, status });
        if (status === 304) return new Response(null, { status, headers: { etag: etag.slice(2) } });
        return Response.json(
          { check_runs: hasLateCheck ? [prior, late] : [prior] },
          { headers: { etag } }
        );
      }
      return new Response("unexpected GitHub read", { status: 404 });
    },
  });
  const gh = join(bin, "gh");
  const key = join(dir, "webhook-secret");
  await writeFile(key, "local fixture key\n", { mode: 0o600 });
  await writeFile(
    gh,
    `#!${process.execPath}
const i = process.argv.indexOf("-H");
const headers = i < 0 ? {} : Object.fromEntries([process.argv[i + 1].split(": ", 2)]);
const result = await fetch(new URL(process.argv.at(-1), process.env.RELAY_FIXTURE_URL), { headers });
const etag = result.headers.get("etag");
process.stdout.write(
  "HTTP/2.0 " + result.status + " " + result.statusText + "\\r\\nx-ratelimit-remaining: 10000\\r\\n" +
  (etag ? "Etag: " + etag + "\\r\\n" : "") + "\\r\\n" + await result.text()
);
if (!result.ok) process.exitCode = 1;
`,
    { mode: 0o700 }
  );
  const relay = Bun.spawn(
    [
      process.execPath,
      join(import.meta.dir, "github-relay.ts"),
      "--repo",
      repo,
      "--prefix",
      "legion/RELAY-",
      "--listener",
      server.url.origin,
      "--secret-file",
      key,
      "--log",
      log,
      "--interval",
      "0.05",
    ],
    {
      env: {
        ...process.env,
        PATH: `${bin}:${process.env.PATH}`,
        RELAY_FIXTURE_URL: server.url.href,
      },
      stdio: ["ignore", "ignore", "inherit"],
    }
  );
  try {
    await Promise.race([polled.promise, relay.exited]);
    expect(received[0]).toEqual({
      action: "completed",
      check_run: prior,
      repository: { full_name: repo },
      sender: { login: "" },
    });
    expect(
      received.map(({ action, check_run }) => [action, check_run.id, check_run.conclusion])
    ).toEqual([
      ["completed", prior.id, "success"],
      ["completed", late.id, "failure"],
    ]);
    expect(checkReads).toEqual([
      { ifNoneMatch: null, status: 200 },
      { ifNoneMatch: priorTag, status: 304 },
      { ifNoneMatch: priorTag, status: 200 },
      { ifNoneMatch: lateTag, status: 304 },
    ]);
    expect(await Bun.file(log).text()).not.toContain('"error":');
  } finally {
    relay.kill("SIGTERM");
    await relay.exited;
    server.stop(true);
  }
}, 12_000);
