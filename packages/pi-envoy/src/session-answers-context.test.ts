import { afterEach, expect, jest, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { SessionAnswer } from "@legion/contracts";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import {
  readSessionAnswers,
  recoverSessionAnswersSnapshot,
  renderSessionAnswers,
  SESSION_ANSWERS_MARKER,
  SESSION_ANSWERS_WINDOW_MS,
  sessionAnswersFailureLine,
  sessionAnswersWindow,
  sessionAnswersWords,
} from "@legion/envoy-client/session-answers";
import { messageKey } from "@legion/pi-shared/context-request";
import { HANDLED_ATTEMPT_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import { newestMessage } from "@legion/pi-shared/test/omp-harness";
import { realTimeDeadline } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  answersSentEntry,
  ask,
  branchOf,
  grepCall,
  grepResult,
  ITEM,
  LIST,
  noBranch,
  readCall,
  readResult,
  recordedFor,
  requestOf,
  skill,
} from "../test/session-answers-requests";
import {
  type CarriedAnswers,
  type LegacyOmission,
  type SessionAnswersRequest,
  withoutSessionAnswers,
  withSessionAnswers,
} from "./session-answers-context";
import { STOP_WITHDRAWN_ENTRY, withdrawnMessages } from "./stop-withdrawn";
import {
  MESSAGE_TAKEN_ENTRY,
  messageTaken,
  NO_TAKES,
  readTakesAhead,
  type SessionTakes,
  sessionTakes,
} from "./untaken-messages";
import { UnwrittenFrames } from "./unwritten-frames";

const REPLACES =
  "This list replaces every earlier list of people's answers in this conversation, and every earlier line saying the list could not be read: read only the newest one as current.";
const UPDATE =
  "These items add to or update earlier lists. For each item, its latest version is current; other earlier items remain current unless withdrawn.";
const NO_ITEM = `${SESSION_ANSWERS_MARKER}\n\nNo item: every item an earlier list showed was withdrawn or is now older than 72 hours.`;

function sent(...blocks: string[]) {
  return { role: "user", content: blocks.map((text) => ({ type: "text", text })), timestamp: 0 };
}

function listOf(text: string) {
  return sent(text, REPLACES);
}

function deltaOf(text: string) {
  return sent(text, `${UPDATE}\nThis read succeeded; it replaces earlier read-failure lines.`);
}

function defined<T>(value: T | undefined): T {
  if (value === undefined) throw new Error("the request returned undefined");
  return value;
}

const list = listOf(LIST);
const olderList = sent(LIST);
const reply = {
  role: "assistant",
  content: [{ type: "text", text: "Fixed." }],
  stopReason: "stop",
  timestamp: 4,
};

const sideTurnNotice = {
  role: "developer",
  content: [
    {
      type: "text",
      text: "<system-reminder>\nEphemeral side-channel turn; reuses current conversation context.\nTool catalog attached only to keep prompt cache warm; tools NOT available this turn.\nDo NOT emit tool calls; reply plain text only. Tool calls discarded without execution.\n</system-reminder>\n",
    },
  ],
  attribution: "agent",
  timestamp: 10,
};
const sidePrompt = {
  role: "user",
  content: [{ type: "text", text: "<btw>\nQuestion:\nWhat is up?\n</btw>" }],
  attribution: "agent",
  timestamp: 11,
};
const handoffPrompt = {
  role: "user",
  content: [
    {
      type: "text",
      text: "<critical>\nWrite a handoff document for another instance of yourself.\nThe handoff MUST be sufficient for seamless continuation without access to this conversation.\n</critical>",
    },
  ],
  attribution: "agent",
  timestamp: 12,
};

const DELIVERED_AT = "2026-10-27T10:00:05.123Z";
const deliveryEntry = {
  type: "custom_message",
  id: "c1",
  customType: "envoy-message",
  content: "envoy:\n  notice: CI finished",
  display: true,
  timestamp: DELIVERED_AT,
};
const delivery = {
  role: "custom",
  customType: "envoy-message",
  content: "envoy:\n  notice: CI finished",
  display: true,
  timestamp: new Date(DELIVERED_AT).getTime(),
};
const deliveryReply = {
  role: "assistant",
  content: [{ type: "text", text: "CI is green." }],
  stopReason: "stop",
  timestamp: new Date(DELIVERED_AT).getTime() + 1_000,
};
const SUMMARIZED_AT = "2026-10-27T10:00:06.456Z";
const summaryEntry = {
  type: "branch_summary",
  id: "b1",
  summary: "The other branch tried a rewrite.",
  fromId: "e0",
  timestamp: SUMMARIZED_AT,
};
const branchSummary = {
  role: "branchSummary",
  summary: "The other branch tried a rewrite.",
  fromId: "e0",
  timestamp: new Date(SUMMARIZED_AT).getTime(),
};

const SINCE = "2026-10-24T12:00:00.000Z";

function carry(text: string | undefined, since = SINCE): CarriedAnswers | undefined {
  if (text === undefined) return undefined;
  const items = Array.from(
    text.matchAll(/^(\d{4}-\S+) · (.+)\n(.+)$/gm),
    (match): SessionAnswer => ({
      ...ITEM,
      at: match[1] ?? "",
      id: match[2] ?? "",
      text: match[3] ?? "",
    })
  );
  return { text, words: sessionAnswersWords(items), since };
}

function reading(text: string | undefined): {
  readonly read: () => Promise<CarriedAnswers | undefined>;
  readonly calls: () => number;
} {
  let calls = 0;
  return {
    read: async () => {
      calls += 1;
      return carry(text);
    },
    calls: () => calls,
  };
}

test("the list goes after the request's last message, as a message of its own", async () => {
  const { read } = reading(LIST);
  expect(await withSessionAnswers([skill, ask], requestOf(read, noBranch))).toEqual([
    skill,
    ask,
    list,
  ]);
});

test.each([false, true])(
  "an emptied cached list keeps failure handling correct after Stop (no answers route: %s)",
  async (withoutCommand) => {
    const now = Date.parse("2026-10-27T12:00:00.000Z");
    const item = {
      ...ITEM,
      id: "queued-cache-only",
      at: "2026-10-27T11:00:00.000Z",
      text: "This cached queued message must not run.",
    };
    const reason = withoutCommand ? "this Dispatch build has no answers route" : "read timed out";
    const options = {
      now,
      total: 1,
      cached: { readAt: new Date(now).toISOString(), reason },
      withoutCommand,
    };
    const read = async (): Promise<CarriedAnswers> => {
      const rendered = renderSessionAnswers([item], options);
      return {
        text: rendered.text,
        words: sessionAnswersWords([item]),
        since: SINCE,
        reason,
        snapshot: { items: [item], options, shown: rendered.shown },
      };
    };
    const branch = branchOf(ask, {
      type: "custom",
      customType: STOP_WITHDRAWN_ENTRY,
      data: { turnId: "cache-stop", messageIds: [item.id], at: now },
    });
    const told: [string, boolean][] = [];
    const result = await withSessionAnswers([skill, ask], {
      ...requestOf(read, branch),
      readFailed: (why, shown) => told.push([why, shown]),
    });
    expect(JSON.stringify(result) ?? "").not.toContain(item.text);
    expect(result).toEqual(
      withoutCommand ? undefined : [skill, ask, sent(sessionAnswersFailureLine(reason))]
    );
    expect(told).toEqual([[reason, !withoutCommand]]);
  }
);

test("after a tool round the list follows the tool result, which keeps its own content", async () => {
  const { read } = reading(LIST);
  const messages = [skill, ask, readCall, readResult];
  expect(
    await withSessionAnswers(messages, requestOf(read, branchOf(ask, readCall, readResult)))
  ).toEqual([...messages, list]);
});

const LATER = `${SESSION_ANSWERS_MARKER}\n\n2026-10-27T11:00:00.000Z · bob sent you a message\nAlso check the docs.\n\n2026-10-27T10:00:00.000Z · alice answered your ask\nShip it.`;
const later = listOf(LATER);

function readingEach(
  ...reads: (string | CarriedAnswers | undefined)[]
): () => Promise<CarriedAnswers | undefined> {
  let call = 0;
  return async () => {
    const next = reads[Math.min(call++, reads.length - 1)];
    return typeof next === "string" ? carry(next) : next;
  };
}

const FAILURE = sessionAnswersFailureLine("Dispatch did not answer within 800 ms");
const failureLine = sent(FAILURE);
const failedRead = (reason: string) => ({ text: sessionAnswersFailureLine(reason), reason });

const summary = { role: "compactionSummary", summary: "Earlier work.", timestamp: 0 };
const done = {
  role: "assistant",
  content: [{ type: "text", text: "Fixed." }],
  stopReason: "stop",
  timestamp: 7,
};
const docs = { role: "user", content: [{ type: "text", text: "Now the docs." }], timestamp: 8 };
const docsCall = {
  role: "assistant",
  content: [{ type: "toolCall", id: "call-3", name: "read", arguments: { path: "README.md" } }],
  timestamp: 9,
};
const docsResult = {
  role: "toolResult",
  toolCallId: "call-3",
  toolName: "read",
  content: [{ type: "text", text: "# Docs" }],
  isError: false,
  timestamp: 10,
};
const opened = [summary, skill, ask];
const deep = [...opened, readCall, readResult, grepCall, grepResult];
const asked = [...deep, done, docs];
const followed = [...asked, docsCall, docsResult];

async function deepRequests(
  session: object,
  ...reads: (string | CarriedAnswers | undefined)[]
): Promise<(unknown[] | undefined)[]> {
  const read = readingEach(...reads);
  const carried: (unknown[] | undefined)[] = [];
  for (const messages of [opened, deep, asked, followed].slice(0, reads.length)) {
    carried.push(await withSessionAnswers([...messages], requestOf(read, noBranch, session)));
  }
  return carried;
}

function keepsSent(
  previous: readonly unknown[] | undefined,
  next: readonly unknown[] | undefined
): void {
  expect(previous).toBeDefined();
  expect(JSON.stringify(next?.slice(0, previous?.length))).toBe(JSON.stringify(previous));
}

function listWithSentence(text: string) {
  return {
    role: "user",
    content: [
      { type: "text", text },
      { type: "text", text: expect.stringContaining("This list replaces every earlier list") },
    ],
    timestamp: 0,
  };
}

const EDITED = `${SESSION_ANSWERS_MARKER}\n\n2026-10-27T10:00:00.000Z · alice answered your ask\nShip it after the docs.`;

test("prefix case: a new answer goes after the last message, and the list sent stays where it went", async () => {
  const [, placed, changed] = await deepRequests({}, LIST, LIST, LATER);
  keepsSent(placed, changed);
  expect(changed?.slice(placed?.length)).toEqual([done, docs, listWithSentence(LATER)]);
  expect(placed?.slice(opened.length)).toEqual([
    listWithSentence(LIST),
    readCall,
    readResult,
    grepCall,
    grepResult,
  ]);
});

test("prefix case: a retraction that leaves an item goes after the last message, and the list sent stays where it went", async () => {
  const [, placed, changed] = await deepRequests({}, LATER, LATER, LIST);
  keepsSent(placed, changed);
  expect(changed?.slice(placed?.length)).toEqual([done, docs, listWithSentence(LIST)]);
});

test("prefix case: an edit goes after the last message, and the list sent stays where it went", async () => {
  const [, placed, changed] = await deepRequests({}, LIST, LIST, EDITED);
  keepsSent(placed, changed);
  expect(changed?.slice(placed?.length)).toEqual([done, docs, listWithSentence(EDITED)]);
});

test("prefix case: a failed read with no list to give appends the failure line, and the list sent stays where it went", async () => {
  const failed = failedRead("Dispatch did not answer within 800 ms");
  const [, placed, changed] = await deepRequests({}, LIST, LIST, failed);
  keepsSent(placed, changed);
  expect(changed?.slice(placed?.length)).toEqual([done, docs, failureLine]);
});

test("prefix case: the list a read gives after a failure line goes after the last message, and the failure line stays where it went", async () => {
  const failed = failedRead("Dispatch did not answer within 800 ms");
  const [, , withFailure, recovered] = await deepRequests({}, LIST, LIST, failed, LIST);
  keepsSent(withFailure, recovered);
  expect(recovered?.slice(withFailure?.length)).toEqual([
    docsCall,
    docsResult,
    listWithSentence(LIST),
  ]);
});

test("prefix case: after a restart the first request carries every answers message sent at its old place, with its bytes", async () => {
  const session = {};
  const [, , changed] = await deepRequests(session, LIST, LIST, LATER);
  const [first, second] = recordedFor(session).map((data, index) =>
    answersSentEntry(data, `s${index}`)
  );
  const branch = branchOf(
    ask,
    first,
    readCall,
    readResult,
    grepCall,
    grepResult,
    done,
    docs,
    second,
    docsCall,
    docsResult
  );
  const resumed = await withSessionAnswers([...followed], requestOf(readingEach(LATER), branch));
  expect(resumed).toEqual([...(changed ?? []), docsCall, docsResult]);
  keepsSent(changed, resumed);
});

const COMMENT: SessionAnswer = {
  ...ITEM,
  kind: "comment",
  relation: "commented_on_an_issue",
  id: "c-1",
  at: "2026-10-27T10:00:00.000Z",
  author: { kind: "user", id: "alice" },
  text: "Hold the release until the docs land.",
  owner: { issue: { key: "CORE-7", title: "Release notes" } },
  ref: "dispatch://CORE-7/comment/c-1",
  href: "/issues/CORE-7#comment-c-1",
};
const COMMENTED = `${SESSION_ANSWERS_MARKER}\n\n2026-10-27T10:00:00.000Z · user alice · commented on an issue\ndispatch://CORE-7/comment/c-1 · CORE-7: Release notes\nHold the release until the docs land.`;
const DELETED_COMMENT: SessionAnswer = {
  ...COMMENT,
  deleted_at: "2026-10-27T11:30:00.000Z",
  deleted_by: { kind: "user", id: "alice" },
  text: "",
};
const DELETED = `${SESSION_ANSWERS_MARKER}\n\n2026-10-27T10:00:00.000Z · user alice · commented on an issue · Deleted by user alice at 2026-10-27T11:30:00.000Z\ndispatch://CORE-7/comment/c-1 · CORE-7: Release notes`;
const EDITED_COMMENT: SessionAnswer = {
  ...COMMENT,
  edited_at: "2026-10-27T11:00:00.000Z",
  text: "Hold the release until the changelog lands too.",
};
const EDITED_COMMENTED = `${SESSION_ANSWERS_MARKER}\n\n2026-10-27T10:00:00.000Z · user alice · commented on an issue · edited 2026-10-27T11:00:00.000Z\ndispatch://CORE-7/comment/c-1 · CORE-7: Release notes\nHold the release until the changelog lands too.`;

function readOf(item: SessionAnswer): CarriedAnswers {
  const now = Date.parse(SINCE) + SESSION_ANSWERS_WINDOW_MS;
  return {
    text: renderSessionAnswers([item], { now }).text,
    words: sessionAnswersWords([item]),
    since: SINCE,
  };
}

test("a comment deleted, or edited, appends a list showing it so with the sentence that it replaces every earlier list, and the list sent stays where it went", async () => {
  for (const [changed, shown] of [
    [DELETED_COMMENT, DELETED],
    [EDITED_COMMENT, EDITED_COMMENTED],
  ] as const) {
    const session = {};
    const [placed, next] = await deepRequests(session, readOf(COMMENT), readOf(changed));
    keepsSent(placed, next);
    expect(next?.slice(placed?.length)).toEqual([
      readCall,
      readResult,
      grepCall,
      grepResult,
      listOf(shown),
    ]);
    expect(JSON.stringify(next?.at(-1))).not.toContain(COMMENT.text);
    expect(placed?.slice(opened.length)).toEqual([listOf(COMMENTED)]);
    expect(recordedFor(session)).toStrictEqual([
      {
        after: "user@1",
        blocks: [COMMENTED, REPLACES],
        words: sessionAnswersWords([COMMENT]),
        taken_rule: true,
      },
      {
        after: "toolResult@6#call-2",
        blocks: [shown, REPLACES],
        words: sessionAnswersWords([changed]),
        taken_rule: true,
      },
    ]);
  }
});

test("a list with no new item stays where it first went: the request still ends with its own last message", async () => {
  const session = {};
  const read = readingEach(LIST);
  expect(await withSessionAnswers([skill, ask], requestOf(read, noBranch, session))).toEqual([
    skill,
    ask,
    list,
  ]);
  const turn = [skill, ask, readCall, readResult, grepCall, grepResult];
  for (let request = 0; request < 3; request += 1) {
    const carried = await withSessionAnswers([...turn], requestOf(read, noBranch, session));
    expect(carried).toEqual([skill, ask, list, readCall, readResult, grepCall, grepResult]);
    expect(carried?.at(-1)).toBe(grepResult);
  }
});

test("a new item goes after the request's last message, the list before it stays where it went, and both stay on the requests after it", async () => {
  const session = {};
  const read = readingEach(LIST, LATER);
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], requestOf(read, noBranch, session))).toEqual([
    skill,
    ask,
    list,
    readCall,
    readResult,
    later,
  ]);
  expect(
    await withSessionAnswers([...turn, grepCall, grepResult], requestOf(read, noBranch, session))
  ).toEqual([skill, ask, list, readCall, readResult, later, grepCall, grepResult]);
});

