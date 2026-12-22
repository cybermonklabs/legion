import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readdir, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import type { SessionAnswer } from "@legion/contracts";
import { renderSessionAnswers } from "@legion/envoy-client/session-answers";
import type { Request } from "@legion/pi-shared/test/omp-harness";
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

// Two copies of this extension (a checkout's and an installed one, say) each run their own
// `context` handler on one request. When the first reads an empty list it appends nothing, so the
// second must still see that the request was decided, or it reads Dispatch again and the request
// waits on both reads. What the request waited on is read off the order of events: one answers
// request, answered before the Messages request arrived, and a request that carries no failure
// line, which a wait the deadline ended would have put on it.
test.skipIf(skipped)(
  "(l) two copies and an empty list: one answers request, and the request waits on that read alone",
  async () => {
    const session = await runSession(
      binary(),
      [{ route: { kind: "list", items: [] } }, { prompt: "First question." }],
      { twoCopies: true, warm: true }
    );

    const [first, ...rest] = session.turns;
    if (first === undefined) throw new Error("no turn 1");
    expect(rest).toEqual([]);
    // Both copies ran: each asked for the open asks as its turn started (before turn 1), while
    // the turn-end stale-ask check coordinated across copies to make one stop-time read (after).
    const openAsks = session.seen.filter((request) => request.path === "/api/v1/asks/open");
    expect(openAsks.filter((request) => request.index < first.index)).toHaveLength(2);
    expect(openAsks.filter((request) => request.index > first.index)).toHaveLength(1);
    expect(session.answers).toHaveLength(1);
    const read = session.answers[0] as Seen;
    expect(read.answeredAfter).toBeDefined();
    expect(first.index).toBeGreaterThanOrEqual(read.answeredAfter as number);
    expect(carriesList(first)).toBe(false);
    // By the session's own record (R4): every wait of both copies ended on the one read's answer,
    // so neither copy waited a deadline of its own.
    expect(session.waits.length).toBeGreaterThan(0);
    expect(session.waits.filter((wait) => wait.endedBy !== "answered")).toEqual([]);
  }
);

// Two builds of this plugin in one Oh My Pi, each run as the real module entry of a checkout of
// its own with its own installed modules, neither importing the other's: first
// `extensions/envoy.ts` of a checkout of main, which LEGION_TEST_MAIN_PI_ENVOY_ENTRY names, then
// this checkout's. The build of main runs its `context` handler first and places its list, which
// holds a person's Send targeted at the session that the session never takes (its frame never
// comes), whose words are a marker of their own, beside items that must stay. That list's
// record in the session file (`envoy-answers-sent`, which the build of main writes as it places
// it) shows it held the marker before this checkout's handler ran; what reached the model is the
// provider payload after both. This checkout's build rebuilds the older build's list from the
// local cache that renders it exactly, or, where none does, from its own bounded read, and logs
// which. Both builds read and write one cache, the process-wide state of
// `@legion/envoy-client/session-answers` and the session's `answers.json`, so in one process the
// cache always renders the older build's list exactly: the cases where none does inject that
// fault with a test-only extension between the two (`CACHE_FAULT`), which takes away this one
// session's cache for this one Dispatch URL, or puts a stale one in its place, and records what it
// did. A run without the variable does not run these rows.
const mainEntry = process.env.LEGION_TEST_MAIN_PI_ENVOY_ENTRY;
if (mainEntry === undefined && !skipped) {
  console.log(
    "session-answers-copies-omp.test.ts: LEGION_TEST_MAIN_PI_ENVOY_ENTRY is unset, so the rows of two builds (t1-t5) do not run"
  );
}

/** What this checkout's build logs for the path it rebuilt an older build's list by: the cache
 *  that renders the list exactly, or its own bounded read where none does; and that it left out an
 *  older list it could not rebuild, once per session. */
const LEGACY_FROM_CACHE =
  "rebuilding an older extension copy's answers list from its exact matching local cache";
const LEGACY_FROM_READ = "no local cache matches the older extension copy's answers list";
const LEGACY_OMITTED = "envoy: an older answers list could not be rebuilt";

/**
 * The test-only fault: an extension whose `context` handler runs between the two builds', once,
 * on the session's first request, and takes away (`CACHE_FAULT=none`) or replaces with the stale
 * cache the file `CACHE_FAULT` names the read cache of this session for this Dispatch URL, in the
 * process-wide state both builds share and in the session's own `answers.json`, then records what
 * it did in `CACHE_FAULT_RECORD`. It returns no messages, so the request is the older build's, and
 * it writes no other entry of the state, no session file and no take record, and imports neither
 * build.
 */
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

