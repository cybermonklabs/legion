import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { runDispatchCli } from "@legion/envoy-client/dispatch-cli";
import { COMMAND_LATE_REPLY } from "@legion/envoy-client/host/record-delivery";
import {
  asMessageFrame,
  cardCommand,
  commandOf,
  DIRECT_POST,
  type DirectReplyStandIn,
  directReplyStandIn,
  longestWait,
  ROUTE_TRIES,
} from "@legion/envoy-client/test/direct-reply-stand-in";
import { envoyPluginInterface } from "@legion/pi-shared/interface";
import { commentFrame } from "@legion/pi-shared/test/comment-frames";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { COMMAND_RECEIPT_ENTRY } from "../src/dispatch-command-receipts";
import { REPLAY_NOTICE_ENTRY } from "../src/missed-messages";
import { bootRecordedHost, ConfirmedJournal, personMail } from "../test/confirmed-host";
import { bootConsumer, peer, SESSION } from "../test/consumer-delivery-session";
import {
  onPassClock,
  type PassClock,
  sessionContext,
  useExtensionHarness,
} from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";
import { completionsIn } from "../test/stored-records";
import {
  UPGRADE_FRESH,
  UPGRADE_KEEP,
  upgradeKeptIDs,
  upgradeReplayEntries,
} from "../test/upgrade-notices";

useExtensionHarness();

const makeHome = temporaryDirectories("pi-envoy-lost-answer");

const QUESTION = "What blocks the release?";
const ANSWER = "The migration guard.\nIt waits for the second replica.";
const SIDE_QUESTION = commentFrame({
  session: SESSION,
  id: DIRECT_POST,
  body: QUESTION,
  mode: "btw",
});
const COMMAND = "/model anthropic/opus";
const SHELL_LINE = "!touch ran";
const SHELL_COMMAND = commentFrame({ session: SESSION, id: DIRECT_POST, body: SHELL_LINE });
const expiredCommand = () => ({
  type: "custom",
  customType: COMMAND_RECEIPT_ENTRY,
  data: {
    session_id: SESSION,
    message_id: DIRECT_POST,
    attempt: 1,
    state: "pending",
    body: SHELL_LINE,
    mode: "steer",
    confirmed_at_ms: Date.now() - 60_000,
  },
});

const COMMAND_POST = commentFrame({ session: SESSION, id: DIRECT_POST, body: COMMAND });
const OUTCOME = "Model set to anthropic/opus.";
const MINUTE = 60_000;
const ANSWERS = [
  { name: "a side question's answer", frame: SIDE_QUESTION, said: { body: ANSWER } },
  {
    name: "a command's outcome",
    frame: COMMAND_POST,
    said: { body: OUTCOME, command_outcome: "ran" },
  },
] as const;

type Session = Awaited<ReturnType<typeof bootConsumer>>;

function boot(
  query: string,
  standIn: DirectReplyStandIn,
  options: Pick<
    NonNullable<Parameters<typeof bootConsumer>[1]>,
    "dispatch" | "entries" | "losesRow" | "refuseEntry" | "sendUserInput" | "turn"
  > = {}
): Promise<Session> {
  return bootConsumer(query.replaceAll("/", "-"), {
    dispatch: (url, init) =>
      url.pathname.startsWith("/api/") ? standIn.fetchImpl(url, init) : undefined,
    runEphemeralTurn: async () => ({ replyText: ANSWER }),
    sendUserInput: async () => ({ handled: "command", output: OUTCOME }),
    ...options,
  });
}

const notices = (session: Session) =>
  session.fixture.deliveries.filter(({ content }) => !content.startsWith("envoy:"));

async function endBetweenTries(
  clock: PassClock,
  standIn: DirectReplyStandIn,
  session: Session
): Promise<void> {
  await clock.steps(2 * MINUTE, 1_000);
  const tried = standIn.tries.length;
  await clock.steppingUntil(
    "one more try to reach Dispatch",
    () => standIn.tries.length > tried,
    2 * MINUTE,
    1_000
  );
  await clock.stepping("the session's end", session.stop(), MINUTE);
}

async function lostInTurn(clock: PassClock, session: Session): Promise<void> {
  session.relay(9, SIDE_QUESTION);
  await clock.wait("the held notice", () => session.heldNotices("did not store").length > 0);
}