const BOB = `${SESSION_ANSWERS_MARKER}\n\n2026-10-27T11:00:00.000Z · bob sent you a message\nAlso check the docs.`;
const PAST_ALICE = "2026-10-27T10:30:00.000Z";

test("a list that only lost items to the window, or changed its header, keeps its place and its bytes", async () => {
  const session = {};
  const cached = `${SESSION_ANSWERS_MARKER}\nAs read at 2026-10-27T11:00:00.000Z; this read failed: Dispatch did not answer within 800 ms.\n\n2026-10-27T11:00:00.000Z · bob sent you a message\nAlso check the docs.`;
  const read = readingEach(LATER, carry(BOB, PAST_ALICE), carry(cached, PAST_ALICE));
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], requestOf(read, noBranch, session))).toEqual([
    skill,
    ask,
    later,
    readCall,
    readResult,
  ]);
  expect(
    await withSessionAnswers([...turn, grepCall, grepResult], requestOf(read, noBranch, session))
  ).toEqual([skill, ask, later, readCall, readResult, grepCall, grepResult]);
});

test("an item gone from the read while its time is inside the window appends a list without it", async () => {
  const session = {};
  const read = readingEach(LATER, LIST);
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], requestOf(read, noBranch, session))).toEqual([
    skill,
    ask,
    later,
    readCall,
    readResult,
    list,
  ]);
});

test('retracting the last item appends the "no item" list, and a later read with no text appends nothing', async () => {
  const session = {};
  const read = readingEach(LIST, { text: undefined, words: [], since: SINCE });
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  const noItem = sent(NO_ITEM, REPLACES);
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], requestOf(read, noBranch, session))).toEqual([
    skill,
    ask,
    list,
    readCall,
    readResult,
    noItem,
  ]);
  expect(recordedFor(session).at(-1)).toStrictEqual({
    after: "toolResult@3#call-1",
    blocks: [NO_ITEM, REPLACES],
    words: [],
    taken_rule: true,
  });
  expect(
    await withSessionAnswers([...turn, grepCall, grepResult], requestOf(read, noBranch, session))
  ).toEqual([skill, ask, list, readCall, readResult, noItem, grepCall, grepResult]);
});

test("an item written after a list kept with another read line appends a list with the text of that read", async () => {
  const session = {};
  const stale = `${SESSION_ANSWERS_MARKER}\nAs read at 2026-10-27T11:00:00.000Z; this read failed: Dispatch did not answer within 800 ms.\n\n2026-10-27T10:00:00.000Z · alice answered your ask\nShip it.`;
  const read = readingEach(LIST, stale, LATER);
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], requestOf(read, noBranch, session))).toEqual([
    skill,
    ask,
    list,
    readCall,
    readResult,
  ]);
  expect(
    await withSessionAnswers([...turn, grepCall, grepResult], requestOf(read, noBranch, session))
  ).toEqual([skill, ask, list, readCall, readResult, grepCall, grepResult, later]);
});

test("a read with no text and no words keeps the list sent where it went", async () => {
  const session = {};
  const read = readingEach(LIST, undefined, LIST);
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], requestOf(read, noBranch, session))).toEqual([
    skill,
    ask,
    list,
    readCall,
    readResult,
  ]);
  expect(
    await withSessionAnswers([...turn, grepCall, grepResult], requestOf(read, noBranch, session))
  ).toEqual([skill, ask, list, readCall, readResult, grepCall, grepResult]);
});

test("a read with no text while the session compacts, or right after a compaction's cut, carries no list", async () => {
  const session = {};
  const read = readingEach(LIST, undefined);
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  const turn = [skill, ask, readCall, readResult];
  expect(
    await withSessionAnswers([...turn], requestOf(read, noBranch, session, true))
  ).toBeUndefined();
  const branch = branchOf(ask, readCall, readResult, grepCall, grepResult);
  const whole = [...turn, grepCall, grepResult];
  expect(await withSessionAnswers([...turn], requestOf(read, branch, session))).toBeUndefined();
  expect(await withSessionAnswers([...whole], requestOf(read, branch, session))).toBeUndefined();
  expect(await withSessionAnswers([...whole], requestOf(read, branch, session))).toEqual([
    skill,
    ask,
    list,
    readCall,
    readResult,
    grepCall,
    grepResult,
  ]);
});

test("a read with text while the session compacts goes after the last message and is not recorded", async () => {
  const session = {};
  const read = readingEach(LIST, LATER);
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], requestOf(read, noBranch, session, true))).toEqual([
    ...turn,
    later,
  ]);
  expect(recordedFor(session)).toStrictEqual([
    { after: "user@1", blocks: [LIST, REPLACES], words: carry(LIST)?.words, taken_rule: true },
  ]);
  const tools = [...turn, grepCall, grepResult];
  expect(await withSessionAnswers([...tools], requestOf(read, noBranch, session))).toEqual([
    skill,
    ask,
    list,
    readCall,
    readResult,
    grepCall,
    grepResult,
    later,
  ]);
});

test("the failure line where a list is placed goes after the last message, and so does the list after it", async () => {
  const session = {};
  const read = readingEach(LIST, FAILURE, LIST);
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  const turn = [skill, ask, readCall, readResult];
  const failed = [skill, ask, list, readCall, readResult, failureLine];
  expect(await withSessionAnswers([...turn], requestOf(read, noBranch, session))).toEqual(failed);
  const tools = [...turn, grepCall, grepResult];
  expect(await withSessionAnswers([...tools], requestOf(read, noBranch, session))).toEqual([
    ...failed,
    grepCall,
    grepResult,
    list,
  ]);
});

test("a failure line after a placed failure line keeps that one's place and bytes", async () => {
  const session = {};
  const read = readingEach(
    FAILURE,
    sessionAnswersFailureLine("an earlier read is still waiting on Dispatch")
  );
  expect(await withSessionAnswers([skill, ask], requestOf(read, noBranch, session))).toEqual([
    skill,
    ask,
    failureLine,
  ]);
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], requestOf(read, noBranch, session))).toEqual([
    skill,
    ask,
    failureLine,
    readCall,
    readResult,
  ]);
});

test("a read with no text keeps a failure line sent where it went, and a failed read after it appends nothing", async () => {
  const session = {};
  const read = readingEach(FAILURE, undefined, undefined, FAILURE);
  expect(await withSessionAnswers([skill, ask], requestOf(read, noBranch, session))).toEqual([
    skill,
    ask,
    failureLine,
  ]);
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], requestOf(read, noBranch, session))).toEqual([
    skill,
    ask,
    failureLine,
    readCall,
    readResult,
  ]);
  const tools = [...turn, grepCall, grepResult];
  const kept = [skill, ask, failureLine, ...tools.slice(2)];
  expect(await withSessionAnswers([...tools], requestOf(read, noBranch, session))).toEqual(kept);
  expect(await withSessionAnswers([...tools], requestOf(read, noBranch, session))).toEqual(kept);
});

test("a failure line is appended once; a second failure and a recovery to an empty window append nothing; a list after them is appended", async () => {
  const session = {};
  const waiting = "an earlier read is still waiting on Dispatch";
  const read = readingEach(
    failedRead("Dispatch did not answer within 800 ms"),
    { text: sessionAnswersFailureLine(waiting), reason: waiting },
    { text: undefined, words: [], since: SINCE, answered: true },
    LIST
  );
  const failed = await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  expect(failed).toEqual([skill, ask, failureLine]);
  const turn = [skill, ask, readCall, readResult];
  const again = await withSessionAnswers([...turn], requestOf(read, noBranch, session));
  expect(again).toEqual([skill, ask, failureLine, readCall, readResult]);
  const tools = [...turn, grepCall, grepResult];
  const recovered = await withSessionAnswers([...tools], requestOf(read, noBranch, session));
  expect(recovered).toEqual([skill, ask, failureLine, ...tools.slice(2)]);
  const listed = await withSessionAnswers([...tools, reply], requestOf(read, noBranch, session));
  expect(listed).toEqual([skill, ask, failureLine, ...tools.slice(2), reply, list]);
});

test('a recovery to an empty window after a failure line appends the "no item" list when the newest list sent shows an item it withdrew', async () => {
  const session = {};
  const read = readingEach(LIST, failedRead("Dispatch did not answer within 800 ms"), {
    text: undefined,
    words: [],
    since: SINCE,
    answered: true,
  });
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  const turn = [skill, ask, readCall, readResult];
  const failed = [skill, ask, list, readCall, readResult, failureLine];
  expect(await withSessionAnswers([...turn], requestOf(read, noBranch, session))).toEqual(failed);
  const tools = [...turn, grepCall, grepResult];
  expect(await withSessionAnswers([...tools], requestOf(read, noBranch, session))).toEqual([
    ...failed,
    grepCall,
    grepResult,
    sent(NO_ITEM, REPLACES),
  ]);
});

test("a list whose place left the conversation, as a compaction leaves it, goes after the last message again", async () => {
  const session = {};
  const read = readingEach(LIST);
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  const compacted = [summary, skill, readCall, readResult];
  expect(await withSessionAnswers([...compacted], requestOf(read, noBranch, session))).toEqual([
    ...compacted,
    list,
  ]);
  expect(
    await withSessionAnswers(
      [...compacted, grepCall, grepResult],
      requestOf(read, noBranch, session)
    )
  ).toEqual([...compacted, list, grepCall, grepResult]);
  expect(recordedFor(session)).toMatchObject([
    { after: "user@1" },
    { after: "toolResult@3#call-1" },
  ]);
});

test("two lists sent after one message, as a retried request sends them, keep their order", async () => {
  const session = {};
  const read = readingEach(LIST, LATER);
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], requestOf(read, noBranch, session))).toEqual([
    ...turn,
    list,
  ]);
  expect(await withSessionAnswers([...turn], requestOf(read, noBranch, session))).toEqual([
    ...turn,
    list,
    later,
  ]);
  expect(
    await withSessionAnswers([...turn, grepCall, grepResult], requestOf(read, noBranch, session))
  ).toEqual([...turn, list, later, grepCall, grepResult]);
});

test("a second copy of the extension finds the list where the first put it, and reads nothing", async () => {
  const session = {};
  const first = reading(LIST);
  await withSessionAnswers([skill, ask], requestOf(first.read, noBranch, session));
  const carried = await withSessionAnswers(
    [skill, ask, readCall, readResult],
    requestOf(first.read, noBranch, session)
  );
  expect(carried?.at(-1)).toBe(readResult);
  const second = reading(LIST);
  expect(
    await withSessionAnswers(carried ?? [], requestOf(second.read, noBranch, session))
  ).toBeUndefined();
  expect(second.calls()).toBe(0);
});

test("a main-loop request between a compaction's cut and its whole conversion leaves the compaction its messages", async () => {
  const session = {};
  const read = readingEach(LIST);
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  const branch = branchOf(ask, readCall, readResult, grepCall, grepResult);
  const cut = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...cut], requestOf(read, branch, session, true))).toBe(
    undefined
  );
  const whole = [skill, ask, readCall, readResult, grepCall, grepResult];
  expect(await withSessionAnswers([...whole], requestOf(read, branch, session, true))).toEqual([
    ...whole,
    list,
  ]);
  const converted = await withSessionAnswers([...whole], requestOf(read, branch, session, true));
  expect(converted?.slice(0, cut.length)).toEqual(cut);
  expect(await withSessionAnswers([...whole], requestOf(read, branch, session))).toEqual([
    skill,
    ask,
    list,
    readCall,
    readResult,
    grepCall,
    grepResult,
  ]);
});

test("a retry after an aborted tool call, whose results the host wrote, carries the list", async () => {
  const { read } = reading(LIST);
  const aborted = {
    role: "assistant",
    content: [{ type: "toolCall", id: "call-9", name: "read", arguments: { path: "y.ts" } }],
    stopReason: "aborted",
    timestamp: 5,
  };
  const synthetic = {
    role: "toolResult",
    toolCallId: "call-9",
    toolName: "read",
    content: [{ type: "text", text: "Aborted." }],
    isError: true,
    timestamp: 6,
  };
  expect(
    await withSessionAnswers([skill, ask], requestOf(read, branchOf(ask, aborted, synthetic)))
  ).toEqual([skill, ask, list]);
});

test("each session on one sessionManager has its own failure episode", async () => {
  const manager = {};
  const down = "database is down";
  const told: [string, string, boolean][] = [];
  const failingFor = (id: string) => ({
    ...requestOf(readingEach(failedRead(down)), noBranch, manager, false, id),
    readFailed: (reason: string, shown: boolean) => {
      told.push([id, reason, shown]);
    },
  });
  const downLine = sent(sessionAnswersFailureLine(down));
  expect(await withSessionAnswers([skill, ask], failingFor("ses_a"))).toEqual([
    skill,
    ask,
    downLine,
  ]);
  expect(told).toStrictEqual([["ses_a", down, true]]);
  const other = { ...ask, content: [{ type: "text", text: "Another task." }], timestamp: 50 };
  expect(await withSessionAnswers([skill, other], failingFor("ses_b"))).toEqual([
    skill,
    other,
    downLine,
  ]);
  const both: [string, string, boolean][] = [
    ["ses_a", down, true],
    ["ses_b", down, true],
  ];
  expect(told).toStrictEqual(both);
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], failingFor("ses_a"))).toEqual([
    skill,
    ask,
    downLine,
    readCall,
    readResult,
  ]);
  expect(told).toStrictEqual(both);
});

test("tool results with one timestamp are told apart by their call ids", async () => {
  const session = {};
  const read = readingEach(LIST);
  const sameTime = { ...grepResult, timestamp: readResult.timestamp };
  const turn = [skill, ask, readCall, readResult];
  await withSessionAnswers([...turn], requestOf(read, noBranch, session));
  expect(
    await withSessionAnswers([...turn, grepCall, sameTime], requestOf(read, noBranch, session))
  ).toEqual([...turn, list, grepCall, sameTime]);
});

test("the failure line goes where the list would", async () => {
  const line = sessionAnswersFailureLine("Dispatch did not answer within 800 ms");
  const { read } = reading(line);
  expect(await withSessionAnswers([ask], requestOf(read, noBranch))).toEqual([
    ask,
    { role: "user", content: [{ type: "text", text: line }], timestamp: 0 },
  ]);
});

test("no text to carry adds no message", async () => {
  const { read, calls } = reading(undefined);
  expect(await withSessionAnswers([skill, ask], requestOf(read, noBranch))).toBeUndefined();
  expect(calls()).toBe(1);
});

test("the entry recorded names the request's last message and holds the blocks sent and the read's words", async () => {
  const session = {};
  const read = readingEach(LIST, failedRead("database is down"));
  const turn = [skill, ask, readCall, readResult];
  await withSessionAnswers([...turn], requestOf(read, noBranch, session));
  await withSessionAnswers([...turn, grepCall, grepResult], requestOf(read, noBranch, session));
  expect(recordedFor(session)).toStrictEqual([
    {
      after: "toolResult@3#call-1",
      blocks: [LIST, REPLACES],
      words: carry(LIST)?.words,
      taken_rule: true,
    },
    {
      after: "toolResult@6#call-2",
      blocks: [sessionAnswersFailureLine("database is down")],
      taken_rule: true,
    },
  ]);
});

