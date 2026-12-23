import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readdir, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import type { SessionAnswer } from "@legion/contracts";
import { renderSessionAnswers } from "@legion/envoy-client/session-answers";
import type { Request } from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  answer,
  carriesList,
  createSessionAnswersFixture,
  envoyExtension,
  expectPrefixes,
  FAILURE_MARKER,
  listsOf,
  logged,
  MINUTE,
  messagesOf,
  type Route,
  type Seen,
  type Step,
  sentList,
  textOf,
  UPDATE,
  withoutList,
} from "../test/session-answers-omp-fixture";

const { binary, dispose, runSession, skipped } = createSessionAnswersFixture();
afterEach(dispose);

/** This file as a timing driver names its rows, from the repository's root. A timed case hands
 * `observeAction` its own title, the full name the driver selects it by, and its `runSession`,
 * whose record it asserts on once the action's time is recorded. */
const THIS_FILE = "packages/pi-envoy/extensions/session-answers-copies-omp.test.ts";

test.skipIf(skipped)(
  "(l) two copies and an empty list: one answers request, and the request waits on that read alone",
  async () => {
    const ompBinary = binary();
    const session = await observeAction(
      {
        file: THIS_FILE,
        name: "(l) two copies and an empty list: one answers request, and the request waits on that read alone",
      },
      () =>
        runSession(
          ompBinary,
          [{ route: { kind: "list", items: [] } }, { prompt: "First question." }],
          { twoCopies: true }
        )
    );

    const [first, ...rest] = session.turns;
    if (first === undefined) throw new Error("no turn 1");
    expect(rest).toEqual([]);
    const openAsks = session.seen.filter((request) => request.path === "/api/v1/asks/open");
    expect(openAsks.filter((request) => request.index < first.index)).toHaveLength(2);
    expect(openAsks.filter((request) => request.index > first.index)).toHaveLength(1);
    expect(session.answers).toHaveLength(1);
    const read = session.answers[0] as Seen;
    expect(read.answeredAfter).toBeDefined();
    expect(first.index).toBeGreaterThanOrEqual(read.answeredAfter as number);
    expect(carriesList(first)).toBe(false);
    expect(session.waits.length).toBeGreaterThan(0);
    expect(session.waits.filter((wait) => wait.endedBy !== "answered")).toEqual([]);
  }
);

const mainEntry = process.env.LEGION_TEST_MAIN_PI_ENVOY_ENTRY;
if (mainEntry === undefined && !skipped) {
  console.log(
    "session-answers-copies-omp.test.ts: LEGION_TEST_MAIN_PI_ENVOY_ENTRY is unset, so the rows of two builds (t1-t5) do not run"
  );
}

const LEGACY_FROM_CACHE =
  "rebuilding an older extension copy's answers list from its exact matching local cache";
const LEGACY_FROM_READ = "no local cache matches the older extension copy's answers list";
const LEGACY_OMITTED = "envoy: an older answers list could not be rebuilt";

const CACHE_FAULT = `import { appendFile, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";

export default function cacheFault(pi) {
  let injected = false;
  pi.on("context", async (_event, context) => {
    const fault = process.env.CACHE_FAULT;
    if (injected || fault === undefined) return undefined;
    injected = true;
    const session = context.sessionManager.getSessionId();
    const wanted = String(process.env.DISPATCH_URL).replace(/\\/+$/, "");
    const state = globalThis[Symbol.for("legion.pi-envoy.session-answers.v4")];
    let url;
    let entry;
    for (const [key, value] of state?.sessions?.get(session) ?? []) {
      if (key.replace(/\\/+$/, "") === wanted) {
        url = key;
        entry = value;
      }
    }
    const stale =
      fault === "none"
        ? undefined
        : { ...JSON.parse(await Bun.file(fault).text()), dispatch_url: url ?? wanted };
    const found = entry?.cache !== undefined;
    if (entry !== undefined) entry.cache = stale;
    const stateRoot =
      process.env.DISPATCH_STATE_DIR ||
      join(process.env.XDG_STATE_HOME || join(process.env.HOME, ".local", "state"), "dispatch");
    const file = join(stateRoot, "sessions", session, "answers.json");
    if (stale === undefined) await rm(file, { force: true });
    else await writeFile(file, JSON.stringify(stale));
    const fact = { session, url, found, fault: stale === undefined ? "removed" : "replaced", file };
    await appendFile(process.env.CACHE_FAULT_RECORD, JSON.stringify(fact) + "\\n");
    return undefined;
  });
}
`;

