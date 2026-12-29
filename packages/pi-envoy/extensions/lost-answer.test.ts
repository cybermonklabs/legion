import { describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { runDispatchCli } from "@legion/envoy-client/dispatch-cli";
import {
  asMessageFrame,
  cardCommand,
  commandOf,
  DIRECT_POST,
  type DirectReplyStandIn,
  directReplyStandIn,
  ROUTE_TRIES,
} from "@legion/envoy-client/test/direct-reply-stand-in";
import { commentFrame } from "@legion/pi-shared/test/comment-frames";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { COMMAND_RECEIPT_ENTRY } from "../src/dispatch-command-receipts";
import { REPLAY_NOTICE_ENTRY } from "../src/missed-messages";
import { SHELL_COMMAND_LATE_REPLY } from "../src/typed-shell";
import { bootConsumer, SESSION } from "../test/consumer-delivery-session";
import {
  onPassClock,
  type PassClock,
  sessionContext,
  useExtensionHarness,
} from "../test/extension-harness";
import { inRow } from "../test/listener-stand-in";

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
const pendingCommand = (post: string, confirmedAt: number) => ({
  type: "custom",
  customType: COMMAND_RECEIPT_ENTRY,
  data: {
    session_id: SESSION,
    message_id: post,
    attempt: 1,
    state: "pending",
    body: SHELL_LINE,
    mode: "steer",
    confirmed_at_ms: confirmedAt,
  },
});
const expiredCommand = () => pendingCommand(DIRECT_POST, Date.now() - 60_000);
const PRINTING_LINE = "!printf 'once\\n' >> runs; printf ran";
const PRINTING_COMMAND = commentFrame({ session: SESSION, id: DIRECT_POST, body: PRINTING_LINE });

type Session = Awaited<ReturnType<typeof bootConsumer>>;

function boot(
  query: string,
  standIn: DirectReplyStandIn,
  {
    output = "",
    ...options
  }: {
    readonly output?: string;
    readonly entries?: readonly unknown[];
    readonly cwd?: string;
    readonly turn?: "streaming";
  } = {}
): Promise<Session> {
  return bootConsumer(query, {
    dispatch: (url, init) =>
      url.pathname.startsWith("/api/") ? standIn.fetchImpl(url, init) : undefined,
    ...options,
    runEphemeralTurn: async () => ({ replyText: ANSWER }),
    sendUserInput: async () => ({ handled: "command", output }),
  });
}

const notices = (session: Session) =>
  session.fixture.deliveries.filter(({ content }) => content.startsWith("Dispatch "));

async function throughRouteWaits(
  clock: PassClock,
  standIn: DirectReplyStandIn,
  from: number,
  waiting: () => void = () => undefined
): Promise<void> {
  await clock.wait(`try ${from} at Dispatch`, () => standIn.tries.length >= from);
  for (let attempt = from + 1; attempt < from + ROUTE_TRIES; attempt += 1) {
    waiting();
    await clock.steppingUntil(
      `try ${attempt} at Dispatch`,
      () => standIn.tries.length >= attempt,
      60_000,
      100
    );
  }
}

async function lostInTurn(
  clock: PassClock,
  standIn: DirectReplyStandIn,
  session: Session
): Promise<void> {
  session.relay(9, SIDE_QUESTION);
  await throughRouteWaits(clock, standIn, 1);
  await clock.wait("the held notice", () => session.heldNotices("did not store").length > 0);
}

async function handedBack(
  clock: PassClock,
  standIn: DirectReplyStandIn,
  session: Session,
  delivered: number
): Promise<void> {
  const tried = standIn.tries.length;
  const inbox = session.relay(9, PRINTING_COMMAND, { delivered });
  await clock.wait("the first try of this delivery", () => standIn.tries.length > tried);
  await clock.steppingUntil(
    "the frame to go back",
    () => session.replies(inbox).includes("nak"),
    60_000,
    100
  );
}

describe("an answer that Dispatch did not store, in Oh My Pi", () => {
  test(
    "a side question's answer is told after the last try, once and with no turn, and its command sends it again",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "older build");
      const session = await boot("lost-answer-btw", standIn);

      await onPassClock(async (clock) => {
        session.relay(9, SIDE_QUESTION);
        await throughRouteWaits(clock, standIn, 1, () => expect(notices(session)).toEqual([]));
        await clock.wait("the notice", () => notices(session).length > 0);
        await throughRouteWaits(clock, standIn, 5);
        await clock.turns(20, "a second notice");

        expect(standIn.tries.map(({ body }) => body)).toEqual([
          ...Array(4).fill(ANSWER),
          ...Array(4).fill(undefined),
        ]);
        const [notice] = notices(session);
        expect(notices(session)).toEqual([
          expect.objectContaining({
            customType: "envoy-message",
            options: { deliverAs: "steer", triggerTurn: false },
          }),
        ]);
        expect(notice?.content).toContain("did not store");
        expect(notice?.content).toContain(QUESTION);
        expect(notice?.content).toEndWith(`: ${cardCommand(SIDE_QUESTION, SESSION, ANSWER)}`);

        const again = async () => {
          const home = makeHome();
          let said = "";
          const print = (text: string): void => {
            said += text;
          };
          const code = await runDispatchCli(
            commandOf(notice?.content ?? ""),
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
        expect(notice?.content).toEndWith(`: ${cardCommand(frame, SESSION, ANSWER)}`);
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

  test(
    "a command's outcome is told with the command, after the last try and with no turn",
    inRow(async () => {
      const outcome = "Model set to anthropic/opus.";
      const standIn = directReplyStandIn(() => "older build", COMMAND);
      const session = await boot("lost-answer-command", standIn, { output: outcome });
      const frame = commentFrame({ session: SESSION, id: DIRECT_POST, body: COMMAND });

      await onPassClock(async (clock) => {
        session.relay(9, frame);
        await throughRouteWaits(clock, standIn, 1, () => expect(notices(session)).toEqual([]));
        await clock.wait("the notice", () => notices(session).length > 0);
        await throughRouteWaits(clock, standIn, 5);
        await clock.turns(20, "a second notice");

        expect(standIn.tries[0]).toMatchObject({ body: outcome, command_outcome: "ran" });
        expect(notices(session)).toHaveLength(1);
        const [notice] = notices(session);
        expect(notice?.options).toEqual({ deliverAs: "steer", triggerTurn: false });
        expect(notice?.content).toContain(COMMAND);
        expect(notice?.content).toEndWith(`: ${cardCommand(frame, SESSION, outcome)}`);
      });
    })
  );

  test(
    "an answer lost during a turn is told when that turn ends, once, before a heartbeat or a next turn",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "older build");
      const session = await boot("lost-answer-turn", standIn, { turn: "streaming" });

      await onPassClock(async (clock) => {
        await lostInTurn(clock, standIn, session);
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
    "a notice held when the process stopped is told before the first turn of the next one",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "older build");
      const stopped = await boot("lost-answer-stopped", standIn, { turn: "streaming" });
      await onPassClock((clock) => lostInTurn(clock, standIn, stopped));
      await stopped.stop();
      expect(notices(stopped)).toEqual([]);

      const session = await boot("lost-answer-resumed", standIn, { entries: stopped.entries() });
      expect(notices(session)).toEqual([]);
      await session.input("Go on.");

      expect(notices(session)).toHaveLength(1);
    })
  );

  test(
    "a shell command that came back too late brings no notice while its frame comes again and posts the reply",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "older build");
      const session = await boot("lost-answer-late", standIn, { entries: [expiredCommand()] });

      await onPassClock(async (clock) => {
        const first = session.relay(9, SHELL_COMMAND);
        await throughRouteWaits(clock, standIn, 1);
        await throughRouteWaits(clock, standIn, 5);
        await clock.wait("the frame to go back", () => session.replies(first).includes("nak"));
        await clock.turns(20, "a notice before the frame comes again");
        expect(notices(session)).toEqual([]);

        standIn.answers = () => "stored";
        const second = session.relay(9, SHELL_COMMAND, { delivered: 2 });
        await clock.wait("the relay's done", () => session.replies(second).includes("done"));
        await clock.turns(20, "a notice of a stored reply");

        expect(standIn.tries).toHaveLength(9);
        expect(standIn.tries.at(-1)).toMatchObject({
          body: SHELL_COMMAND_LATE_REPLY,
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
      `a late shell command's reply that Dispatch refused is told once the frame no longer comes again, where the word of the refusal ${word}`,
      inRow(async () => {
        const standIn = directReplyStandIn((attempt) =>
          attempt <= ROUTE_TRIES ? "older build" : answer
        );
        const session = await boot(`lost-answer-late-${answer}`, standIn, {
          entries: [expiredCommand()],
        });

        await onPassClock(async (clock) => {
          const inbox = session.relay(9, SHELL_COMMAND);
          await throughRouteWaits(clock, standIn, 1, () => expect(notices(session)).toEqual([]));
          await clock.wait("the relay's done", () => session.replies(inbox).includes("done"));
          await clock.wait("the notice", () => notices(session).length > 0);
          await clock.turns(20, "a second notice");

          expect(standIn.tries).toHaveLength(ROUTE_TRIES + 1);
          expect(notices(session)).toHaveLength(1);
          const [notice] = notices(session);
          expect(notice?.content).toContain("did not store the outcome of this command");
          expect(notice?.content).toContain(SHELL_COMMAND_LATE_REPLY);
        });
      })
    );
  }

  for (const { refusal, tries } of [
    { refusal: "unavailable", tries: 5 },
    { refusal: "unknown post", tries: 2 },
  ] as const) {
    test(
      `a shell command's output that Dispatch answered with "${refusal}" is sent again with each return of its frame, until it is stored, and the command runs once`,
      inRow(async () => {
        const cwd = makeHome();
        const standIn = directReplyStandIn(() => refusal, PRINTING_LINE);
        const session = await boot(`lost-answer-output-${tries}`, standIn, { cwd });

        await onPassClock(async (clock) => {
          await handedBack(clock, standIn, session, 1);
          await handedBack(clock, standIn, session, 2);
          standIn.answers = () => "stored";
          const stored = session.relay(9, PRINTING_COMMAND, { delivered: 3 });
          await clock.wait("the relay's done", () => session.replies(stored).includes("done"));
          const copy = session.relay(
            10,
            JSON.stringify({
              ...JSON.parse(PRINTING_COMMAND),
              event_id: "evt-copy",
              dedupe_key: "copy",
            })
          );
          await clock.wait("the copy's done", () => session.replies(copy).includes("done"));
          await clock.turns(20, "a try after the stored one");

          const first = standIn.tries.slice(0, tries);
          expect(first[0]).toMatchObject({
            body: `${PRINTING_LINE}\n\n\`\`\`\nran\n\`\`\``,
            command_outcome: "ran",
          });
          expect(standIn.tries).toEqual([...first, ...first, ...first.slice(0, 1)]);
          expect(readFileSync(join(cwd, "runs"), "utf8")).toBe("once\n");
          expect(notices(session)).toHaveLength(1);
        });
      })
    );
  }

  test(
    "the report of a shell that could not start is sent again when its frame comes again",
    inRow(async () => {
      const standIn = directReplyStandIn(() => "unknown post", PRINTING_LINE);
      const cwd = join(makeHome(), "gone");
      const session = await boot("lost-answer-no-shell", standIn, { cwd });

      await onPassClock(async (clock) => {
        await handedBack(clock, standIn, session, 1);
        standIn.answers = () => "stored";
        const stored = session.relay(9, PRINTING_COMMAND, { delivered: 2 });
        await clock.wait("the relay's done", () => session.replies(stored).includes("done"));

        expect(standIn.tries[0]).toMatchObject({ command_outcome: "refused" });
        expect(standIn.tries.slice(2)).toEqual(standIn.tries.slice(0, 1));
      });
    })
  );

  test(
    "a later process, which does not have the output, says that the result is unknown and runs nothing",
    inRow(async () => {
      const cwd = makeHome();
      const standIn = directReplyStandIn(() => "unknown post", PRINTING_LINE);
      const stopped = await boot("lost-answer-output-stopped", standIn, { cwd });
      await onPassClock((clock) => handedBack(clock, standIn, stopped, 1));
      await stopped.stop();

      standIn.answers = () => "stored";
      const session = await boot("lost-answer-output-resumed", standIn, {
        cwd,
        entries: stopped.entries(),
      });
      await onPassClock(async (clock) => {
        const inbox = session.relay(9, PRINTING_COMMAND, { delivered: 2 });
        await clock.wait("the relay's done", () => session.replies(inbox).includes("done"));

        const [answer, ...more] = standIn.tries.slice(2);
        expect(more).toEqual([]);
        expect(answer?.body).toContain("The result is unknown.");
        expect(answer).not.toHaveProperty("command_outcome");
        expect(readFileSync(join(cwd, "runs"), "utf8")).toBe("once\n");
      });
    })
  );

  test(
    "the newest 100 outcomes that Dispatch did not store are kept, and one that it stored takes no place",
    inRow(async () => {
      const posts = Array.from({ length: 103 }, () => randomUUID());
      const [first = "", second = "", third = "", fourth = ""] = posts;
      const sent = new Map<string, string>();
      let stores = false;
      const session = await bootConsumer("lost-answer-many", {
        cwd: join(makeHome(), "gone"),
        entries: posts.map((post) => pendingCommand(post, Date.now())),
        sendUserInput: async () => ({ handled: "prompt" }),
        dispatch: (url, init) => {
          const post = /\/comments\/([^/]+)\/direct-replies$/.exec(url.pathname)?.[1];
          if (post === undefined) return undefined;
          const { body } = JSON.parse(String(init?.body)) as { readonly body: string };
          sent.set(post, body);
          return stores
            ? Response.json({ id: "reply-1", body, reply_to: null }, { status: 201 })
            : Response.json({ code: "COMMENT_NOT_FOUND", error: "no such post" }, { status: 404 });
        },
      });
      const returned = async (post: string, answer: "nak" | "done") => {
        const frame = commentFrame({ session: SESSION, id: post, body: SHELL_LINE });
        const inbox = session.relay(posts.indexOf(post) + 1, frame, {
          delivered: answer === "nak" ? 1 : 2,
        });
        await until(`${answer} for ${post}`, () => session.replies(inbox).includes(answer));
      };
      const lose = async (lost: readonly string[]) => {
        stores = false;
        await Promise.all(lost.map((post) => returned(post, "nak")));
      };
      const store = async (post: string) => {
        stores = true;
        await returned(post, "done");
        return sent.get(post);
      };
      const report = "The command could not start";

      for (const post of posts.slice(0, 4)) await lose([post]);
      await lose(posts.slice(4, 100));
      expect(await store(second)).toContain(report);
      await lose(posts.slice(100, 101));
      expect(await store(first)).toContain(report);
      await lose(posts.slice(101));
      expect(await store(third)).toContain("The result is unknown.");
      expect(await store(fourth)).toContain(report);
    })
  );

  test(
    "a session that closed before the last try is told nothing, and nothing is kept for it",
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
        await throughRouteWaits(clock, standIn, 1);
        await throughRouteWaits(clock, standIn, 5);
        await clock.turns(20, "a notice in the next session");

        expect(notices(session)).toEqual([]);
        expect(
          session.fixture.entries.filter(({ customType }) => customType === REPLAY_NOTICE_ENTRY)
        ).toEqual([]);
      });
    })
  );
});
