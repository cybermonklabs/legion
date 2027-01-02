import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { dispatchReadBody } from "../../../skills/owner-proxy/scripts/lib/dispatch-ask.ts";
import { JudgeReadHttpAnswer } from "../../../skills/owner-proxy/scripts/lib/judge-read-failures.ts";
import { readJudgeSpecGuidance } from "../../../skills/owner-proxy/scripts/lib/judge-spec-guidance.ts";
import {
  encodePublicLearningOption,
  encodePublicLearningProposal,
  readPublicLearnedSpecVersion,
} from "../../../skills/owner-proxy/scripts/lib/learning-public-receipt.ts";
import { learningAnswerHistory } from "../../../skills/owner-proxy/scripts/lib/learning-public-receipt-ask.ts";
import { publicLearningProposalRef } from "../../../skills/owner-proxy/scripts/lib/learning-public-receipt-format.ts";
import { readVisibleVersionBlocks } from "../../../skills/owner-proxy/scripts/lib/learning-version-text.ts";
import {
  privateJudgeEnvironment,
  runInPrivateJudgeWorker,
} from "./fixtures/private-judge-environment.ts";

const artifact = "11111111-1111-4111-8111-111111111111";
const ask = "33333333-3333-4333-8333-333333333333";
const owner = "owner@example.test";
const ref = "dispatch://PROJECT/artifact/spec-queue-md";
const source = "dispatch://PROJECT-2/comment/44444444-4444-4444-8444-444444444444";
const learningAsk = `dispatch://LEARN-1/ask/${ask}`;
const baseAt = "2026-05-11T12:00:00.000Z";
const nativeApprovedAt = "2026-05-12T12:00:00.000Z";
const openedAt = "2026-05-13T11:00:00.000Z";
const answeredAt = "2026-05-13T11:30:00.000Z";
const writtenAt = "2026-05-13T12:00:00.000Z";
const draftAt = "2026-05-14T12:00:00.000Z";
const guidanceAt = "2026-05-15T12:00:00.000Z";
const base = "Café first.\n\nKeep the old queue.\n";
const approved = "Café first.\n\nUse the new queue.\n";
const draft = "Café first.\n\nUse the new queue immediately.\n";
const summary = `Learning edit: ${learningAsk} Edit 1\nWrite key: owner-proxy:${"a".repeat(64)}`;
const modules = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url);
const temporaryDirectory = temporaryDirectories("owner-proxy-spec-learning");
const root = `/api/v2/artifacts/${artifact}`;
const approvalEvents = `/api/v2/events?artifact=${artifact}&sort=-id&limit=100`;
const openingEvent = "/api/v2/events?ids=20";
const answerEvents = "/api/v2/events?issue=LEARN-1&sort=id&limit=100&after_seq=5";
const visibleVersion = `${root}?include=text,blocks`;
const config = {
  path: "/fixture/owner-proxy.json",
  owner: { email: owner, github: "fixture-owner" },
  specs: { PROJECT: [ref] },
  learning_to: "LEARN-1",
} satisfies Pick<ProxyConfig, "path" | "owner" | "specs" | "learning_to">;

function blocks(markdown: string) {
  return [
    { id: "first", type: "paragraph", from: 0, to: Buffer.byteLength("Café first.") },
    {
      id: "second",
      type: "paragraph",
      from: Buffer.byteLength("Café first.\n\n"),
      to: Buffer.byteLength(markdown) - 1,
    },
  ];
}

const edit = {
  artifact,
  document: "spec-queue.md",
  project: "PROJECT",
  slug: "spec-queue-md",
  block: "second",
  baseVersion: 1,
  old: "Keep the old queue.",
  text: "Use the new queue.",
  source,
};