function sendTo(
  text: string,
  minutesAgo: number,
  targeted: boolean
): SessionAnswer & { readonly targeted?: true } {
  return {
    kind: "message",
    relation: "sent_you_a_message",
    id: randomUUID(),
    at: new Date(Date.now() - minutesAgo * MINUTE).toISOString(),
    author: { kind: "user", id: "alice" },
    text,
    owner: null,
    ref: null,
    href: "/agents/session-answers-omp/live",
    ...(targeted ? { targeted: true as const } : {}),
  };
}

function commentOn(text: string, minutesAgo: number): SessionAnswer {
  const id = randomUUID();
  return {
    kind: "comment",
    relation: "commented_on_an_issue",
    id,
    at: new Date(Date.now() - minutesAgo * MINUTE).toISOString(),
    author: { kind: "user", id: "bob" },
    text,
    owner: { issue: { key: "LEGION-1", title: "The work" } },
    ref: `dispatch://LEGION-1/comment/${id}`,
    href: `/issues/LEGION-1/comments/${id}`,
  };
}

const faultDirectory = temporaryDirectories("session-answers-fault");

async function twoBuilds(
  fault?:
    | "none"
    | { readonly read_at: string; readonly total: number; readonly items: readonly SessionAnswer[] }
): Promise<{
  readonly entries: string[];
  readonly env: Record<string, string>;
  readonly record: string;
}> {
  if (mainEntry === undefined) throw new Error("LEGION_TEST_MAIN_PI_ENVOY_ENTRY is unset");
  const directory = faultDirectory();
  const record = path.join(directory, "fault.jsonl");
  if (fault === undefined) return { entries: [mainEntry, envoyExtension], env: {}, record };
  const extension = path.join(directory, "cache-fault.ts");
  await writeFile(extension, CACHE_FAULT);
  let named = "none";
  if (fault !== "none") {
    named = path.join(directory, "stale-cache.json");
    await writeFile(named, JSON.stringify(fault));
  }
  return {
    entries: [mainEntry, extension, envoyExtension],
    env: { CACHE_FAULT: named, CACHE_FAULT_RECORD: record },
    record,
  };
}

function cachedOf(text: string): { readonly readAt: string; readonly reason: string } {
  const match = /^As read at (\S+); this read failed: (.+)\.$/m.exec(text);
  if (match?.[1] === undefined || match[2] === undefined) {
    throw new Error(`not a cached list:\n${text}`);
  }
  return { readAt: match[1], reason: match[2] };
}

async function faultInjected(record: string): Promise<Record<string, unknown>> {
  const lines = (await readFile(record, "utf8")).split("\n").filter((line) => line !== "");
  expect(lines, "the cache fault's record").toHaveLength(1);
  return JSON.parse(lines[0] as string) as Record<string, unknown>;
}

async function expectMainListHeld(sessions: string, marker: string): Promise<void> {
  const files = (await readdir(sessions, { recursive: true }))
    .filter((file) => file.endsWith(".jsonl"))
    .map((file) => path.join(sessions, file));
  const entries = (await Promise.all(files.map((file) => readFile(file, "utf8"))))
    .flatMap((text) => text.split("\n"))
    .filter((line) => line.trim() !== "")
    .map((line) => JSON.parse(line) as Record<string, unknown>);
  const placed = entries.filter(
    (entry) => entry.type === "custom" && entry.customType === "envoy-answers-sent"
  );
  expect(
    JSON.stringify(placed[0] ?? null).includes(marker),
    "the first list the session recorded placing, the build of main's, holds the Send"
  ).toBe(true);
}

function untilTaken(send: SessionAnswer, route?: Route): Step[] {
  return [
    { prompt: "First question." },
    { prompt: "Second question, the Send still untaken." },
    ...(route === undefined ? [] : [{ route }]),
    { take: { id: send.id, body: send.text } },
    { prompt: "After the take." },
  ];
}

