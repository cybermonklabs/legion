import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { approvalFollowupKey } from "../../../skills/owner-proxy/scripts/lib/learning-daily-followups-native.ts";
import { dailyReadKey } from "../../../skills/owner-proxy/scripts/lib/learning-daily-history-read.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  privateJudgeEnvironment,
  runInPrivateJudgeWorker,
  stageFixtureProcess,
} from "./fixtures/private-judge-environment.ts";

const lib = join(import.meta.dir, "../../../skills/owner-proxy/scripts/lib");
const cli = join(lib, "../owner-proxy.ts");
const scratchRoot = memoryRoot();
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

interface LiveStageFixture {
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
  firstFailure?: "no tools" | "malformed JSON" | "reader SIGKILL";
  wording?: "omitted" | "blank";
  standalone?: boolean;
  ownLearningAsk?: "question" | "approval";
  terminalLearningApproval?: {
    author?: { kind: "user" | "session"; id: string; proven?: true };
    sentAt?: string;
    hold?: "own" | "uncertain";
    unreadableHandBack?: boolean;
  };
  changeDuringFacts?: "edit" | "hand-back";
  approvalScenario?: "intact" | "hand-back-after-verdict";
  measurePreparation?: boolean;
  decisionList?: "empty" | "with-answer";
  issueSpec?: "linked" | "missing-link";
  // The queued parent reads these fixtures' packets in memory, without a Dispatch command
  // or read-history lock for each read.
  inMemoryPacketReads?: boolean;
}

const fixtures: LiveStageFixture[] = [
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
    inMemoryPacketReads: true,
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
    inMemoryPacketReads: true,
  },
  {
    name: "a blank late hold reason",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdReason: " ",
    rejectHold: "late",
    inMemoryPacketReads: true,
  },
  {
    name: "an unrecognized first hold reason",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
    holdReason: "unfamiliar technology",
    rejectHold: "first",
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
  },
  {
    name: "refused late response",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
    retryReason: "The late judgement response did not complete",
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
  ...(["no tools", "malformed JSON", "reader SIGKILL"] as const).map((firstFailure) => ({
    name: `first response failure: ${firstFailure}`,
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
    firstFailure,
    inMemoryPacketReads: true,
  })),
  {
    name: "unreadable late packet",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
    lateFailureReason: "The late argument packet could not be read",
  },
];

