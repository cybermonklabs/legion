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
import { mayHaveDropped } from "@legion/pi-shared/dropped-keys";
import type { HostEntry, SessionReducer } from "@legion/pi-shared/pi-types";
import {
  fullAnswer,
  generatedHistory,
  resumedAcross,
  storedState,
} from "@legion/pi-shared/test/session-reducers";
import { realTimeDeadline } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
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
  ANSWERS_SENT_ENTRY,
  type AnswersQuery,
  answersReducer,
  answersTakesReducer,
  type CarriedAnswers,
  type LeftSessionManager,
  LeftSessionRead,
  type LegacyOmission,
  onWholeBranch,
  type SessionAnswersRequest,
  type TranscriptReader,
  withoutSessionAnswers,
  withSessionAnswers,
} from "./session-answers-context";
import { STOP_WITHDRAWN_ENTRY, withdrawnMessages } from "./stop-withdrawn";
import {
  MESSAGE_TAKEN_ENTRY,
  messageTaken,
  NO_TAKES,
  type SessionTakes,
  sessionTakes,
} from "./untaken-messages";

/** The sentence every list this copy appends carries as its second block
 *  (`SESSION_ANSWERS_REPLACES`), and the first block of the "no item" list
 *  (`SESSION_ANSWERS_NO_ITEM`), as the model reads them. Written out rather than imported: the
 *  cases pin the bytes a request carries, and the file loads against a source without those
 *  exports, where the prefix cases below then fail on bytes rather than at import. */
const REPLACES =
  "This list replaces every earlier list of people's answers in this conversation, and every earlier line saying the list could not be read: read only the newest one as current.";
const UPDATE =
  "These items add to or update earlier lists. For each item, its latest version is current; other earlier items remain current unless withdrawn.";
const NO_ITEM = `${SESSION_ANSWERS_MARKER}\n\nNo item: every item an earlier list showed was withdrawn or is now older than 72 hours.`;

/** An answers message as a request carries it (`userTextMessage`): one user message with a text
 *  block for each of `blocks`, stamped 0. */
function sent(...blocks: string[]) {
  return { role: "user", content: blocks.map((text) => ({ type: "text", text })), timestamp: 0 };
}

/** A list as this copy appends it: the list, then the sentence saying it replaces every earlier
 *  list. */
function listOf(text: string) {
  return sent(text, REPLACES);
}

function deltaOf(text: string) {
  return sent(text, `${UPDATE}\nThis read succeeded; it replaces earlier read-failure lines.`);
}

/** `value`, failing the case when a request returned no messages where it had to return some. */
function defined<T>(value: T | undefined): T {
  if (value === undefined) throw new Error("the request returned undefined");
  return value;
}

// Message shapes as Oh My Pi hands them to a `context` handler, and the answers messages a request
// carries: a list as this copy appends it, and as an older copy of this extension appended it, in
// one block with no sentence.
const list = listOf(LIST);
const olderList = sent(LIST);
const reply = {
  role: "assistant",
  content: [{ type: "text", text: "Fixed." }],
  stopReason: "stop",
  timestamp: 4,
};

// What Oh My Pi 18.12.2 adds after the conversation for a side turn (`runEphemeralTurn`) and for
// the handoff, as the binary builds them.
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

// A delivered Envoy message and a branch summary as the session's branch holds them, and the
// context messages Oh My Pi 18.12.2 makes of them for a compaction (`yu`, `hm`): role `custom` and
// `branchSummary`, each timestamped `new Date(entry.timestamp).getTime()`.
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

/** Where the fixtures' reads start their 72-hour window: every fixture item is inside it. */
const SINCE = "2026-10-24T12:00:00.000Z";

/** What `readSessionAnswers` gives with `text`: the text, what the people wrote in each item it
 *  names (its time, its head and its words, keyed as `sessionAnswersWords` keys them), and where
 *  the read's window starts. The failure line names no item. */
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

/** A read that records each call and answers `text`. */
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

// The tool result quotes the marker: it is conversation, not a list another copy appended.
test("after a tool round the list follows the tool result, which keeps its own content", async () => {
  const { read } = reading(LIST);
  const messages = [skill, ask, readCall, readResult];
  expect(
    await withSessionAnswers(messages, requestOf(read, branchOf(ask, readCall, readResult)))
  ).toEqual([...messages, list]);
});

// What a session's requests carry over turns with the same people's answers. A list sits after the
// request's last message only on the request that first shows an item, and stays there on the
// requests after it, so the model never reads a list with nothing new in it as the newest turn.
const LATER = `${SESSION_ANSWERS_MARKER}\n\n2026-10-27T11:00:00.000Z · bob sent you a message\nAlso check the docs.\n\n2026-10-27T10:00:00.000Z · alice answered your ask\nShip it.`;
const later = listOf(LATER);

/** A read that answers each of `reads` in turn (a text as `carry` gives it; undefined: no text
 *  and no words), then the last one again. */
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
/** A read that failed for `reason` with no list to give: the failure line naming that reason. */
const failedRead = (reason: string) => ({ text: sessionAnswersFailureLine(reason), reason });

// The prefix cases: each request after a change begins with every byte of the request before it,
// the answers messages sent included, and ends with the change; and the first request after a
// restart carries every answers message sent at its old place, with its bytes. They run in a
// session that compacted, whose first list went after the question and sits four messages deep by
// the time the people's answers change. They match the sentence by its opening words, and use
// nothing this rule added to the source, so against the source before it they fail on the bytes
// at the list's place.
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
// The requests of the prefix cases, in turn. After a compaction the host hands the summary first,
// then the skill (`withDispatchFirst`).
const opened = [summary, skill, ask];
const deep = [...opened, readCall, readResult, grepCall, grepResult];
const asked = [...deep, done, docs];
const followed = [...asked, docsCall, docsResult];

/** What one session's requests carry for `opened`, `deep`, `asked` and `followed`, in turn: one
 *  request for each of `reads` (`readingEach`). */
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

/** Checks that `next` begins with every message of `previous`, the request before it, byte for
 *  byte: only then does the provider read `previous` from its prompt cache. */
function keepsSent(
  previous: readonly unknown[] | undefined,
  next: readonly unknown[] | undefined
): void {
  expect(previous).toBeDefined();
  expect(JSON.stringify(next?.slice(0, previous?.length))).toBe(JSON.stringify(previous));
}

/** A list appended after the last message: `text`, then the sentence, matched by its opening
 *  words. */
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

/** The list `LIST` with alice's answer edited. */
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

// A process that resumed the session holds nothing an earlier process kept in memory for it: only
// the session's branch, with every answers message the earlier process recorded in it. The whole
// request is compared first, so a failure shows where each answers message went.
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
  // A session object of its own: nothing this process kept for `session` reaches the request.
  const resumed = await withSessionAnswers([...followed], requestOf(readingEach(LATER), branch));
  expect(resumed).toEqual([...(changed ?? []), docsCall, docsResult]);
  keepsSent(changed, resumed);
});

// A person who deletes a comment a list sent showed leaves the next read that item with
// `deleted_at`, `deleted_by` and no words (`sessionanswers.go`), and the renderer prints it with
// the delete's mark and no words line (`renderSessionAnswerItem`). The list sent keeps its place
// and its bytes, the person's words with them: an earlier request delivered it. What keeps the
// model from reading those words as current is the list appended after the last message, which
// shows the comment deleted and says in its second block that it replaces every earlier list
// (`SESSION_ANSWERS_REPLACES`). An edit is the same change, with the edited mark and the new words.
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
/** `COMMENT` once alice deleted it, as Dispatch sends it. */
const DELETED_COMMENT: SessionAnswer = {
  ...COMMENT,
  deleted_at: "2026-10-27T11:30:00.000Z",
  deleted_by: { kind: "user", id: "alice" },
  text: "",
};
const DELETED = `${SESSION_ANSWERS_MARKER}\n\n2026-10-27T10:00:00.000Z · user alice · commented on an issue · Deleted by user alice at 2026-10-27T11:30:00.000Z\ndispatch://CORE-7/comment/c-1 · CORE-7: Release notes`;
/** `COMMENT` once alice edited it, as Dispatch sends it. */
const EDITED_COMMENT: SessionAnswer = {
  ...COMMENT,
  edited_at: "2026-10-27T11:00:00.000Z",
  text: "Hold the release until the changelog lands too.",
};
const EDITED_COMMENTED = `${SESSION_ANSWERS_MARKER}\n\n2026-10-27T10:00:00.000Z · user alice · commented on an issue · edited 2026-10-27T11:00:00.000Z\ndispatch://CORE-7/comment/c-1 · CORE-7: Release notes\nHold the release until the changelog lands too.`;

/** What `readSessionAnswers` gives for a read whose window, from `SINCE` on, holds `item` alone:
 *  the list `renderSessionAnswers` renders at the window's end, the item's words and `SINCE`. */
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
    // The list sent, alice's words in it, is re-sent with every byte where it went.
    keepsSent(placed, next);
    // After the last message: the list as the read renders it, with none of the words it
    // replaced, then exactly the sentence saying it replaces every earlier list.
    expect(next?.slice(placed?.length)).toEqual([
      readCall,
      readResult,
      grepCall,
      grepResult,
      listOf(shown),
    ]);
    expect(JSON.stringify(next?.at(-1))).not.toContain(COMMENT.text);
    expect(placed?.slice(opened.length)).toEqual([listOf(COMMENTED)]);
    // The entry recorded for it holds the read's words, which the next read is compared with.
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
  // Two tool rounds later, with nothing new: the list is where the first request put it.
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

// Every byte of a request before its last cache breakpoint has to repeat, or the provider writes
// the whole conversation behind the changed byte to its cache again. The list's header names the
// read that produced it ("As read at …; this read failed: …"), which differs from one request to
// the next whenever a read crosses its 800 ms deadline, so a kept place keeps its bytes too. An
// item the 72-hour window has left behind is no change either.
const BOB = `${SESSION_ANSWERS_MARKER}\n\n2026-10-27T11:00:00.000Z · bob sent you a message\nAlso check the docs.`;
/** A window that has left alice's answer (10:00) behind and still holds bob's message (11:00). */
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

// An item gone from the read while the window still holds its time was retracted, or removed by
// Dispatch: the list sent must not stay the newest showing it as current, so a list without it goes
// after the last message, and the list sent stays where it went.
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

// A retraction that leaves the read no item gives no text, and its words show the item gone while
// its time is inside the window. Taking the list sent out would change the bytes from its place
// on, so the "no item" list goes after the last message. It records the read's words, so the next
// read with no text compares equal and appends nothing.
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

// A change appends the list as that read rendered it, so a new item is never hidden behind the
// bytes sent before; a read with the same items and another read line appends nothing.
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

// A read gives no text and no words when a server with no answers route has nothing cached, or
// when Dispatch is off. Such a read compares nothing: taking the list sent out of the conversation
// would change the request from its place on, as changing its bytes would, and the next read that
// answers from the cache would show it again: the pair would alternate, and every request pay.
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