test("a request whose write was guarded still carries the list, and the next request appends it again", async () => {
  const session = {};
  const read = readingEach(LIST);
  const guarded = { ...requestOf(read, noBranch, session), record: () => undefined };
  expect(await withSessionAnswers([skill, ask], guarded)).toEqual([skill, ask, list]);
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], requestOf(read, noBranch, session))).toEqual([
    ...turn,
    list,
  ]);
});

test("two overlapping requests on one shared read: the next request carries the stopped request's list where it went", async () => {
  const session = {};
  await withSessionAnswers([skill, ask], requestOf(readingEach(LIST), noBranch, session));
  const stopped = [skill, ask, readCall, readResult];
  const next = [...stopped, grepCall];
  const shared = Promise.withResolvers<CarriedAnswers | undefined>();
  const read = () => shared.promise;
  const deciding = [
    withSessionAnswers([...stopped], requestOf(read, noBranch, session)),
    withSessionAnswers([...next], requestOf(read, noBranch, session)),
  ];
  shared.resolve(carry(LATER));
  const [, carried] = await Promise.all(deciding);
  const after = await withSessionAnswers(
    [...next, grepResult],
    requestOf(readingEach(LATER), noBranch, session)
  );
  keepsSent(carried, after);
  expect(recordedFor(session)).toStrictEqual([
    { after: "user@1", blocks: [LIST, REPLACES], words: carry(LIST)?.words, taken_rule: true },
    {
      after: "toolResult@3#call-1",
      blocks: [LATER, REPLACES],
      words: carry(LATER)?.words,
      taken_rule: true,
    },
  ]);
});

test("two overlapping requests whose reads settle out of order: the earlier request decides first", async () => {
  const session = {};
  await withSessionAnswers([skill, ask], requestOf(readingEach(LIST), noBranch, session));
  const stopped = [skill, ask, readCall, readResult];
  const next = [...stopped, grepCall];
  const stoppedRead = Promise.withResolvers<CarriedAnswers | undefined>();
  const nextRead = Promise.withResolvers<CarriedAnswers | undefined>();
  const first = withSessionAnswers(
    [...stopped],
    requestOf(() => stoppedRead.promise, noBranch, session)
  );
  const second = withSessionAnswers(
    [...next],
    requestOf(() => nextRead.promise, noBranch, session)
  );
  nextRead.resolve(carry(LATER));
  const drained = Promise.withResolvers<void>();
  setImmediate(drained.resolve);
  await drained.promise;
  stoppedRead.resolve(carry(LATER));
  const [, carried] = await Promise.all([first, second]);
  const after = await withSessionAnswers(
    [...next, grepResult],
    requestOf(readingEach(LATER), noBranch, session)
  );
  keepsSent(carried, after);
  expect(recordedFor(session)).toStrictEqual([
    { after: "user@1", blocks: [LIST, REPLACES], words: carry(LIST)?.words, taken_rule: true },
    {
      after: "toolResult@3#call-1",
      blocks: [LATER, REPLACES],
      words: carry(LATER)?.words,
      taken_rule: true,
    },
  ]);
  expect(carried).toEqual([skill, ask, list, readCall, readResult, later, grepCall]);
});

test("a request whose host moved to another session while its read waited decides from the branch as it began", async () => {
  const session = {};
  await withSessionAnswers([skill, ask], requestOf(readingEach(LIST), noBranch, session));
  const request = requestOf(readingEach(LIST), noBranch, session);
  let reads = 0;
  const moved = { ...request, branch: () => (reads++ === 0 ? request.branch() : undefined) };
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], moved)).toEqual([
    skill,
    ask,
    list,
    readCall,
    readResult,
  ]);
  expect(reads).toBe(2);
});

test("an entry an earlier release recorded with another sentence is rebuilt with exactly its blocks", async () => {
  const earlier = "Read only this list as current.";
  const entry = { after: "user@1", blocks: [LIST, earlier], words: carry(LIST)?.words };
  const branch = branchOf(ask, answersSentEntry(entry, "s0"), readCall, readResult);
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], requestOf(readingEach(LIST), branch))).toEqual([
    skill,
    ask,
    sent(LIST, earlier),
    readCall,
    readResult,
  ]);
});

test("an entry whose data does not read as an answers message sent is passed over", async () => {
  const after = "toolResult@3#call-1";
  const words = carry(LATER)?.words;
  const branch = branchOf(
    ask,
    answersSentEntry({ after: "user@1", blocks: [LIST, REPLACES] }, "s0"),
    readCall,
    readResult,
    answersSentEntry(null, "s1"),
    answersSentEntry({ blocks: [LATER, REPLACES], words }, "s2"),
    answersSentEntry({ after, blocks: [], words }, "s3"),
    answersSentEntry({ after, blocks: ["Ship it.", REPLACES], words }, "s4"),
    answersSentEntry({ after, blocks: [LATER, REPLACES], words: [1] }, "s5")
  );
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], requestOf(readingEach(LIST), branch))).toEqual([
    skill,
    ask,
    list,
    readCall,
    readResult,
  ]);
});

const OLDER_NOW = Date.parse("2026-10-27T12:00:00.000Z");
const OLDER_READ_AT = "2026-10-27T11:00:00.000Z";
const olderAnswer: SessionAnswer = {
  ...ITEM,
  id: "older-answer",
  at: "2026-10-27T10:00:00.000Z",
  text: "Ship it.",
};
const olderMessage: SessionAnswer = {
  ...ITEM,
  id: "older-message",
  at: "2026-10-27T11:00:00.000Z",
  text: "Also check the docs.",
};

interface OlderCache {
  readonly items: readonly SessionAnswer[];
  readonly readAt: string;
  readonly total?: number;
}

function olderOptions(cache: OlderCache, reason: string | undefined) {
  return {
    now: OLDER_NOW,
    total: cache.total ?? cache.items.length,
    ...(reason === undefined ? {} : { cached: { readAt: cache.readAt, reason } }),
  };
}

function olderText(cache: OlderCache, reason?: string): string {
  const { text } = renderSessionAnswers(cache.items, olderOptions(cache, reason));
  if (text === undefined) throw new Error("the older copy's cache renders no list");
  return text;
}

function olderCopyRequest(
  read: () => Promise<CarriedAnswers | undefined>,
  branch: () => readonly unknown[],
  session: object,
  caches: readonly OlderCache[]
): SessionAnswersRequest {
  return {
    ...requestOf(read, branch, session),
    legacySnapshot: async (text, reason) => {
      for (const cache of caches) {
        const options = olderOptions(cache, reason);
        const rendered = renderSessionAnswers(cache.items, options);
        if (rendered.text === text) return { items: cache.items, options, shown: rendered.shown };
      }
      return undefined;
    },
  };
}

const answerCache: OlderCache = { items: [olderAnswer], readAt: OLDER_READ_AT };
const OLDER = olderText(answerCache);
const OLDER_CACHED = olderText(answerCache, "Dispatch did not answer within 800 ms");
const OLDER_WAITING = olderText(answerCache, "an earlier read is still waiting on Dispatch");
const olderPlaced = sent(OLDER);
const olderAppended = listOf(OLDER);

test("a request an older copy already gave the list gets no second one and no read; its list is recorded as this copy's", async () => {
  const { read, calls } = reading(LIST);
  const session = {};
  expect(
    await withSessionAnswers(
      [skill, ask, olderPlaced],
      olderCopyRequest(read, noBranch, session, [answerCache])
    )
  ).toEqual([skill, ask, olderAppended]);
  expect(
    await withSessionAnswers(
      [skill, ask, readCall, readResult, olderPlaced],
      olderCopyRequest(read, noBranch, session, [answerCache])
    )
  ).toEqual([skill, ask, olderAppended, readCall, readResult]);
  expect(recordedFor(session)).toStrictEqual([
    {
      after: "user@1",
      blocks: [OLDER, REPLACES],
      words: sessionAnswersWords(answerCache.items),
      snapshot: {
        items: answerCache.items,
        options: olderOptions(answerCache, undefined),
        shown: [{ kind: "message", id: "older-answer" }],
      },
      taken_rule: true,
    },
  ]);
  const failure = sent(sessionAnswersFailureLine("database is down"));
  expect(await withSessionAnswers([ask, failure], requestOf(read, noBranch))).toEqual([
    ask,
    failure,
  ]);
  expect(calls()).toBe(0);
});

test("an older handler's recovered structured list appends only its new item", async () => {
  const session = {};
  const updated = { items: [olderMessage, olderAnswer], readAt: OLDER_READ_AT };
  const request = olderCopyRequest(readingEach(undefined), noBranch, session, [
    answerCache,
    updated,
  ]);
  await withSessionAnswers([skill, ask, olderPlaced], request);
  const next = await withSessionAnswers(
    [skill, ask, readCall, readResult, sent(olderText(updated))],
    request
  );
  expect(JSON.stringify(next?.at(-1))).toContain("Also check the docs.");
  expect(JSON.stringify(next?.at(-1))).not.toContain("Ship it.");
});

const bothCache: OlderCache = { items: [olderMessage, olderAnswer], readAt: OLDER_READ_AT };
const cappedCache: OlderCache = { items: [olderMessage], readAt: OLDER_READ_AT, total: 2 };
const OLDER_CAPPED = olderText(cappedCache, "Dispatch did not answer within 800 ms");

test("an older copy's list the cap shortened is appended after the last message, and the list sent stays", async () => {
  const session = {};
  const fresh = olderText(bothCache);
  const { read, calls } = reading(LIST);
  const caches = [bothCache, cappedCache];
  await withSessionAnswers(
    [skill, ask, sent(fresh)],
    olderCopyRequest(read, noBranch, session, caches)
  );
  const turn = [skill, ask, readCall, readResult];
  expect(
    await withSessionAnswers(
      [...turn, sent(OLDER_CAPPED)],
      olderCopyRequest(read, noBranch, session, caches)
    )
  ).toEqual([
    skill,
    ask,
    listOf(fresh),
    readCall,
    readResult,
    sent(
      `${SESSION_ANSWERS_MARKER}\nAs read at ${OLDER_READ_AT}; this read failed: Dispatch did not answer within 800 ms.\n\n1 older item left out to stay under 8,000 characters: run \`dispatch answers\` to read every one in full.`,
      `${UPDATE}\nThis read failed; the cached-read line above replaces earlier read-failure lines.`
    ),
  ]);
  expect(calls()).toBe(0);
});

test("an older copy's list that differs only in the line naming its read keeps its place and bytes", async () => {
  const session = {};
  const { read, calls } = reading(LIST);
  const later = "2026-10-27T11:05:00.000Z";
  const caches = [cappedCache, { ...cappedCache, readAt: later }];
  await withSessionAnswers(
    [skill, ask, sent(OLDER_CAPPED)],
    olderCopyRequest(read, noBranch, session, caches)
  );
  const turn = [skill, ask, readCall, readResult];
  const sameItems = sent(OLDER_CAPPED.replace(`${OLDER_READ_AT};`, `${later};`));
  expect(
    await withSessionAnswers(
      [...turn, sameItems],
      olderCopyRequest(read, noBranch, session, caches)
    )
  ).toEqual([skill, ask, listOf(OLDER_CAPPED), readCall, readResult]);
  expect(calls()).toBe(0);
});

test('a read with no text that gives words appends the "no item" list after a list an older copy placed', async () => {
  const session = {};
  const read = readingEach({ text: undefined, words: [], since: SINCE });
  expect(
    await withSessionAnswers(
      [skill, ask, olderPlaced],
      olderCopyRequest(read, noBranch, session, [answerCache])
    )
  ).toEqual([skill, ask, olderAppended]);
  const turn = [skill, ask, readCall, readResult];
  const noItem = sent(NO_ITEM, REPLACES);
  const emptied = [skill, ask, olderAppended, readCall, readResult, noItem];
  expect(await withSessionAnswers([...turn], requestOf(read, noBranch, session))).toEqual(emptied);
  const tools = [...turn, grepCall, grepResult];
  expect(await withSessionAnswers([...tools], requestOf(read, noBranch, session))).toEqual([
    ...emptied,
    grepCall,
    grepResult,
  ]);
});

test("an older copy's list naming a failed read tells that failure once per episode, shown or kept", async () => {
  const session = {};
  const told: [string, boolean][] = [];
  const request = {
    ...olderCopyRequest(readingEach(LIST), noBranch, session, [answerCache]),
    readFailed: (reason: string, shown: boolean) => {
      told.push([reason, shown]);
    },
  };
  const waiting = listOf(OLDER_WAITING);
  expect(await withSessionAnswers([skill, ask, sent(OLDER_WAITING)], request)).toEqual([
    skill,
    ask,
    waiting,
  ]);
  expect(told).toStrictEqual([["an earlier read is still waiting on Dispatch.", true]]);
  const turn = [skill, ask, readCall, readResult];
  const kept = [skill, ask, waiting, readCall, readResult];
  expect(await withSessionAnswers([...turn, olderPlaced], request)).toEqual(kept);
  expect(await withSessionAnswers([...turn, sent(OLDER_CACHED)], request)).toEqual(kept);
  const toldTwice: [string, boolean][] = [
    ["an earlier read is still waiting on Dispatch.", true],
    ["Dispatch did not answer within 800 ms.", false],
  ];
  expect(told).toStrictEqual(toldTwice);
  const tools = [...turn, grepCall, grepResult];
  const failed = [...kept, grepCall, grepResult, failureLine];
  expect(await withSessionAnswers([...tools, failureLine], request)).toEqual(failed);
  const tail = [...tools, reply];
  const cached = [
    ...failed,
    reply,
    sent(
      `${SESSION_ANSWERS_MARKER}\nAs read at ${OLDER_READ_AT}; this read failed: Dispatch did not answer within 800 ms.\n\nNo new or changed items were shown.`,
      `${UPDATE}\nThis read failed; the cached-read line above replaces earlier read-failure lines.`
    ),
  ];
  expect(await withSessionAnswers([...tail, sent(OLDER_CACHED)], request)).toEqual(cached);
  expect(await withSessionAnswers([...tail, sent(OLDER_WAITING)], request)).toEqual(cached);
  expect(told).toStrictEqual(toldTwice);
});

test("an older copy's list with no read line lets the next failure it names be told again", async () => {
  const session = {};
  const told: [string, boolean][] = [];
  const request = {
    ...olderCopyRequest(readingEach(LIST), noBranch, session, [answerCache]),
    readFailed: (reason: string, shown: boolean) => {
      told.push([reason, shown]);
    },
  };
  expect(await withSessionAnswers([skill, ask, olderPlaced], request)).toEqual([
    skill,
    ask,
    olderAppended,
  ]);
  const turn = [skill, ask, readCall, readResult];
  const tools = [...turn, grepCall, grepResult];
  for (const older of [OLDER_CACHED, OLDER, OLDER_WAITING]) {
    await withSessionAnswers([...turn, sent(older)], request);
  }
  expect(await withSessionAnswers([...tools, olderPlaced], request)).toEqual([
    skill,
    ask,
    olderAppended,
    ...tools.slice(2),
  ]);
  expect(told).toEqual([
    ["Dispatch did not answer within 800 ms.", false],
    ["an earlier read is still waiting on Dispatch.", false],
  ]);
});

const CACHED = `${SESSION_ANSWERS_MARKER}\nAs read at 2026-10-27T11:00:00.000Z; this read failed: Dispatch did not answer within 800 ms.\n\n2026-10-27T10:00:00.000Z · alice answered your ask\nShip it.`;
const WAITING = CACHED.replace(
  "Dispatch did not answer within 800 ms.",
  "an earlier read is still waiting on Dispatch."
);