{
  async function run(fixture: LiveStageFixture) {
    const directory = await mkdtemp(join(scratchRoot, "owner-proxy-live-stage-"));
    let stagedHandBack: ReturnType<typeof stageFixtureProcess> | undefined;
    try {
      const config = join(directory, "config.json");
      const ledger = join(directory, "ledger.md");
      const outputLedger =
        fixture.ownLearningAsk || fixture.terminalLearningApproval
          ? join(directory, "output.md")
          : ledger;
      const marker = join(directory, "verifier-launched");
      const launcher = join(directory, "omp");
      const preload = join(directory, "judge-transports.js");
      const change = fixture.changeDuringFacts;
      const transition = join(directory, "dispatch-updated");
      const approvalScenario = fixture.approvalScenario;
      const ordinary = fixture.name === "ordinary question";
      const seededSample = fixture.name === "option label";
      const approval =
        change === "hand-back" || approvalScenario !== undefined || !!fixture.issueSpec;
      const projectApproval =
        fixture.ownLearningAsk === "approval" || fixture.terminalLearningApproval !== undefined;
      const requestedItem = projectApproval
        ? `dispatch://TEST/artifact/${approvalDocument.artifact_id}/ask/${askId}`
        : item;
      const approvedDocument =
        fixture.issueSpec || projectApproval
          ? { ...approvalDocument, name: fixture.issueSpec ? "spec.md" : "spec-queue.md" }
          : approvalDocument;
      const statement = fixture.issueSpec === "linked" ? linkedStatement : unlinkedStatement;
      const preparing = join(directory, "prepare-start");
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
      if (fixture.ownLearningAsk) {
        const receipt =
          fixture.ownLearningAsk === "approval"
            ? {
                type: "learning_spec_followup",
                state: "delivered",
                followup_key: approvalFollowupKey({
                  artifact: approvedDocument.artifact_id,
                  version: approvedDocument.version,
                }),
                write_operation: "learning_daily_approval",
                artifact_id: approvedDocument.artifact_id,
                approval_version: approvedDocument.version,
                receipt_id: askId,
                event_id: 841,
              }
            : {
                type: "learning_batch",
                state: "open",
                batch_key: `owner-proxy:${"0".repeat(64)}`,
                learning_issue: "TEST-42",
                ask_id: askId,
                ask_ref: item,
                opened_event_id: 841,
              };
        await openLedger(ledger).append(
          newEntry({
            ...receipt,
            kind: "proxy",
            session: "fixture-learning",
            actor: "agent:fixture-learning",
          })
        );
      }
      if (fixture.terminalLearningApproval) {
        const records = openLedger(ledger);
        const key = approvalFollowupKey({
          artifact: approvedDocument.artifact_id,
          version: approvedDocument.version,
        });
        const spec = `dispatch://TEST/artifact/${approvedDocument.artifact_id}`;
        const requiredRead = `/api/v1/artifacts/${approvedDocument.artifact_id}/events?after=2&order=asc&limit=100`;
        await records.append(
          newEntry({
            type: "learning_spec_followup",
            kind: "proxy",
            state: "sending",
            followup_key: key,
            write_operation: "learning_daily_approval",
            artifact_id: approvedDocument.artifact_id,
            approval_version: approvedDocument.version,
            after_seq: 2,
            message: "Review the build queue policy.",
            session: "fixture-learning",
            actor: "agent:fixture-learning",
            at: fixture.terminalLearningApproval.sentAt ?? "2026-01-01T23:59:30.000Z",
          })
        );
        await records.append(
          newEntry({
            type: "verdict",
            kind: "proxy",
            state: "verdict",
            verdict: "cannot_judge",
            mode: "shadow",
            item: spec,
            project: "TEST",
            revision: key,
            required_read: requiredRead,
            failure_key: dailyReadKey("owner@example.test", spec, key, requiredRead),
            cannot_judge_reason: "The approval event history is unreadable.",
            session: "fixture-learning",
            actor: "agent:fixture-learning",
            at: "2026-01-01T23:59:45.000Z",
          })
        );
      }
      const ask = {
        id: askId,
        issue_key: projectApproval ? null : "TEST-42",
        ...(projectApproval ? { artifact_id: approvedDocument.artifact_id } : {}),
        kind: approval ? "approval" : "question",
        state: "open",
        ...(fixture.terminalLearningApproval?.author && {
          author: fixture.terminalLearningApproval.author,
        }),
        created_at: fixture.createdAt ?? arrived,
        edited_at: fixture.createdAt ? arrived : null,
        question: sensitive,
        ...(approval
          ? { approval: { ...approvedDocument, documents: [approvedDocument] } }
          : { options: [{ label: fixture.label }, { label: otherOption }] }),
      };
      const unreadableHandBack = fixture.terminalLearningApproval?.unreadableHandBack;
      const approvalOpener = fixture.terminalLearningApproval?.author
        ? {
            id: 103,
            seq: 3,
            type: unreadableHandBack ? "ask.handed_back" : "ask.opened",
            project: "TEST",
            artifact_id: approvedDocument.artifact_id,
            issue_key: null,
            actor: fixture.terminalLearningApproval.author,
            created_at: unreadableHandBack ? arrived : ask.created_at,
            payload: ask,
          }
        : undefined;
      const queuedRetry =
        !fixture.standalone &&
        (fixture.rejectHold !== undefined || fixture.name === "refused late response");
      const dispatch = join(directory, "dispatch");
      const shellText = (text: string) => `'${text.replaceAll("'", "'\\''")}'`;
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
      await Promise.all([
        writeFile(dispatch, "#!/bin/sh\nexit 127\n", { mode: 0o700 }),
        writeFile(
          launcher,
          `#!/bin/sh
for flag in "$@"; do
  if [ "$flag" = --no-tools ]; then
    printf '%s' started > ${shellText(modelStarted)}
    printf '%s' 'revision verifier failed' > ${shellText(marker)}
    exit 7
  fi
  if [ "$flag" = --skills=dispatch-decision-support,using-dispatch ]; then
    ${fixture.firstFailure === "reader SIGKILL" ? "kill -KILL $$" : "exit 127"}
  fi
done
exit 127
`,
          { mode: 0o700 }
        ),
        writeFile(
          preload,
          `import { appendFileSync, closeSync, existsSync, openSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { tryFixtureLedgerLocationLock } from ${JSON.stringify(
            join(import.meta.dir, "fixtures", "fixture-ledger-location-lock.ts")
          )};

const dispatch = ${JSON.stringify(dispatch)};
const launcher = ${JSON.stringify(launcher)};
const preload = ${JSON.stringify(preload)};
const worker = ${JSON.stringify(join(lib, "judge-run.ts"))};
const ledgerLocationLock = ${JSON.stringify(`${config}.ledger-location.lock`)};
const ask = ${JSON.stringify(ask)};
const arrived = ${JSON.stringify(arrived)};
const movedAt = ${JSON.stringify(movedAt)};
const change = ${JSON.stringify(change)};
const approval = ${approval};
const transition = ${JSON.stringify(transition)};
const decisionList = ${JSON.stringify(fixture.decisionList)};
const scenario = ${JSON.stringify(fixture.name)};
const firstFailure = ${JSON.stringify(fixture.firstFailure)};

function dispatchRead(path) {
  const url = new URL(path, "http://localhost");
  const asOf = url.searchParams.get("as_of");
  switch (url.pathname) {
    case "/api/v1/issues/TEST-43/artifacts/principles":
      return {
        id: "01222222-1111-4222-8333-eeeeeeeeeeee",
        project: "TEST",
        issue_key: "TEST-43",
        slug: "principles",
      };
    case "/api/v1/artifacts/01222222-1111-4222-8333-eeeeeeeeeeee/text":
      return asOf === null
        ? { version: 2, markdown: ${JSON.stringify(currentPrinciple)} }
        : { version: 1, markdown: "The previous build queue policy." };
    case "/api/v1/projects/TEST/artifacts/spec-queue-md":
      if (!url.search) break;
      return {
        id: ${JSON.stringify(projectSpecId)},
        project: "TEST",
        issue_key: null,
        kind: "doc",
        slug: "spec-queue-md",
        name: "spec-queue.md",
      };
    case "/api/v1/artifacts/${projectSpecId}/events":
      if (!url.search) break;
      return ${JSON.stringify(
        fixture.issueSpec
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
          : []
      )};
    case "/api/v1/artifacts/${projectSpecId}/versions/2":
      if (!url.search.startsWith("?blocks=true&as_of=")) break;
      return ${JSON.stringify({
        number: 2,
        created_at: "2025-12-19T12:00:00.000Z",
        markdown: provision,
        blocks: [{ id: "restore", type: "paragraph", from: 0, to: Buffer.byteLength(provision) }],
      })};
    case "/api/v1/asks/${contraryAskId}":
      if (!decisionList) break;
      return {
        ask: {
          id: "${contraryAskId}",
          issue_key: "TEST-7",
          kind: "question",
          state: "answered",
          question: "Should we switch the build queue?",
          answer: ${JSON.stringify(contraryAnswer)},
        },
        replies: [],
      };
    case "/api/v1/asks/${askId}": {
      const snapshot = { ...ask };
      const wording = ${JSON.stringify(fixture.wording)};
      if (asOf !== null && wording === "omitted") delete snapshot.question;
      if (asOf !== null && wording === "blank") snapshot.question = "  ";
      if (change === "edit" && (asOf === null || Date.parse(asOf) >= Date.parse(movedAt)) &&
          existsSync(transition)) {
        snapshot.edited_at = movedAt;
        snapshot.question = ${JSON.stringify(revisedQuestion)};
      }
      return {
        ask: snapshot,
        ...${JSON.stringify(
          approvalOpener
            ? {
                approval_requested_at: approvalOpener.created_at,
                approval_request_seq: approvalOpener.seq,
              }
            : {}
        )},
        replies: ${ordinary} && asOf !== arrived ? ${JSON.stringify([ownerReply, requesterReply])} : [],
      };
    }
    case "/api/v1/issues/TEST-42": {
      const beforeOpening = asOf !== null && Date.parse(asOf) < Date.parse(arrived);
      return {
        key: "TEST-42",
        title: beforeOpening ? ${JSON.stringify(title)} : ${JSON.stringify(fixture.currentTitle)},
        ...${JSON.stringify(
          fixture.issueSpec ? { primary_artifact_id: approvalDocument.artifact_id } : {}
        )},
      };
    }
    case "/api/v1/issues/TEST-42/asks":
      return [ask, {
        id: "01222222-1111-4222-8333-555555555555",
        issue_key: "TEST-42",
        question: "Which prior build queue worked?",
      }];
    case "/api/v1/issues/TEST-42/comments": {
      const comment = ${JSON.stringify(newEvidence)};
      if (!change) return [];
      if (!existsSync(transition)) writeFileSync(transition, "updated");
      return asOf === null || Date.parse(asOf) >= Date.parse(comment.created_at) ? [comment] : [];
    }
    case "/api/v1/artifacts/${approvalDocument.artifact_id}/events":
      if (url.search === "?after=2&order=asc&limit=1" && ${Boolean(approvalOpener)})
        return ${JSON.stringify(approvalOpener && !unreadableHandBack ? [approvalOpener] : [])};
      break;
    case "/api/v2/issues/TEST-42/events":
    case "/api/v2/artifacts/${approvalDocument.artifact_id}/events":
      if (!approval) break;
      return (change || ${approvalScenario === "hand-back-after-verdict"}) && existsSync(transition)
        ? ${JSON.stringify(eventPage(movedEvents))}
        : ${JSON.stringify(eventPage(events))};
    case "/api/v1/artifacts/${approvalDocument.artifact_id}":
      if (!${projectApproval}) break;
      return ${JSON.stringify({
        id: approvedDocument.artifact_id,
        project: "TEST",
        issue_key: null,
        name: approvedDocument.name,
        slug: "spec-queue-md",
      })};
    case "/api/v1/artifacts/${approvalDocument.artifact_id}/comments":
      if (!${projectApproval}) break;
      return [];
    case "/api/v1/artifacts/${approvalDocument.artifact_id}/versions/2":
      if (!approval) break;
      return { number: 2, markdown: ${JSON.stringify(fixture.issueSpec ? statement : "The build queue policy.")} };
    case "/api/v1/projects":
      if (!${projectApproval}) break;
      return [{ key: "TEST", default_repo: null }];
    case "/api/v1/search":
      if (scenario === "later issue title" && url.searchParams.get("q") === "prior build queue") {
        return {
          results: [
            { kind: "comment", id: "01222222-1111-4222-8333-666666666666", snippet: ${JSON.stringify(sensitive)} },
            { kind: "comment", id: "01222222-1111-4222-8333-777777777777", snippet: "Independent precedent" },
            { kind: "document", id: "01222222-1111-4222-8333-888888888888", snippet: "Use a new queue" },
          ],
          total: 3, offset: 0, limit: 20,
        };
      }
      return {
        results: decisionList
          ? [{ kind: "ask", id: "${contraryAskId}", ask: { answer: { user: ${JSON.stringify(contraryAnswer.user)} } } }]
          : [],
      };
    case "/api/v1/comments/01222222-1111-4222-8333-666666666666":
      return { comment: { id: "01222222-1111-4222-8333-666666666666", ask_id: "${askId}" } };
    case "/api/v1/comments/01222222-1111-4222-8333-777777777777":
      return { comment: { id: "01222222-1111-4222-8333-777777777777", ask_id: null } };
  }
  throw new Error("Unexpected Dispatch fixture path: " + path);
}

function dispatchProcess(cmd) {
  function result(code, stdout, stderr) {
    return {
      exited: Promise.resolve(code),
      stdout: new Blob([stdout]).stream(),
      stderr: new Blob([stderr]).stream(),
    };
  }
  try {
    if (cmd.length !== 4 || cmd[1] !== "api" || cmd[2] !== "--path") {
      throw new Error("Unexpected Dispatch fixture command: " + cmd.join(" "));
    }
    return result(0, JSON.stringify(dispatchRead(cmd[3])) + "\\n", "");
  } catch (error) {
    return result(1, "", error.message + "\\n");
  }
}

function modelTurns(directory, retry, tools) {
  let turn = 0;
  let sealedReply;
  const firstTools = ${JSON.stringify(firstTools)};
  const reader = tools.has("decision_read_skill");
  return prompt;

async function prompt(request, send) {
  let reply;
  if (reader) {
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
    if (first && firstFailure === "no tools") {
      reply = ${JSON.stringify(modelAnswer)};
    } else if (first || request.message.includes("owner_proxy_facts")) {
      if (!request.message.includes(firstTools.join(", ")))
        throw new Error("The verdict prompt omitted the ordered first reads");
      for (const name of firstTools) {
        try {
          const { content } = await tools.get(name).execute();
          readings.set(name, content[0].text);
        } catch (error) {
          if (firstFailure !== "reader SIGKILL" || name !== "dispatch_decision_support") throw error;
          await Bun.write(${JSON.stringify(marker)}, "reader tool failed and the judge continued");
        }
      }
    } else if (request.message.includes("dispatch_decision_support")) {
      await tools.get("dispatch_decision_support").execute();
    }
    if (first) {
      const packet = join(directory, "packet/argument.json");
      if (scenario === "unreadable late packet") await Bun.write(packet, "{");
      if (scenario === "empty packet without a completed late response") {
        const { binding } = await Bun.file(packet).json();
        await Bun.write(packet, JSON.stringify({binding,argument:"",entries:[]}));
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
        send({type:"response",id:request.id,success:false,error:"Synthetic refusal"});
        return;
      }
      if (!request.message.includes(${JSON.stringify(lateQuestion)}))
        throw new Error("Missing late argument");
      if (scenario === "malformed late response") {
        send({type:"message_end",message:{role:"assistant",content:[{type:"text",text:'{"verdict":'}]}});
        send({type:"prompt_result",id:request.id,status:"completed"});
        return;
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
        await Bun.write(join(directory, "late-prompt.txt"), request.message);
        reply = { ...sealedReply, act_text: "Switch queues after seeing the question." };
      }
    }
  }
  const text = !reader && firstFailure === "malformed JSON" ? "{" : JSON.stringify(reply);
  send({type:"message_end",message:{role:"assistant",content:[{type:"text",text}]}});
  send({type:"prompt_result",id:request.id,status:"completed"});
}
}

async function fixtureTools(extension, env) {
  const { default: activate } = await import(extension);
  const previous = process.env;
  process.env = env;
  try {
    const tools = new Map();
    activate({ on() {}, registerTool(tool) { tools.set(tool.name, tool); } });
    return tools;
  } finally {
    process.env = previous;
  }
}

const encoder = new TextEncoder();
function modelProcess(cmd, { cwd, env }) {
  writeFileSync(${JSON.stringify(modelStarted)}, "started");
  const retry = existsSync(${JSON.stringify(retried)});
  const extension = cmd[cmd.indexOf("--extension") + 1];
  const { promise: exited, resolve: finish } = Promise.withResolvers();
  let output;
  let closed = false;
  let respond;
  const stdout = new ReadableStream({ start(controller) { output = controller; } });
  function end(code = 0) {
    if (closed) return;
    closed = true;
    output.close();
    finish(code);
  }
  function send(frame) {
    if (!closed) output.enqueue(encoder.encode(JSON.stringify(frame) + "\\n"));
  }
  return {
    pid: process.pid, exited, stdout, kill: () => end(1),
    stdin: {
      write(input) {
        (respond ??= fixtureTools(extension, env).then((tools) => modelTurns(cwd, retry, tools)))
          .then((reply) => reply(JSON.parse(input), send))
          .catch((error) => {
            appendFileSync(join(cwd, "omp.stderr"), String(error.stack ?? error) + "\\n");
            end(1);
          });
      },
      flush() {},
      end,
    },
  };
}

const spawn = Bun.spawn.bind(Bun);
Bun.spawn = (input, options) => {
  const cmd = Array.isArray(input) ? input : input.cmd;
  if (cmd[0] === "dispatch" || cmd[0] === dispatch) return dispatchProcess(cmd);
  if (cmd[0] === "timeout" && cmd[3] === launcher && !cmd.includes("--no-tools") &&
      !(firstFailure === "reader SIGKILL" && cmd.includes("--skills=dispatch-decision-support,using-dispatch"))) {
    return modelProcess(cmd, options);
  }
  const directJudge = cmd.length === 3 && cmd[0] === process.execPath && cmd[1] === worker &&
    typeof options?.stdin === "number";
  const wrappedJudge = cmd.length === 7 && cmd[0] === "flock" && cmd[1] === "-n" &&
    cmd[2] === "-F" && cmd[4] === process.execPath && cmd[5] === worker;
  if (Array.isArray(input) && (directJudge || wrappedJudge)) {
    const scriptIndex = directJudge ? 1 : 5;
    const workerCommand = cmd.toSpliced(scriptIndex, 0, "--preload", preload);
    const workerOptions = { cwd: ${JSON.stringify(directory)}, env: process.env, ...options };
    const stderrPath = process.env.OWNER_PROXY_FIXTURE_QUEUED_STDERR;
    if (!stderrPath || workerOptions.stderr !== "inherit") return spawn(workerCommand, workerOptions);
    const stderr = openSync(stderrPath, "a", 0o600);
    try {
      return spawn(workerCommand, { ...workerOptions, stderr });
    } finally {
      closeSync(stderr);
    }
  }
  if (Array.isArray(input) && !options?.signal) {
    const locked = tryFixtureLedgerLocationLock(cmd, ledgerLocationLock);
    if (locked) return locked;
  }
  return spawn(input, options);
};
`
        ),
      ]);
      const code = `
import ${JSON.stringify(preload)};
import { mkdtemp } from "node:fs/promises";
import { join } from "node:path";
import { loadConfig } from ${JSON.stringify(join(lib, "config.ts"))};
import { openLedger } from ${JSON.stringify(join(lib, "ledger.ts"))};
import { newEntry } from ${JSON.stringify(join(lib, "entry.ts"))};
import { prepareJudgePacket } from ${JSON.stringify(join(lib, "judge-files.ts"))};
import { startJudge, judgeDirectory } from ${JSON.stringify(join(lib, "judge-runtime.ts"))};
import { readWork } from ${JSON.stringify(join(lib, "judge-work.ts"))};
process.cwd = () => ${JSON.stringify(directory)};
let markPreparation;
if (${!!fixture.measurePreparation}) {
  const RealDate = Date;
  const preparationAt = RealDate.now();
  let now = preparationAt - ${preparationAdvanceMs};
  globalThis.Date = new Proxy(RealDate, {
    get(target, property, receiver) {
      return property === "now" ? () => now : Reflect.get(target, property, receiver);
    },
    construct(target, args, newTarget) {
      return Reflect.construct(target, args.length ? args : [now], newTarget);
    },
  });
  markPreparation = async () => {
    now = preparationAt;
    await Bun.write(${JSON.stringify(preparing)}, String(now));
  };
}
const config = loadConfig(${JSON.stringify(config)});
const ledger = openLedger(config.ledger);
const found = await ledger.append(newEntry({ type:"found", kind:"questions", item:${JSON.stringify(item)},
  project:"TEST", revision:${JSON.stringify(fixture.createdAt ? arrived : null)}, mode:"shadow",
  arrived:${JSON.stringify(arrived)}, state:"open",
  session:"fixture-session", actor:"fixture-parent" }));
if (${seededSample}) {
  await ledger.append(newEntry({
    type:"sample_draw", kind:found.kind, item:found.item, project:found.project,
    revision:found.revision, mode:"shadow", session:"fixture-session", actor:"fixture-parent",
    rate:0.5, sampled:false,
  }));
}
const preparePacket = ${
        fixture.inMemoryPacketReads
          ? `async (work) => {
  const packetRoot = await mkdtemp(${JSON.stringify(join(directory, "queued-packet-"))});
  const askPath = "/api/v1/asks/${askId}";
  const issuePath = "/api/v1/issues/TEST-42";
  const ask = ${JSON.stringify({ ask })};
  const arrival = ${JSON.stringify(arrived)};
  const cutoff = ${JSON.stringify(cut)};
  const reads = [
    ["facts", askPath, undefined, ask],
    ["facts", askPath, arrival, ask],
    ["facts", issuePath, cutoff, ${JSON.stringify({ key: "TEST-42", title })}],
    ["facts", issuePath + "/comments", cutoff, []],
    ["argument", askPath, arrival, ask],
    ["closing", askPath, undefined, ask],
  ];
  const read = (phase) => async (path, asOf) => {
    const [expectedPhase, expectedPath, expectedCutoff, response] = reads.shift() ?? [];
    if (phase !== expectedPhase || path !== expectedPath || asOf !== expectedCutoff) {
      throw new Error(
        "Unexpected packet read (" + [phase, path, asOf].join(", ") +
        "), expected (" + [expectedPhase, expectedPath, expectedCutoff].join(", ") + ")"
      );
    }
    if (markPreparation && phase === "facts" && path === issuePath + "/comments")
      await markPreparation();
    return response;
  };
  await prepareJudgePacket({
    work: readWork(work),
    session: crypto.randomUUID(),
    configPath: config.path,
    checkout: process.cwd(),
    ledger: config.ledger,
    started: new Date().toISOString(),
    standalone: false,
  }, config.owner.email, packetRoot, {
    readFacts: read("facts"),
    readArgument: read("argument"),
    readClosing: read("closing"),
  });
  if (reads.length) throw new Error("Missing expected packet reads: " + JSON.stringify(reads));
  return join(packetRoot, "packet");
}`
          : "undefined"
      };
const startClaim = (entryId) => {
  const work = { ...found, entry_id:entryId, free_at:null };
  return startJudge(work, config, preparePacket && (() => preparePacket(work)));
};
const keepAlive = setTimeout(() => { throw new Error("Judge did not return"); }, 20_000);
let outcome;
try {
  const running = await startClaim(found.id);
  const result = await running.completion;
  const rows = await ledger.readDays();
  if (${fixture.firstFailure !== undefined}) {
    const root = judgeDirectory(running.session);
    const receipt = Bun.file(join(root, "judge-failure.json"));
    const failure = await receipt.exists() ? await receipt.json() : undefined;
    outcome = {
      result,
      rows,
      failure,
      readsExist: await Bun.file(join(root, "reads.jsonl")).exists(),
    };
  } else if (${fixture.wording !== undefined}) {
    outcome = { result, rows };
  } else if (${fixture.rejectHold !== undefined || fixture.retryReason !== undefined}) {
    const released = rows.at(-1);
    let second;
    if (released?.type === "retry" && ${queuedRetry}) {
      if (${fixture.rejectHold !== undefined}) await Bun.write(${JSON.stringify(retried)}, "starting again");
      const next = await startClaim(released.id);
      second = await next.completion;
    }
    outcome = { result, second, rows: await ledger.readDays() };
  } else {
    const root = judgeDirectory(running.session);
    const facts = await Bun.file(root + "/packet/facts.json").json();
    const reads = (await Bun.file(root + "/reads.jsonl").text()).trim().split("\\n").map((line) => JSON.parse(line));
    outcome = { result, facts, reads, rows };
  }
} finally {
  clearTimeout(keepAlive);
}
parentPort.postMessage(JSON.stringify(outcome) + "\\n");
`;
      const standaloneCommand = approval || change || fixture.standalone;
      const env = privateJudgeEnvironment(directory, {
        XDG_STATE_HOME: directory,
        OWNER_PROXY_OMP: launcher,
      });
      const command = [
        process.execPath,
        "--preload",
        preload,
        cli,
        "judge",
        "--config",
        config,
        "--item",
        requestedItem,
        "--ledger",
        outputLedger,
      ];
      const options = { cwd: directory, env, timeout: 24_000 };
      if (approvalScenario === "hand-back-after-verdict") {
        stagedHandBack = stageFixtureProcess(command, options);
      }
      function runStandalone() {
        const subprocess = Bun.spawn(command, { ...options, stdout: "pipe", stderr: "pipe" });
        return Promise.all([
          subprocess.exited,
          new Response(subprocess.stdout).arrayBuffer(),
          new Response(subprocess.stderr).arrayBuffer(),
        ]);
      }
      async function invoke(staged?: ReturnType<typeof stageFixtureProcess>) {
        if (!standaloneCommand) {
          const stderrPath = join(directory, "queued.stderr");
          await Bun.write(stderrPath, "");
          const stdout = await runInPrivateJudgeWorker<string>(code, {
            ...env,
            OWNER_PROXY_FIXTURE_QUEUED_STDERR: stderrPath,
          });
          const stderr = await Bun.file(stderrPath).arrayBuffer();
          return { exitCode: 0, stdout: Buffer.from(stdout), stderr: Buffer.from(stderr) };
        }
        const [exitCode, stdout, stderr] = await (staged ? staged.start() : runStandalone());
        return { exitCode, stdout: Buffer.from(stdout), stderr: Buffer.from(stderr) };
      }
      const child = await invoke();
      if (fixture.ownLearningAsk) {
        expect(await Bun.file(modelStarted).exists()).toBe(false);
        expect(child.exitCode).not.toBe(0);
        expect(JSON.parse(child.stdout.toString())).toEqual({
          error:
            fixture.ownLearningAsk === "approval"
              ? "The owner reviews the proxy's daily Spec approvals"
              : "The owner answers the proxy's learning asks",
        });
        expect(await openLedger(outputLedger).readDays()).toEqual([]);
        return;
      }
      if (fixture.terminalLearningApproval) {
        const rows = await openLedger(outputLedger).readDays();
        if (fixture.terminalLearningApproval.hold) {
          expect(await Bun.file(modelStarted).exists()).toBe(false);
          expect(child.exitCode).not.toBe(0);
          expect(JSON.parse(child.stdout.toString())).toEqual({
            error:
              fixture.terminalLearningApproval.hold === "own"
                ? "The owner reviews the proxy's daily Spec approvals"
                : "The proxy cannot tell whose approval request this is",
          });
          expect(rows).toEqual([]);
        } else {
          expect(child.exitCode, `${child.stdout.toString()}\n${child.stderr.toString()}`).toBe(0);
          expect(await Bun.file(modelStarted).exists()).toBe(true);
          expect(rows.at(-1)).toMatchObject({
            item: requestedItem,
            type: "verdict",
            verdict: "act",
          });
        }
        return;
      }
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
      if (fixture.firstFailure) {
        const { result, rows, failure, readsExist } = JSON.parse(child.stdout.toString());
        expect(result.exitCode).toBe(1);
        expect(rows.map(({ type }: { type: string }) => type)).toEqual([
          "found",
          "judging",
          "retry",
        ]);
        const reason = rows.at(-1)?.reason;
        if (fixture.firstFailure === "no tools") {
          expect(readsExist).toBe(false);
          expect(reason).toMatch(/required first read owner_proxy_facts/);
        }
        if (fixture.firstFailure === "reader SIGKILL") {
          expect(await Bun.file(marker).text()).toBe("reader tool failed and the judge continued");
          expect(reason).toBe("Could not complete the decision support reader");
        }
        expect(failure).toEqual({
          failure_class:
            fixture.firstFailure === "reader SIGKILL" ? "transient" : "invalid_judgement",
          reason,
        });
        return;
      }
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
          const next = await invoke(stagedHandBack);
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
      await stagedHandBack?.stop();
      await rm(directory, { recursive: true, force: true });
    }
  }

  // Keep the approval and deadline cases away from concurrent worker startup.
  const needsOwnSlot = (fixture: LiveStageFixture) =>
    fixture.measurePreparation ||
    fixture.issueSpec !== undefined ||
    fixture.approvalScenario === "hand-back-after-verdict";
  const name = "a real judge saves a sealed verdict before handling $name";
  test.concurrent.each(fixtures.filter((fixture) => !needsOwnSlot(fixture)))(name, run);
  test.each(fixtures.filter(needsOwnSlot))(name, run);
  test.each(["question", "approval"] as const)(
    "the standalone judge leaves its own daily Learning %s to the owner",
    (kind) =>
      run({
        name: `own Learning ${kind} on the configured ledger`,
        currentTitle: title,
        label: "Keep the existing queue",
        lateHold: false,
        standalone: true,
        ...(kind === "approval"
          ? { approvalScenario: "intact", createdAt: "2026-01-01T23:00:00.000Z" }
          : {}),
        ownLearningAsk: kind,
      })
  );
  const pendingApprovalCases = [
    {
      name: "the proxy's request created after the recorded failure stays held",
      createdAt: arrived,
      record: {
        author: { kind: "session", id: "fixture-learning", proven: true },
        sentAt: "2026-01-01T23:40:00.000Z",
        hold: "own",
      },
    },
    {
      name: "a human request created before the recorded failure reaches judgment",
      createdAt: "2026-01-01T23:59:40.000Z",
      record: { author: { kind: "user", id: "maintainer@example.test", proven: true } },
    },
    {
      name: "the latest hand-back is unreadable and the original author is human",
      createdAt: "2026-01-01T23:58:40.000Z",
      record: {
        author: { kind: "user", id: "maintainer@example.test", proven: true },
        hold: "uncertain",
        unreadableHandBack: true,
      },
    },
    {
      name: "the latest hand-back is unreadable and the card was created an hour after the send",
      createdAt: "2026-01-01T23:58:40.000Z",
      record: {
        author: { kind: "user", id: "maintainer@example.test", proven: true },
        sentAt: "2026-01-01T22:58:40.000Z",
        unreadableHandBack: true,
      },
    },
    {
      name: "an unreadable writer on an earlier request stays held",
      createdAt: "2026-01-01T23:59:40.000Z",
      record: { hold: "uncertain" },
    },
    {
      name: "an unreadable writer at the end of the in-flight margin stays held",
      createdAt: arrived,
      record: { hold: "uncertain", sentAt: "2026-01-01T23:44:20.000Z" },
    },
    {
      name: "an unreadable writer beyond the in-flight margin reaches judgment",
      createdAt: arrived,
      record: { sentAt: "2026-01-01T23:44:19.999999Z" },
    },
  ] satisfies {
    name: string;
    createdAt: string;
    record: NonNullable<LiveStageFixture["terminalLearningApproval"]>;
  }[];
  test.each(pendingApprovalCases)(
    "the standalone judge checks pending approval attribution when $name",
    ({ name, createdAt, record }) =>
      run({
        name,
        currentTitle: title,
        label: "Keep the existing queue",
        lateHold: false,
        approvalScenario: "intact",
        createdAt,
        terminalLearningApproval: record,
      })
  );
}
