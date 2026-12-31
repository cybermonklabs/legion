import { expect, test } from "bun:test";
import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { type PacketBuilder, prepareCase } from "../c8-packets";
import { runProductionRound } from "../c8-production";
import { makeReplayDispatch, replayOperation } from "../judge-replay";
import { PrinciplesHistory } from "../owner-principles";
import { auditPreparedReplay } from "../production-attempt";
import { precedentPath, replay } from "./c6-staged-fixture";

const owner = { email: "owner@example.test", github: "example-owner" };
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
  return { read, log };
}

/**
 * A small packet builder with its own fixed format: the issue title and the owner's comments read
 * at the item's evidence time, and the late argument as the question and one line per option.
 */
function fixtureBuilder() {
  const calls: { work: Record<string, unknown>; reads: string[] }[] = [];
  const builder: PacketBuilder = {
    revision: "fixture-revision",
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
    [`/api/v1/issues/${issue}`]: [{ at: "2026-02-01T00:00:00.000Z", value: { title } }],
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
  return { row, routes, prior };
}

const history = PrinciplesHistory.parse([]);
const commandRoot = temporaryDirectory("c8 packets [x] 'q' ", { root: bunModuleRoot() });
const productionDirectory = temporaryDirectories("c8 round", {
  root: bunModuleRoot({ outsideRepository: true }),
});
const socketDirectory = temporaryDirectories("c8 dated source", { root: "/tmp" });

test("an edited question keeps earlier owner words, seals the dated request, and leaves its framing late", async () => {
  const { row, routes } = questionFixture();
  const { builder, calls } = fixtureBuilder();
  const dated = source(routes);
  const { prepared, label } = await prepareCase(row, owner, history, builder, dated.read);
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
    await expect(prepareCase(row, owner, history, builder, source(routes).read)).rejects.toThrow(
      reason
    );
  }
});

