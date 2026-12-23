import { afterEach, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "./script-functions";

// multi-task-release.sh's stand-in for GitHub's webhook delivery (github_relay), run alone against
// a stand-in gh, which answers the run's pull request list with an ETag and the pull request whole
// from files a row writes, and a stand-in listener, which answers each delivery with the next
// status of a row's list and records what it got. The stand-in gh also tells the listener of each
// read of the list, whether it answered 304, and each single read of the pull request, so a row
// waits on the relay's own reads, never on a guessed duration.
const script = join(import.meta.dir, "..", "multi-task-release.sh");
const relay = ["relay_sign", "relay_post", "github_relay"].map(scriptFunctions(script)).join("\n");
const dir = temporaryDirectory("multi-task-relay-test");

// A delivery id the relay makes: a random (version 4) UUID, so each change's id is new.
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
}, 200_000);

// The pull request of the run's project as GitHub's single read answers it.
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

// The same pull request as GitHub's list answers it: a list item carries merged_at and no merged
// or merged_by.
function listed(at: State): Record<string, unknown> {
  const { merged: _merged, merged_by: _mergedBy, ...item } = detail(at);
  return item;
}

// run serves the listener, answering `statuses` in turn (200 once they run out), and returns its
// records: the deliveries (`got`), the list reads answered 304 (`unchanged()`) and the single reads
// (`reads()`); show(), which makes gh answer the pull request in a new state under a new ETag;
// showList() and showDetail(), which change only the list (under a new ETag) or only the single
// read; touch(), which gives the list a new ETag with the pull request as it was; start(), which
// starts the relay; when(), which resolves once a condition on the records holds; and settled(),
// which waits for two more reads of the list.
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
  // unchanged counts the reads of the list the stand-in answered 304: the relay asked with the
  // list's current ETag.
  let unchanged = 0;
  // reads counts the relay's single reads of the pull request.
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
  // settled waits for two more reads of the list, so whatever the relay would send for what it
  // shows has been sent.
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
  // The list read whole again, under a new ETag, sends nothing more: the pull request is seen.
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
  // Reopened and merged at the same head before the next poll: the list shows closed again.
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
  // Reopened and merged at the same head before the next poll: the list shows closed again.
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
  // Reopened before the next poll: the list shows the pull request as it was first delivered.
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
  // The list shows the pull request open at a head of its own while the single read already
  // answers its merge at another.
  r.showDetail({ state: "closed", merged: true, head: "c3" });
  r.showList({ state: "open", merged: false, head: "b2" });
  await r.when(() => r.got.length >= 2);
  // The list catches up: the merge it now shows is the one already sent.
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
  // The list already shows the merge while the single read still answers the open pull request
  // the listener has.
  r.showList({ state: "closed", merged: true, head: "c3" });
  await r.settled();
  // The single read catches up; the list, and so its ETag, stays as it was.
  r.showDetail({ state: "closed", merged: true, head: "c3" });
  await r.when(() => r.got.length >= 2);
  // Both reads agree now, so the relay asks with the list's ETag again.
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
    // The relay has read the broken answer, and the poll that read it has ended.
    await r.when(() => r.reads() > read);
    await r.settled();
    // Nothing went out for the broken answer.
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
  // The list shows the merge while the single read answers an unmerged close.
  r.showDetail({ state: "closed", merged: false, head: "a1" });
  r.showList({ state: "closed", merged: true, head: "a1" });
  await r.when(() => r.got.length >= 2);
  // The single read catches up; the list stays as it was.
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
  // A new head before the next poll: the listener may have taken b2's delivery though it did not
  // answer 2xx, so the next delivery goes from b2, under an id of its own.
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
  // Reopened, pushed to and closed again before the next poll: GitHub moves a closed pull
  // request's head only through a reopen, so the listener must hear of the close at the new head.
  r.show({ state: "closed", merged: false, head: "b2" });
  await r.settled();
  expect(r.got.map((each) => [each.action, each.before])).toEqual([
    ["closed", undefined],
    ["closed", undefined],
  ]);
}, 90_000);