test("a cached list appended for a failed read tells that failure once, shown; later failures of the episode tell nothing", async () => {
  const session = {};
  const told: [string, boolean][] = [];
  const words = carry(LIST)?.words;
  const timedOut = {
    text: CACHED,
    words,
    since: SINCE,
    reason: "Dispatch did not answer within 800 ms",
  };
  const waiting = {
    text: WAITING,
    words,
    since: SINCE,
    reason: "an earlier read is still waiting on Dispatch",
  };
  const request = {
    ...requestOf(readingEach(timedOut, timedOut, waiting), noBranch, session),
    readFailed: (reason: string, shown: boolean) => {
      told.push([reason, shown]);
    },
  };
  const cached = listOf(CACHED);
  expect(await withSessionAnswers([skill, ask], request)).toEqual([skill, ask, cached]);
  expect(told).toEqual([["Dispatch did not answer within 800 ms", true]]);
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], request)).toEqual([
    skill,
    ask,
    cached,
    readCall,
    readResult,
  ]);
  const tools = [...turn, grepCall, grepResult];
  for (let call = 0; call < 2; call += 1) {
    expect(await withSessionAnswers([...tools], request)).toEqual([
      skill,
      ask,
      cached,
      ...tools.slice(2),
    ]);
  }
  expect(told).toEqual([["Dispatch did not answer within 800 ms", true]]);
});

test("readFailed is told once per failure episode, shown or not, and again after a read that answered", async () => {
  const session = {};
  const told: [string, boolean][] = [];
  const words = carry(LIST)?.words;
  const answered = { text: LIST, words, since: SINCE, answered: true };
  const timedOut = "Dispatch did not answer within 800 ms";
  const down = failedRead("database is down");
  const downLine = sent(sessionAnswersFailureLine("database is down"));
  const reads = readingEach(
    answered,
    { text: CACHED, words, since: SINCE, reason: timedOut },
    down,
    answered,
    down
  );
  const request = {
    ...requestOf(reads, noBranch, session),
    readFailed: (reason: string, shown: boolean) => {
      told.push([reason, shown]);
    },
  };
  await withSessionAnswers([skill, ask], request);
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], request)).toEqual([
    skill,
    ask,
    list,
    readCall,
    readResult,
  ]);
  expect(told).toStrictEqual([[timedOut, false]]);
  const tools = [...turn, grepCall, grepResult];
  expect((await withSessionAnswers([...tools], request))?.at(-1)).toEqual(downLine);
  expect(told).toStrictEqual([[timedOut, false]]);
  expect((await withSessionAnswers([...tools, reply], request))?.at(-1)).toEqual(list);
  expect((await withSessionAnswers([...tools, reply, docs], request))?.at(-1)).toEqual(downLine);
  expect(told).toStrictEqual([
    [timedOut, false],
    ["database is down", true],
  ]);
});

test("a person's paragraph that reads like the cap's own line still counts as a new item", async () => {
  const session = {};
  const alice: SessionAnswer = {
    ...ITEM,
    relation: "answered_your_ask",
    id: "a1",
    at: "2026-10-27T10:00:00.000Z",
    author: { kind: "user", id: "u-alice" },
    text: "Ship it.",
  };
  const bob: SessionAnswer = {
    ...ITEM,
    id: "b1",
    at: "2026-10-27T11:00:00.000Z",
    author: { kind: "user", id: "u-bob" },
    text: "1 older item left out of the plan: hold the deployment.",
  };
  const quotingCache: OlderCache = { items: [alice], readAt: OLDER_READ_AT };
  const withNewCache: OlderCache = { items: [bob, alice], readAt: OLDER_READ_AT };
  const quoting = olderText(quotingCache);
  const withNew = olderText(withNewCache);
  expect(withNew).toContain("\n1 older item left out of the plan: hold the deployment.\n");
  const caches = [quotingCache, withNewCache];
  const { read } = reading(LIST);
  await withSessionAnswers(
    [skill, ask, sent(quoting)],
    olderCopyRequest(read, noBranch, session, caches)
  );
  const turn = [skill, ask, readCall, readResult];
  expect(
    await withSessionAnswers(
      [...turn, sent(withNew)],
      olderCopyRequest(read, noBranch, session, caches)
    )
  ).toEqual([
    skill,
    ask,
    listOf(quoting),
    readCall,
    readResult,
    deltaOf(
      `${SESSION_ANSWERS_MARKER}\n\n2026-10-27T11:00:00.000Z · user u-bob · sent you a message\nDirect message b1, on no issue\n1 older item left out of the plan: hold the deployment.`
    ),
  ]);
});

test("a person's own last message quoting the list's marker is never moved", async () => {
  const { read, calls } = reading(LIST);
  const quoted = { ...olderList, timestamp: 7 };
  expect(await withSessionAnswers([skill, ask, quoted], requestOf(read, noBranch))).toBeUndefined();
  expect(calls()).toBe(0);
});

test("a request another copy of the extension read no text for is not read again", async () => {
  const { read, calls } = reading(undefined);
  const messages = [skill, ask];
  expect(await withSessionAnswers(messages, requestOf(read, noBranch))).toBeUndefined();
  expect(await withSessionAnswers(messages, requestOf(read, noBranch))).toBeUndefined();
  expect(calls()).toBe(1);
  expect(await withSessionAnswers([skill, ask], requestOf(read, noBranch))).toBeUndefined();
  expect(calls()).toBe(2);
});

afterEach(() => {
  jest.useRealTimers();
});

const stateRoot = temporaryDirectories("session-answers-context");

async function beforeTheRowsDeadline<T>(what: string, promise: Promise<T>): Promise<T> {
  const deadline = realTimeDeadline(what);
  return await Promise.race([
    promise,
    deadline.reached.then((): never => {
      throw new Error(`${what} had not happened by the row's deadline, ${deadline.source}`);
    }),
  ]);
}

test("two copies of the extension and an empty list: one HTTP read, answered inside its deadline", async () => {
  const root = stateRoot();
  let fetches = 0;
  const asked = Promise.withResolvers<void>();
  const answer = Promise.withResolvers<void>();
  const fetchImpl = (async (input: string | URL | Request) => {
    fetches += 1;
    asked.resolve();
    await answer.promise;
    const session = new URL(input.toString()).pathname.split("/")[4] ?? "";
    return Response.json({
      session_id: session,
      since: new Date(Date.now() - 72 * 3_600_000).toISOString(),
      total: 0,
      items: [],
    });
  }) as typeof fetch;
  const sources: string[] = [];
  const read = async () => {
    const answered = await readSessionAnswers({
      session: "ses_two_copies_empty",
      dispatch: {
        enabled: true,
        url: "http://dispatch.test",
        credential: bearerCredential("token"),
      },
      env: { DISPATCH_STATE_DIR: root },
      fetchImpl,
    });
    sources.push(answered.source);
    return carry(answered.text);
  };
  const messages = [skill, ask];

  jest.useFakeTimers();
  try {
    const copyA = withSessionAnswers(messages, requestOf(read, noBranch));
    await beforeTheRowsDeadline(
      "copy A's handler asking Dispatch",
      Promise.race([
        asked.promise,
        copyA.then((): never => {
          throw new Error("copy A's handler returned without asking Dispatch");
        }),
      ])
    );
    jest.advanceTimersByTime(600);
    answer.resolve();
    expect(await beforeTheRowsDeadline("copy A's handler returning", copyA)).toBeUndefined();
    expect(sources).toEqual(["fresh"]);
    expect(
      await beforeTheRowsDeadline(
        "copy B's handler returning",
        withSessionAnswers(messages, requestOf(read, noBranch))
      )
    ).toBeUndefined();
  } finally {
    jest.useRealTimers();
  }

  expect(sources).toEqual(["fresh"]);
  expect(fetches).toBe(1);
});

test("a list quoted earlier in the conversation does not switch the list off", async () => {
  const { read } = reading(LIST);
  const messages = [list, ask, readCall, readResult];
  expect(await withSessionAnswers(messages, requestOf(read, noBranch))).toEqual([
    ...messages,
    list,
  ]);
});

test("a side turn keeps its prompt last and is not read for", async () => {
  const { read, calls } = reading(LIST);
  const conversation = [skill, ask, reply];
  const branch = branchOf(ask, reply);
  expect(
    await withSessionAnswers([...conversation, sideTurnNotice, sidePrompt], requestOf(read, branch))
  ).toBeUndefined();
  const earlier = { ...sidePrompt, timestamp: 8 };
  const earlierAnswer = { ...reply, content: [{ type: "text", text: "Not much." }], timestamp: 9 };
  expect(
    await withSessionAnswers(
      [...conversation, sideTurnNotice, earlier, earlierAnswer, sidePrompt],
      requestOf(read, branch)
    )
  ).toBeUndefined();
  expect(calls()).toBe(0);
});

test("a host reminder before a host prompt in the main loop is no side turn", async () => {
  const { read } = reading(LIST);
  const reminder = {
    role: "developer",
    content: [{ type: "text", text: "<system-reminder>\nFinish the todos.\n</system-reminder>" }],
    attribution: "agent",
    timestamp: 5,
  };
  const messages = [skill, ask, reply, reminder, { ...sidePrompt, timestamp: 6 }];
  expect(await withSessionAnswers(messages, requestOf(read, branchOf(ask, reply)))).toEqual([
    ...messages,
    list,
  ]);
});

test("the handoff prompt stays last and is not read for", async () => {
  const { read, calls } = reading(LIST);
  expect(
    await withSessionAnswers(
      [skill, ask, reply, handoffPrompt],
      requestOf(read, branchOf(ask, reply))
    )
  ).toBeUndefined();
  expect(calls()).toBe(0);
  const typed = { ...handoffPrompt, attribution: "user" };
  expect(
    await withSessionAnswers([skill, ask, reply, typed], requestOf(read, branchOf(ask, reply)))
  ).toEqual([skill, ask, reply, typed, list]);
});

test("a side turn and the handoff carry every answers message sent where it went, and read and record nothing", async () => {
  const session = {};
  const read = readingEach(LIST, LATER);
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  const turn = [skill, ask, readCall, readResult];
  const main = [skill, ask, list, readCall, readResult, later];
  expect(await withSessionAnswers([...turn], requestOf(read, noBranch, session))).toEqual(main);
  const records = recordedFor(session).length;

  const side = reading(LIST);
  expect(
    await withSessionAnswers(
      [...turn, sideTurnNotice, sidePrompt],
      requestOf(side.read, noBranch, session)
    )
  ).toEqual([...main, sideTurnNotice, sidePrompt]);
  const earlier = { ...sidePrompt, timestamp: 8 };
  const earlierAnswer = { ...reply, content: [{ type: "text", text: "Not much." }], timestamp: 9 };
  expect(
    await withSessionAnswers(
      [...turn, sideTurnNotice, earlier, earlierAnswer, sidePrompt],
      requestOf(side.read, noBranch, session)
    )
  ).toEqual([...main, sideTurnNotice, earlier, earlierAnswer, sidePrompt]);
  expect(
    await withSessionAnswers([...turn, handoffPrompt], requestOf(side.read, noBranch, session))
  ).toEqual([...main, handoffPrompt]);
  expect(side.calls()).toBe(0);
  expect(recordedFor(session)).toHaveLength(records);
});

test("a conversion that ends before the branch's last message is not read for; the whole conversation is", async () => {
  const { read, calls } = reading(LIST);
  const branch = branchOf(ask, readCall, readResult, reply);
  expect(
    await withSessionAnswers([skill, ask, readCall, readResult], requestOf(read, branch))
  ).toBeUndefined();
  expect(calls()).toBe(0);
  const whole = [skill, ask, readCall, readResult, reply];
  expect(await withSessionAnswers(whole, requestOf(read, branch))).toEqual([...whole, list]);
  expect(calls()).toBe(1);
});

test("a retry after a failed reply still carries the list", async () => {
  const { read } = reading(LIST);
  const failed = { ...reply, content: [], stopReason: "error", timestamp: 5 };
  const aborted = { ...reply, content: [], stopReason: "aborted", timestamp: 6 };
  expect(
    await withSessionAnswers([skill, ask], requestOf(read, branchOf(ask, failed, aborted)))
  ).toEqual([skill, ask, list]);
});

test("a conversion that ends at a delivered message with a reply after it is not read for", async () => {
  const { read, calls } = reading(LIST);
  const branch = branchOf(ask, reply, deliveryEntry, deliveryReply);
  expect(
    await withSessionAnswers([skill, ask, reply, delivery], requestOf(read, branch))
  ).toBeUndefined();
  expect(calls()).toBe(0);
  const whole = [skill, ask, reply, delivery, deliveryReply];
  expect(await withSessionAnswers(whole, requestOf(read, branch))).toEqual([...whole, list]);
});

test("a conversion that ends at a branch summary with a message after it is not read for", async () => {
  const { read, calls } = reading(LIST);
  const branch = branchOf(summaryEntry, ask, reply);
  expect(await withSessionAnswers([skill, branchSummary], requestOf(read, branch))).toBe(undefined);
  expect(calls()).toBe(0);
});

test("a delivered message after the request's last message is a later one", async () => {
  const { read, calls } = reading(LIST);
  expect(
    await withSessionAnswers(
      [skill, ask, reply],
      requestOf(read, branchOf(ask, reply, deliveryEntry))
    )
  ).toBeUndefined();
  expect(calls()).toBe(0);
});

test("a main-loop request that ends at a delivered message, the branch's last, carries the list", async () => {
  const { read } = reading(LIST);
  const messages = [skill, ask, reply, delivery];
  expect(
    await withSessionAnswers(messages, requestOf(read, branchOf(ask, reply, deliveryEntry)))
  ).toEqual([...messages, list]);
});

test("a compaction that keeps no tail: the repeat of the conversion before it is not read for", async () => {
  const { read, calls } = reading(LIST);
  const session = {};
  const branch = branchOf(ask, reply, deliveryEntry);
  const conversation = [skill, ask, reply, delivery];
  expect(
    await withSessionAnswers([...conversation], requestOf(read, branch, session, true))
  ).toEqual([...conversation, list]);
  expect(
    await withSessionAnswers([...conversation], requestOf(read, branch, session, true))
  ).toBeUndefined();
  expect(calls()).toBe(1);
});

test("a repeat carries the list when the session is not compacting, the branch grew, or the session is another", async () => {
  const { read, calls } = reading(LIST);
  const conversation = [skill, ask, reply, delivery];
  const branch = branchOf(ask, reply, deliveryEntry);
  const idle = {};
  await withSessionAnswers([...conversation], requestOf(read, branch, idle));
  expect(await withSessionAnswers([...conversation], requestOf(read, branch, idle))).toEqual([
    ...conversation,
    list,
  ]);
  const failed = { ...reply, content: [], stopReason: "error", timestamp: delivery.timestamp + 1 };
  const retried = {};
  await withSessionAnswers([...conversation], requestOf(read, branch, retried, true));
  expect(
    await withSessionAnswers(
      [...conversation],
      requestOf(read, branchOf(ask, reply, deliveryEntry, failed), retried, true)
    )
  ).toEqual([...conversation, list]);
  await withSessionAnswers([...conversation], requestOf(read, branch, {}, true));
  expect(await withSessionAnswers([...conversation], requestOf(read, branch, {}, true))).toEqual([
    ...conversation,
    list,
  ]);
  expect(calls()).toBe(6);
});

test("the main loop's request after a speculative compaction's cut and whole conversion keeps the list", async () => {
  const { read, calls } = reading(LIST);
  const session = {};
  const branch = branchOf(ask, readCall, readResult);
  const whole = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([skill, ask], requestOf(read, branch, session, true))).toBe(
    undefined
  );
  expect(await withSessionAnswers([...whole], requestOf(read, branch, session, true))).toEqual([
    ...whole,
    list,
  ]);
  expect(await withSessionAnswers([...whole], requestOf(read, branch, session, true))).toEqual([
    ...whole,
    list,
  ]);
  expect(calls()).toBe(2);
});

test("the shared Stop reader tolerates incomplete entries and a later tagged user turn clears a withdrawal", () => {
  const entries: unknown[] = [
    null,
    {},
    { type: "custom", customType: STOP_WITHDRAWN_ENTRY, data: null },
    { type: "custom", customType: STOP_WITHDRAWN_ENTRY, data: { messageIds: ["bad", 1] } },
    { type: "custom", customType: STOP_WITHDRAWN_ENTRY, data: { messageIds: ["first", "second"] } },
    { type: "message", message: { role: "assistant", tag: "first" } },
    { type: "message", message: { role: "user", tag: "first" } },
  ];
  expect([...withdrawnMessages(entries)]).toEqual(["second"]);
  entries.push({
    type: "custom",
    customType: STOP_WITHDRAWN_ENTRY,
    data: { messageIds: ["first"] },
  });
  expect([...withdrawnMessages(entries)]).toEqual(["second", "first"]);
});

