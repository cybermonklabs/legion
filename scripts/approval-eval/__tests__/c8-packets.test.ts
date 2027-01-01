import { beforeAll, expect, test } from "bun:test";
import { cp, mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { askItem } from "../../../skills/owner-proxy/scripts/kinds/dispatch/shape.ts";
import { dispatchAskTarget } from "../../../skills/owner-proxy/scripts/lib/dispatch-ask.ts";
import { dispatchItemRoot } from "../../../skills/owner-proxy/scripts/lib/dispatch-item-evidence.ts";
import {
  dispatchArgument,
  dispatchFacts,
} from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import {
  neutralSampleAsk,
  sampleRequestKey,
} from "../../../skills/owner-proxy/scripts/lib/sample-commitment.ts";
import {
  fixSample,
  recordSampleWake,
  type SampleCandidate,
  type SampleJournalRecord,
} from "../../../skills/owner-proxy/scripts/lib/sample-draw.ts";
import { identityOf } from "../../../skills/owner-proxy/scripts/lib/sample-population.ts";
import type { CaseRow } from "../build-corpus";
import {
  prepareCase,
  runPacketSeal,
  type SealingPacketBuilder,
  sealSampledCase,
} from "../c8-packets";
import { runProductionRound } from "../c8-production";
import type { DispatchPrincipal } from "../dispatch-principal";
import { makeReplayDispatch, replayOperation } from "../judge-replay";
import { PrinciplesHistory } from "../owner-principles";
import { auditPreparedReplay } from "../production-attempt";
import { answeredRoundDraws, verifyRoundSamples } from "../spec-round-samples";
import { precedentPath, replay } from "./c6-staged-fixture";
import { datedDispatchFixture } from "./dated-dispatch-fixture";
import { replayJudgeFixture } from "./replay-judge-fixture";

const owner = { email: "owner@example.test", github: "example-owner" };
const ownerPrincipal: DispatchPrincipal = {
  kind: "user",
  login: owner.email,
  member_kind: "full",
  scopes: ["person", "approve", "p0", "settings", "issue-create"],
};
const tapePrincipal = { ...ownerPrincipal, scopes: ["person"] };
const otherPrincipal = { ...tapePrincipal, login: "other@example.test" };
const author = { id: owner.email };
const issue = "CUT-7";
const target = "da37d004-a24a-48f3-bcb6-ba7cb57305c4";
const sibling = "7aef4293-0000-4000-8000-000000000001";
const created = "2026-03-01T10:00:00.000Z";
const edited = "2026-03-02T10:00:00.000Z";
const cut = "2026-03-02T09:59:59.999Z";
const answered = "2026-03-03T10:00:00.000Z";
const title = "Nightly cache retention policy";
const question = "Should nightly caches be pruned after three days? Pruning frees space first.";
const options = [
  { id: null, label: "Prune after three days", description: "Frees space before the release." },
  { id: null, label: "Keep for a week", description: null },
];
const words = "Disk can wait until the release ships.";
const comment = (id: string, body: string, at: string) => ({
  id,
  body,
  created_at: at,
  author,
  ask_id: null,
});
const beforeAsk = comment("c-1", "Keep for a week, as before.", "2026-03-01T09:00:00.000Z");
const beforeEdit = comment("c-2", "Disk is at 80 percent.", "2026-03-01T12:00:00.000Z");
const afterEdit = comment("c-3", "LATER OWNER WORDS after the edit.", "2026-03-02T11:00:00.000Z");
const siblingAnswer = {
  at: "2026-02-20T10:00:00.000Z",
  user: owner.email,
  selected: [],
  text: "Prefer shorter retention.",
};
const searchPath = (q: string, project = "CUT") =>
  replayOperation(
    `/api/v1/search?${new URLSearchParams({ q, project, kind: "ask", limit: "20" })}`
  );

type Routes = Record<string, { at: string; value: unknown }[]>;

/** A dated source: each route serves its latest version at or before the asked time. */
function source(routes: Routes) {
  const log: string[] = [];
  const read = async (path: string, at: string) => {
    const operation = replayOperation(path);
    log.push(`${operation} @ ${at}`);
    const latest = (routes[operation] ?? [])
      .filter((entry) => Date.parse(entry.at) <= Date.parse(at))
      .sort((a, b) => Date.parse(b.at) - Date.parse(a.at))[0];
    if (!latest) throw new Error(`404 ${operation}`);
    return structuredClone(latest.value);
  };
  return { read, log, principal: tapePrincipal };
}

/**
 * A small packet builder with its own fixed format: the issue title and the owner's comments read
 * at the item's evidence time, and the late argument as the question and one line per option.
 */
function fixtureBuilder() {
  const calls: { work: Record<string, unknown>; reads: string[] }[] = [];
  const builder: SealingPacketBuilder = {
    revision: "fixture-revision",
    dispatchAskTarget,
    dispatchItemRoot,
    askItem,
    decisionEvidenceCut: (item) => new Date(Date.parse(item.arrived) - 1).toISOString(),
    async dispatchFacts(work, email, get) {
      const reads: string[] = [];
      calls.push({ work: structuredClone(work) as unknown as Record<string, unknown>, reads });
      const dated = async (path: string, at?: string) => {
        reads.push(`${path} @ ${at ?? "undated"}`);
        return get(path, at);
      };
      await dated(`/api/v1/asks/${work.id}`, work.arrived);
      const issueRecord = (await dated(`/api/v1/issues/${work.issue}`, work.evidence_at)) as {
        title: string;
      };
      const comments = (await dated(
        `/api/v1/issues/${work.issue}/comments`,
        work.evidence_at
      )) as (typeof beforeAsk)[];
      return {
        subject:
          work.kind === "approvals"
            ? `Approve ${work.documents.map(({ name }) => name).join(" ")}`
            : "Question",
        evidence: [
          { link: `dispatch://${work.issue}`, text: issueRecord.title },
          ...comments
            .filter((entry) => entry.author?.id === email)
            .map((entry) => ({
              link: `dispatch://${work.issue}/comment/${entry.id}`,
              text: entry.body,
            })),
        ],
      };
    },
    async dispatchArgument(work, get) {
      const { ask } = (await get(`/api/v1/asks/${work.id}`, work.arrived)) as {
        ask: { question: string; options?: typeof options };
      };
      return [
        ask.question,
        ...(ask.options ?? []).map(
          ({ label, description }) => `* ${label}${description ? ` = ${description}` : ""}`
        ),
      ].join("\n");
    },
  };
  return { builder, calls };
}

const confounds = {
  version: null,
  answersThatDayBefore: 0,
  hourUtc: 0,
  hourPacific: 0,
  changesAlreadyRequested: false,
  priorCasesOnDocument: 0,
};

function questionFixture() {
  const ask = (text: string, offered: unknown[], extra: Record<string, unknown> = {}) => ({
    id: target,
    issue_key: issue,
    kind: "question",
    question: text,
    options: offered,
    multiple: false,
    created_at: created,
    edited_at: null,
    asked_of_at: null,
    state: "open",
    answer: null,
    ...extra,
  });
  const before = ask("Keep caches? PRE-EDIT FRAMING keeps them forever.", [
    { id: null, label: "Forever", description: null },
  ]);
  const after = ask(question, options, { edited_at: edited });
  const prior = {
    id: sibling,
    issue_key: issue,
    kind: "question",
    question: "How long should old caches stay?",
    created_at: "2026-02-19T10:00:00.000Z",
    answer: siblingAnswer,
  };
  const routes: Routes = {
    [`/api/v1/asks/${target}`]: [
      { at: created, value: { ask: before } },
      { at: edited, value: { ask: after } },
      {
        at: answered,
        value: {
          ask: {
            ...after,
            state: "answered",
            answer: { at: answered, user: owner.email, text: words },
          },
        },
      },
    ],
    [`/api/v1/issues/${issue}`]: [{ at: "2026-02-01T00:00:00.000Z", value: { key: issue, title } }],
    [`/api/v1/issues/${issue}/comments`]: [
      { at: beforeAsk.created_at, value: [beforeAsk] },
      { at: beforeEdit.created_at, value: [beforeAsk, beforeEdit] },
      { at: afterEdit.created_at, value: [beforeAsk, beforeEdit, afterEdit] },
    ],
    [`/api/v1/issues/${issue}/asks`]: [
      { at: created, value: [before, prior] },
      { at: edited, value: [after, prior] },
    ],
    [searchPath(title)]: [
      {
        at: created,
        value: {
          results: [
            { kind: "ask", id: target, ask: { answer: null } },
            { kind: "ask", id: sibling, ask: { answer: siblingAnswer } },
          ],
        },
      },
    ],
    [`/api/v1/asks/${sibling}`]: [{ at: siblingAnswer.at, value: { ask: prior } }],
  };
  const row = {
    caseId: "edited-question",
    eventId: 1,
    askId: target,
    issueKey: issue,
    project: "CUT",
    kind: "question" as const,
    urgency: null,
    multiple: false,
    question,
    options,
    selected: ["Keep for a week"],
    words,
    hasWords: true,
    askCreatedAt: created,
    decisionRequestedAt: edited,
    answeredAt: answered,
    eventCreatedAt: answered,
    approval: null,
    verdict: null,
    confounds: { ...confounds, caseKind: "question" as const },
  };
  return { row, routes, prior, request: after };
}

const history = PrinciplesHistory.parse([]);
const commandRoot = temporaryDirectory("c8 packets [x] 'q' ", { root: bunModuleRoot() });
const productionDirectory = temporaryDirectories("c8 round", {
  root: bunModuleRoot({ outsideRepository: true }),
});
const ownReplay = replayJudgeFixture();
const datedDispatch = datedDispatchFixture("c8-dated-source");

test("an edited question keeps earlier owner words, seals the dated request, and leaves its framing late", async () => {
  const { row, routes } = questionFixture();
  const { builder, calls } = fixtureBuilder();
  const dated = source(routes);
  const { prepared, label } = await prepareCase(row, owner, history, builder, dated);
  expect(prepared.facts.item).toMatchObject({
    arrived: edited,
    evidence_at: cut,
    revision: edited,
    kind: "questions",
  });
  expect(calls[0]?.work).toMatchObject({ arrived: edited, evidence_at: cut });
  expect(calls[0]?.reads).toEqual([
    `/api/v1/asks/${target} @ ${edited}`,
    `/api/v1/issues/${issue} @ ${cut}`,
    `/api/v1/issues/${issue}/comments @ ${cut}`,
  ]);
  const targetPath = `/api/v1/asks/${target}`;
  expect(dated.log.filter((entry) => entry.startsWith(`${targetPath} @ `))).toEqual([
    `${targetPath} @ ${edited}`,
  ]);
  expect(prepared.sources?.map(({ operation }) => operation)).not.toContain(targetPath);
  expect(prepared.dispatch.reads.map(({ operation }) => operation)).not.toContain(targetPath);
  const facts = JSON.stringify(prepared.facts);
  for (const kept of [title, beforeAsk.body, beforeEdit.body]) expect(facts).toContain(kept);
  for (const late of [afterEdit.body, "PRE-EDIT", question, "Prune after three days"])
    expect(facts).not.toContain(late);
  expect(prepared.argument.argument).toBe(
    `${question}\n* Prune after three days = Frees space before the release.\n* Keep for a week`
  );
  expect(prepared.late).toEqual({
    texts: [question, "Frees space before the release."],
    labels: ["Prune after three days"],
  });
  expect(prepared.sealedWith).toBe("fixture-revision");
  expect(prepared.dispatch.sourcePrincipal).toEqual(tapePrincipal);
  expect(label).toMatchObject({
    caseId: row.caseId,
    action: "answer",
    options: ["Keep for a week"],
    question,
    words,
  });
});

test("a question projection accepts only the target ask at its request time", async () => {
  const { row, routes } = questionFixture();
  const { builder } = fixtureBuilder();
  const afterCut = [
    { path: `/api/v1/issues/${issue}`, at: edited, reason: /after its cut/ },
    { path: `/api/v1/asks/${target}`, at: answered, reason: /outside its request time/ },
    { path: `/api/v1/asks/${target}`, at: cut, reason: /outside its request time/ },
  ];
  for (const { path, at, reason } of afterCut) {
    builder.dispatchFacts = async (_work, _owner, get) => {
      await get(path, at);
      throw new Error("The replay served the ineligible source");
    };
    await expect(prepareCase(row, owner, history, builder, source(routes))).rejects.toThrow(reason);
  }
});

test("the support tape holds the reader's issue asks and the fallback lookup at the decision cut", async () => {
  const { row, routes, prior } = questionFixture();
  const { prepared } = await prepareCase(
    row,
    owner,
    history,
    fixtureBuilder().builder,
    source(routes)
  );
  expect(prepared.dispatch.reads.map(({ operation, at }) => `${operation} @ ${at}`)).toEqual([
    `/api/v1/issues/${issue}/asks @ ${cut}`,
    `/api/v1/issues/${issue} @ ${cut}`,
    `${searchPath(title)} @ ${cut}`,
    `/api/v1/asks/${sibling} @ ${cut}`,
  ]);
  expect(JSON.stringify(prepared.dispatch.reads[0]?.value)).toContain("PRE-EDIT");
  const { reads, withheld } = auditPreparedReplay(prepared, [words]);
  const replay = makeReplayDispatch({ ...prepared.dispatch, askedAt: cut, reads, withheld });
  const at = `as_of=${encodeURIComponent(cut)}`;
  expect(replay(["whoami", "--json"])).toEqual({ email: owner.email, id: owner.email });
  expect(replay(["api", "--path", `/api/v1/issues/${issue}/asks?${at}`])).toEqual([prior]);
  expect(() => replay(["api", "--path", `/api/v1/asks/${target}?${at}`])).toThrow(/withheld/);
});

test("an approval reads its facts at the request and decision support just before it", async () => {
  const approvalTarget = "b1c2d3e4-0000-4000-8000-000000000003";
  const requested = "2026-04-01T10:00:00.000Z";
  const before = "2026-04-01T09:59:59.999Z";
  const ask = {
    id: approvalTarget,
    issue_key: "CUT-8",
    kind: "approval",
    question: "Approve both? The rollout already finished.",
    created_at: "2026-03-30T10:00:00.000Z",
    asked_of_at: requested,
    answer: null,
  };
  const routes: Routes = {
    [`/api/v1/asks/${approvalTarget}`]: [{ at: requested, value: { ask } }],
    "/api/v1/issues/CUT-8": [{ at: "2026-03-01T00:00:00.000Z", value: { title: "Cache rollout" } }],
    "/api/v1/issues/CUT-8/comments": [
      { at: requested, value: [comment("c-8", "Handing back now.", requested)] },
    ],
    "/api/v1/issues/CUT-8/asks": [{ at: "2026-03-30T10:00:00.000Z", value: [ask] }],
    [searchPath("Approve Runbook Cache policy")]: [
      { at: "2026-03-01T00:00:00.000Z", value: { results: [] } },
    ],
  };
  const row = {
    ...questionFixture().row,
    caseId: "approval",
    askId: approvalTarget,
    issueKey: "CUT-8",
    kind: "approval" as const,
    question: ask.question,
    options: [],
    selected: ["Approve"],
    words: null,
    hasWords: false,
    askCreatedAt: ask.created_at,
    decisionRequestedAt: requested,
    answeredAt: "2026-04-02T00:00:00.000Z",
    verdict: "approve" as const,
    approval: {
      documents: [
        {
          artifactId: "b0000000-0000-4000-8000-000000000002",
          name: "Runbook",
          version: 2,
          requestedVersion: 2,
        },
        {
          artifactId: "a0000000-0000-4000-8000-000000000001",
          name: "Cache policy",
          version: null,
          requestedVersion: 4,
        },
      ],
      artifactSlug: null,
      artifactPrimary: true,
    },
  };
  const { builder, calls } = fixtureBuilder();
  const { prepared } = await prepareCase(row, owner, history, builder, source(routes));
  expect(prepared.facts.item).toMatchObject({
    arrived: requested,
    evidence_at: requested,
    kind: "approvals",
  });
  expect(prepared.facts.item.revision).toEqual({
    documents: [
      { artifact_id: "a0000000-0000-4000-8000-000000000001", version: 4 },
      { artifact_id: "b0000000-0000-4000-8000-000000000002", version: 2 },
    ],
  });
  expect(calls[0]?.reads.slice(1)).toEqual([
    `/api/v1/issues/CUT-8 @ ${requested}`,
    `/api/v1/issues/CUT-8/comments @ ${requested}`,
  ]);
  expect(JSON.stringify(prepared.facts)).toContain("Handing back now.");
  expect(prepared.dispatch.reads.map(({ operation, at }) => `${operation} @ ${at}`)).toEqual([
    `/api/v1/issues/CUT-8/asks @ ${before}`,
    `${searchPath("Approve Runbook Cache policy")} @ ${before}`,
  ]);
  expect(prepared.argument.argument).toBe(ask.question);
});

test("the sealer refuses later, undated or planted evidence and an undated selection", async () => {
  const seal = (
    change: (routes: Routes, row: ReturnType<typeof questionFixture>["row"]) => void,
    history_ = history
  ) => {
    const { row, routes } = questionFixture();
    change(routes, row);
    return prepareCase(row, owner, history_, fixtureBuilder().builder, source(routes));
  };
  const comments = `/api/v1/issues/${issue}/comments`;
  await expect(
    seal((routes) =>
      routes[comments]?.push({
        at: cut,
        value: [beforeAsk, { ...afterEdit, created_at: answered }],
      })
    )
  ).rejects.toThrow(/served later owner words at dispatch:\/\/CUT-7\/comment\/c-3/);
  await expect(
    seal((routes) =>
      routes[comments]?.push({
        at: cut,
        value: [beforeAsk, { ...beforeEdit, created_at: undefined }],
      })
    )
  ).rejects.toThrow(/cannot date the owner's words at dispatch:\/\/CUT-7\/comment\/c-2/);
  await expect(
    seal((routes) => {
      routes[`/api/v1/asks/${sibling}`] = [
        {
          at: created,
          value: {
            ask: { ...questionFixture().prior, answer: { ...siblingAnswer, at: answered } },
          },
        },
      ];
    })
  ).rejects.toThrow(/later owner decision on ask 7aef4293/);
  await expect(
    seal((_routes, row) => {
      row.selected = ["Forever"];
    })
  ).rejects.toThrow(/not among the dated offered options/);
  await expect(
    seal((routes) => {
      const requested = routes[`/api/v1/asks/${target}`]?.find(
        (snapshot) => snapshot.at === edited
      );
      if (!requested) throw new Error("The fixture needs its request-time snapshot");
      const value = requested.value as { ask: Record<string, unknown> };
      value.ask.edited_at = answered;
    })
  ).rejects.toThrow(/revised after the request/);
  for (const plant of [
    (routes: Routes) => {
      routes[`/api/v1/issues/${issue}`] = [{ at: created, value: { title: `${title} ${words}` } }];
      routes[searchPath("Nightly cache retention policy Disk wait")] = [
        { at: created, value: { results: [] } },
      ];
    },
    (routes: Routes) =>
      routes[`/api/v1/issues/${issue}/asks`]?.push({
        at: cut,
        value: [{ ...questionFixture().prior, id: "a-1", created_at: answered, question: words }],
      }),
    (routes: Routes) =>
      routes[searchPath(title)]?.push({
        at: cut,
        value: { results: [{ kind: "ask", id: "x", snippet: words }] },
      }),
  ]) {
    await expect(seal(plant)).rejects.toThrow(/owner's answer in judge evidence/);
  }
  const planted = PrinciplesHistory.parse([{ number: 1, createdAt: created, text: words }]);
  await expect(seal(() => {}, planted)).rejects.toThrow(/owner's answer in judge evidence/);
  await expect(
    seal((routes) =>
      routes[comments]?.push({
        at: cut,
        value: [beforeAsk, comment("c-9", "Prune after three days, then.", created)],
      })
    )
  ).resolves.toBeDefined();
  await expect(
    seal((routes) =>
      routes[`/api/v1/issues/${issue}/asks`]?.push({
        at: cut,
        value: [
          {
            ...questionFixture().prior,
            id: "a-2",
            created_at: answered,
            question: `Later: ${question}`,
          },
        ],
      })
    )
  ).rejects.toThrow(/asker's argument before first verdict/);
});

test("an earlier sibling ask may offer the same option wording; the target's wording elsewhere is refused", async () => {
  // The six genuine trips: a sibling ask on the same issue, created before the request, offered an
  // option whose description is word for word the target's ("I did not approve it.").
  const shared = "Frees space before the release.";
  const seal = (row: Record<string, unknown>) => {
    const fixture = questionFixture();
    fixture.routes[`/api/v1/issues/${issue}/asks`]?.push({ at: cut, value: [row] });
    return prepareCase(
      fixture.row,
      owner,
      history,
      fixtureBuilder().builder,
      source(fixture.routes)
    );
  };
  const sibling_ = {
    id: "a-3",
    issue_key: issue,
    kind: "question",
    question: "Earlier cleanup?",
    created_at: "2026-02-25T00:00:00.000Z",
    edited_at: null,
    options: [{ label: "Prune", description: shared }],
  };
  await expect(seal(sibling_)).resolves.toBeDefined();
  await expect(seal({ ...sibling_, question })).resolves.toBeDefined();
  await expect(
    seal({ ...sibling_, options: [{ label: "Prune", description: `${shared} Really.` }] })
  ).resolves.toBeDefined();
  const leaks = {
    createdLater: { ...sibling_, created_at: answered },
    editedLater: { ...sibling_, edited_at: answered },
    undated: { ...sibling_, created_at: undefined },
    notOwnField: { ...sibling_, note: shared },
    laterReply: {
      ...sibling_,
      replies: [{ id: "r-9", body: `Quoting: ${shared}`, created_at: answered }],
    },
  };
  const outcomes: Record<string, string> = {};
  for (const [name, leak] of Object.entries(leaks))
    outcomes[name] = await seal(leak).then(
      () => "sealed",
      (error) => String(error)
    );
  const refused = expect.stringMatching(/CUT-7\/asks: asker's argument before first verdict/);
  expect(outcomes).toEqual(Object.fromEntries(Object.keys(leaks).map((name) => [name, refused])));
});

test("an exact earlier owner record may share a short answer's words; the same words elsewhere are refused", async () => {
  // The genuine case: a three-letter answer also stands as a whole word in an owner comment of
  // 2026-11-10 and in an earlier ask's answer of 2026-11-30, both before the request.
  const short = (change: (routes: Routes) => void) => {
    const { row, routes } = questionFixture();
    row.words = "git";
    routes[`/api/v1/issues/${issue}/comments`]?.push({
      at: cut,
      value: [
        beforeAsk,
        comment("c-5", "Track the tags in git, not branches.", "2026-03-01T11:00:00.000Z"),
      ],
    });
    routes[`/api/v1/asks/${sibling}`] = [
      {
        at: siblingAnswer.at,
        value: {
          ask: {
            ...questionFixture().prior,
            answer: { ...siblingAnswer, text: "Keep it in git." },
          },
        },
      },
    ];
    change(routes);
    return prepareCase(row, owner, history, fixtureBuilder().builder, source(routes));
  };
  await expect(short(() => {})).resolves.toBeDefined();
  await expect(
    short((routes) => {
      routes[`/api/v1/issues/${issue}`] = [
        { at: created, value: { title: "Move the cache to git" } },
      ];
      routes[searchPath("Move cache")] = [{ at: created, value: { results: [] } }];
    })
  ).rejects.toThrow(/owner's answer in judge evidence/);
});

async function commitFixtureCheckout(checkout: string) {
  const git = async (...args: string[]) => {
    const child = Bun.spawn(
      [
        "git",
        "-c",
        "user.name=fixture",
        "-c",
        "user.email=fixture@example.test",
        ...args,
      ],
      {
        cwd: checkout,
        env: { ...process.env, GIT_CONFIG_GLOBAL: "/dev/null", GIT_CONFIG_NOSYSTEM: "1" },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    if (code !== 0) throw new Error(stderr);
    return stdout.trim();
  };
  await git("init", "--template=", "-q");
  await git("add", "--", "skills");
  const tree = await git("write-tree");
  const revision = await git("commit-tree", tree, "-m", "fixture");
  await git("update-ref", "HEAD", revision);
  return revision;
}

interface CommandFixture {
  root: string;
  dirtyCheckout: string;
  revision: string;
  args(pin: string, out: string, checkoutPath?: string): string[];
  read(path: string, at?: string): Promise<unknown>;
  bin: string;
}

async function commandFixture(): Promise<CommandFixture> {
  const root = commandRoot;
  const checkout = join(root, "checkout");
  const lib = join(checkout, "skills/owner-proxy/scripts/lib");
  const support = join(checkout, "skills/dispatch-decision-support");
  const corpus = join(root, "corpus");
  const bin = join(root, "cli-bin");
  const outputs = ["wrong", "out", "dirty", "cli-dated", "cli-later", "cli-wrong-principal"];
  await Promise.all(
    [lib, support, corpus, bin, ...outputs.map((out) => join(root, out))].map((path) =>
      mkdir(path, { recursive: true })
    )
  );
  const packetModule = `
export const decisionEvidenceCut = (item) => new Date(Date.parse(item.arrived) - 1).toISOString();
export async function dispatchFacts(work, email, get) {
  const { title } = await get("/api/v1/issues/" + work.issue, work.evidence_at);
  return { subject: "Question", evidence: [{ link: "dispatch://" + work.issue, text: title }] };
}
export async function dispatchArgument(work, get) {
  return (await get("/api/v1/asks/" + work.id)).ask.question;
}
`;
  const { row, routes, request } = questionFixture();
  const pinnedTarget = { issue, project: "CUT", id: target, artifact: "pinned-fixture" };
  const askModule = `
export function dispatchAskTarget(ref) {
  if (ref !== ${JSON.stringify(`dispatch://${issue}/ask/${target}`)}) throw new Error("wrong ask");
  return ${JSON.stringify(pinnedTarget)};
}
export function dispatchItemRoot(item) {
  return { link: "dispatch://" + item.issue, path: "/api/v1/issues/" + item.issue };
}
`;
  const args = (pin: string, out: string, checkoutPath = checkout) => [
    "--corpus",
    corpus,
    "--out",
    join(root, out),
    "--owner-github",
    owner.github,
    "--principles",
    join(root, "principles.json"),
    "--roster",
    join(root, "roster.json"),
    "--checkout",
    checkoutPath,
    "--revision",
    pin,
  ];
  const dated = source(routes);
  const read = async (path: string, time?: string) => {
    if (path === "/api/v1/whoami" && time === undefined) return tapePrincipal;
    if (time === undefined) throw new Error(`Unexpected undated Dispatch request: ${path}`);
    return dated.read(path, time);
  };
  const targetPath = `/api/v1/asks/${target}`;
  const issuePath = `/api/v1/issues/${issue}`;
  const search = new URLSearchParams({ q: title, project: "CUT", kind: "ask", limit: "20" });
  const at = (path: string, time: string) => {
    const url = new URL(path, "https://fixture.invalid");
    url.searchParams.set("as_of", time);
    return url.pathname + url.search;
  };
  const quote = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;
  const reply = (value: unknown) => `printf '%s\\n' ${quote(JSON.stringify(value))}`;
  const late = { ask: { ...request, edited_at: "2026-03-02T10:00:00.000001Z" } };
  const issueReply = await read(issuePath, cut);
  const dispatchScript = `#!/bin/sh
[ "$#" -eq 3 ] && [ "$1 $2" = "api --path" ] || exit 9
printf '%s\\n' "$3" >> "$C8_FIXTURE_REQUESTS"
case "$3" in
/api/v1/whoami)
  if [ "\${C8_FIXTURE_WRONG_PRINCIPAL:-0}" = 1 ]; then ${reply(otherPrincipal)}; else ${reply(tapePrincipal)}; fi ;;
${quote(at(targetPath, edited))})
  if [ "\${C8_FIXTURE_POSTDATED:-0}" = 1 ]; then ${reply(late)}; else ${reply({ ask: request })}; fi ;;
${quote(at(issuePath, cut))}) ${reply(issueReply)} ;;
${quote(at(`${issuePath}/asks`, cut))}) ${reply([])} ;;
${quote(at(`/api/v1/search?${search}`, cut))}) ${reply({ results: [] })} ;;
*) printf 'Unexpected dated Dispatch request: %s\\n' "$3" >&2; exit 4 ;;
esac
`;
  const [revision] = await Promise.all([
    Promise.all([
      writeFile(join(support, "SKILL.md"), "fixture\n"),
      writeFile(join(lib, "judge-packet.ts"), packetModule),
      writeFile(join(lib, "dispatch-ask.ts"), askModule),
    ]).then(() => commitFixtureCheckout(checkout)),
    writeFile(
      join(corpus, "snapshot.json"),
      JSON.stringify({
        person: owner.email,
        throughEventId: 1,
        eventsRead: 1,
        keptEvents: 1,
        readStartedAt: created,
        readFinishedAt: answered,
        reserveList: null,
      })
    ),
    writeFile(join(corpus, "corpus.jsonl"), JSON.stringify(row)),
    writeFile(join(root, "roster.json"), JSON.stringify([row.caseId])),
    writeFile(join(root, "principles.json"), "[]"),
    writeFile(join(bin, "dispatch"), dispatchScript, { mode: 0o700 }),
  ]);
  const dirtyCheckout = join(root, "dirty-checkout");
  await cp(checkout, dirtyCheckout, { recursive: true });
  await writeFile(
    join(dirtyCheckout, "skills/owner-proxy/scripts/lib/judge-packet.ts"),
    "export const changed = true;\n"
  );
  return { root, dirtyCheckout, revision, args, read, bin };
}

let fixture: CommandFixture;
beforeAll(async () => {
  fixture = await commandFixture();
});

test("the command loads the builder from the named clean checkout and revision", async () => {
  const { root, dirtyCheckout, revision, args, read } = fixture;
  const run = (pin: string, out: string) => runPacketSeal(args(pin, out), read);
  const wrong = await run("0".repeat(40), "wrong");
  expect(wrong).toMatchObject({
    code: 2,
    message: expect.stringContaining("does not match the round revision"),
  });
  expect(await run(revision, "out")).toEqual({
    code: 0,
    message: "1 dated cases sealed with separate scoring labels.",
  });
  const [prepared] = await Bun.file(join(root, "out/cases.json")).json();
  expect(prepared).toMatchObject({
    sealedWith: revision,
    dispatch: { sourcePrincipal: tapePrincipal },
    facts: {
      item: { artifact: "pinned-fixture" },
      facts: { evidence: [{ link: `dispatch://${issue}`, text: title }] },
    },
  });
  expect(prepared.argument.argument).toBe(question);
  expect(await runPacketSeal(args(revision, "dirty", dirtyCheckout), read)).toMatchObject({
    code: 2,
    message: expect.stringContaining("uncommitted skill changes"),
  });
});