describe("an answer that Dispatch did not store, in Oh My Pi", () => {
  test(
    "a side question's refused answer is told once and with no turn, and its command sends it again",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "refused");
      const session = await boot("lost-answer-btw", standIn);

      await onPassClock(async (clock) => {
        session.relay(9, SIDE_QUESTION);
        await clock.wait("the notice", () => notices(session).length > 0);
        await clock.steps(2 * MINUTE, 1_000);

        expect(standIn.tries.map(({ body }) => body)).toEqual([ANSWER]);
        const [notice] = notices(session);
        expect(notices(session)).toEqual([
          expect.objectContaining({
            customType: "envoy-message",
            options: { deliverAs: "steer", triggerTurn: false },
          }),
        ]);
        expect(notice?.content).toContain("did not store");
        expect(notice?.content).toContain(QUESTION);
        expect(notice?.content).toContain(ANSWER);
        expect(notice?.content).toEndWith(`: ${cardCommand(SIDE_QUESTION, SESSION)}`);

        const again = async () => {
          const home = makeHome();
          let said = "";
          const print = (text: string): void => {
            said += text;
          };
          const code = await runDispatchCli(
            commandOf(notice?.content ?? "", ANSWER),
            {
              ...process.env,
              HOME: home,
              DISPATCH_HOST: "omp",
              DISPATCH_SESSION_ID: SESSION,
              DISPATCH_STATE_DIR: home,
            },
            {
              stdout: print,
              stderr: print,
              readText: (path) => readFileSync(path, "utf-8"),
              cwd: home,
              fetchImpl: standIn.fetchImpl,
            }
          );
          return { code, said };
        };
        standIn.answers = () => "stored";
        expect((await clock.waitOn("the command's post", again())).code).toBe(0);
        expect(standIn.tries.at(-1)?.body).toBe(ANSWER);
      });
    })
  );

  test(
    "an answer to a post in the form of a message is told after Dispatch refused it, with the command of its card",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "unknown post");
      const session = await boot("lost-answer-message", standIn);
      const frame = asMessageFrame(SIDE_QUESTION);

      await onPassClock(async (clock) => {
        session.relay(9, frame);
        await clock.wait("the notice", () => notices(session).length > 0);
        await clock.turns(20, "a second notice");

        expect(standIn.tries.map(({ body }) => body)).toEqual([ANSWER, undefined]);
        expect(notices(session)).toHaveLength(1);
        const [notice] = notices(session);
        expect(notice?.options).toEqual({ deliverAs: "steer", triggerTurn: false });
        expect(notice?.content).toContain("did not store your answer");
        expect(notice?.content).toContain(ANSWER);
        expect(notice?.content).toEndWith(`: ${cardCommand(frame, SESSION)}`);
      });
    })
  );

  test(
    "an answer that a later try stores brings no notice",
    inRow(async () => {
      const standIn = directReplyStandIn((attempt) => (attempt === 1 ? "unavailable" : "stored"));
      const session = await boot("lost-answer-healed", standIn);

      await onPassClock(async (clock) => {
        const inbox = session.relay(9, SIDE_QUESTION);
        await clock.wait("the first try", () => standIn.tries.length === 1);
        await clock.steppingUntil("the second try", () => standIn.tries.length === 2, 60_000, 100);
        await clock.wait("the relay's done", () => session.replies(inbox).includes("done"));

        expect(standIn.tries).toHaveLength(2);
        expect(notices(session)).toEqual([]);
      });
    })
  );

  // If this test fails because it is brittle, delete it.
  test(
    "an answer whose write landed is said to be stored perhaps, with the command that reads the conversation",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "landed");
      const session = await boot("lost-answer-landed", standIn);

      await onPassClock(async (clock) => {
        session.relay(9, SIDE_QUESTION);
        await clock.wait("the notice", () => notices(session).length > 0);

        const [notice] = notices(session);
        expect(standIn.tries).toHaveLength(1);
        expect(notice?.content).not.toContain("did not store");
        expect(notice?.content).toContain("may have stored");
        expect(notice?.content).toContain(`dispatch read --comment ${DIRECT_POST}`);
        expect(notice?.content).toContain(ANSWER);
      });
    })
  );

  for (const { name, frame, said } of ANSWERS) {
    test(
      `${name} that Dispatch refuses for good is told once and recorded as failed, and its next delivery does nothing`,
      inRow(async () => {
        const standIn = directReplyStandIn(() => "refused", COMMAND);
        const session = await boot(`refused-${said.body}`, standIn);

        await onPassClock(async (clock) => {
          const first = session.relay(9, frame);
          await clock.wait("the relay's done", () => session.replies(first).includes("done"));
          const tried = standIn.tries.length;
          const again = session.relay(9, frame, { delivered: 2 });
          await clock.wait("the repeat's done", () => session.replies(again).includes("done"));
          await clock.steps(2 * MINUTE, 1_000);

          expect(standIn.tries[0]).toMatchObject(said);
          expect(standIn.tries).toHaveLength(tried);
          const [notice, ...others] = notices(session);
          expect(others).toEqual([]);
          expect(notice?.options).toEqual({ deliverAs: "steer", triggerTurn: false });
          expect(notice?.content).toContain(said.body);
          expect(notice?.content).toEndWith(`: ${cardCommand(frame, SESSION)}`);
          expect(completionsIn(session.entries()).map(({ outcome }) => outcome.kind)).toEqual([
            "failed",
          ]);
        });
      })
    );

    test.each([
      ["older build", 9],
      ["unavailable", 12],
    ] as const)(
      `${name} waits out an outage (%s, %i minutes) with its delivery open, and is stored once with no notice`,
      (outage, minutes) =>
        inRow(async () => {
          const standIn = directReplyStandIn(() => outage, COMMAND);
          const session = await boot(`outage-${outage}-${said.body}`, standIn);

          await onPassClock(async (clock) => {
            const inbox = session.relay(9, frame);
            await clock.steps(minutes * MINUTE, 1_000);
            expect(session.replies(inbox)).toContain("progress");
            expect(session.replies(inbox)).not.toContain("nak");

            const before = standIn.tries.length;
            standIn.answers = () => "stored";
            await clock.steppingUntil(
              "the relay's done",
              () => session.replies(inbox).includes("done"),
              10 * MINUTE,
              1_000
            );

            expect(standIn.tries).toHaveLength(before + 1);
            for (const sent of standIn.tries) expect(sent).toMatchObject(said);
            expect(notices(session)).toEqual([]);
          });
        })()
    );

    test.each([
      ["not signed in", "The sign-in of this session is not accepted"],
      ["proxy refused", "The sign-in of this session is not accepted"],
      ["older build", "An older build of Dispatch is running"],
    ] as const)(
      `${name} that Dispatch cannot take yet (%s) is told once, after ten minutes, and is stored by itself`,
      (refusal, reason) =>
        inRow(async () => {
          const standIn = directReplyStandIn(() => refusal, COMMAND);
          const session = await boot(`waits-${refusal}-${said.body}`, standIn);

          await onPassClock(async (clock) => {
            const inbox = session.relay(9, frame);
            await clock.steps(9 * MINUTE, 1_000);
            expect(notices(session)).toEqual([]);
            await clock.steps(16 * MINUTE, 1_000);

            const before = standIn.tries.length;
            standIn.answers = () => "stored";
            await clock.steppingUntil(
              "the relay's done",
              () => session.replies(inbox).includes("done"),
              10 * MINUTE,
              1_000
            );

            expect(standIn.tries).toHaveLength(before + 1);
            expect(standIn.tries.at(-1)).toMatchObject(said);
            const [notice, ...others] = notices(session);
            expect(others).toEqual([]);
            expect(notice?.content).toStartWith(reason);
            expect(notice?.content).toContain(DIRECT_POST);
            expect(notice?.content).toContain(said.body);
          });
        })()
    );

    test(
      `${name} that waits holds up no other mail, which shows in its order`,
      inRow(async () => {
        const standIn = directReplyStandIn(() => "unavailable", COMMAND);
        const session = await boot(`waits-${said.body}`, standIn);
        const labels = ["one", "two", "three"];

        await onPassClock(async (clock) => {
          const waiting = session.relay(9, frame);
          await clock.steppingUntil(
            "a wait of a minute between two tries",
            () => longestWait(standIn) >= MINUTE,
            60 * MINUTE,
            1_000
          );
          const inboxes = labels.map((label, index) => session.relay(10 + index, peer(label)));
          await clock.wait("the other mail's done", () =>
            inboxes.every((inbox) => session.replies(inbox).includes("done"))
          );

          const shown = session.cards("peer message ").map(({ details }) => details?.event_id);
          expect(shown).toEqual(labels.map((label) => `evt-${label}`));
          expect(session.replies(waiting)).not.toContain("done");
        });
      })
    );
  }

  test(
    "a command whose session ended in an outage is told as not known by the next one, which does not run it again",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "unavailable", COMMAND);
      const ended = await boot("ended-command", standIn);
      await onPassClock(async (clock) => {
        ended.relay(9, COMMAND_POST);
        await endBetweenTries(clock, standIn, ended);
      });
      standIn.answers = () => "stored";
      let ran = 0;
      const session = await boot("ended-command-next", standIn, {
        entries: ended.entries(),
        sendUserInput: async () => {
          ran += 1;
          return { handled: "command", output: OUTCOME };
        },
      });

      await onPassClock(async (clock) => {
        const inbox = session.relay(9, COMMAND_POST, { delivered: 2 });
        await clock.wait("the relay's done", () => session.replies(inbox).includes("done"));

        expect(ran).toBe(0);
        expect(standIn.tries.at(-1)?.body).toContain("Ask the session first");
        expect([...notices(ended), ...notices(session)]).toEqual([]);
      });
    })
  );

  test(
    "a side question whose session ended in an outage is one card of the next one, which does not ask it again",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "unavailable");
      const ended = await boot("ended-btw", standIn);
      await onPassClock(async (clock) => {
        ended.relay(9, SIDE_QUESTION);
        await endBetweenTries(clock, standIn, ended);
      });
      standIn.answers = () => "stored";
      const tried = standIn.tries.length;
      const session = await boot("ended-btw-next", standIn, { entries: ended.entries() });

      await onPassClock(async (clock) => {
        const inbox = session.relay(9, SIDE_QUESTION, { delivered: 2 });
        await clock.wait("the relay's done", () => session.replies(inbox).includes("done"));
        await clock.steps(MINUTE, 1_000);

        expect(standIn.tries).toHaveLength(tried);
        expect(session.cards(QUESTION)).toHaveLength(1);
        expect([...notices(ended), ...notices(session)]).toEqual([]);
      });
    })
  );

  test(
    "a refused outcome is told before its record, so a kill between them leaves the person or the agent told",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "refused", COMMAND);
      const toldAtRecord: number[] = [];
      const killed: Session = await boot("killed-command", standIn, {
        refuseEntry: (_, data) => {
          if (!JSON.stringify(data).includes('"kind":"completion"')) return false;
          toldAtRecord.push(notices(killed).length);
          return true;
        },
      });
      await onPassClock(async (clock) => {
        killed.relay(9, COMMAND_POST);
        await clock.wait("the record's first try", () => toldAtRecord.length > 0);
        await clock.stepping("the process's end", killed.stop(), MINUTE);
      });
      expect(toldAtRecord[0]).toBe(1);
      expect(completionsIn(killed.entries())).toEqual([]);

      standIn.answers = () => "stored";
      const session = await boot("killed-command-next", standIn, { entries: killed.entries() });
      await onPassClock(async (clock) => {
        const inbox = session.relay(9, COMMAND_POST, { delivered: 2 });
        await clock.wait("the relay's done", () => session.replies(inbox).includes("done"));

        expect(standIn.tries.at(-1)?.body).toContain("Ask the session first");
      });
    })
  );

  test(
    "a notice is saved before the answer's record, so a kill before its row leaves it to the next start, which shows it once",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "refused");
      const savedAtRecord: number[] = [];
      const killed: Session = await boot("notice-unwritten", standIn, {
        losesRow: ({ content }) => content.includes("did not store"),
        refuseEntry: (_, data) => {
          if (JSON.stringify(data).includes('"kind":"completion"')) {
            savedAtRecord.push(killed.heldNotices("did not store").length);
          }
          return false;
        },
      });
      await onPassClock(async (clock) => {
        const inbox = killed.relay(9, SIDE_QUESTION);
        await clock.wait("the relay's done", () => killed.replies(inbox).includes("done"));
      });
      await killed.stop();
      expect(notices(killed)).toHaveLength(1);
      expect(savedAtRecord).toEqual([1]);

      const next = await boot("notice-unwritten-next", standIn, { entries: killed.entries() });
      await next.input("Go on.");
      await next.stop();
      expect(notices(next)).toHaveLength(1);

      const last = await boot("notice-written", standIn, {
        entries: next.entries().filter((entry) => !JSON.stringify(entry).includes('"handed":true')),
      });
      await last.input("And then?");
      expect(notices(last)).toEqual([]);
    })
  );

  test(
    "a notice that two kills in a row kept out of the conversation is shown by the third process",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "refused");
      const losesRow = ({ content }: { readonly content: string }) =>
        content.includes("did not store");
      const first = await boot("notice-lost-first", standIn, { losesRow });
      await onPassClock(async (clock) => {
        const inbox = first.relay(9, SIDE_QUESTION);
        await clock.wait("the relay's done", () => first.replies(inbox).includes("done"));
      });
      await first.stop();

      const second = await boot("notice-lost-second", standIn, {
        entries: first.entries(),
        losesRow,
      });
      await second.input("Go on.");
      await second.stop();
      expect(notices(second)).toHaveLength(1);

      const third = await boot("notice-lost-third", standIn, { entries: second.entries() });
      await third.input("And then?");
      expect(notices(third)).toHaveLength(1);
    })
  );

  test(
    "a notice whose row stands is not shown again after a kill before the answer's record",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "refused", COMMAND);
      let refusals = 0;
      const killed = await boot("notice-stands", standIn, {
        refuseEntry: (_, data) => {
          if (!JSON.stringify(data).includes('"kind":"completion"')) return false;
          refusals += 1;
          return true;
        },
      });
      await onPassClock(async (clock) => {
        killed.relay(9, COMMAND_POST);
        await clock.wait("the record's first try", () => refusals > 0);
        await clock.stepping("the process's end", killed.stop(), MINUTE);
      });
      expect(notices(killed)).toHaveLength(1);
      const tried = standIn.tries.length;

      const next = await boot("notice-stands-next", standIn, { entries: killed.entries() });
      await onPassClock(async (clock) => {
        const inbox = next.relay(9, COMMAND_POST, { delivered: 2 });
        await clock.wait("the relay's done", () => next.replies(inbox).includes("done"));
      });
      expect(standIn.tries.length).toBeGreaterThan(tried);
      expect(notices(next)).toEqual([]);
    })
  );

  test(
    "an answer lost during a turn is told when that turn ends, once, before a heartbeat or a next turn",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "refused");
      const session = await boot("lost-answer-turn", standIn, { turn: "streaming" });

      await onPassClock(async (clock) => {
        await lostInTurn(clock, session);
        await clock.run("a prompt queued behind the turn", session.input("And then?"));
        await clock.run("an end the host goes on from", session.endTurn({ willContinue: true }));
        expect(notices(session)).toEqual([]);

        await clock.run("the turn's end", session.endTurn());
        expect(notices(session)).toEqual([
          expect.objectContaining({ options: { deliverAs: "steer", triggerTurn: false } }),
        ]);

        await clock.run("the next prompt", session.input("Go on."));
        await session.tick(clock);
        expect(notices(session)).toHaveLength(1);
      });
    })
  );

  test(
    "only actionable pending notices reach the next turn on an upgrade",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "refused");
      const s = await boot("old-plugin-held", standIn, { entries: upgradeReplayEntries() });
      const delivered = () => s.fixture.deliveries.map((d) => d.content);
      expect(delivered()).toHaveLength(0);
      await s.input("Go on.");
      expect(delivered()).toEqual(UPGRADE_KEEP);
      await s.input("Go on again.");
      expect(delivered()).toEqual(UPGRADE_KEEP);
      const handedIDs = s
        .entries()
        .filter((e: any) => e.customType === REPLAY_NOTICE_ENTRY && e.data?.handed === true)
        .map((e: any) => String(e.data.id));
      for (const id of upgradeKeptIDs()) {
        expect(handedIDs).toContain(id);
      }

      const fresh = {
        type: "custom",
        customType: REPLAY_NOTICE_ENTRY,
        data: { id: "fresh-1", content: UPGRADE_FRESH },
      };
      const resumed = await boot("old-plugin-held-resumed", standIn, {
        entries: [...s.entries(), fresh],
      });
      expect(resumed.fixture.deliveries).toHaveLength(0);
      await resumed.input("One more.");
      expect(resumed.fixture.deliveries.map((d) => d.content)).toEqual([UPGRADE_FRESH]);
    })
  );

  test(
    "a notice held when the process stopped is told before the first turn of the next one",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "refused");
      const stopped = await boot("lost-answer-stopped", standIn, { turn: "streaming" });
      await onPassClock((clock) => lostInTurn(clock, stopped));
      await stopped.stop();
      expect(notices(stopped)).toEqual([]);

      const session = await boot("lost-answer-resumed", standIn, { entries: stopped.entries() });
      expect(notices(session)).toEqual([]);
      await session.input("Go on.");

      expect(notices(session)).toHaveLength(1);
    })
  );

  test(
    "a refused answer whose notice the session could neither show nor save is not recorded, and its delivery goes back",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "refused");
      const session = await boot("lost-answer-unkept", standIn, {
        turn: "streaming",
        refuseEntry: (customType) => customType === REPLAY_NOTICE_ENTRY,
      });

      await onPassClock(async (clock) => {
        const inbox = session.relay(9, SIDE_QUESTION);
        await clock.wait("the relay's answer", () =>
          session.replies(inbox).some((reply) => reply === "nak" || reply === "done")
        );
        expect(session.replies(inbox)).toContain("nak");
        expect(completionsIn(session.entries())).toEqual([]);

        await clock.run("the turn's end", session.endTurn());
        expect(notices(session)).toHaveLength(1);
      });
    })
  );

  test(
    "a sign-in notice that the session can neither show nor save ends no try: the message stays open, and the answer is stored once the sign-in is back",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "not signed in");
      let refused = 0;
      const session = await boot("sign-in-unkept", standIn, {
        turn: "streaming",
        refuseEntry: (customType) => {
          if (customType !== REPLAY_NOTICE_ENTRY) return false;
          refused += 1;
          return true;
        },
      });

      await onPassClock(async (clock) => {
        const inbox = session.relay(9, SIDE_QUESTION);
        await clock.steppingUntil(
          "the notice that is not saved",
          () => refused > 0,
          60 * MINUTE,
          1_000
        );
        expect(session.replies(inbox)).toContain("progress");
        expect(session.replies(inbox)).not.toContain("nak");

        standIn.answers = () => "stored";
        await clock.steppingUntil(
          "the relay's done",
          () => session.replies(inbox).includes("done"),
          10 * MINUTE,
          1_000
        );
        expect(standIn.tries.at(-1)?.body).toBe(ANSWER);
        expect(completionsIn(session.entries()).map(({ outcome }) => outcome.kind)).toEqual([
          "answered-side-question",
        ]);

        await clock.run("the turn's end", session.endTurn());
        expect(notices(session)).toEqual([
          expect.objectContaining({ content: expect.stringContaining("not accepted") }),
        ]);
      });
    })
  );

  test(
    "a shell command that came back too late waits with its reply while Dispatch does not store it, and brings no notice",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "older build");
      const session = await boot("lost-answer-late", standIn, { entries: [expiredCommand()] });

      await onPassClock(async (clock) => {
        const inbox = session.relay(9, SHELL_COMMAND);
        await clock.steppingUntil(
          "more tries than one send makes",
          () => standIn.tries.length > ROUTE_TRIES,
          60 * MINUTE,
          1_000
        );
        expect(session.replies(inbox)).not.toContain("nak");

        standIn.answers = () => "stored";
        await clock.steppingUntil(
          "the relay's done",
          () => session.replies(inbox).includes("done"),
          10 * MINUTE,
          1_000
        );

        expect(standIn.tries.at(-1)).toMatchObject({
          body: COMMAND_LATE_REPLY,
          command_outcome: "not_sent",
        });
        expect(notices(session)).toEqual([]);
      });
    })
  );

  for (const { answer, word } of [
    { answer: "stored", word: "is stored" },
    { answer: "landed", word: "lands with no answer" },
  ] as const) {
    test(
      `a late shell command's reply that Dispatch refused is told once, where the word of the refusal ${word}`,
      inRow(async () => {
        const standIn = directReplyStandIn((attempt) => (attempt === 1 ? "refused" : answer));
        const session = await boot(`lost-answer-late-${answer}`, standIn, {
          entries: [expiredCommand()],
        });

        await onPassClock(async (clock) => {
          const inbox = session.relay(9, SHELL_COMMAND);
          await clock.wait("the relay's done", () => session.replies(inbox).includes("done"));
          await clock.wait("the notice", () => notices(session).length > 0);
          await clock.turns(20, "a second notice");

          expect(standIn.tries).toHaveLength(2);
          expect(notices(session)).toHaveLength(1);
          const [notice] = notices(session);
          expect(notice?.content).toContain("did not store the outcome of this command");
          expect(notice?.content).toContain(COMMAND_LATE_REPLY);
        });
      })
    );
  }

  test(
    "an answer that waits costs Dispatch no more than one request a minute",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "unavailable");
      const session = await boot("one-request-a-minute", standIn);

      await onPassClock(async (clock) => {
        session.relay(9, SIDE_QUESTION);
        await clock.steppingUntil(
          "ten tries",
          () => standIn.triedAt.length >= 10,
          60 * MINUTE,
          1_000
        );
        const waited = standIn.triedAt
          .slice(1)
          .map((at, index) => at - (standIn.triedAt[index] ?? at));
        expect(waited.filter((ms, index) => ms < Math.min(1_000 * 2 ** index, MINUTE))).toEqual([]);
      });
    })
  );

  test(
    "the session that is open is told nothing of another session's answer, which is sent until Dispatch stores it",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "older build");
      const session = await boot("lost-answer-closed", standIn);

      await onPassClock(async (clock) => {
        session.relay(9, SIDE_QUESTION);
        await clock.wait("the first try", () => standIn.tries.length === 1);
        await session.fixture.handlers.get("session_switch")?.(
          { reason: "new" },
          { ...sessionContext("ses_after"), hasPendingMessages: () => false, isIdle: () => true }
        );
        await clock.steppingUntil(
          "more tries than one send makes",
          () => standIn.tries.length > ROUTE_TRIES,
          60 * MINUTE,
          1_000
        );
        const tried = standIn.tries.length;

        standIn.answers = () => "stored";
        await clock.steppingUntil(
          "the try that Dispatch stores",
          () => standIn.tries.length > tried,
          60 * MINUTE,
          1_000
        );
        await clock.steps(4 * MINUTE, 1_000);
        expect(standIn.tries).toHaveLength(tried + 1);
        expect(standIn.tries.at(-1)?.body).toBe(ANSWER);
        expect(notices(session)).toEqual([]);
        expect(
          session.fixture.entries.filter(({ customType }) => customType === REPLAY_NOTICE_ENTRY)
        ).toEqual([]);
      });
    })
  );

  test(
    "a controller's refusal waits out an outage with its delivery open, and is stored once",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "unavailable");
      const session = await boot("controller-refusal", standIn, {
        dispatch: (url, init) =>
          url.pathname === `/api/v2/comments/${DIRECT_POST}`
            ? Response.json(
                { code: "COMMENT_NOT_FOUND", error: "no such comment" },
                { status: 404 }
              )
            : url.pathname.startsWith("/api/")
              ? standIn.fetchImpl(url, init)
              : undefined,
      });
      envoyPluginInterface().roleClaim.controllerProcess = true;

      await onPassClock(async (clock) => {
        const inbox = session.relay(9, COMMAND_POST);
        await clock.steps(5 * MINUTE, 1_000);
        expect(session.replies(inbox)).not.toContain("done");
        expect(session.replies(inbox)).not.toContain("nak");

        const before = standIn.tries.length;
        standIn.answers = () => "stored";
        await clock.steppingUntil(
          "the relay's done",
          () => session.replies(inbox).includes("done"),
          10 * MINUTE,
          1_000
        );

        expect(standIn.tries).toHaveLength(before + 1);
        expect(standIn.tries.at(-1)).toMatchObject({
          error: "The controller could not read your request in Dispatch.",
        });
        expect(completionsIn(session.entries()).map(({ outcome }) => outcome.kind)).toEqual([
          "refused",
        ]);
      });
    })
  );
});

