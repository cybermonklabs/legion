import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { rm, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { SHELL_INPUT_CAPABILITY } from "@legion/contracts";
import { call, isSelfCheck, newestMessage } from "@legion/pi-shared/test/omp-harness";
import {
  answerItem,
  answersSent,
  cappedTail,
  cardNaming,
  carriesAsNewInput,
  commandItem,
  commentItem,
  entriesWhere,
  expectedListBlock,
  forSession,
  HELD_COMMAND,
  handledAttemptNaming,
  ISSUE,
  journalEvidence,
  ListHistory,
  listBlocks,
  MINUTE,
  messageItem,
  messageOf,
  newestFirst,
  newInput,
  newInputIds,
  type PersonMessage,
  personMessage,
  type RecordedAnswers,
  type RouteItem,
  type RouteResponse,
  recordedAnswers,
  recordedItem,
  replyItem,
  routeResponse,
  type Served,
  SILENT_COMMAND,
  takeRecordNaming,
  targetedIds,
  userMessageTagged,
  userMessageUntagged,
  waitsForATake,
  withOutcome,
  withoutTargeted,
} from "../test/answers-list-stages";
import {
  type CardSession,
  createCardDeliveryFixture,
  heldFiles,
  silentRanFile,
  type Turn,
  text,
} from "../test/card-delivery-fixture";

const { cleanup, cleanupRow, skip, startSession } = createCardDeliveryFixture();
afterEach(cleanupRow);

// What people wrote to the session (src/session-answers-context.ts) is a list every model request
// carries, and a person's Dispatch message to the session that its own delivery reached (a Send,
// an Aside, a BTW, a command Send, a message on an issue targeted at it or at a role it holds: an
// item the answers route marks `targeted`) is in it only once the session has taken that message:
// into its conversation, or, for a BTW, once its side turn's answer is posted, and for a command
// Send once the command ended, which its item's outcome shows where it reads `ran`, `refused` or
// `not_sent`, and the session's own take record shows where it reads `not_known`. A list that held
// such a message sooner would tell the model of a message the host still holds, or show it beside
// the turn that brings it. The first list holds the eligible items under the read's cut, and
// later updates add newly eligible items without repeating those already shown.
// The stand-in Dispatch serves each response as the route gives it and filters nothing; the cases
// read only what the host sends the model, each list being a user message whose first text starts
// with SESSION_ANSWERS_MARKER, and what the host wrote to the session file.

/** The response a request's list was read from: the answers response the stand-in served last
 *  before the request reached it. */
function servedFor(turn: Turn): Served {
  if (turn.served === undefined) {
    throw new Error(`request ${turn.index + 1} reached the stand-in before any answers response`);
  }
  return turn.served;
}

/** The messages a request leaves out of every list it carries: each of `untaken`, which the
 *  session has not taken, and each targeted message of the response it read that it carries as
 *  its new input. */
function gatedAt(turn: Turn, untaken: Iterable<string> = []): Set<string> {
  return new Set([...untaken, ...newInputIds(turn.request, servedFor(turn).response)]);
}

/**
 * The lists each request of a case carried, against the lists it must carry (`ListHistory`): each
 * request is read in turn as the case drives it, and checked once the case has driven every stage
 * (`settle`), so a run that fails at an early stage still drives the later ones, and its failure
 * names every stage whose lists differ, with the request, the response it read and the messages it
 * gated.
 */
class ListChecks {
  readonly #history = new ListHistory();
  readonly #stages: {
    readonly stage: string;
    readonly request: number;
    readonly read: string;
    readonly gated: readonly string[];
    readonly carried: readonly string[];
    readonly expected: readonly string[];
  }[] = [];

  /** Reads the lists `turn` carries, decided with the messages `gated` names left out, and
   *  answers them. */
  record(turn: Turn, gated: ReadonlySet<string>, stage: string): readonly string[] {
    const served = servedFor(turn);
    const carried = listBlocks(turn.request);
    this.#stages.push({
      stage,
      request: turn.index + 1,
      read: `${new Date(served.at).toISOString()}${served.asOf === undefined ? "" : ` at the cut ${served.asOf}`}`,
      gated: [...gated],
      carried,
      expected: this.#history.carried(served, gated),
    });
    return carried;
  }

  settle(): void {
    expect(
      this.#stages.filter((each) => !Bun.deepEquals(each.carried, each.expected)),
      "the stages whose lists are not main's lists of the same responses with only the gated messages left out"
    ).toEqual([]);
  }
}

/**
 * The items of a list the take rule holds back none of, each a kind the list must keep as main
 * keeps it: a person's message on ISSUE that reached the session through the issue, so it has no
 * `targeted` field; a comment; an answer to the session's ask; a reply in a comment thread; and a
 * command Send whose final outcome Dispatch recorded (`ran`), which counts as taken from its item
 * alone. Newest first, from 5 to 40 minutes before `now`.
 */
function preservedItems(sid: string, now: number): RouteItem[] {
  return [
    messageItem(sid, personMessage("ISSUE", "untargeted"), 5, { onIssue: true, now }),
    commentItem(10, { now }),
    answerItem(20, now),
    replyItem(30, now),
    commandItem(
      sid,
      { id: randomUUID(), body: `!printf ${randomUUID().slice(0, 8)}` },
      40,
      "ran",
      now
    ),
  ];
}

/** `response` without the items `ids` names: the same rows before those messages existed. */
function withoutItems(response: RouteResponse, ids: readonly string[]): RouteResponse {
  return {
    ...response,
    items: response.items.filter((item) => !ids.includes(item.id)),
    total: response.total - ids.length,
  };
}

/**
 * The items a case's lists hold beside the messages it drives (`driven`), newest first, and the
 * targeted messages among them that wait for a take the case never gives, which every list leaves
 * out. With a recording of the head route (`recordedAnswers`), its items as the route answers this
 * session, but the ones the case drives, beside a comment on an issue and an answer to the
 * session's ask, kinds the recording holds none of. Without one, `preservedItems`, of which none
 * waits.
 */
function background(
  sid: string,
  now: number,
  recorded: RecordedAnswers | undefined,
  driven: readonly string[] = []
): { readonly items: RouteItem[]; readonly untaken: readonly string[] } {
  if (recorded === undefined) return { items: preservedItems(sid, now), untaken: [] };
  const items = forSession(recorded.head, sid).items.filter((item) => !driven.includes(item.id));
  return {
    items: newestFirst([...items, commentItem(10, { now }), answerItem(20, now)]),
    untaken: items.filter(waitsForATake).map((item) => item.id),
  };
}

/** The item of a message a case drives: with a recording, the recorded item of the case named
 *  `name`, as the route answers this session, so the case relays a frame for that very row; without
 *  one, the item `built` makes. */
