import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { OwnerWords } from "../../../skills/owner-proxy/scripts/lib/learning-daily-store-native.ts";

const owner = "t7-owner@example.test";
const askId = "e78690ae-79f8-4157-8b20-d5cd5d7e288b";
const path = `/api/v1/asks/${askId}`;
const askRef = `dispatch://TSEVEN-1/ask/${askId}`;
const link = `${askRef}#b-b3`;
const at = "2026-12-31T17:34:41.898352Z";
const text = "For every recovery, restore from backup before switching traffic.";
const selected = ["Record the decision"];
const answer = { user: owner, at, text, selected };
const ownerActor = { kind: "user", id: owner, proven: true };
const act = { token_id: "249c3537-0e97-4603-b2ea-d799ffb3c9d5" };
const source = { link, at, text, selected, project: "TSEVEN", eventId: 1798738455879 };
const ask = {
  id: askId,
  issue_key: "TSEVEN-1",
  artifact_id: null,
  question: "What applies to the synthetic case?",
  options: [{ id: "b2", label: selected[0] }],
  state: "answered",
  answer: { ...answer, id: "b3" },
};
const thread = {
  ask,
  answers: [answer],
  replies: [],
  edits: [],
  followers: [],
  claimant: null,
  route: null,
  route_holder: null,
};
const reply = {
  id: "9be145c0-cb9f-4033-bc74-ed57c8d5d665",
  ask_id: askId,
  issue_key: ask.issue_key,
  artifact_id: null,
  author: ownerActor,
  body: text,
  created_at: at,
  deleted_at: null,
  reply_to: null,
  reply_block: {
    node: `ask/${askId}#b3`,
    block_id: "b3",
    ref: link,
    text: "Record the other decision",
    removed: false,
  },
};
const replyThread = {
  ...thread,
  ask: {
    ...ask,
    options: [...ask.options, { id: "b3", label: "Record the other decision" }],
    state: "open",
    answer: null,
  },
  answers: [],
  replies: [reply],
};
const replySource = { ...source, selected: undefined };
const relatedId = "40bcc2b6-9108-464c-860f-960425b4ce8c";
const relatedPath = `/api/v1/asks/${relatedId}`;
const relatedRef = `dispatch://TSEVEN-1/ask/${relatedId}`;
const relatedAsk = { ...ask, id: relatedId };

async function context(body: object, citation: OwnerWords, holdRelated = false) {
  const dir = await mkdtemp(join(tmpdir(), "t7-cited-ask-"));
  try {
    const dispatch = join(dir, "dispatch");
    await writeFile(
      dispatch,
      `#!/bin/sh
[ "$#" = 3 ] && [ "$1" = api ] && [ "$2" = --path ] || exit 97
case "$3" in
  ${path}) printf '%s\\n' "$T7_CITED_ASK" ;;
  ${relatedPath}) printf '%s\\n' "$T7_RELATED_ASK" ;;
  /api/v1/search/results\\?*) printf '%s\\n' "$T7_CITED_SEARCH" ;;
  *) exit 97 ;;
esac
`,
      { mode: 0o700 }
    );
    const lib = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url);
    const program = `
      import { dailyCitedContext } from ${JSON.stringify(new URL("learning-daily-context.ts", lib).href)};
      import { DailyReadFailure } from ${JSON.stringify(new URL("learning-daily-history-read.ts", lib).href)};
      const citation = ${JSON.stringify(citation)};
      const refs = [];
      const ownAsk = ${holdRelated} ? async (ref) => {
        refs.push(ref);
        return ref === ${JSON.stringify(relatedRef)};
      } : undefined;
      const context = dailyCitedContext({ path: ${JSON.stringify(dispatch)},
        owner: { email: ${JSON.stringify(owner)}, github: "fixture-owner" } }, citation.at, new Set(), ownAsk);
      try {
        const { record, earlier, later } = await context(citation, citation.text);
        console.log(JSON.stringify({ record: JSON.parse(record), earlier, later, refs }));
      } catch (error) {
        if (!(error instanceof DailyReadFailure)) throw error;
        const { item, read, revision, terminal, message } = error;
        console.log(JSON.stringify({ item, read, revision, terminal, message }));
      }
    `;
    const child = Bun.spawn([process.execPath, "-e", program], {
      env: {
        ...process.env,
        PATH: `${dir}:${process.env.PATH ?? ""}`,
        XDG_STATE_HOME: dir,
        T7_CITED_ASK: JSON.stringify(body),
        T7_RELATED_ASK: JSON.stringify({ ...thread, ask: relatedAsk }),
        T7_CITED_SEARCH: JSON.stringify({
          results: holdRelated
            ? [{ kind: "ask", id: relatedId, issue_key: relatedAsk.issue_key, ask: relatedAsk }]
            : [],
        }),
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [status, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect(status, stderr).toBe(0);
    return JSON.parse(stdout);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

test("daily context proves a native cited answer whose block ID exists only on ask.answer", async () => {
  expect(await context(thread, source)).toMatchObject({ record: thread });
});

test("daily context proves a cited legacy answer with its own block ID in answer history", async () => {
  const historical = {
    ...thread,
    ask: { ...ask, answer: { ...answer, id: "b9", text: "A later decision." } },
    answers: [{ ...answer, id: "b3" }],
  };
  expect(await context(historical, source)).toMatchObject({ record: historical });
});

test("daily context proves a cited owner's reply attached to the named ask block", async () => {
  expect(await context(replyThread, replySource)).toMatchObject({ record: replyThread });
});

test.each([
  ["delegated answer", { ...thread, ask: { ...ask, answer: { ...ask.answer, act } } }, source],
  [
    "different answer ID",
    { ...thread, ask: { ...ask, answer: { ...ask.answer, id: "b9" } } },
    source,
  ],
  [
    "different answer body",
    { ...thread, ask: { ...ask, answer: { ...ask.answer, text: "A different decision." } } },
    source,
  ],
  ["different ask scope", { ...thread, ask: { ...ask, issue_key: "TSEVEN-2" } }, source],
  [
    "delegated reply",
    { ...replyThread, replies: [{ ...reply, author: { ...ownerActor, act } }] },
    replySource,
  ],
  [
    "reply to a comment block with the same ID",
    {
      ...replyThread,
      replies: [
        { ...reply, reply_block: { ...reply.reply_block, node: `comment/${reply.id}#b3` } },
      ],
    },
    replySource,
  ],
  [
    "different reply body",
    { ...replyThread, replies: [{ ...reply, body: "A different decision." }] },
    replySource,
  ],
] as const)(
  "daily context reports an unproved cited record for a %s",
  async (_why, body, citation) => {
    expect(await context(body, citation)).toEqual({
      item: link,
      read: path,
      revision: source.eventId,
      terminal: true,
      message: `Cannot prove the cited record ${link} GET ${path}`,
    });
  }
);

test("daily context filters only the exact validated related ask reference", async () => {
  expect(await context(thread, source, true)).toEqual({
    record: thread,
    earlier: [],
    later: [],
    refs: [relatedRef],
  });
});