/** A person's Send to the session, `minutesAgo` minutes ago, whose words are `text`: with
 *  `targeted`, the field the head route sets on a message the session's own delivery reached;
 *  without, as a Dispatch released before the field serves it. */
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

/** A person's comment on an issue that reaches the session, `minutesAgo` minutes ago. */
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

/** The directory of a two-build row's cache fault and its record, one per row. */
const faultDirectory = temporaryDirectories("session-answers-fault");

/**
 * The extension entries of a session of two builds: main's, then `CACHE_FAULT` where `fault`
 * names one (`none`, or a stale cache's items), then this checkout's; and the environment and the
 * record file of that fault.
 */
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

/** A cached list's read time and the reason its header gives, from the header's second line. */
function cachedOf(text: string): { readonly readAt: string; readonly reason: string } {
  const match = /^As read at (\S+); this read failed: (.+)\.$/m.exec(text);
  if (match?.[1] === undefined || match[2] === undefined) {
    throw new Error(`not a cached list:\n${text}`);
  }
  return { readAt: match[1], reason: match[2] };
}

/** What the fault recorded it did, once. */
async function faultInjected(record: string): Promise<Record<string, unknown>> {
  const lines = (await readFile(record, "utf8")).split("\n").filter((line) => line !== "");
  expect(lines, "the cache fault's record").toHaveLength(1);
  return JSON.parse(lines[0] as string) as Record<string, unknown>;
}

/** Checks that the build of main placed its list first and that it held `marker`: the session file
 *  holds that build's record of the list it placed (`envoy-answers-sent`), written before this
 *  checkout's handler ran, with the marker in its blocks. */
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

/** The steps of a two-build row after its route: a request before the session takes the person's
 *  Send `send`, a second with the Send still untaken, the take (`TAKER`: a typed turn tagged with
 *  the Send's id, which the take's own request carries as its new input), and a request after it.
 *  With `route`, the answers route changes to it before the take. */
function untilTaken(send: SessionAnswer, route?: Route): Step[] {
  return [
    { prompt: "First question." },
    { prompt: "Second question, the Send still untaken." },
    ...(route === undefined ? [] : [{ route }]),
    { take: { id: send.id, body: send.text } },
    { prompt: "After the take." },
  ];
}

/**
 * Checks a two-build session's four requests (`untilTaken`): the Send's words `marker` are in
 * neither request before the take, and the take's request carries them as its newest message
 * that is no answers message; each request's answers messages are `expected`, in order, and no
 * others, which are the lists main's own rule appends over this build's reads with the gated
 * messages left out, each where it first went and none twice; and each request begins with every
 * message of the one before it (`expectPrefixes`).
 */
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

/** The path this checkout's build logged for each older build's list that ended a request, in
 *  order: `cache` (LEGACY_FROM_CACHE) or `read` (LEGACY_FROM_READ). */
async function legacyPaths(home: string): Promise<string[]> {
  return (await logged(home, "older extension copy's answers list")).map((line) => {
    if (line.includes(LEGACY_FROM_CACHE)) return "cache";
    if (line.includes(LEGACY_FROM_READ)) return "read";
    throw new Error(`a log line names neither path for an older copy's list: ${line}`);
  });
}

// In each row below, the build of main places its list on the first request, and the newest list
// this build records lacks the Send main's read still holds, so main appends its list again on
// the second request, which this build takes off too; after the take, this build's own list holds
// the Send, and main appends nothing more.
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
    // The item carries no targeted field, so the list holds it, as main's does, before the take
    // too: only the take's own request, whose turn is no list, is checked for the words.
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
    // The build of main's read, then this build's own, both before the first request.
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

test.skipIf(skipped || mainEntry === undefined)(
  "(t4) two builds, a stale cache put in place by an injected fault and this build's read failing: the rule acts on the stale cache's items by id, the Send left out, on each request until the take",
  async () => {
    const marker = `FIFTH-${randomUUID().slice(0, 8)}`;
    const send = sendTo(marker, 1, true);
    const answered = answer("ask_t4", "Keep this answer.", 2);
    const current = commentOn("The comment as Dispatch reads it now.", 3);
    // The stale cache differs from the route's list in one controlled item, so it renders no
    // list main's build placed, while it is still a structured list the fallback can use.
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
        // Main's read answers, and every read after it fails, until the route answers again
        // before the take.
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
        // Main's read answers, and every read after it fails, until the route answers again
        // before the take.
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