// While a compaction may be converting the conversation, a list before its cut would push a
// message out of what the compaction keeps, so a read with no text keeps no list there either.
test("a read with no text while the session compacts, or right after a compaction's cut, carries no list", async () => {
  const session = {};
  const read = readingEach(LIST, undefined);
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  const turn = [skill, ask, readCall, readResult];
  expect(
    await withSessionAnswers([...turn], requestOf(read, noBranch, session, true))
  ).toBeUndefined();
  // A remote compaction's cut, then its whole conversion, with the session not reading as
  // compacting: the request right after the cut keeps no list either.
  const branch = branchOf(ask, readCall, readResult, grepCall, grepResult);
  const whole = [...turn, grepCall, grepResult];
  expect(await withSessionAnswers([...turn], requestOf(read, branch, session))).toBeUndefined();
  expect(await withSessionAnswers([...whole], requestOf(read, branch, session))).toBeUndefined();
  // After that, the list is back where it went first.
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

// The same path with a read that gives text: the text goes after the last message, with no
// message sent rebuilt before it, and is not recorded. The next request with no compaction
// running rebuilds the messages sent and compares its read with the newest of them, so the change
// this path showed is appended again.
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

// The failure line says the list could not be read. The bytes of a list sent standing in for it
// would read as a read that answered, so a failed read with no list to give is a change: the
// failure line goes after the last message, the list a later read gives goes after it, and every
// message sent stays where it went.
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

// Two failure lines both say the list could not be read and differ only in why, as two reads'
// notes on one list do, so the first keeps its place and its bytes.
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

// A read with neither text nor words (Dispatch off, or no answers route and nothing cached) has
// nothing new to say, and taking the failure line sent out would change the request from its place
// on: it stays, and a failed read after it shows nothing it did not.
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

// The model reads a failure only when the read has no list to give, and once: a run of failed
// reads keeps the failure line sent as the newest message, and so does a recovery to an empty
// window, which has nothing new to say. The list a later read gives goes after the last message.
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

// A recovery to an empty window compares its words with the newest list sent, not with the failure
// line after it: an item of that list withdrawn inside the window appends the "no item" list.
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

// A compaction that summarized the message an answers message went after leaves that message out
// of the request and of the comparison: the next read with text has no message sent to compare
// with, and goes after the last message.
test("a list whose place left the conversation, as a compaction leaves it, goes after the last message again", async () => {
  const session = {};
  const read = readingEach(LIST);
  await withSessionAnswers([skill, ask], requestOf(read, noBranch, session));
  // The compaction summarized the question the list followed.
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

// A retried request converts the same messages again, and its read may show a change: both lists
// then follow the same message, in the order they went.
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
  // The host hands the second copy's handler the array the first returned.
  const second = reading(LIST);
  expect(
    await withSessionAnswers(carried ?? [], requestOf(second.read, noBranch, session))
  ).toBeUndefined();
  expect(second.calls()).toBe(0);
});

// A speculative compaction runs beside the main loop, so the main loop's request can come between
// the compaction's cut and its whole conversion. While the session compacts, every list goes after
// the last message, so the whole conversion's first messages are the cut's, as the compaction
// keeps them.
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
  // Once the compaction is over, the list is back where it went first.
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

// Oh My Pi keeps one `sessionManager` when it switches sessions, so a failure episode is kept by
// session id as well (`episodes`): a failed read of one session is told while another session on
// the same `sessionManager` is inside an episode of its own, and each session's episode tells its
// first failure once.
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
  // ses_a's episode is still open: its next failed read keeps the failure line sent where it went
  // and tells nothing.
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

// The entry a request records is what every later request rebuilds the message from: the key of
// the message it went after, the request's last; its blocks; and the read's words, which the next
// read is compared with. A failure line's read gives no words, and its entry holds none.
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

// The extension writes nothing when the host moved to another session while the read waited. The
// request still carries the list; the next request, whose branch holds no entry for it, has no
// message sent to rebuild or compare with, and appends the list after its own last message.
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

// Oh My Pi does not wait for the `context` handler of a run that was stopped: it races the handler
// and drops what it returns, and the handler goes on to its read and its record. The next run's
// request can start while that read is still open, so both requests' reads can come back with the
// same change. The stopped request decides first and appends the change after its own last
// message; the request after it rebuilds that message where it went and appends nothing, so the
// request after both begins with the bytes of the one the host sent.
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

// The same two requests, each on a read of its own, the later request's coming back first: the
// earlier request still decides first, and the later one decides from the branch as the earlier
// one left it, whichever read settles first.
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
  // Every callback queued so far runs, so a request free to decide on its read alone has decided.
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

// The host can move to another session while a request's read waits, and the branch it lists then
// is that session's. The request reads none of it (`branch` gives undefined) and decides from the
// branch as it began, so it still rebuilds the list sent where it went.
test("a request whose host moved to another session while its read waited decides from the branch as it began", async () => {
  const session = {};
  await withSessionAnswers([skill, ask], requestOf(readingEach(LIST), noBranch, session));
  const request = requestOf(readingEach(LIST), noBranch, session);
  let reads = 0;
  const moved = {
    ...request,
    branch: (...args: Parameters<typeof request.branch>) =>
      reads++ === 0 ? request.branch(...args) : undefined,
  };
  const turn = [skill, ask, readCall, readResult];
  expect(await withSessionAnswers([...turn], moved)).toEqual([
    skill,
    ask,
    list,
    readCall,
    readResult,
  ]);
  // Read before the read, and again after it.
  expect(reads).toBe(2);
});

// A message is rebuilt from the blocks its entry recorded, never from a constant read again, so a
// release that rewords the sentence still rebuilds the bytes an earlier release sent.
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

// A reader passes over an entry it cannot read: no message is rebuilt from it, and the newest
// message sent is the newest entry it can read.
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

// What an older copy of the extension placed, and the local raw cache this copy recovers its
// structured source from: items with no `targeted` field, as a Dispatch released before the field
// serves them, rendered by the renderer both copies share at one instant, `OLDER_NOW`.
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

/** One raw cache an older copy wrote (its `answers.json`): `items`, read at `readAt`, of which
 *  Dispatch counted `total`. */
interface OlderCache {
  readonly items: readonly SessionAnswer[];
  readonly readAt: string;
  readonly total?: number;
}

/** The cache options `cache` renders under: the reason a read line names, where it names one,
 *  as `recoverSessionAnswersSnapshot` takes it. */
function olderOptions(cache: OlderCache, reason: string | undefined) {
  return {
    now: OLDER_NOW,
    total: cache.total ?? cache.items.length,
    ...(reason === undefined ? {} : { cached: { readAt: cache.readAt, reason } }),
  };
}

/** The list an older copy renders from `cache`, with the read line naming `reason` where given. */
function olderText(cache: OlderCache, reason?: string): string {
  const { text } = renderSessionAnswers(cache.items, olderOptions(cache, reason));
  if (text === undefined) throw new Error("the older copy's cache renders no list");
  return text;
}

/** `requestOf`'s request, whose session's local cache held each of `caches` in turn: a list an
 *  older copy placed is recovered only where one of them renders that whole list again, its read
 *  line included, as `recoverSessionAnswersSnapshot` recovers it. */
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
/** The list `answerCache` renders for a read Dispatch answered, for one that missed its
 *  deadline, and for one that waited on an earlier read, as an older copy placed each. */
const OLDER = olderText(answerCache);
const OLDER_CACHED = olderText(answerCache, "Dispatch did not answer within 800 ms");
const OLDER_WAITING = olderText(answerCache, "an earlier read is still waiting on Dispatch");
const olderPlaced = sent(OLDER);
const olderAppended = listOf(OLDER);

// An older copy of the extension put the list after the last message of every request. This copy
// reads nothing for that request and adds no second list: the request without it goes through
// this copy's rule with the older copy's list as its read, so that list is appended, and recorded
// as this copy's with the sentence, only when it shows something the newest message sent did not.
// The older copy's list here is one its local cache renders whole, with no item marked targeted,
// which this copy reads by its text as main reads it.
test("a request an older copy already gave the list gets no second one and no read; its list is recorded as this copy's", async () => {
  const { read, calls } = reading(LIST);
  const session = {};
  expect(
    await withSessionAnswers(
      [skill, ask, olderPlaced],
      olderCopyRequest(read, noBranch, session, [answerCache])
    )
  ).toEqual([skill, ask, olderAppended]);
  // The next request, with the same list after its last message, carries the list sent where it
  // went and appends nothing.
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

// A shortened read counts the omitted tail without claiming that an older item was removed.
const bothCache: OlderCache = { items: [olderMessage, olderAnswer], readAt: OLDER_READ_AT };
const cappedCache: OlderCache = { items: [olderMessage], readAt: OLDER_READ_AT, total: 2 };
const OLDER_CAPPED = olderText(cappedCache, "Dispatch did not answer within 800 ms");

test("an older copy's list the cap shortened is appended after the last message, and the list sent stays", async () => {
  const session = {};
  const fresh = olderText(bothCache);
  // No read of this copy's own: the older copy's list is what gets placed.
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

// The one difference an older copy's list may show and keep its place and bytes: the line naming
// the read (`withoutReadLine`).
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

// A list an older copy placed has no words, so a read whose window holds no item cannot tell its
// aged-out items from a retracted one. Left the newest list, a retracted only answer would stay
// current in every request while an older copy runs beside this one, so such a read appends the
// "no item" list after it. That list records the read's words, so the next such read appends
// nothing.
test('a read with no text that gives words appends the "no item" list after a list an older copy placed', async () => {
  const session = {};
  const read = readingEach({ text: undefined, words: [], since: SINCE });
  // No read of this copy's own: the older copy's list is what gets placed.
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

// An older copy's list rendered from its cache names the read that failed, and stands in for this
// copy's read: the first failure of an episode is told to `readFailed`, shown when the list is
// appended and its read line names it, not shown when the request keeps the messages sent, and a
// later failure of the same episode is not told. An older copy's list with no read line names no
// failure and ends the episode. An older copy's failure line comes from a read that failed, so
// unlike a list with no read line it ends no episode.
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
  // Appended, with the read line that names its failure.
  expect(await withSessionAnswers([skill, ask, sent(OLDER_WAITING)], request)).toEqual([
    skill,
    ask,
    waiting,
  ]);
  expect(told).toStrictEqual([["an earlier read is still waiting on Dispatch.", true]]);
  const turn = [skill, ask, readCall, readResult];
  const kept = [skill, ask, waiting, readCall, readResult];
  // Kept, as it differs from the list sent only in its read line; it names no failure, so the
  // episode ends, and the cached list after it begins another, kept and not shown.
  expect(await withSessionAnswers([...turn, olderPlaced], request)).toEqual(kept);
  expect(await withSessionAnswers([...turn, sent(OLDER_CACHED)], request)).toEqual(kept);
  const toldTwice: [string, boolean][] = [
    ["an earlier read is still waiting on Dispatch.", true],
    ["Dispatch did not answer within 800 ms.", false],
  ];
  expect(told).toStrictEqual(toldTwice);
  // The failure line is appended; the cached read after it preserves the cached-read line without
  // repeating its unchanged item.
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

// Every renderer writes a list with no read line only for a read Dispatch answered, so an older
// copy's list with no read line is an answered read: when an older copy decides every request of
// a session, the next failure after it is told too.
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

// The list `LIST` as this copy's read gives it from its cache when a read fails, and the same list
// for a read that failed for another reason.
const CACHED = `${SESSION_ANSWERS_MARKER}\nAs read at 2026-10-27T11:00:00.000Z; this read failed: Dispatch did not answer within 800 ms.\n\n2026-10-27T10:00:00.000Z · alice answered your ask\nShip it.`;
const WAITING = CACHED.replace(
  "Dispatch did not answer within 800 ms.",
  "an earlier read is still waiting on Dispatch."
);

// A cached list a failed read gives names that read's failure on its read line. Appended, the
// model reads it, so the episode's first failure is told as shown; the later reads of the same
// episode keep the list sent and tell nothing, whatever failed them.
test("a cached list appended for a failed read tells that failure once, shown; later failures of the episode tell nothing", async () => {
  const session = {};
  const told: [string, boolean][] = [];
  // `CACHED` and `WAITING` show the items of `LIST`, so their reads give its words.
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

// `readFailed` is told on the first failed read of an episode, whether the request shows the model
// a message for it or not, and not again until a read answers: a cached list with the items sent
// is kept and not shown, a failure line appended is shown.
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
  // The cached list shows the items sent: kept, and not shown.
  expect(await withSessionAnswers([...turn], request)).toEqual([
    skill,
    ask,
    list,
    readCall,
    readResult,
  ]);
  expect(told).toStrictEqual([[timedOut, false]]);
  // The same episode: the failure line is appended, and nothing is told.
  const tools = [...turn, grepCall, grepResult];
  expect((await withSessionAnswers([...tools], request))?.at(-1)).toEqual(downLine);
  expect(told).toStrictEqual([[timedOut, false]]);
  // A read that answered ends the episode, so the next failure line is told, shown.
  expect((await withSessionAnswers([...tools, reply], request))?.at(-1)).toEqual(list);
  expect((await withSessionAnswers([...tools, reply, docs], request))?.at(-1)).toEqual(downLine);
  expect(told).toStrictEqual([
    [timedOut, false],
    ["database is down", true],
  ]);
});

// A person's paragraph that resembles the cap's line is still a new item.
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
  // The host hands each copy's handler the same array when the one before returned nothing.
  const messages = [skill, ask];
  expect(await withSessionAnswers(messages, requestOf(read, noBranch))).toBeUndefined();
  expect(await withSessionAnswers(messages, requestOf(read, noBranch))).toBeUndefined();
  expect(calls()).toBe(1);
  // Another request is read again.
  expect(await withSessionAnswers([skill, ask], requestOf(read, noBranch))).toBeUndefined();
  expect(calls()).toBe(2);
});

// A session resumed from its newest compaction may need its older entries for a request's first
// read of the branch, which then throws before anything of the request is done: no read, no
// record, and the request is not taken as decided, so the same request handed in again once the
// entries are loaded decides as one that never threw. That holds for a request an older copy
// already gave its list too, whose first read asks for no position.
test("a first branch read that throws does nothing, and the request handed in again decides", async () => {
  class NotLoaded extends Error {}
  for (const messages of [
    [skill, ask],
    [skill, ask, olderPlaced],
  ]) {
    const session = {};
    const { read, calls } = reading(LIST);
    const loaded = olderCopyRequest(read, noBranch, session, [answerCache]);
    let partial = true;
    const request = {
      ...loaded,
      branch: (...args: Parameters<SessionAnswersRequest["branch"]>) => {
        if (partial) throw new NotLoaded("older entries");
        return loaded.branch(...args);
      },
    };
    expect(() => withSessionAnswers(messages, request)).toThrow(NotLoaded);
    expect(calls()).toBe(0);
    expect(recordedFor(session)).toEqual([]);
    partial = false;

    const expected = await withSessionAnswers(
      [...messages],
      olderCopyRequest(reading(LIST).read, noBranch, {}, [answerCache])
    );
    expect(await withSessionAnswers(messages, request)).toEqual(expected);
    expect(expected).not.toBeUndefined();
    const legacy = messages.length === 3;
    expect(calls()).toBe(legacy ? 0 : 1);
  }
});

// The empty-list case with the shared read: two copies, a Dispatch that answers 600 ms in, one
// HTTP read, and a request that waits on that read alone. The read's 800 ms deadline is a platform
// timer inside `readSessionAnswers`, in this process, so the row holds it on Bun's fake clock and
// Dispatch's answer behind a gate the row opens: the clock moves to the moment Dispatch answers,
// inside the deadline, and what follows is in the row's order. The read answers rather than its
// deadline (the read's own record, `source`), copy A passes the request on with nothing added, and
// copy B passes it on with no read of its own.
afterEach(() => {
  // A row that holds Bun's fake clock and is ended by the command's guard never reaches its own
  // `finally`, so the real clock comes back here too, before the next row.
  jest.useRealTimers();
});

/** A Dispatch state root of a row's own, for the reads whose cache it holds. */
const stateRoot = temporaryDirectories("session-answers-context");

/**
 * Resolves as `promise` does, or fails naming `what` once the row's deadline has passed in real
 * time. For a row that holds Bun's fake clock, under which the shared wait refuses to start and no
 * timer of the row's runs: the deadline is the one the row-deadline preload armed in real time
 * (`realTimeDeadline`), so a wait that never ends fails by name before Bun's guard ends the row.
 */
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
  /** How each read the copies made ended, as the read reports it. */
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
    // Copy A's handler, its read in flight to Dispatch and its deadline armed.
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
    // Dispatch answers 600 ms in: the deadline has not run out by then.
    jest.advanceTimersByTime(600);
    answer.resolve();
    expect(await beforeTheRowsDeadline("copy A's handler returning", copyA)).toBeUndefined();
    expect(sources).toEqual(["fresh"]);
    // Copy B's, on the array A passed on, with the clock where Dispatch answered.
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
  // A /btw follow-up: the earlier question and answer sit between the notice and the prompt.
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
  // The same words from the person are their prompt.
  const typed = { ...handoffPrompt, attribution: "user" };
  expect(
    await withSessionAnswers([skill, ask, reply, typed], requestOf(read, branchOf(ask, reply)))
  ).toEqual([skill, ask, reply, typed, list]);
});

// A side turn and the handoff go out over the conversation the main loop sent. The answers messages
// that loop placed are part of it: a request without them changes bytes from the first of them on,
// and the provider writes the whole conversation behind it to its cache again (INFRA-9360).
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
  // A /btw follow-up keeps its earlier question and answer after the notice, its prompt last.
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

// Anthropic remote compaction converts the conversation up to its cut, counts it, and keeps that
// many messages of the whole conversation's conversion.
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

// The compaction's messages come from every branch entry, a delivered message and a branch summary
// among them, and its cut may fall right after either. Every Envoy delivery with `triggerTurn` is
// a delivered message the reply follows.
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

// A remote compaction that keeps no tail converts the same messages twice, each ending at the
// branch's last message. With no list on the second, it keeps no list whatever the first carried.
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
  // A failed reply joined the branch: a retry, which carries the list.
  const failed = { ...reply, content: [], stopReason: "error", timestamp: delivery.timestamp + 1 };
  const retried = {};
  await withSessionAnswers([...conversation], requestOf(read, branch, retried, true));
  expect(
    await withSessionAnswers(
      [...conversation],
      requestOf(read, branchOf(ask, reply, deliveryEntry, failed), retried, true)
    )
  ).toEqual([...conversation, list]);
  // Another session's conversion is not the one before this session's.
  await withSessionAnswers([...conversation], requestOf(read, branch, {}, true));
  expect(await withSessionAnswers([...conversation], requestOf(read, branch, {}, true))).toEqual([
    ...conversation,
    list,
  ]);
  expect(calls()).toBe(6);
});

// A speculative compaction runs beside the main loop: its cut, then its whole conversion, which
// the main loop's next request matches message for message.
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

class Fence extends Error {}
const fence = (operation: string) => new Fence(operation);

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

// A resumed session reads pre-cut Stop state from its reducer, not unloaded entries.
test("a Stop before the cut a session resumed from keeps its message out until a later tagged delivery", async () => {
  const reducer = answersReducer(fence);
  const now = Date.parse("2026-10-27T12:00:00.000Z");
  const entry = (id: string, fields: Record<string, unknown>): HostEntry => ({
    id,
    parentId: null,
    timestamp: new Date(now).toISOString(),
    ...fields,
  });
  const stop = (id: string, messageIds: string[]) =>
    entry(id, {
      type: "custom",
      customType: STOP_WITHDRAWN_ENTRY,
      data: { turnId: `turn-${id}`, messageIds, at: now },
    });
  const cut = entry("cut", { type: "custom", customType: "cut" });
  const queued = {
    ...ITEM,
    id: "queued-before-cut",
    at: "2026-10-27T11:00:00.000Z",
    text: "This queued Send must not run.",
  };
  const other = {
    ...ITEM,
    id: "another-message",
    at: "2026-10-27T11:30:00.000Z",
    text: "Keep this message.",
  };
  const items = [other, queued];
  const options = { now };
  const rendered = renderSessionAnswers(items, options);
  const kept = renderSessionAnswers([other], options).text;
  if (rendered.text === undefined || kept === undefined) {
    throw new Error("the fixture's lists render no text");
  }
  const read = async (): Promise<CarriedAnswers> => ({
    text: rendered.text,
    words: sessionAnswersWords(items),
    since: SINCE,
    snapshot: { items, options, shown: rendered.shown },
  });
  const delivered = {
    role: "user",
    content: [{ type: "text", text: queued.text }],
    tag: queued.id,
    timestamp: 4,
  };
  // The request carries messages from the cut on; the Stop lies before it.
  const stopped = [stop("stop", [queued.id]), cut, entry("ask", { type: "message", message: ask })];
  const redelivered = [...stopped, entry("delivered", { type: "message", message: delivered })];
  const afterRestore = async (entries: readonly HostEntry[], messages: readonly unknown[]) => {
    const restored = await withSessionAnswers([...messages], {
      ...requestOf(read, noBranch),
      branch: (query, position, listed) =>
        resumedAcross(
          reducer,
          entries,
          entries,
          { messages: query, position, listed },
          ["cut"],
          now
        ),
    });
    expect(restored).toEqual(
      await withSessionAnswers(
        [...messages],
        requestOf(read, () => entries)
      )
    );
    return restored;
  };

  const filtered = await afterRestore(stopped, [skill, ask]);
  expect(filtered).toEqual([skill, ask, listOf(kept)]);
  expect(JSON.stringify(filtered)).not.toContain(queued.text);
  expect(await afterRestore(redelivered, [skill, ask, delivered])).toEqual([
    skill,
    ask,
    delivered,
    listOf(rendered.text),
  ]);

  // Only a tagged user turn clears a withdrawal; a later Stop can withdraw it again.
  const reordered = [
    stop("first-stop", ["first", "second"]),
    entry("reply", { type: "message", message: { role: "assistant", tag: "first", timestamp: 5 } }),
    cut,
    entry("turn", { type: "message", message: { role: "user", tag: "first", timestamp: 6 } }),
    stop("second-stop", ["first"]),
  ];
  const withdrawals = resumedAcross(
    reducer,
    reordered,
    reordered,
    { messages: [], position: false },
    ["cut"],
    now
  ).withdrawn;
  expect([...withdrawals]).toEqual([...withdrawnMessages(reordered)]);
  expect([...withdrawals]).toEqual(["second", "first"]);

  const stored = storedState(reducer, stopped, new Set(stopped.map(({ id }) => id)), "cut", now);
  expect(reducer.validate(stored.state)).toBe(true);
  const withoutWithdrawals = Object.fromEntries(
    Object.entries(stored.state as object).filter(([key]) => key !== "withdrawn")
  );
  expect(reducer.validate(withoutWithdrawals)).toBe(false);
});

test.each(["ids", "bytes"] as const)(
  "Stop state exceeding its %s bound fences, and full history preserves delivery cancellation",
  (bound) => {
    const reducer = answersReducer(fence);
    const now = Date.parse("2026-10-27T12:00:00.000Z");
    const ids =
      bound === "ids"
        ? ["__proto__", ...Array.from({ length: 256 }, (_, index) => `withdrawn-${index}`)]
        : ["x".repeat(16 * 1024)];
    const cut = { id: "cut", type: "custom", timestamp: new Date(now).toISOString() };
    const entries: HostEntry[] = [
      {
        id: "stop",
        type: "custom",
        customType: STOP_WITHDRAWN_ENTRY,
        data: { messageIds: ids },
      },
      cut,
    ];
    const query = { messages: [], position: false };
    const stored = storedState(reducer, entries, new Set(["stop", "cut"]), "cut", now);
    expect(reducer.validate(stored.state)).toBe(true);
    if (!reducer.validate(stored.state)) throw new Error("the bounded Stop state is invalid");
    expect(stored.state.withdrawalsDropped).toBe(true);
    expect(stored.state.withdrawn).toEqual([]);
    expect(() => resumedAcross(reducer, entries, entries, query, ["cut"], now)).toThrow(Fence);
    expect(fullAnswer(reducer, entries, entries, now, query)).toEqual(onWholeBranch(entries, []));
    expect([...fullAnswer(reducer, entries, entries, now, query).withdrawn]).toEqual(ids);

    const delivered = [
      ...entries,
      ...ids.map((tag, index) => ({
        id: `delivered-${index}`,
        type: "message",
        message: { role: "user", tag, timestamp: index },
      })),
    ];
    expect(() => resumedAcross(reducer, delivered, delivered, query, ["cut"], now)).toThrow(Fence);
    expect(fullAnswer(reducer, delivered, delivered, now, query)).toEqual(
      onWholeBranch(delivered, [])
    );
    expect([...fullAnswer(reducer, delivered, delivered, now, query).withdrawn]).toEqual([]);
    if (bound === "ids") {
      const within = [{ ...entries[0], data: { messageIds: ids.slice(0, 256) } }, cut];
      expect(resumedAcross(reducer, within, within, query, ["cut"], now)).toEqual(
        onWholeBranch(within, [])
      );
    }
  }
);

test("the record keeps no answers record, and a request after the cut rebuilds a whole snapshot", async () => {
  const reducer = answersReducer(fence);
  const now = Date.parse("2026-10-27T12:00:00.000Z");
  const queued = {
    ...ITEM,
    id: "snapshot-queued",
    at: "2026-10-27T11:00:00.000Z",
    text: `Never run this queued Send. ${"q".repeat(1800)}`,
  };
  const kept = { ...queued, id: "snapshot-kept", text: `Keep this message. ${"κ".repeat(1800)}` };
  const items = [queued, kept];
  const options = { now };
  const rendered = renderSessionAnswers(items, options);
  const keptText = renderSessionAnswers([kept], options).text;
  if (rendered.text === undefined || keptText === undefined) {
    throw new Error("the snapshot fixtures rendered no list");
  }
  const entries: HostEntry[] = [];
  for (let index = 0; index < 32; index++) {
    if (index === 31) {
      entries.push({ id: "cut", type: "custom", timestamp: new Date(now).toISOString() });
    }
    entries.push(
      { id: `message-${index}`, type: "message", message: { ...ask, timestamp: index + 1 } },
      {
        id: `answer-${index}`,
        type: "custom",
        customType: ANSWERS_SENT_ENTRY,
        data: {
          after: `user@${index + 1}`,
          blocks: [rendered.text, REPLACES],
          words: sessionAnswersWords(items),
          snapshot: { items, options, shown: rendered.shown },
        },
      }
    );
  }
  const onPath = new Set(entries.map(({ id }) => id));
  const stored = storedState(reducer, entries, onPath, "cut", now);
  if (!reducer.validate(stored.state)) throw new Error("the bounded answers state is invalid");
  expect(stored.state.records).toEqual([]);
  expect(Buffer.byteLength(JSON.stringify(stored.state), "utf8")).toBeLessThan(16 * 1024);
  const old = { messages: [ask], position: true };
  expect(() => resumedAcross(reducer, entries, entries, old, ["cut"], now)).toThrow(Fence);
  expect(fullAnswer(reducer, entries, entries, now, old)).toEqual(onWholeBranch(entries, [ask]));

  entries.push({
    id: "later-stop",
    type: "custom",
    customType: STOP_WITHDRAWN_ENTRY,
    data: { messageIds: [queued.id] },
  });
  const anchor = { ...ask, timestamp: 32 };
  const query = { messages: [skill, anchor], position: true };
  const restored = resumedAcross(reducer, entries, entries, query, ["cut"], now);
  expect(restored).toEqual(onWholeBranch(entries, query.messages));
  expect(restored.records.at(-1)?.snapshot?.items).toEqual(items);
  const request = requestOf(async () => undefined, noBranch);
  const result = await withSessionAnswers(query.messages, {
    ...request,
    branch: (messages, position, listed) =>
      resumedAcross(reducer, entries, entries, { messages, position, listed }, ["cut"], now),
  });
  expect(result).toEqual([skill, anchor, listOf(keptText)]);
  expect(JSON.stringify(result)).not.toContain(queued.text);
  expect(recordedFor(request.session)).toEqual([]);
});

test("a branch history load after the Dispatch await re-reads Stop state and records exactly once", async () => {
  const started = Promise.withResolvers<void>();
  const releaseRead = Promise.withResolvers<void>();
  const loading = Promise.withResolvers<void>();
  const releaseLoad = Promise.withResolvers<void>();
  const now = Date.parse("2026-10-27T12:00:00.000Z");
  const queued = {
    ...ITEM,
    id: "stopped-during-read",
    at: "2026-10-27T11:00:00.000Z",
    text: "This queued Send must not survive either await.",
  };
  const kept = { ...queued, id: "kept-during-read", text: "Keep this unrelated message." };
  const items = [queued, kept];
  const options = { now };
  const rendered = renderSessionAnswers(items, options);
  const keptText = renderSessionAnswers([kept], options).text;
  if (keptText === undefined) throw new Error("the retained fixture rendered no list");
  const entries = [...branchOf(ask)()];
  let needsLoad = false;
  let loads = 0;
  let reads = 0;
  const session = {};
  const request = requestOf(
    async () => {
      reads++;
      started.resolve();
      await releaseRead.promise;
      return {
        text: rendered.text,
        words: sessionAnswersWords(items),
        since: SINCE,
        snapshot: { items, options, shown: rendered.shown },
      };
    },
    () => entries,
    session
  );
  const load = async () => {
    loads++;
    loading.resolve();
    await releaseLoad.promise;
    needsLoad = false;
  };
  const pending = withSessionAnswers([skill, ask], {
    ...request,
    branch: (...args) =>
      needsLoad ? load().then(() => request.branch(...args)) : request.branch(...args),
  });
  try {
    await settled("the Dispatch read", started.promise);
    needsLoad = true;
    entries.push({
      type: "custom",
      customType: STOP_WITHDRAWN_ENTRY,
      data: { messageIds: ["another-stopped-id"] },
    });
    releaseRead.resolve();
    await settled("the decision's history load", loading.promise);
    expect(recordedFor(session)).toEqual([]);
    entries.push({
      type: "custom",
      customType: STOP_WITHDRAWN_ENTRY,
      data: { messageIds: [queued.id] },
    });
  } finally {
    releaseRead.resolve();
    releaseLoad.resolve();
  }
  expect(await pending).toEqual([skill, ask, listOf(keptText)]);
  expect([reads, loads]).toEqual([1, 1]);
  expect(recordedFor(session)).toHaveLength(1);
  expect(JSON.stringify(recordedFor(session))).not.toContain(queued.text);

  const delivered = { role: "user", tag: kept.id, timestamp: 4 };
  entries.push({ type: "message", message: delivered });
  const result = await withSessionAnswers([skill, ask, delivered], request);
  expect(result).toEqual([skill, ask, listOf(keptText), delivered]);
  expect(reads).toBe(2);
  expect(recordedFor(session)).toHaveLength(1);
});

// A person's targeted Dispatch message (`targeted: true`, which Dispatch sets on every message the
// session's own delivery reached, whatever its target names: `model.SessionAnswer.Targeted`) is
// in a request's lists only once the session's durable record proves it took it
// (`request.takes`), and never while the request carries it as new input. Every other item, every
// item of a Dispatch that names no target among them, goes on as read.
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

/** A read Dispatch answered with `items` at `TAKE_NOW`, as `carriedAnswers` hands it on: the
 *  list, its words and window, and its structured source. */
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

/** The list `items` render to at `TAKE_NOW`. */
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

/** What a session's record proves it took: the messages `ids` name, and no
 *  `pi.sendUserMessage` turn. */
function takesOf(...ids: string[]): SessionTakes {
  return { taken: new Set(ids), byMessage: new Map() };
}

/** The waiting Send as the host writes it: a typed turn whose tag names the Dispatch message. */
const typedTurn = {
  role: "user",
  content: [{ type: "text", text: waitingSend.text }],
  tag: waitingSend.id,
  timestamp: 7,
};
/** The session's reply after the person's message. */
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

  // The host wrote the Send as the session's typed turn: taken, and the request's new input. The
  // list sent keeps its bytes, and the read shows nothing new.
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

  // The same message from a Dispatch that names no target, even as the request's new input.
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

test("rollout: a message whose typed turn or card the session file holds is taken; one with only a handled attempt is not", async () => {
  const handledSend: SessionAnswer = { ...waitingSend, id: "message-handled", text: "Ship today." };
  const typedSend: SessionAnswer = { ...takenSend, id: "message-typed" };
  const cardSend: SessionAnswer = {
    ...takenSend,
    id: "message-card",
    at: "2026-10-27T10:45:00.000Z",
    text: "See the issue.",
  };
  // What the plugin of the release before leaves in the session file.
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
  // Still running, or answered with no outcome: Dispatch reads both `not_known`.
  const unknown = command("command-unknown", "not_known", "2026-10-27T11:25:00.000Z");
  const read = async () => answeredWith(ran, refused, notSent, unknown);
  const messages = [skill, ask, reply];
  expect(await withSessionAnswers([...messages], requestOf(read, branchOf(ask, reply)))).toEqual([
    ...messages,
    listOf(listText(ran, refused, notSent)),
  ]);
  // The session posted the command's final reply, which named no outcome, and recorded the take.
  expect(
    await withSessionAnswers([...messages], {
      ...requestOf(read, branchOf(ask, reply)),
      takes: () => takesOf(unknown.id),
    })
  ).toEqual([...messages, listOf(listText(ran, refused, notSent, unknown))]);
  // A command that submitted a prompt, whose tagged turn is the request's new input.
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
  // An earlier build's list, read from a Dispatch that named no target, showed the waiting Send.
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

  // A legacy record, with words alone, cannot be split: the request's own safe list stands in.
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
  // Another assistant message has followed the report. It is no longer new input, so this
  // checks the durable proof, not just new-input exclusion, while the POST remains unconfirmed.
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
  // An older handler running after this one observes the safe decision and does not append
  // its own unfiltered list. Head-head copies still share only the take-aware v2 marker.
  expect(result !== undefined && older.has(result)).toBe(true);
});

// Main's build of this extension, loaded before this one, records every list it places
// (`envoy-answers-sent`, with no `taken_rule`) and rebuilds every record of the session on each
// request, this copy's included. This copy takes off every answers message an earlier handler
// placed, rebuilds only the records it wrote itself, and appends its own read by the one rule, so
// a request carries what this copy alone would carry.

/** Main's record of the list it placed after `after`, its read holding `waitingSend` untaken:
 *  the entry `pi.appendEntry` writes for it, named `id`. */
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
  // The first request: main's list, the Send untaken in it, ends the request.
  const first = await withSessionAnswers([skill, ask, listOf(text)], request(NO_TAKES));
  expect(first).toEqual([skill, ask, safe]);
  expect(recordedFor(session)).toMatchObject([
    { after: messageKey(ask), blocks: [listText(threadComment), REPLACES], taken_rule: true },
  ]);
  // The next request: main rebuilt its record and this copy's after `ask`, and, the newest record
  // lacking the Send its read holds, placed its list again after the last message and recorded it.
  const again = mainRecord(readResult, "a-main-2");
  const second = await withSessionAnswers(
    [skill, ask, listOf(text), safe, readCall, readResult, listOf(text)],
    request(NO_TAKES, readCall, readResult, again)
  );
  expect(second).toEqual([skill, ask, safe, readCall, readResult]);
  expect(recordedFor(session)).toHaveLength(1);
  // Once the session has taken the Send, main's newest record holds what its read gives, so main
  // appends nothing, and this copy's read shows the Send its own newest list lacks.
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
  // The next request: main rebuilt its record and this copy's failure line after `ask`.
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

test("take proofs and untagged turn identities survive two partial resumes and tree navigation", async () => {
  const reducer = answersTakesReducer(fence);
  const textTurn = {
    role: "user",
    content: [{ type: "text", text: "Use staging." }],
    timestamp: 15,
  };
  const entries: HostEntry[] = [
    { id: "typed", type: "message", message: typedTurn },
    { id: "text", type: "message", message: textTurn },
    {
      id: "take-1",
      type: "custom",
      customType: MESSAGE_TAKEN_ENTRY,
      data: messageTaken("ses_a", takenSend.id, textTurn),
    },
    {
      id: "take-2",
      type: "custom",
      customType: MESSAGE_TAKEN_ENTRY,
      data: messageTaken("ses_a", "same-key-second", textTurn),
    },
    {
      id: "other-session",
      type: "custom",
      customType: MESSAGE_TAKEN_ENTRY,
      data: messageTaken("ses_other", "not-this-session", textTurn),
    },
    {
      id: "local-report",
      type: "custom_message",
      details: {
        localNotice: true,
        dispatchMessageId: "unposted-command",
      },
    },
    {
      id: "attempt",
      type: "custom",
      customType: HANDLED_ATTEMPT_ENTRY,
      data: { message_id: "attempt-only", attempt: 1 },
    },
    { id: "cut-1", type: "custom", timestamp: new Date(TAKE_NOW).toISOString() },
    {
      id: "card",
      type: "custom_message",
      customType: "envoy-message",
      details: { dispatchMessageId: "card-taken" },
    },
    { id: "cut-2", type: "custom", timestamp: new Date(TAKE_NOW + 1).toISOString() },
    { id: "ask", type: "message", message: ask },
  ];
  // The typed turn is on a branch the session left, but a file-scoped take still counts.
  const branch = entries.filter((entry) => entry.id !== "typed");
  const query = {
    session: "ses_a",
    ids: [waitingSend.id, takenSend.id, "same-key-second", "card-taken"],
    messages: [textTurn],
  };
  const restored = resumedAcross(reducer, entries, branch, query, ["cut-1", "cut-2"], TAKE_NOW);
  expect(restored).toEqual(sessionTakes(entries, "ses_a"));
  expect(restored.byMessage.get(messageKey(textTurn))).toEqual(
    new Set([takenSend.id, "same-key-second"])
  );
  expect(restored.taken.has("not-this-session")).toBe(false);
  expect(restored.taken.has("attempt-only")).toBe(false);
  expect(restored.taken.has("unposted-command")).toBe(false);
  const fork = resumedAcross(
    reducer,
    entries,
    branch,
    { ...query, session: "ses_fork" },
    ["cut-1", "cut-2"],
    TAKE_NOW
  );
  expect(fork).toEqual(sessionTakes(entries, "ses_fork"));
  expect(fork.taken.has(takenSend.id)).toBe(false);

  const read = async () => answeredWith(waitingSend, takenSend, threadComment);
  const request = () => ({
    ...requestOf(read, branchOf(ask)),
    takes: (ids: readonly string[], messages: readonly unknown[]) =>
      resumedAcross(
        reducer,
        entries,
        branch,
        { session: "ses_a", ids, messages },
        ["cut-1", "cut-2"],
        TAKE_NOW
      ),
  });
  const carrying = [skill, ask, reply, textTurn];
  expect(await withSessionAnswers(carrying, request())).toEqual([
    ...carrying,
    listOf(listText(waitingSend, threadComment)),
  ]);
  const replied = [...carrying, { ...answer, timestamp: 16 }];
  expect(await withSessionAnswers(replied, request())).toEqual([
    ...replied,
    listOf(listText(waitingSend, takenSend, threadComment)),
  ]);
});

test.each(["ids", "bytes"] as const)(
  "evicted take %s fence instead of proving no take",
  (bound) => {
    const reducer = answersTakesReducer(fence);
    const turn = { role: "user", timestamp: 19 };
    const evicted = bound === "ids" ? "evicted" : "e".repeat(16 * 1024);
    const entries: HostEntry[] = [
      {
        id: "first",
        type: "custom",
        customType: MESSAGE_TAKEN_ENTRY,
        data: messageTaken("ses_a", evicted, turn),
      },
      ...Array.from({ length: bound === "ids" ? 256 : 1 }, (_, index) => ({
        id: `take-${index}`,
        type: "custom",
        customType: MESSAGE_TAKEN_ENTRY,
        data: messageTaken("ses_a", `recent-${index}`),
      })),
      { id: "cut", type: "custom", timestamp: new Date(TAKE_NOW).toISOString() },
    ];
    const query = { session: "ses_a", ids: [evicted], messages: [] };
    expect(() => resumedAcross(reducer, entries, entries, query, ["cut"], TAKE_NOW)).toThrow(Fence);
    expect(() =>
      resumedAcross(
        reducer,
        entries,
        entries,
        {
          ...query,
          ids: [],
          messages: [turn],
        },
        ["cut"],
        TAKE_NOW
      )
    ).toThrow(Fence);
    expect(fullAnswer(reducer, entries, entries, TAKE_NOW, query)).toEqual(
      sessionTakes(entries, "ses_a")
    );
    const stored = storedState(
      reducer,
      entries,
      new Set(entries.map(({ id }) => id)),
      "cut",
      TAKE_NOW
    );
    expect(reducer.validate(stored.state)).toBe(true);
    expect(Buffer.byteLength(JSON.stringify(stored.state), "utf8")).toBeLessThan(32 * 1024);
  }
);

test("unanchored target metadata survives record eviction and a partial resume", async () => {
  const reducer = answersReducer(fence);
  const snapshot = answeredWith(waitingSend, threadComment).snapshot;
  const entries: HostEntry[] = [
    {
      id: "metadata",
      type: "custom",
      customType: ANSWERS_SENT_ENTRY,
      data: { after: "user@999", blocks: [listText(waitingSend, threadComment)], snapshot },
    },
    ...Array.from({ length: 32 }, (_, index) => ({
      id: `record-${index}`,
      type: "custom",
      customType: ANSWERS_SENT_ENTRY,
      data: { after: `user@${100 + index}`, blocks: [LIST] },
    })),
    { id: "cut", type: "custom", timestamp: new Date(TAKE_NOW).toISOString() },
    {
      id: "legacy",
      type: "custom",
      customType: ANSWERS_SENT_ENTRY,
      data: {
        after: messageKey(ask),
        blocks: [listText(waitingSend, threadComment), REPLACES],
        words: sessionAnswersWords([waitingSend, threadComment]),
      },
    },
  ];
  const request = requestOf(async () => failedRead("offline"), noBranch);
  const omitted: LegacyOmission[] = [];
  const restored = await withSessionAnswers([skill, ask, reply], {
    ...request,
    branch: (messages, position, listed) =>
      resumedAcross(reducer, entries, entries, { messages, position, listed }, ["cut"], TAKE_NOW),
    legacyOmitted: (cause) => omitted.push(cause),
  });
  expect(restored).toEqual([skill, ask, reply, sent(sessionAnswersFailureLine("offline"))]);
  expect(omitted).toEqual(["untaken"]);
});

test("a take history load re-reads Stop and takes before recording without another Dispatch read", async () => {
  const loading = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  let needsLoad = true;
  let reads = 0;
  let loads = 0;
  const entries = [...branchOf(ask)()];
  const request = requestOf(
    async () => {
      reads++;
      return answeredWith(waitingSend, takenSend, threadComment);
    },
    () => entries
  );
  const pending = withSessionAnswers([skill, ask], {
    ...request,
    takes: () => {
      if (!needsLoad) return takesOf(waitingSend.id, takenSend.id);
      loads++;
      loading.resolve();
      return release.promise.then(() => {
        needsLoad = false;
        return NO_TAKES; // The completed load's stale answer must not reach the decision.
      });
    },
  });
  try {
    await settled("the take reducer's history load", loading.promise);
    expect(recordedFor(request.session)).toEqual([]);
    entries.push({
      type: "custom",
      customType: STOP_WITHDRAWN_ENTRY,
      data: { messageIds: [takenSend.id] },
    });
  } finally {
    release.resolve();
  }
  expect(await pending).toEqual([skill, ask, listOf(listText(waitingSend, threadComment))]);
  expect([reads, loads]).toEqual([1, 1]);
  expect(recordedFor(request.session)).toHaveLength(1);
});

// Once the host serves another session, the request decides from its first branch read; that read
// holds every target fact, so a fact only an unanchored list gives still reaches the decision.
test("a request whose host moved while its read waited decides from every target fact", async () => {
  const ended: SessionAnswer = { ...waitingSend, command_outcome: "ran" };
  const branch = branchOf(
    ask,
    answersSentEntry(
      { after: "user@999", blocks: [listText(ended)], snapshot: answeredWith(ended).snapshot },
      "s0"
    )
  );
  const read = async () => answeredWith(waitingSend);
  const expected = await withSessionAnswers([skill, ask], requestOf(read, branch));
  expect(expected).toEqual([skill, ask, listOf(listText(waitingSend))]);
  const request = requestOf(read, branch);
  let reads = 0;
  const moved = {
    ...request,
    branch: (...args: Parameters<typeof request.branch>) =>
      reads++ === 0 ? request.branch(...args) : undefined,
  };
  expect(await withSessionAnswers([skill, ask], moved)).toEqual(expected);
  expect(reads).toBe(2);
});

const START = Date.parse("2026-12-01T00:00:00.000Z");
const RESUME = START + 100 * 3_600_000;
const custom = (customType: string, data: unknown) => ({ type: "custom", customType, data });

/** `rows` as a linear branch of entries `m0`, `m1`, … an hour apart. */
function history(rows: readonly Record<string, unknown>[]): HostEntry[] {
  return rows.map((row, index) => ({
    id: `m${index}`,
    parentId: index === 0 ? null : `m${index - 1}`,
    timestamp: new Date(START + index * 3_600_000).toISOString(),
    ...row,
  }));
}

/** A Dispatch message item a list marks targeted, whose command ran where `ended`. */
const targetItem = (id: string, ended: boolean) => ({
  kind: "message",
  id,
  targeted: true,
  ...(ended ? { command_outcome: "ran" } : {}),
});

/** An answers record anchored at `after`, listing `items` (none: a list with no snapshot). */
const answersRecord = (after: string, items?: readonly unknown[], words?: readonly string[]) =>
  custom(ANSWERS_SENT_ENTRY, {
    after,
    blocks: [`${SESSION_ANSWERS_MARKER}\nanswer after ${after.slice(0, 40)}`],
    ...(items === undefined ? {} : { snapshot: { items, options: { now: START }, shown: [] } }),
    ...(words === undefined ? {} : { words }),
  });

/** A Gemini tool call's thought signature, which makes its id kilobytes long. */
const GEMINI_SIGNATURE = "CiQBcsjafE".repeat(640);

/**
 * A long agent branch: each turn a person's message, a reply calling one tool under a Gemini
 * call id, every 40th reply failed, and the call's result; every 6th turn an answers record
 * anchored at the turn's result lists three new targeted messages, the first ended, and one the
 * record five before listed.
 */
function longAnswersBranch(turns: number) {
  let call = "";
  return generatedHistory(7, turns * 4, START, 1_000, (index, _random, at) => {
    const turn = Math.floor(index / 4);
    if (index % 4 === 0) {
      call = `call_${turn}__thought__${GEMINI_SIGNATURE}`;
      return { type: "message", message: { role: "user", timestamp: at, content: `turn ${turn}` } };
    }
    if (index % 4 === 1) {
      return {
        type: "message",
        message: {
          role: "assistant",
          timestamp: at,
          stopReason: turn % 40 === 39 ? "error" : "toolUse",
          content: [{ type: "toolCall", id: call }],
        },
      };
    }
    if (index % 4 === 2) {
      return {
        type: "message",
        message: { role: "toolResult", timestamp: at, toolCallId: call, content: [] },
      };
    }
    if (turn % 6 !== 5) return custom("unrelated", {});
    return answersRecord(
      messageKey({ role: "toolResult", timestamp: at - 1_000, toolCallId: call }),
      [
        targetItem(`target-${turn}-a`, true),
        targetItem(`target-${turn}-b`, false),
        targetItem(`target-${turn}-c`, false),
        targetItem(`target-${turn - 30}-b`, turn % 12 === 11),
      ]
    );
  });
}

/** The state of `reducer` folded on from `stored` over the branch from its cut on. */
function foldedOn<State>(
  reducer: SessionReducer<State, unknown, never>,
  branch: readonly HostEntry[],
  stored: { readonly cut: string; readonly state: unknown }
): State {
  const state = JSON.parse(JSON.stringify(stored.state)) as unknown;
  if (!reducer.validate(state)) throw new Error(`${reducer.id} refuses its stored state`);
  for (const entry of branch.slice(branch.findIndex(({ id }) => id === stored.cut))) {
    reducer.step(state, entry, { onPath: true });
  }
  return state;
}

/** `reducer`'s records at each of `cuts` in turn, each built on the one before. */
function chainedRecord<State>(
  reducer: SessionReducer<State, unknown, never>,
  entries: readonly HostEntry[],
  branch: readonly HostEntry[],
  cuts: readonly string[]
) {
  const onPath = new Set(branch.map(({ id }) => id));
  let stored: { readonly cut: string; readonly state: unknown } | undefined;
  for (const cut of cuts) stored = storedState(reducer, entries, onPath, cut, START, stored);
  if (stored === undefined) throw new Error("a record needs a cut");
  return stored;
}

test("answers on a long branch of Gemini calls equal the full read, from a record built on each previous one", () => {
  const { entries, branch, cuts, now } = longAnswersBranch(750);
  const reducer = answersReducer(fence);
  const tail = branch.slice(branch.findIndex(({ id }) => id === cuts.at(-1)));
  const messages = tail.flatMap((entry) => (entry.type === "message" ? [entry.message] : []));
  const newest = tail.findLast((entry) => entry.customType === ANSWERS_SENT_ENTRY)?.data as {
    snapshot: { items: { id: string }[] };
  };
  const query = { messages, position: true, listed: newest.snapshot.items.map(({ id }) => id) };
  const expected = onWholeBranch(branch, messages, query.listed);
  expect(fullAnswer(reducer, entries, branch, now, query)).toEqual(expected);
  expect(resumedAcross(reducer, entries, branch, query, cuts, now)).toEqual(expected);
  expect(expected.position.at).toBe("last");
  expect(expected.records.length).toBeGreaterThan(5);
  expect(expected.targeted?.some(({ ended }) => ended)).toBe(true);
  expect(expected.targeted?.some(({ ended }) => !ended)).toBe(true);

  const chained = chainedRecord(reducer, entries, branch, cuts);
  const state = chained.state;
  if (!reducer.validate(state)) throw new Error("the answers reducer refuses its record");
  expect(branch.findIndex(({ id }) => id === cuts.at(-1))).toBeGreaterThan(2_000);
  expect(state.droppedAnchors.filter).not.toBe("");
  expect(state.droppedCalls).not.toBe("");
  expect(state.droppedTargets).not.toBe("");
  expect(state.droppedPositions.map(({ role }) => role)).toEqual([
    "assistant",
    "toolResult",
    "user",
  ]);
  const onPath = new Set(branch.map(({ id }) => id));
  expect(reducer.exact).toBeUndefined();
  expect(chained).toEqual(storedState(reducer, entries, onPath, String(cuts.at(-1)), START));
});

test("an answers record stays under one fixed size while its branch grows tenfold", () => {
  const reducer = answersReducer(fence);
  const sizes = [300, 3_000].map((turns) => {
    const { entries, branch, cuts } = longAnswersBranch(turns);
    return Buffer.byteLength(JSON.stringify(chainedRecord(reducer, entries, branch, cuts).state));
  });
  // Three 10,924-character filters, 256 target facts and fixed fields.
  for (const size of sizes) expect(size).toBeLessThan(48 * 1024);
});

test("an answers request message inside the dropped anchors' span fences where their filter may hold it", () => {
  const rows: Record<string, unknown>[] = [];
  for (let index = 0; index < 10; index++) {
    rows.push({ type: "message", message: { role: "user", timestamp: 1_000 + index } });
    rows.push(answersRecord(`user@${1_000 + index}`));
  }
  rows.push(custom("cut", {}), { type: "message", message: { role: "user", timestamp: 2_000 } });
  const entries = history(rows);
  const reducer = answersReducer(fence);
  const inside = { messages: [{ role: "user", timestamp: 1_005 }], position: false };
  expect(() => resumedAcross(reducer, entries, entries, inside, ["m20"], RESUME)).toThrow(Fence);
  expect(fullAnswer(reducer, entries, entries, RESUME, inside).records).toHaveLength(1);
  // A key inside the span the filter does not hold, and a message stamped 0 below it, answer.
  for (const messages of [
    [{ role: "custom", timestamp: 1_005 }],
    [
      { role: "user", timestamp: 0 },
      { role: "user", timestamp: 2_000 },
    ],
  ]) {
    const query = { messages, position: true };
    expect(resumedAcross(reducer, entries, entries, query, ["m20"], RESUME)).toEqual(
      onWholeBranch(entries, messages)
    );
  }
});

test("a copied message keeps its timestamp, so a request holding the copy reaches the anchors' filter", () => {
  const asked = { role: "user", timestamp: 5_000, content: "ask" };
  const reply = { role: "assistant", timestamp: 6_000, stopReason: "stop", content: [] };
  const entries = history([
    { type: "message", message: asked },
    answersRecord(messageKey(asked)),
    custom("cut", {}),
    { type: "message", message: { ...asked } },
    { type: "message", message: reply },
  ]);
  const reducer = answersReducer(fence);
  const query = { messages: [{ role: "user", timestamp: 0 }, { ...asked }, reply], position: true };
  expect(() => resumedAcross(reducer, entries, entries, query, ["m2"], RESUME)).toThrow(Fence);
  const full = fullAnswer(reducer, entries, entries, RESUME, query);
  expect(full).toEqual(onWholeBranch(entries, query.messages));
  expect(full.records).toHaveLength(1);
  expect(full.position.at).toBe("last");
});

test("the legacy scan of every target fences once a target was dropped", () => {
  const reducer = answersReducer(fence);
  const asked = { role: "user", timestamp: 10_000 };
  for (const count of [100, 300]) {
    const lists = Array.from({ length: count }, (_, index) =>
      answersRecord(`user@${index}`, [targetItem(`target-${index}`, index % 2 === 0)])
    );
    for (const words of [
      undefined,
      [JSON.stringify(["message", `target-${count - 1}`, "", "2026-12-01T00:00:00.000Z"])],
    ]) {
      const entries = history([
        ...lists,
        custom("cut", {}),
        { type: "message", message: asked },
        answersRecord(messageKey(asked), undefined, words),
      ]);
      const query = { messages: [asked], position: true, listed: [] };
      const expected = onWholeBranch(entries, query.messages, query.listed);
      expect(fullAnswer(reducer, entries, entries, RESUME, query)).toEqual(expected);
      expect(expected.targeted).toHaveLength(words === undefined ? count : 1);
      const cut = [`m${count}`];
      if (count > 256 && words === undefined) {
        expect(() => resumedAcross(reducer, entries, entries, query, cut, RESUME)).toThrow(Fence);
      } else {
        expect(resumedAcross(reducer, entries, entries, query, cut, RESUME)).toEqual(expected);
      }
    }
  }
});

test("a displaced target mentioned again starts a fresh fact, whose read fences unless it ended", () => {
  const reducer = answersReducer(fence);
  const lists = Array.from({ length: 300 }, (_, index) =>
    answersRecord(`user@${index}`, [targetItem(`target-${index}`, index % 2 === 1)])
  );
  for (const back of [
    undefined,
    { id: "target-1", ended: true },
    { id: "target-1", ended: false },
    { id: "target-299", ended: false },
  ]) {
    const entries = history([
      ...lists,
      custom("cut", {}),
      ...(back === undefined ? [] : [answersRecord("user@400", [targetItem(back.id, back.ended)])]),
      custom("second-cut", {}),
    ]);
    const onPath = new Set(entries.map(({ id }) => id));
    const first = storedState(reducer, entries, onPath, "m300", START);
    const second = `m${entries.length - 1}`;
    const chained = storedState(reducer, entries, onPath, second, START, first);
    expect(JSON.stringify(chained.state)).toBe(
      JSON.stringify(storedState(reducer, entries, onPath, second, START).state)
    );
    const query = { messages: [], position: false, listed: [back?.id ?? "target-299"] };
    const expected = onWholeBranch(entries, [], query.listed);
    expect(fullAnswer(reducer, entries, entries, RESUME, query)).toEqual(expected);
    // target-1 was displaced with its command ended, which a fresh fact that has not ended lacks.
    if (back?.id === "target-1" && !back.ended) {
      expect(() => resumedAcross(reducer, entries, entries, query, ["m300"], RESUME)).toThrow(
        Fence
      );
    } else {
      expect(resumedAcross(reducer, entries, entries, query, ["m300"], RESUME)).toEqual(expected);
    }
  }
  expect(reducer.exact).toBeUndefined();
});

test("a displaced target that comes back without an ended command fences its read until a mention ends it", () => {
  const reducer = answersReducer(fence);
  const entries = history([
    ...Array.from({ length: 300 }, (_, index) =>
      answersRecord(`user@${index}`, [targetItem(`target-${index}`, false)])
    ),
    custom("cut", {}),
    answersRecord("user@400", [targetItem("target-0", false)]),
    custom("second-cut", {}),
    answersRecord("user@401", [targetItem("target-0", true)]),
    custom("third-cut", {}),
    custom("end", {}),
  ]);
  const onPath = new Set(entries.map(({ id }) => id));
  const query = { messages: [], position: false, listed: ["target-0"] };
  const beforeEnded = entries.slice(0, 303);
  expect(() =>
    resumedAcross(reducer, beforeEnded, beforeEnded, query, ["m300", "m302"], RESUME)
  ).toThrow(Fence);
  expect(fullAnswer(reducer, beforeEnded, beforeEnded, RESUME, query)).toEqual(
    onWholeBranch(beforeEnded, [], query.listed)
  );
  expect(onWholeBranch(beforeEnded, [], query.listed).targeted).toEqual([
    { id: "target-0", ended: false },
  ]);
  expect(resumedAcross(reducer, entries, entries, query, ["m300", "m302", "m304"], RESUME)).toEqual(
    onWholeBranch(entries, [], query.listed)
  );
  expect(onWholeBranch(entries, [], query.listed).targeted).toEqual([
    { id: "target-0", ended: true },
  ]);
  let stored: { readonly cut: string; readonly state: unknown } | undefined;
  for (const cut of ["m300", "m302", "m304", "m305"]) {
    stored = storedState(reducer, entries, onPath, cut, START, stored);
    expect(JSON.stringify(stored.state)).toBe(
      JSON.stringify(storedState(reducer, entries, onPath, cut, START).state)
    );
  }
  expect(reducer.exact).toBeUndefined();
});

test("a target mentioned again between each of 300 others is never displaced, and its read loads no history", () => {
  const reducer = answersReducer(fence);
  const entries = history([
    answersRecord("user@0", [targetItem("in-use", false)]),
    ...Array.from({ length: 300 }, (_, index) =>
      answersRecord(`user@${index + 1}`, [
        targetItem(`other-${index}`, index % 2 === 0),
        targetItem("in-use", false),
      ])
    ),
  ]);
  const onPath = new Set(entries.map(({ id }) => id));
  const query = { messages: [], position: false, listed: ["in-use"] };
  let stored: { readonly cut: string; readonly state: unknown } | undefined;
  for (let place = 20; place < entries.length; place += 20) {
    stored = storedState(reducer, entries, onPath, `m${place}`, START, stored);
    const state = stored.state;
    if (!reducer.validate(state)) throw new Error("the answers reducer refuses its record");
    expect(state.targeted.some(({ id }) => id === "in-use")).toBe(true);
    expect(mayHaveDropped(state.droppedTargets, "in-use")).toBe(false);
    expect(reducer.read(foldedOn(reducer, entries, stored), RESUME, query)).toEqual(
      onWholeBranch(entries, [], query.listed)
    );
  }
  const state = stored?.state;
  if (!reducer.validate(state)) throw new Error("the answers reducer refuses its record");
  expect(mayHaveDropped(state.droppedTargets, "other-0")).toBe(true);
});

/**
 * A session past 256 target facts: 300 answers records, each listing a person's targeted message,
 * and one listing the waiting Send with its command ended, first or last; then a cut, the
 * request's messages, which name none of the records' anchors, and `after`.
 */
function displacedTargetsBranch(
  endedFirst: boolean,
  after: readonly Record<string, unknown>[] = []
): HostEntry[] {
  const ended = answersRecord("user@20000", [{ ...waitingSend, command_outcome: "ran" }]);
  const lists = Array.from({ length: 300 }, (_, index) =>
    answersRecord(`user@${10_000 + index}`, [targetItem(`old-${index}`, index % 2 === 0)])
  );
  return history([
    ...(endedFirst ? [ended, ...lists] : [...lists, ended]),
    custom("cut", {}),
    { type: "message", message: skill },
    { type: "message", message: ask },
    ...after,
  ]);
}

test("a resumed session past 256 target facts decides its first request as a full read without loading its history", async () => {
  const reducer = answersReducer(fence);
  const entries = displacedTargetsBranch(false);
  const read = async () => answeredWith(waitingSend, takenSend, threadComment);
  const expected = await withSessionAnswers(
    [skill, ask],
    requestOf(read, () => entries)
  );
  expect(expected).toEqual([skill, ask, listOf(listText(waitingSend, threadComment))]);
  let loads = 0;
  const resumed = await withSessionAnswers([skill, ask], {
    ...requestOf(read, noBranch),
    // As `readHistory` does: a read the record cannot answer loads every entry and reads again.
    branch: (messages, position, listed) => {
      const query = { messages, position, listed };
      try {
        return resumedAcross(reducer, entries, entries, query, ["m301"], RESUME);
      } catch (error) {
        if (!(error instanceof Fence)) throw error;
        loads += 1;
        return fullAnswer(reducer, entries, entries, RESUME, query);
      }
    },
  });
  expect(resumed).toEqual(expected);
  expect(loads).toBe(0);
});

// Once the host serves another session, the left session's history cannot be loaded, and the kept
// facts lack the waiting Send's displaced ended command, which a full first read gives.
test("a resumed session past 256 target facts whose host left during the read carries no list built from its kept facts", async () => {
  const reducer = answersReducer(fence);
  const entries = displacedTargetsBranch(true);
  const read = async () => answeredWith(waitingSend, takenSend, threadComment);
  const fullRequest = requestOf(read, () => entries);
  let fullReads = 0;
  expect(
    await withSessionAnswers([skill, ask], {
      ...fullRequest,
      branch: (...args) => (fullReads++ === 0 ? fullRequest.branch(...args) : undefined),
    })
  ).toEqual([skill, ask, listOf(listText(waitingSend, threadComment))]);
  for (const carried of [
    [skill, ask],
    [skill, ask, listOf(listText(waitingSend, threadComment))],
  ]) {
    const request = requestOf(read, noBranch);
    let reads = 0;
    const left = await withSessionAnswers(carried, {
      ...request,
      legacySnapshot: async () => answeredWith(waitingSend, takenSend, threadComment).snapshot,
      branch: (messages, position, listed) =>
        reads++ === 0
          ? resumedAcross(
              reducer,
              entries,
              entries,
              { messages, position, listed },
              ["m301"],
              RESUME
            )
          : undefined,
    });
    // An older copy's list ends the second request; this copy cannot check it either.
    expect(left).toEqual(carried.length === 2 ? undefined : [skill, ask]);
    expect(reads).toBe(2);
    expect(recordedFor(request.session)).toEqual([]);
  }
});

// An older Dispatch marks no target, so neither the read nor the older copy's list holds one. With
// no local cache of that list, its decision begins again after the cache read, by when the host
// has left; it still knows the first read was incomplete.
test("a resumed session past 256 target facts whose host left while an older copy's list missed the cache carries no list", async () => {
  const reducer = answersReducer(fence);
  const entries = displacedTargetsBranch(true);
  const unmarked: SessionAnswer = {
    ...ITEM,
    id: waitingSend.id,
    at: waitingSend.at,
    text: waitingSend.text,
  };
  const request = requestOf(async () => answeredWith(unmarked), noBranch);
  let reads = 0;
  const left = await withSessionAnswers([skill, ask, sent(listText(unmarked))], {
    ...request,
    branch: (messages, position, listed) =>
      reads++ === 0
        ? resumedAcross(reducer, entries, entries, { messages, position, listed }, ["m301"], RESUME)
        : undefined,
  });
  expect(left).toEqual([skill, ask]);
  expect(reads).toBe(2);
  expect(recordedFor(request.session)).toEqual([]);
});

/**
 * The session `ses_a` of `stored` as Oh My Pi holds it while a request of it waits, and then
 * leaves it. Its manager serves `ses_a` until `leave` moves it to `ses_b` and records that it left
 * `ses_a` at `ses_a.jsonl` (`getLeftSessions`), or, with `recordLate`, records that only two
 * promise turns after the first look at the record, as a resume does. `write` lands an entry in the
 * session and its file at once, as file storage appends; `queue` lands it in the session and holds
 * it from the file until the store's `drain`, as an indexed store queues a publish. With
 * `unwritten`, the session's file was never written, as before Oh My Pi's first assistant message:
 * the leave is still recorded under its path; with `file`, the file holds those records instead of
 * a header and the session's entries. The reader gives that file's records, the header
 * first, once `loading` settles, and no records for a path with no file, as Oh My Pi's load does;
 * it resolves the leaf as Oh My Pi's `resolveSessionLeafId` does: the last entry, or the leaf that
 * entry restores. Its `SessionManager.historyFallbacks` is the host's count of whole reads by
 * reason (`fallbacks`).
 */
function leftSessionHost(
  stored: readonly HostEntry[],
  options: {
    readonly recordLate?: boolean;
    readonly loading?: Promise<void>;
    readonly unwritten?: boolean;
    readonly file?: readonly unknown[];
  } = {}
) {
  let id = "ses_a";
  let loads = 0;
  let recording = false;
  const entries = [...stored];
  const file: unknown[] = [...(options.file ?? [{ type: "session", id: "ses_a" }, ...stored])];
  const queued: unknown[] = [];
  const left: { id: string; file: string }[] = [];
  const record = () => {
    left.push({ id: "ses_a", file: "ses_a.jsonl" });
  };
  const manager: LeftSessionManager = {
    getLeftSessions: () => {
      if (options.recordLate === true && id !== "ses_a" && !recording) {
        recording = true;
        queueMicrotask(() => queueMicrotask(record));
      }
      return left;
    },
    getStorage: () => ({
      drain: async () => {
        file.push(...queued.splice(0));
      },
    }),
  };
  const reader: TranscriptReader = {
    loadEntriesFromFile: async (path) => {
      loads += 1;
      await options.loading;
      return path === "ses_a.jsonl" && options.unwritten !== true ? structuredClone(file) : [];
    },
    migrateToCurrentVersion: () => false,
    applyToolResultPrunes: () => false,
    applyEntryPatches: () => false,
    resolveSessionLeafId: (body) => {
      const last = body.at(-1) as HostEntry | undefined;
      if (last === undefined) return null;
      return typeof last.activeLeafId === "string" ? last.activeLeafId : String(last.id);
    },
    SessionManager: { historyFallbacks: {} },
  };
  const landed = (row: Record<string, unknown>): HostEntry => {
    const entry = {
      id: `m${entries.length}`,
      parentId: entries.at(-1)?.id ?? null,
      timestamp: new Date(START + entries.length * 3_600_000).toISOString(),
      ...row,
    };
    entries.push(entry);
    return entry;
  };
  return {
    manager,
    reader,
    entries,
    getSessionId: () => id,
    write: (row: Record<string, unknown>) => {
      file.push(landed(row));
    },
    queue: (row: Record<string, unknown>) => {
      queued.push(landed(row));
    },
    leave: () => {
      id = "ses_b";
      if (options.recordLate !== true) record();
    },
    loads: () => loads,
    fallbacks: () => ({ ...reader.SessionManager.historyFallbacks }),
  };
}

type LeftSessionHost = ReturnType<typeof leftSessionHost>;

/** The read of `ses_a`'s stored transcript a request of it on `host` makes once the host left. */
function leftRead(host: LeftSessionHost, failures: unknown[] = []): LeftSessionRead {
  return new LeftSessionRead({
    manager: host.manager,
    id: "ses_a",
    answers: answersReducer(fence),
    takes: answersTakesReducer(fence),
    reader: host.reader,
    failed: (error) => {
      failures.push(error);
    },
  });
}

/** A request of `ses_a` on `host` whose reads read the session while the host serves it, and its
 *  stored transcript through `left` once the host has left, as the extension's `answersTakes`
 *  does: no take where nothing read it. */
function leftRequest(
  host: LeftSessionHost,
  read: () => Promise<CarriedAnswers | undefined>,
  left: LeftSessionRead | undefined
): SessionAnswersRequest {
  return {
    ...requestOf(read, noBranch, host.manager),
    ...(left === undefined ? {} : { left }),
    branch: (messages, _position, listed) =>
      host.getSessionId() === "ses_a" ? onWholeBranch(host.entries, messages, listed) : undefined,
    takes: (ids, messages) => {
      if (host.getSessionId() === "ses_a") return sessionTakes(host.entries, "ses_a");
      const takes = left?.takes({ session: "ses_a", ids, messages });
      return takes instanceof Promise
        ? takes.then((taken) => taken ?? NO_TAKES)
        : (takes ?? NO_TAKES);
    },
  };
}

/** The decision of a request that reads `branch` and every take of `entries`, as a full read does. */
function fullDecision(
  carried: CarriedAnswers,
  branch: readonly HostEntry[],
  entries: readonly HostEntry[] = branch
): Promise<unknown[] | undefined> {
  return withSessionAnswers([skill, ask], {
    ...requestOf(
      async () => carried,
      () => branch
    ),
    takes: () => sessionTakes(entries, "ses_a"),
  });
}

// The host leaves while the read waits, after the request's first read gave the kept target facts
// alone. The session's stored transcript gives the waiting Send's displaced ended command and the
// take of the other Send, as a full read does.
test("a resumed session past 256 target facts whose host left during the read decides from its stored transcript as a full read does", async () => {
  const reducer = answersReducer(fence);
  const entries = displacedTargetsBranch(true, [
    custom(MESSAGE_TAKEN_ENTRY, messageTaken("ses_a", takenSend.id)),
  ]);
  const carried = answeredWith(waitingSend, takenSend, threadComment);
  const expected = await fullDecision(carried, entries);
  expect(expected).toEqual([skill, ask, listOf(listText(waitingSend, takenSend, threadComment))]);
  for (const reads of [true, false]) {
    const host = leftSessionHost(entries);
    const read = Promise.withResolvers<CarriedAnswers | undefined>();
    const deciding = withSessionAnswers([skill, ask], {
      ...leftRequest(host, () => read.promise, reads ? leftRead(host) : undefined),
      branch: (messages, position, listed) =>
        host.getSessionId() === "ses_a"
          ? resumedAcross(
              reducer,
              entries,
              entries,
              { messages, position, listed },
              ["m301"],
              RESUME
            )
          : undefined,
    });
    host.leave();
    read.resolve(carried);
    // With nothing read of the session it left, the request is left unchanged.
    expect(await deciding).toEqual(reads ? expected : undefined);
    expect(host.loads()).toBe(reads ? 1 : 0);
  }
});

// The session goes on while a request of it waits: the extension records a take and a Stop
// withdrawal in it before the host moves. File storage writes each at once; an indexed store
// queues it until its drain. The request reads both in the stored transcript, as a full read does.
test("a take and a Stop withdrawal written after a request began reach it once the host has left, from file or indexed storage", async () => {
  const carried = answeredWith(waitingSend, takenSend, threadComment);
  for (const storage of ["file", "indexed"] as const) {
    const host = leftSessionHost(
      history([
        { type: "message", message: skill },
        { type: "message", message: ask },
        custom(MESSAGE_TAKEN_ENTRY, messageTaken("ses_a", waitingSend.id)),
      ])
    );
    const read = Promise.withResolvers<CarriedAnswers | undefined>();
    const deciding = withSessionAnswers(
      [skill, ask],
      leftRequest(host, () => read.promise, leftRead(host))
    );
    for (const row of [
      custom(MESSAGE_TAKEN_ENTRY, messageTaken("ses_a", takenSend.id)),
      custom(STOP_WITHDRAWN_ENTRY, { turnId: "turn", messageIds: [waitingSend.id], at: 0 }),
    ]) {
      if (storage === "file") host.write(row);
      else host.queue(row);
    }
    host.leave();
    const expected = await fullDecision(carried, host.entries);
    expect(expected).toEqual([skill, ask, listOf(listText(takenSend, threadComment))]);
    read.resolve(carried);
    expect(await deciding).toEqual(expected);
  }
});

// A card the host was handed before it left persists while the request waits: before the move it
// lands in the session and its file, after it in the session the host moved to. The request
// decides as the left session's stored transcript reads, with the card's take or without it. The
// card comes after the request's last message, so the request's own first read gives its place.
test("a card the host persists while a request waits proves its take only where it landed in the session the host left", async () => {
  const card = {
    type: "custom_message",
    customType: "envoy-message",
    content: "envoy:\n  message: Keep the old name.",
    display: true,
    details: { dispatchMessageId: takenSend.id },
  };
  const carried = answeredWith(waitingSend, takenSend, threadComment);
  for (const beforeMove of [true, false]) {
    const host = leftSessionHost(
      history([
        { type: "message", message: skill },
        { type: "message", message: ask },
      ])
    );
    const read = Promise.withResolvers<CarriedAnswers | undefined>();
    const deciding = withSessionAnswers(
      [skill, ask],
      leftRequest(host, () => read.promise, leftRead(host))
    );
    if (beforeMove) host.write(card);
    host.leave();
    expect(sessionTakes(host.entries, "ses_a").taken.has(takenSend.id)).toBe(beforeMove);
    read.resolve(carried);
    expect(await deciding).toEqual([
      skill,
      ask,
      listOf(beforeMove ? listText(takenSend, threadComment) : listText(threadComment)),
    ]);
  }
});

// A request waits while the host leaves; another of the same session starts after the move, while
// the first reads the stored transcript. Each reads it once, and both decide as a full read does.
test("a request that starts while another reads the stored transcript of the session the host left decides from it too", async () => {
  const loading = Promise.withResolvers<void>();
  const host = leftSessionHost(
    history([
      { type: "message", message: skill },
      { type: "message", message: ask },
      custom(MESSAGE_TAKEN_ENTRY, messageTaken("ses_a", takenSend.id)),
    ]),
    { loading: loading.promise }
  );
  const carried = answeredWith(waitingSend, takenSend, threadComment);
  const expected = await fullDecision(carried, host.entries);
  expect(expected).toEqual([skill, ask, listOf(listText(takenSend, threadComment))]);
  const first = Promise.withResolvers<CarriedAnswers | undefined>();
  const firstDecision = withSessionAnswers(
    [skill, ask],
    leftRequest(host, () => first.promise, leftRead(host))
  );
  host.leave();
  first.resolve(carried);
  while (host.loads() === 0) await Promise.resolve();
  const secondDecision = withSessionAnswers(
    [skill, ask],
    leftRequest(host, async () => carried, leftRead(host))
  );
  while (host.loads() === 1) await Promise.resolve();
  loading.resolve();
  expect(await firstDecision).toEqual(expected);
  expect(await secondDecision).toEqual(expected);
  expect(host.loads()).toBe(2);
});

// A resume records the session it left a few promise turns after the manager names the session it
// moved to; the request looks at the record again after one turn of the event loop.
test("a request whose host resumed another session reads the left session once the manager records it", async () => {
  const host = leftSessionHost(
    history([
      { type: "message", message: skill },
      { type: "message", message: ask },
      custom(MESSAGE_TAKEN_ENTRY, messageTaken("ses_a", takenSend.id)),
    ]),
    { recordLate: true }
  );
  const carried = answeredWith(waitingSend, takenSend, threadComment);
  const read = Promise.withResolvers<CarriedAnswers | undefined>();
  const deciding = withSessionAnswers(
    [skill, ask],
    leftRequest(host, () => read.promise, leftRead(host))
  );
  host.leave();
  read.resolve(carried);
  expect(await deciding).toEqual(await fullDecision(carried, host.entries));
  expect(host.loads()).toBe(1);
});

// The stored transcript holds an abandoned branch with a Stop withdrawal of the taken Send, and
// its last entry, appended under that branch, restores the leaf of the other, as Oh My Pi's late
// usage records do. The request reads the branch to the leaf a resume opens at; takes count on
// every branch.
test("a request reads the left session's branch to the leaf a resume of it opens at", async () => {
  const entries: HostEntry[] = [
    { id: "m0", parentId: null, type: "message", message: skill },
    { id: "m1", parentId: "m0", type: "message", message: ask },
    {
      id: "m2",
      parentId: "m1",
      ...custom(MESSAGE_TAKEN_ENTRY, messageTaken("ses_a", takenSend.id)),
    },
    {
      id: "x3",
      parentId: "m2",
      ...custom(STOP_WITHDRAWN_ENTRY, { turnId: "turn", messageIds: [takenSend.id], at: 0 }),
    },
    { id: "m4", parentId: "m2", ...custom("note", {}) },
    { id: "u5", parentId: "x3", activeLeafId: "m4", ...custom("late-usage", {}) },
  ];
  const branch = entries.filter(({ id }) => ["m0", "m1", "m2", "m4"].includes(String(id)));
  const carried = answeredWith(waitingSend, takenSend, threadComment);
  const expected = await fullDecision(carried, branch, entries);
  expect(expected).toEqual([skill, ask, listOf(listText(takenSend, threadComment))]);
  expect(await fullDecision(carried, entries.slice(0, 4))).toEqual([
    skill,
    ask,
    listOf(listText(threadComment)),
  ]);
  const host = leftSessionHost(entries);
  const read = Promise.withResolvers<CarriedAnswers | undefined>();
  const deciding = withSessionAnswers([skill, ask], {
    ...leftRequest(host, () => read.promise, leftRead(host)),
    branch: (messages, _position, listed) =>
      host.getSessionId() === "ses_a" ? onWholeBranch(branch, messages, listed) : undefined,
  });
  host.leave();
  read.resolve(carried);
  expect(await deciding).toEqual(expected);
});

/** A message an older Dispatch lists without `targeted`, so no take filters it out. */
const plainSend: SessionAnswer = {
  ...ITEM,
  id: "message-plain",
  at: "2026-10-27T11:15:00.000Z",
  text: "Plain note.",
};
/** The host's whole reads by reason under which a read of a left session's transcript counts. */
const LEFT_READ =
  "read pi-envoy.answers and pi-envoy.answers-takes (a request whose host left the session: its stored transcript)";
/** The reason a store that fails to give that transcript counts under. */
const LEFT_UNREADABLE =
  "read pi-envoy.answers and pi-envoy.answers-takes (a request whose host left the session: its stored transcript could not be read)";
/** The reason a transcript the store gave but the request failed to fold counts under. */
const LEFT_FOLD_FAILED =
  "read pi-envoy.answers and pi-envoy.answers-takes (a request whose host left the session: its stored transcript failed to fold)";
const stopOf = (id: string) =>
  custom(STOP_WITHDRAWN_ENTRY, { turnId: "turn", messageIds: [id], at: 0 });

/** `host`'s read of `ses_a` through a store whose `drain` or load throws. */
function failingLeftRead(
  host: LeftSessionHost,
  failing: "drain" | "load",
  failures: unknown[]
): LeftSessionRead {
  return leftRead(
    {
      ...host,
      manager:
        failing === "drain"
          ? {
              ...host.manager,
              getStorage: () => ({
                drain: async () => {
                  throw new Error("drain refused");
                },
              }),
            }
          : host.manager,
      reader:
        failing === "load"
          ? {
              ...host.reader,
              loadEntriesFromFile: async () => {
                throw new Error("load refused");
              },
            }
          : host.reader,
    },
    failures
  );
}

// The left session's store fails to give its transcript, its drain or its load throwing, after the
// session wrote a Stop the request's first read did not hold. The request carries no list, as
// after an incomplete first read, reports the failure, and counts it under a reason of its own.
test("a stored transcript its store fails to give leaves the request unchanged", async () => {
  const carried = answeredWith(plainSend, threadComment);
  for (const failing of ["drain", "load"] as const) {
    const host = leftSessionHost(
      history([
        { type: "message", message: skill },
        { type: "message", message: ask },
      ])
    );
    const failures: unknown[] = [];
    const left = failingLeftRead(host, failing, failures);
    const read = Promise.withResolvers<CarriedAnswers | undefined>();
    const deciding = withSessionAnswers(
      [skill, ask],
      leftRequest(host, () => read.promise, left)
    );
    host.write(stopOf(plainSend.id));
    expect(await fullDecision(carried, host.entries)).toEqual([
      skill,
      ask,
      listOf(listText(threadComment)),
    ]);
    host.leave();
    read.resolve(carried);
    expect(await deciding).toBeUndefined();
    expect(left.unreadable).toBe(true);
    expect(failures.map((error) => (error as Error).message)).toEqual([`${failing} refused`]);
    expect(host.fallbacks()).toEqual({ [LEFT_UNREADABLE]: 1 });
  }
});

// A transcript the store gave whose fold throws, which only a defect does: the request decides
// from its first read, reports the failure, and counts it under a reason of its own besides the
// read, which a check that reads the counts fails on.
test("a stored transcript the request fails to fold is reported and counted under a reason of its own", async () => {
  const carried = answeredWith(plainSend, threadComment);
  const host = leftSessionHost(
    history([
      { type: "message", message: skill },
      { type: "message", message: ask },
    ])
  );
  const failures: unknown[] = [];
  const left = leftRead(
    {
      ...host,
      reader: {
        ...host.reader,
        migrateToCurrentVersion: () => {
          throw new Error("fold refused");
        },
      },
    },
    failures
  );
  const read = Promise.withResolvers<CarriedAnswers | undefined>();
  const deciding = withSessionAnswers(
    [skill, ask],
    leftRequest(host, () => read.promise, left)
  );
  host.leave();
  read.resolve(carried);
  expect(await deciding).toEqual(await fullDecision(carried, host.entries));
  expect(left.unreadable).toBe(false);
  expect(failures.map((error) => (error as Error).message)).toEqual(["fold refused"]);
  expect(host.fallbacks()).toEqual({ [LEFT_READ]: 1, [LEFT_FOLD_FAILED]: 1 });
});

// The same for a request an older copy of this extension placed its list in: the message an older
// Dispatch lists without `targeted` passes take filtering, so a decision from the first read, which
// lacks the later Stop, would show it.
test("a request with an older copy's list whose left transcript its store fails to give carries no list", async () => {
  const host = leftSessionHost(
    history([
      { type: "message", message: skill },
      { type: "message", message: ask },
    ])
  );
  const failures: unknown[] = [];
  const left = failingLeftRead(host, "load", failures);
  const cache = Promise.withResolvers<CarriedAnswers["snapshot"]>();
  const deciding = withSessionAnswers([skill, ask, sent(listText(plainSend, threadComment))], {
    ...leftRequest(host, async () => undefined, left),
    legacySnapshot: () => cache.promise,
  });
  host.write(stopOf(plainSend.id));
  host.leave();
  cache.resolve(answeredWith(plainSend, threadComment).snapshot);
  expect(await deciding).toEqual([skill, ask]);
  expect(left.unreadable).toBe(true);
  expect(failures.map((error) => (error as Error).message)).toEqual(["load refused"]);
  expect(host.fallbacks()).toEqual({ [LEFT_UNREADABLE]: 1 });
});

// A request with an older copy's list starts after the host left, so its first read already reads
// the left session's transcript, which its store fails to give: the request goes without that list
// too, and is otherwise unchanged.
test("a request with an older copy's list that starts after the host left and whose left transcript its store fails to give carries no list", async () => {
  for (const failing of ["drain", "load"] as const) {
    const host = leftSessionHost(
      history([
        { type: "message", message: skill },
        { type: "message", message: ask },
      ])
    );
    host.leave();
    const failures: unknown[] = [];
    const left = failingLeftRead(host, failing, failures);
    const deciding = withSessionAnswers([skill, ask, sent(listText(plainSend, threadComment))], {
      ...leftRequest(host, async () => undefined, left),
      legacySnapshot: async () => answeredWith(plainSend, threadComment).snapshot,
    });
    expect(await deciding).toEqual([skill, ask]);
    expect(left.unreadable).toBe(true);
    expect(failures.map((error) => (error as Error).message)).toEqual([`${failing} refused`]);
    expect(host.fallbacks()).toEqual({ [LEFT_UNREADABLE]: 1 });
  }
});

// The same failure leaves a person's own last message quoting the list's marker where it is, and
// another handler's message stamped 0 that is no list: only a list an older copy stamped 0 is
// dropped.
test("a last message that is no older copy's list stays when the left transcript's store fails to give it", async () => {
  for (const failing of ["drain", "load"] as const) {
    for (const last of [
      { ...olderList, timestamp: 7 },
      sent("Legion runtime: your open records"),
    ]) {
      const host = leftSessionHost(
        history([
          { type: "message", message: skill },
          { type: "message", message: ask },
        ])
      );
      host.leave();
      const left = failingLeftRead(host, failing, []);
      const deciding = withSessionAnswers(
        [skill, ask, last],
        leftRequest(host, async () => undefined, left)
      );
      expect(await deciding).toBeUndefined();
      expect(left.unreadable).toBe(true);
    }
  }
});

// A transcript the store gives is read however little it holds, a header and no answers record or
// its header alone: it folds as the session's every entry, counted as the read of a transcript.
test("a stored transcript the store gives is folded however little it holds", async () => {
  const carried = answeredWith(plainSend, threadComment);
  const header = { type: "session", id: "ses_a" };
  for (const file of [
    [header, { type: "message", id: "m0", parentId: null, message: skill }],
    [header],
  ]) {
    const host = leftSessionHost(
      history([
        { type: "message", message: skill },
        { type: "message", message: ask },
        stopOf(plainSend.id),
      ]),
      { file }
    );
    const failures: unknown[] = [];
    const left = leftRead(host, failures);
    const read = Promise.withResolvers<CarriedAnswers | undefined>();
    const deciding = withSessionAnswers(
      [skill, ask],
      leftRequest(host, () => read.promise, left)
    );
    host.leave();
    read.resolve(carried);
    // The file holds no Stop, so the message the session withdrew in memory alone is shown.
    expect(await deciding).toEqual([skill, ask, listOf(listText(plainSend, threadComment))]);
    expect(left.unreadable).toBe(false);
    expect(failures).toEqual([]);
    expect(host.fallbacks()).toEqual({ [LEFT_READ]: 1 });
  }
});

// The read of a left session's stored transcript is a whole read past the reducers' bound: it
// counts once per request in the host's whole reads by reason, however often the request reads
// it, and a request whose host stayed reads and counts nothing.
test("a request whose host left counts one whole read past the bound, and one whose host stayed counts none", async () => {
  const reason = LEFT_READ;
  const entries = history([
    { type: "message", message: skill },
    { type: "message", message: ask },
    custom(MESSAGE_TAKEN_ENTRY, messageTaken("ses_a", takenSend.id)),
  ]);
  const carried = answeredWith(waitingSend, takenSend, threadComment);
  const expected = await fullDecision(carried, entries);
  expect(expected).toEqual([skill, ask, listOf(listText(takenSend, threadComment))]);
  const stayed = leftSessionHost(entries);
  expect(
    await withSessionAnswers(
      [skill, ask],
      leftRequest(stayed, async () => carried, leftRead(stayed))
    )
  ).toEqual(expected);
  expect(stayed.fallbacks()).toEqual({});
  const host = leftSessionHost(entries);
  const read = Promise.withResolvers<CarriedAnswers | undefined>();
  const deciding = withSessionAnswers(
    [skill, ask],
    leftRequest(host, () => read.promise, leftRead(host))
  );
  host.leave();
  read.resolve(carried);
  expect(await deciding).toEqual(expected);
  expect(host.fallbacks()).toEqual({ [reason]: 1 });
  // A request that starts after the move reads the left session from its first read: one more.
  expect(
    await withSessionAnswers(
      [skill, ask],
      leftRequest(host, async () => carried, leftRead(host))
    )
  ).toEqual(expected);
  expect(host.fallbacks()).toEqual({ [reason]: 2 });
  expect(host.loads()).toBe(2);
});

// The host leaves a session during its first request, before it wrote the session's file: the
// leave is recorded under the file's path, whose load gives nothing. Nothing reads the left
// session, so the request decides from its first read, which held the session's Stop withdrawal;
// no whole read is counted and no failure reported.
test("a request whose host left before the session's file was written decides from its first read", async () => {
  const host = leftSessionHost(
    history([
      { type: "message", message: skill },
      { type: "message", message: ask },
      stopOf(plainSend.id),
    ]),
    { unwritten: true }
  );
  const failures: unknown[] = [];
  const carried = answeredWith(plainSend, threadComment);
  expect(await fullDecision(carried, host.entries)).toEqual([
    skill,
    ask,
    listOf(listText(threadComment)),
  ]);
  const read = Promise.withResolvers<CarriedAnswers | undefined>();
  const deciding = withSessionAnswers(
    [skill, ask],
    leftRequest(host, () => read.promise, leftRead(host, failures))
  );
  host.leave();
  read.resolve(carried);
  expect(await deciding).toEqual([skill, ask, listOf(listText(threadComment))]);
  expect(host.loads()).toBe(1);
  expect(host.fallbacks()).toEqual({});
  expect(failures).toEqual([]);
});

test("answers records built each on the one before equal those built from every entry across displaced targets, returns and ended mentions, and each read answers as the full read, fences, or gives the kept facts marked incomplete", () => {
  const reducer = answersReducer(fence);
  let answered = 0;
  let fenced = 0;
  for (let seed = 1; seed <= 3; seed++) {
    const { entries, branch } = generatedHistory(seed, 2_400, START, 1_000, (index, random, at) => {
      if (index % 4 === 0) {
        return { type: "message", message: { role: "user", timestamp: at, content: `${index}` } };
      }
      if (random(2) === 0) return custom("unrelated", {});
      // Two new targets, and one an earlier record may have named: kept, displaced or never met.
      const earlier = `target-${Math.max(0, index - 1 - random(1_600))}-${random(2) === 0 ? "a" : "b"}`;
      return answersRecord(`user@${at - 1_000}`, [
        targetItem(`target-${index}-a`, random(2) === 0),
        targetItem(`target-${index}-b`, false),
        targetItem(earlier, random(3) === 0),
      ]);
    });
    const onPath = new Set(branch.map(({ id }) => id));
    let stored: { readonly cut: string; readonly state: unknown } | undefined;
    // `full` is the fold of every entry before the cut from `init()`, never bounded, stepped on
    // from the cut before rather than folded again from the root; `unbounded` is that fold at the
    // cut before, through JSON, from which `storedState` builds the record of every entry.
    const full = reducer.init();
    let folded = 0;
    let unbounded: { readonly cut: string; readonly state: unknown } | undefined;
    for (const cut of branch.filter((_, place) => place > 0 && place % 150 === 0)) {
      const id = String(cut.id);
      const end = branch.indexOf(cut);
      const prefix = branch.slice(0, end);
      for (const entry of branch.slice(folded, end)) reducer.step(full, entry, { onPath: true });
      folded = end;
      if (stored !== undefined) {
        const state = foldedOn(reducer, prefix, stored);
        const every = { messages: [], position: false, listed: "every" as const };
        const wholeEvery = onWholeBranch(prefix, [], "every");
        expect(reducer.read(full, START, every)).toEqual(wholeEvery);
        const { targeted: all = [], ...whole } = wholeEvery;
        // The targets of the entries just before the cut, and of some the window displaced.
        const at = entries.indexOf(cut);
        const named = [
          ...Array.from({ length: 12 }, (_, back) => at - 1 - back),
          ...Array.from({ length: 4 }, (_, back) => at - 300 - 97 * back),
        ].flatMap((index) => [`target-${index}-a`, `target-${index}-b`]);
        for (const target of named) {
          const query = { messages: [], position: false, listed: [target] };
          const facts = all.filter((fact) => fact.id === target);
          const expected = facts.length === 0 ? whole : { ...whole, targeted: facts };
          expect(reducer.read(full, START, query)).toEqual(expected);
          try {
            expect(reducer.read(state, START, query)).toEqual(expected);
            answered += 1;
          } catch (error) {
            if (!(error instanceof Fence)) throw error;
            fenced += 1;
          }
        }
        // A first read of every fact never fences: past a displacement it gives the kept facts,
        // each the full read's fact unless the filter may hold its id.
        const { targeted: kept = [], incomplete, ...rest } = reducer.read(state, START, every);
        expect(rest).toEqual(whole);
        expect(incomplete).toBe(state.droppedTargets === "" ? undefined : true);
        if (incomplete === undefined) expect(kept).toEqual(all);
        const ended = new Map(all.map((fact) => [fact.id, fact.ended]));
        expect(
          kept.filter(
            (fact) =>
              !mayHaveDropped(state.droppedTargets, fact.id) && ended.get(fact.id) !== fact.ended
          )
        ).toEqual([]);
      }
      const fresh = storedState(reducer, entries, onPath, id, START, unbounded);
      stored = storedState(reducer, entries, onPath, id, START, stored);
      expect(JSON.stringify(stored.state)).toBe(JSON.stringify(fresh.state));
      unbounded = { cut: id, state: JSON.parse(JSON.stringify(full)) };
    }
  }
  expect(reducer.exact).toBeUndefined();
  expect(answered).toBeGreaterThan(0);
  expect(fenced).toBeGreaterThan(0);
});

test("Stop ids past their bound fence every read, and a record built on the previous one equals the full build", () => {
  const reducer = answersReducer(fence);
  const ids = Array.from({ length: 300 }, (_, index) => `withdrawn-${index}`);
  const entries = history([
    custom(STOP_WITHDRAWN_ENTRY, { messageIds: ids }),
    custom("cut", {}),
    // Deliveries bring the outstanding ids back under 256 after the record dropped them.
    ...ids.slice(0, 100).map((tag, index) => ({
      type: "message",
      message: { role: "user", tag, timestamp: index + 1 },
    })),
    custom("second-cut", {}),
  ]);
  const onPath = new Set(entries.map(({ id }) => id));
  const first = storedState(reducer, entries, onPath, "m1", START);
  const chained = storedState(reducer, entries, onPath, "m102", START, first);
  expect(reducer.exact).toBeUndefined();
  expect(chained).toEqual(storedState(reducer, entries, onPath, "m102", START));
  const query = { messages: [], position: false };
  expect(() => resumedAcross(reducer, entries, entries, query, ["m1", "m102"], RESUME)).toThrow(
    Fence
  );
  expect([...fullAnswer(reducer, entries, entries, RESUME, query).withdrawn]).toEqual(
    ids.slice(100)
  );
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
  // A second copy follows a handler that returned a fresh array. An old copy also rebuilt its
  // own discarded list; neither list may be copied twice or bring the waiting message back.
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
      // The whole conversion immediately after a remote cut takes the compaction path even
      // if the live compacting flag has already cleared.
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

// Oh My Pi's handoff runs while the session reads as compacting. A compaction that starts after
// the main loop's last request changes nothing that request sent, so a side request repeats it.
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

// A person's Stop can withdraw a listed message after the main loop's request sent its list. A
// side turn must not re-render that list from its snapshot: the snapshot still holds a targeted
// message the main request held back, which a re-render would show. It leaves the list out.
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

// The character cap left the oldest message out of the main request's list. A later Stop frees
// room under the cap, so a re-render would show that message, which the main request never sent:
// a side turn leaves the list out instead.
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

// Two copies of the extension each see a remote compaction's conversion up to its cut. The first
// passes it on unchanged; the second must not take it for a main-loop request and lose the one
// side turns repeat.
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
  // An unverifiable legacy source may contain the stopped id. The side request has no safe
  // structured reread to replace it, so the whole list must be omitted.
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

// A session resumed from its newest compaction holds the answers state its compaction's record
// stored, and none of the entries before the cut. A side turn reads its Stop withdrawals, a
// request another copy decided reads where it ends and the records it holds, and a main-loop
// request reads the records that say what earlier lists showed, so it appends only the unseen
// item, all from that state as a full read does. A read the state cannot answer fences, and the
// host loads the older entries and reads again rather than answer with less.
test("a side turn, an observed main decision and an unseen-answers update of a session resumed from its newest compaction read as a full read does", async () => {
  const reducer = answersReducer(fence);
  const early = {
    role: "user",
    content: [{ type: "text", text: "Start the release." }],
    timestamp: -2,
  };
  const stoppedEarly: SessionAnswer = {
    ...plainSend,
    id: "message-stopped-early",
    at: "2026-10-27T11:05:00.000Z",
    text: "Hold the release.",
  };
  const later: SessionAnswer = {
    ...threadComment,
    id: "comment-later",
    at: "2026-10-27T11:45:00.000Z",
    text: "Release once the docs land.",
  };
  const base = history([
    { type: "message", message: early },
    custom(ANSWERS_SENT_ENTRY, {
      after: messageKey(early),
      blocks: [listText(stoppedEarly), REPLACES],
    }),
    stopOf(stoppedEarly.id),
    custom("cut", {}),
    { type: "message", message: ask },
  ]);
  const full = (entries: readonly HostEntry[], query: AnswersQuery) =>
    fullAnswer(reducer, entries, entries, RESUME, query);
  let loads = 0;
  const resumed = (entries: readonly HostEntry[], query: AnswersQuery) => {
    try {
      return resumedAcross(reducer, entries, entries, query, ["m3"], RESUME);
    } catch (error) {
      if (!(error instanceof Fence)) throw error;
      loads += 1;
      return full(entries, query);
    }
  };
  const decided: WeakSet<object> = Reflect.get(
    globalThis,
    Symbol.for("legion.pi-envoy.session-answers-requests.v2")
  );
  const run = async (reads: typeof full) => {
    const session = {};
    const entries: HostEntry[] = [...base];
    const request = (read: () => Promise<CarriedAnswers | undefined>): SessionAnswersRequest => ({
      ...requestOf(read, () => entries, session),
      branch: (messages, position, listed) => reads(entries, { messages, position, listed }),
      record: (entry) => {
        entries.push({
          type: "custom",
          customType: ANSWERS_SENT_ENTRY,
          id: `sent-${entries.length}`,
          data: entry,
        });
      },
    });
    const never = async () => {
      throw new Error("a side request or an already-decided one must not read");
    };
    const main = await withSessionAnswers(
      [skill, ask],
      request(async () => answeredWith(stoppedEarly, plainSend, threadComment))
    );
    entries.push({ type: "message", id: "reply", message: reply });
    const repeated = await withSessionAnswers(
      [skill, ask, reply, sideTurnNotice, sidePrompt],
      request(never)
    );
    entries.push({ ...stopOf(plainSend.id), id: "stop-late" });
    const stopped = await withSessionAnswers(
      [skill, ask, reply, sideTurnNotice, sidePrompt],
      request(never)
    );
    entries.push({ type: "message", id: "docs", message: docs });
    const observed = [skill, ask, listOf(listText(threadComment)), reply, docs];
    decided.add(observed);
    expect(await withSessionAnswers(observed, request(never))).toBeUndefined();
    const handoff = await withSessionAnswers(
      [skill, ask, reply, docs, handoffPrompt],
      request(never)
    );
    const reopened = [early, ask, listOf(listText(threadComment)), reply, docs];
    decided.add(reopened);
    expect(await withSessionAnswers(reopened, request(never))).toBeUndefined();
    const fenced = await withSessionAnswers(
      [early, ask, reply, docs, sideTurnNotice, sidePrompt],
      request(never)
    );
    const update = await withSessionAnswers(
      [skill, ask, reply, docs],
      request(async () => answeredWith(threadComment, later))
    );
    const unchanged = await withSessionAnswers(
      [skill, ask, reply, docs],
      request(async () => answeredWith(threadComment, later))
    );
    return { main, repeated, stopped, handoff, fenced, update, unchanged, entries };
  };
  const bounded = await run(resumed);
  const shown = listOf(listText(plainSend, threadComment));
  expect(bounded.main).toEqual([skill, ask, shown]);
  expect(bounded.repeated).toEqual([skill, ask, shown, reply, sideTurnNotice, sidePrompt]);
  expect(bounded.stopped).toEqual([skill, ask, reply, sideTurnNotice, sidePrompt]);
  expect(bounded.handoff).toEqual([
    skill,
    ask,
    listOf(listText(threadComment)),
    reply,
    docs,
    handoffPrompt,
  ]);
  expect(bounded.fenced).toEqual([
    early,
    ask,
    listOf(listText(threadComment)),
    reply,
    docs,
    sideTurnNotice,
    sidePrompt,
  ]);
  // The update shows only the item the list after the cut did not, and a read with nothing new
  // after it appends nothing.
  const updated = [
    skill,
    ask,
    listOf(listText(threadComment)),
    reply,
    docs,
    deltaOf(listText(later)),
  ];
  expect(bounded.update).toEqual(updated);
  expect(bounded.unchanged).toEqual(updated);
  // Only the decision that holds a message from before the cut needed the older entries.
  expect(loads).toBe(1);
  expect(() =>
    resumedAcross(
      reducer,
      bounded.entries,
      bounded.entries,
      { messages: [early, ask], position: true },
      ["m3"],
      RESUME
    )
  ).toThrow(Fence);
  expect(await run(full)).toEqual(bounded);
});