const DOWN = { status: 503, code: "UNAVAILABLE" } as const;
const FORBIDDEN = { status: 403, code: "REPLY_FORBIDDEN" } as const;

async function hostWithNoReply(label: string) {
  const dispatch = new RecordedDispatch();
  dispatch.refusesReplies = DOWN;
  const left = new ConfirmedJournal();
  const other = new ConfirmedJournal([], "ses_other");
  const runs: string[] = [];
  const host = await bootRecordedHost(label, left, {
    cwd: makeHome(),
    dispatch,
    runEphemeralTurn: async () => {
      runs.push("side question");
      return { replyText: ANSWER };
    },
    sendUserInput: async () => {
      runs.push("command");
      return { handled: "command", output: OUTCOME };
    },
  });
  const leave = async (clock: PassClock, raw: string): Promise<void> => {
    const inbox = host.relay(1, raw);
    await clock.wait("the answer's first try", () => dispatch.refusedReplies.length > 0);
    await clock.stepping("the session's leaving", host.switchTo(other, "new"), MINUTE);
    expect(host.settled(inbox)).toEqual(["nak"]);
    await clock.steps(2 * MINUTE, 1_000);
  };
  const comeBack = async (clock: PassClock, raw: string) => {
    const back = left.reopened();
    await clock.stepping("the session's return", host.switchTo(back, "resume"), MINUTE);
    const inbox = host.relay(1, raw, { delivered: 2 });
    const settled = (): Promise<void> =>
      clock.steppingUntil(
        "the second delivery's end",
        () => host.settled(inbox).length > 0,
        5 * MINUTE,
        1_000
      );
    return { back, inbox, settled };
  };
  return { comeBack, dispatch, host, leave, other, runs };
}