function drivenItem(
  sid: string,
  recorded: RecordedAnswers | undefined,
  name: string,
  built: () => RouteItem
): RouteItem {
  if (recorded === undefined) return built();
  const { id } = recordedItem(recorded, name);
  return forSession(recorded.head, sid).items.find((item) => item.id === id) as RouteItem;
}

/** Waits until the host's steering queue holds every one of `texts`, in that order. */
async function queuedInOrder(session: CardSession, texts: readonly string[]): Promise<void> {
  await session.until(`${texts.join(", then ")} in the host's steering queue`, async () => {
    const queued = (await session.state()).queuedMessages.steering;
    const places = texts.map((each) => queued.findIndex((chip) => chip.includes(each)));
    return places.every(
      (place, index) => place !== -1 && (index === 0 || place > (places[index - 1] ?? -1))
    )
      ? true
      : undefined;
  });
}

// A Send in the host's queue, against main's list of the same rows. Oh My Pi's default steering
// mode is one at a time: the host takes one queued message per step. So an RPC steer queued ahead
// of a person's Send holds the Send back one step: the step after the held request takes the
// steer, the next one the Send, and only the one after that follows the session's reply to it. A
// person's Aside sent beside them is typed input too (`sendUserInput` with `deliverAs: "aside"`,
// tagged with its id), which the host takes at a step boundary with every other aside: at the
// steer's step or the Send's. Dispatch lists both from their delivery on, so each request reads
// them; the request that carries each as its new input leaves it out as well. The list also holds
// every kind of item it must keep, and is long enough that the route cut it at its character cap,
// at an item at the edge of the 72-hour window (`cappedTail`): a list that took the Send or the
// Aside out and rendered the rest again would show that item, which main's list of the same
// response leaves out.
test.skipIf(skip)(
  "a person's Send that waits in the steering queue, and an Aside sent beside it, are in no list before the session takes each, and in every list after",
  async () => {
    const session = await startSession();
    const sid = session.sid;
    const now = Date.now();
    const recorded = await recordedAnswers();
    const sendItem = drivenItem(sid, recorded, "a direct Send", () =>
      messageItem(sid, personMessage("SEND", "g"), 0.1, { targeted: true, now })
    );
    const send = messageOf(sendItem);
    const aside = personMessage("ASIDE", "g");
    const rest = background(sid, now, recorded, [send.id]);
    const capped = cappedTail(
      newestFirst([messageItem(sid, aside, 0, { targeted: true, now }), sendItem, ...rest.items]),
      [send.id, aside.id],
      now
    );
    const delivered = routeResponse(sid, capped.items, { unsent: capped.unsent, now });
    const lists = new ListChecks();
    session.answers(withoutItems(delivered, [send.id, aside.id]));
    await session.command({ type: "prompt", message: "Start case g." });
    const first = await session.nextTurn("the first model request");
    lists.record(
      first,
      gatedAt(first, rest.untaken),
      "the request before the Send and the Aside exist"
    );

    const steer = `STEER-${randomUUID().slice(0, 8)}`;
    await session.command({ type: "steer", message: steer });
    await session.send("g", send);
    await session.send("g-aside", aside, { mode: "aside" });
    session.answers(delivered);
    await queuedInOrder(session, [steer, send.body]);
    // A tool the host runs to its end: a `bash` call is moved to the background when a message
    // is queued, and its result starts a run of its own.
    first.reply([call("read", { path: "." })]);

    const second = await session.nextTurn("the request that takes the steer");
    expect(newInput(second.request)).toContain(steer);
    expect(carriesAsNewInput(second.request, send.body)).toBe(false);
    expect(
      (await session.state()).queuedMessages.steering.some((chip) => chip.includes(send.body)),
      "the Send still waits in the steering queue"
    ).toBe(true);
    // The Aside waits for a step boundary or is this request's new input: untaken either way.
    lists.record(
      second,
      gatedAt(second, [...rest.untaken, send.id, aside.id]),
      "the request that takes the steer, the Send still in the queue"
    );
    second.reply([call("read", { path: "." })]);

    const third = await session.nextTurn("the request that takes the Send");
    expect(carriesAsNewInput(third.request, send.body)).toBe(true);
    const asideTaker = [second, third].find((turn) => carriesAsNewInput(turn.request, aside.body));
    if (asideTaker === undefined) {
      throw new Error("neither the steer's request nor the Send's carried the Aside as new input");
    }
    // An Aside the steer's step took is in the conversation now, and so in this request's list.
    lists.record(
      third,
      gatedAt(third, rest.untaken),
      "the request that carries the Send as its new input"
    );
    third.reply([call("read", { path: "." })]);

    const fourth = await session.nextTurn("the request after the session's reply to the Send");
    expect(carriesAsNewInput(fourth.request, send.body)).toBe(false);
    const carried = lists.record(
      fourth,
      gatedAt(fourth, rest.untaken),
      "the request after both takes"
    );
    fourth.reply([text("Read the Send and the Aside.")]);
    await session.settled();
    // Every stage's list against main's first, the requests before each take among them, so a
    // list that is wrong while the Send waits fails there before any check of a later one.
    lists.settle();
    expect(carried.join("\n"), "the lists after both takes").toContain(`Direct message ${send.id}`);
    expect(carried.join("\n"), "the lists after both takes").toContain(aside.body);

    // The host's own record: each take is the typed turn it wrote with the message's tag, and no
    // list the session recorded sending (`envoy-answers-sent`) before that turn names the message,
    // as the production check reads a native journal.
    const journal = await session.journal();
    const sent = answersSent(journal);
    for (const message of [send, aside]) {
      const taken = entriesWhere(journal, userMessageTagged(message.id));
      expect(
        taken,
        `the typed turn of ${message.id}: ${journalEvidence(journal, [message.id])}`
      ).toHaveLength(1);
      const at = taken[0]?.index ?? -1;
      const names = (blocks: readonly string[]): boolean =>
        blocks.some((block) => block.includes(`Direct message ${message.id}`));
      expect(
        sent.filter((list) => list.index < at && names(list.blocks)).map((list) => list.id),
        `the lists recorded before entry #${at}, the take of ${message.id}, that name it`
      ).toEqual([]);
      expect(
        sent.some((list) => list.index > at && names(list.blocks)),
        `a list recorded after entry #${at}, the take of ${message.id}, names it`
      ).toBe(true);
    }
  }
);

