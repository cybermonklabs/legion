import { expect, test } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import type { WorkItem } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { dispatchReadBody } from "../../../skills/owner-proxy/scripts/lib/dispatch-ask.ts";
import { writeDispatchPackets } from "../../../skills/owner-proxy/scripts/lib/dispatch-packets.ts";
import { prepareDispatchPackets } from "../../../skills/owner-proxy/scripts/lib/prepare-dispatch-packets.ts";

function eventPageAt(path: string, page: unknown, cut?: string) {
  if (cut === undefined) return page;
  return dispatchReadBody(path, {
    code: 0,
    stdout: JSON.stringify(page),
    stderr: `Left out at ${cut}: nothing`,
    timedOut: false,
  });
}

async function expectUnreadablePacket(
  preparing: Promise<string>,
  work: Pick<
    WorkItem,
    "kind" | "item" | "project" | "revision" | "arrived" | "revision_arrived" | "request_seq"
  >,
  evidenceAt: string,
  reason: string
) {
  const dir = await preparing;
  try {
    const binding = {
      kind: work.kind,
      item: work.item,
      project: work.project,
      revision: work.revision,
      arrived: work.revision_arrived ?? work.arrived,
      ...(work.request_seq !== undefined && { request_seq: work.request_seq }),
    };
    expect(await Bun.file(join(dir, "facts.json")).json()).toMatchObject({
      item: { ...binding, evidence_at: evidenceAt },
      facts: { cannotRead: expect.stringContaining(reason), evidence: [] },
      withheld: [],
    });
    expect(await Bun.file(join(dir, "argument.json")).json()).toMatchObject({
      binding,
      argument: "",
      option_labels: [],
      entries: [],
    });
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

test("keeps the asked-for recommendation and the asker's later comment out of the first packet", async () => {
  const root = await mkdtemp(join(tmpdir(), "owner-proxy-packets-"));
  const item = {
    kind: "questions" as const,
    item: "dispatch://EXAMPLE-12/ask/ask-id",
    id: "ask-id",
    issue: "EXAMPLE-12",
    project: "EXAMPLE",
    revision: 1,
    arrived: "2026-04-01T01:00:00.123456Z",
    documents: [],
  };
  const dir = await writeDispatchPackets(
    root,
    item,
    {
      subject: "Which launch setting?",
      evidence: [{ link: "dispatch://EXAMPLE-12", text: "A known fact" }],
    },
    {
      id: "ask-id",
      question: "Which launch setting?\nRecommendation: control-argument",
      author: { id: "asker" },
      multiple: true,
      options: [
        { id: "option-id", label: "Apply exactly", description: "control-recommendation" },
        { id: "option-without-description", label: "Keep the current setting" },
      ],
    },
    [
      {
        id: "comment-id",
        ask_id: "ask-id",
        at: "2026-04-01T01:00:00.123457Z",
        author: { id: "asker" },
        body: "control-comment",
      },
      {
        id: "at-arrival",
        ask_id: "ask-id",
        at: "2026-04-01T01:00:00.123456Z",
        author: { id: "asker" },
        body: "At the same instant.",
      },
      {
        id: "earlier",
        ask_id: "ask-id",
        at: "2026-04-01T01:00:00.123455Z",
        author: { id: "asker" },
        body: "Before arrival.",
      },
      {
        id: "other",
        ask_id: "a-different-ask",
        at: "2026-04-01T01:03:00Z",
        author: { id: "asker" },
        body: "other-item",
      },
    ]
  );
  const factsText = await readFile(join(dir, "facts.json"), "utf8");
  const argumentText = await readFile(join(dir, "argument.json"), "utf8");
  const facts = JSON.parse(factsText);
  expect(facts.facts.subject).toBe("Which launch setting?");
  expect(facts.withheld.map(({ id }: { id: string }) => id)).toEqual([
    "ask-id",
    "option-id",
    "option-without-description",
    "comment-id",
  ]);
  for (const marker of ["control-argument", "control-recommendation", "control-comment"]) {
    expect(factsText).not.toContain(marker);
    expect(argumentText).toContain(marker);
  }
  expect(JSON.parse(argumentText)).toMatchObject({
    option_labels: ["Apply exactly", "Keep the current setting"],
    multiple: true,
    allowedActions: ["answer"],
    argument: expect.stringContaining("Apply exactly: control-recommendation"),
  });
  expect(argumentText).toContain("Keep the current setting");
  expect(factsText).not.toContain("Apply exactly");
  expect(factsText).not.toContain("Keep the current setting");
  expect(facts).not.toHaveProperty("multiple");
  expect(argumentText).not.toContain("other-item");
  expect(argumentText).not.toContain("At the same instant.");
  expect(argumentText).not.toContain("Before arrival.");
});

function projectDocumentFixture({ missingReceipt = false, editDuringRead = false } = {}) {
  const artifact = "843b4aec-2804-42a5-9459-c60603000003";
  const ask = "843b4aec-2804-42a5-9459-c60603000001";
  const item = `dispatch://EXAMPLE/artifact/${artifact}/ask/${ask}`;
  const at = "2026-04-01T01:00:00Z";
  const cutoff = "2026-04-01T00:59:59.999999Z";
  const owner = "ada@example.com";
  const asker = { kind: "user", id: "writer" };
  const documentPath = `/api/v2/artifacts/${artifact}`;
  const commentsPath = `/api/v2/comments?artifact=${artifact}`;
  const commentScope = { artifact_id: artifact, issue_key: null, ask_id: null, reply_to: null };
  const paths: string[] = [];
  const verifiedCuts: string[] = [];
  let moved = false;
  const config = { path: `fixture:${crypto.randomUUID()}`, owner: { email: owner } } as ProxyConfig;
  const work = {
    kind: "questions",
    item,
    project: "EXAMPLE",
    mode: "shadow",
    revision: null,
    arrived: at,
    free_at: at,
    entry_id: "found",
    reason: "new",
  } as const;
  const read = async (_config: ProxyConfig, path: string, asOf?: string) => {
    paths.push(path);
    const { pathname, searchParams } = new URL(path, "http://fixture");
    expect(searchParams.get("as_of")).toBe(asOf ?? null);
    searchParams.delete("as_of");
    const route = searchParams.size ? `${pathname}?${searchParams}` : pathname;
    if (asOf === cutoff) {
      verifiedCuts.push(route);
      if (missingReceipt) return undefined;
    }
    switch (route) {
      case `/api/v2/asks/${ask}`:
        if (asOf !== undefined) expect(asOf).toBe(at);
        return {
          id: ask,
          artifact_id: artifact,
          issue_key: null,
          kind: "question",
          created_at: at,
          ...(moved && { edited_at: "2026-04-01T01:10:00Z" }),
          question: "Publish the project notes?\nRecommendation: withhold",
          options: [
            {
              label: asOf === at ? "Publish the dated notes" : "Unrelated current option",
              description: asOf === at ? "Use the preserved original." : "Current description.",
            },
          ],
          author: asker,
        };
      case documentPath:
        return {
          id: artifact,
          project: "EXAMPLE",
          issue_key: null,
          name: "notes.md",
          slug: "notes",
          session_id: null,
          latest_version: 2,
        };
      case `${documentPath}/versions/2`:
        expect(asOf).toBe(cutoff);
        return { number: 2, markdown: "A fixture markdown fact." };
      case commentsPath: {
        if (asOf !== undefined) {
          expect(asOf).toBe(cutoff);
          if (editDuringRead) moved = true;
        }
        const items = asOf
          ? [
              {
                ...commentScope,
                id: "early",
                created_at: cutoff,
                author: { kind: "user", id: owner },
                body: "An earlier owner fact.",
              },
            ]
          : [
              {
                ...commentScope,
                id: "late",
                created_at: "2026-04-01T01:10:00Z",
                author: { kind: "user", id: owner },
                body: "A later owner comment.",
              },
              {
                ...commentScope,
                id: "late-asker",
                ask_id: ask,
                created_at: "2026-04-01T01:10:00Z",
                author: asker,
                body: "A later asker argument.",
              },
            ];
        return { items, total: items.length, next: null };
      }
      default:
        throw new Error(`unexpected ${path}`);
    }
  };
  return {
    config,
    work,
    read,
    paths,
    verifiedCuts,
    ask,
    at,
    cutoff,
    documentPath,
    commentsPath,
    wasEdited: () => moved,
  };
}

test("prepares a project-document question from the scoped row and its document comments", async () => {
  const { config, work, read, paths, verifiedCuts, ask, at, cutoff, documentPath, commentsPath } =
    projectDocumentFixture();
  const dir = await prepareDispatchPackets(work, config, read);
  const facts = await readFile(join(dir, "facts.json"), "utf8");
  const argument = await readFile(join(dir, "argument.json"), "utf8");
  expect(paths).toContain(commentsPath);
  expect(paths).toContain(`/api/v2/asks/${ask}?as_of=${encodeURIComponent(at)}`);
  expect(paths).toContain(`${documentPath}?as_of=${encodeURIComponent(cutoff)}`);
  expect(paths).toContain(`${commentsPath}&as_of=${encodeURIComponent(cutoff)}`);
  expect(verifiedCuts).toEqual([documentPath, `${documentPath}/versions/2`, commentsPath]);
  expect(JSON.parse(facts).item.evidence_at).toBe(cutoff);
  expect(facts).toContain("A fixture markdown fact.");
  expect(facts).toContain("An earlier owner fact.");
  expect(facts).not.toContain("A later owner comment.");
  expect(facts).not.toContain("A later asker argument.");
  expect(facts).not.toContain("Recommendation: withhold");
  expect(argument).toContain("Recommendation: withhold");
  expect(argument).toContain("A later asker argument.");
  expect(JSON.parse(argument)).toMatchObject({
    option_labels: ["Publish the dated notes"],
    multiple: false,
    allowedActions: ["answer"],
    argument: expect.stringContaining("Publish the dated notes: Use the preserved original."),
  });
  expect(argument).not.toContain("Unrelated current option");
  expect(facts).not.toContain("Publish the dated notes");
  await rm(dir, { recursive: true, force: true });
});

test("seals an unreadable packet when Dispatch does not confirm the bounded evidence cutoff", async () => {
  const { config, work, read, cutoff, documentPath, verifiedCuts } = projectDocumentFixture({
    missingReceipt: true,
  });
  await expectUnreadablePacket(
    prepareDispatchPackets(work, config, read),
    work,
    cutoff,
    `Dispatch did not confirm the evidence cutoff for ${documentPath}`
  );
  expect(verifiedCuts).toEqual([documentPath]);
});

test("seals an unreadable packet for the queued revision when the opening read sees another revision", async () => {
  const { config, work, read, cutoff } = projectDocumentFixture();
  const stale = { ...work, revision: "2026-04-01T01:01:00Z" };
  await expectUnreadablePacket(
    prepareDispatchPackets(stale, config, read),
    stale,
    cutoff,
    "revision moved before judgement"
  );
});

test("seals an unreadable packet for the queued revision when the closing read sees another revision", async () => {
  const { config, work, read, cutoff, wasEdited } = projectDocumentFixture({
    editDuringRead: true,
  });
  await expectUnreadablePacket(
    prepareDispatchPackets(work, config, read),
    work,
    cutoff,
    "revision moved while preparing judgement packets"
  );
  expect(wasEdited()).toBe(true);
});

test("seals the exact queued approval when its opening read stays unavailable", async () => {
  const id = "843b4aec-2804-42a5-9459-c60603000001";
  const artifact = "843b4aec-2804-42a5-9459-c60603000003";
  const path = `/api/v2/asks/${id}`;
  const work = {
    kind: "approvals",
    item: `dispatch://OUTAGE-1/ask/${id}`,
    project: "OUTAGE",
    mode: "shadow",
    revision: { documents: [{ artifact_id: artifact, version: 4 }] },
    arrived: "2026-04-01T01:00:00.123456Z",
    revision_arrived: "2026-04-01T01:00:00.123457Z",
    request_seq: 7,
    free_at: "2026-04-01T01:02:00.000Z",
    entry_id: "found",
    reason: "changed",
  } satisfies WorkItem;
  const config = { owner: { email: "outage-fixture@example.com" } } as ProxyConfig;
  const read = async (_config: ProxyConfig, request: string) => {
    expect(request).toBe(path);
    throw new Error("Dispatch returned 502");
  };
  const prepare = (at: string) => prepareDispatchPackets(work, config, read, () => new Date(at));
  const first = "2026-04-01T01:03:00.000Z";
  const last = "2026-04-01T01:33:00.000Z";
  await expect(prepare(first)).rejects.toThrow("Dispatch returned 502");
  const packet = await prepare(last);
  try {
    const binding = {
      kind: work.kind,
      item: work.item,
      project: work.project,
      revision: work.revision,
      arrived: work.revision_arrived,
      request_seq: 7,
    };
    expect(JSON.parse(await readFile(join(packet, "facts.json"), "utf8"))).toMatchObject({
      item: { ...binding, evidence_at: work.arrived },
      facts: {
        cannotRead: `The required read ${path} has failed since ${first}, most recently at ${last}.`,
        evidence: [],
      },
      withheld: [],
    });
    expect(JSON.parse(await readFile(join(packet, "argument.json"), "utf8"))).toMatchObject({
      binding,
      argument: "",
      option_labels: [],
      allowedActions: ["approve", "request_changes"],
    });
  } finally {
    await rm(packet, { recursive: true, force: true });
  }
});

test.each([
  ["approval", undefined],
  ["approval", " \n"],
  ["question", undefined],
] as const)("records unreadable dated %s wording in its sealed facts", async (kind, wording) => {
  const issue = "EXAMPLE-12";
  const id = "843b4aec-2804-42a5-9459-c60603000001";
  const artifact = "843b4aec-2804-42a5-9459-c60603000003";
  const opened = "2026-04-01T01:00:00.000001Z";
  const arrival = "2026-04-01T01:00:00.000002Z";
  const document = { artifact_id: artifact, name: "notes.md", version: 2, requested_version: 2 };
  const approval = kind === "approval";
  const path = `/api/v2/asks/${id}`;
  const events = `/api/v2/events?issue=${issue}&sort=-id&types=ask.opened%2Cask.handed_back%2Cask.edited%2Cask.asked_of`;
  const work = {
    kind: approval ? "approvals" : "questions",
    item: `dispatch://${issue}/ask/${id}`,
    project: "EXAMPLE",
    mode: "shadow",
    revision: approval ? { documents: [{ artifact_id: artifact, version: 2 }] } : arrival,
    arrived: opened,
    revision_arrived: arrival,
    ...(approval && { request_seq: 42 }),
    free_at: opened,
    entry_id: "found",
    reason: "new",
  } satisfies WorkItem;
  const config = { owner: { email: "owner@example.com" } } as ProxyConfig;
  const reads: string[] = [];
  const read = async (_config: ProxyConfig, request: string, cut?: string) => {
    reads.push(request);
    const { pathname, searchParams } = new URL(request, "http://fixture");
    if (cut !== undefined) {
      expect(cut).toBe(arrival);
      expect(searchParams.get("as_of")).toBe(arrival);
    }
    const row = {
      id,
      issue_key: issue,
      artifact_id: null,
      kind,
      state: "open",
      created_at: opened,
      edited_at: approval ? null : arrival,
      question: cut === undefined ? "Unrelated current wording." : wording,
      options: [{ id: "option", label: "Other text", description: "An unrelated option." }],
      ...(approval && { approval: { ...document, documents: [document] } }),
    };
    if (approval && pathname === "/api/v2/events") {
      expect(request).toBe(
        cut === undefined ? events : `${events}&as_of=${encodeURIComponent(cut)}`
      );
      const page = {
        items: [
          {
            id: 1042,
            type: "ask.handed_back",
            seq: 42,
            issue_key: issue,
            artifact_id: null,
            created_at: arrival,
            payload: row,
          },
        ],
        next: null,
      };
      return eventPageAt(request, page, cut);
    }
    expect(pathname).toBe(path);
    return row;
  };
  const packet = await prepareDispatchPackets(work, config, read);
  try {
    const initial = JSON.parse(await readFile(join(packet, "facts.json"), "utf8"));
    expect(initial).toMatchObject({
      item: {
        kind: work.kind,
        project: work.project,
        item: work.item,
        arrived: arrival,
        revision: work.revision,
        evidence_at: opened,
        ...(approval && { request_seq: 42 }),
      },
      facts: {
        cannotRead: `The dated Dispatch ${kind} has no readable wording at ${arrival}`,
        evidence: [],
      },
      withheld: [],
    });
    const argument = await readFile(join(packet, "argument.json"), "utf8");
    expect(JSON.parse(argument)).toEqual({
      binding: {
        kind: work.kind,
        item: work.item,
        project: work.project,
        revision: work.revision,
        arrived: arrival,
        ...(approval && { request_seq: 42 }),
      },
      option_labels: [],
      ...(!approval && { multiple: false }),
      allowedActions: approval ? ["approve", "request_changes"] : ["answer"],
      argument: "",
      entries: [],
      omitted: 0,
    });
    expect(JSON.stringify(initial) + argument).not.toContain("Unrelated current wording.");
    expect(JSON.stringify(initial) + argument).not.toContain("An unrelated option.");
    const datedAsk = `${path}?as_of=${encodeURIComponent(arrival)}`;
    expect(reads).toEqual(
      approval
        ? [path, events, datedAsk, `${events}&as_of=${encodeURIComponent(arrival)}`]
        : [path, datedAsk]
    );
  } finally {
    await rm(packet, { recursive: true, force: true });
  }
});

function renewedApprovalFixture(
  mode: "stable" | "move" | "dated-old" | "partial" | "missing-history" = "stable"
) {
  const issue = "EXAMPLE-12";
  const id = "843b4aec-2804-42a5-9459-c60603000001";
  const artifact = "843b4aec-2804-42a5-9459-c60603000003";
  const opened = "2026-04-01T01:00:00.000001Z";
  const renewed = "2026-04-01T01:00:00.000002Z";
  const document = { artifact_id: artifact, name: "notes.md", version: 2, requested_version: 2 };
  const work = {
    kind: "approvals",
    item: `dispatch://${issue}/ask/${id}`,
    project: "EXAMPLE",
    mode: "shadow",
    revision: { documents: [{ artifact_id: artifact, version: 2 }] },
    arrived: opened,
    revision_arrived: renewed,
    request_seq: 42,
    free_at: opened,
    entry_id: "found-after-handback",
    reason: "changed",
  } satisfies WorkItem;
  const config = {
    path: `fixture:${crypto.randomUUID()}`,
    owner: { email: "owner@example.com" },
  } as ProxyConfig;
  const row = {
    id,
    issue_key: issue,
    artifact_id: null,
    kind: "approval",
    state: "open",
    created_at: opened,
    question: "Approve the unchanged notes?",
    approval: { ...document, documents: [document] },
  };
  const eventCuts: (string | undefined)[] = [];
  let liveReads = 0;
  const read = async (_config: ProxyConfig, path: string, cut?: string) => {
    const { pathname, searchParams } = new URL(path, "http://fixture");
    if (cut !== undefined) expect(searchParams.get("as_of")).toBe(cut);
    switch (pathname) {
      case `/api/v2/asks/${id}`:
        if (cut === undefined) liveReads++;
        else expect(cut).toBe(renewed);
        return row;
      case "/api/v2/events": {
        expect(searchParams.get("issue")).toBe(issue);
        expect(searchParams.get("sort")).toBe("-id");
        expect(searchParams.get("types")).toBe(
          "ask.opened,ask.handed_back,ask.edited,ask.asked_of"
        );
        eventCuts.push(cut);
        if (mode === "missing-history") return { items: [], next: null };
        const sequence = cut
          ? mode === "dated-old"
            ? 41
            : 42
          : mode === "move" && liveReads > 1
            ? 43
            : 42;
        const page = {
          items: [
            {
              id: 1000 + sequence,
              seq: mode === "partial" ? 0 : sequence,
              type: "ask.handed_back",
              issue_key: issue,
              artifact_id: null,
              created_at: renewed,
              payload: row,
            },
          ],
          next: null,
        };
        return eventPageAt(path, page, cut);
      }
      case `/api/v2/issues/${issue}`:
        expect(cut).toBe(opened);
        return { key: issue, title: "The notes" };
      case "/api/v2/comments":
        expect(searchParams.get("issue")).toBe(issue);
        if (cut !== undefined) expect(cut).toBe(opened);
        return { items: [], total: 0, next: null };
      case `/api/v2/artifacts/${artifact}/versions/2`:
        expect(cut).toBe(renewed);
        return { number: 2, markdown: "The bound document version." };
      default:
        throw new Error(`Unexpected read ${path}`);
    }
  };
  return { work, config, read, opened, renewed, eventCuts, readCount: () => liveReads };
}

test("binds a renewed approval to the scoped request event for the same document version", async () => {
  const { work, config, read, opened, renewed, eventCuts, readCount } = renewedApprovalFixture();
  const packet = await prepareDispatchPackets(work, config, read);
  try {
    const facts = JSON.parse(await readFile(join(packet, "facts.json"), "utf8"));
    expect(facts.item).toMatchObject({
      revision: work.revision,
      arrived: renewed,
      request_seq: 42,
      evidence_at: opened,
    });
    expect(facts.facts.cannotRead).toBeUndefined();
    expect(readCount()).toBe(2);
    expect(eventCuts).toEqual([undefined, renewed, undefined]);
  } finally {
    await rm(packet, { recursive: true, force: true });
  }
});

test.each([
  ["move", "revision moved"],
  ["dated-old", "does not bind"],
  ["partial", "approval request event sequence is unreadable"],
  ["missing-history", "no approval request event for the named document versions"],
] as const)(
  "seals the queued approval when its scoped request evidence is %s",
  async (mode, reason) => {
    const { work, config, read, opened } = renewedApprovalFixture(mode);
    await expectUnreadablePacket(prepareDispatchPackets(work, config, read), work, opened, reason);
  }
);

async function withOwnerApprovalBroker(command: string, run: (log: string) => Promise<void>) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-approval-broker-"));
  const log = join(directory, "reads");
  const restore = captureEnvironment(["PATH", "DISPATCH_URL"]);
  try {
    await writeFile(
      join(directory, "agent-secrets"),
      `#!/bin/sh
[ "$1" = READER=DISPATCH_TOKEN ] || exit 91
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
[ "$1" = -- ] && [ "$2" = dispatch ] || exit 92
shift 2
[ "$#" -eq 5 ] && [ "$1" = api ] && [ "$2" = --expect-owner ] && [ "$3" = 'owner@example.org' ] && [ "$4" = --path ] || exit 93
printf '%s\\n' "$5" >> '${log}'
${command}
`,
      { mode: 0o700 }
    );
    process.env.PATH = `${directory}:${process.env.PATH}`;
    process.env.DISPATCH_URL = "http://127.0.0.1:1";
    await run(log);
  } finally {
    restore();
    await rm(directory, { force: true, recursive: true });
  }
}

const ownerApprovalArrival = "2026-12-29T09:00:00Z";
const ownerApprovalCut = "2026-12-29T09:01:02.123456Z";

test.each([
  ["accepts one exact receipt", [`Left out at ${ownerApprovalCut}: nothing`], undefined],
  ["rejects a missing receipt", [], "did not confirm the evidence cutoff"],
  [
    "rejects a receipt one microsecond off",
    ["Left out at 2026-12-29T09:01:02.123457Z: nothing"],
    "did not confirm the evidence cutoff",
  ],
  [
    "rejects two receipts",
    [
      `Left out at ${ownerApprovalCut}: nothing`,
      "Left out at 2026-12-29T09:01:02.123457Z: nothing",
    ],
    "did not confirm the evidence cutoff",
  ],
  [
    "rejects a repeated receipt at the same cut",
    [`Left out at ${ownerApprovalCut}: nothing`, `Left out at ${ownerApprovalCut}: nothing`],
    "did not confirm the evidence cutoff",
  ],
  [
    "rejects an omitted event payload even when JSON still has it",
    [`Left out at ${ownerApprovalCut}: /items/0/payload`],
    "Dispatch left out /items/*/payload",
  ],
] as const)("the owner approval packet %s", async (_, receipts, reason) => {
  const issue = "TEST-1";
  const id = "dd644a53-7d4d-44ed-bf53-6dee0a80bcd0";
  const artifact = "dd644a53-7d4d-44ed-bf53-6dee0a80bcd1";
  const document = { artifact_id: artifact, name: "notes.md", version: 2, requested_version: 2 };
  const work = {
    kind: "approvals",
    item: `dispatch://${issue}/ask/${id}`,
    project: "TEST",
    mode: "shadow",
    revision: { documents: [{ artifact_id: artifact, version: 2 }] },
    arrived: ownerApprovalArrival,
    revision_arrived: ownerApprovalCut,
    request_seq: 42,
    free_at: ownerApprovalCut,
    entry_id: "found-approval",
    reason: "changed",
  } satisfies WorkItem;
  const approval = {
    id,
    issue_key: issue,
    artifact_id: null,
    kind: "approval",
    state: "open",
    created_at: ownerApprovalArrival,
    question: "Approve the revised notes?",
    approval: { documents: [document] },
  };
  const eventPage = {
    items: [
      {
        id: 1001,
        seq: 42,
        issue_key: issue,
        artifact_id: null,
        type: "ask.handed_back",
        created_at: ownerApprovalCut,
        payload: approval,
      },
    ],
    next: null,
  };
  const approvalPath = `/api/v2/asks/${id}`;
  const eventsPath =
    "/api/v2/events?issue=TEST-1&sort=-id&types=ask.opened%2Cask.handed_back%2Cask.edited%2Cask.asked_of";
  const dated = encodeURIComponent(ownerApprovalCut);
  const before = "2026-12-29T09:01:02.123455Z";
  const prior = encodeURIComponent(before);
  const emptyComments = { items: [], total: 0, next: null };
  const text = "The exact version approved for consideration.";
  await withOwnerApprovalBroker(
    `case "$5" in
  '${approvalPath}') printf '%s\\n' '${JSON.stringify(approval)}' ;;
  '${approvalPath}?as_of=${dated}')
    printf '%s\\n' '${JSON.stringify(approval)}'
    printf '%s\\n' 'Left out at ${ownerApprovalCut}: nothing' >&2 ;;
  '${eventsPath}') printf '%s\\n' '${JSON.stringify(eventPage)}' ;;
  '${eventsPath}&as_of=${dated}')
    printf '%s\\n' '${JSON.stringify(eventPage)}'
    ${receipts.map((receipt) => `printf '%s\\n' '${receipt}' >&2`).join("\n    ")}
    ;;
  '/api/v2/issues/${issue}?as_of=${prior}')
    printf '%s\\n' '{"key":"TEST-1","title":"Notes"}'
    printf '%s\\n' 'Left out at ${before}: nothing' >&2 ;;
  '/api/v2/artifacts/${artifact}/versions/2?as_of=${dated}')
    printf '%s\\n' '${JSON.stringify({ number: 2, markdown: text })}'
    printf '%s\\n' 'Left out at ${ownerApprovalCut}: nothing' >&2 ;;
  '/api/v2/comments?issue=${issue}&as_of=${prior}')
    printf '%s\\n' '${JSON.stringify(emptyComments)}'
    printf '%s\\n' 'Left out at ${before}: nothing' >&2 ;;
  '/api/v2/comments?issue=${issue}') printf '%s\\n' '${JSON.stringify(emptyComments)}' ;;
  *) printf 'Unexpected Dispatch read %s\\n' "$5" >&2; exit 94 ;;
esac`,
    async (log) => {
      const packet = await prepareDispatchPackets(work, {
        path: log,
        owner: { email: "owner@example.org" },
        credentials: { dispatch: { read: "READER" }, grant_ttl: 60_000 },
      } as ProxyConfig);
      try {
        const paths = (await Bun.file(log).text()).trim().split("\n");
        expect(paths).toContain(`${eventsPath}&as_of=${dated}`);
        const sealed = await Bun.file(join(packet, "facts.json")).json();
        expect(sealed.item).toMatchObject({
          arrived: ownerApprovalCut,
          request_seq: 42,
          evidence_at: before,
        });
        if (reason === undefined) {
          expect(sealed.facts.cannotRead).toBeUndefined();
          expect(sealed.facts.evidence).toContainEqual({
            link: `dispatch://${issue}/artifact/${artifact}@v2`,
            text,
          });
        } else {
          expect(sealed.facts.cannotRead).toContain(reason);
          expect(sealed.facts.evidence).toEqual([]);
          expect(await Bun.file(join(packet, "argument.json")).json()).toMatchObject({
            argument: "",
            entries: [],
          });
        }
      } finally {
        await rm(packet, { force: true, recursive: true });
      }
    }
  );
});