function capturedSources(draftSummary = summary, proposal?: string) {
  const writer = { kind: "session", id: "test-writer", proven: true };
  const person = { kind: "user", id: owner, proven: true };
  const versions = [
    { number: 1, created_at: baseAt, markdown: base, summary: null },
    { number: 2, created_at: writtenAt, markdown: approved, summary },
    { number: 3, created_at: draftAt, markdown: draft, summary: draftSummary },
  ];
  const opened = {
    id: ask,
    issue_key: "LEARN-1",
    artifact_id: null,
    block_id: null,
    kind: "question",
    author: writer,
    multiple: true,
    asked_of: owner,
    opened_event_id: 20,
    question: `Which project spec edits do you approve for 2026-05-13? Select every edit to apply.\n\nOwner proxy request key: owner-proxy:${"b".repeat(64)}`,
    options: [
      {
        id: "b2",
        label: "Edit 1",
        description: encodePublicLearningOption(edit, proposal),
      },
    ],
  };
  const answer = {
    ...opened,
    state: "answered",
    answer: { user: owner, selected: ["Edit 1"], text: null, at: answeredAt },
  };
  const opening = {
    id: 20,
    seq: 5,
    type: "ask.opened",
    issue_key: "LEARN-1",
    artifact_id: null,
    created_at: openedAt,
    actor: writer,
    payload: opened,
  };
  const selection = {
    ...opening,
    id: 21,
    seq: 6,
    type: "ask.answered",
    actor: person,
    created_at: answeredAt,
    payload: answer,
  };
  const native = {
    id: artifact,
    project: "PROJECT",
    issue_key: null,
    kind: "doc",
    name: "spec-queue.md",
    slug: "spec-queue-md",
    created_at: baseAt,
    session_id: null,
  };
  const publicReads = new Map<string, unknown>([
    [
      "/api/v2/artifacts?project=PROJECT&issue=none&slug=spec-queue-md",
      { items: [native], total: 1, next: null },
    ],
    [
      approvalEvents,
      {
        items: [
          {
            id: 10,
            seq: 2,
            type: "artifact.approved",
            issue_key: null,
            artifact_id: artifact,
            created_at: nativeApprovedAt,
            actor: person,
            payload: {
              artifact_id: artifact,
              version: 1,
              actor: person,
              kind: "person",
              carries_version: null,
            },
          },
        ],
        next: null,
      },
    ],
    [
      `${root}/versions`,
      {
        items: versions.map(({ number, created_at, summary }) => ({ number, created_at, summary })),
        total: versions.length,
        next: null,
      },
    ],
    ...versions.map(
      ({ markdown, ...version }) =>
        [
          `${root}?version=${version.number}&include=text,blocks`,
          {
            ...native,
            version: version.number,
            selected_version: version,
            markdown,
            blocks: [],
            unsettled: false,
          },
        ] as const
    ),
  ]);
  const proofReads = new Map<string, unknown>([
    [`/api/v2/asks/${ask}`, { ...answer, ref: learningAsk }],
    [openingEvent, { items: [opening], next: null }],
    [answerEvents, { items: [selection], next: null }],
    ...versions.map((version) => [`${root}/versions/${version.number}`, version] as const),
    [root, native],
    ...versions.map(
      ({ number, created_at, markdown }) =>
        [
          `${visibleVersion}&as_of=${encodeURIComponent(created_at)}`,
          { ...native, version: number, markdown, blocks: blocks(markdown), unsettled: false },
        ] as const
    ),
  ]);
  return { publicReads, proofReads, opening, selection };
}

function readFrom(routes: ReadonlyMap<string, unknown>) {
  return async (path: string) => {
    const url = new URL(path, "https://fixture.example");
    const route = path.replace(/[?&]as_of=[^&]*$/, "");
    if (route !== path && routes.has(path)) return atCut(path, routes.get(path));
    expect(url.searchParams.getAll("as_of")).toEqual([guidanceAt]);
    if (!routes.has(route)) throw new Error(`Unexpected read ${path}`);
    return atCut(path, routes.get(route));
  };
}
test("learning answer history reports an advance after the captured answer", async () => {
  const { opening, selection } = capturedSources();
  const snapshot = selection.payload.answer;
  const changed = {
    ...selection,
    id: selection.id + 1,
    seq: selection.seq + 1,
    created_at: writtenAt,
    payload: {
      ...selection.payload,
      previous_answer: snapshot,
      answer: { ...snapshot, selected: [], at: writtenAt },
    },
  };
  async function* history() {
    yield selection;
    yield changed;
  }
  const opened = { id: opening.id, seq: opening.seq, openedAt };
  const choices = new Set(["Edit 1"]);
  const sameAsk = (payload: Record<string, unknown>) =>
    payload.opened_event_id === opening.id && payload.question === opening.payload.question;

  expect(
    await learningAnswerHistory(
      history(),
      ask,
      "LEARN-1",
      owner,
      opened,
      snapshot,
      choices,
      sameAsk
    )
  ).toEqual({ kind: "advanced" });
  expect(
    await learningAnswerHistory(
      history(),
      ask,
      "LEARN-1",
      owner,
      opened,
      changed.payload.answer,
      choices,
      sameAsk
    )
  ).toMatchObject({
    kind: "current",
    latest: { id: changed.id },
    history: [{ id: selection.id }, { id: changed.id }],
  });
});