function coldUserTurn(tag: string, reads: { count: number }): object {
  const message = { role: "user" };
  Object.defineProperty(message, "tag", {
    enumerable: true,
    get: () => {
      reads.count += 1;
      return tag;
    },
  });
  return { type: "message", message };
}

test("the Stop reader reads each user turn's tag once per process, and each decision still reads the branch it is given", async () => {
  const reads = { count: 0 };
  const stop = {
    type: "custom",
    customType: STOP_WITHDRAWN_ENTRY,
    data: { messageIds: ["first", "second"] },
  };
  const turns = [coldUserTurn("first", reads), coldUserTurn("other", reads)];
  expect([...withdrawnMessages([stop, ...turns])]).toEqual(["second"]);
  expect([...withdrawnMessages([stop, ...turns])]).toEqual(["second"]);
  expect(reads.count).toBe(2);
  expect([...withdrawnMessages([stop, turns[1]])]).toEqual(["first", "second"]);
  expect(reads.count).toBe(2);
  const later = coldUserTurn("second", reads);
  await readTakesAhead([stop, ...turns, later]);
  expect(reads.count).toBe(3);
  expect([...withdrawnMessages([stop, ...turns, later])]).toEqual([]);
  expect(reads.count).toBe(3);
});

const TAKE_NOW = Date.parse("2026-10-27T12:00:00.000Z");
const waitingSend: SessionAnswer = {
  ...ITEM,
  id: "message-waiting",
  at: "2026-10-27T11:30:00.000Z",
  text: "Also check the docs.",
  targeted: true,
};
const takenSend: SessionAnswer = {
  ...ITEM,
  id: "message-taken",
  at: "2026-10-27T11:00:00.000Z",
  text: "Keep the old name.",
  targeted: true,
};
const threadComment: SessionAnswer = {
  ...ITEM,
  kind: "comment",
  relation: "replied_in_a_comment_thread",
  id: "comment-1",
  at: "2026-10-27T10:30:00.000Z",
  text: "Ship it.",
};

function answeredWith(...items: SessionAnswer[]): CarriedAnswers {
  const options = { now: TAKE_NOW };
  const rendered = renderSessionAnswers(items, options);
  return {
    text: rendered.text,
    ...sessionAnswersWindow(items, TAKE_NOW),
    answered: true,
    omittedAtCut: false,
    snapshot: { items, options, shown: rendered.shown },
  };
}

function listText(...items: SessionAnswer[]): string {
  const { text } = renderSessionAnswers(items, { now: TAKE_NOW });
  if (text === undefined) throw new Error("the items render no list");
  return text;
}

test("a new item after a structured list appends only the unseen item", async () => {
  const session = {};
  const newer = {
    ...threadComment,
    id: "comment-new",
    at: "2026-10-27T11:30:00.000Z",
    text: "New answer only.",
  };
  const read = readingEach(answeredWith(threadComment), answeredWith(newer, threadComment));
  const first = await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  expect(JSON.stringify(first)).toContain("Ship it.");
  const next = await withSessionAnswers(
    [skill, ask, readCall, readResult],
    requestOf(read, noBranch, session)
  );
  expect(JSON.stringify(next?.at(-1))).toContain("New answer only.");
  expect(JSON.stringify(next?.at(-1))).not.toContain("Ship it.");
  expect(JSON.stringify(next?.at(-1))).not.toContain("This list replaces every earlier list");
});

test("a compaction that keeps a later update restores only items its cut removed", async () => {
  const session = {};
  const newer = { ...threadComment, id: "comment-new", text: "New answer only." };
  const read = readingEach(answeredWith(threadComment), answeredWith(newer, threadComment));
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  await withSessionAnswers([skill, ask, readCall, readResult], requestOf(read, noBranch, session));
  const compacted = await withSessionAnswers(
    [summary, readCall, readResult, grepCall, grepResult],
    requestOf(read, noBranch, session)
  );
  expect(JSON.stringify(compacted?.at(-1))).toContain("Ship it.");
  expect(JSON.stringify(compacted?.at(-1))).not.toContain("New answer only.");
});

test("a capped read does not repeat its omitted-tail notice after partial compaction", async () => {
  const session = {};
  const newer = { ...threadComment, id: "comment-new", text: "New answer only." };
  const withTail = (...items: SessionAnswer[]): CarriedAnswers => {
    const options = { now: TAKE_NOW, total: 3 };
    const rendered = renderSessionAnswers(items, options);
    return {
      ...answeredWith(...items),
      text: rendered.text,
      snapshot: { items, options, shown: rendered.shown },
    };
  };
  const read = readingEach(withTail(threadComment), withTail(newer, threadComment));
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  await withSessionAnswers([skill, ask, readCall, readResult], requestOf(read, noBranch, session));
  const compacted = [summary, readCall, readResult, grepCall, grepResult];
  const restored = await withSessionAnswers(compacted, requestOf(read, noBranch, session));
  expect(JSON.stringify(restored?.at(-1))).toContain("Ship it.");
  const next = await withSessionAnswers(
    [...compacted, done, docs],
    requestOf(read, noBranch, session)
  );
  expect(next?.at(-1)).toBe(docs);
});

test("successive updates retain earlier items, report a retraction once, and restore the full list after compaction", async () => {
  const session = {};
  const newer = { ...threadComment, id: "comment-new", text: "New answer only." };
  const edited = {
    ...threadComment,
    text: "Updated old answer.",
    edited_at: "2026-10-27T11:45:00.000Z",
  };
  const newest = { ...threadComment, id: "comment-latest", text: "Third answer." };
  const read = readingEach(
    answeredWith(threadComment),
    answeredWith(newer, threadComment),
    answeredWith(newer, edited),
    answeredWith(newer),
    answeredWith(newer),
    answeredWith(newest, newer),
    answeredWith(newest, newer)
  );
  const turns = [
    opened,
    deep,
    asked,
    followed,
    [...followed, { role: "user", content: [{ type: "text", text: "Again." }], timestamp: 20 }],
    [...followed, { role: "user", content: [{ type: "text", text: "Next." }], timestamp: 21 }],
    [
      summary,
      { role: "user", content: [{ type: "text", text: "After compaction." }], timestamp: 999 },
    ],
  ];
  const results: (unknown[] | undefined)[] = [];
  for (const messages of turns) {
    results.push(await withSessionAnswers(messages, requestOf(read, noBranch, session)));
  }
  const update = JSON.stringify(results[2]?.at(-1));
  expect(update).toContain("Updated old answer.");
  expect(update).not.toContain("New answer only.");
  const retraction = JSON.stringify(results[3]?.at(-1));
  expect(retraction).toContain("Items no longer in the latest read");
  expect(retraction).toContain("comment-1");
  expect(retraction).not.toContain("Updated old answer.");
  expect(JSON.stringify(results[4]?.at(-1))).toContain("Again.");
  const third = JSON.stringify(results[5]?.at(-1));
  expect(third).toContain("Third answer.");
  expect(third).not.toContain("New answer only.");
  expect(third).not.toContain("comment-1");
  const compacted = JSON.stringify(results[6]?.at(-1));
  expect(compacted).toContain("Third answer.");
  expect(compacted).toContain("New answer only.");
});

test("an opaque legacy list is replaced once and does not return after a restart", async () => {
  const legacy = answersSentEntry(
    {
      after: messageKey(ask),
      blocks: [`${SESSION_ANSWERS_MARKER}\n\nOpaque old words.`, REPLACES],
      taken_rule: true,
    },
    "legacy"
  );
  const newer = { ...threadComment, id: "comment-new", text: "New answer only." };
  const read = async () => answeredWith(newer, threadComment);
  const session = {};
  const branch = branchOf(ask, legacy, readCall, readResult);
  const messages = [skill, ask, readCall, readResult];
  const first = await withSessionAnswers([...messages], requestOf(read, branch, session));
  expect(JSON.stringify(first)).not.toContain("Opaque old words.");
  expect(JSON.stringify(first?.at(-1))).toContain("New answer only.");
  expect(JSON.stringify(first?.at(-1))).toContain("Ship it.");

  const saved = recordedFor(session).map((entry, index) =>
    answersSentEntry(entry, `saved-${index}`)
  );
  const resumed = await withSessionAnswers(
    [...messages, grepCall, grepResult],
    requestOf(read, branchOf(ask, legacy, readCall, readResult, ...saved, grepCall, grepResult))
  );
  expect(JSON.stringify(resumed)).not.toContain("Opaque old words.");
  expect(JSON.stringify(resumed)).toContain("New answer only.");
  expect(JSON.stringify(resumed?.at(-1))).not.toContain("New answer only.");
});

function takesOf(...ids: string[]): SessionTakes {
  return { taken: new Set(ids), byMessage: new Map() };
}

const typedTurn = {
  role: "user",
  content: [{ type: "text", text: waitingSend.text }],
  tag: waitingSend.id,
  timestamp: 7,
};
const answer = {
  role: "assistant",
  content: [{ type: "text", text: "Checked the docs." }],
  stopReason: "stop",
  timestamp: 8,
};

test("a targeted message below the full-list cap becomes a delta only after its take", async () => {
  const shown = {
    ...threadComment,
    at: "2026-10-27T11:45:00.000Z",
    text: "s".repeat(7_100),
  };
  const held = { ...waitingSend, text: "An untaken Send. ".padEnd(1_000, "h") };
  const capped = answeredWith(shown, held);
  expect(capped.snapshot?.shown).toEqual([{ kind: shown.kind, id: shown.id }]);

  const session = {};
  const read = readingEach(answeredWith(shown), capped);
  const request = requestOf(read, noBranch, session);
  await withSessionAnswers([skill, ask], request);
  const turn = [skill, ask, readCall, readResult];
  const untaken = await withSessionAnswers(turn, request);
  expect(untaken).toEqual([skill, ask, listOf(listText(shown)), readCall, readResult]);

  const taken = await withSessionAnswers([...turn, grepCall, grepResult], {
    ...request,
    takes: () => takesOf(held.id),
  });
  expect(taken?.at(-1)).toEqual(deltaOf(listText(held)));
  expect(newestMessage({ messages: taken ?? [] })).toBe(JSON.stringify(grepResult));
});

test.each([false, true])(
  "Stop filtering an empty delta preserves earlier answers (cut read: %s)",
  async (cut) => {
    const session = {};
    const complete = answeredWith(threadComment);
    const options = { now: TAKE_NOW, total: 2 };
    const rendered = renderSessionAnswers([takenSend], options);
    const update = cut
      ? {
          ...answeredWith(takenSend),
          text: rendered.text,
          snapshot: { items: [takenSend], options, shown: rendered.shown },
        }
      : answeredWith(takenSend, threadComment);
    const read = readingEach(complete, update, complete);
    const request = {
      ...requestOf(read, noBranch, session),
      takes: () => takesOf(takenSend.id),
    };
    await withSessionAnswers([skill, ask], request);
    const turn = [skill, ask, readCall, readResult];
    const shown = await withSessionAnswers(turn, request);
    expect(shown?.at(-1)).toEqual(deltaOf(cut ? defined(rendered.text) : listText(takenSend)));
    const stop = {
      type: "custom",
      customType: STOP_WITHDRAWN_ENTRY,
      data: { messageIds: [takenSend.id] },
    };
    const after = await withSessionAnswers([...turn, grepCall, grepResult], {
      ...requestOf(read, branchOf(stop), session),
      takes: request.takes,
    });
    expect(after?.[2]).toEqual(listOf(listText(threadComment)));
    expect(JSON.stringify(after)).not.toContain(takenSend.text);
    expect(JSON.stringify(after)).not.toContain("every item an earlier list showed was withdrawn");
    expect(after?.at(-1)).toBe(grepResult);
  }
);

test("Stop filtering a stored delta does not repeat its earlier invalidation", async () => {
  const session = {};
  const original = { ...threadComment, ref: "dispatch://CORE-7/comment/c-1" };
  const edit = { ...original, text: "Do not ship.".padEnd(9_000, "x") };
  const newer = {
    ...threadComment,
    id: "next-comment",
    at: "2026-10-27T11:45:00.000Z",
    text: "Review the release notes.",
  };
  const read = readingEach(
    answeredWith(original),
    answeredWith(takenSend, edit),
    answeredWith(newer, takenSend, edit)
  );
  const request = {
    ...requestOf(read, noBranch, session),
    takes: () => takesOf(takenSend.id),
  };
  await withSessionAnswers([skill, ask], request);
  const turn = [skill, ask, readCall, readResult];
  const shown = await withSessionAnswers(turn, request);
  expect(JSON.stringify(shown?.at(-1))).toContain(takenSend.text);
  expect(JSON.stringify(shown?.at(-1))).toContain(original.ref);
  const stop = {
    type: "custom",
    customType: STOP_WITHDRAWN_ENTRY,
    data: { messageIds: [takenSend.id] },
  };
  const after = await withSessionAnswers([...turn, grepCall, grepResult], {
    ...requestOf(read, branchOf(stop), session),
    takes: request.takes,
  });
  expect(JSON.stringify(after)).not.toContain(takenSend.text);
  expect(JSON.stringify(after?.slice(3, -1))).toContain(original.ref);
  expect(after?.at(-1)).toEqual(deltaOf(listText(newer, edit)));
});

test("a targeted message the session has not taken leaves the list; the request that carries its turn as new input leaves it out too; the request after the reply appends one that holds it", async () => {
  const session = {};
  const all = [waitingSend, takenSend, threadComment];
  const read = async () => answeredWith(...all);

  const first = await withSessionAnswers([skill, ask], {
    ...requestOf(read, branchOf(ask), session),
    takes: () => takesOf(takenSend.id),
  });
  const without = listText(takenSend, threadComment);
  expect(first).toEqual([skill, ask, listOf(without)]);
  expect(JSON.stringify(first)).not.toContain(waitingSend.text);
  expect(recordedFor(session)).toEqual([
    expect.objectContaining({
      blocks: [without, REPLACES],
      words: sessionAnswersWords([takenSend, threadComment]),
    }),
  ]);

  const took = () => takesOf(takenSend.id, waitingSend.id);
  expect(
    await withSessionAnswers([skill, ask, typedTurn], {
      ...requestOf(read, branchOf(ask, typedTurn), session),
      takes: took,
    })
  ).toEqual([skill, ask, listOf(without), typedTurn]);

  expect(
    await withSessionAnswers([skill, ask, typedTurn, answer], {
      ...requestOf(read, branchOf(ask, typedTurn, answer), session),
      takes: took,
    })
  ).toEqual([skill, ask, listOf(without), typedTurn, answer, deltaOf(listText(waitingSend))]);
});

test("a targeted message whose frame has not reached the plugin has no take and leaves the list at once; the item of a Dispatch that names no target goes on as at main, with no record read", async () => {
  expect(
    await withSessionAnswers(
      [skill, ask],
      requestOf(async () => answeredWith(waitingSend, threadComment), branchOf(ask))
    )
  ).toEqual([skill, ask, listOf(listText(threadComment))]);

  const untargeted: SessionAnswer = {
    ...ITEM,
    id: waitingSend.id,
    at: waitingSend.at,
    text: waitingSend.text,
  };
  let reads = 0;
  expect(
    await withSessionAnswers([skill, ask, typedTurn], {
      ...requestOf(async () => answeredWith(untargeted, threadComment), branchOf(ask, typedTurn)),
      takes: () => {
        reads += 1;
        return NO_TAKES;
      },
    })
  ).toEqual([skill, ask, typedTurn, listOf(listText(untargeted, threadComment))]);
  expect(reads).toBe(0);
});

// A person's post to the session's direct conversation is a comment Dispatch lists targeted, as
// it lists a direct message; a base Dispatch lists the same post as a targeted message.
const waitingPost: SessionAnswer = {
  ...ITEM,
  kind: "comment",
  id: "post-waiting",
  at: "2026-10-27T11:20:00.000Z",
  text: "Run the migration first.",
  targeted: true,
};