function expectTwoBuildRequests(
  turns: readonly Request[],
  marker: string,
  expected: string[][]
): void {
  expect(turns).toHaveLength(4);
  for (const turn of turns.slice(0, 2)) {
    expect(JSON.stringify(messagesOf(turn))).not.toContain(marker);
  }
  expect(textOf(withoutList(turns[2] as Request).at(-1))).toContain(marker);
  expect(
    turns.map((turn) => listsOf(turn).map(({ text }) => text)),
    "the answers messages of each request, in order"
  ).toEqual(expected);
  expectPrefixes(turns);
}

async function legacyPaths(home: string): Promise<string[]> {
  return (await logged(home, "older extension copy's answers list")).map((line) => {
    if (line.includes(LEGACY_FROM_CACHE)) return "cache";
    if (line.includes(LEGACY_FROM_READ)) return "read";
    throw new Error(`a log line names neither path for an older copy's list: ${line}`);
  });
}

// If this test fails because it is brittle, delete it.
test.skipIf(skipped || mainEntry === undefined)(
  "(t1) two builds: main's list holding an untaken targeted Send is rebuilt from the cache that renders it exactly, the Send left out and every other item kept, on each request until the take",
  async () => {
    const marker = `FIFTH-${randomUUID().slice(0, 8)}`;
    const send = sendTo(marker, 1, true);
    const kept = [answer("ask_t1", "Keep this answer.", 2), commentOn("Keep this comment.", 3)];
    const builds = await twoBuilds();
    const session = await runSession(
      binary(),
      [{ route: { kind: "list", items: [send, ...kept] } }, ...untilTaken(send)],
      { entries: builds.entries }
    );
    await expectMainListHeld(session.sessions, marker);
    const now = Date.now();
    const untaken = sentList(renderSessionAnswers(kept, { now }).text);
    const taken = `${renderSessionAnswers([send], { now }).text}\n${UPDATE}`;
    expectTwoBuildRequests(session.turns, marker, [
      [untaken],
      [untaken],
      [untaken],
      [untaken, taken],
    ]);
    expect(await legacyPaths(session.home)).toEqual(["cache", "cache"]);
  }
);

// If this test fails because it is brittle, delete it.
test.skipIf(skipped || mainEntry === undefined)(
  "(t2) two builds: main's list from a cache whose items carry no targeted field keeps main's bytes on every request",
  async () => {
    const marker = `FIFTH-${randomUUID().slice(0, 8)}`;
    const send = sendTo(marker, 1, false);
    const items = [
      send,
      answer("ask_t2", "Keep this answer.", 2),
      commentOn("Keep this comment.", 3),
    ];
    const builds = await twoBuilds();
    const session = await runSession(
      binary(),
      [{ route: { kind: "list", items } }, ...untilTaken(send)],
      { entries: builds.entries }
    );
    await expectMainListHeld(session.sessions, marker);
    const list = sentList(renderSessionAnswers(items, { now: Date.now() }).text);
    expect(session.turns).toHaveLength(4);
    expect(textOf(withoutList(session.turns[2] as Request).at(-1))).toContain(marker);
    expect(session.turns.map((turn) => listsOf(turn).map(({ text }) => text))).toEqual([
      [list],
      [list],
      [list],
      [list],
    ]);
    expectPrefixes(session.turns);
    expect(await legacyPaths(session.home)).toEqual(["cache"]);
  }
);

// If this test fails because it is brittle, delete it.
test.skipIf(skipped || mainEntry === undefined)(
  "(t3) two builds, the cache taken away by an injected fault: this build's own read answers, the Send left out and every other item kept, on each request until the take",
  async () => {
    const marker = `FIFTH-${randomUUID().slice(0, 8)}`;
    const send = sendTo(marker, 1, true);
    const kept = [answer("ask_t3", "Keep this answer.", 2), commentOn("Keep this comment.", 3)];
    const builds = await twoBuilds("none");
    const session = await runSession(
      binary(),
      [{ route: { kind: "list", items: [send, ...kept] } }, ...untilTaken(send)],
      { entries: builds.entries, env: builds.env }
    );
    await expectMainListHeld(session.sessions, marker);
    expect(await faultInjected(builds.record)).toMatchObject({ found: true, fault: "removed" });
    const [first] = session.turns;
    if (first === undefined) throw new Error("no turn 1");
    expect((session.answers[1] as Seen).index).toBeLessThan(first.index);
    const now = Date.now();
    const untaken = sentList(renderSessionAnswers(kept, { now }).text);
    const taken = `${renderSessionAnswers([send], { now }).text}\n${UPDATE}`;
    expectTwoBuildRequests(session.turns, marker, [
      [untaken],
      [untaken],
      [untaken],
      [untaken, taken],
    ]);
    expect(await legacyPaths(session.home)).toEqual(["read", "cache"]);
  }
);

