import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  rereadInstructionDecisions,
  resolveInstructionDecisions,
} from "../../../skills/owner-proxy/scripts/lib/judge-instruction-decisions.ts";
import {
  privateJudgeEnvironment,
  runInPrivateJudgeWorker,
} from "./fixtures/private-judge-environment.ts";

const owner = "owner@example.test";
const askId = "11111111-1111-4111-8111-111111111111";
const commentId = "22222222-2222-4222-8222-222222222222";
const askLink = `dispatch://BUILD-4/ask/${askId}`;
const commentLink = `dispatch://BUILD-4/comment/${commentId}`;
const architectureLink = "ARCHITECTURE.md#L19";
const currentItem = "dispatch://BUILD-5";
const asOf = "2026-05-15T12:00:00.000Z";
const answeredAt = "2026-05-14T12:00:00.000Z";
const text = "Keep the old queue until the restore drill.";
const delegatedAct = { token_id: "owner-proxy-token", session: "fixture-proxy" };
const evidence = [
  { link: askLink, quote: "Keep the old queue" },
  { link: askLink, quote: "Wait" },
  { link: architectureLink, quote: "Preserve the oldest queue" },
  { link: currentItem, quote: "Work under review" },
];
const decisions = [
  { kind: "answer", link: askLink, quotes: [text, "Wait"] },
  { kind: "principle", link: architectureLink, quotes: ["Preserve the oldest queue"] },
] as const;

const ownerComment = {
  id: commentId,
  issue_key: "BUILD-4",
  artifact_id: null,
  ask_id: null,
  author: { id: owner, kind: "user", proven: true },
  body: "Keep nightly capacity on the old queue.",
  anchor: null,
  reply_to: null,
  answers: null,
  turn: null,
  resolved: false,
  resolved_by: null,
  resolved_at: null,
  edited_at: null,
  deleted_at: null,
  deleted_by: null,
  suggestion: null,
  created_at: answeredAt,
  mentions: [],
  deliveries: [],
  reply_block: null,
  replies: [],
};

function sourceReader(
  overrides: {
    answer?: Record<string, unknown>;
    ask?: Record<string, unknown>;
    comment?: Record<string, unknown>;
  } = {}
) {
  const reads: [string, string | undefined][] = [];
  const read = {
    ownerEmail: owner,
    asOf,
    readDispatch: async (path: string, cutoff?: string) => {
      reads.push([path, cutoff]);
      if (path === `/api/v1/asks/${askId}`) {
        return {
          ask: {
            id: askId,
            issue_key: "BUILD-4",
            artifact_id: null,
            state: "answered",
            asked_of: owner,
            question: "Which queue can we use?",
            options: [{ label: "Wait", description: "Run the drill before a switch." }],
            answer: { user: owner, at: answeredAt, text, selected: ["Wait"], ...overrides.answer },
            ...overrides.ask,
          },
        };
      }
      if (path === `/api/v2/comments/${commentId}`) {
        return { ...ownerComment, ...overrides.comment };
      }
      throw new Error(`Unexpected source ${path}`);
    },
  };
  return { read, reads };
}

test("the resolver binds one native owner revision for duplicate citations and ignores ordinary facts", async () => {
  const { read, reads } = sourceReader();
  const result = await resolveInstructionDecisions(evidence, decisions, read);
  expect(result).toEqual([{ source: askLink, revision: expect.any(String) }]);
  expect(result[0]?.revision).toBeTruthy();
  expect(reads).toEqual([[`/api/v1/asks/${askId}`, asOf]]);
  expect(await rereadInstructionDecisions([askLink], read)).toEqual(result);

  const edited = sourceReader({ ask: { question: "Which queue can we use in staging?" } });
  const rechecked = await rereadInstructionDecisions([askLink], edited.read);
  expect(rechecked[0]?.source).toBe(askLink);
  expect(rechecked[0]?.revision).not.toBe(result[0]?.revision);
});

test.each([
  { problem: "different ask", overrides: { ask: { id: commentId } } },
  { problem: "different issue", overrides: { ask: { issue_key: "BUILD-9" } } },
  { problem: "different answerer", overrides: { answer: { user: "other@example.test" } } },
  { problem: "delegated answer", overrides: { answer: { act: delegatedAct } } },
  { problem: "answer after the cutoff", overrides: { answer: { at: "2026-05-16T12:00:00.000Z" } } },
  { problem: "different wording", overrides: { answer: { text: "Move now.", selected: [] } } },
])("the resolver rejects a cited $problem", async ({ overrides }) => {
  const { read } = sourceReader(overrides);
  await expect(resolveInstructionDecisions(evidence, decisions, read)).rejects.toThrow(askLink);
});

test("a native comment edit supersedes the old revision even when the quoted line stays", async () => {
  const quote = "Keep nightly capacity on the old queue.";
  const original = sourceReader();
  const sealed = await resolveInstructionDecisions(
    [{ link: commentLink, quote }],
    [{ kind: "answer", link: commentLink, quotes: [quote] }],
    original.read
  );
  expect(sealed).toEqual([{ source: commentLink, revision: expect.any(String) }]);
  const edited = sourceReader({
    comment: {
      edited_at: "2026-05-15T10:00:00.000Z",
      body: `${quote} Revisit after a week.`,
    },
  });
  const reread = await rereadInstructionDecisions([commentLink], edited.read);
  expect(reread[0]?.revision).not.toBe(sealed[0]?.revision);
});

