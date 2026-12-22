import { afterEach, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "./script-functions";

// multi-task-release.sh's stand-in for GitHub's webhook delivery (github_relay), run alone against
// a stand-in gh, which answers the run's pull request list with an ETag and each pull request
// whole from files a row writes, and a stand-in listener, which answers each delivery with the
// next status of a row's list and records what it got. The stand-in gh also tells the listener of
// each read of the list, so a row waits on the relay's own polls, never on a guessed duration.
const script = join(import.meta.dir, "..", "multi-task-release.sh");
const relay = ["relay_sign", "relay_post", "github_relay"].map(scriptFunctions(script)).join("\n");
const dir = temporaryDirectory("multi-task-relay-test");

interface Delivery {
  id: string;
  action: string;
  merged: boolean;
}

const stops: (() => void)[] = [];
afterEach(() => {
  for (const stop of stops.splice(0)) stop();
});

// A pull request of the run's project as the list and the single read answer it.
function pull(state: string, merged: boolean): Record<string, unknown> {
  return {
    number: 7,
    state,
    merged,
    merged_at: merged ? "2026-12-22T00:00:00Z" : null,
    merged_by: merged ? { login: "merger" } : null,
    user: { login: "author" },
    head: { ref: "legion/MTX-1-task", sha: "abc" },
  };
}

// run serves the listener, answering `statuses` in turn (200 once they run out), and returns its
// records, show(), which makes gh answer the pull request in a new state under a new ETag,
// start(), which starts the relay, and when(), which resolves once a condition on the records
// holds.
function run(statuses: number[]) {
  const row = join(dir, `row-${crypto.randomUUID()}`);
  const bin = join(row, "bin");
  const pulls = join(row, "pulls");
  const work = join(row, "work");
  mkdirSync(bin, { recursive: true });
  mkdirSync(pulls, { recursive: true });
  mkdirSync(join(work, "github-relay"), { recursive: true });
  mkdirSync(join(row, "evidence"), { recursive: true });
  writeFileSync(join(work, "github-webhook-secret"), "row-secret\n");
  const got: Delivery[] = [];
  let lists = 0;
  const waiters: (() => void)[] = [];
  const changed = () => {
    for (const wake of waiters.splice(0)) wake();
  };
  const answers = [...statuses];
  const listener = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    async fetch(request) {
      if (new URL(request.url).pathname === "/list") {
        lists++;
        changed();
        return new Response(null, { status: 204 });
      }
      const body = (await request.json()) as { action: string; pull_request: { merged: boolean } };
      got.push({
        id: request.headers.get("X-GitHub-Delivery") ?? "",
        action: body.action,
        merged: body.pull_request.merged,
      });
      changed();
      return new Response(null, { status: answers.shift() ?? 200 });
    },
  });
  writeFileSync(
    join(bin, "gh"),
    `#!/bin/sh
case "$*" in
*"pulls?"*)
  curl -s -o /dev/null -X POST "http://127.0.0.1:${listener.port}/list"
  etag=$(cat "${pulls}/etag")
  case "$*" in *"If-None-Match: $etag"*) printf 'HTTP/2.0 304 Not Modified\\r\\n\\r\\n'; exit 1 ;; esac
  printf 'HTTP/2.0 200 OK\\r\\nEtag: %s\\r\\n\\r\\n' "$etag"
  jq -c '[.]' "${pulls}/7.json" ;;
*"pulls/7"*) cat "${pulls}/7.json" ;;
*) printf '{"full_name":"o/r"}\\n' ;;
esac
`,
    { mode: 0o755 }
  );
  let version = 0;
  // touch gives the list a new ETag, so the relay reads it whole again, with the pull request as
  // it was.
  const touch = () => writeFileSync(join(pulls, "etag"), `"v${++version}"`);
  const show = (state: string, merged: boolean) => {
    writeFileSync(join(pulls, "7.json"), JSON.stringify(pull(state, merged)));
    touch();
  };
  const start = () => {
    const child = Bun.spawn(
      [
        "bash",
        "-c",
        `set -Eeuo pipefail
work=${JSON.stringify(work)} evidence=${JSON.stringify(join(row, "evidence"))} repo=o/r project=MTX port_listener=${listener.port}
sleep() { :; }
${relay}
github_relay`,
      ],
      {
        env: { ...process.env, PATH: `${bin}:${process.env.PATH ?? ""}` },
        stdout: "ignore",
        stderr: "ignore",
      }
    );
    stops.push(() => {
      child.kill();
      listener.stop(true);
    });
  };
  const when = async (holds: () => boolean): Promise<void> => {
    while (!holds()) {
      const { promise, resolve } = Promise.withResolvers<void>();
      waiters.push(resolve);
      await promise;
    }
  };
  return { got, lists: () => lists, show, start, touch, when };
}

test("a change the listener does not answer 2xx is sent again under the same delivery id, and then marked seen", async () => {
  const r = run([503]);
  r.show("closed", false);
  r.start();
  await r.when(() => r.got.length >= 2);
  // The list read whole again, under a new ETag, sends nothing more: the pull request is seen.
  r.touch();
  const read = r.lists();
  await r.when(() => r.lists() >= read + 2);
  expect(r.got).toHaveLength(2);
  expect(r.got[0]?.id).toMatch(/^[0-9a-f-]{36}$/);
  expect(r.got[1]?.id).toBe(r.got[0]?.id ?? "");
  expect(r.got.map((each) => [each.action, each.merged])).toEqual([
    ["closed", false],
    ["closed", false],
  ]);
}, 90_000);

test("a merge at the head of an unmerged close the listener took but did not answer 2xx is a delivery of its own", async () => {
  const r = run([503]);
  r.show("closed", false);
  r.start();
  await r.when(() => r.got.length >= 1);
  // Reopened and merged at the same head before the next poll: the list shows closed again.
  r.show("closed", true);
  await r.when(() => r.got.some((each) => each.merged));
  const merged = r.got.find((each) => each.merged);
  expect(merged?.action).toBe("closed");
  expect(r.got[0]?.id).toMatch(/^[0-9a-f-]{36}$/);
  expect(merged?.id).toMatch(/^[0-9a-f-]{36}$/);
  expect(merged?.id).not.toBe(r.got[0]?.id ?? "");
}, 90_000);

test("a merge at the head of an unmerged close the listener answered 2xx is sent as a closed of its own", async () => {
  const r = run([]);
  r.show("closed", false);
  r.start();
  await r.when(() => r.got.length >= 1);
  // Reopened and merged at the same head before the next poll: the list shows closed again.
  r.show("closed", true);
  const read = r.lists();
  await r.when(() => r.lists() >= read + 2);
  expect(r.got.map((each) => [each.action, each.merged])).toEqual([
    ["closed", false],
    ["closed", true],
  ]);
  expect(r.got[1]?.id).toMatch(/^[0-9a-f-]{36}$/);
  expect(r.got[1]?.id).not.toBe(r.got[0]?.id ?? "");
}, 90_000);

test("a reopen after a close the listener took but did not answer 2xx is sent as reopened", async () => {
  const r = run([200, 503]);
  r.show("open", false);
  r.start();
  await r.when(() => r.got.length >= 1);
  r.show("closed", false);
  await r.when(() => r.got.length >= 2);
  // Reopened before the next poll: the list shows the pull request as it was first delivered.
  r.show("open", false);
  const read = r.lists();
  await r.when(() => r.lists() >= read + 2);
  expect(r.got.map((each) => each.action)).toEqual(["opened", "closed", "reopened"]);
}, 90_000);