// If this test fails because it is brittle, delete it.
test.skipIf(skipped || mainEntry === undefined)(
  "(t4) two builds, a stale cache put in place by an injected fault and this build's read failing: the rule acts on the stale cache's items by id, the Send left out, on each request until the take",
  async () => {
    const marker = `FIFTH-${randomUUID().slice(0, 8)}`;
    const send = sendTo(marker, 1, true);
    const answered = answer("ask_t4", "Keep this answer.", 2);
    const current = commentOn("The comment as Dispatch reads it now.", 3);
    const staleComment = commentOn(
      `STALE-${randomUUID().slice(0, 8)}: the comment as read before.`,
      3
    );
    const stale = {
      read_at: new Date(Date.now() - 2 * MINUTE).toISOString(),
      total: 3,
      items: [send, answered, staleComment],
    };
    const builds = await twoBuilds(stale);
    const listed = { kind: "list", items: [send, answered, current] } as const;
    const session = await runSession(
      binary(),
      [
        { route: { kind: "each", routes: [listed, { kind: "error", status: 503 }] } },
        ...untilTaken(send, listed),
      ],
      { entries: builds.entries, env: builds.env }
    );
    await expectMainListHeld(session.sessions, marker);
    expect(await faultInjected(builds.record)).toMatchObject({ found: true, fault: "replaced" });
    const [first] = session.turns;
    if (first === undefined) throw new Error("no turn 1");
    const cached = cachedOf(listsOf(first)[0]?.text ?? "");
    expect(cached.readAt).toBe(stale.read_at);
    const now = Date.now();
    const staleList = sentList(
      renderSessionAnswers([answered, staleComment], { now, cached }).text
    );
    const untaken = `${renderSessionAnswers([current], { now }).text}\n${UPDATE}\nItems no longer in the latest read: ${staleComment.ref}.`;
    const taken = `${renderSessionAnswers([send], { now }).text}\n${UPDATE}`;
    expectTwoBuildRequests(session.turns, marker, [
      [staleList],
      [staleList],
      [staleList, untaken],
      [staleList, untaken, taken],
    ]);
    expect(await legacyPaths(session.home)).toEqual(["read", "cache", "cache", "cache"]);
    expect(await logged(session.home, LEGACY_OMITTED)).toEqual([]);
  }
);

// If this test fails because it is brittle, delete it.
test.skipIf(skipped || mainEntry === undefined)(
  "(t5) two builds, the cache taken away by an injected fault and this build's read failing: the request carries the failure line, not main's list, and the session is told once",
  async () => {
    const marker = `FIFTH-${randomUUID().slice(0, 8)}`;
    const send = sendTo(marker, 1, true);
    const kept = answer("ask_t5", "Keep this answer.", 2);
    const listed = { kind: "list", items: [send, kept] } as const;
    const builds = await twoBuilds("none");
    const session = await runSession(
      binary(),
      [
        { route: { kind: "each", routes: [listed, { kind: "error", status: 503 }] } },
        ...untilTaken(send, listed),
      ],
      { entries: builds.entries, env: builds.env }
    );
    await expectMainListHeld(session.sessions, marker);
    expect(await faultInjected(builds.record)).toMatchObject({ found: true, fault: "removed" });
    const [first] = session.turns;
    if (first === undefined) throw new Error("no turn 1");
    const failure = listsOf(first)[0]?.text ?? "";
    expect(failure).toStartWith(FAILURE_MARKER);
    const now = Date.now();
    const untaken = sentList(renderSessionAnswers([kept], { now }).text);
    const taken = `${renderSessionAnswers([send], { now }).text}\n${UPDATE}`;
    expectTwoBuildRequests(session.turns, marker, [
      [failure],
      [failure],
      [failure, untaken],
      [failure, untaken, taken],
    ]);
    expect(await legacyPaths(session.home)).toEqual(["read", "cache", "cache"]);
    expect(await logged(session.home, LEGACY_OMITTED)).toHaveLength(1);
  }
);