describe("an answer that waits belongs to its session, not to the time that the session is open", () => {
  for (const { name, label, mail, said, outcome, ran } of [
    {
      name: "a side question's answer",
      label: "question",
      mail: { mode: "btw", body: QUESTION },
      said: { body: ANSWER },
      outcome: "answered-side-question",
      ran: ["side question"],
    },
    {
      name: "a slash command's outcome",
      label: "slash",
      mail: { body: COMMAND },
      said: { body: OUTCOME, command_outcome: "ran" },
      outcome: "answered-command",
      ran: ["command"],
    },
    {
      name: "a shell command's report",
      label: "shell",
      mail: { body: "!echo one" },
      said: { body: expect.stringContaining("one"), command_outcome: "ran" },
      outcome: "answered-command",
      ran: [],
    },
  ] as const) {
    for (const stored of ["while it is away", "after it came back"] as const) {
      test(
        `${name} waits when its session is left, and Dispatch gets it once, ${stored}`,
        inRow(async () => {
          const { comeBack, dispatch, host, leave, runs } = await hostWithNoReply(
            `left-${label}-${stored.replaceAll(" ", "-")}`
          );
          const raw = personMail(mail);

          await onPassClock(async (clock) => {
            await leave(clock, raw);
            if (stored === "while it is away") {
              dispatch.refusesReplies = undefined;
              await clock.steppingUntil(
                "the answer at Dispatch",
                () => dispatch.replies.length > 0,
                5 * MINUTE,
                1_000
              );
            }
            const { back, inbox, settled } = await comeBack(clock, raw);
            if (stored === "after it came back") {
              await clock.steps(MINUTE, 1_000);
              expect(host.settled(inbox)).toEqual([]);
              dispatch.refusesReplies = undefined;
            }
            await settled();
            await clock.steps(2 * MINUTE, 1_000);

            expect(host.settled(inbox)).toEqual(["done"]);
            expect(dispatch.replies.map(({ body }) => body)).toEqual([
              expect.objectContaining(said),
            ]);
            expect(runs).toEqual([...ran]);
            expect(completionsIn(back.rows).map((saved) => saved.outcome.kind)).toEqual([outcome]);
            expect(host.shown(QUESTION)).toEqual([]);
          });
        })
      );
    }
  }

  for (const { name, label, mail, said } of [
    {
      name: "a side question's answer",
      label: "question",
      mail: { mode: "btw", body: QUESTION },
      said: ANSWER,
    },
    { name: "a slash command's outcome", label: "slash", mail: { body: COMMAND }, said: OUTCOME },
  ] as const) {
    test(
      `${name} that Dispatch refuses for good while its session is left is told in that session alone, once it is back, and then recorded`,
      inRow(async () => {
        const { comeBack, dispatch, host, leave, other } = await hostWithNoReply(
          `left-refused-${label}`
        );
        const raw = personMail(mail);
        const told = () => host.shown("may have stored");

        await onPassClock(async (clock) => {
          await leave(clock, raw);
          dispatch.refusesReplies = FORBIDDEN;
          await clock.steppingUntil(
            "the refusal",
            () => dispatch.refusedReplies.some(({ code }) => code === FORBIDDEN.code),
            5 * MINUTE,
            1_000
          );
          await clock.steps(MINUTE, 1_000);
          expect(told()).toEqual([]);

          const { back, inbox, settled } = await comeBack(clock, raw);
          await settled();
          await clock.steps(MINUTE, 1_000);

          expect(host.settled(inbox)).toEqual(["done"]);
          expect(told()).toHaveLength(1);
          expect(told()[0]?.content).toContain(said);
          expect(other.cards("may have stored")).toEqual([]);
          expect(completionsIn(back.rows).map((saved) => saved.outcome.kind)).toEqual(["failed"]);
        });
      })
    );
  }
});