test("Spec guidance advances through a selected learning edit and keeps its exact text after a draft", async () => {
  const { publicReads, proofReads, selection } = capturedSources();
  const next = `${answerEvents}&after=${selection.id}`;
  proofReads.set(answerEvents, {
    items: [{ ...selection, type: "comment.created" }],
    next: `${next}&as_of=${encodeURIComponent(guidanceAt)}`,
  });
  proofReads.set(next, {
    items: [{ ...selection, id: selection.id + 1, seq: selection.seq + 1 }],
    next: null,
  });
  const result = await readJudgeSpecGuidance(config, "PROJECT", {
    guidanceAt,
    read: readFrom(publicReads),
    proofRead: readFrom(proofReads),
  });
  expect(result).toEqual({
    missing: [],
    specArtifacts: [artifact],
    documents: [
      {
        ref,
        artifact,
        nativeVersion: 1,
        version: 2,
        markdown: approved,
        approvedAt: writtenAt,
        learnedSources: [
          {
            source,
            ask: learningAsk,
            option: "Edit 1",
            version: 2,
            block: "second",
            approvedAt: writtenAt,
          },
        ],
      },
    ],
  });
});

test("Spec guidance reports the configured artifact even without an approved version", async () => {
  const { publicReads } = capturedSources();
  publicReads.set(approvalEvents, { items: [], next: null });
  expect(
    await readJudgeSpecGuidance(config, "PROJECT", {
      guidanceAt,
      read: readFrom(publicReads),
    })
  ).toEqual({ documents: [], missing: [ref], specArtifacts: [artifact] });
});

test("an unavailable learning receipt fails the guidance read instead of using the native base", async () => {
  const { publicReads } = capturedSources();
  await expect(
    readJudgeSpecGuidance(config, "PROJECT", {
      guidanceAt,
      read: readFrom(publicReads),
      proofRead: async () => {
        throw new Error("Learning issue history is unavailable");
      },
    })
  ).rejects.toThrow("Learning issue history is unavailable");
});

test("a missing learning receipt leaves the last proven learned Spec version in force", async () => {
  const missingAsk = "55555555-5555-4555-8555-555555555555";
  const receiptPath = `/api/v2/asks/${missingAsk}`;
  const { publicReads, proofReads } = capturedSources(summary.replace(ask, missingAsk));
  const readProof = readFrom(proofReads);
  const result = await readJudgeSpecGuidance(config, "PROJECT", {
    guidanceAt,
    read: readFrom(publicReads),
    proofRead: async (path) => {
      if (path === `${receiptPath}?as_of=${encodeURIComponent(guidanceAt)}`)
        throw new JudgeReadHttpAnswer(path, 404);
      return readProof(path);
    },
  });
  expect(result.missing).toEqual([]);
  expect(result.documents).toHaveLength(1);
  expect(result.documents[0]).toMatchObject({
    version: 2,
    markdown: approved,
    approvedAt: writtenAt,
    learnedSources: [{ ask: learningAsk, version: 2 }],
  });
});

test.each([
  { route: `/api/v2/asks/${ask}`, status: 410 },
  { route: "/api/v2/events", status: 404 },
] as const)("learning proof propagates HTTP $status for $route", async ({ route, status }) => {
  const { publicReads, proofReads } = capturedSources();
  const readProof = readFrom(proofReads);
  const failure = new JudgeReadHttpAnswer(route, status);
  await expect(
    readJudgeSpecGuidance(config, "PROJECT", {
      guidanceAt,
      read: readFrom(publicReads),
      proofRead: async (path) => {
        if (new URL(path, "https://fixture.example").pathname === route) throw failure;
        return readProof(path);
      },
    })
  ).rejects.toBe(failure);
});

