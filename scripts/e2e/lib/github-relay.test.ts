import { expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const scratch = temporaryDirectories("github-relay");

test("the relay delivers a new failure after all earlier checks at the same head completed", async () => {
  const dir = scratch("late-failure");
  const repo = "example/fixture";
  const pull = {
    number: 7,
    state: "open",
    head: { ref: "legion/RELAY-1", sha: "a".repeat(40), repo: { full_name: repo } },
    user: { login: "fixture-operator" },
  };
  const prior = { id: 1, name: "fixture-ci", status: "completed", conclusion: "success" };
  const late = { ...prior, id: 2, conclusion: "failure" };
  const received: {
    action: string;
    check_run: typeof prior;
    repository: { full_name: string };
    sender: { login: string };
  }[] = [];
  const thirdPass = Promise.withResolvers<void>();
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
        // The first two passes have finished when the relay asks for the third.
        if (++passes === 3) thirdPass.resolve();
        return Response.json([pull]);
      }
      if (pathname === `/repos/${repo}/pulls/${pull.number}`) return Response.json(pull);
      if (pathname === `/repos/${repo}/commits/${pull.head.sha}/check-runs`) {
        // GitHub supplies the second run only after the first completed delivery was accepted.
        return Response.json({ check_runs: received.length === 0 ? [prior] : [prior, late] });
      }
      return new Response("unexpected GitHub read", { status: 404 });
    },
  });
  const gh = join(dir, "gh");
  const key = join(dir, "webhook-secret");
  await writeFile(key, "local fixture key\n", { mode: 0o600 });
  await writeFile(
    gh,
    `#!${process.execPath}\nconst result = await fetch(new URL(process.argv.at(-1), process.env.RELAY_FIXTURE_URL));\nif (!result.ok) process.exit(1);\nconsole.log("HTTP/1.1 200 OK\\nx-ratelimit-remaining: 10000\\n\\n" + await result.text());\n`,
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
      join(dir, "deliveries.jsonl"),
      "--interval",
      "0.05",
    ],
    {
      env: {
        ...process.env,
        PATH: `${dir}:${process.env.PATH}`,
        RELAY_FIXTURE_URL: server.url.href,
      },
      stdio: ["ignore", "ignore", "inherit"],
    }
  );
  try {
    await Promise.race([thirdPass.promise, relay.exited]);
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
  } finally {
    relay.kill("SIGTERM");
    await relay.exited;
    server.stop(true);
  }
}, 12_000);
