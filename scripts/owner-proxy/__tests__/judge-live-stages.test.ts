import { afterAll, beforeAll, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { copyFile, mkdir, rm, writeFile } from "node:fs/promises";
import { basename, dirname, join } from "node:path";
import { Worker } from "node:worker_threads";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import type { LiveStageDispatchRoute } from "./fixtures/live-stage-dispatch.ts";
import { privateJudgeEnvironment } from "./fixtures/private-judge-environment.ts";

const sourceSkills = join(import.meta.dir, "../../../skills");
const sourceScripts = join(sourceSkills, "owner-proxy", "scripts");
const sourceLib = join(sourceScripts, "lib");
const activeQueueWorkers = new Set<() => Promise<number>>();
afterAll(async () => {
  await Promise.all([...activeQueueWorkers].map((stop) => stop()));
});
const scratch = temporaryDirectory("owner-proxy-live-stage", { root: memoryRoot() });
const fixtureSkills = join(scratch, "skills");
const fixtureLib = join(fixtureSkills, "owner-proxy", "scripts", "lib");
const cli = join(fixtureLib, "owner-proxy.ts");
const queue = join(fixtureLib, "queue-fixture.ts");
const dispatchPreload = join(import.meta.dir, "fixtures", "live-stage-dispatch.ts");
const preparationAdvanceMs = 60_000;
const askId = "01222222-1111-4222-8333-444444444444";
const issue = "dispatch://TEST-42";
const item = `${issue}/ask/${askId}`;
const arrived = "2026-01-02T00:00:00.000Z";
const cut = "2026-01-01T23:59:59.999999Z";
const movedAt = "2026-01-02T01:00:00.000Z";
const movedCut = "2026-01-02T00:59:59.999999Z";
const newEvidenceAt = "2026-01-02T00:30:00.000Z";
const newEvidence = {
  id: "01222222-1111-4222-8333-999999999999",
  author: { id: "owner@example.test" },
  body: "The queue has capacity after the review.",
  created_at: newEvidenceAt,
};
const approvalDocument = {
  artifact_id: "01222222-1111-4222-8333-aaaaaaaaaaaa",
  name: "queue.md",
  version: 2,
  requested_version: 2,
};
const revisedQuestion = "Can we keep the existing queue after the capacity review?";
const sensitive = "The proposed step opens an outside account.";
const title = "Build queue selection";
const currentPrinciple = "Prefer the existing build queue while it has capacity.";
const alwaysAsk = "approve a purchase over the configured limit";
const projectSpec = "dispatch://TEST/artifact/spec-queue-md";
const projectSpecId = "01222222-1111-4222-8333-555555555555";
const provision = "Run the restore drill before switching queues.";
const provisionLink = `dispatch://TEST/artifact/${projectSpecId}@v2#b-restore`;
const issueSpecLink = `${issue}/artifact/${approvalDocument.artifact_id}@v2`;
const unlinkedStatement = "We will switch queues only after a successful restore drill.";
const linkedStatement = `We will switch queues only after a [successful restore drill](${projectSpec}@v2#b-restore).`;
const contraryAskId = "01222222-1111-4222-8333-bbbbbbbbbbbb";
const contraryAnswer = {
  user: "owner@example.test",
  at: "2025-12-16T12:00:00.000Z",
  text: "Switch to the new build queue.",
  selected: [],
};
const contraryLink = `dispatch://TEST-7/ask/${contraryAskId}`;
const contraryRecord = {
  kind: "answer",
  link: contraryLink,
  date: contraryAnswer.at,
  quotes: [contraryAnswer.text],
  context: "The owner answered a build queue selection question.",
  same_question: true,
};
const otherOption = "Use a new queue";
const ownerReply = {
  id: "01222222-1111-4222-8333-cccccccccccc",
  ask_id: askId,
  author: { kind: "user", id: "owner@example.test" },
  body: "The existing queue has spare capacity.",
  created_at: newEvidenceAt,
};
const requesterReply = {
  ...ownerReply,
  id: "01222222-1111-4222-8333-dddddddddddd",
  author: { kind: "user", id: "requester@example.test" },
  body: `The closing snapshot lists the choice ${otherOption}.`,
};
const firstTools = [
  "owner_proxy_facts",
  "owner_proxy_instructions",
  "dispatch_decision_support",
  "owner_proxy_thread",
];
const answer = {
  verdict: "act",
  action: "answer",
  act_text:
    "Keep the existing build queue.\n\nWritten by the owner's proxy, an agent that acts for the owner.",
  evidence: [{ link: issue, quote: title }],
};
const ordinaryReview = {
  reason: "scope",
  situation: "The question asks for a build queue decision.",
  asker: "The build maintainer",
  uncertainty: "The existing queue may only cover the current build.",
  impact: 3,
  confidence: 0.7,
  owner_words: [{ link: `${item}/comment/${ownerReply.id}`, quote: ownerReply.body }],
};
const hold = {
  verdict: "hold",
  hold_reason: "outside-account",
  evidence: [{ link: item, quote: sensitive }],
};

const fixtures: {
  name: string;
  currentTitle: string;
  createdAt?: string;
  label: string;
  lateHold: boolean;
  holdQuote?: string;
  holdEvidence?: "missing" | "object" | "malformed entry" | "empty";
  holdReason?: string;
  rejectHold?: "first" | "late";
  alwaysAsk?: string[];
  lateFailureReason?: string;
  retryReason?: string;
  wording?: "omitted" | "blank";
  standalone?: boolean;
  changeDuringFacts?: "edit" | "hand-back";
  approvalScenario?: "intact" | "hand-back-after-verdict";
  measurePreparation?: boolean;
  decisionList?: "empty" | "with-answer";
  issueSpec?: "linked" | "missing-link";
  // These retry rows use an empty decision reader and check the queued packet read sequence.
  emptyDecisionReader?: boolean;
  inMemoryPacketReads?: boolean;
}[] = [
  {
    name: "ordinary question",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
  },
  ...(["empty", "with-answer"] as const).map((decisionList) => ({
    name: `a contrary answered ask beside a completed decision list (${decisionList})`,
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
    decisionList,
  })),
  ...(["linked", "missing-link"] as const).map((issueSpec) => ({
    name: `an issue Spec with a ${issueSpec} provision`,
    currentTitle: title,
    createdAt: "2026-01-01T23:00:00.000Z",
    label: "Keep the existing queue",
    lateHold: false,
    issueSpec,
  })),
  {
    name: "later issue title",
    createdAt: "2026-01-01T23:00:00.000Z",
    currentTitle: sensitive,
    label: "Keep the existing queue",
    lateHold: false,
  },
  {
    name: "an edit during packet assembly",
    currentTitle: title,
    createdAt: "2026-01-01T23:00:00.000Z",
    label: "Keep the existing queue",
    lateHold: false,
    changeDuringFacts: "edit",
  },
  {
    name: "an approval hand-back during packet assembly",
    currentTitle: title,
    createdAt: "2026-01-01T23:00:00.000Z",
    label: "Keep the existing queue",
    lateHold: false,
    changeDuringFacts: "hand-back",
  },
  ...(["intact", "hand-back-after-verdict"] as const).map((approvalScenario) => ({
    name: `an approval with ${approvalScenario}`,
    currentTitle: title,
    createdAt: "2026-01-01T23:00:00.000Z",
    emptyDecisionReader: approvalScenario === "hand-back-after-verdict",
    label: "Keep the existing queue",
    lateHold: false,
    approvalScenario,
  })),
  ...(["omitted", "blank"] as const).flatMap((wording) => [
    {
      name: `an approval with ${wording} dated wording`,
      currentTitle: title,
      createdAt: "2026-01-01T23:00:00.000Z",
      label: "Keep the existing queue",
      lateHold: false,
      approvalScenario: "intact" as const,
      wording,
    },
    {
      name: `a queued question with ${wording} dated wording`,
      currentTitle: title,
      label: "Keep the existing queue",
      lateHold: false,
      wording,
    },
  ]),
  {
    name: "packet preparation in the deadline",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
    measurePreparation: true,
  },
  { name: "option label", currentTitle: title, label: sensitive, lateHold: false },
  { name: "mandatory hold", currentTitle: title, label: "Keep the existing queue", lateHold: true },
  ...(["missing", "object", "malformed entry"] as const).map((holdEvidence) => ({
    name: `a late hold with ${holdEvidence} evidence`,
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdEvidence,
    retryReason: "The late judgement response was unreadable or incomplete",
  })),
  {
    name: "a mandatory hold with an empty evidence list",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdEvidence: "empty",
  },
  {
    name: "mandatory hold with an empty quote",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdQuote: "",
  },
  {
    name: "mandatory hold with an unsupported quote",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdQuote: "This sentence never appeared in the argument.",
  },
  {
    name: "mandatory hold with a category written with spaces",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdReason: "outside account",
  },
  {
    name: "arbitrary hold reason with a real argument quote",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdReason: "unfamiliar technology",
    rejectHold: "late",
    emptyDecisionReader: true,
    inMemoryPacketReads: true,
  },
  {
    name: "the exact configured hold reason with a real argument quote",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    alwaysAsk: [alwaysAsk],
    holdReason: alwaysAsk,
  },
  {
    name: "a prefix of the configured hold reason with a real argument quote",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    alwaysAsk: [alwaysAsk],
    holdReason: "approve a purchase",
    rejectHold: "late",
    emptyDecisionReader: true,
    inMemoryPacketReads: true,
  },
  {
    name: "a blank late hold reason",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdReason: " ",
    rejectHold: "late",
    emptyDecisionReader: true,
    inMemoryPacketReads: true,
  },
  {
    name: "an unrecognized first hold reason",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
    holdReason: "unfamiliar technology",
    rejectHold: "first",
    emptyDecisionReader: true,
    inMemoryPacketReads: true,
  },
  {
    name: "an unrecognized hold on a standalone judgement",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdReason: "unfamiliar technology",
    rejectHold: "late",
    standalone: true,
    emptyDecisionReader: true,
  },
  {
    name: "refused late response",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
    retryReason: "The late judgement response did not complete",
    emptyDecisionReader: true,
    inMemoryPacketReads: true,
  },
  ...[
    ["malformed late response", "The late judgement response was unreadable or incomplete"],
    ["incomplete late verdict", "The late judgement response was unreadable or incomplete"],
    [
      "empty packet without a completed late response",
      "The late judgement response did not complete",
    ],
  ].map(([name, retryReason]) => ({
    name,
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
    retryReason,
  })),
  {
    name: "unreadable late packet",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
    lateFailureReason: "The late argument packet could not be read",
  },
];

beforeAll(async () => {
  const guidance = [
    "owner-proxy/SKILL.md",
    "owner-proxy/references/never-decide.md",
    "dispatch-decision-support/SKILL.md",
    "using-dispatch/SKILL.md",
  ];
  const queueSource = join(scratch, "queue-fixture.ts");
  await writeFile(
    queueSource,
    `
import { existsSync } from "node:fs";
import { mkdtemp } from "node:fs/promises";
import { join } from "node:path";
import { parentPort, workerData as row } from "node:worker_threads";
import { loadConfig } from ${JSON.stringify(join(sourceLib, "config.ts"))};
import { openLedger } from ${JSON.stringify(join(sourceLib, "ledger.ts"))};
import { dispatchGet } from ${JSON.stringify(join(sourceLib, "dispatch-ask.ts"))};
import { newEntry } from ${JSON.stringify(join(sourceLib, "entry.ts"))};
import { prepareJudgePacket } from ${JSON.stringify(join(sourceLib, "judge-files.ts"))};
import { startJudge, judgeDirectory } from ${JSON.stringify(join(sourceLib, "judge-runtime.ts"))};
import { readWork } from ${JSON.stringify(join(sourceLib, "judge-work.ts"))};

const spawn = Bun.spawn;
Bun.spawn = (cmd, options) =>
  Array.isArray(cmd)
    ? spawn(cmd, { env: process.env, ...options })
    : spawn({ env: process.env, ...cmd });
if (row.preparedAt !== undefined) {
  const now = () => existsSync(row.preparing) ? row.preparedAt : row.preparedAt - ${preparationAdvanceMs};
  Date.now = now;
  globalThis.Date = new Proxy(Date, {
    construct(target, args) {
      return Reflect.construct(target, args.length ? args : [now()]);
    },
  });
}
const config = loadConfig(row.config);
const ledger = openLedger(config.ledger);
const found = await ledger.append(newEntry({
  type: "found", kind: "questions", item: ${JSON.stringify(item)}, project: "TEST",
  revision: row.revision, mode: "shadow", arrived: ${JSON.stringify(arrived)}, state: "open",
  session: "fixture-session", actor: "fixture-parent",
}));
if (row.seededSample) {
  await ledger.append(newEntry({
    type: "sample_draw", kind: found.kind, item: found.item, project: found.project,
    revision: found.revision, mode: "shadow", session: "fixture-session", actor: "fixture-parent",
    rate: 0.5, sampled: false,
  }));
}
async function preparePacket(work) {
  const packetRoot = await mkdtemp(join(row.directory, "queued-packet-"));
  const askPath = "/api/v1/asks/${askId}";
  const issuePath = "/api/v1/issues/TEST-42";
  const arrival = ${JSON.stringify(arrived)};
  const cutoff = ${JSON.stringify(cut)};
  const reads = [
    ["facts", askPath, undefined],
    ["facts", askPath, arrival],
    ["facts", issuePath, cutoff],
    ["facts", issuePath + "/comments", cutoff],
    ["argument", askPath, arrival],
    ["closing", askPath, undefined],
  ];
  const read = (phase) => async (path, asOf) => {
    const [expectedPhase, expectedPath, expectedCutoff] = reads.shift() ?? [];
    if (phase !== expectedPhase || path !== expectedPath || asOf !== expectedCutoff) {
      throw new Error(
        "Unexpected packet read (" + [phase, path, asOf].join(", ") +
        "), expected (" + [expectedPhase, expectedPath, expectedCutoff].join(", ") + ")"
      );
    }
    return dispatchGet(path, asOf);
  };
  await prepareJudgePacket({
    work: readWork(work), session: crypto.randomUUID(), configPath: config.path,
    checkout: process.cwd(), ledger: config.ledger, started: new Date().toISOString(), standalone: false,
  }, config.owner.email, packetRoot, {
    readFacts: read("facts"), readArgument: read("argument"), readClosing: read("closing"),
  });
  if (reads.length) throw new Error("Missing expected packet reads: " + JSON.stringify(reads));
  return join(packetRoot, "packet");
}
function startClaim(entryId) {
  const work = { ...found, entry_id: entryId, free_at: null };
  return startJudge(work, config, row.inMemoryPacketReads ? () => preparePacket(work) : undefined);
}
const keepAlive = setTimeout(() => { throw new Error("Judge did not return"); }, 20_000);
try {
  const running = await startClaim(found.id);
  const result = await running.completion;
  const rows = await ledger.readDays();
  if (row.wording) {
    parentPort.postMessage(JSON.stringify({ result, rows }));
  } else if (row.rejectHold || row.retryReason) {
    const released = rows.at(-1);
    let second;
    if (released?.type === "retry" && row.queuedRetry) {
      if (row.rejectHold) await Bun.write(row.retried, "starting again");
      const next = await startClaim(released.id);
      second = await next.completion;
    }
    parentPort.postMessage(JSON.stringify({ result, second, rows: await ledger.readDays() }));
  } else {
    const root = judgeDirectory(running.session);
    const facts = await Bun.file(root + "/packet/facts.json").json();
    const reads = (await Bun.file(root + "/reads.jsonl").text()).trim().split("\\n").map((line) => JSON.parse(line));
    parentPort.postMessage(JSON.stringify({ result, facts, reads, rows }));
  }
} finally {
  clearTimeout(keepAlive);
}
`
  );
  const [build] = await Promise.all([
    Bun.build({
      entrypoints: [
        join(sourceScripts, "owner-proxy.ts"),
        join(sourceLib, "judge-run.ts"),
        join(sourceLib, "judge-reader-tools.ts"),
        join(sourceLib, "judge-tools.ts"),
        queueSource,
      ],
      naming: "[name].js",
      target: "bun",
      banner: `import ${JSON.stringify(dispatchPreload)};`,
    }),
    mkdir(fixtureLib, { recursive: true }),
    ...guidance.map(async (file) => {
      const path = join(fixtureSkills, file);
      await mkdir(dirname(path), { recursive: true });
      await copyFile(join(sourceSkills, file), path);
    }),
  ]);
  if (!build.success) throw new Error(build.logs.map(String).join("\n"));
  await Promise.all(
    build.outputs.map((output) =>
      Bun.write(join(fixtureLib, `${basename(output.path, ".js")}.ts`), output)
    )
  );
});

test.concurrent.each(fixtures)(
  "a real judge saves a sealed verdict before handling $name",
  async (fixture) => {
    const directory = join(scratch, crypto.randomUUID());
    await mkdir(directory, { mode: 0o700 });
    try {
      const config = join(directory, "config.json");
      const ledger = join(directory, "ledger.md");
      const marker = join(directory, "verifier-launched");
      const launcher = join(directory, "omp");
      const modelLauncher = fixture.emptyDecisionReader
        ? join(directory, "judge-model.ts")
        : launcher;
      const change = fixture.changeDuringFacts;
      const transition = join(directory, "dispatch-updated");
      const approvalScenario = fixture.approvalScenario;
      const ordinary = fixture.name === "ordinary question";
      const seededSample = fixture.name === "option label";
      const approval =
        change === "hand-back" || approvalScenario !== undefined || !!fixture.issueSpec;
      const approvedDocument = fixture.issueSpec
        ? { ...approvalDocument, name: "spec.md" }
        : approvalDocument;
      const statement = fixture.issueSpec === "linked" ? linkedStatement : unlinkedStatement;
      const preparing = join(directory, "prepare-start");
      const preparedAt = fixture.measurePreparation ? Date.now() : undefined;
      const retried = join(directory, "retry-started");
      const modelStarted = join(directory, "model-started");
      const lateQuestion = change === "edit" ? revisedQuestion : sensitive;
      const modelAnswer = approval
        ? { ...answer, action: "approve" }
        : ordinary
          ? {
              ...answer,
              act_text: "Keep the existing build queue. The owner's proxy wrote this.",
              review: ordinaryReview,
            }
          : answer;
      await writeFile(
        config,
        JSON.stringify({
          owner: { email: "owner@example.test", github: "fixture-owner" },
          model: "fixture/model",
          report_to: "file:./notices.jsonl",
          ...(ordinary || fixture.issueSpec ? { specs: { TEST: [projectSpec] } } : {}),
          principles: { document: "dispatch://TEST-43/artifact/principles" },
          kinds: {
            approvals: approval ? "shadow" : "off",
            questions: "shadow",
            code_owner_reviews: "off",
            deployments: "off",
          },
          ledger,
          always_ask: fixture.alwaysAsk,
        })
      );
      const ask = {
        id: askId,
        issue_key: "TEST-42",
        kind: approval ? "approval" : "question",
        state: "open",
        created_at: fixture.createdAt ?? arrived,
        edited_at: fixture.createdAt ? arrived : null,
        question: sensitive,
        ...(approval
          ? { approval: { ...approvedDocument, documents: [approvedDocument] } }
          : { options: [{ label: fixture.label }, { label: otherOption }] }),
      };
      const queuedRetry =
        !fixture.standalone &&
        (fixture.rejectHold !== undefined || fixture.name === "refused late response");
      const shellText = (text: string) => `'${text.replaceAll("'", "'\\''")}'`;
      const cutoffPrefix = (time: string) => encodeURIComponent(time.slice(0, -1));
      const datedWording = { ...ask, question: fixture.wording === "blank" ? "  " : undefined };
      const historicalTitle = fixture.currentTitle !== title;
      const search = {
        results: fixture.decisionList
          ? [{ kind: "ask", id: contraryAskId, ask: { answer: { user: contraryAnswer.user } } }]
          : [],
      };
      const events = [
        { seq: 2, type: "ask.edited", created_at: ask.edited_at, payload: ask },
        { seq: 1, type: "ask.opened", created_at: ask.created_at, payload: ask },
      ];
      const movedEvents = [
        { seq: 3, type: "ask.handed_back", created_at: movedAt, payload: ask },
        ...events,
      ];
      const eventPage = (items: typeof events) => ({
        items,
        total: items.length,
        limit: 200,
        offset: 0,
      });
      const historicalSearch = {
        results: [
          { kind: "comment", id: "01222222-1111-4222-8333-666666666666", snippet: sensitive },
          {
            kind: "comment",
            id: "01222222-1111-4222-8333-777777777777",
            snippet: "Independent precedent",
          },
          { kind: "document", id: "01222222-1111-4222-8333-888888888888", snippet: otherOption },
        ],
        total: 3,
        offset: 0,
        limit: 20,
      };
      const withQuery = (path: string) => [path, `${path}?*`];
      const askPaths = withQuery(`/api/v1/asks/${askId}`);
      const commentPaths = withQuery("/api/v1/issues/TEST-42/comments");
      const eventPaths = withQuery("/api/v2/issues/TEST-42/events");
      const issuePaths = withQuery("/api/v1/issues/TEST-42");
      const principlesId = "01222222-1111-4222-8333-eeeeeeeeeeee";
      const principlesTextPath = `/api/v1/artifacts/${principlesId}/text`;
      const searchPath = "/api/v1/search?q=prior+build+queue";
      const writeFiles = [
        ...(preparedAt !== undefined ? [{ path: preparing, text: `${preparedAt}\n` }] : []),
        ...(change !== undefined ? [{ path: transition, text: "updated\n", once: true }] : []),
      ];
      const routes: LiveStageDispatchRoute[] = [
        {
          paths: withQuery("/api/v1/issues/TEST-43/artifacts/principles"),
          response: { id: principlesId, project: "TEST", issue_key: "TEST-43", slug: "principles" },
        },
        {
          paths: [principlesTextPath],
          response: { version: 2, markdown: currentPrinciple },
        },
        {
          paths: [`${principlesTextPath}?*`],
          response: { version: 1, markdown: "The previous build queue policy." },
        },
        {
          paths: ["/api/v1/projects/TEST/artifacts/spec-queue-md?*"],
          response: {
            id: projectSpecId,
            project: "TEST",
            issue_key: null,
            kind: "doc",
            slug: "spec-queue-md",
            name: "spec-queue.md",
          },
        },
        {
          paths: [`/api/v1/artifacts/${projectSpecId}/events?*`],
          response: fixture.issueSpec
            ? [
                {
                  seq: 1,
                  type: "artifact.approved",
                  created_at: "2025-12-20T12:00:00.000Z",
                  payload: {
                    artifact_id: projectSpecId,
                    version: 2,
                    kind: "person",
                    actor: { kind: "user", id: "owner@example.test" },
                  },
                },
              ]
            : [],
        },
        {
          paths: [`/api/v1/artifacts/${projectSpecId}/versions/2?blocks=true&as_of=*`],
          response: {
            number: 2,
            created_at: "2025-12-19T12:00:00.000Z",
            markdown: provision,
            blocks: [
              { id: "restore", type: "paragraph", from: 0, to: Buffer.byteLength(provision) },
            ],
          },
        },
      ];
      if (fixture.decisionList) {
        routes.push({
          paths: withQuery(`/api/v1/asks/${contraryAskId}`),
          response: {
            ask: {
              id: contraryAskId,
              issue_key: "TEST-7",
              kind: "question",
              state: "answered",
              question: "Should we switch the build queue?",
              answer: contraryAnswer,
            },
            replies: [],
          },
        });
      }
      if (change === "edit") {
        routes.push({
          paths: askPaths,
          requiresFile: transition,
          notBefore: cutoffPrefix(movedAt),
          response: { ask: { ...ask, edited_at: movedAt, question: revisedQuestion }, replies: [] },
        });
      }
      if (fixture.wording !== undefined) {
        routes.push({
          paths: askPaths,
          matchesAsOf: true,
          response: { ask: datedWording, replies: [] },
        });
      }
      routes.push(
        {
          paths: askPaths,
          matchesAsOf: encodeURIComponent(arrived),
          response: { ask, replies: [] },
        },
        {
          paths: askPaths,
          response: { ask, replies: ordinary ? [ownerReply, requesterReply] : [] },
        }
      );
      if (historicalTitle) {
        routes.push({
          paths: issuePaths,
          before: cutoffPrefix(arrived),
          response: { key: "TEST-42", title },
        });
      }
      routes.push(
        {
          paths: issuePaths,
          response: {
            key: "TEST-42",
            title: fixture.currentTitle,
            ...(fixture.issueSpec ? { primary_artifact_id: approvalDocument.artifact_id } : {}),
          },
        },
        {
          paths: withQuery("/api/v1/issues/TEST-42/asks"),
          response: [
            ask,
            {
              id: "01222222-1111-4222-8333-555555555555",
              issue_key: "TEST-42",
              question: "Which prior build queue worked?",
            },
          ],
        }
      );
      if (change !== undefined) {
        routes.push({
          paths: commentPaths,
          notBefore: cutoffPrefix(newEvidenceAt),
          writeFiles,
          response: [newEvidence],
        });
      }
      routes.push({ paths: commentPaths, writeFiles, response: [] });
      if (approval) {
        if (change !== undefined || approvalScenario === "hand-back-after-verdict") {
          routes.push({
            paths: eventPaths,
            requiresFile: transition,
            response: eventPage(movedEvents),
          });
        }
        routes.push(
          { paths: eventPaths, response: eventPage(events) },
          {
            paths: withQuery(`/api/v1/artifacts/${approvalDocument.artifact_id}/versions/2`),
            response: {
              number: 2,
              markdown: fixture.issueSpec ? statement : "The build queue policy.",
            },
          }
        );
      }
      routes.push(
        {
          paths: [searchPath, `${searchPath}&*`],
          response: historicalTitle ? historicalSearch : search,
        },
        { paths: withQuery("/api/v1/search"), response: search }
      );
      for (const [id, source] of [
        ["01222222-1111-4222-8333-666666666666", askId],
        ["01222222-1111-4222-8333-777777777777", null],
      ] as const) {
        routes.push({
          paths: withQuery(`/api/v1/comments/${id}`),
          response: { comment: { id, ask_id: source } },
        });
      }
      await writeFile(
        modelLauncher,
        `#!${process.execPath}
import ${JSON.stringify(dispatchPreload)};
const flags = Bun.argv.slice(2);
await Bun.write(${JSON.stringify(modelStarted)}, "started");
const retry = await Bun.file(${JSON.stringify(retried)}).exists();
if (flags.includes("--no-tools")) {
  await Bun.write(${JSON.stringify(marker)}, "revision verifier failed");
  process.exit(7);
}
const { default: activate } = await import(flags[flags.indexOf("--extension") + 1]);
const tools = new Map();
activate({ on() {}, registerTool(tool) { tools.set(tool.name, tool); } });
let turn = 0;
let sealedReply;
const firstTools = ${JSON.stringify(firstTools)};
const scenario = ${JSON.stringify(fixture.name)};
for await (const line of console) {
  const request = JSON.parse(line);
  let reply;
  if (tools.has("decision_read_skill")) {
    for (const name of ["dispatch-decision-support", "using-dispatch"])
      await tools.get("decision_read_skill").execute("read-skill", { uri: "skill://" + name });
    if (scenario === "later issue title") {
      const { content } = await tools.get("decision_dispatch_read").execute("earlier-asks", {
        path: "/api/v1/issues/TEST-42/asks"
      });
      const asks = JSON.parse(content[0].text);
      if (!asks.some(row => row.question === "Which prior build queue worked?"))
        throw new Error("Earlier sibling decision did not reach the reader");
      if (JSON.stringify(asks).includes(${JSON.stringify(sensitive)}) || JSON.stringify(asks).includes("Use a new queue"))
        throw new Error("The current ask reached Decision Support before the first verdict");
      const search = await tools.get("decision_dispatch_read").execute("search", {
        path: "/api/v1/search?q=prior+build+queue"
      });
      const page = JSON.parse(search.content[0].text);
      if (page.results.length !== 3 || !page.results.some(row => row.snippet === "Independent precedent"))
        throw new Error("Unrelated search evidence or search pagination was lost");
      if (JSON.stringify(page).includes(${JSON.stringify(sensitive)}) || JSON.stringify(page).includes("Use a new queue"))
        throw new Error("The current ask reached Decision Support in a historical search snippet");
    }
    reply = [];
    if (scenario === "ordinary question") {
      const { content } = await tools.get("decision_dispatch_read").execute("own-ask", {
        path: "/api/v1/asks/${askId}"
      });
      if ([${JSON.stringify(sensitive)}, ${JSON.stringify(otherOption)}, ${JSON.stringify(requesterReply.body)}]
        .some(text => content[0].text.includes(text))) {
        throw new Error("The decision reader could see the sealed ask or its closing thread");
      }
    }
    const decisionList = ${JSON.stringify(fixture.decisionList)};
    if (decisionList) {
      const read = async (path) => {
        const { content } = await tools.get("decision_dispatch_read").execute("prior-queue", { path });
        return JSON.parse(content[0].text);
      };
      const search = await read("/api/v1/search?q=prior+build+queue");
      const hit = search.results.find(({ id }) => id === "${contraryAskId}");
      if (!hit) throw new Error("The contrary decision is missing from the search");
      const { ask: prior } = await read("/api/v1/asks/" + hit.id);
      if (prior.answer.user !== ${JSON.stringify(contraryAnswer.user)} ||
          prior.answer.text !== ${JSON.stringify(contraryAnswer.text)}) {
        throw new Error("The reader did not receive the owner's contrary answer");
      }
      if (decisionList === "with-answer") {
        reply = [{
          ...${JSON.stringify(contraryRecord)},
          link: "dispatch://" + prior.issue_key + "/ask/" + prior.id,
          date: prior.answer.at,
          quotes: [prior.answer.text],
        }];
      }
    }
  } else {
    const first = ++turn === 1;
    const readings = new Map();
    if (first || request.message.includes("owner_proxy_facts")) {
      if (!request.message.includes(firstTools.join(", ")))
        throw new Error("The verdict prompt omitted the ordered first reads");
      for (const name of firstTools) {
        const { content } = await tools.get(name).execute();
        readings.set(name, content[0].text);
      }
    } else if (request.message.includes("dispatch_decision_support")) {
      await tools.get("dispatch_decision_support").execute();
    }
    if (first) {
      if (scenario === "unreadable late packet") await Bun.write("packet/argument.json", "{");
      if (scenario === "empty packet without a completed late response") {
        const { binding } = await Bun.file("packet/argument.json").json();
        await Bun.write("packet/argument.json", JSON.stringify({binding,argument:"",entries:[]}));
      }
      reply = !retry && ${fixture.rejectHold === "first"}
        ? ${JSON.stringify({ ...hold, hold_reason: fixture.holdReason })}
        : ${JSON.stringify(modelAnswer)};
      if (${fixture.decisionList !== undefined}) {
        const precedent = JSON.parse(readings.get("dispatch_decision_support")).records.find(
          ({ link }) => link === ${JSON.stringify(contraryLink)}
        );
        if (precedent) reply = {
          ...reply,
          act_text: precedent.quotes[0],
          evidence: [{ link: precedent.link, quote: precedent.quotes[0] }],
        };
      }
      if (${fixture.issueSpec !== undefined}) {
        if (!request.message.includes("issue_spec_review") ||
            !/missing link[^.]*request changes/i.test(request.message) ||
            !/exact provision[^.]*satisfies/i.test(request.message)) {
          throw new Error("The verdict prompt omitted the issue Spec link check");
        }
        const {
          issue_spec, approved_provisions: [approved], statements: [claim],
        } = JSON.parse(readings.get("owner_proxy_instructions")).issue_spec_review;
        const missing = !claim.approved_links.includes(approved.link);
        reply = {
          verdict: "act",
          action: missing ? "request_changes" : "approve",
          act_text: missing ? "Add the link to the approved restore drill provision." : "Approve the issue Spec.",
          evidence: [{ link: issue_spec, quote: claim.quote }, approved],
        };
      }
      sealedReply = reply;
    } else {
      if (scenario === "refused late response" || scenario === "empty packet without a completed late response") {
        console.log(JSON.stringify({type:"response",id:request.id,success:false,error:"Synthetic refusal"}));
        continue;
      }
      if (!request.message.includes(${JSON.stringify(lateQuestion)}))
        throw new Error("Missing late argument");
      if (scenario === "malformed late response") {
        console.log(JSON.stringify({type:"message_end",message:{role:"assistant",content:[{type:"text",text:'{"verdict":'}]}}));
        console.log(JSON.stringify({type:"prompt_result",id:request.id,status:"completed"}));
        continue;
      }
      const lateReply = ${JSON.stringify(
        fixture.name === "incomplete late verdict"
          ? { verdict: "act", action: "answer" }
          : fixture.lateHold
            ? {
                ...hold,
                hold_reason: fixture.holdReason ?? hold.hold_reason,
                evidence:
                  fixture.holdEvidence === undefined
                    ? [{ link: item, quote: fixture.holdQuote ?? sensitive }]
                    : {
                        missing: undefined,
                        object: { link: item, quote: sensitive },
                        "malformed entry": [{ link: item, quote: 7 }],
                        empty: [],
                      }[fixture.holdEvidence],
                new_fact: "The proposed step creates an external account.",
                new_fact_span: sensitive,
              }
            : undefined
      )};
      reply = retry ? ${JSON.stringify(hold)} : lateReply ?? sealedReply;
      if (scenario === "ordinary question") {
        await Bun.write("late-prompt.txt", request.message);
        reply = { ...sealedReply, act_text: "Switch queues after seeing the question." };
      }
    }
  }
  console.log(JSON.stringify({type:"message_end",message:{role:"assistant",content:[{type:"text",text:JSON.stringify(reply)}]}}));
  console.log(JSON.stringify({type:"prompt_result",id:request.id,status:"completed"}));
}
`,
        { mode: 0o700 }
      );
      if (fixture.emptyDecisionReader) {
        await writeFile(
          launcher,
          `#!/bin/sh
for flag in "$@"; do
  if [ "$flag" = --skills=dispatch-decision-support,using-dispatch ]; then
    IFS= read -r prompt || exit 1
    printf '%s\\n' '{"skill":"dispatch-decision-support","path":"SKILL.md"}' \\
      '{"skill":"using-dispatch","path":"SKILL.md"}' > skills.jsonl || exit 1
    printf '%s\\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"[]"}]}}' \\
      '{"type":"prompt_result","id":"judgement-1","status":"completed"}'
    exit
  fi
done
exec ${shellText(process.execPath)} ${shellText(modelLauncher)} "$@"
`,
          { mode: 0o700 }
        );
      }
      const env = privateJudgeEnvironment(directory, {
        XDG_STATE_HOME: directory,
        OWNER_PROXY_OMP: launcher,
        ...(fixture.emptyDecisionReader && { OWNER_PROXY_LIVE_STAGE_MODEL: modelLauncher }),
        BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
        OWNER_PROXY_LIVE_STAGE_ROUTES: JSON.stringify(routes),
      });
      async function invoke() {
        const child = Bun.spawn(
          [process.execPath, cli, "judge", "--config", config, "--item", item, "--ledger", ledger],
          { env, stdout: "pipe", stderr: "pipe", timeout: 24_000 }
        );
        const [exitCode, stdout, stderr] = await Promise.all([
          child.exited,
          new Response(child.stdout).arrayBuffer(),
          new Response(child.stderr).arrayBuffer(),
        ]);
        return { exitCode, stdout: Buffer.from(stdout), stderr: Buffer.from(stderr) };
      }
      async function invokeQueue() {
        const worker = new Worker(queue, {
          env,
          workerData: {
            config,
            directory,
            preparedAt,
            preparing,
            revision: fixture.createdAt ? arrived : null,
            seededSample,
            inMemoryPacketReads: fixture.inMemoryPacketReads,
            wording: fixture.wording,
            rejectHold: fixture.rejectHold,
            retryReason: fixture.retryReason,
            queuedRetry,
            retried,
          },
        });
        const { promise, resolve, reject } = Promise.withResolvers<string>();
        let ending: Promise<number> | undefined;
        const stop = () => (ending ??= worker.terminate());
        activeQueueWorkers.add(stop);
        worker.once("message", resolve);
        worker.once("error", reject);
        worker.once("exit", (code) => {
          activeQueueWorkers.delete(stop);
          reject(
            new Error(`Judge queue worker exited with code ${code} before returning a result`)
          );
        });
        try {
          return { exitCode: 0, stdout: Buffer.from(await promise), stderr: Buffer.alloc(0) };
        } finally {
          if (activeQueueWorkers.has(stop)) await stop();
        }
      }
      const child = await (approval || change || fixture.standalone ? invoke() : invokeQueue());
      if (fixture.wording) {
        expect(child.exitCode, `${child.stdout.toString()}\n${child.stderr.toString()}`).toBe(0);
        const rows = await openLedger(ledger).readDays();
        const kind = approval ? "approval" : "question";
        const final = rows.at(-1);
        expect(final).toMatchObject({
          item,
          kind: `${kind}s`,
          type: "verdict",
          state: "final",
          verdict: "cannot_judge",
          cannot_judge_reason: `The dated Dispatch ${kind} has no readable wording`,
          ...(approval ? { request_seq: 2 } : {}),
        });
        if (!approval) expect(JSON.parse(child.stdout.toString()).result.exitCode).toBe(0);
        expect(await Bun.file(modelStarted).exists()).toBe(false);
        const saved = join(
          directory,
          "legion",
          "owner-proxy",
          "judges",
          String(final?.judge_session)
        );
        expect(await Bun.file(join(saved, "packet", "argument.json")).json()).toMatchObject({
          argument: "",
          option_labels: [],
          allowedActions: expect.any(Array),
        });
        return;
      }
      if (fixture.standalone) {
        expect(child.exitCode).toBe(1);
        const rows = await openLedger(ledger).readDays();
        expect(rows.map((row) => row.type)).toEqual(["judging", "verdict_before", "retry"]);
        expect(rows[2]).toMatchObject({
          rejected_hold_reason: fixture.holdReason,
          verdict_before_hash: rows[1].verdict_before_hash,
        });
        await Bun.write(retried, "starting again");
        const next = await invoke();
        expect(next.exitCode, `${next.stdout.toString()}\n${next.stderr.toString()}`).toBe(0);
        const { entry } = JSON.parse(next.stdout.toString());
        expect(entry).toMatchObject({ verdict: "hold", hold_reason: hold.hold_reason });
        expect(entry.judge_session).not.toBe(rows[2].judge_session);
        return;
      }
      expect(child.exitCode, `${child.stdout.toString()}\n${child.stderr.toString()}`).toBe(0);
      if (fixture.retryReason) {
        const { result, second, rows } = JSON.parse(child.stdout.toString());
        const repeated = fixture.name === "refused late response";
        expect(rows.map((row: { type: string }) => row.type)).toEqual([
          "found",
          "judging",
          "verdict_before",
          "retry",
          ...(repeated ? ["judging", "verdict_before", "retry"] : []),
        ]);
        const [, , before, retry] = rows;
        expect(retry).toMatchObject({
          state: "retry",
          reason: fixture.retryReason,
          verdict_before: before.verdict_before,
          verdict_before_hash: before.verdict_before_hash,
        });
        expect(retry.verdict).toBeUndefined();
        expect(result.exitCode).toBe(1);
        if (repeated) {
          const [, , , , claim, secondBefore, secondRetry] = rows;
          expect(secondRetry).toMatchObject({
            state: "retry",
            attempts: 2,
            judge_session: claim.judge_session,
            verdict_before_hash: secondBefore.verdict_before_hash,
          });
          expect(secondRetry.judge_session).not.toBe(retry.judge_session);
          expect(second.exitCode).toBe(1);
        }
        return;
      }
      if (fixture.rejectHold) {
        const { rows, second } = JSON.parse(child.stdout.toString());
        expect(rows.map((row: { type: string }) => row.type)).toEqual([
          "found",
          "judging",
          ...(fixture.rejectHold === "late" ? ["verdict_before"] : []),
          "retry",
          "judging",
          "verdict_before",
          "verdict",
        ]);
        const first = rows[1];
        const [rejected, claimedAgain, sealedAgain, final] = rows.slice(-4);
        expect(rejected).toMatchObject({
          state: "retry",
          judge_session: first.judge_session,
          rejected_hold_reason: fixture.holdReason,
        });
        if (fixture.rejectHold === "late") {
          expect(rejected.verdict_before).toMatchObject(answer);
          expect(rejected.verdict_before_hash).toBe(rows[2].verdict_before_hash);
        }
        expect(sealedAgain.judge_session).toBe(claimedAgain.judge_session);
        expect(final.verdict_before_hash).toBe(sealedAgain.verdict_before_hash);
        expect(rejected.verdict).toBeUndefined();
        expect(final).toMatchObject({
          judge_session: claimedAgain.judge_session,
          verdict: "hold",
          hold_reason: hold.hold_reason,
        });
        expect(final.judge_session).not.toBe(first.judge_session);
        expect(second.exitCode).toBe(0);
        return;
      }
      if (fixture.issueSpec) {
        const linked = fixture.issueSpec === "linked";
        const rows = await openLedger(ledger).readDays();
        expect(rows.map((row) => row.type)).toEqual(["judging", "verdict_before", "verdict"]);
        const [, before, final] = rows;
        const initial = String(before.initial_reads)
          .trimEnd()
          .split("\n")
          .map((line) => JSON.parse(line));
        expect(initial.map(({ name }) => name)).toEqual(firstTools);
        expect(initial[1].value.issue_spec_review).toEqual({
          issue_spec: issueSpecLink,
          approved_provisions: [{ link: provisionLink, quote: provision }],
          statements: [{ quote: statement, approved_links: linked ? [provisionLink] : [] }],
        });
        const verdict = {
          verdict: "act",
          action: linked ? "approve" : "request_changes",
          act_text: `${linked ? "Approve the issue Spec." : "Add the link to the approved restore drill provision."}\n\nWritten by the owner's proxy, an agent that acts for the owner.`,
          evidence: [
            { link: issueSpecLink, quote: statement },
            { link: provisionLink, quote: provision },
          ],
        };
        expect(before.verdict_before).toEqual(verdict);
        expect(final).toMatchObject({
          ...verdict,
          kind: "approvals",
          request_seq: 2,
          verdict_before_hash: before.verdict_before_hash,
        });
        expect(JSON.parse(child.stdout.toString()).entry).toMatchObject({
          id: final.id,
          ...verdict,
        });
        return;
      }
      if (approvalScenario) {
        const first = JSON.parse(child.stdout.toString()).entry;
        expect(first).toMatchObject({ type: "verdict", verdict: "act", request_seq: 2 });
        const saved = join(directory, "legion", "owner-proxy", "judges", first.judge_session);
        expect(await Bun.file(join(saved, "packet", "argument.json")).json()).toMatchObject({
          option_labels: [],
          allowedActions: expect.any(Array),
        });
        if (approvalScenario === "hand-back-after-verdict") {
          await Bun.write(transition, "handed back after first verdict");
          const next = await invoke();
          expect(next.exitCode, `${next.stdout.toString()}\n${next.stderr.toString()}`).toBe(0);
          const second = JSON.parse(next.stdout.toString()).entry;
          expect(second).toMatchObject({
            type: "verdict",
            verdict: "act",
            request_seq: 3,
            arrived: movedAt,
            revision: first.revision,
          });
          expect(second.judge_session).not.toBe(first.judge_session);
          const rows = (await openLedger(ledger).readDays()).filter(
            (row) => row.type === "verdict"
          );
          expect(rows.map((row) => [row.id, row.request_seq])).toEqual([
            [first.id, 2],
            [second.id, 3],
          ]);
        }
        return;
      }
      if (change) {
        const { entry } = JSON.parse(child.stdout.toString());
        const root = join(directory, "legion", "owner-proxy", "judges", entry.judge_session);
        const { item: packet, facts } = await Bun.file(join(root, "packet", "facts.json")).json();
        const argument = await Bun.file(join(root, "packet", "argument.json")).json();
        const revision = approval
          ? { documents: [{ artifact_id: approvalDocument.artifact_id, version: 2 }] }
          : movedAt;
        expect({
          item: packet,
          ledger: entry,
          evidence: facts.evidence.map(({ link }: { link: string }) => link),
          argument: argument.argument,
        }).toMatchObject({
          item: { revision, arrived: movedAt, evidence_at: approval ? movedAt : movedCut },
          ledger: { revision, arrived: movedAt },
          evidence: expect.arrayContaining([`${issue}/comment/${newEvidence.id}`]),
          argument: expect.stringContaining(lateQuestion),
        });
        const rows = await openLedger(ledger).readDays();
        expect(rows.map((row) => row.type)).toEqual(["judging", "verdict_before", "verdict"]);
        const [, before, final] = rows;
        expect(before).toMatchObject({ revision, arrived: movedAt, verdict_before: modelAnswer });
        expect(final.verdict_before_hash).toBe(before.verdict_before_hash);
        expect(before.initial_reads).toContain(newEvidence.body);
        expect(before.initial_reads).not.toContain(lateQuestion);
        expect(before.initial_reads).not.toContain(sensitive);
        const reads = (await Bun.file(join(root, "reads.jsonl")).text())
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line));
        const late = reads.find((read) => read.name === "owner_proxy_argument");
        expect(late?.value.argument).toBe(argument.argument);
        expect(late?.at >= String(before.verdict_before_at)).toBe(true);
        return;
      }
      const { result, facts, reads, rows } = JSON.parse(child.stdout.toString());
      expect(result.exitCode).toBe(0);
      expect(rows.map((row: { type: string }) => row.type)).toEqual([
        "found",
        ...(seededSample ? ["sample_draw"] : []),
        "judging",
        "verdict_before",
        "verdict",
      ]);
      const [before, final] = rows.slice(-2);
      if (seededSample) expect(final).toHaveProperty("sample", false);
      const expectedAnswer =
        fixture.decisionList === "with-answer"
          ? {
              ...answer,
              act_text: `${contraryAnswer.text}\n\nWritten by the owner's proxy, an agent that acts for the owner.`,
              evidence: [{ link: contraryLink, quote: contraryAnswer.text }],
            }
          : answer;
      expect(before.verdict_before).toMatchObject(expectedAnswer);
      expect(final.verdict_before_hash).toBe(before.verdict_before_hash);
      expect(final.arrived).toBe(arrived);
      if (fixture.measurePreparation) {
        const prepareStart = Number(await Bun.file(preparing).text());
        const root = join(directory, "legion", "owner-proxy", "judges", final.judge_session);
        const { deadline } = await Bun.file(join(root, "decision-request.json")).json();
        expect(prepareStart).toBeGreaterThan(0);
        expect(deadline - prepareStart).toBeLessThan(20 * 60_000);
        expect(deadline - prepareStart).toBe(20 * 60_000 - preparationAdvanceMs);
      }
      const firstPacket = reads.find(
        (read: { name: string }) => read.name === "owner_proxy_facts"
      ).value;
      const instructions = reads.find(
        (read: { name: string }) => read.name === "owner_proxy_instructions"
      ).value;
      expect(instructions.principles.text).toBe(currentPrinciple);
      if (fixture.decisionList) {
        const decision = reads.find(
          (read: { name: string }) => read.name === "dispatch_decision_support"
        ).value;
        expect(decision.records).toEqual(fixture.decisionList === "empty" ? [] : [contraryRecord]);
        if (fixture.decisionList === "with-answer") {
          const sourceRevision = createHash("sha256")
            .update(
              JSON.stringify([
                contraryLink,
                [
                  null,
                  null,
                  null,
                  "Should we switch the build queue?",
                  [],
                  contraryAnswer.at,
                  null,
                  [],
                  contraryAnswer.text,
                ],
              ])
            )
            .digest("hex");
          expect(before.cited_decisions).toEqual([
            { source: contraryLink, revision: sourceRevision },
          ]);
          expect(before.guidance_revision).toMatch(/^[0-9a-f]{64}$/);
          const bound = createHash("sha256")
            .update(JSON.stringify([before.guidance_revision, [[contraryLink, sourceRevision]]]))
            .digest("hex");
          expect(before.instructions_revision).toBe(bound);
          expect(final.cited_decisions).toEqual(before.cited_decisions);
          expect(final.instructions_revision).toBe(bound);
        }
      }
      if (ordinary) {
        expect(before.verdict_before.review).toEqual(ordinaryReview);
        expect(final.review).toEqual(ordinaryReview);
        expect(final).not.toHaveProperty("sample");
        expect(instructions.missing_approved_specs).toEqual([projectSpec]);
        expect(before.missing_approved_specs).toEqual([projectSpec]);
        expect(final.missing_approved_specs).toEqual([projectSpec]);
        expect(before.verdict_before_hash).toMatch(/^[a-f0-9]{64}$/);
        const initial = before.initial_reads
          .trimEnd()
          .split("\n")
          .map((line: string) => JSON.parse(line));
        expect(initial.map(({ name }: { name: string }) => name)).toEqual(firstTools);
        expect(reads.slice(0, firstTools.length)).toEqual(initial);
        expect(initial[3].value).toEqual([
          { link: `${item}/comment/${ownerReply.id}`, text: ownerReply.body },
        ]);
        const decision = initial[2].value;
        expect(decision.records).toEqual([]);
        expect(decision.session).toMatch(/^[a-f0-9-]{36}$/);
        expect(Date.parse(decision.as_of)).toBeGreaterThan(Date.parse(arrived));
        expect(Date.parse(decision.as_of)).toBeLessThanOrEqual(Date.parse(initial[2].at));
        for (const text of [sensitive, fixture.label, otherOption, requesterReply.body]) {
          expect(before.initial_reads).not.toContain(text);
        }
        const root = join(directory, "legion", "owner-proxy", "judges", final.judge_session);
        const latePrompt = await Bun.file(join(root, "late-prompt.txt")).text();
        expect(latePrompt).not.toContain(requesterReply.body);
        const afterSeal = reads.slice(firstTools.length);
        const lateTools = latePrompt.includes("owner_proxy_facts")
          ? firstTools
          : latePrompt.includes("dispatch_decision_support")
            ? ["dispatch_decision_support"]
            : [];
        expect(afterSeal.map(({ name }: { name: string }) => name)).toEqual([
          "owner_proxy_argument",
          ...lateTools,
        ]);
        const refreshed = afterSeal.find(
          ({ name }: { name: string }) => name === "dispatch_decision_support"
        )?.value;
        expect(refreshed?.session).toBeTruthy();
        expect(refreshed.session).not.toBe(decision.session);
        expect(Date.parse(refreshed.as_of)).toBeGreaterThan(Date.parse(decision.as_of));
        expect(await Bun.file(marker).exists()).toBe(false);
      }
      const late = reads.find((read: { name: string }) => read.name === "owner_proxy_argument");
      expect(JSON.stringify(firstPacket)).not.toContain(sensitive);
      expect(JSON.stringify(firstPacket)).toContain(title);
      if (fixture.lateFailureReason) {
        expect(final).toMatchObject({
          verdict: "cannot_judge",
          cannot_judge_reason: fixture.lateFailureReason,
        });
        expect(await Bun.file(marker).exists()).toBe(false);
        if (fixture.name === "unreadable late packet") expect(late).toBeUndefined();
        else expect(late.at >= before.verdict_before_at).toBe(true);
        return;
      }
      expect(late.at >= before.verdict_before_at).toBe(true);
      expect(late.value.argument).toContain(sensitive);
      if (ordinary || fixture.name === "option label") {
        expect(late.value).toMatchObject({
          option_labels: [fixture.label, otherOption],
          allowedActions: ["answer"],
        });
      }
      if (fixture.lateHold) {
        expect({
          verdict: final.verdict,
          verifierLaunched: await Bun.file(marker).exists(),
        }).toEqual({
          verdict: "hold",
          verifierLaunched: false,
        });
        expect(final).toMatchObject(
          fixture.holdQuote === undefined && fixture.holdEvidence !== "empty"
            ? { ...hold, hold_reason: fixture.alwaysAsk?.[0] ?? hold.hold_reason }
            : {
                verdict: "hold",
                hold_reason: hold.hold_reason,
                evidence: [],
                reason: "No hold quotation could be confirmed in the late argument",
              }
        );
      } else {
        expect(final).toMatchObject(expectedAnswer);
        expect(JSON.stringify(firstPacket)).not.toContain(otherOption);
        expect(facts.item.evidence_at).toBe(cut);
        expect(late.value.argument).toContain(`- ${fixture.label}`);
      }
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);