// Messages whose frames have not reached a resumed session, against main's list of the same rows.
// Dispatch lists a person's message from the moment the listener stored it for the session, which
// is before the session holds its frame: a session that is not running has its frames stored and
// relayed once it runs again (the route lists the `queued` delivery). Here the session stops,
// Dispatch lists a Send and a message on an issue, both targeted at it, and the session is resumed
// under the same id while the stand-in listener holds both frames, so the resumed process's first
// request reads the list before either frame has reached it. Then both frames come, as stored while
// it was stopped: the Send, the user's own turn, which starts a turn of its own, and, while that
// turn's request is held, the message on the issue, a card the host takes at a step of that run.
// Each take is read off the file the host wrote, and a request after both takes holds both.
test.skipIf(skip)(
  "a Send and a message on an issue whose frames have not reached the session when it resumes are in no list until it takes each",
  async () => {
    const session = await startSession();
    const sid = session.sid;
    const now = Date.now();
    const recorded = await recordedAnswers();
    const sendItem = drivenItem(sid, recorded, "a direct Send", () =>
      messageItem(sid, personMessage("SEND", "h2"), 2, { targeted: true, now })
    );
    const cardItem = drivenItem(
      sid,
      recorded,
      "a message on the routed issue sent to the session",
      () =>
        messageItem(sid, personMessage("ISSUE", "h3"), 1, { onIssue: true, targeted: true, now })
    );
    const send = messageOf(sendItem);
    const onIssue = messageOf(cardItem);
    const issueKey = cardItem.owner?.issue?.key ?? ISSUE.key;
    const rest = background(sid, now, recorded, [send.id, onIssue.id]);
    const capped = cappedTail(
      newestFirst([cardItem, sendItem, ...rest.items]),
      [send.id, onIssue.id],
      now
    );
    const stored = routeResponse(sid, capped.items, { unsent: capped.unsent, now });
    const lists = new ListChecks();
    session.answers(withoutItems(stored, [send.id, onIssue.id]));
    await session.command({ type: "prompt", message: "Start case h." });
    const first = await session.nextTurn("the first life's model request");
    lists.record(first, gatedAt(first, rest.untaken), "the first life's request");
    first.reply([text("Answered case h.")]);
    await session.settled();

    // The session stops; the listener stores both messages for it, and Dispatch lists both.
    const storedAt = new Date().toISOString();
    session.answers(stored);
    await session.restart();
    expect(session.sid, "the session id the resumed process registered").toBe(sid);

    await session.command({ type: "prompt", message: "Resumed case h." });
    const resumed = await session.nextTurn("the resumed process's first model request");
    // The same conversation, taken up again: the first process's turn is in it.
    expect(JSON.stringify(resumed.request.body.messages)).toContain("Start case h.");
    expect(JSON.stringify(resumed.request.body.messages)).toContain("Answered case h.");
    for (const message of [send, onIssue]) {
      expect(
        carriesAsNewInput(resumed.request, message.body),
        `the resumed process's first request carries ${message.id}, whose frame it has not got`
      ).toBe(false);
    }
    lists.record(
      resumed,
      gatedAt(resumed, [...rest.untaken, send.id, onIssue.id]),
      "the resumed process's first request, both frames held"
    );
    resumed.reply([text("Answered the resumed prompt.")]);
    await session.settled();

    await session.send("h2", send, { storedAt });
    const sendTurn = await session.nextTurn("the turn the Send started");
    expect(carriesAsNewInput(sendTurn.request, send.body)).toBe(true);
    lists.record(
      sendTurn,
      gatedAt(sendTurn, [...rest.untaken, onIssue.id]),
      "the request that carries the Send as its new input"
    );
    await session.issueMessage("h3", onIssue, { storedAt, issueKey });
    // The card waits as an aside for a step boundary of the run, so each request until one takes
    // it is answered with another `read` call, and the run goes on to its next step.
    sendTurn.reply([call("read", { path: "." })]);
    let taking = await session.nextTurn("the request after the Send's turn");
    for (let step = 1; ; step += 1) {
      const tookCard = carriesAsNewInput(taking.request, onIssue.body);
      lists.record(
        taking,
        gatedAt(taking, tookCard ? rest.untaken : [...rest.untaken, onIssue.id]),
        `step ${step} after the Send's turn${tookCard ? ", which carries the card as its new input" : ""}`
      );
      if (tookCard) break;
      if (step === 3) {
        throw new Error(`none of the ${step} requests after the Send's turn took the card`);
      }
      taking.reply([call("read", { path: "." })]);
      taking = await session.nextTurn("a later step of the run, until one takes the card");
    }
    taking.reply([call("read", { path: "." })]);

    const after = await session.nextTurn("the request after the session's reply to the card");
    const carried = lists.record(
      after,
      gatedAt(after, rest.untaken),
      "the request after both takes"
    );
    after.reply([text("Read the Send and the message on the issue.")]);
    await session.settled();
    lists.settle();
    expect(carried.join("\n"), "the lists after both takes").toContain(`Direct message ${send.id}`);
    expect(carried.join("\n"), "the lists after both takes").toContain(`/message/${onIssue.id}`);

    // The takes as the host wrote them, in the file of the resumed session, which is named by the
    // session's id: the Send's typed turn, tagged with its id, and the card whose details name the
    // message on the issue.
    expect((await session.state()).sessionFile).toContain(sid);
    const journal = await session.journal();
    expect(
      entriesWhere(journal, userMessageTagged(send.id)),
      `the Send's typed turn: ${journalEvidence(journal, [send.id])}`
    ).toHaveLength(1);
    expect(
      entriesWhere(journal, cardNaming(onIssue.id)),
      `the card of the message on the issue: ${journalEvidence(journal, [onIssue.id])}`
    ).toHaveLength(1);
  }
);

