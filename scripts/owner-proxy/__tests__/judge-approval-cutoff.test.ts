import { expect, test } from "bun:test";
import { mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { approvalArrival } from "../../../skills/owner-proxy/scripts/lib/approval-arrival.ts";
import {
  dispatchReadBody,
  recordDispatchCut,
  requireDispatchCut,
} from "../../../skills/owner-proxy/scripts/lib/dispatch-ask.ts";
import { readScopedEvents } from "../../../skills/owner-proxy/scripts/lib/dispatch-scoped-events.ts";
import {
  type DispatchItem,
  describeDispatchItem,
  dispatchArgument,
  dispatchFacts,
  UnreadableDispatchFact,
} from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";

const project = "EXAMPLE";
const issue = `${project}-12`;
const askId = "843b4aec-2804-42a5-9459-c60603000001";
const otherAskId = "843b4aec-2804-42a5-9459-c60603000002";
const specId = "843b4aec-2804-42a5-9459-c60603000003";
const verificationId = "843b4aec-2804-42a5-9459-c60603000004";
const askPath = `/api/v2/asks/${askId}`;
const issueAskRef = `dispatch://${issue}/ask/${askId}`;
const actor = { kind: "session", id: "review-session" };
const question = "Approve spec.md and verification.md? The author recommends the new queue.";
const opened = "2026-04-01T01:00:00Z";
const edited = "2026-04-01T02:00:00Z";
const earlierHandBack = "2026-04-01T03:00:00Z";
const handedBack = "2026-04-01T05:00:00.123456Z";
const later = "2026-04-01T07:00:00Z";
const spec = { artifact_id: specId, name: "spec.md", version: 2, requested_version: 2 };
const verification = {
  artifact_id: verificationId,
  name: "verification.md",
  version: 3,
  requested_version: 3,
};

test("a verified cutoff from another transport binds the exact response body", () => {
  const path = `/api/v2/artifacts/${specId}?include=text,blocks`;
  const body = { as_of: handedBack, blocks: [] };
  expect(() => requireDispatchCut(body, handedBack, path)).toThrow("no matching cutoff receipt");
  expect(() => recordDispatchCut(body, "invalid timestamp")).toThrow("invalid cutoff receipt");
  recordDispatchCut(body, "2026-04-01T05:00:00.123456+00:00");
  expect(() => requireDispatchCut(body, handedBack, path)).not.toThrow();
  expect(() => requireDispatchCut({ ...body }, handedBack, path)).toThrow(
    "no matching cutoff receipt"
  );
  expect(() => requireDispatchCut(body, "2026-04-01T05:00:00.123455Z", path)).toThrow(
    "no matching cutoff receipt"
  );
  expect(() => recordDispatchCut(body, later)).toThrow("conflicting cutoff receipts");
  expect(() => requireDispatchCut(body, handedBack, path)).not.toThrow();
});

test("a dated approval event page must attest its cut and match the requested issue", async () => {
  const path =
    "/api/v2/events?issue=EXAMPLE-12&sort=-id&types=ask.opened%2Cask.handed_back%2Cask.edited%2Cask.asked_of";
  const event = {
    id: 1001,
    seq: 1,
    issue_key: issue,
    artifact_id: null,
    type: "ask.opened",
    created_at: opened,
    payload: { id: askId, kind: "approval", approval: { documents: [spec] } },
  };
  for (const { cutoff, issueKey, error } of [
    { cutoff: undefined, issueKey: issue, error: "cutoff receipt" },
    { cutoff: later, issueKey: issue, error: "different cut" },
    { cutoff: opened, issueKey: "EXAMPLE-13", error: "event scope" },
    { cutoff: opened, issueKey: issue, error: undefined },
  ]) {
    const read = async (requested: string, foundCut?: string) => {
      expect(requested).toBe(path);
      expect(foundCut).toBe(opened);
      return dispatchReadBody(`${requested}&as_of=${encodeURIComponent(opened)}`, {
        code: 0,
        stdout: JSON.stringify({ items: [{ ...event, issue_key: issueKey }], next: null }),
        stderr: cutoff ? `Left out at ${cutoff}: nothing` : "",
        timedOut: false,
      });
    };
    const result = approvalArrival(["issue", issue], askId, [spec], read, opened);
    if (error) await expect(result).rejects.toThrow(error);
    else await expect(result).resolves.toEqual({ arrived: opened, request_seq: 1 });
  }
});

test("standalone refuses an off approval before reading its event history", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-off-approval-"));
  try {
    const cli = join(import.meta.dir, "../../../skills/owner-proxy/scripts/owner-proxy.ts");
    const config = join(directory, "config.json");
    const ledger = join(directory, "ledger.md");
    const ask = {
      id: askId,
      issue_key: issue,
      artifact_id: null,
      kind: "approval",
      author: actor,
      question,
      state: "open",
      created_at: opened,
      edited_at: null,
      asked_of_at: null,
      approval: { ...spec, documents: [spec] },
    };
    const events = {
      items: [{ id: 1001, seq: 1, type: "ask.opened", created_at: opened, payload: ask }],
      next: null,
    };
    await Promise.all([
      writeFile(
        config,
        JSON.stringify({
          owner: { email: "owner@example.org", github: "fixture-owner" },
          model: "fixture/model",
          ledger,
          report_to: "file:./notices.jsonl",
          kinds: {
            approvals: "shadow",
            questions: "shadow",
            code_owner_reviews: "off",
            deployments: "off",
          },
          projects: { [project]: { kinds: { approvals: "off" } } },
        })
      ),
      writeFile(
        join(directory, "dispatch"),
        `#!/bin/sh
printf '%s\\n' "$*" >> dispatch-reads
[ "$#" -eq 3 ] && [ "$1" = api ] && [ "$2" = --path ] || exit 77
case "$3" in
  '${askPath}') printf '%s\\n' '${JSON.stringify(ask)}' ;;
  '/api/v2/events?'*) printf '%s\\n' '${JSON.stringify(events)}' ;;
  *) exit 77 ;;
esac
`,
        { mode: 0o700 }
      ),
    ]);
    const args = ["judge", "--config", config, "--item", issueAskRef, "--ledger", ledger];
    const child = Bun.spawn([process.execPath, cli, ...args], {
      cwd: directory,
      env: {
        PATH: directory,
        XDG_STATE_HOME: join(directory, "state"),
        OWNER_PROXY_OMP: "/bin/false",
      },
      timeout: 4_000,
      stdout: "pipe",
      stderr: "pipe",
    });
    const [status, out, err] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect(status).toBe(1);
    expect(err).toBe("");
    expect(JSON.parse(out)).toEqual({ error: "This item is outside the running proxy's scope" });
    const reads = await readFile(join(directory, "dispatch-reads"), "utf8");
    expect(reads).toBe(`api --path ${askPath}\n`);
    expect(await Bun.file(ledger).exists()).toBe(false);
    expect(await readdir(directory)).not.toContain("state");
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

function observedAt(path: string, body: unknown, cut?: string) {
  if (cut === undefined || body === undefined) return body;
  const url = new URL(path, "http://dispatch.test");
  url.searchParams.set("as_of", cut);
  return dispatchReadBody(`${url.pathname}${url.search}`, {
    code: 0,
    stdout: JSON.stringify(body),
    stderr: `Left out at ${cut}: nothing`,
    timedOut: false,
  });
}

function eventPage<T extends { id: number; type: string; created_at: string }>(
  url: URL,
  events: T[],
  cut?: string
) {
  const before = Number(url.searchParams.get("before") ?? Infinity);
  const types = url.searchParams.get("types")?.split(",") ?? [];
  const limit = 200;
  expect(url.searchParams.get("sort")).toBe("-id");
  const sorted = events
    .filter(
      (event) =>
        event.id < before &&
        types.includes(event.type) &&
        (cut === undefined || event.created_at <= cut)
    )
    .sort((a, b) => b.id - a.id);
  const items = sorted.slice(0, limit);
  const last = items.at(-1);
  if (last) url.searchParams.set("before", String(last.id));
  if (cut !== undefined) url.searchParams.set("as_of", cut);
  return observedAt(
    `${url.pathname}${url.search}`,
    {
      items,
      total: null,
      next: last && sorted.length > limit ? `${url.pathname}${url.search}` : null,
    },
    cut
  );
}

test.each([
  { state: "open", handOn: false },
  { state: "answered", handOn: false },
  { state: "open", handOn: true },
])(
  "a $state approval uses its last request and a microsecond cutoff after a hand-back, hand-on=$handOn",
  async ({ state, handOn }) => {
    const owner = { issue_key: issue, artifact_id: null };
    const ask = {
      ...owner,
      id: askId,
      kind: "approval",
      author: actor,
      question,
      state,
      created_at: opened,
      edited_at: edited,
      asked_of_at: handOn ? handedBack : null,
      approval: { ...spec, documents: [spec, verification] },
    };
    const requested = (
      seq: number,
      type: string,
      at: string,
      documents = [spec, verification],
      id = askId
    ) => ({
      ...owner,
      id: seq + 1000,
      project,
      seq,
      type,
      actor,
      notify: false,
      created_at: at,
      payload: {
        ...ask,
        id,
        state: type === "ask.answered" ? "answered" : "open",
        approval: { ...documents[0], documents },
      },
    });
    const events = [
      requested(1, "ask.opened", opened, [{ ...spec, version: 1, requested_version: 1 }]),
      requested(2, "ask.edited", edited, [spec, { ...verification, requested_version: 2 }]),
      requested(3, "ask.handed_back", earlierHandBack),
      requested(4, handOn ? "ask.asked_of" : "ask.handed_back", handedBack, [verification, spec]),
      requested(5, "ask.handed_back", later, [spec, verification], otherAskId),
      requested(6, "ask.edited", later, [spec, { ...verification, requested_version: 2 }]),
      requested(7, "ask.handed_back", later, [
        spec,
        { ...verification, version: 4, requested_version: 4 },
      ]),
      requested(8, "ask.handed_back", later, [spec]),
      requested(9, "ask.edited", later, [spec, { ...verification, version: 4 }]),
    ];
    if (state === "answered") events.push(requested(10, "ask.answered", later));
    const log = [
      ...events,
      ...Array.from({ length: 200 }, (_, index) =>
        requested(index + 11, "ask.edited", handedBack, [spec, verification], otherAskId)
      ),
    ];
    const comments = [
      {
        id: "eligible",
        created_at: "2026-04-01T05:00:00.123455Z",
        author: { id: "owner" },
        body: "Use the existing queue.",
      },
      {
        id: "same-instant",
        created_at: handedBack,
        author: { id: "owner" },
        body: "The request was just handed back.",
      },
      {
        id: "subsequent",
        created_at: "2026-04-01T05:00:00.123457Z",
        author: { id: "owner" },
        body: "Change the queue.",
      },
    ];
    let commentsCut: string | undefined;
    const get = async (path: string, cut?: string) => {
      const url = new URL(path, "http://dispatch.test");
      if (url.pathname === "/api/v2/events" && url.searchParams.get("issue") === issue) {
        return eventPage(url, log, cut);
      }
      if (path === askPath) return { ...ask, ref: issueAskRef };
      if (path === `/api/v2/issues/${issue}`)
        return observedAt(
          path,
          {
            key: issue,
            title: cut && cut < handedBack ? "Approve the queue policy" : "Later issue title",
          },
          cut
        );
      if (path === `/api/v2/comments?issue=${issue}`) {
        commentsCut = cut;
        const items = comments
          .filter((comment) => cut === undefined || comment.created_at <= cut)
          .map((comment) => ({ ...comment, issue_key: issue, artifact_id: null }));
        return observedAt(path, { items, total: items.length, next: null }, cut);
      }
      if (cut === handedBack) {
        if (path === `/api/v2/artifacts/${specId}/versions/2`)
          return observedAt(path, { number: 2, markdown: "The proposed queue policy." }, cut);
        if (path === `/api/v2/artifacts/${verificationId}/versions/3`)
          return observedAt(
            path,
            { number: 3, markdown: "The verification for the queue policy." },
            cut
          );
      }
      throw new Error(`Unexpected read ${path}`);
    };
    const work = await describeDispatchItem(issueAskRef, get);
    const facts = await dispatchFacts(work, "owner", get);
    expect(facts.cannotRead).toBeUndefined();
    expect({ commentsCut, links: facts.evidence.map(({ link }) => link) }).toEqual({
      commentsCut: "2026-04-01T05:00:00.123455Z",
      links: [
        `dispatch://${issue}`,
        `dispatch://${issue}/artifact/${specId}@v2`,
        `dispatch://${issue}/artifact/${verificationId}@v3`,
        `dispatch://${issue}/comment/eligible`,
      ],
    });
    expect(facts.evidence[0]?.text).toContain("Approve the queue policy");
    expect(work.arrived).toBe(handedBack);
    expect(JSON.stringify(facts)).not.toContain("The author recommends the new queue.");
    expect(await dispatchArgument(work, get)).toBe(question);
  }
);

test("a project document uses its original request from a legacy single-document event", async () => {
  const owner = { issue_key: null, artifact_id: specId };
  const ask = {
    ...owner,
    id: askId,
    kind: "approval",
    author: actor,
    question: "Approve spec.md?",
    state: "open",
    created_at: opened,
    edited_at: null,
    asked_of_at: null,
    approval: { ...spec, documents: [spec] },
  };
  const event = {
    ...owner,
    id: 1001,
    project,
    seq: 1,
    type: "ask.opened",
    actor,
    notify: false,
    created_at: opened,
    payload: {
      ...ask,
      approval: { artifact_id: specId, name: "spec.md", version: 2 },
    },
  };
  const ref = `dispatch://${project}/artifact/spec-md/ask/${askId}`;
  const get = async (path: string, cut?: string, documentProject = project) => {
    const url = new URL(path, "http://dispatch.test");
    const documentPath = `/api/v2/artifacts/${specId}`;
    if (url.pathname === "/api/v2/events" && url.searchParams.get("artifact") === specId) {
      return eventPage(url, [event], cut);
    }
    if (path === askPath)
      return cut === opened
        ? {
            ...event.payload,
            ref,
            approval: { ...event.payload.approval, requested_version: 0, documents: null },
          }
        : { ...ask, ref, question: "Approve the current queue policy?", edited_at: edited };
    if (path === documentPath)
      return observedAt(
        path,
        {
          id: specId,
          issue_key: null,
          project: documentProject,
          name: "spec.md",
          slug: "spec-md",
        },
        cut
      );
    if (path === `${documentPath}/versions/2` && cut === opened)
      return observedAt(path, { number: 2, markdown: "The project queue policy." }, cut);
    if (
      path === `/api/v2/comments?artifact=${specId}` &&
      cut &&
      Date.parse(cut) < Date.parse(opened)
    )
      return observedAt(path, { items: [], total: 0, next: null }, cut);
    throw new Error(`Unexpected read ${path}`);
  };
  const work = await describeDispatchItem(ref, get);
  expect(await dispatchFacts(work, "owner", get)).toEqual({
    subject: "Should every document in the approval request be approved? spec.md",
    evidence: [
      { link: `dispatch://${project}/artifact/${specId}@v2`, text: "The project queue policy." },
    ],
  });
  expect(await dispatchArgument(work, get)).toBe("Approve spec.md?");
  await expect(describeDispatchItem(ref, (path, cut) => get(path, cut, "OTHER"))).rejects.toThrow(
    "Dispatch returned an ask other than the requested item"
  );
});

const datedWork: DispatchItem = {
  id: askId,
  issue,
  project,
  item: issueAskRef,
  kind: "approvals",
  arrived: handedBack,
  revision: { documents: [{ artifact_id: specId, version: 2 }] },
  request_seq: 42,
  documents: [spec],
};
const datedAsk = {
  id: askId,
  ref: issueAskRef,
  issue_key: issue,
  created_at: opened,
  kind: "approval",
  approval: { ...spec, documents: [spec] },
};

function datedRequestEvent(seq: number, created_at: string) {
  return {
    id: 1000 + seq,
    seq,
    issue_key: issue,
    artifact_id: null,
    project,
    type: "ask.handed_back",
    actor,
    notify: false,
    created_at,
    payload: datedAsk,
  };
}

function readDatedApproval(page: unknown, wording: string | undefined) {
  const eventCuts: (string | undefined)[] = [];
  const get = async (path: string, cut?: string) => {
    if (path === askPath) {
      expect(cut).toBe(handedBack);
      return wording === undefined ? datedAsk : { ...datedAsk, question: wording };
    }
    const url = new URL(path, "http://dispatch.test");
    expect(url.pathname).toBe("/api/v2/events");
    expect(url.searchParams.get("issue")).toBe(issue);
    eventCuts.push(cut);
    return observedAt(path, page, cut);
  };
  return { get, eventCuts };
}

test.each([
  ["no event", []],
  ["the same documents at a different sequence", [datedRequestEvent(41, handedBack)]],
  [
    "a newer sequence at the same time and with the same documents",
    [datedRequestEvent(43, handedBack), datedRequestEvent(42, handedBack)],
  ],
  [
    "the same documents and sequence at a different time",
    [datedRequestEvent(42, "2026-04-01T05:00:00.123455Z")],
  ],
  [
    "the same time and sequence for a different document set",
    [
      {
        ...datedRequestEvent(42, handedBack),
        payload: { ...datedAsk, approval: { ...verification, documents: [verification] } },
      },
    ],
  ],
  ["only a subsequent request with the same documents", [datedRequestEvent(43, later)]],
])("approval event binding refuses %s", async (_label, events) => {
  const { get } = readDatedApproval({ items: events, total: null, next: null }, question);
  await expect(dispatchArgument(datedWork, get)).rejects.toBeInstanceOf(UnreadableDispatchFact);
});

test("approval event binding refuses an unreadable event page", async () => {
  const { get } = readDatedApproval(undefined, question);
  await expect(dispatchArgument(datedWork, get)).rejects.toBeInstanceOf(UnreadableDispatchFact);
});

test("approval event binding refuses a continuation at a different cut", async () => {
  const query = new URLSearchParams({
    issue,
    sort: "-id",
    types: "ask.opened,ask.handed_back,ask.edited,ask.asked_of",
    before: "1041",
    as_of: later,
  });
  const { get, eventCuts } = readDatedApproval(
    {
      items: [datedRequestEvent(41, earlierHandBack)],
      total: null,
      next: `/api/v2/events?${query}`,
    },
    question
  );
  await expect(dispatchArgument(datedWork, get)).rejects.toThrow("changed its scope or cut");
  expect(eventCuts).toEqual([handedBack]);
});

test.each([
  "exact",
  "missing receipt",
  "wrong sequence",
  "skipped sequence",
  "other artifact",
] as const)("an inherited cutoff across scoped event pages requires %s", async (condition) => {
  const firstPath = `/api/v2/events?artifact=${specId}&sort=id&limit=1&after_seq=41`;
  const { pathname, searchParams: nextQuery } = new URL(firstPath, "http://dispatch.test");
  nextQuery.set("after_seq", condition === "skipped sequence" ? "43" : "42");
  nextQuery.set("as_of", handedBack);
  const next = `${pathname}?${nextQuery}`;
  const row = { ...datedRequestEvent(42, opened), issue_key: null, artifact_id: specId };
  const paths: string[] = [];
  const read = async (path: string) => {
    paths.push(path);
    if (path === firstPath) return observedAt(path, { items: [row], next }, handedBack);
    if (path !== next) throw new Error(`Unexpected read ${path}`);
    const items = [
      {
        ...row,
        id: row.id + 1,
        seq: condition === "wrong sequence" ? 42 : 43,
        artifact_id: condition === "other artifact" ? verificationId : specId,
      },
    ];
    return observedAt(
      path,
      { items, next: null },
      condition === "missing receipt" ? undefined : handedBack
    );
  };
  const events = Array.fromAsync(
    readScopedEvents(read, { artifact: specId }, { limit: 1, afterSeq: 41 })
  );
  if (condition === "exact")
    await expect(events).resolves.toMatchObject([{ seq: 42 }, { seq: 43 }]);
  else await expect(events).rejects.toBeInstanceOf(UnreadableDispatchFact);
  expect(paths).toEqual(condition === "skipped sequence" ? [firstPath] : [firstPath, next]);
});

test.each(["advance", "repeat", "wrong scope"] as const)(
  "a dated scoped event page with no visible rows can %s",
  async (condition) => {
    const path = `/api/v2/events?issue=${issue}&sort=-id&as_of=${encodeURIComponent(handedBack)}`;
    const next = `${path}&before=1043`;
    const paths: string[] = [];
    const read = async (url: string) => {
      paths.push(url);
      if (url === path) {
        const cursor = condition === "wrong scope" ? next.replace(issue, "EXAMPLE-99") : next;
        return observedAt(url, { items: [], next: cursor }, handedBack);
      }
      expect(url).toBe(next);
      const body =
        condition === "repeat"
          ? { items: [], next }
          : { items: [datedRequestEvent(42, handedBack)], next: null };
      return observedAt(url, body, handedBack);
    };
    const events = Array.fromAsync(
      readScopedEvents(read, { issue }, { at: handedBack, descending: true })
    );
    if (condition === "advance") await expect(events).resolves.toMatchObject([{ seq: 42 }]);
    else await expect(events).rejects.toBeInstanceOf(UnreadableDispatchFact);
    expect(paths).toEqual(condition === "wrong scope" ? [path] : [path, next]);
  }
);

test("approval event binding requires the sequence on the judged work", async () => {
  const { get } = readDatedApproval(
    { items: [datedRequestEvent(42, handedBack)], total: null, next: null },
    question
  );
  await expect(
    dispatchArgument({ ...datedWork, request_seq: undefined }, get)
  ).rejects.toBeInstanceOf(UnreadableDispatchFact);
});

test("approval event binding keeps the exact request when Dispatch excludes a later request", async () => {
  const events = [datedRequestEvent(43, later), datedRequestEvent(42, handedBack)];
  const { get, eventCuts } = readDatedApproval(
    { items: events.filter((event) => event.created_at <= handedBack), total: null, next: null },
    question
  );
  await expect(dispatchArgument(datedWork, get)).resolves.toBe(question);
  expect(eventCuts).toEqual([handedBack]);
});

test("approval event binding refuses an attested page with a later event", async () => {
  const { get } = readDatedApproval(
    { items: [datedRequestEvent(43, later), datedRequestEvent(42, handedBack)], next: null },
    question
  );
  await expect(dispatchArgument(datedWork, get)).rejects.toBeInstanceOf(UnreadableDispatchFact);
});

test("the dated approval argument refuses missing or blank wording", async () => {
  const page = { items: [datedRequestEvent(42, handedBack)], total: null, next: null };
  for (const missing of [undefined, " \t"]) {
    const { get } = readDatedApproval(page, missing);
    await expect(dispatchArgument(datedWork, get)).rejects.toThrow("has no readable wording");
  }
});