test("a later approval page shares the retry window until the whole history succeeds", async () => {
  const directory = temporaryDirectory();
  const { publicReads } = capturedSources();
  const firstFailureAt = new Date(Date.now() - 31 * 60_000).toISOString();
  const readName = `Spec guidance ${approvalEvents}`;
  const outcomes = await runInPrivateJudgeWorker<unknown[]>(
    `import { readJudgeSpecGuidance } from ${JSON.stringify(new URL("judge-spec-guidance.ts", modules).href)};
import { JudgeReadHttpFailure, withJudgeRead } from ${JSON.stringify(new URL("judge-read-failures.ts", modules).href)};
import { dispatchReadBody } from ${JSON.stringify(new URL("dispatch-ask.ts", modules).href)};
const { config, guidanceAt, approvalEvents, firstFailureAt, readName, routes, workArtifact } = workerData;
const work = {
  kind: "questions", project: "PROJECT", mode: "shadow", revision: null, entry_id: null, free_at: null,
  item: "dispatch://PROJECT-2/ask/33333333-3333-4333-8333-333333333333", arrived: guidanceAt,
};
const seed = new Error("Earlier approval history failure");
await withJudgeRead(config, work, readName, () => Promise.reject(seed), () => new Date(firstFailureAt))
  .catch((error) => { if (error !== seed) throw error; });
const outcomes = [];
for (const [before, unavailable] of [[101, true], [102, false], [103, true]]) {
  const read = async (path) => {
    const url = new URL(path, "https://fixture.example");
    if (url.searchParams.get("as_of") !== guidanceAt) throw new Error("Missing guidance cutoff");
    const route = path.replace(/[?&]as_of=[^&]*$/, "");
    const next = approvalEvents + "&before=" + before;
    let body;
    if (route === approvalEvents) {
      const items = Array.from({ length: 100 }, (_, offset) => ({
        id: before + 99 - offset, seq: before + 99 - offset, type: "comment.created",
        artifact_id: workArtifact, issue_key: null, created_at: guidanceAt,
      }));
      body = { items, next: next + "&as_of=" + encodeURIComponent(guidanceAt) };
    } else if (route === next) {
      if (unavailable) throw new JudgeReadHttpFailure(route, 503);
      body = routes.get(approvalEvents);
    } else {
      if (!routes.has(route)) throw new Error("Unexpected read " + path);
      body = routes.get(route);
    }
    return dispatchReadBody(path, {
      code: 0, stdout: JSON.stringify(body), stderr: "Left out at " + guidanceAt + ": nothing",
      timedOut: false,
    });
  };
  outcomes.push(await readJudgeSpecGuidance(config, "PROJECT", { guidanceAt, work, read }).then(
    (guidance) => guidance.documents[0]?.version,
    (error) => ({ read: error.read, firstFailureAt: error.firstFailureAt, status: error.status })
  ));
}
parentPort.postMessage(outcomes);`,
    privateJudgeEnvironment(directory),
    {
      config: { ...config, path: join(directory, "config.json"), learning_to: undefined },
      guidanceAt,
      approvalEvents,
      firstFailureAt,
      readName,
      routes: publicReads,
      workArtifact: artifact,
    }
  );
  expect(outcomes).toEqual([
    { read: readName, firstFailureAt, status: 503 },
    1,
    { read: undefined, firstFailureAt: undefined, status: 503 },
  ]);
});

function atCut(path: string, body: unknown) {
  const receipt = new URL(path, "https://fixture.example").searchParams.get("as_of");
  return dispatchReadBody(path, {
    code: 0,
    stdout: JSON.stringify(body),
    stderr: receipt ? `Left out at ${receipt}: nothing` : "",
    timedOut: false,
  });
}

test("new learning proposal downloads point to the final numbered version", () => {
  expect(publicLearningProposalRef(artifact, 2)).toBe(
    `/api/v2/artifacts/${artifact}/versions/2?download=true`
  );
});

const proposalId = "66666666-6666-4666-8666-666666666666";
const proposalPath = `/api/v2/artifacts/${proposalId}`;

function proveReceipt(read: (path: string) => Promise<unknown>, writeSummary = summary) {
  return readPublicLearnedSpecVersion({
    artifact: edit,
    owner,
    learningTo: "dispatch://LEARN-1",
    base: { version: 1, markdown: base, paragraphs: new Map([["second", edit.old]]) },
    candidate: {
      version: 2,
      markdown: approved,
      paragraphs: new Map([["second", edit.text]]),
      summary: writeSummary,
      createdAt: writtenAt,
    },
    read,
    onReadError: (error) => {
      throw error;
    },
  });
}

function savedProposalReads(savedLink: string) {
  const { proofReads } = capturedSources(summary, savedLink);
  proofReads.set(proposalPath, {
    id: proposalId,
    issue_key: "LEARN-1",
    project: "LEARN",
    kind: "doc",
    created_at: baseAt,
  });
  proofReads.set(`${proposalPath}/versions/1`, {
    number: 1,
    created_at: baseAt,
    markdown: encodePublicLearningProposal(edit),
  });
  return proofReads;
}