// The rollout, against main's list of the same rows. A session the plugin of the release before
// this one ran: its file holds what that plugin leaves, written here through the host's own API as
// that plugin writes it (`mainRecordsExtension`), with this plugin loaded in no life before the
// resume. A Send it handled and never took: its handled attempt (`HANDLED_ATTEMPT_ENTRY`, written
// before Dispatch is asked to accept it) and no message, as when the process stopped while the Send
// waited in the queue. A Send it took as a typed turn, tagged with its id, and a message on an
// issue it took as a card whose details name it. Command Sends whose items read `ran`, `refused`
// and `not_sent`, which show the command ended, and one that reads `not_known`, from which nothing
// is inferred, each with its handled attempt. The session is resumed under this plugin with the
// handled Send's redelivered frame held. Its first list leaves out the handled Send and the
// `not_known` command, and holds every other message as main's list holds it. Then the same rows
// read at a cut (`Dispatch-As-Of`), whose 72 hours count back from the cut and so hold an item the
// present's window no longer does: the same messages are left out, and nothing else changes.
test.skipIf(skip)(
  "a session the release before left keeps a handled-but-untaken Send and a command with no known outcome out of its first list, and its taken messages and ended commands in it",
  async () => {
    const session = await startSession({ plugin: "none", mainRecords: true });
    const recorded = await recordedAnswers();
    /** The message of the role the recording names `name`, or `built` without a recording. */
    const role = (name: string, built: PersonMessage): PersonMessage =>
      recorded === undefined ? built : messageOf(recordedItem(recorded, name));
    const command = (outcome: string): PersonMessage => ({
      id: randomUUID(),
      body: `!printf ${outcome}-${randomUUID().slice(0, 8)}`,
    });
    const handledOnly = personMessage("SEND", "handled");
    const typed = role("a direct Send", personMessage("SEND", "typed"));
    const carded = role(
      "a message on the routed issue sent to the session",
      personMessage("ISSUE", "carded")
    );
    const ran = role("a command that ran", command("ran"));
    const refused = role("a command the session refused", command("refused"));
    const notSent = role("a command the session did not send", command("not-sent"));
    const notKnown = role("a command still running, its notice posted", command("not-known"));
    const commands = [ran, refused, notSent, notKnown];
    for (const { id } of [handledOnly, typed, ...commands]) {
      await session.command({
        type: "prompt",
        message: `/main-handled-attempt ${JSON.stringify({ id })}`,
      });
    }
    await session.command({
      type: "prompt",
      message: `/main-typed-turn ${JSON.stringify({ id: typed.id, body: typed.body })}`,
    });
    const typedTurn = await session.nextTurn("the typed turn the plugin at main sent");
    expect(newestMessage(typedTurn.request.body)).toContain(typed.body);
    typedTurn.reply([text("Read the typed turn.")]);
    await session.settled();
    await session.command({
      type: "prompt",
      message: `/main-card ${JSON.stringify({ id: carded.id, content: `A message on an issue: ${carded.body}` })}`,
    });
    const cardTurn = await session.nextTurn("the turn the card of the plugin at main started");
    expect(JSON.stringify(cardTurn.request.body.messages)).toContain(carded.body);
    cardTurn.reply([text("Read the card.")]);
    await session.settled();
    const left = await session.journal();
    const ids = [handledOnly.id, typed.id, carded.id, ...commands.map(({ id }) => id)];
    for (const { id } of [handledOnly, typed, ...commands]) {
      expect(
        entriesWhere(left, handledAttemptNaming(id)),
        `the handled attempt of ${id}`
      ).toHaveLength(1);
    }
    expect(
      entriesWhere(left, userMessageTagged(typed.id)),
      `the typed turn: ${journalEvidence(left, ids)}`
    ).toHaveLength(1);
    expect(
      entriesWhere(left, cardNaming(carded.id)),
      `the card: ${journalEvidence(left, ids)}`
    ).toHaveLength(1);
    expect(
      entriesWhere(
        left,
        (entry) => userMessageTagged(handledOnly.id)(entry) || cardNaming(handledOnly.id)(entry)
      ),
      "a message the host wrote for the handled Send"
    ).toEqual([]);

    await session.restart();
    const sid = session.sid;
    const now = Date.now();
    // The rows: with a recording, its own; without one, two hours old and older.
    const rolled = [
      messageItem(sid, handledOnly, 130, { targeted: true, now }),
      drivenItem(sid, recorded, "a message on the routed issue sent to the session", () =>
        messageItem(sid, carded, 135, { onIssue: true, targeted: true, now })
      ),
      drivenItem(sid, recorded, "a direct Send", () =>
        messageItem(sid, typed, 140, { targeted: true, now })
      ),
      drivenItem(sid, recorded, "a command that ran", () => commandItem(sid, ran, 145, "ran", now)),
      drivenItem(sid, recorded, "a command the session refused", () =>
        commandItem(sid, refused, 150, "refused", now)
      ),
      drivenItem(sid, recorded, "a command the session did not send", () =>
        commandItem(sid, notSent, 155, "not_sent", now)
      ),
      drivenItem(sid, recorded, "a command still running, its notice posted", () =>
        commandItem(sid, notKnown, 160, "not_known", now)
      ),
    ];
    const rest = background(sid, now - 3 * 60 * MINUTE, recorded, ids);
    const items = newestFirst([...rolled, ...rest.items]);
    // The cut the last stage reads at: after the newest row, so its window holds every row, and
    // before now, so an item can sit inside its window and outside the present's.
    const newest = Math.max(...items.map((item) => Date.parse(item.at)));
    const cut = Math.floor(newest + (now - newest) / 2);
    expect(
      items.filter((item) => Date.parse(item.at) >= cut).map((item) => item.id),
      "rows newer than the cut the last stage reads at"
    ).toEqual([]);
    const untaken = [handledOnly.id, notKnown.id, ...rest.untaken];
    const lists = new ListChecks();
    session.answers(routeResponse(sid, items, { now }));
    await session.command({ type: "prompt", message: "The first prompt under this release." });
    const first = await session.nextTurn("the resumed session's first model request");
    const firstList =
      lists.record(first, gatedAt(first, untaken), "the first list under this release").at(-1) ??
      "";
    first.reply([text("Answered the first prompt.")]);
    await session.settled();

    // An item the cut's window holds and the present's window no longer does, as far inside the
    // one as it is outside the other.
    const older = commentItem(72 * 60 + (now - cut) / 2 / MINUTE, {
      relation: "mentioned_you",
      now,
    });
    session.answers(
      routeResponse(sid, [...items, older], { now: cut }),
      new Date(cut).toISOString().replace(/Z$/, "000Z")
    );
    await session.command({ type: "prompt", message: "A prompt read at the cut." });
    const atCut = await session.nextTurn("the request whose list is read at the cut");
    const cutList =
      lists.record(atCut, gatedAt(atCut, untaken), "the list read at a cut").at(-1) ?? "";
    atCut.reply([text("Answered at the cut.")]);
    await session.settled();
    lists.settle();
    for (const kept of [typed, carded, ran, refused, notSent]) {
      expect(
        firstList,
        "the first list keeps what the session took under the release before"
      ).toContain(kept.id);
    }
    for (const out of [handledOnly, notKnown]) {
      expect(firstList, "the first list holds a message no record shows taken").not.toContain(
        out.id
      );
    }
    expect(cutList, "the list at the cut holds the item its window holds").toContain(older.text);
  }
);