test("a direct post the session has not taken leaves the list as a targeted message does; the request after its take appends one that holds it", async () => {
  const session = {};
  const read = async () => answeredWith(waitingPost, takenSend, threadComment);

  const first = await withSessionAnswers([skill, ask], {
    ...requestOf(read, branchOf(ask), session),
    takes: () => takesOf(takenSend.id),
  });
  expect(first).toEqual([skill, ask, listOf(listText(takenSend, threadComment))]);

  expect(
    await withSessionAnswers([skill, ask, answer], {
      ...requestOf(read, branchOf(ask, answer), session),
      takes: () => takesOf(takenSend.id, waitingPost.id),
    })
  ).toEqual([
    skill,
    ask,
    listOf(listText(takenSend, threadComment)),
    answer,
    deltaOf(listText(waitingPost)),
  ]);
});

test("a direct post a Stop withdrew leaves the list, though the session's record holds its take", async () => {
  const branch = branchOf(ask, {
    type: "custom",
    customType: STOP_WITHDRAWN_ENTRY,
    data: { turnId: "post-stop", messageIds: [waitingPost.id], at: TAKE_NOW },
  });
  const result = await withSessionAnswers([skill, ask], {
    ...requestOf(async () => answeredWith(waitingPost, takenSend, threadComment), branch),
    takes: () => takesOf(takenSend.id, waitingPost.id),
  });

  expect(JSON.stringify(result)).not.toContain(waitingPost.text);
  expect(result).toEqual([skill, ask, listOf(listText(takenSend, threadComment))]);
});

// A base process lists an issue post that mentions the session, and a moved post's comment twin,
// with no targeted mark; the session file's record of the deliveries it received marks it.
const unmarkedMention: SessionAnswer = {
  ...ITEM,
  kind: "comment",
  relation: "mentioned_you",
  id: "comment-mention",
  at: "2026-10-27T11:15:00.000Z",
  text: "Look at the flaky test.",
  owner: { issue: { key: "CORE-7", title: "Flaky test" } },
  ref: "dispatch://CORE-7/comment/comment-mention",
  href: "/issues/CORE-7#comment-comment-mention",
};
const mentionCard = {
  role: "custom",
  customType: "envoy-message",
  content: "envoy:\n  comment: Look at the flaky test.",
  display: true,
  details: { event_id: "event-mention" },
  timestamp: 7,
};

function cardTaken(card: unknown, id: string, ...others: string[]): SessionTakes {
  return {
    taken: new Set([id, ...others]),
    byMessage: new Map([[messageKey(card), new Set([id])]]),
  };
}

test("an unmarked item whose delivery the caller received is held while untaken and dropped once taken", async () => {
  const session = {};
  const read = async () => answeredWith(unmarkedMention, takenSend, threadComment);
  const received = () => new Set([unmarkedMention.id]);
  const without = listText(takenSend, threadComment);

  expect(
    await withSessionAnswers([skill, ask], {
      ...requestOf(read, branchOf(ask), session),
      takes: () => takesOf(takenSend.id),
      received,
    })
  ).toEqual([skill, ask, listOf(without)]);

  const took = () => cardTaken(mentionCard, unmarkedMention.id, takenSend.id);
  expect(
    await withSessionAnswers([skill, ask, mentionCard], {
      ...requestOf(read, branchOf(ask, mentionCard), session),
      takes: took,
      received,
    })
  ).toEqual([skill, ask, listOf(without), mentionCard]);

  expect(
    await withSessionAnswers([skill, ask, mentionCard, answer], {
      ...requestOf(read, branchOf(ask, mentionCard, answer), session),
      takes: took,
      received,
    })
  ).toEqual([skill, ask, listOf(without), mentionCard, answer, deltaOf(listText(unmarkedMention))]);
});

test("an unmarked item not received shows", async () => {
  expect(
    await withSessionAnswers([skill, ask], {
      ...requestOf(async () => answeredWith(unmarkedMention, threadComment), branchOf(ask)),
      received: () => new Set(["comment-other"]),
    })
  ).toEqual([skill, ask, listOf(listText(unmarkedMention, threadComment))]);
});

// While a base process is live, a moved post reaches the session as the base's message frame,
// and the base lists the post twice: its message, targeted, and its comment twin, unmarked.
test("an unmarked comment item whose message frame was received is held, then dropped on its take and on Stop", async () => {
  const moved: SessionAnswer = {
    ...waitingSend,
    id: "message-moved",
    at: "2026-10-27T11:20:00.000Z",
    text: "Rebase onto main.",
  };
  const twin: SessionAnswer = {
    ...unmarkedMention,
    id: moved.id,
    at: "2026-10-27T11:10:00.000Z",
    text: moved.text,
    ref: `dispatch://CORE-7/comment/${moved.id}`,
    href: `/issues/CORE-7#comment-${moved.id}`,
  };
  const read = async () => answeredWith(moved, twin, takenSend, threadComment);
  const frameReceived = () => new Set([moved.id]);
  const without = listText(takenSend, threadComment);
  const session = {};

  expect(
    await withSessionAnswers([skill, ask], {
      ...requestOf(read, branchOf(ask), session),
      takes: () => takesOf(takenSend.id),
      received: frameReceived,
    })
  ).toEqual([skill, ask, listOf(without)]);

  const movedTurn = { ...typedTurn, content: [{ type: "text", text: moved.text }], tag: moved.id };
  const took = () => takesOf(takenSend.id, moved.id);
  expect(
    await withSessionAnswers([skill, ask, movedTurn], {
      ...requestOf(read, branchOf(ask, movedTurn), session),
      takes: took,
      received: frameReceived,
    })
  ).toEqual([skill, ask, listOf(without), movedTurn]);
  expect(
    await withSessionAnswers([skill, ask, movedTurn, answer], {
      ...requestOf(read, branchOf(ask, movedTurn, answer), session),
      takes: took,
      received: frameReceived,
    })
  ).toEqual([skill, ask, listOf(without), movedTurn, answer, deltaOf(listText(moved, twin))]);

  const stop = {
    type: "custom",
    customType: STOP_WITHDRAWN_ENTRY,
    data: { turnId: "moved-stop", messageIds: [moved.id], at: TAKE_NOW },
  };
  expect(
    await withSessionAnswers([skill, ask], {
      ...requestOf(read, branchOf(ask, stop)),
      takes: took,
      received: frameReceived,
    })
  ).toEqual([skill, ask, listOf(without)]);
});

test("a card of an issue mention records its take", async () => {
  // A list read with `targeted_comments` marks the mention the session's own attempt reached.
  const mention: SessionAnswer = { ...unmarkedMention, targeted: true };
  const entries: unknown[] = [];
  const frames = new UnwrittenFrames({
    sessionID: () => "ses_a",
    hostIsOn: (id) => id === "ses_a",
    settled: () => true,
    recordDelivered: async () => undefined,
    handCard: () => undefined,
    cardNotShown: () => undefined,
    handNotice: () => undefined,
    matchTurn: () => undefined,
    turnWithdrawn: () => undefined,
    handBackFailed: () => undefined,
    handNoticeFailed: () => undefined,
    recordNotice: () => undefined,
    noticeHanded: () => undefined,
    recordNoticeFailed: () => undefined,
    recordTake: (sessionID, postID, message) => {
      entries.push({
        type: "custom",
        customType: MESSAGE_TAKEN_ENTRY,
        id: `t${entries.length}`,
        data: messageTaken(sessionID, postID, message),
      });
    },
  });
  const frame = { event_id: mentionCard.details.event_id, source: "dispatch" };
  frames.sendCard("ses_a", mentionCard.content, "card", frame, undefined, undefined, mention.id);
  const session = {};
  const read = async () => answeredWith(mention, threadComment);
  const takes = () => sessionTakes(entries, "ses_a");

  expect(
    await withSessionAnswers([skill, ask], { ...requestOf(read, branchOf(ask), session), takes })
  ).toEqual([skill, ask, listOf(listText(threadComment))]);

  await frames.written(mentionCard);
  expect(
    await withSessionAnswers([skill, ask, mentionCard], {
      ...requestOf(read, branchOf(ask, mentionCard), session),
      takes,
    })
  ).toEqual([skill, ask, listOf(listText(threadComment)), mentionCard]);
  expect(
    await withSessionAnswers([skill, ask, mentionCard, answer], {
      ...requestOf(read, branchOf(ask, mentionCard, answer), session),
      takes,
    })
  ).toEqual([
    skill,
    ask,
    listOf(listText(threadComment)),
    mentionCard,
    answer,
    deltaOf(listText(mention)),
  ]);
});

test("rollout: a message whose typed turn or card the session file holds is taken; one with only a handled attempt is not", async () => {
  const handledSend: SessionAnswer = { ...waitingSend, id: "message-handled", text: "Ship today." };
  const typedSend: SessionAnswer = { ...takenSend, id: "message-typed" };
  const cardSend: SessionAnswer = {
    ...takenSend,
    id: "message-card",
    at: "2026-10-27T10:45:00.000Z",
    text: "See the issue.",
  };
  const entries = [
    {
      type: "custom",
      customType: HANDLED_ATTEMPT_ENTRY,
      id: "h1",
      data: { attempt: 1, message_id: handledSend.id },
    },
    {
      type: "message",
      id: "t1",
      message: {
        role: "user",
        content: [{ type: "text", text: typedSend.text }],
        tag: typedSend.id,
        timestamp: 2,
      },
    },
    {
      type: "custom_message",
      id: "k1",
      customType: "envoy-message",
      content: "envoy:\n  message: See the issue.",
      display: true,
      details: { dispatchMessageId: cardSend.id },
      timestamp: "2026-10-27T10:46:00.000Z",
    },
  ];
  const read = async () => answeredWith(handledSend, typedSend, cardSend, threadComment);
  expect(
    await withSessionAnswers([skill, ask, reply], {
      ...requestOf(read, branchOf(ask, reply)),
      takes: () => sessionTakes(entries, "ses_a"),
    })
  ).toEqual([skill, ask, reply, listOf(listText(typedSend, cardSend, threadComment))]);
});

test("a command whose final outcome Dispatch names is taken whatever the record holds; `not_known` needs the session's take; a command the request carries as new input leaves the list", async () => {
  const command = (
    id: string,
    outcome: NonNullable<SessionAnswer["command_outcome"]>,
    at: string
  ): SessionAnswer => ({ ...takenSend, id, at, text: `/model ${id}`, command_outcome: outcome });
  const ran = command("command-ran", "ran", "2026-10-27T11:40:00.000Z");
  const refused = command("command-refused", "refused", "2026-10-27T11:35:00.000Z");
  const notSent = command("command-not-sent", "not_sent", "2026-10-27T11:30:00.000Z");
  const unknown = command("command-unknown", "not_known", "2026-10-27T11:25:00.000Z");
  const read = async () => answeredWith(ran, refused, notSent, unknown);
  const messages = [skill, ask, reply];
  expect(await withSessionAnswers([...messages], requestOf(read, branchOf(ask, reply)))).toEqual([
    ...messages,
    listOf(listText(ran, refused, notSent)),
  ]);
  expect(
    await withSessionAnswers([...messages], {
      ...requestOf(read, branchOf(ask, reply)),
      takes: () => takesOf(unknown.id),
    })
  ).toEqual([...messages, listOf(listText(ran, refused, notSent, unknown))]);
  const prompt = {
    role: "user",
    content: [{ type: "text", text: "Review the diff." }],
    tag: ran.id,
    timestamp: 9,
  };
  expect(
    await withSessionAnswers([...messages, prompt], {
      ...requestOf(read, branchOf(ask, reply, prompt)),
      takes: () => takesOf(unknown.id),
    })
  ).toEqual([...messages, prompt, listOf(listText(refused, notSent, unknown))]);
});

test("a card and a `pi.sendUserMessage` turn the request carries as new input leave the list, read from the session file as a resumed process reads it; an untargeted message in the same words stays", async () => {
  const cardSend: SessionAnswer = { ...takenSend, id: "message-card", text: "Use staging." };
  const textSend: SessionAnswer = { ...waitingSend, id: "message-text", text: "Run the tests." };
  const onIssue: SessionAnswer = {
    ...ITEM,
    id: "message-on-issue",
    at: "2026-10-27T10:15:00.000Z",
    text: textSend.text,
    ref: "dispatch://CORE-1/message/message-on-issue",
  };
  const card = {
    role: "custom",
    customType: "envoy-message",
    content: "envoy:\n  message: Use staging.",
    display: true,
    details: { dispatchMessageId: cardSend.id },
    timestamp: 5,
  };
  const textTurn = { role: "user", content: [{ type: "text", text: textSend.text }], timestamp: 6 };
  const entries = [
    {
      type: "custom_message",
      id: "k1",
      customType: card.customType,
      content: card.content,
      display: true,
      details: card.details,
      timestamp: new Date(card.timestamp).toISOString(),
    },
    { type: "message", id: "u1", message: textTurn },
    {
      type: "custom",
      customType: MESSAGE_TAKEN_ENTRY,
      id: "t1",
      data: messageTaken("ses_a", textSend.id, textTurn),
    },
  ];
  const takes = () => sessionTakes(entries, "ses_a");
  const read = async () => answeredWith(textSend, cardSend, threadComment, onIssue);
  const carrying = [skill, ask, reply, card, textTurn];
  expect(
    await withSessionAnswers(carrying, {
      ...requestOf(read, branchOf(ask, reply, card, textTurn)),
      takes,
    })
  ).toEqual([...carrying, listOf(listText(threadComment, onIssue))]);
  const replied = [...carrying, answer];
  expect(
    await withSessionAnswers(replied, {
      ...requestOf(read, branchOf(ask, reply, card, textTurn, answer)),
      takes,
    })
  ).toEqual([...replied, listOf(listText(textSend, cardSend, threadComment, onIssue))]);
});

test("a task subagent removes a list an older handler placed after its request", () => {
  const task = {
    role: "user",
    content: [{ type: "text", text: "Summarize the diff." }],
    timestamp: 3,
  };
  expect(withoutSessionAnswers([skill, task, list], [])).toEqual([skill, task]);
});

test("an answers message an earlier build sent that printed a targeted message the session has not taken is rebuilt without it, by the read's target where its items name none; once the session took it, the message keeps its bytes", async () => {
  const untargeted: SessionAnswer = {
    ...ITEM,
    id: waitingSend.id,
    at: waitingSend.at,
    text: waitingSend.text,
  };
  const earlier = answeredWith(untargeted, threadComment);
  const shown = listText(untargeted, threadComment);
  const recorded = answersSentEntry(
    {
      after: messageKey(ask),
      blocks: [shown, REPLACES],
      words: earlier.words,
      snapshot: earlier.snapshot,
    },
    "a-earlier"
  );
  const read = async () => answeredWith(waitingSend, threadComment);
  const messages = [skill, ask, reply];
  const safe = listOf(listText(threadComment));
  expect(
    await withSessionAnswers([...messages], requestOf(read, branchOf(ask, recorded, reply)))
  ).toEqual([skill, ask, safe, reply]);

  const legacy = answersSentEntry(
    { after: messageKey(ask), blocks: [shown, REPLACES], words: earlier.words },
    "a-legacy"
  );
  expect(
    await withSessionAnswers([...messages], requestOf(read, branchOf(ask, legacy, reply)))
  ).toEqual([skill, ask, safe, reply]);

  expect(
    await withSessionAnswers([...messages], {
      ...requestOf(read, branchOf(ask, recorded, reply)),
      takes: () => takesOf(waitingSend.id),
    })
  ).toEqual([skill, ask, listOf(shown), reply]);
});

test("an older copy's list is read through this copy while the request carries a targeted message as new input", async () => {
  let reads = 0;
  const read = async () => {
    reads += 1;
    return answeredWith(waitingSend, takenSend);
  };
  expect(
    await withSessionAnswers([skill, ask, typedTurn, olderList], {
      ...requestOf(read, branchOf(ask, typedTurn)),
      takes: () => takesOf(takenSend.id, waitingSend.id),
    })
  ).toEqual([skill, ask, typedTurn, listOf(listText(takenSend))]);
  expect(reads).toBe(1);
});