function fromReceiptRoutes(routes: ReadonlyMap<string, unknown>) {
  return async (path: string) => {
    if (!routes.has(path)) throw new Error(`Unexpected read ${path}`);
    return atCut(path, routes.get(path));
  };
}

test.each(["v1", "v2"])(
  "a saved %s learning proposal is proved through final routes only",
  async (savedVersion) => {
    const routes = savedProposalReads(
      `/api/${savedVersion}/artifacts/${proposalId}/versions/1?download=true`
    );
    const receipt = await proveReceipt(fromReceiptRoutes(routes));
    expect(receipt).toEqual({
      source,
      ask: learningAsk,
      option: "Edit 1",
      version: 2,
      block: "second",
      approvedAt: writtenAt,
    });
  }
);

test("an unavailable final proposal read does not downgrade a saved v1 link", async () => {
  const routes = savedProposalReads(`/api/v1/artifacts/${proposalId}/versions/1?download=true`);
  const failure = new JudgeReadHttpAnswer(`${proposalPath}/versions/1`, 410);
  await expect(
    proveReceipt(async (path) => {
      if (path === `${proposalPath}/versions/1`) throw failure;
      if (!routes.has(path)) throw new Error(`Unexpected read ${path}`);
      return atCut(path, routes.get(path));
    })
  ).rejects.toBe(failure);
});

test.each([true, false])(
  "a saved proposal slug requires creation of the exact issue document (scope matches: %s)",
  async (sameIssue) => {
    const savedLink = "dispatch://LEARN-1/artifact/proposed-queue@v1";
    const routes = savedProposalReads(savedLink);
    const { opening } = capturedSources(summary, savedLink);
    const proposal = {
      id: proposalId,
      issue_key: "LEARN-1",
      project: "LEARN",
      kind: "doc",
      slug: "proposed-queue",
      created_at: baseAt,
      created_by: opening.actor,
    };
    routes.set("/api/v2/artifacts?issue=LEARN-1&slug=proposed-queue", {
      items: [{ ...proposal, issue_key: sameIssue ? "LEARN-1" : "LEARN-2" }],
      total: 1,
      next: null,
    });
    routes.set("/api/v2/events?issue=LEARN-1&sort=id&limit=100", {
      items: [
        {
          ...opening,
          id: 19,
          seq: 4,
          type: "artifact.created",
          created_at: baseAt,
          payload: { artifact: proposal },
        },
        opening,
      ],
      next: null,
    });
    if (!sameIssue) routes.delete(`${proposalPath}/versions/1`);
    const receipt = await proveReceipt(fromReceiptRoutes(routes));
    if (sameIssue) expect(receipt?.block).toBe("second");
    else expect(receipt).toBeUndefined();
  }
);

test("a raced write can use the keep selection only after proving the artifact write", async () => {
  const writeKey = `owner-proxy:${"a".repeat(64)}`;
  const { proofReads, opening, selection } = capturedSources();
  const keep = `Select to keep this edit. Leave it clear to revert it if the paragraph still matches.\n\nKept version: dispatch://PROJECT/artifact/${artifact}@v2#b-second\n\n${encodePublicLearningOption(edit)}`;
  const opened = { ...opening.payload, options: [{ label: "Edit 1", description: keep }] };
  const answered = {
    ...opened,
    state: "answered",
    answer: { ...selection.payload.answer, at: guidanceAt },
  };
  const keptOpening = { ...opening, payload: opened, created_at: draftAt };
  const keptAnswer = { ...selection, payload: answered, created_at: guidanceAt };
  proofReads.set(`/api/v2/asks/${ask}`, answered);
  proofReads.set(openingEvent, { items: [keptOpening], next: null });
  proofReads.set(answerEvents, { items: [keptAnswer], next: null });
  proofReads.set("/api/v2/events?issue=LEARN-1&sort=id&limit=100", {
    items: [keptOpening, keptAnswer],
    next: null,
  });
  const priorApproval = {
    id: 10,
    seq: 1,
    type: "artifact.approved",
    issue_key: null,
    artifact_id: artifact,
    created_at: nativeApprovedAt,
    actor: selection.actor,
    payload: { artifact_id: artifact, version: 1, actor: selection.actor },
  };
  const write = {
    id: 15,
    seq: 2,
    type: "artifact.version",
    issue_key: null,
    artifact_id: artifact,
    created_at: writtenAt,
    actor: opening.actor,
    payload: {
      artifact_id: artifact,
      version: { number: 2, created_at: writtenAt, summary: writeKey, authors: [opening.actor] },
    },
  };
  const artifactEvents = `/api/v2/events?artifact=${artifact}&sort=id&limit=100`;
  proofReads.set(artifactEvents, { items: [priorApproval, write], next: null });
  const read = fromReceiptRoutes(proofReads);
  expect(await proveReceipt(read, writeKey)).toMatchObject({
    source,
    block: "second",
    approvedAt: guidanceAt,
  });
  proofReads.set(artifactEvents, { items: [write], next: null });
  expect(await proveReceipt(read, writeKey)).toBeUndefined();
});