// A Dispatch released before the `targeted` field, against main's list of the same rows: it
// serves its message items without it, and the plugin applies the rule to no item without it, so
// the list a request carries is the one served, as main carries it: a Send whose frame never
// reached the session and a command with no known outcome among it. With a recording, the
// route's response at main for the recorded rows where it was recorded, else the head route's
// recorded response without the field.
test.skipIf(skip)(
  "a list served without the targeted field reaches the model as main carries it, an untaken Send in it",
  async () => {
    const session = await startSession();
    const sid = session.sid;
    const now = Date.now();
    const recorded = await recordedAnswers();
    const sendItem = drivenItem(sid, recorded, "a direct Send", () =>
      messageItem(sid, personMessage("SEND", "old-dispatch"), 1, { targeted: true, now })
    );
    const runningItem = drivenItem(
      sid,
      recorded,
      "a command still running, its notice posted",
      () =>
        commandItem(
          sid,
          { id: randomUUID(), body: `!sleep 60 # ${randomUUID().slice(0, 8)}` },
          2,
          "not_known",
          now
        )
    );
    const response =
      recorded === undefined
        ? withoutTargeted(
            routeResponse(sid, [sendItem, runningItem, ...preservedItems(sid, now)], { now })
          )
        : forSession(recorded.main ?? withoutTargeted(recorded.head), sid);
    expect(targetedIds(response).size, "the served response's targeted messages").toBe(0);
    const lists = new ListChecks();
    session.answers(response);
    await session.command({ type: "prompt", message: "Start case o." });
    const first = await session.nextTurn("the first model request");
    const carried = lists.record(first, new Set(), "a list served with no targeted field").at(-1);
    first.reply([text("Answered case o.")]);
    await session.settled();
    lists.settle();
    expect(carried).toContain(`Direct message ${sendItem.id}`);
    expect(carried).toContain(`Command history ${runningItem.id}`);
  }
);

// The plain-text take path, against main's list of the same rows. On an Oh My Pi without typed
// input, the plugin takes an accepted Send through `pi.sendUserMessage`, whose user message
// carries no tag, so no record the host writes names the message: the plugin writes a take record
// of its own once the host has written that message. The host here is the real Oh My Pi, its
// extension API handed to the plugin without `sendUserInput` (`untypedHostExtension`), as such a
// host's API has none.
test.skipIf(skip)(
  "a Send a host without typed input takes as plain text is in no list until its turn, and in the lists after it",
  async () => {
    const session = await startSession({ plugin: "untyped" });
    const sid = session.sid;
    // The plugin read the host as one without typed input: its registration offers no shell
    // input, which it offers wherever the host has `sendUserInput`.
    const registration = session.requests.find(
      (request) => request.path === "/v1/interests/subscribe" && request.body.session_id === sid
    );
    expect(registration?.body.capabilities).toBeArray();
    expect(registration?.body.capabilities).not.toContain(SHELL_INPUT_CAPABILITY);
    const now = Date.now();
    const recorded = await recordedAnswers();
    const sendItem = drivenItem(sid, recorded, "a direct Send", () =>
      messageItem(sid, personMessage("SEND", "text"), 0, { targeted: true, now })
    );
    const send = messageOf(sendItem);
    const rest = background(sid, now, recorded, [send.id]);
    const delivered = routeResponse(sid, newestFirst([sendItem, ...rest.items]), { now });
    const lists = new ListChecks();
    session.answers(withoutItems(delivered, [send.id]));
    await session.command({ type: "prompt", message: "Start case t." });
    const first = await session.nextTurn("the first model request");
    lists.record(first, gatedAt(first, rest.untaken), "the request before the Send");
    first.reply([text("Answered case t.")]);
    await session.settled();

    await session.send("text", send);
    session.answers(delivered);
    const turn = await session.nextTurn("the turn the plain-text Send started");
    expect(carriesAsNewInput(turn.request, send.body)).toBe(true);
    lists.record(
      turn,
      gatedAt(turn, rest.untaken),
      "the request that carries the plain-text Send as its new input"
    );
    turn.reply([text("Read the plain-text Send.")]);
    await session.settled();

    await session.command({ type: "prompt", message: "After the plain-text Send." });
    const after = await session.nextTurn("the request after the plain-text Send's turn");
    const newest = lists
      .record(after, gatedAt(after, rest.untaken), "the request after the take")
      .at(-1);
    after.reply([text("Read it.")]);
    await session.settled();
    lists.settle();
    expect(newest, "the newest list after the plain-text take").toContain(
      `Direct message ${send.id}`
    );

    const journal = await session.journal();
    expect(
      entriesWhere(journal, userMessageUntagged(send.body)),
      `the plain-text turn, with no tag: ${journalEvidence(journal, [send.id])}`
    ).toHaveLength(1);
    expect(entriesWhere(journal, userMessageTagged(send.id)), "a typed turn of the Send").toEqual(
      []
    );
    expect(
      entriesWhere(journal, takeRecordNaming(send.id)).length,
      `the plugin's take record of the plain-text Send: ${journalEvidence(journal, [send.id])}`
    ).toBeGreaterThan(0);
  }
);