test("new-input ids are excluded from every rebuilt list, not only the current list", async () => {
  const earlier = answeredWith(waitingSend, threadComment);
  const recorded = answersSentEntry(
    {
      after: messageKey(ask),
      blocks: [listText(waitingSend, threadComment), REPLACES],
      words: earlier.words,
      snapshot: earlier.snapshot,
    },
    "a-before-input"
  );
  const safe = listOf(listText(threadComment));
  expect(
    await withSessionAnswers([skill, ask, reply, typedTurn], {
      ...requestOf(
        async () => answeredWith(waitingSend, threadComment),
        branchOf(ask, recorded, reply, typedTurn)
      ),
      takes: () => takesOf(waitingSend.id),
    })
  ).toEqual([skill, ask, safe, reply, typedTurn]);
});

test("stored target metadata identifies an unsafe legacy list when the current read fails; only that list is omitted and the failure line remains", async () => {
  const earlier = answeredWith(waitingSend, threadComment);
  const metadata = answersSentEntry(
    {
      after: "user@999",
      blocks: [listText(waitingSend, threadComment), REPLACES],
      snapshot: earlier.snapshot,
    },
    "a-target-metadata"
  );
  const legacy = answersSentEntry(
    {
      after: messageKey(ask),
      blocks: [listText(waitingSend, threadComment), REPLACES],
      words: earlier.words,
    },
    "a-legacy"
  );
  const omitted: string[] = [];
  const reason = "Dispatch did not answer within 800 ms";
  expect(
    await withSessionAnswers([skill, ask, reply], {
      ...requestOf(async () => failedRead(reason), branchOf(ask, metadata, legacy, reply)),
      legacyOmitted: (cause) => omitted.push(cause),
    })
  ).toEqual([skill, ask, reply, sent(sessionAnswersFailureLine(reason))]);
  expect(omitted).toEqual(["untaken"]);
});

test("an older extension copy's complete list is recovered from its local raw cache without another read; cached items without targeted metadata keep the legacy bytes", async () => {
  const root = stateRoot("legacy");
  const env = { DISPATCH_STATE_DIR: root };
  const url = "https://dispatch.example";
  for (const targeted of [true, false]) {
    const session = `ses_legacy_${String(targeted)}`;
    const item: SessionAnswer = {
      ...ITEM,
      id: waitingSend.id,
      at: waitingSend.at,
      text: waitingSend.text,
      ...(targeted ? { targeted: true } : {}),
    };
    const items = [item, threadComment];
    const text = listText(...items);
    const directory = sessionDirectory(env, session);
    mkdirSync(directory, { recursive: true });
    writeFileSync(
      join(directory, "answers.json"),
      JSON.stringify({
        dispatch_url: url,
        read_at: new Date(TAKE_NOW).toISOString(),
        total: items.length,
        items,
      })
    );
    let reads = 0;
    const paths: string[] = [];
    const messages = await withSessionAnswers([skill, ask, sent(text)], {
      ...requestOf(async () => {
        reads += 1;
        return answeredWith(...items);
      }, branchOf(ask)),
      legacySnapshot: async (legacy, reason) =>
        recoverSessionAnswersSnapshot(legacy, { session, url, env, reason, now: () => TAKE_NOW }),
      legacyFallback: (source) => paths.push(source),
    });
    expect(messages).toEqual([skill, ask, listOf(targeted ? listText(threadComment) : text)]);
    expect(reads).toBe(0);
    expect(paths).toEqual(["cache"]);
  }
});

test("a mixed-version list with no matching cache uses the ordinary ordered read even before an untaken frame reaches the plugin, retaining unrelated items", async () => {
  let reads = 0;
  const paths: string[] = [];
  const messages = await withSessionAnswers(
    [skill, ask, sent(listText(waitingSend, threadComment))],
    {
      ...requestOf(async () => {
        reads += 1;
        return answeredWith(waitingSend, threadComment);
      }, branchOf(ask)),
      legacyFallback: (source) => paths.push(source),
    }
  );
  expect(messages).toEqual([skill, ask, listOf(listText(threadComment))]);
  expect(reads).toBe(1);
  expect(paths).toEqual(["read"]);
});

test("a written local command report does not prove a final POST: not_known stays excluded until the post-reply take exists", async () => {
  const command: SessionAnswer = {
    ...waitingSend,
    id: "command-report",
    text: "!check",
    command_outcome: "not_known",
  };
  const report = {
    role: "custom",
    customType: "envoy-message",
    content: "The command finished; its final reply POST is still held.",
    details: { localNotice: true, dispatchMessageId: command.id },
    timestamp: 5,
  };
  const afterReport = { ...reply, timestamp: 6 };
  const entries: unknown[] = [
    {
      type: "custom_message",
      id: "report",
      customType: report.customType,
      content: report.content,
      details: report.details,
      timestamp: new Date(report.timestamp).toISOString(),
    },
  ];
  const session = {};
  const read = async () => answeredWith(command, threadComment);
  const request = () => ({
    ...requestOf(read, branchOf(ask, report, afterReport), session),
    takes: () => sessionTakes(entries, "ses_a"),
  });
  const conversation = [skill, ask, report, afterReport];
  const safe = listOf(listText(threadComment));
  expect(await withSessionAnswers([...conversation], request())).toEqual([...conversation, safe]);
  entries.push({
    type: "custom",
    customType: MESSAGE_TAKEN_ENTRY,
    id: "final-posted",
    data: messageTaken("ses_a", command.id),
  });
  expect(await withSessionAnswers([...conversation], request())).toEqual([
    ...conversation,
    safe,
    deltaOf(listText(command)),
  ]);
});

test("an older copy's v1 decided marker does not bypass take filtering", async () => {
  const messages = [skill, ask, sent(listText(waitingSend, threadComment))];
  const olderKey = Symbol.for("legion.pi-envoy.session-answers-requests.v1");
  const existing: unknown = Reflect.get(globalThis, olderKey);
  const older = existing instanceof WeakSet ? existing : new WeakSet<object>();
  Reflect.set(globalThis, olderKey, older);
  older.add(messages);
  const result = await withSessionAnswers(
    messages,
    requestOf(async () => answeredWith(waitingSend, threadComment), branchOf(ask))
  );
  expect(result).toEqual([skill, ask, listOf(listText(threadComment))]);
  expect(result !== undefined && older.has(result)).toBe(true);
});

function mainRecord(after: unknown, id: string): unknown {
  const read = answeredWith(waitingSend, threadComment);
  return answersSentEntry(
    {
      after: messageKey(after),
      blocks: [listText(waitingSend, threadComment), REPLACES],
      words: read.words,
      snapshot: read.snapshot,
    },
    id
  );
}

test("a main-first handler's rebuild of its own record is taken off and not rebuilt; ordinary quoted lists remain conversation", async () => {
  const text = listText(waitingSend, threadComment);
  const quoted = { ...sent(text), timestamp: 3 };
  const result = await withSessionAnswers(
    [skill, ask, listOf(text), quoted, reply],
    requestOf(
      async () => answeredWith(waitingSend, threadComment),
      branchOf(ask, mainRecord(ask, "a-main-first"), quoted, reply)
    )
  );
  expect(result).toEqual([skill, ask, quoted, reply, listOf(listText(threadComment))]);
});

test("a list main placed last, with its record in the branch, gives way to this copy's list on the first request, main's rebuilds and its list again on the next, and this copy's list after the take", async () => {
  const session = {};
  const paths: string[] = [];
  const text = listText(waitingSend, threadComment);
  const safe = listOf(listText(threadComment));
  const request = (takes: SessionTakes, ...entries: unknown[]) => ({
    ...requestOf(
      async () => answeredWith(waitingSend, threadComment),
      branchOf(ask, mainRecord(ask, "a-main-1"), ...entries),
      session
    ),
    takes: () => takes,
    legacySnapshot: async () => answeredWith(waitingSend, threadComment).snapshot,
    legacyFallback: (source: "cache" | "read") => paths.push(source),
  });
  const first = await withSessionAnswers([skill, ask, listOf(text)], request(NO_TAKES));
  expect(first).toEqual([skill, ask, safe]);
  expect(recordedFor(session)).toMatchObject([
    { after: messageKey(ask), blocks: [listText(threadComment), REPLACES], taken_rule: true },
  ]);
  const again = mainRecord(readResult, "a-main-2");
  const second = await withSessionAnswers(
    [skill, ask, listOf(text), safe, readCall, readResult, listOf(text)],
    request(NO_TAKES, readCall, readResult, again)
  );
  expect(second).toEqual([skill, ask, safe, readCall, readResult]);
  expect(recordedFor(session)).toHaveLength(1);
  const third = await withSessionAnswers(
    [skill, ask, listOf(text), safe, readCall, readResult, listOf(text), grepCall, grepResult],
    request(takesOf(waitingSend.id), readCall, readResult, again, grepCall, grepResult)
  );
  expect(third).toEqual([
    skill,
    ask,
    safe,
    readCall,
    readResult,
    grepCall,
    grepResult,
    deltaOf(listText(waitingSend)),
  ]);
  expect(paths).toEqual(["cache", "cache"]);
});

test("a list an older copy placed, decided from the local cache, reads its takes' record ahead of the takes", async () => {
  const order: string[] = [];
  const paths: string[] = [];
  const text = listText(waitingSend, threadComment);
  const result = await withSessionAnswers([skill, ask, listOf(text)], {
    ...requestOf(
      async () => answeredWith(waitingSend, threadComment),
      branchOf(ask, mainRecord(ask, "a-main-1")),
      {}
    ),
    readTakes: async () => {
      order.push("read ahead");
    },
    takes: () => {
      order.push("takes");
      return NO_TAKES;
    },
    legacySnapshot: async () => answeredWith(waitingSend, threadComment).snapshot,
    legacyFallback: (source: "cache" | "read") => paths.push(source),
  });
  expect(result).toEqual([skill, ask, listOf(listText(threadComment))]);
  expect(paths).toEqual(["cache"]);
  expect(order[0]).toBe("read ahead");
  expect(order).toContain("takes");
});

test("a failure line an older copy placed, on a request that carries a person's message as new input, reads its takes' record ahead once", async () => {
  const order: string[] = [];
  const reason = "Dispatch did not answer within 800 ms";
  const typed = {
    role: "user",
    content: [{ type: "text", text: waitingSend.text }],
    tag: waitingSend.id,
    timestamp: 5,
  };
  await withSessionAnswers([skill, ask, typed, listOf(sessionAnswersFailureLine(reason))], {
    ...requestOf(async () => failedRead(reason), branchOf(ask, typed), {}),
    readTakes: async () => {
      order.push("read ahead");
    },
    takes: () => {
      order.push("takes");
      return NO_TAKES;
    },
  });
  expect(order.filter((step) => step === "read ahead")).toEqual(["read ahead"]);
  expect(order.indexOf("read ahead")).toBeLessThan(order.indexOf("takes"));
});

test("requests over a long branch read each answers message sent at most once per process, those they rebuild included", async () => {
  const reads = new Map<string, number>();
  const cold = (entry: unknown, id: string): unknown => {
    const holder = entry as Record<string, unknown>;
    const data = JSON.stringify(holder.data);
    Object.defineProperty(holder, "data", {
      enumerable: true,
      get: () => {
        reads.set(id, (reads.get(id) ?? 0) + 1);
        return JSON.parse(data);
      },
    });
    return holder;
  };
  const before = Array.from({ length: 30 }, (_, index) =>
    cold(
      mainRecord({ role: "assistant", timestamp: 1_000 + index }, `old-${index}`),
      `old-${index}`
    )
  );
  const branch = branchOf(...before, ask, cold(mainRecord(ask, "a-main-1"), "a-main-1"));
  const session = {};
  const messages = [skill, ask, listOf(listText(waitingSend, threadComment)), readCall, readResult];
  for (let request = 0; request < 2; request++) {
    await withSessionAnswers(
      [...messages],
      requestOf(async () => answeredWith(waitingSend, threadComment), branch, session)
    );
  }
  expect(reads.size).toBe(31);
  expect([...reads].filter(([, count]) => count > 1)).toEqual([]);
});

test("a list main placed last that no cache rebuilds, with this copy's read failing and nothing cached, gives way to the failure line on every request, and the session is told once", async () => {
  const session = {};
  const omitted: string[] = [];
  const reason = "Dispatch did not answer within 800 ms";
  const failure = sent(sessionAnswersFailureLine(reason));
  const text = listText(waitingSend, threadComment);
  const request = (...entries: unknown[]) => ({
    ...requestOf(
      async () => failedRead(reason),
      branchOf(ask, mainRecord(ask, "a-main-1"), ...entries),
      session
    ),
    legacyOmitted: (cause: LegacyOmission) => omitted.push(cause),
  });
  expect(await withSessionAnswers([skill, ask, listOf(text)], request())).toEqual([
    skill,
    ask,
    failure,
  ]);
  expect(
    await withSessionAnswers(
      [skill, ask, listOf(text), failure, readCall, readResult],
      request(readCall, readResult)
    )
  ).toEqual([skill, ask, failure, readCall, readResult]);
  expect(omitted).toEqual(["untaken"]);
});

test("main's rebuild of its own record, taken off on a request this copy's failing read has nothing cached for, leaves the failure line and tells the session once", async () => {
  const omitted: string[] = [];
  const reason = "Dispatch did not answer within 800 ms";
  const text = listText(waitingSend, threadComment);
  const request = () => ({
    ...requestOf(
      async () => failedRead(reason),
      branchOf(ask, mainRecord(ask, "a-main-1"), readCall, readResult)
    ),
    legacyOmitted: (cause: LegacyOmission) => omitted.push(cause),
  });
  expect(
    await withSessionAnswers([skill, ask, listOf(text), readCall, readResult], request())
  ).toEqual([skill, ask, readCall, readResult, sent(sessionAnswersFailureLine(reason))]);
  expect(omitted).toEqual(["untaken"]);
});

test("a side turn replays the structured stand-in the main request used after Stop withdrew a legacy item", async () => {
  const session = {};
  const legacy = answersSentEntry(
    {
      after: messageKey(ask),
      blocks: [listText(waitingSend, threadComment), REPLACES],
      words: sessionAnswersWords([waitingSend, threadComment]),
    },
    "legacy-before-stop"
  );
  const stop = {
    type: "custom",
    customType: STOP_WITHDRAWN_ENTRY,
    data: { messageIds: [waitingSend.id] },
  };
  const branch = branchOf(ask, legacy, stop, reply);
  const read = async () => answeredWith(threadComment);
  const main = await withSessionAnswers([skill, ask, reply], requestOf(read, branch, session));
  const safe = listOf(listText(threadComment));
  expect(main).toEqual([skill, ask, safe, reply]);
  const records = recordedFor(session).length;
  const side = await withSessionAnswers([skill, ask, reply, sideTurnNotice, sidePrompt], {
    ...requestOf(
      async () => {
        throw new Error("a side turn must not read");
      },
      branch,
      session
    ),
  });
  expect(side).toEqual([...defined(main), sideTurnNotice, sidePrompt]);
  expect(recordedFor(session)).toHaveLength(records);
});

test("a side turn cannot restore an unmarked targeted item the main request held back using its read's metadata", async () => {
  const session = {};
  const unmarked = { ...waitingSend, targeted: undefined };
  const prior = answeredWith(unmarked, threadComment);
  const old = answersSentEntry(
    {
      after: messageKey(ask),
      blocks: [listText(unmarked, threadComment), REPLACES],
      words: prior.words,
      snapshot: prior.snapshot,
    },
    "before-target-metadata"
  );
  const branch = branchOf(ask, old, reply);
  const newer = {
    ...threadComment,
    id: "comment-after-take-filter",
    at: "2026-10-27T11:20:00.000Z",
    text: "Check the release notes too.",
  };
  const main = await withSessionAnswers(
    [skill, ask, reply],
    requestOf(async () => answeredWith(waitingSend, newer, threadComment), branch, session)
  );
  const safe = listOf(listText(threadComment));
  expect(main).toEqual([skill, ask, safe, reply, deltaOf(listText(newer))]);
  const side = await withSessionAnswers(
    [skill, ask, reply, sideTurnNotice, sidePrompt],
    requestOf(
      async () => {
        throw new Error("a side turn must not read");
      },
      branch,
      session
    )
  );
  expect(side).toEqual([...defined(main), sideTurnNotice, sidePrompt]);
  expect(JSON.stringify(side)).not.toContain(waitingSend.text);
});

