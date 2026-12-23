import { afterEach, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "./script-functions";

const script = join(import.meta.dir, "..", "multi-task-release.sh");
const relay = ["relay_sign", "relay_post", "github_relay"].map(scriptFunctions(script)).join("\n");
const dir = temporaryDirectory("multi-task-relay-test");

const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

interface Delivery {
  id: string;
  action: string;
  merged: boolean;
  head: string;
  before?: string;
  after?: string;
}

interface State {
  state: string;
  merged: boolean;
  head?: string;
}

const stops: (() => void)[] = [];
afterEach(() => {
  for (const stop of stops.splice(0)) stop();
});

function detail({ state, merged, head = "abc" }: State): Record<string, unknown> {
  return {
    number: 7,
    state,
    merged,
    merged_at: merged ? "2026-12-22T00:00:00Z" : null,
    merged_by: merged ? { login: "merger" } : null,
    user: { login: "author" },
    head: { ref: "legion/MTX-1-task", sha: head },
  };
}

function listed(at: State): Record<string, unknown> {
  const { merged: _merged, merged_by: _mergedBy, ...item } = detail(at);
  return item;
}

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
  let unchanged = 0;
  let reads = 0;
  const waiters: (() => void)[] = [];
  const changed = () => {
    for (const wake of waiters.splice(0)) wake();
  };
  const answers = [...statuses];
  const listener = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    async fetch(request) {
      const url = new URL(request.url);
      if (url.pathname === "/list") {
        lists++;
        if (url.searchParams.has("unchanged")) unchanged++;
        changed();
        return new Response(null, { status: 204 });
      }
      if (url.pathname === "/read") {
        reads++;
        changed();
        return new Response(null, { status: 204 });
      }
      const body = (await request.json()) as {
        action: string;
        before?: string;
        after?: string;
        pull_request: { merged: boolean; head: { sha: string } };
      };
      got.push({
        id: request.headers.get("X-GitHub-Delivery") ?? "",
        action: body.action,
        merged: body.pull_request.merged,
        head: body.pull_request.head.sha,
        ...(body.before === undefined ? {} : { before: body.before }),
        ...(body.after === undefined ? {} : { after: body.after }),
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
  etag=$(cat "${pulls}/etag")
  for arg; do
    [ "$arg" != "If-None-Match: $etag" ] || {
      curl -s -o /dev/null -X POST "http://127.0.0.1:${listener.port}/list?unchanged=1"
      printf 'HTTP/2.0 304 Not Modified\\r\\n\\r\\n'; exit 1
    }
  done
  curl -s -o /dev/null -X POST "http://127.0.0.1:${listener.port}/list"
  printf 'HTTP/2.0 200 OK\\r\\nEtag: %s\\r\\n\\r\\n' "$etag"
  jq -c '[.]' "${pulls}/list.json" ;;
*"pulls/7"*)
  curl -s -o /dev/null -X POST "http://127.0.0.1:${listener.port}/read"
  cat "${pulls}/7.json" ;;
*) printf '{"full_name":"o/r"}\\n' ;;
esac
`,
    { mode: 0o755 }
  );
  let version = 0;
  const touch = () => writeFileSync(join(pulls, "etag"), `"v${++version}"`);
  const showDetail = (at: State) =>
    writeFileSync(join(pulls, "7.json"), JSON.stringify(detail(at)));
  const showList = (at: State) => {
    writeFileSync(join(pulls, "list.json"), JSON.stringify(listed(at)));
    touch();
  };
  const show = (at: State) => {
    showDetail(at);
    showList(at);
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
  const settled = async () => {
    const read = lists;
    await when(() => lists >= read + 2);
  };
  return {
    got,
    unchanged: () => unchanged,
    reads: () => reads,
    show,
    showDetail,
    showList,
    start,
    touch,
    when,
    settled,
  };
}

test("a change the listener does not answer 2xx is sent again under the same delivery id, and then marked seen", async () => {
  const r = run([503]);
  r.show({ state: "closed", merged: false });
  r.start();
  await r.when(() => r.got.length >= 2);
  r.touch();
  await r.settled();
  expect(r.got).toHaveLength(2);
  expect(r.got[0]?.id).toMatch(uuid);
  expect(r.got[1]?.id).toBe(r.got[0]?.id ?? "");
  expect(r.got.map((each) => [each.action, each.merged])).toEqual([
    ["closed", false],
    ["closed", false],
  ]);
}, 90_000);

test("a merge at the head of an unmerged close the listener took but did not answer 2xx is a delivery of its own", async () => {
  const r = run([503]);
  r.show({ state: "closed", merged: false });
  r.start();
  await r.when(() => r.got.length >= 1);
  r.show({ state: "closed", merged: true });
  await r.when(() => r.got.some((each) => each.merged));
  const merged = r.got.find((each) => each.merged);
  expect(merged?.action).toBe("closed");
  expect(r.got[0]?.id).toMatch(uuid);
  expect(merged?.id).toMatch(uuid);
  expect(merged?.id).not.toBe(r.got[0]?.id ?? "");
}, 90_000);

test("a merge at the head of an unmerged close the listener answered 2xx is sent as a closed of its own", async () => {
  const r = run([]);
  r.show({ state: "closed", merged: false });
  r.start();
  await r.when(() => r.got.length >= 1);
  r.show({ state: "closed", merged: true });
  await r.settled();
  expect(r.got.map((each) => [each.action, each.merged])).toEqual([
    ["closed", false],
    ["closed", true],
  ]);
  expect(r.got[1]?.id).toMatch(uuid);
  expect(r.got[1]?.id).not.toBe(r.got[0]?.id ?? "");
}, 90_000);

test("a reopen after a close the listener took but did not answer 2xx is sent as reopened, under an id of its own", async () => {
  const r = run([200, 503]);
  r.show({ state: "open", merged: false });
  r.start();
  await r.when(() => r.got.length >= 1);
  r.show({ state: "closed", merged: false });
  await r.when(() => r.got.length >= 2);
  r.show({ state: "open", merged: false });
  await r.settled();
  expect(r.got.map((each) => each.action)).toEqual(["opened", "closed", "reopened"]);
  for (const each of r.got) expect(each.id).toMatch(uuid);
  expect(new Set(r.got.map((each) => each.id)).size).toBe(3);
}, 90_000);

test("a change is judged, sent and recorded as the single read answers it, when the list shows an older state", async () => {
  const r = run([]);
  r.show({ state: "open", merged: false, head: "a1" });
  r.start();
  await r.when(() => r.got.length >= 1);
  r.showDetail({ state: "closed", merged: true, head: "c3" });
  r.showList({ state: "open", merged: false, head: "b2" });
  await r.when(() => r.got.length >= 2);
  r.showList({ state: "closed", merged: true, head: "c3" });
  await r.settled();
  expect(r.got.map((each) => [each.action, each.merged, each.head])).toEqual([
    ["opened", false, "a1"],
    ["closed", true, "c3"],
  ]);
}, 90_000);

test("a change the list shows before the single read answers it is sent once the single read catches up", async () => {
  const r = run([]);
  r.show({ state: "open", merged: false, head: "a1" });
  r.start();
  await r.when(() => r.got.length >= 1);
  r.showList({ state: "closed", merged: true, head: "c3" });
  await r.settled();
  r.showDetail({ state: "closed", merged: true, head: "c3" });
  await r.when(() => r.got.length >= 2);
  const before = r.unchanged();
  await r.settled();
  expect(r.unchanged()).toBeGreaterThan(before);
  expect(r.got.map((each) => [each.action, each.merged, each.head])).toEqual([
    ["opened", false, "a1"],
    ["closed", true, "c3"],
  ]);
}, 90_000);

for (const [field, broken] of [
  ["state", { state: "", merged: false, head: "c3" }],
  ["head", { state: "closed", merged: false, head: "" }],
] as const) {
  test(`a single read with an empty ${field} is not sent, and the change is sent once a read answers it`, async () => {
    const r = run([]);
    r.show({ state: "open", merged: false, head: "a1" });
    r.start();
    await r.when(() => r.got.length >= 1);
    const read = r.reads();
    r.showDetail(broken);
    r.showList({ state: "closed", merged: false, head: "c3" });
    await r.when(() => r.reads() > read);
    await r.settled();
    expect(r.got).toHaveLength(1);
    r.showDetail({ state: "closed", merged: false, head: "c3" });
    await r.when(() => r.got.length >= 2);
    await r.settled();
    expect(r.got.map((each) => [each.action, each.head])).toEqual([
      ["opened", "a1"],
      ["closed", "c3"],
    ]);
  }, 90_000);
}

test("a list ahead of a single read at a middle state sends the middle state and then the list's", async () => {
  const r = run([]);
  r.show({ state: "open", merged: false, head: "a1" });
  r.start();
  await r.when(() => r.got.length >= 1);
  r.showDetail({ state: "closed", merged: false, head: "a1" });
  r.showList({ state: "closed", merged: true, head: "a1" });
  await r.when(() => r.got.length >= 2);
  r.showDetail({ state: "closed", merged: true, head: "a1" });
  await r.settled();
  expect(r.got.map((each) => [each.action, each.merged])).toEqual([
    ["opened", false],
    ["closed", false],
    ["closed", true],
  ]);
}, 90_000);

test("a synchronize names as before the head the relay last sent, answered 2xx or not", async () => {
  const r = run([200, 503]);
  r.show({ state: "open", merged: false, head: "a1" });
  r.start();
  await r.when(() => r.got.length >= 1);
  r.show({ state: "open", merged: false, head: "b2" });
  await r.when(() => r.got.length >= 2);
  r.show({ state: "open", merged: false, head: "c3" });
  await r.settled();
  expect(r.got.map((each) => [each.action, each.before, each.after])).toEqual([
    ["opened", undefined, undefined],
    ["synchronize", "a1", "b2"],
    ["synchronize", "b2", "c3"],
  ]);
  expect(new Set(r.got.map((each) => each.id)).size).toBe(3);
}, 90_000);

test("a closed pull request seen at a new head is sent as closed", async () => {
  const r = run([]);
  r.show({ state: "closed", merged: false, head: "a1" });
  r.start();
  await r.when(() => r.got.length >= 1);
  r.show({ state: "closed", merged: false, head: "b2" });
  await r.settled();
  expect(r.got.map((each) => [each.action, each.before])).toEqual([
    ["closed", undefined],
    ["closed", undefined],
  ]);
}, 90_000);