// The command take paths, against main's list of the same rows. A command Send enters no
// conversation: the plugin runs a `!` line in its own shell and hands a `/` line to the host's
// typed input, and posts what it printed as its reply. While the command runs, Dispatch has
// recorded no outcome and its item reads `not_known`, which shows nothing ended, so every list
// leaves it out. Once its final reply is posted with an outcome, Dispatch records it, and the item
// reading `ran` or `refused` is taken from the item alone. A command that ended with no outcome
// posted still reads `not_known`, and only the plugin's take record, written once its final reply
// is posted, brings it in: here `/effort` with a level, which the stand-in model, having no
// thinking levels, answers with a line the plugin reports with no outcome (`typedInputAnswer`).
test.skipIf(skip)(
  "a command Send is in no list while it runs, and in the lists after its final reply: `!` and `/` by the outcome Dispatch stored, and one that ended with no outcome by its take record",
  async () => {
    const session = await startSession();
    const sid = session.sid;
    const started = path.join(session.root, "shell-started");
    const release = path.join(session.root, "shell-release");
    cleanup.push(() => writeFile(release, ""));
    const printed = `SHELL-${randomUUID().slice(0, 8)}`;
    const shell: PersonMessage = {
      id: randomUUID(),
      body: `!touch '${started}'; while [ ! -e '${release}' ]; do sleep 0.1; done; echo ${printed}`,
    };
    const refused: PersonMessage = {
      id: randomUUID(),
      body: `/model qzx-${randomUUID().slice(0, 8)}`,
    };
    const ended: PersonMessage = {
      id: randomUUID(),
      body: `/effort qzx-${randomUUID().slice(0, 8)}`,
    };
    const now = Date.now();
    const rest = background(sid, now, await recordedAnswers());
    const preserved = rest.items;
    const lists = new ListChecks();
    session.answers(routeResponse(sid, preserved, { now }));
    await session.command({ type: "prompt", message: "Start case c." });
    const first = await session.nextTurn("the first model request");
    lists.record(first, gatedAt(first, rest.untaken), "the request before the commands");
    first.reply([text("Answered case c.")]);
    await session.settled();

    await session.send("shell", shell);
    let shellItem = commandItem(sid, shell, 3, "not_known", now);
    // A recording's rows can be newer than the command, so every response is put in the route's
    // order (`newestFirst`).
    session.answers(routeResponse(sid, newestFirst([shellItem, ...preserved]), { now }));
    await session.until("the `!` command to start", async () =>
      (await Bun.file(started).exists()) ? true : undefined
    );
    await session.command({ type: "prompt", message: "While the command runs." });
    const running = await session.nextTurn("a request while the `!` command runs");
    expect(session.replied(shell.id), "a reply to the `!` command while it runs").toBe(false);
    lists.record(
      running,
      gatedAt(running, [...rest.untaken, shell.id]),
      "a request while the `!` command runs"
    );
    running.reply([text("The command still runs.")]);
    await session.settled();
    const whileRunning = await session.journal();
    expect(
      entriesWhere(
        whileRunning,
        (entry) => takeRecordNaming(shell.id)(entry) || cardNaming(shell.id)(entry)
      ),
      "a take of the `!` command while it runs"
    ).toEqual([]);

    await writeFile(release, "");
    const shellReply = await session.reply(shell.id, "the `!` command's final reply");
    expect(shellReply.command_outcome).toBe("ran");
    expect(String(shellReply.body)).toContain(printed);
    shellItem = withOutcome(shellItem, "ran");
    await session.send("refused", refused);
    const refusedReply = await session.reply(refused.id, "the `/model` command's final reply");
    expect(refusedReply.command_outcome).toBe("refused");
    expect(String(refusedReply.body)).toStartWith("Unknown model: qzx-");
    await session.send("ended", ended);
    const endedReply = await session.reply(ended.id, "the `/effort` command's final reply");
    expect(endedReply.body).toBe("standin/standin-model has no adjustable thinking level.");
    expect("command_outcome" in endedReply, "an outcome on the `/effort` reply").toBe(false);

    session.answers(
      routeResponse(
        sid,
        newestFirst([
          commandItem(sid, ended, 1, "not_known", now),
          commandItem(sid, refused, 2, "refused", now),
          shellItem,
          ...preserved,
        ]),
        { now }
      )
    );
    await session.command({ type: "prompt", message: "After the commands." });
    const afterCommands = await session.nextTurn("the request after the commands' final replies");
    // The `!` report the plugin queued for the agent's next turn is this request's new input.
    lists.record(
      afterCommands,
      gatedAt(afterCommands, rest.untaken),
      "the request after the commands' final replies"
    );
    afterCommands.reply([text("Read the commands.")]);
    await session.settled();
    await session.command({ type: "prompt", message: "Later." });
    const later = await session.nextTurn("a later request");
    const carried = lists.record(later, gatedAt(later, rest.untaken), "a later request");
    later.reply([text("Read them.")]);
    await session.settled();
    lists.settle();
    for (const { id } of [shell, refused, ended]) {
      expect(carried.join("\n"), "the lists after the commands ended").toContain(
        `Command history ${id}`
      );
    }

    const journal = await session.journal();
    expect(
      entriesWhere(journal, takeRecordNaming(ended.id)).length,
      `the take record of the command that ended with no outcome: ${journalEvidence(journal, [ended.id])}`
    ).toBeGreaterThan(0);
  }
);

// The BTW take path, against main's list of the same rows. A BTW is answered in a side turn that
// adds nothing to the conversation, and its answer is posted on Dispatch: its take record is
// written once that answer is posted. A request of the run made while the side turn is still held
// leaves it out.
test.skipIf(skip)(
  "a BTW is in no list while its side turn runs, and in the lists after its answer is posted",
  async () => {
    const session = await startSession();
    const sid = session.sid;
    const now = Date.now();
    const recorded = await recordedAnswers();
    const btwItem = drivenItem(sid, recorded, "a direct Send", () =>
      messageItem(sid, personMessage("BTW", "side"), 0, { targeted: true, now })
    );
    const btw = messageOf(btwItem);
    const rest = background(sid, now, recorded, [btw.id]);
    const preserved = rest.items;
    const main = (turn: Turn): boolean => !isSelfCheck(turn.request);
    const lists = new ListChecks();
    session.answers(routeResponse(sid, preserved, { now }));
    await session.command({ type: "prompt", message: "Start case b." });
    const first = await session.nextTurn("the first model request", main);
    lists.record(first, gatedAt(first, rest.untaken), "the request before the BTW");

    await session.btw("side", btw);
    session.answers(routeResponse(sid, newestFirst([btwItem, ...preserved]), { now }));
    const side = await session.nextTurn("the BTW's side turn", (turn) => isSelfCheck(turn.request));
    expect(newestMessage(side.request.body)).toContain(btw.body);
    first.reply([call("read", { path: "." })]);
    const during = await session.nextTurn(
      "the run's next request while the side turn is held",
      main
    );
    expect(session.replied(btw.id), "the BTW's answer, before its side turn ended").toBe(false);
    lists.record(
      during,
      gatedAt(during, [...rest.untaken, btw.id]),
      "a request while the BTW's side turn runs"
    );

    const answer = `BTW-ANSWER-${randomUUID().slice(0, 8)}`;
    side.reply([text(answer)]);
    expect((await session.reply(btw.id, "the BTW's answer on Dispatch")).body).toBe(answer);
    during.reply([text("Read the run.")]);
    await session.settled();
    await session.command({ type: "prompt", message: "After the BTW." });
    const after = await session.nextTurn("the request after the BTW's answer was posted", main);
    const newest = lists
      .record(after, gatedAt(after, rest.untaken), "the request after the BTW's answer was posted")
      .at(-1);
    after.reply([text("Read it.")]);
    await session.settled();
    lists.settle();
    expect(newest, "the newest list after the BTW's answer").toContain(`Direct message ${btw.id}`);

    const journal = await session.journal();
    expect(
      entriesWhere(journal, takeRecordNaming(btw.id)).length,
      `the take record of the BTW: ${journalEvidence(journal, [btw.id])}`
    ).toBeGreaterThan(0);
    expect(
      entriesWhere(
        journal,
        (entry) => userMessageTagged(btw.id)(entry) || cardNaming(btw.id)(entry)
      ),
      "a conversation message of the BTW, which enters none"
    ).toEqual([]);
  }
);