test("a streaming reply and BTW history cannot reopen a targeted item the main request carried as new input", async () => {
  const session = {};
  const prior = answeredWith(waitingSend, threadComment);
  const old = answersSentEntry(
    {
      after: messageKey(ask),
      blocks: [listText(waitingSend, threadComment), REPLACES],
      words: prior.words,
      snapshot: prior.snapshot,
    },
    "before-new-input"
  );
  const branch = branchOf(ask, old, typedTurn);
  const request = () => ({
    ...requestOf(async () => prior, branch, session),
    takes: () => takesOf(waitingSend.id),
  });
  const main = await withSessionAnswers([skill, ask, typedTurn], request());
  const safe = listOf(listText(threadComment));
  expect(main).toEqual([skill, ask, safe, typedTurn]);
  const partial = { ...answer, content: [{ type: "text", text: "Checking the docs…" }] };
  const history = [
    { ...sidePrompt, timestamp: 20 },
    { ...reply, timestamp: 21 },
  ];
  const records = recordedFor(session).length;
  expect(
    await withSessionAnswers([skill, ask, typedTurn, sideTurnNotice, ...history, sidePrompt], {
      ...request(),
      read: async () => {
        throw new Error("a side turn must not read");
      },
    })
  ).toEqual([...defined(main), sideTurnNotice, ...history, sidePrompt]);
  const side = await withSessionAnswers(
    [skill, ask, typedTurn, partial, sideTurnNotice, ...history, sidePrompt],
    request()
  );
  expect(side).toEqual([...defined(main), partial, sideTurnNotice, ...history, sidePrompt]);
  expect(JSON.stringify(side?.slice(0, 3))).not.toContain(waitingSend.text);
  expect(recordedFor(session)).toHaveLength(records);
});

test("a side turn strips another handler's placed lists and does not restore records the main request discarded", async () => {
  const session = {};
  const unsafe = listOf(listText(waitingSend, threadComment));
  const safe = listOf(listText(threadComment));
  const branch = branchOf(ask, mainRecord(ask, "older-handler"));
  const request = () => ({
    ...requestOf(async () => answeredWith(waitingSend, threadComment), branch, session),
    legacySnapshot: async () => answeredWith(waitingSend, threadComment).snapshot,
  });
  const main = await withSessionAnswers([skill, ask, unsafe], request());
  expect(main).toEqual([skill, ask, safe]);
  const side = await withSessionAnswers(
    [skill, ask, unsafe, safe, reply, sideTurnNotice, sidePrompt],
    request()
  );
  expect(side).toEqual([...defined(main), reply, sideTurnNotice, sidePrompt]);
  expect(JSON.stringify(side)).not.toContain(waitingSend.text);
  expect(await withSessionAnswers(defined(side), request())).toBeUndefined();
});

test("an older copy's trailing list on a side turn is removed without reading or recording for its prompt", async () => {
  const session = {};
  const read = async () => answeredWith(threadComment);
  const main = await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  expect(main).toEqual([skill, ask, listOf(listText(threadComment))]);
  const records = recordedFor(session).length;
  let recovered = 0;
  const side = await withSessionAnswers(
    [skill, ask, reply, sideTurnNotice, sidePrompt, listOf(listText(waitingSend, threadComment))],
    {
      ...requestOf(
        async () => {
          throw new Error("a side turn must not read");
        },
        noBranch,
        session
      ),
      legacySnapshot: async () => {
        recovered += 1;
        return answeredWith(waitingSend, threadComment).snapshot;
      },
    }
  );
  expect(side).toEqual([...defined(main), reply, sideTurnNotice, sidePrompt]);
  expect(recovered).toBe(0);
  expect(recordedFor(session)).toHaveLength(records);
});

test("an older copy deciding a private request first cannot suppress the safe replay", async () => {
  const session = {};
  const main = await withSessionAnswers(
    [skill, ask],
    requestOf(async () => answeredWith(threadComment), noBranch, session)
  );
  expect(main).toEqual([skill, ask, listOf(listText(threadComment))]);
  const key = Symbol.for("legion.pi-envoy.session-answers-requests.v2");
  const older: WeakSet<object> = Reflect.get(globalThis, key);
  for (const own of [[sideTurnNotice, sidePrompt], [handoffPrompt]]) {
    const messages = [skill, ask, reply, ...own];
    older.add(messages);
    const request = requestOf(
      async () => {
        throw new Error("a private request must not read");
      },
      noBranch,
      session
    );
    const output = await withSessionAnswers(messages, request);
    expect(output).toEqual([...defined(main), reply, ...own]);
    expect(older.has(defined(output))).toBe(true);
    expect(await withSessionAnswers(defined(output), request)).toBeUndefined();
  }
});

test.each(["current image", "history image", "per-request notice"])(
  "a side turn with a %s after its notice stays private",
  async (kind) => {
    const session = {};
    const main = await withSessionAnswers(
      [skill, ask],
      requestOf(async () => answeredWith(threadComment), noBranch, session)
    );
    expect(main).toEqual([skill, ask, listOf(listText(threadComment))]);
    const image = {
      role: "custom",
      customType: "image-attachment-description",
      content: [{ type: "text", text: "The image shows a build failure." }],
      attribution: "user",
      display: false,
      timestamp: 15,
    };
    const history =
      kind === "history image"
        ? [{ ...sidePrompt, timestamp: 14 }, image, { ...reply, timestamp: 16 }]
        : kind === "current image"
          ? [image]
          : [
              {
                role: "developer",
                content: [{ type: "text", text: "per-call note" }],
                timestamp: 0,
              },
            ];
    const records = recordedFor(session).length;
    const side = await withSessionAnswers(
      [skill, ask, reply, sideTurnNotice, ...history, sidePrompt],
      requestOf(
        async () => {
          throw new Error("a side turn must not read");
        },
        noBranch,
        session
      )
    );
    expect(side).toEqual([...defined(main), reply, sideTurnNotice, ...history, sidePrompt]);
    expect(recordedFor(session)).toHaveLength(records);
  }
);

test("a request-local user suffix cannot hide a side turn from the handlers", async () => {
  const session = {};
  const main = await withSessionAnswers(
    [skill, ask],
    requestOf(async () => answeredWith(threadComment), noBranch, session)
  );
  expect(main).toEqual([skill, ask, listOf(listText(threadComment))]);
  const extra = sent("Another extension's request-local context.");
  const messages = [skill, ask, reply, sideTurnNotice, sidePrompt, extra];
  const records = recordedFor(session).length;
  const side = await withSessionAnswers(
    messages,
    requestOf(
      async () => {
        throw new Error("a side turn must not read");
      },
      noBranch,
      session
    )
  );
  expect(side).toEqual([...defined(main), reply, sideTurnNotice, sidePrompt, extra]);
  expect(recordedFor(session)).toHaveLength(records);
});

test("a real tool result still prevents a historical notice from classifying a later request as a side turn", async () => {
  const { read, calls } = reading(LIST);
  const messages = [skill, ask, sideTurnNotice, readResult, sidePrompt];
  expect(await withSessionAnswers(messages, requestOf(read, noBranch))).toEqual([
    ...messages,
    list,
  ]);
  expect(calls()).toBe(1);
});

test.each([true, false])(
  "a private request replays an unrecorded compaction decision rather than older lists (compacting: %s)",
  async (compacting) => {
    const session = {};
    await withSessionAnswers(
      [skill, ask],
      requestOf(async () => carry(LIST), noBranch, session)
    );
    const conversation = [skill, ask, readCall, readResult];
    const branch = branchOf(ask, readCall, readResult);
    if (!compacting) {
      expect(
        await withSessionAnswers(
          [skill, ask],
          requestOf(async () => carry(LATER), branch, session)
        )
      ).toBeUndefined();
    }
    const main = await withSessionAnswers(
      [...conversation],
      requestOf(async () => carry(LATER), branch, session, compacting)
    );
    expect(main).toEqual([...conversation, later]);
    const records = recordedFor(session).length;
    for (const own of [[sideTurnNotice, sidePrompt], [handoffPrompt]]) {
      expect(
        await withSessionAnswers(
          [...conversation, ...own],
          requestOf(
            async () => {
              throw new Error("a private request must not read");
            },
            branch,
            session,
            compacting
          )
        )
      ).toEqual([...defined(main), ...own]);
    }
    expect(recordedFor(session)).toHaveLength(records);
  }
);

test("a side request after a compaction starts repeats the main request sent before it", async () => {
  const session = {};
  await withSessionAnswers(
    [skill, ask],
    requestOf(async () => carry(LIST), noBranch, session)
  );
  const side = [skill, ask, reply, sideTurnNotice, sidePrompt];
  expect(
    await withSessionAnswers(
      side,
      requestOf(
        async () => {
          throw new Error("a side request must not read");
        },
        noBranch,
        session,
        true
      )
    )
  ).toEqual([skill, ask, list, reply, sideTurnNotice, sidePrompt]);
});

test("a side turn after a later Stop leaves out the list rather than re-render a message main held back", async () => {
  const session = {};
  const branch: unknown[] = [];
  const request = (read: () => Promise<CarriedAnswers | undefined>) => ({
    ...requestOf(read, () => branch, session),
    takes: () => takesOf(takenSend.id),
  });
  const main = await withSessionAnswers(
    [skill, ask],
    request(async () => answeredWith(waitingSend, takenSend, threadComment))
  );
  expect(JSON.stringify(main)).toContain(takenSend.text);
  expect(JSON.stringify(main)).not.toContain(waitingSend.text);
  branch.push({
    type: "custom",
    customType: STOP_WITHDRAWN_ENTRY,
    data: { turnId: "turn-1", messageIds: [takenSend.id], at: 0 },
  });
  const side = await withSessionAnswers(
    [skill, ask, sideTurnNotice, sidePrompt],
    request(async () => {
      throw new Error("a side request must not read");
    })
  );
  const sent = JSON.stringify(side ?? []);
  expect(sent).not.toContain(waitingSend.text);
  expect(sent).not.toContain(takenSend.text);
});

test("a side turn after a later Stop does not re-render a list into a message the cap left out", async () => {
  const session = {};
  const branch: unknown[] = [];
  const long = (word: string) => `${word} `.repeat(450);
  const newest: SessionAnswer = {
    ...ITEM,
    id: "message-newest",
    at: "2026-10-27T11:50:00.000Z",
    text: long("newest"),
  };
  const middle: SessionAnswer = {
    ...ITEM,
    id: "message-middle",
    at: "2026-10-27T11:40:00.000Z",
    text: long("middle"),
  };
  const oldest: SessionAnswer = {
    ...ITEM,
    id: "message-oldest",
    at: "2026-10-27T11:30:00.000Z",
    text: long("oldest"),
  };
  const main = await withSessionAnswers(
    [skill, ask],
    requestOf(
      async () => answeredWith(newest, middle, oldest),
      () => branch,
      session
    )
  );
  expect(JSON.stringify(main)).toContain("middle middle");
  expect(JSON.stringify(main)).not.toContain("oldest oldest");
  branch.push({
    type: "custom",
    customType: STOP_WITHDRAWN_ENTRY,
    data: { turnId: "turn-1", messageIds: [newest.id], at: 0 },
  });
  const side = await withSessionAnswers(
    [skill, ask, sideTurnNotice, sidePrompt],
    requestOf(
      async () => {
        throw new Error("a side request must not read");
      },
      () => branch,
      session
    )
  );
  const sent = JSON.stringify(side ?? []);
  expect(sent).not.toContain("oldest oldest");
  expect(sent).not.toContain("newest newest");
});

test("a second copy passing on a compaction's cut conversion keeps the main request side turns repeat", async () => {
  const session = {};
  const main = await withSessionAnswers(
    [skill, ask],
    requestOf(async () => carry(LIST), noBranch, session)
  );
  expect(main).toEqual([skill, ask, list]);
  const branch = branchOf(ask, reply);
  const never = async () => {
    throw new Error("a conversion or a side request must not read");
  };
  const cut = [skill, ask];
  for (let copy = 0; copy < 2; copy += 1) {
    expect(await withSessionAnswers(cut, requestOf(never, branch, session, true))).toBeUndefined();
  }
  expect(
    await withSessionAnswers(
      [skill, ask, reply, sideTurnNotice, sidePrompt],
      requestOf(never, branch, session, true)
    )
  ).toEqual([skill, ask, list, reply, sideTurnNotice, sidePrompt]);
});

test("a private request observes the safe main decision of an older take-aware handler without rereading it", async () => {
  const session = {};
  const branch = branchOf(ask, mainRecord(ask, "older-main"), typedTurn);
  const request = () => ({
    ...requestOf(
      async () => {
        throw new Error("an already-decided or private request must not read");
      },
      branch,
      session
    ),
    takes: () => takesOf(waitingSend.id),
  });
  const safe = listOf(listText(threadComment));
  const main = [skill, ask, safe, typedTurn];
  const decided: WeakSet<object> = Reflect.get(
    globalThis,
    Symbol.for("legion.pi-envoy.session-answers-requests.v2")
  );
  decided.add(main);
  expect(await withSessionAnswers(main, request())).toBeUndefined();
  const partial = { ...answer, content: [{ type: "text", text: "Checking…" }] };
  const side = await withSessionAnswers(
    [skill, ask, typedTurn, partial, sideTurnNotice, sidePrompt],
    request()
  );
  expect(side).toEqual([...main, partial, sideTurnNotice, sidePrompt]);
  expect(JSON.stringify(side?.slice(0, 3))).not.toContain(waitingSend.text);
  expect(recordedFor(session)).toHaveLength(0);
});

test("a private request with no observed safe main decision omits unverifiable old lists", async () => {
  const branch = branchOf(ask, mainRecord(ask, "unobserved-main"), typedTurn);
  const partial = { ...answer, content: [{ type: "text", text: "Checking…" }] };
  expect(
    await withSessionAnswers([skill, ask, typedTurn, partial, sideTurnNotice, sidePrompt], {
      ...requestOf(async () => {
        throw new Error("a private request must not read");
      }, branch),
      takes: () => takesOf(waitingSend.id),
    })
  ).toBeUndefined();
});

test("a new Stop omits an unverifiable legacy list observed in a main decision", async () => {
  const session = {};
  const branch: unknown[] = [...branchOf(ask)()];
  const main = await withSessionAnswers(
    [skill, ask],
    requestOf(
      async () => answeredWith(threadComment),
      () => branch,
      session
    )
  );
  expect(main).toEqual([skill, ask, listOf(listText(threadComment))]);
  const olderMain = [skill, ask, sent(listText(threadComment))];
  const decided: WeakSet<object> = Reflect.get(
    globalThis,
    Symbol.for("legion.pi-envoy.session-answers-requests.v2")
  );
  decided.add(olderMain);
  const request = () =>
    requestOf(
      async () => {
        throw new Error("an already-decided or private request must not read");
      },
      () => branch,
      session
    );
  await withSessionAnswers(olderMain, request());
  branch.push({
    type: "custom",
    customType: STOP_WITHDRAWN_ENTRY,
    data: { messageIds: [waitingSend.id] },
  });
  const messages = [skill, ask, reply, sideTurnNotice, sidePrompt];
  expect(await withSessionAnswers(messages, request())).toEqual(messages);
  expect(recordedFor(session)).toHaveLength(1);
});

test("a streaming assistant replacing the last conversation message keeps every preceding placed byte", async () => {
  const session = {};
  const read = async () => answeredWith(threadComment);
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  const main = await withSessionAnswers([skill, ask, reply], requestOf(read, noBranch, session));
  expect(main).toEqual([skill, ask, listOf(listText(threadComment)), reply]);
  const partial = { ...answer, content: [{ type: "text", text: "Still checking…" }] };
  expect(
    await withSessionAnswers(
      [skill, ask, partial, sideTurnNotice, sidePrompt],
      requestOf(
        async () => {
          throw new Error("a side turn must not read");
        },
        noBranch,
        session
      )
    )
  ).toEqual([skill, ask, listOf(listText(threadComment)), partial, sideTurnNotice, sidePrompt]);
});