test.each([false, true])(
  "the visible first version uses the artifact creation cut (immutable supplied: %s)",
  async (supplied) => {
    const root = `/api/v2/artifacts/${artifact}`;
    const historical = `${root}?include=text,blocks&as_of=${encodeURIComponent(nativeApprovedAt)}`;
    const immutable = { number: 1, created_at: baseAt, markdown: base };
    const visible = {
      id: artifact,
      version: 1,
      markdown: base,
      blocks: blocks(base),
      unsettled: false,
    };
    const requests: string[] = [];
    const read = async (path: string) => {
      requests.push(path);
      if (path === root) return { id: artifact, created_at: nativeApprovedAt };
      if (!supplied && path === `${root}/versions/1`) return immutable;
      if (path === historical) return atCut(path, visible);
      throw new Error(`Unexpected ${path}`);
    };
    const result = await readVisibleVersionBlocks(
      read,
      artifact,
      1,
      supplied ? immutable : undefined
    );
    expect(result).toMatchObject({ text: visible, cut: nativeApprovedAt });
    expect(requests).toEqual(
      supplied ? [root, historical] : [root, `${root}/versions/1`, historical]
    );
  }
);

test("the visible version fails before reading text if metadata names another artifact", async () => {
  const calls: string[] = [];
  const read = async (path: string) => {
    calls.push(path);
    return { id: proposalId, created_at: baseAt };
  };
  await expect(readVisibleVersionBlocks(read, artifact, 2)).rejects.toThrow("became visible");
  expect(calls).toEqual([root]);
});

test.each([
  { name: "visible version differs", version: 3, markdown: approved },
  { name: "visible bytes differ", version: 2, markdown: `${approved}\n` },
  { name: "visible Markdown is omitted", version: 2, markdown: undefined },
])("an immutable Spec snapshot fails when $name", async ({ version, markdown }) => {
  const root = `/api/v2/artifacts/${artifact}`;
  const path = `${root}?include=text,blocks&as_of=${encodeURIComponent(writtenAt)}`;
  const read = async (request: string) => {
    if (request === root) return { id: artifact, created_at: baseAt };
    expect(request).toBe(path);
    return atCut(path, {
      id: artifact,
      version,
      markdown,
      blocks: blocks(approved),
      unsettled: false,
    });
  };
  const failure = await readVisibleVersionBlocks(read, artifact, 2, {
    number: 2,
    created_at: writtenAt,
    markdown: approved,
  }).catch((error: Error) => error);
  expect(Object.getPrototypeOf(failure).constructor.name).toBe("VersionTextMismatch");
});

test.each([
  { name: "the server omitted its cutoff", receipt: null, visibleBlocks: blocks(approved) },
  { name: "the server reported another cutoff", receipt: draftAt, visibleBlocks: blocks(approved) },
  { name: "the server omitted the blocks", receipt: writtenAt, visibleBlocks: undefined },
])("the visible version fails closed when $name", async ({ receipt, visibleBlocks }) => {
  const root = `/api/v2/artifacts/${artifact}`;
  const dated = `${root}?include=text,blocks&as_of=${encodeURIComponent(writtenAt)}`;
  const calls: string[] = [];
  const read = async (path: string) => {
    calls.push(path);
    if (path === root) return { id: artifact, created_at: baseAt };
    if (path !== dated) throw new Error(`Unexpected ${path}`);
    const answer = {
      id: artifact,
      version: 2,
      markdown: approved,
      blocks: visibleBlocks,
      unsettled: false,
    };
    if (receipt === null) return answer;
    return atCut(`${root}?include=text,blocks&as_of=${encodeURIComponent(receipt)}`, answer);
  };
  await expect(
    readVisibleVersionBlocks(read, artifact, 2, {
      number: 2,
      created_at: writtenAt,
      markdown: approved,
    })
  ).rejects.toThrow(/cut|left out|blocks/i);
  expect(calls).toEqual([root, dated]);
});