test("the support tape holds the reader's issue asks and the fallback lookup at the decision cut", async () => {
  const { row, routes, prior } = questionFixture();
  const { prepared } = await prepareCase(
    row,
    owner,
    history,
    fixtureBuilder().builder,
    source(routes).read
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
  const { prepared } = await prepareCase(row, owner, history, builder, source(routes).read);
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
    return prepareCase(row, owner, history_, fixtureBuilder().builder, source(routes).read);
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
      source(fixture.routes).read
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
    return prepareCase(row, owner, history, fixtureBuilder().builder, source(routes).read);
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

function commitFixtureCheckout(checkout: string) {
  const git = (...args: string[]) => {
    const result = Bun.spawnSync(
      ["git", "-c", "user.name=fixture", "-c", "user.email=fixture@example.test", ...args],
      { cwd: checkout }
    );
    if (result.exitCode !== 0) throw new Error(result.stderr.toString());
    return result.stdout.toString().trim();
  };
  git("init", "-q");
  git("add", ".");
  git("commit", "-q", "-m", "fixture");
  return git("rev-parse", "HEAD");
}

test("the command loads the builder from the named clean checkout and revision", async () => {
  const root = commandRoot;
  const checkout = join(root, "checkout");
  const lib = join(checkout, "skills/owner-proxy/scripts/lib");
  await mkdir(lib, { recursive: true });
  await mkdir(join(checkout, "skills/dispatch-decision-support"), { recursive: true });
  await writeFile(join(checkout, "skills/dispatch-decision-support/SKILL.md"), "fixture\n");
  await writeFile(
    join(lib, "judge-packet.ts"),
    `
export const decisionEvidenceCut = (item) => new Date(Date.parse(item.arrived) - 1).toISOString();
export async function dispatchFacts(work, email, get) {
  const { title } = await get("/api/v1/issues/" + work.issue, work.evidence_at);
  return { subject: "Question", evidence: [{ link: "dispatch://" + work.issue, text: title }] };
}
export async function dispatchArgument(work, get) {
  return (await get("/api/v1/asks/" + work.id)).ask.question;
}
`
  );
  const revision = commitFixtureCheckout(checkout);
  const { row, routes } = questionFixture();
  const bin = join(root, "bin");
  await mkdir(bin);
  await writeFile(
    join(bin, "dispatch"),
    `#!${process.execPath}
const routes = ${JSON.stringify(routes)};
const url = new URL(Bun.argv[4], "https://example.invalid");
if (Bun.argv[2] !== "api" || Bun.argv[3] !== "--path" || Bun.argv.length !== 5) process.exit(9);
const at = url.searchParams.get("as_of");
url.searchParams.delete("as_of");
url.searchParams.sort();
const latest = (routes[url.pathname + url.search] ?? []).filter((entry) => Date.parse(entry.at) <= Date.parse(at)).sort((a, b) => Date.parse(b.at) - Date.parse(a.at))[0];
if (!latest) process.exit(4);
console.log(JSON.stringify(latest.value));
`,
    { mode: 0o700 }
  );
  const corpus = join(root, "corpus");
  await mkdir(corpus);
  await Promise.all([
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
  ]);
  const run = async (pin: string, out: string) => {
    await mkdir(join(root, out));
    const child = Bun.spawn(
      [
        process.execPath,
        join(import.meta.dir, "../c8-packets.ts"),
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
        checkout,
        "--revision",
        pin,
      ],
      {
        env: { ...process.env, PATH: `${bin}:${process.env.PATH}` },
        stdout: "ignore",
        stderr: "pipe",
      }
    );
    const [stderr, code] = await Promise.all([new Response(child.stderr).text(), child.exited]);
    return { stderr, code };
  };
  expect(await run("0".repeat(40), "wrong")).toMatchObject({
    code: 2,
    stderr: expect.stringContaining("does not match the round revision"),
  });
  expect(await run(revision, "out")).toEqual({ stderr: "", code: 0 });
  const [prepared] = await Bun.file(join(root, "out/cases.json")).json();
  expect(prepared).toMatchObject({
    sealedWith: revision,
    facts: { facts: { evidence: [{ link: `dispatch://${issue}`, text: title }] } },
  });
  expect(prepared.argument.argument).toBe(question);
  await writeFile(join(lib, "judge-packet.ts"), "export const changed = true;\n");
  expect(await run(revision, "dirty")).toMatchObject({
    code: 2,
    stderr: expect.stringContaining("uncommitted skill changes"),
  });
});

async function runApprovalRound(root: string, options: string[] = []) {
  const checkout = join(root, "checkout");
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
const work = await Bun.stdin.json();
const path = ${JSON.stringify(precedentPath)} + "?as_of=" + encodeURIComponent(work.evidence_at);
Bun.spawnSync([join(dirname(ledger), "bin", "dispatch"), "api", "--path", path], {
  stdout: "ignore",
  stderr: "ignore",
});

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
  const revision = commitFixtureCheckout(checkout);
  const cases = join(root, "cases.json");
  const labels = join(root, "labels.json");
  const out = join(root, "out");
  await Promise.all([
    writeFile(cases, JSON.stringify([{ ...replay, dispatch: { ...replay.dispatch, reads: [] } }])),
    writeFile(
      labels,
      JSON.stringify([
        { caseId: replay.caseId, answeredAt: answered, action: "approve", options: [] },
      ])
    ),
  ]);
  const code = await runProductionRound([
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
  ]);
  return { code, report: await Bun.file(join(out, "production-round.json")).json() };
}

test("C8 production round refuses to score an uncaptured dated read by default", async () => {
  const { code, report } = await runApprovalRound(productionDirectory());
  expect(code).toBe(2);
  expect(report.dispatchCoverage).toEqual({ mode: "strict", source: "sealed-tape" });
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

test("C8 production round scores a covered case and records its dated source", async () => {
  const socket = join(socketDirectory(), "read");
  const server = Bun.serve({
    unix: socket,
    fetch(request) {
      const url = new URL(request.url);
      if (
        request.method !== "GET" ||
        url.pathname !== precedentPath ||
        url.searchParams.get("as_of") !== replay.dispatch.askedAt
      ) {
        return new Response(null, { status: 500 });
      }
      return Response.json({ note: "Earlier approval criteria." });
    },
  });
  try {
    const { code, report } = await runApprovalRound(productionDirectory(), [
      "--require-complete-dispatch",
      "--dispatch-read-socket",
      socket,
    ]);
    expect(code).toBe(0);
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
    });
    expect(JSON.stringify(report)).not.toContain(socket);
  } finally {
    await server.stop(true);
  }
});