// A `/` command that prints nothing, against main's list of the same rows: the host runs it and
// answers that it handled a command with no output, so the plugin posts no reply, and the item
// reads `not_known`, as a command not answered yet does. The host's answer is the command's end,
// and the plugin's take record of it, written then, brings it into the lists after it. The
// command is the stand-in host extension's `/silent` (`silentCommandExtension`), whose handler
// writes a line of its own when it runs, the proof that the host ran it, apart from the take.
// With a recording, the recorded case of a command accepted with no reply, whose words are that
// command.
test.skipIf(skip)(
  "a `/` command that prints nothing posts no reply, and is in the lists after the host ran it, by its take record",
  async () => {
    const session = await startSession({ silentCommand: true });
    const sid = session.sid;
    const now = Date.now();
    const recorded = await recordedAnswers();
    const silentItem = drivenItem(sid, recorded, "a command accepted with no reply", () =>
      commandItem(sid, { id: randomUUID(), body: SILENT_COMMAND }, 1, "not_known", now)
    );
    const silent = messageOf(silentItem);
    expect(silent.body, "the words of the recorded command accepted with no reply").toBe(
      SILENT_COMMAND
    );
    expect(silentItem.command_outcome).toBe("not_known");
    const rest = background(sid, now, recorded, [silent.id]);
    const delivered = routeResponse(sid, newestFirst([silentItem, ...rest.items]), { now });
    const lists = new ListChecks();
    session.answers(withoutItems(delivered, [silent.id]));
    await session.command({ type: "prompt", message: "Start case s." });
    const first = await session.nextTurn("the first model request");
    lists.record(first, gatedAt(first, rest.untaken), "the request before the `/silent` command");
    first.reply([text("Answered case s.")]);
    await session.settled();

    const ran = silentRanFile(session.root);
    await session.send("silent", silent);
    session.answers(delivered);
    await session.until("the host to run the `/silent` command", async () =>
      (await Bun.file(ran).exists()) ? true : undefined
    );
    // The plugin reads the host's answer in the run that answers the input, before the host takes
    // the next RPC command, so a settled session has the command's take behind it.
    await session.settled();
    // The prompt's words hold no command line, so the request's new input names no message.
    await session.command({ type: "prompt", message: "After the silent command." });
    const after = await session.nextTurn("the request after the `/silent` command ran");
    const newest =
      lists.record(after, gatedAt(after, rest.untaken), "the request after it ran").at(-1) ?? "";
    after.reply([text("Read it.")]);
    await session.settled();
    lists.settle();
    expect(newest, "the newest list after the command ran").toContain(
      `Command history ${silent.id}`
    );
    expect((await Bun.file(ran).text()).split("\n").filter((line) => line !== "")).toEqual(["ran"]);
    expect(session.replied(silent.id), "a reply to the command, which printed nothing").toBe(false);

    const journal = await session.journal();
    expect(
      entriesWhere(journal, takeRecordNaming(silent.id)).length,
      `the take record of the command that printed nothing: ${journalEvidence(journal, [silent.id])}`
    ).toBeGreaterThan(0);
    expect(
      entriesWhere(
        journal,
        (entry) => userMessageTagged(silent.id)(entry) || cardNaming(silent.id)(entry)
      ),
      "a conversation message of the command, which enters none"
    ).toEqual([]);
  }
);

// A `/` command the host runs during a running turn, against main's list of the same rows. Oh My
// Pi runs an extension's command as soon as the plugin hands it over, while the turn goes on, and
// answers the typed input only once the command's handler returns (`#dispatchPrompt` in the
// pinned build's agent-session.ts). So the running turn makes model requests between the hand-off
// and the command's end: those read its item `not_known`, as a command still running reads, and
// leave it out. Once the host has ended it, its take record brings it into the lists after it,
// with its mark as main prints it. The command is the stand-in extension's `/held`
// (`heldCommandExtension`), which runs until the case removes its hold file.
test.skipIf(skip)(
  "a `/` command the host runs during a running turn is in no request of that turn while it runs, and in the lists after it ends",
  async () => {
    const session = await startSession({ heldCommand: true });
    const sid = session.sid;
    const now = Date.now();
    const files = heldFiles(session.root);
    const held: PersonMessage = { id: randomUUID(), body: HELD_COMMAND };
    const rest = background(sid, now, await recordedAnswers(), [held.id]);
    const delivered = routeResponse(
      sid,
      newestFirst([commandItem(sid, held, 1, "not_known", now), ...rest.items]),
      { now }
    );
    const lists = new ListChecks();
    session.answers(withoutItems(delivered, [held.id]));
    await writeFile(files.hold, "");
    cleanup.push(() => rm(files.hold, { force: true }));
    await session.command({ type: "prompt", message: "Start case h." });
    const first = await session.nextTurn("the running turn's first request");
    lists.record(first, gatedAt(first, rest.untaken), "the request before the hand-off");

    // The turn is running: its first request is held. The plugin hands the command to the host,
    // which starts it at once.
    await session.send("held", held);
    session.answers(delivered);
    await session.until("the host to start the `/held` command during the turn", async () =>
      (await Bun.file(files.started).exists()) ? true : undefined
    );
    first.reply([call("read", { path: "." })]);
    const during = await session.nextTurn("the running turn's next request after the hand-off");
    expect(await Bun.file(files.ran).exists(), "the `/held` command ended before the request").toBe(
      false
    );
    lists.record(
      during,
      gatedAt(during, [...rest.untaken, held.id]),
      "the running turn's request while the command runs"
    );
    // The host is not idle while the command runs, so the case reads the session file now.
    const whileRunning = await session.journal();
    during.reply([text("The command still runs.")]);

    await rm(files.hold, { force: true });
    await session.until("the host to end the `/held` command", async () =>
      (await Bun.file(files.ran).exists()) ? true : undefined
    );
    await session.until("the take record of the ended command", async () =>
      entriesWhere(await session.journal(), takeRecordNaming(held.id)).length > 0 ? true : undefined
    );
    await session.settled();
    await session.command({ type: "prompt", message: "After the command ended." });
    const after = await session.nextTurn("the request after the command ended");
    const newest =
      lists.record(after, gatedAt(after, rest.untaken), "the request after it ended").at(-1) ?? "";
    after.reply([text("Read it.")]);
    await session.settled();
    lists.settle();
    expect(newest, "the newest list after the command ended").toContain(
      `Command history ${held.id}`
    );
    expect(session.replied(held.id), "a reply to the command, which printed nothing").toBe(false);
    expect(
      entriesWhere(whileRunning, takeRecordNaming(held.id)),
      "a take record of the command while it ran"
    ).toEqual([]);
  }
);

/** The role the session holds that a person's Send to a role names (`role:<name>`): the one the
 *  route's database-backed check makes the session the holder of. */
const HELD_ROLE = "reviewer";