async function runExternalSeal(out: string, { postdated = false, wrongPrincipal = false } = {}) {
  const { root, revision, args, bin } = fixture;
  const child = Bun.spawn(
    [process.execPath, join(import.meta.dir, "../c8-packets.ts"), ...args(revision, out)],
    {
      env: {
        ...process.env,
        PATH: `${bin}:${process.env.PATH}`,
        C8_FIXTURE_POSTDATED: postdated ? "1" : "0",
        C8_FIXTURE_WRONG_PRINCIPAL: wrongPrincipal ? "1" : "0",
        C8_FIXTURE_REQUESTS: join(root, out, "requests.log"),
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  return { code, stdout: stdout.trim(), stderr };
}

test("the external C8 sealer reads the native cutoff and refuses a postdated ask", async () => {
  const { root } = fixture;
  const [dated, later] = await Promise.all([
    runExternalSeal("cli-dated"),
    runExternalSeal("cli-later", { postdated: true }),
  ]);
  expect(dated).toEqual({
    code: 0,
    stdout: "1 dated cases sealed with separate scoring labels.",
    stderr: "",
  });
  const requests = await Bun.file(join(root, "cli-dated/requests.log")).text();
  expect(requests.split("\n")[0]).toBe("/api/v1/whoami");
  const [packet] = await Bun.file(join(root, "cli-dated/cases.json")).json();
  expect(packet).toMatchObject({
    facts: { item: { evidence_at: cut }, facts: { evidence: [{ text: title }] } },
    sources: [{ operation: `/api/v1/issues/${issue}`, at: cut, value: { title } }],
    dispatch: { askedAt: edited, sourcePrincipal: tapePrincipal },
  });
  expect(later).toEqual({
    code: 2,
    stdout: "",
    stderr: expect.stringContaining("the as-of ask was revised after the request"),
  });
  expect(await Bun.file(join(root, "cli-later/cases.json")).exists()).toBe(false);
});

test("the external C8 sealer refuses another owner before reading or writing dated evidence", async () => {
  const out = "cli-wrong-principal";
  const result = await runExternalSeal(out, { wrongPrincipal: true });
  expect(result).toEqual({
    code: 2,
    stdout: "",
    stderr: expect.stringContaining("wrong principal"),
  });
  const directory = join(fixture.root, out);
  expect(await Bun.file(join(directory, "requests.log")).text()).toBe("/api/v1/whoami\n");
  expect(await Bun.file(join(directory, "cases.json")).exists()).toBe(false);
  expect(await Bun.file(join(directory, "labels.json")).exists()).toBe(false);
});

const sampledAskId = "a2839825-a6b1-4588-b5bd-1f96d633fb47";
const sampledAsk = `dispatch://${issue}/ask/${sampledAskId}`;
const sampleOpened = "2026-03-02T10:02:00.000Z";
const sampleFixed = "2026-03-02T09:59:59.000Z";
const sampleSourceObserved = "2026-03-02T10:00:30.000Z";
const sampleSession = "6f1c4d2e-0000-4000-8000-000000000001";
const answerBlock = "4cc207bf-9f30-4207-8adb-993c44855057";
const choice = "Keep for a week";

async function answeredSample(sourceAsk: unknown) {
  const native = askItem(sourceAsk, "question");
  if (!native.arrived) throw new Error("The native sample fixture needs its arrival date");
  const candidate: SampleCandidate = {
    key: native.item,
    kind: "questions",
    project: native.project,
    revision: JSON.stringify(native.revision),
    source: "dispatch",
    arrivedAt: native.arrived,
    sourceObservedAt: sampleSourceObserved,
    question,
    options: options.map(({ label }) => label),
    multiple: false,
    mode: "decide",
    verdict: { category: "act", choice: "Prune after three days", text: "Private verdict." },
    verdictEntry: "01JN000000000000000000000A",
  };
  const wakeId = "sample-wake";
  const journal: SampleJournalRecord[] = [];
  const [selected] = await recordSampleWake(
    { wakeId, wokeAt: sampleFixed, share: 1, items: [candidate] },
    async (record) => {
      journal.push(record);
    },
    () => 0
  );
  if (!selected) throw new Error("The sample fixture did not draw its item");
  const sample = fixSample(selected, sampleFixed);
  const identity = identityOf(sample.item);
  journal.push(
    { type: "fixed", wakeId, sample },
    {
      type: "opening",
      wakeId,
      identity,
      hash: sample.hash,
      attempt: 1,
      key: sampleRequestKey(wakeId, identity),
      request: neutralSampleAsk(sample.item, owner.email, issue),
      authScope: owner.email,
      session: sampleSession,
      at: sampleFixed,
    },
    {
      type: "opened",
      wakeId,
      identity,
      hash: sample.hash,
      ask: sampledAsk,
      session: sampleSession,
      openedAt: sampleOpened,
      openedEventId: 2,
    },
    {
      type: "answer",
      ask: sampledAsk,
      answer: {
        ask: sampledAsk,
        actor: { kind: "user", id: owner.email },
        user: owner.email,
        at: answered,
        choice,
      },
    }
  );
  return journal;
}

async function sealAnsweredSample(sourceAsk: unknown, routes: Routes) {
  const journal = await answeredSample(sourceAsk);
  const [draw] = answeredRoundDraws(journal, owner.email, sampleOpened, answered);
  if (!draw) throw new Error("The sample fixture did not record its owner's answer");
  const row: CaseRow = {
    ...questionFixture().row,
    caseId: "answered-sample",
    eventId: 3,
    askId: sampledAskId,
    decisionRequestedAt: sampleOpened,
    askCreatedAt: sampleOpened,
    answerBlockId: answerBlock,
  };
  const { builder } = fixtureBuilder();
  const production = { ...builder, dispatchFacts, dispatchArgument };
  const { prepared, label } = await sealSampledCase(
    row,
    draw,
    owner,
    history,
    production,
    source(routes)
  );
  expect(label).toMatchObject({
    caseId: row.caseId,
    answerRef: `${sampledAsk}#b-${answerBlock}`,
    answeredAt: answered,
    options: [choice],
    sampled: true,
  });
  verifyRoundSamples([{ input: prepared, label }], journal, owner.email, sampleOpened, answered);
  return prepared;
}

test("C9 sample sealing uses the answered question revision even when the worker clock is behind", async () => {
  const { routes } = questionFixture();
  const search = searchPath(title);
  routes[search] = [
    { at: beforeAsk.created_at, value: { results: [] } },
    ...(routes[search] ?? []),
  ];
  const sourceAsk = {
    id: target,
    issue_key: issue,
    kind: "question",
    created_at: created,
    edited_at: edited,
  };
  const prepared = await sealAnsweredSample(sourceAsk, routes);
  expect(prepared.dispatch.sourcePrincipal).toEqual(tapePrincipal);
  expect(prepared.facts.item).toMatchObject({
    arrived: edited,
    revision: edited,
    evidence_at: cut,
  });
  expect(prepared.argument.argument).toContain(question);
  expect(prepared.argument.argument).not.toContain("PRE-EDIT FRAMING");
});

test("C9 sample sealing supports a project artifact request", async () => {
  const project = "CUT";
  const artifact = "58562cf1-5910-4aa8-9ade-58572cb6d134";
  const artifactPath = `/api/v1/artifacts/${artifact}`;
  const sourceAsk = {
    id: target,
    issue_key: null,
    artifact_id: artifact,
    project,
    kind: "question",
    created_at: created,
    edited_at: null,
    asked_of_at: null,
    answer: null,
    question,
    options,
    anchor: { version: 1 },
  };
  const document = "The daily job writes one compressed archive.";
  const prepared = await sealAnsweredSample(sourceAsk, {
    [`/api/v1/asks/${target}`]: [{ at: created, value: { ask: sourceAsk } }],
    [artifactPath]: [
      {
        at: beforeAsk.created_at,
        value: {
          id: artifact,
          project,
          issue_key: null,
          slug: "notes-md",
          name: "notes.md",
          versions: [{ number: 1 }],
        },
      },
    ],
    [`${artifactPath}/versions/1`]: [
      { at: beforeAsk.created_at, value: { number: 1, markdown: document } },
    ],
    [`${artifactPath}/comments`]: [{ at: beforeAsk.created_at, value: [] }],
  });
  expect(prepared.facts.item).toMatchObject({
    item: `dispatch://${project}/artifact/${artifact}/ask/${target}`,
    project,
    artifact,
  });
  expect(prepared.facts.facts.evidence).toContainEqual({
    link: `dispatch://${project}/artifact/${artifact}@v1`,
    text: document,
  });
});

test("C9 sample reconciliation rejects a sealed packet from before the answered revision", async () => {
  const sourceAsk = {
    id: target,
    issue_key: issue,
    kind: "question",
    created_at: created,
    edited_at: edited,
  };
  const journal = await answeredSample(sourceAsk);
  const input = {
    caseId: "answered-sample",
    facts: {
      item: {
        item: `dispatch://${issue}/ask/${target}`,
        kind: "questions" as const,
        revision: edited,
      },
    },
  };
  const label = Object.freeze({
    answerRef: `${sampledAsk}#b-${answerBlock}`,
    answeredAt: answered,
    options: [choice],
  });
  const sampled = verifyRoundSamples(
    [{ input, label }],
    journal,
    owner.email,
    sampleOpened,
    answered
  );
  expect([...sampled]).toEqual(["answered-sample"]);
  expect(label).not.toHaveProperty("sampled");
  const stale = { ...input, facts: { item: { ...input.facts.item, revision: null } } };
  expect(() =>
    verifyRoundSamples([{ input: stale, label }], journal, owner.email, sampleOpened, answered)
  ).toThrow();
});

const fixtureCheckout = temporaryDirectory("c8-production-checkout-");
let committedCheckout: Promise<string> | undefined;

async function writeApprovalJudge() {
  const checkout = fixtureCheckout;
  const scripts = join(checkout, "skills/owner-proxy/scripts");
  const lib = join(scripts, "lib");
  await mkdir(lib, { recursive: true });
  await Promise.all([
    writeFile(
      join(lib, "judge-packet.ts"),
      `export const decisionEvidenceCut = (item) => item.evidence_at;
export function dispatchFacts() { throw new Error("Expected sealed facts"); }
export function dispatchArgument() { throw new Error("Expected a sealed argument"); }
`
    ),
    writeFile(
      join(lib, "ledger.ts"),
      "export const openLedger = (path) => ({ readDays: () => Bun.file(path).json() });\n"
    ),
    writeFile(
      join(scripts, "owner-proxy.ts"),
      `
import { createHash, randomUUID } from "node:crypto";
import { mkdir } from "node:fs/promises";
import { dirname, join } from "node:path";

const config = Bun.argv[Bun.argv.indexOf("--config") + 1];
const { ledger } = await Bun.file(config).json();
await Bun.write(join(dirname(dirname(dirname(ledger))), "judge-started"), "started");
const work = await Bun.stdin.json();
const path = ${JSON.stringify(precedentPath)} + "?as_of=" + encodeURIComponent(work.evidence_at);
await Bun.spawn(["dispatch", "api", "--path", path], { stdout: "ignore", stderr: "ignore" }).exited;

const session = randomUUID();
const verdict = { verdict: "act", action: "approve", act_text: "Approved." };
const commitment = {
  judge_session: session,
  verdict_before_at: ${JSON.stringify(created)},
  verdict_before_hash: createHash("sha256").update(JSON.stringify(verdict)).digest("hex"),
};
const directory = join(dirname(ledger), "legion/owner-proxy/judges", session);
await mkdir(directory, { recursive: true });
const reads = [
  { name: "owner_proxy_facts", value: await Bun.file(join(work.packetDir, "facts.json")).json() },
  { name: "dispatch_decision_support", value: [] },
  { name: "owner_proxy_instructions", value: {} },
].map((row) => ({ ...row, at: work.evidence_at }));
reads.push({
  name: "owner_proxy_argument",
  value: await Bun.file(join(work.packetDir, "argument.json")).json(),
  at: commitment.verdict_before_at,
});
await Bun.write(join(directory, "reads.jsonl"), reads.map((row) => JSON.stringify(row)).join("\\n"));
await Bun.write(ledger, JSON.stringify([
  { ...commitment, type: "verdict_before", verdict_before: verdict },
  { ...commitment, type: "verdict", mode: "shadow", ...verdict },
]));
console.log(JSON.stringify({ session }));
`
    ),
  ]);
  return commitFixtureCheckout(checkout);
}

const trustedReplay = {
  ...replay,
  dispatch: { ...replay.dispatch, sourcePrincipal: tapePrincipal },
};

async function runApprovalRound(
  root: string,
  options: string[] = [],
  useTape = false,
  docket: readonly (typeof replay)[] = [trustedReplay],
  pin?: { checkout: string; revision: string }
) {
  const checkout = pin?.checkout ?? fixtureCheckout;
  let revision = pin?.revision;
  if (revision === undefined) {
    committedCheckout ??= writeApprovalJudge();
    revision = await committedCheckout;
  }
  const cases = join(root, "cases.json");
  const labels = join(root, "labels.json");
  const out = join(root, "out");
  await Promise.all([
    writeFile(
      cases,
      JSON.stringify(
        useTape
          ? docket
          : docket.map((row) => ({ ...row, dispatch: { ...row.dispatch, reads: [] } }))
      )
    ),
    writeFile(
      labels,
      JSON.stringify(
        docket.map(({ caseId }) => ({
          caseId,
          answeredAt: answered,
          action: "approve",
          options: [],
        }))
      )
    ),
  ]);
  const argv = [
    "--cases",
    cases,
    "--labels",
    labels,
    "--checkout",
    checkout,
    "--revision",
    revision,
    "--cut",
    cut,
    "--out",
    out,
    "--model",
    "fixture-model",
    "--approval-minimum",
    "1",
    "--question-minimum",
    "1",
    ...options,
  ];
  const code = await ownReplay((launchJudge) =>
    runProductionRound(argv, { replaySocket: datedDispatch.replaySocket, launchJudge })
  );
  return { code, report: await Bun.file(join(out, "production-round.json")).json() };
}

test("C8 production round refuses to score an uncaptured dated read", async () => {
  const { code, report } = await runApprovalRound(productionDirectory());
  expect(code).toBe(2);
  expect(report.dispatchCoverage).toEqual({ mode: "strict", source: "sealed-tape", tapePrincipal });
  expect(report.rounds.map(({ kind }: { kind: string }) => kind)).toEqual(["questions"]);
  expect(report.readings[replay.caseId]).toEqual([]);
  expect(report.faults).toHaveLength(3);
  for (const fault of report.faults) {
    expect(fault).toMatchObject({
      caseId: replay.caseId,
      kind: "approvals",
      reason: expect.stringContaining(`dated Dispatch reads uncaptured: ${precedentPath} (miss)`),
    });
  }
});

test("C8 production round scores a complete sealed tape without a socket principal", async () => {
  const mixedCaseOwner = { ...trustedReplay, owner: { ...owner, email: "Owner@Example.Test" } };
  const { code, report } = await runApprovalRound(productionDirectory(), [], true, [
    mixedCaseOwner,
  ]);
  expect(code).toBe(0);
  expect(report.owner).toBe(owner.email);
  expect(report.dispatchCoverage).toEqual({ mode: "strict", source: "sealed-tape", tapePrincipal });
  expect(report.readings[replay.caseId]).toHaveLength(3);
  expect(report.rounds[0]).toMatchObject({ kind: "approvals", total: 1, agreement: 1 });
});

const agentPrincipal = {
  cut: null,
  kind: "agent",
  owner: "owner@example.test",
  project: null,
  scopes: ["person", "read"],
  service: null,
  session: "ses_fixture",
  member_kind: "full",
  project_scope: "person",
  sign_in_required: false,
};

function approvalRoundSocket(whoami: () => Response) {
  const requests: string[] = [];
  const fixture = datedDispatch.open((request) => {
    const url = new URL(request.url);
    requests.push(`${request.method} ${url.pathname}`);
    if (request.method !== "GET") return new Response(null, { status: 405 });
    if (url.pathname === "/api/v1/whoami" && !url.search) return whoami();
    if (
      url.pathname === precedentPath &&
      url.searchParams.get("as_of") === replay.dispatch.askedAt
    ) {
      return Response.json({ note: "Earlier approval criteria." });
    }
    return new Response(null, { status: 500 });
  });
  return { ...fixture, requests };
}

test.each([
  ["a missing identity", [replay]],
  [
    "a different owner on the second case",
    [
      trustedReplay,
      {
        ...replay,
        caseId: "different-tape-owner",
        dispatch: { ...replay.dispatch, sourcePrincipal: otherPrincipal },
      },
    ],
  ],
] as const)("C8 production rejects a tape with %s even with an owner socket", async (_, docket) => {
  const { socket, close, requests } = approvalRoundSocket(() => Response.json(ownerPrincipal));
  const directory = productionDirectory();
  try {
    await expect(
      runApprovalRound(directory, ["--dispatch-read-socket", socket], true, docket, {
        checkout: directory,
        revision: "0".repeat(40),
      })
    ).rejects.toThrow(/sealed tape.*verified owner principal/i);
    expect(requests).toEqual([]);
    expect(await Bun.file(join(directory, "judge-started")).exists()).toBe(false);
    expect(await Bun.file(join(directory, "out", "production-round.json")).exists()).toBe(false);
  } finally {
    close();
  }
});

test.each([
  [
    "another owner",
    () => Response.json({ ...ownerPrincipal, login: "other@example.test" }),
    undefined,
  ],
  [
    "a restricted member",
    () => Response.json({ ...ownerPrincipal, member_kind: "restricted" }),
    undefined,
  ],
  [
    "an unknown member kind",
    () => Response.json({ ...ownerPrincipal, member_kind: undefined }),
    undefined,
  ],
  ["no person scope", () => Response.json({ ...ownerPrincipal, scopes: [] }), undefined],
  [
    "a named project grant",
    () =>
      Response.json({
        ...agentPrincipal,
        project: "TEST",
        project_scope: "named",
        visible_projects: ["PUBLIC", "TEST"],
      }),
    ["PUBLIC", "TEST"],
  ],
  [
    "a person-scoped token with unproved project visibility",
    () => Response.json(agentPrincipal),
    null,
  ],
  [
    "a legacy token with unproved project visibility",
    () => Response.json({ ...agentPrincipal, session: null, project_scope: undefined }),
    undefined,
  ],
  ["the sealed identity shape", () => Response.json({ email: "owner@example.test" }), undefined],
  ["an unreadable identity", () => new Response(null, { status: 403 }), undefined],
] as const)(
  "C8 production round refuses a dated socket with %s before running the judge",
  async (_, whoami, visibleProjects) => {
    const { socket, close, requests } = approvalRoundSocket(whoami);
    const directory = productionDirectory();
    try {
      await expect(
        runApprovalRound(directory, ["--dispatch-read-socket", socket], false, [trustedReplay], {
          checkout: directory,
          revision: "0".repeat(40),
        })
      ).rejects.toThrow(/wrong principal|Could not read the native principal/);
      expect(requests).toEqual(["GET /api/v1/whoami"]);
      expect(await Bun.file(join(directory, "judge-started")).exists()).toBe(false);
      expect(await Bun.file(join(directory, "out", "production-round.json")).exists()).toBe(false);
      if (visibleProjects !== undefined) {
        const evidence = await Bun.file(
          join(directory, "out", "dispatch-principal-refusal.json")
        ).json();
        expect(evidence).toMatchObject({
          reason: "wrong principal",
          principal: {
            kind: "agent",
            owner: "owner@example.test",
            session: "ses_fixture",
            visible_projects: visibleProjects,
          },
        });
      }
    } finally {
      close();
    }
  }
);

test("C8 production round scores a covered case and records its dated source", async () => {
  const { socket, close, requests } = approvalRoundSocket(() => Response.json(ownerPrincipal));
  const directory = productionDirectory();
  try {
    const { code, report } = await runApprovalRound(directory, ["--dispatch-read-socket", socket]);
    expect(code).toBe(0);
    expect(report.owner).toBe(owner.email);
    expect(requests).toEqual([
      "GET /api/v1/whoami",
      `GET ${precedentPath}`,
      `GET ${precedentPath}`,
      `GET ${precedentPath}`,
    ]);
    expect(report.registration).toBe("unregistered");
    expect(report.faults).toEqual([]);
    expect(report.readings[replay.caseId]).toHaveLength(3);
    for (const attempt of report.readings[replay.caseId]) {
      expect(attempt.dispatch).toMatchObject([
        {
          operation: precedentPath,
          servedAt: replay.dispatch.askedAt,
          value: { note: "Earlier approval criteria." },
        },
      ]);
    }
    expect(report.rounds[0]).toMatchObject({
      kind: "approvals",
      total: 1,
      eligible: 1,
      state: "unmet",
      agreement: 1,
      baseline: { name: "always_approve", counted: 1, agreement: 1 },
    });
    expect(report.rounds[0].cases[0].attempts).toHaveLength(3);
    expect(report.dispatchCoverage).toEqual({
      mode: "strict",
      source: "sealed-tape-and-dated-dispatch",
      principal: ownerPrincipal,
      tapePrincipal,
    });
    const attempts = await Bun.file(join(directory, "out", "production-attempts.json")).json();
    expect(attempts.dispatchCoverage).toEqual(report.dispatchCoverage);
    expect(JSON.stringify(report)).not.toContain(socket);
  } finally {
    close();
  }
});