test("a delegated comment is not one of the owner's own decisions", async () => {
  const { read } = sourceReader({
    comment: { author: { id: owner, kind: "user", proven: true, act: delegatedAct } },
  });
  await expect(rereadInstructionDecisions([commentLink], read)).rejects.toThrow(commentLink);
});

test.each([
  ["attests the requested cut", "Left out at 2026-05-15T12:00:00Z: nothing", true],
  ["omits the cut", "", false],
  ["attests a different cut", "Left out at 2026-05-15T12:00:00.000001Z: nothing", false],
] as const)("a historical native comment read %s", async (_, warning, verified) => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-comment-v2-"));
  const path = `/api/v2/comments/${commentId}?as_of=${encodeURIComponent(asOf)}`;
  try {
    await writeFile(
      join(directory, "dispatch"),
      `#!/bin/sh
if [ "$*" != "api --path $EXPECTED_ROUTE" ]; then
  printf 'Unexpected route: %s\\n' "$*" >&2
  exit 88
fi
printf '%s\\n' "$COMMENT"
if [ -n "$CUT_WARNING" ]; then printf '%s\\n' "$CUT_WARNING" >&2; fi
`,
      { mode: 0o700 }
    );
    const citationReader = new URL(
      "../../../skills/owner-proxy/scripts/lib/judge-citation-reads.ts",
      import.meta.url
    ).href;
    const nativeDecisions = new URL(
      "../../../skills/owner-proxy/scripts/lib/judge-instruction-decisions.ts",
      import.meta.url
    ).href;
    const result = runInPrivateJudgeWorker(
      `import { instructionDecisionRead } from ${JSON.stringify(citationReader)};
import { rereadInstructionDecisions } from ${JSON.stringify(nativeDecisions)};
const config = { path: ${JSON.stringify(directory)}, owner: { email: ${JSON.stringify(owner)} } };
const work = { kind: "questions", item: "dispatch://BUILD-5", project: "BUILD" };
const read = instructionDecisionRead(config, work, ${JSON.stringify(asOf)});
parentPort.postMessage(await rereadInstructionDecisions([${JSON.stringify(commentLink)}], read));`,
      privateJudgeEnvironment(directory, {
        EXPECTED_ROUTE: path,
        COMMENT: JSON.stringify(ownerComment),
        CUT_WARNING: warning,
      })
    );
    if (verified) {
      expect(await result).toEqual([{ source: commentLink, revision: expect.any(String) }]);
    } else {
      await expect(result).rejects.toThrow("did not acknowledge the requested cutoff");
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("an unavailable exact citation propagates its read failure through the shared leaf", async () => {
  await expect(
    rereadInstructionDecisions([askLink], {
      ownerEmail: owner,
      readDispatch: async () => {
        throw new Error("Native reader unavailable");
      },
    })
  ).rejects.toThrow("Native reader unavailable");
});

test("a versioned review citation binds the native owner review and detects its later replacement", async () => {
  const link = "dispatch://BUILD-4/artifact/spec-queue-md@v2";
  const artifact = "33333333-3333-4333-8333-333333333333";
  const reason = "The rollback is missing its restore drill.";
  const review = {
    id: 19,
    seq: 6,
    type: "artifact.changes_requested",
    created_at: answeredAt,
    payload: {
      artifact_id: artifact,
      kind: "person",
      version: 2,
      actor: { kind: "user", id: owner, proven: true, act: null as null | typeof delegatedAct },
      reason,
      carries_version: null,
    },
  };
  let reviews = [
    { ...review, id: 20, seq: 7, payload: { ...review.payload, carries_version: 1 } },
    review,
  ];
  const read = {
    ownerEmail: owner,
    asOf,
    readDispatch: async (path: string, cut?: string) => {
      expect(cut).toBe(asOf);
      if (path === "/api/v1/issues/BUILD-4/artifacts/spec-queue-md") {
        return { id: artifact, issue_key: "BUILD-4", project: "BUILD", slug: "spec-queue-md" };
      }
      if (path === "/api/v1/issues/BUILD-4/events?order=desc&limit=100") {
        return reviews;
      }
      throw new Error(`Unexpected review source ${path}`);
    },
  };
  const sealed = await resolveInstructionDecisions(
    [{ link, quote: reason }],
    [{ kind: "review", link, quotes: [reason] }],
    read
  );
  expect(sealed).toEqual([{ source: link, revision: expect.any(String) }]);
  expect(await rereadInstructionDecisions([link], read)).toEqual(sealed);
  reviews = [
    {
      ...review,
      id: 21,
      seq: 8,
      payload: { ...review.payload, actor: { ...review.payload.actor, act: delegatedAct } },
    },
    ...reviews,
  ];
  expect(await rereadInstructionDecisions([link], read)).toEqual(sealed);
  reviews = [
    {
      ...review,
      id: 22,
      seq: 9,
      type: "artifact.approved",
      created_at: "2026-05-15T10:00:00.000Z",
      payload: { ...review.payload, reason: "The restore drill is now in the plan." },
    },
    ...reviews,
  ];
  const reread = await rereadInstructionDecisions([link], read);
  expect(reread[0]?.revision).not.toBe(sealed[0]?.revision);
});
