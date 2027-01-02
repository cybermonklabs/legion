import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { rm, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { SHELL_INPUT_CAPABILITY } from "@legion/contracts";
import { hostRecordsFromEntry } from "@legion/pi-shared/dispatch-user-turn";
import {
  call,
  isSelfCheck,
  newestMessage,
  ownMessages,
  type Request,
} from "@legion/pi-shared/test/omp-harness";
import { STAND_IN_SESSION } from "@legion/pi-shared/test/omp-native-mail";
import {
  type CardSession,
  createCardDeliveryFixture,
  HELD_COMMAND,
  heldFiles,
  type JournalEntry,
  type PersonMessage,
  personMessage,
  SILENT_COMMAND,
  silentRanFile,
  type Turn,
  text,
} from "../test/card-delivery-fixture";

const { cleanup, cleanupRow, skip, startSession } = createCardDeliveryFixture();
afterEach(cleanupRow);

function newInput(request: Request): string {
  const messages = ownMessages(request.body);
  const reply = messages.findLastIndex(
    (message) =>
      typeof message === "object" &&
      message !== null &&
      "role" in message &&
      message.role === "assistant"
  );
  return JSON.stringify(messages.slice(reply + 1));
}

function carriesAsNewInput(request: Request, body: string): boolean {
  return newInput(request).includes(JSON.stringify(body).slice(1, -1));
}

function record(value: unknown): Readonly<Record<string, unknown>> | undefined {
  return typeof value === "object" && value !== null
    ? (value as Readonly<Record<string, unknown>>)
    : undefined;
}

function userMessageTagged(id: string): (entry: JournalEntry) => boolean {
  return (entry) => {
    const message = record(entry.message);
    return entry.type === "message" && message?.role === "user" && message.tag === id;
  };
}

function userMessageUntagged(body: string): (entry: JournalEntry) => boolean {
  return (entry) => {
    const message = record(entry.message);
    if (entry.type !== "message" || message?.role !== "user" || "tag" in message) return false;
    const { content } = message;
    return typeof content === "string"
      ? content.includes(body)
      : Array.isArray(content) &&
          content.some((block: unknown) => {
            const line = record(block)?.text;
            return typeof line === "string" && line.includes(body);
          });
  };
}

function cardNaming(id: string): (entry: JournalEntry) => boolean {
  return (entry) =>
    entry.type === "custom_message" &&
    entry.customType === "envoy-message" &&
    record(entry.details)?.dispatchMessageId === id;
}

function takeRecordNaming(id: string): (entry: JournalEntry) => boolean {
  return (entry) =>
    (hostRecordsFromEntry(entry) ?? []).some((stored) => {
      const item = record(stored);
      const payload = record(item?.payload);
      const identity = record(payload?.identity);
      const person = record(identity?.person);
      return item?.kind === "completion" && person?.id === id;
    });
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
  "a person's Send waits behind an earlier steer while an Aside reaches the running turn",
  async () => {
    const session = await startSession();
    const send = personMessage("SEND", "g");
    const aside = personMessage("ASIDE", "g");
    await session.command({ type: "prompt", message: "Start case g." });
    const first = await session.nextTurn("the first model request");

    const steer = `STEER-${randomUUID().slice(0, 8)}`;
    await session.command({ type: "steer", message: steer });
    await session.send("g", send);
    await session.send("g-aside", aside, { mode: "aside" });
    await queuedInOrder(session, [steer, send.body]);
    first.reply([call("read", { path: "." })]);

    const second = await session.nextTurn("the request that takes the steer");
    expect(newInput(second.request)).toContain(steer);
    expect(carriesAsNewInput(second.request, send.body)).toBe(false);
    expect(
      (await session.state()).queuedMessages.steering.some((chip) => chip.includes(send.body)),
      "the Send still waits in the steering queue"
    ).toBe(true);
    second.reply([call("read", { path: "." })]);

    const third = await session.nextTurn("the request that takes the Send");
    expect(carriesAsNewInput(third.request, send.body)).toBe(true);
    const asideTaker = [second, third].find((turn) => carriesAsNewInput(turn.request, aside.body));
    if (asideTaker === undefined) {
      throw new Error("neither the steer's request nor the Send's carried the Aside as new input");
    }
    third.reply([call("read", { path: "." })]);

    const fourth = await session.nextTurn("the request after the session's reply to the Send");
    expect(carriesAsNewInput(fourth.request, send.body)).toBe(false);
    fourth.reply([text("Read the Send and the Aside.")]);
    await session.settled();

    const journal = await session.journal();
    for (const message of [send, aside]) {
      expect(
        journal.filter(userMessageTagged(message.id)),
        `the typed turn of ${message.id}`
      ).toHaveLength(1);
    }
  }
);

test.skipIf(skip)(
  "after resume a direct Send opens a typed turn and a message on the issue arrives as a card",
  async () => {
    const session = await startSession();
    const sid = session.sid;
    const send = personMessage("SEND", "h2");
    const onIssue = personMessage("ISSUE", "h3");
    await session.command({ type: "prompt", message: "Start case h." });
    const first = await session.nextTurn("the first life's model request");
    first.reply([text("Answered case h.")]);
    await session.settled();

    const storedAt = new Date().toISOString();
    await session.restart();
    expect(session.sid, "the session id the resumed process registered").toBe(sid);

    await session.command({ type: "prompt", message: "Resumed case h." });
    const resumed = await session.nextTurn("the resumed process's first model request");
    expect(JSON.stringify(resumed.request.body.messages)).toContain("Start case h.");
    expect(JSON.stringify(resumed.request.body.messages)).toContain("Answered case h.");
    resumed.reply([text("Answered the resumed prompt.")]);
    await session.settled();

    await session.send("h2", send, { storedAt });
    const sendTurn = await session.nextTurn("the turn the Send started");
    expect(carriesAsNewInput(sendTurn.request, send.body)).toBe(true);
    await session.issueMessage("h3", onIssue, { storedAt });
    sendTurn.reply([call("read", { path: "." })]);
    let taking = await session.nextTurn("the request after the Send's turn");
    for (let step = 1; ; step += 1) {
      if (carriesAsNewInput(taking.request, onIssue.body)) break;
      if (step === 3) {
        throw new Error(`none of the ${step} requests after the Send's turn took the card`);
      }
      taking.reply([call("read", { path: "." })]);
      taking = await session.nextTurn("a later step of the run, until one takes the card");
    }
    taking.reply([text("Read the Send and the message on the issue.")]);
    await session.settled();

    expect((await session.state()).sessionFile).toContain(sid);
    const journal = await session.journal();
    expect(journal.filter(userMessageTagged(send.id)), "the Send's typed turn").toHaveLength(1);
    expect(
      journal.filter(cardNaming(onIssue.id)),
      "the card of the message on the issue"
    ).toHaveLength(1);
  }
);

test.skipIf(skip)(
  "a host without typed input takes a person's Send as an untagged plain-text turn",
  async () => {
    const session = await startSession({ plugin: "untyped" });
    const sid = session.sid;
    const presence = session.requests.find(
      (request) => request.path === STAND_IN_SESSION && request.body.session_id === sid
    );
    expect(presence?.body.capabilities).toBeArray();
    expect(presence?.body.capabilities).not.toContain(SHELL_INPUT_CAPABILITY);
    const send = personMessage("SEND", "text");
    await session.send("text", send);
    const turn = await session.nextTurn("the turn the plain-text Send started");
    expect(carriesAsNewInput(turn.request, send.body)).toBe(true);
    turn.reply([text("Read the plain-text Send.")]);
    await session.settled();

    const journal = await session.journal();
    expect(
      journal.filter(userMessageUntagged(send.body)),
      "the plain-text turn, with no tag"
    ).toHaveLength(1);
    expect(journal.filter(userMessageTagged(send.id)), "a typed turn of the Send").toEqual([]);
    expect(journal.some(takeRecordNaming(send.id)), "the take record of the plain-text Send").toBe(
      true
    );
  }
);

test.skipIf(skip)(
  "a held `!` Send replies only after release, and `/model` and `/effort` report their results",
  async () => {
    const session = await startSession();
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
    await session.send("shell", shell);
    await session.until("the `!` command to start", async () =>
      (await Bun.file(started).exists()) ? true : undefined
    );
    await session.command({ type: "prompt", message: "While the command runs." });
    const running = await session.nextTurn("a request while the `!` command runs");
    expect(session.replied(shell.id), "a reply to the `!` command while it runs").toBe(false);
    running.reply([text("The command still runs.")]);
    await session.settled();
    const whileRunning = await session.journal();
    expect(
      whileRunning.filter(
        (entry) => takeRecordNaming(shell.id)(entry) || cardNaming(shell.id)(entry)
      ),
      "a take of the `!` command while it runs"
    ).toEqual([]);

    await writeFile(release, "");
    const shellReply = await session.reply(shell.id, "the `!` command's final reply");
    expect(shellReply.command_outcome).toBe("ran");
    expect(String(shellReply.body)).toContain(printed);
    await session.send("refused", refused);
    const refusedReply = await session.reply(refused.id, "the `/model` command's final reply");
    expect(refusedReply.command_outcome).toBe("refused");
    expect(String(refusedReply.body)).toStartWith("Unknown model: qzx-");
    await session.send("ended", ended);
    const endedReply = await session.reply(ended.id, "the `/effort` command's final reply");
    expect(endedReply.body).toBe("standin/standin-model has no adjustable thinking level.");
    expect("command_outcome" in endedReply, "an outcome on the `/effort` reply").toBe(false);
    await session.until("the take record of `/effort` after its reply", async () =>
      (await session.journal()).some(takeRecordNaming(ended.id)) ? true : undefined
    );
  }
);

test.skipIf(skip)(
  "a BTW runs in a side turn and posts its answer without entering the main conversation",
  async () => {
    const session = await startSession();
    const btw = personMessage("BTW", "side");
    const main = (turn: Turn): boolean => !isSelfCheck(turn.request);
    await session.command({ type: "prompt", message: "Start case b." });
    const first = await session.nextTurn("the first model request", main);

    await session.btw("side", btw);
    const side = await session.nextTurn("the BTW's side turn", (turn) => isSelfCheck(turn.request));
    expect(newestMessage(side.request.body)).toContain(btw.body);
    first.reply([call("read", { path: "." })]);
    const during = await session.nextTurn(
      "the run's next request while the side turn is held",
      main
    );
    expect(session.replied(btw.id), "the BTW's answer, before its side turn ended").toBe(false);

    const answer = `BTW-ANSWER-${randomUUID().slice(0, 8)}`;
    side.reply([text(answer)]);
    expect((await session.reply(btw.id, "the BTW's answer on Dispatch")).body).toBe(answer);
    during.reply([text("Read the run.")]);
    await session.settled();
    await session.until("the take record of the BTW after its reply", async () =>
      (await session.journal()).some(takeRecordNaming(btw.id)) ? true : undefined
    );

    const journal = await session.journal();
    expect(
      journal.filter((entry) => userMessageTagged(btw.id)(entry) || cardNaming(btw.id)(entry)),
      "a conversation message of the BTW, which enters none"
    ).toEqual([]);
  }
);

test.skipIf(skip)("a silent `/` Send runs once, records its take, and posts no reply", async () => {
  const session = await startSession({ silentCommand: true });
  await session.command({ type: "prompt", message: "Start the session before `/silent`." });
  const first = await session.nextTurn("the first model request");
  first.reply([text("The session is ready.")]);
  await session.settled();

  const silent: PersonMessage = { id: randomUUID(), body: SILENT_COMMAND };
  const ran = silentRanFile(session.root);
  await session.send("silent", silent);
  await session.until("the take record after the host ran `/silent`", async () =>
    (await session.journal()).some(takeRecordNaming(silent.id)) ? true : undefined
  );
  await session.settled();
  expect((await Bun.file(ran).text()).split("\n").filter((line) => line !== "")).toEqual(["ran"]);
  expect(session.replied(silent.id), "a reply to the command, which printed nothing").toBe(false);

  const journal = await session.journal();
  expect(
    journal.filter((entry) => userMessageTagged(silent.id)(entry) || cardNaming(silent.id)(entry)),
    "a conversation message of the command, which enters none"
  ).toEqual([]);
});

test.skipIf(skip)(
  "a held `/` Send runs alongside the current turn and records its take only after it ends",
  async () => {
    const session = await startSession({ heldCommand: true });
    const files = heldFiles(session.root);
    const held: PersonMessage = { id: randomUUID(), body: HELD_COMMAND };
    await writeFile(files.hold, "");
    cleanup.push(() => rm(files.hold, { force: true }));
    await session.command({ type: "prompt", message: "Start case h." });
    const first = await session.nextTurn("the running turn's first request");

    await session.send("held", held);
    await session.until("the host to start the `/held` command during the turn", async () =>
      (await Bun.file(files.started).exists()) ? true : undefined
    );
    first.reply([call("read", { path: "." })]);
    const during = await session.nextTurn("the running turn's next request after the hand-off");
    expect(await Bun.file(files.ran).exists(), "the `/held` command ended before the request").toBe(
      false
    );
    const whileRunning = await session.journal();
    during.reply([text("The command still runs.")]);

    await rm(files.hold, { force: true });
    await session.until("the host to end the `/held` command", async () =>
      (await Bun.file(files.ran).exists()) ? true : undefined
    );
    await session.until("the take record of the ended command", async () =>
      (await session.journal()).some(takeRecordNaming(held.id)) ? true : undefined
    );
    await session.settled();
    expect(session.replied(held.id), "a reply to the command, which printed nothing").toBe(false);
    expect(
      whileRunning.filter(takeRecordNaming(held.id)),
      "a take record of the command while it ran"
    ).toEqual([]);
  }
);

test.skipIf(skip)(
  "a Send addressed to a role arrives once as a card, not a typed turn",
  async () => {
    const session = await startSession();
    const roleSend = personMessage("ROLE", "card");
    await session.command({ type: "prompt", message: "Wait for the role's Send." });
    const before = await session.nextTurn("the initial request before the role's Send");
    expect(carriesAsNewInput(before.request, roleSend.body)).toBe(false);
    before.reply([text("Waiting.")]);
    await session.settled();

    await session.issueMessage("role-card", roleSend, { target: "role:reviewer" });
    const card = await session.nextTurn("the turn the role's card started");
    expect(carriesAsNewInput(card.request, roleSend.body)).toBe(true);
    card.reply([text("Read the role's Send.")]);
    await session.settled();

    const journal = await session.journal();
    expect(journal.filter(cardNaming(roleSend.id)), "the card of the role's Send").toHaveLength(1);
    expect(journal.filter(userMessageTagged(roleSend.id)), "a typed turn of it").toEqual([]);
    expect(
      session.requests.filter((request) =>
        request.path.startsWith(`/api/v1/messages/${roleSend.id}/deliveries/`)
      ),
      "an accept of the role's Send as a turn of the user's own"
    ).toEqual([]);
  }
);
