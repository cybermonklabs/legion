import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { dispatchReadBody } from "../../../skills/owner-proxy/scripts/lib/dispatch-ask.ts";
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
      if (path === `/api/v2/asks/${askId}`) {
        return {
          id: askId,
          ref: askLink,
          issue_key: "BUILD-4",
          artifact_id: null,
          state: "answered",
          asked_of: owner,
          question: "Which queue can we use?",
          options: [{ label: "Wait", description: "Run the drill before a switch." }],
          answer: { user: owner, at: answeredAt, text, selected: ["Wait"], ...overrides.answer },
          ...overrides.ask,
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
  expect(reads).toEqual([[`/api/v2/asks/${askId}`, asOf]]);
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

test.each([
  {
    name: "the question",
    field: "question",
    words: "the question of each ask whose wording a restore changed",
  },
  {
    name: "the options",
    field: "options",
    words: "the options of each ask whose wording a restore changed",
  },
  {
    name: "the anchor block ID",
    field: "anchor.block_id",
    words: "the block id of each anchor a backfill pinned with no event",
  },
  { name: "a matching offset", field: null, words: "the ids of ask options" },
  { name: "a missing cutoff receipt", field: null, words: null, failure: "no cutoff receipt" },
  {
    name: "a cutoff one microsecond late",
    field: null,
    words: "nothing",
    receiptAt: "2026-05-15T14:00:00.000001+02:00",
    failure: "different cut",
  },
])(
  "historical citation validates the Dispatch cutoff receipt with $name",
  async ({ field, words, receiptAt = "2026-05-15T14:00:00.000000+02:00", failure }) => {
    const directory = await mkdtemp(join(tmpdir(), "owner-proxy-citation-omissions-"));
    try {
      const log = join(directory, "dispatch-calls");
      const path = `/api/v2/asks/${askId}?as_of=${encodeURIComponent(asOf)}`;
      const body = {
        id: askId,
        ref: askLink,
        issue_key: "BUILD-4",
        artifact_id: null,
        state: "answered",
        question: field === "question" ? undefined : "Which queue can we use?",
        options:
          field === "options"
            ? undefined
            : [{ label: "Wait", description: "Run the drill first." }],
        anchor: { version: 3, block_id: field === "anchor.block_id" ? undefined : commentId },
        answer: { user: owner, at: answeredAt, text, selected: ["Wait"] },
      };
      await writeFile(
        join(directory, "dispatch"),
        `#!/bin/sh
printf '%s\\n' "$@" >> '${log}'
[ "$#" -eq 3 ] && [ "$1" = api ] && [ "$2" = --path ] && [ "$3" = '${path}' ] || exit 77
printf '%s\\n' '${JSON.stringify(body)}'
${words === null ? "" : `printf '%s\\n' "Left out at ${receiptAt}: ${words}" >&2`}
`,
        { mode: 0o700 }
      );
      const lib = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url);
      const result = await runInPrivateJudgeWorker(
        `
import { resolveVerdictCitations } from ${JSON.stringify(new URL("judge-citation-reads.ts", lib).href)};
import { dispatchGet } from ${JSON.stringify(new URL("dispatch-ask.ts", lib).href)};
import { rereadInstructionDecisions } from ${JSON.stringify(new URL("judge-instruction-decisions.ts", lib).href)};
import { UnreadableJudgeFact } from ${JSON.stringify(new URL("judge-read-failures.ts", lib).href)};
const { asOf, askLink, decisions, evidence, owner, directory } = workerData;
const config = { owner: { email: owner }, path: directory + "/config.json" };
const work = {
  item: "dispatch://BUILD-5/ask/44444444-4444-4444-8444-444444444444",
  kind: "questions", project: "BUILD", mode: "shadow", revision: null, arrived: asOf,
};
const outcome = (promise) => promise.then(
  (result) => ({ result }),
  (error) => ({ unreadable: error instanceof UnreadableJudgeFact, message: error.message })
);
parentPort.postMessage({
  citation: await outcome(resolveVerdictCitations(evidence, { asOf, records: decisions }, config, work)),
  reread: await outcome(rereadInstructionDecisions([askLink], { ownerEmail: owner, readDispatch: dispatchGet, asOf })),
});`,
        privateJudgeEnvironment(directory, { DISPATCH_URL: "http://127.0.0.1:1" }),
        { asOf, askLink, decisions, evidence, owner, directory }
      );
      const expected =
        failure || field
          ? {
              unreadable: true,
              message: expect.stringContaining(failure ?? `Dispatch left out ${field} at ${asOf}`),
            }
          : { result: [{ source: askLink, revision: expect.stringMatching(/^[0-9a-f]{64}$/) }] };
      expect(result).toEqual({ citation: expected, reread: expected });
      expect((await Bun.file(log).text()).trimEnd().split("\n")).toEqual([
        "api",
        "--path",
        path,
        "api",
        "--path",
        path,
      ]);
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);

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
  ["attests the requested cut", "Left out at 2026-05-15T12:00:00Z: nothing", null],
  ["omits the cut", "", "no cutoff receipt"],
  [
    "attests a different cut",
    "Left out at 2026-05-15T12:00:00.000001Z: nothing",
    "reported omissions at a different cut",
  ],
  [
    "attests two cuts",
    "Left out at 2026-05-15T12:00:00Z: nothing\nLeft out at 2026-05-15T12:00:00.000001Z: nothing",
    "multiple cutoff receipts",
  ],
] as const)("a historical native comment read %s", async (_, warning, failure) => {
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
    if (failure === null) {
      expect(await result).toEqual([{ source: commentLink, revision: expect.any(String) }]);
    } else {
      await expect(result).rejects.toThrow(failure);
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
    issue_key: "BUILD-4",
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
      if (path === "/api/v2/artifacts?issue=BUILD-4&slug=spec-queue-md" && cut === asOf) {
        const row = { id: artifact, issue_key: "BUILD-4", project: "BUILD", slug: "spec-queue-md" };
        return { items: [row], total: 1, next: null };
      }
      const first = `/api/v2/events?issue=BUILD-4&sort=-id&limit=100&as_of=${encodeURIComponent(asOf)}`;
      const next = `${first}&before=${reviews[0]?.id}`;
      const page =
        path === first
          ? { items: reviews.slice(0, 1), next }
          : path === next && { items: reviews.slice(1), next: null };
      if (page) {
        return dispatchReadBody(path, {
          code: 0,
          stdout: JSON.stringify(page),
          stderr: `Left out at ${asOf}: nothing`,
          timedOut: false,
        });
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

test("the citation adapter preserves the receipt from the exact project review event cut", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-review-cut-"));
  try {
    const artifact = "33333333-3333-4333-8333-333333333333";
    const source = `dispatch://BUILD/artifact/${artifact}@v2`;
    const reason = "The restore drill is ready.";
    const metadata = { id: artifact, issue_key: null, project: "BUILD", kind: "doc" };
    const events = {
      items: [
        {
          id: 19,
          seq: 6,
          artifact_id: artifact,
          issue_key: null,
          type: "artifact.approved",
          created_at: answeredAt,
          payload: {
            artifact_id: artifact,
            version: 2,
            actor: { kind: "user", id: owner },
            kind: "person",
            reason,
          },
        },
      ],
      next: null,
    };
    const cut = encodeURIComponent(asOf);
    await writeFile(
      join(directory, "dispatch"),
      `#!/bin/sh
[ "$#" -eq 3 ] && [ "$1" = api ] && [ "$2" = --path ] || exit 77
case "$3" in
'/api/v2/artifacts/${artifact}?as_of=${cut}')
  printf '%s\\n' '${JSON.stringify(metadata)}'
  printf '%s\\n' 'Left out at ${asOf}: nothing' >&2 ;;
'/api/v2/events?artifact=${artifact}&sort=-id&limit=100&as_of=${cut}')
  printf '%s\\n' '${JSON.stringify(events)}'
  if [ ! -e '${directory}/missing-receipt' ]; then
    printf '%s\\n' 'Left out at ${asOf}: nothing' >&2
  fi ;;
*) exit 77 ;;
esac
`,
      { mode: 0o700 }
    );
    const lib = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url);
    const result = await runInPrivateJudgeWorker(
      `import { resolveVerdictCitations } from ${JSON.stringify(new URL("judge-citation-reads.ts", lib).href)};
const { directory, asOf, owner, source, reason } = workerData;
const config = { owner: { email: owner }, path: directory + "/config.json" };
const work = { item: ${JSON.stringify(askLink)}, kind: "questions", project: "BUILD",
  mode: "shadow", revision: null, arrived: asOf };
const resolve = () => resolveVerdictCitations(
  [{ link: source, quote: reason }],
  { asOf, records: [{ kind: "review", link: source, quotes: [reason] }] },
  config,
  work
);
const sealed = await resolve();
await Bun.write(directory + "/missing-receipt", "");
const rejection = await resolve().then(() => "", (error) => error.message);
parentPort.postMessage({ sealed, rejection });`,
      privateJudgeEnvironment(directory, { DISPATCH_URL: "http://127.0.0.1:1" }),
      { directory, asOf, owner, source, reason }
    );
    expect(result).toEqual({
      sealed: [{ source, revision: expect.stringMatching(/^[0-9a-f]{64}$/) }],
      rejection: expect.stringContaining("no cutoff receipt"),
    });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
