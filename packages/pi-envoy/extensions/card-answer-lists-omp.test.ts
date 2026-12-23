import { afterAll, expect, test } from "bun:test";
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
afterAll(cleanupRow);

let standardSession: CardSession | undefined;
async function nextStandardSession(): Promise<CardSession> {
  if (standardSession === undefined) standardSession = await startSession();
  else await standardSession.newSession();
  return standardSession;
}

function servedFor(turn: Turn): Served {
  if (turn.served === undefined) {
    throw new Error(`request ${turn.index + 1} reached the stand-in before any answers response`);
  }
  return turn.served;
}

function gatedAt(turn: Turn, untaken: Iterable<string> = []): Set<string> {
  return new Set([...untaken, ...newInputIds(turn.request, servedFor(turn).response)]);
}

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

function withoutItems(response: RouteResponse, ids: readonly string[]): RouteResponse {
  return {
    ...response,
    items: response.items.filter((item) => !ids.includes(item.id)),
    total: response.total - ids.length,
  };
}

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
    first.reply([call("read", { path: "." })]);

    const second = await session.nextTurn("the request that takes the steer");
    expect(newInput(second.request)).toContain(steer);
    expect(carriesAsNewInput(second.request, send.body)).toBe(false);
    expect(
      (await session.state()).queuedMessages.steering.some((chip) => chip.includes(send.body)),
      "the Send still waits in the steering queue"
    ).toBe(true);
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
    lists.settle();
    expect(carried.join("\n"), "the lists after both takes").toContain(`Direct message ${send.id}`);
    expect(carried.join("\n"), "the lists after both takes").toContain(aside.body);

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

// If this test fails because it is brittle, delete it.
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

    const storedAt = new Date().toISOString();
    session.answers(stored);
    await session.restart();
    expect(session.sid, "the session id the resumed process registered").toBe(sid);

    await session.command({ type: "prompt", message: "Resumed case h." });
    const resumed = await session.nextTurn("the resumed process's first model request");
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

test.skipIf(skip)(
  "a session the release before left keeps a handled-but-untaken Send and a command with no known outcome out of its first list, and its taken messages and ended commands in it",
  async () => {
    const session = await startSession({ plugin: "none", mainRecords: true });
    const recorded = await recordedAnswers();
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

// If this test fails because it is brittle, delete it.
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

test.skipIf(skip)(
  "a Send a host without typed input takes as plain text is in no list until its turn, and in the lists after it",
  async () => {
    const session = await startSession({ plugin: "untyped" });
    const sid = session.sid;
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

// If this test fails because it is brittle, delete it.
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

test.skipIf(skip)(
  "a BTW is in no list while its side turn runs, and in the lists after its answer is posted",
  async () => {
    const session = await nextStandardSession();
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
    await session.settled();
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

const HELD_ROLE = "reviewer";

test.skipIf(skip)(
  "a person's Send to a role the session holds is in no list before the session takes its card, and in the lists after it",
  async () => {
    const session = await nextStandardSession();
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

// If this test fails because it is brittle, delete it.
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

    await marked.newSession();
    const unmarked = marked;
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