// A person's Send to a role the session holds, on an issue, against main's list of the same rows.
// Dispatch lists it from its delivery to the session on, and the session takes it only as a card:
// a message on an issue is no turn of the user's own, so the plugin asks Dispatch to accept
// nothing for it, and the card whose details name it is its take. A request while its frame is
// held leaves it out, and so does the request that carries the card as its new input; a request
// after the card holds it. With a recording, the recorded Send to the session's role on the issue.
test.skipIf(skip)(
  "a person's Send to a role the session holds is in no list before the session takes its card, and in the lists after it",
  async () => {
    const session = await startSession();
    const sid = session.sid;
    const now = Date.now();
    const recorded = await recordedAnswers();
    const roleItem = drivenItem(sid, recorded, "a Send to the session's role on the issue", () =>
      messageItem(sid, personMessage("ROLE", "card"), 1, { onIssue: true, targeted: true, now })
    );
    const roleSend = messageOf(roleItem);
    const issueKey = roleItem.owner?.issue?.key ?? ISSUE.key;
    const rest = background(sid, now, recorded, [roleSend.id]);
    const delivered = routeResponse(sid, newestFirst([roleItem, ...rest.items]), { now });
    const lists = new ListChecks();
    session.answers(withoutItems(delivered, [roleSend.id]));
    await session.command({ type: "prompt", message: "Start case r." });
    const first = await session.nextTurn("the first model request");
    lists.record(first, gatedAt(first, rest.untaken), "the request before the role's Send exists");
    first.reply([text("Answered case r.")]);
    await session.settled();

    // Dispatch has delivered the Send to the role's holder; its frame is still held.
    session.answers(delivered);
    await session.command({ type: "prompt", message: "While the role's Send waits." });
    const waiting = await session.nextTurn("a request while the role's Send's frame is held");
    expect(carriesAsNewInput(waiting.request, roleSend.body)).toBe(false);
    lists.record(
      waiting,
      gatedAt(waiting, [...rest.untaken, roleSend.id]),
      "a request while the role's Send's frame is held"
    );
    waiting.reply([text("Answered while it waits.")]);
    await session.settled();

    await session.issueMessage("role-card", roleSend, { issueKey, target: `role:${HELD_ROLE}` });
    const card = await session.nextTurn("the turn the role's card started");
    expect(carriesAsNewInput(card.request, roleSend.body)).toBe(true);
    lists.record(
      card,
      gatedAt(card, rest.untaken),
      "the request that carries the card as its new input"
    );
    card.reply([text("Read the role's Send.")]);
    await session.settled();

    await session.command({ type: "prompt", message: "After the role's card." });
    const after = await session.nextTurn("the request after the role's card");
    const newest =
      lists.record(after, gatedAt(after, rest.untaken), "the request after the card").at(-1) ?? "";
    after.reply([text("Read it.")]);
    await session.settled();
    lists.settle();
    expect(newest, "the newest list after the card").toContain(`/message/${roleSend.id}`);

    // The take as the host wrote it: the card whose details name the Send, and no turn of the
    // user's own, for which Dispatch was never asked to accept it.
    const journal = await session.journal();
    expect(
      entriesWhere(journal, cardNaming(roleSend.id)),
      `the card of the role's Send: ${journalEvidence(journal, [roleSend.id])}`
    ).toHaveLength(1);
    expect(entriesWhere(journal, userMessageTagged(roleSend.id)), "a typed turn of it").toEqual([]);
    expect(
      session.requests.filter((request) =>
        request.path.startsWith(`/api/v1/messages/${roleSend.id}/deliveries/`)
      ),
      "an accept of the role's Send as a turn of the user's own"
    ).toEqual([]);
  }
);

/** The responses the row below serves: the head route's, which marks each message the session's
 *  own delivery reached, and main's for the same rows. With a recording (`recordedAnswers`), its
 *  head response and its main response, or the head's without the field where main's was not
 *  recorded, each as the route answers this session; without one, rows built here. */
async function targetedPair(
  sid: string
): Promise<{ readonly head: RouteResponse; readonly main: RouteResponse }> {
  const recorded = await recordedAnswers();
  if (recorded !== undefined) {
    return {
      head: forSession(recorded.head, sid),
      main: forSession(recorded.main ?? withoutTargeted(recorded.head), sid),
    };
  }
  const now = Date.now();
  const head = routeResponse(
    sid,
    [
      messageItem(sid, personMessage("SEND", "waiting"), 0, { targeted: true, now }),
      commandItem(
        sid,
        { id: randomUUID(), body: `/model qzx-${randomUUID().slice(0, 8)}` },
        1,
        "refused",
        now
      ),
      commandItem(
        sid,
        { id: randomUUID(), body: `!printf ${randomUUID().slice(0, 8)}` },
        2,
        "not_sent",
        now
      ),
      ...preservedItems(sid, now),
    ],
    { now }
  );
  return { head, main: withoutTargeted(head) };
}

// A plugin released before the field, through a real host, and the field against main's list:
// one session reads the head route's response, the other the same rows without the field
// (`targetedPair`). Run with LEGION_TEST_PI_ENVOY_ENTRY naming the entry of a plugin released
// before the field (its `dist/envoy.js`), and the recording the route's database-backed check
// made (`recordedAnswers`), it shows that the released plugin reads the head route's response,
// field and all, as it reads main's. With this checkout's plugin, the list of the response with the
// field leaves out its targeted messages that wait for a take, which a fresh session has given
// none, and nothing else, and the list of the response without it is main's.
test.skipIf(skip)(
  "a plugin carries a response with the targeted field as main does but for the messages the field gates, and the same rows without it as main does",
  async () => {
    const marked = await startSession();
    const { head, main } = await targetedPair(marked.sid);
    marked.answers(head);
    await marked.command({ type: "prompt", message: "Start case m." });
    const markedTurn = await marked.nextTurn("the request on the response with the field");
    const markedLists = listBlocks(markedTurn.request);
    markedTurn.reply([text("Answered case m.")]);

    const unmarked = await startSession();
    unmarked.answers(main);
    await unmarked.command({ type: "prompt", message: "Start case m." });
    const unmarkedTurn = await unmarked.nextTurn("the request on the response without the field");
    const unmarkedLists = listBlocks(unmarkedTurn.request);
    unmarkedTurn.reply([text("Answered case m.")]);

    expect(unmarkedLists, "the list of the response without the field").toHaveLength(1);
    if (process.env.LEGION_TEST_PI_ENVOY_ENTRY !== undefined) {
      expect(markedLists, "the list of the response with the field").toEqual(unmarkedLists);
      return;
    }
    const waiting = new Set(head.items.filter(waitsForATake).map((item) => item.id));
    const unmarkedExpected = expectedListBlock(servedFor(unmarkedTurn), new Set());
    const markedExpected = expectedListBlock(servedFor(markedTurn), waiting);
    if (unmarkedExpected === undefined || markedExpected === undefined) {
      throw new Error("main renders no list for one of the two responses");
    }
    expect(unmarkedLists, "the list of the response without the field").toEqual([unmarkedExpected]);
    expect(
      markedLists,
      `the list of the response with the field, [${[...waiting].join(", ")}] left out`
    ).toEqual([markedExpected]);
  }
);
