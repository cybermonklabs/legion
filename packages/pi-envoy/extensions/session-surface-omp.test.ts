import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { realpathSync } from "node:fs";
import * as path from "node:path";
import { SHELL_OUTPUT_MAX } from "@legion/contracts/agent-stream";
import type { Cleanup, Request } from "@legion/pi-shared/test/omp-harness";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { timeLeft } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { DISPATCH_FIRST_ENTRY } from "../src/transcript-messages";
import { COMMAND_GUARD_MS } from "../test/command-guard";
import { NO_WINDOW_MODEL } from "../test/no-window-provider";
import {
  CONTEXT_INTERVAL_MS,
  contextFrames,
  conversation,
  createSurfaceFixture,
  framesFor,
  frameText,
  messageFrames,
  messagesOf,
  RpcStateSchema,
  runSteps,
  type SurfaceSession,
  settledReading,
  skip,
  text,
} from "../test/session-surface-omp-fixture";

const { startSession, caseCleanup } = createSurfaceFixture();
const SHELL_LIMIT_MS = 2_000;
const DEFAULT_SHELL_LIMIT_MS = 120_000;

// A switch to a model with no context window takes the ring away (dispatch://INFRA-4325): the
// next turn's start reads a window of zero (`getContextUsage`), and the publisher sends the
// clearing frame in the reading's place, so a viewer drawing the earlier reading drops it and a
// view that opens later draws none. The pin's models.yml refuses a window of zero, so the model is
// one test/no-window-provider.ts registers at runtime. The turn on it runs as any other: measured
// on the pinned binary, its request reaches the stand-in naming the model and the reply ends the
// turn. The row boots a session of its own, so the context session's rows keep their 200,000-token
// window.
test.skipIf(skip)(
  "a switch to a model with no context window publishes the clearing frame, and the replay keeps no reading",
  async () => {
    const session = await startSession({
      env: { ENVOY_CONTEXT_FRAME_INTERVAL_MS: String(CONTEXT_INTERVAL_MS) },
      noWindowModel: true,
    });
    await session.arm();

    const from = session.frames.length;
    await session.command({ type: "prompt", message: "What is the first case?" });
    (await session.nextTurn("the first model request")).reply([text("The first case.")]);
    await session.settled();
    await session.until("the turn's context reading", () =>
      contextFrames(session.frames.slice(from)).find((each) => each.kind === "context")
    );
    // Once the publisher owes nothing and its interval has run out, nothing the turn above was
    // owed follows the switch, and the next turn's start publishes at once.
    const reading = await settledReading(session);
    if (reading === undefined) throw new Error("no context frame was published by the first turn");
    expect(reading.kind).toBe("context");
    expect(reading.contextWindow).toBe(200_000);

    await session.command({ type: "set_model", ...NO_WINDOW_MODEL });
    const state = RpcStateSchema.parse((await session.command({ type: "get_state" })).data);
    expect(state.model).toEqual({
      provider: NO_WINDOW_MODEL.provider,
      id: NO_WINDOW_MODEL.modelId,
      contextWindow: 0,
    });

    const switched = session.frames.length;
    await session.command({ type: "prompt", message: "What is the second case?" });
    const turn = await session.nextTurn("the model request on the model with no window");
    expect(turn.request.body.model).toBe(NO_WINDOW_MODEL.modelId);
    turn.reply([text("The second case.")]);
    await session.settled();
    const cleared = await session.until("the clearing frame", () =>
      contextFrames(session.frames.slice(switched)).find((each) => each.kind === "context-cleared")
    );
    expect(cleared.seq).toBeGreaterThan(reading.seq);
    // By the session's own record, the clear went out at once, as the turn's start read it, in an
    // interval after the reading's: the publisher owed nothing and its interval had run out.
    expect(cleared.at).toBe(cleared.readAt);
    expect(cleared.interval).toBeGreaterThan(reading.interval);
    // Every later read of the turn answers the same window of zero, so the clearing frame is the
    // slot's one frame since the switch, and no reading follows it.
    await settledReading(session);
    expect(contextFrames(session.frames.slice(switched)).map((each) => each.kind)).toEqual([
      "context-cleared",
    ]);

    const replayed = await session.replay();
    const kinds = replayed.frames.map((frame) => frame.kind);
    expect(kinds.slice(-3)).toEqual(["settings", "context-cleared", "commands"]);
    expect(kinds).not.toContain("context");
    expect(replayed.frames.at(-2)?.seq).toBe(cleared.seq);
  }
);

/** The shell session, booted once, with a viewer attached, since a `!command`'s own frame is the
 *  live view's copy of it. Its `!command` limit is the command's one guard: a command starts
 *  inside its row, so counted from that start the limit runs past the row's deadline and Bun's
 *  guard, and the session stops no command while a row waits on it. A machine that starts the
 *  shell late answers the command late rather than stopped, and a row that runs long fails at the
 *  wait it ran out on. The plugin reads one limit for all of a session's commands as it loads, so
 *  the row about the limit runs its command in a session of its own. */
let shellSessionPromise: Promise<SurfaceSession> | undefined;
async function shellSession(): Promise<SurfaceSession> {
  shellSessionPromise ??= (async () => {
    const session = await startSession({
      env: { ENVOY_SHELL_COMMAND_LIMIT_MS: String(COMMAND_GUARD_MS) },
    });
    await session.arm();
    return session;
  })();
  return shellSessionPromise;
}

/** What the agent is told above a command and its output (`src/typed-shell.ts`). */
const SHELL_HEADING = "A person ran this shell command in this session from Dispatch.";

/**
 * Ends a `!command` case: the session has settled with no model request of its own since the
 * command, and a probe prompt is the next request, which carries what the model was told. Answers
 * the probe and waits for the session to settle again.
 */
async function probe(session: SurfaceSession): Promise<Request> {
  const expected = session.turns.length;
  await session.until("the session to settle with no turn of the command's own", async () => {
    const extra = session.turns[expected];
    if (extra !== undefined) {
      throw new Error(`a turn ran for the command, on ${conversation(extra.request)}`);
    }
    const response = await session.command({ type: "get_state" });
    return RpcStateSchema.parse(response.data).isSettled ? true : undefined;
  });
  const prompt = `PROBE-${randomUUID().slice(0, 8)}`;
  await session.command({ type: "prompt", message: prompt });
  const turn = await session.nextTurn("the probe's model request");
  expect(conversation(turn.request)).toContain(prompt);
  turn.reply([text("Probe answered.")]);
  await session.settled();
  return turn.request;
}

// The negative control: the same line without the mark is a prompt, and the session runs nothing.
// It is the shell session's first case, so no `!command` of an earlier case has put the heading
// below into this conversation and its absence is the line's own.
test.skipIf(skip)(
  "a Send of `printf hi` with no mark runs no command and reaches the model as a prompt",
  async () => {
    const session = await shellSession();
    const from = session.frames.length;
    const sent = await session.send("printf hi");
    const turn = await session.nextTurn("the turn the person's prompt started");
    expect(conversation(turn.request)).toContain("printf hi");
    turn.reply([text("Nothing was run.")]);
    await session.settled();

    expect(session.replied(sent)).toBe(false);
    const published = messageFrames(session.frames.slice(from)).map((each) =>
      frameText(each.message)
    );
    expect(published).toContain("printf hi");
    expect(published).not.toContain("printf hi\n\n```\nhi\n```");
    expect(conversation(turn.request)).not.toContain(SHELL_HEADING);
  }
);

// A person's `!command` is the session's own to run: the host is never handed the line, the live
// view gets the person's message with what it printed, Dispatch gets the reply, and the model
// reads it at its next turn with no turn started for it.
test.skipIf(skip)(
  "a Send of `!printf hi` is run by the session, and all three answers carry it",
  async () => {
    const session = await shellSession();
    const turnsBefore = session.turns.length;

    const sent = await session.send("!printf hi");
    const reply = await session.reply(sent, "the reply to the person's command");
    expect(reply).toBe("!printf hi\n\n```\nhi\n```");

    // The live view: one user message, keyed on the Dispatch message it answers.
    const published = await framesFor(session, sent, "the frame of `!printf hi`");
    expect(published).toHaveLength(1);
    const message = published[0]?.message ?? {};
    expect(message.role).toBe("user");
    expect(frameText(message)).toBe("!printf hi\n\n```\nhi\n```");

    // No turn ran for it, and the model reads the command with the next turn.
    expect(session.turns.length).toBe(turnsBefore);
    const request = await probe(session);
    const messages = messagesOf(request);
    expect(messages.filter((each) => each.includes(SHELL_HEADING))).toHaveLength(1);
    expect(conversation(request)).toContain("!printf hi\\n\\n```\\nhi\\n```");
    // No prompt carries the person's line: the host was handed nothing for it, so the only copy
    // of the line in the conversation is the one inside the command's own report.
    expect(conversation(request).split("!printf hi").length - 1).toBe(1);

    // The ledger holds the message as taken, though the host wrote nothing for the line.
    const entries = await session.entries();
    expect(
      entries.filter(
        (entry) => entry.includes("envoy-replay-delivered") && entry.includes(sent.eventID)
      )
    ).toHaveLength(1);
    expect(
      entries.filter(
        (entry) =>
          entry.includes("envoy-dispatch-handled-attempt") && entry.includes(sent.messageID)
      )
    ).toHaveLength(1);
  }
);

// The person's line is theirs as they sent it: the space after the mark is in every answer,
// though `printf hi` is what ran. The live view reads a report back against the message's
// stored body (`isShellCommandReport` in `@legion/contracts`), so a reply opening with the
// trimmed command is drawn as a second copy of the line (dispatch://INFRA-812, round 2).
test.skipIf(skip)(
  "a Send of `! printf hi` keeps the space after the mark in the reply and in the frame",
  async () => {
    const session = await shellSession();
    const sent = await session.send("! printf hi");
    const reply = await session.reply(sent, "the reply to `! printf hi`");
    expect(reply).toStartWith("! printf hi\n\n");
    expect(reply).toBe("! printf hi\n\n```\nhi\n```");
    const published = await framesFor(session, sent, "the frame of `! printf hi`");
    expect(published).toHaveLength(1);
    expect(frameText(published[0]?.message ?? {})).toBe("! printf hi\n\n```\nhi\n```");
  }
);

// The command runs where the session runs: `SessionContext.cwd`, not the test's directory.
test.skipIf(skip)("a Send of `!pwd` answers the session's own directory", async () => {
  const session = await shellSession();
  const sent = await session.send("!pwd -P");
  expect(await session.reply(sent, "the reply to `!pwd -P`")).toBe(
    `!pwd -P\n\n\`\`\`\n${realpathSync(session.workspace)}\n\`\`\``
  );
});

// The command runs under the host's own shell configuration, which on the real session is read
// off the five variables the host adds over the environment it builds for a child shell.
test.skipIf(skip)(
  "a Send of a command reading the host's own variables answers with them set",
  async () => {
    const session = await shellSession();
    const command = `!printf '%s|%s|%s|%s' "$OMPCODE" "$CLAUDECODE" "$GIT_EDITOR" "$GPG_TTY"`;
    const sent = await session.send(command);
    expect(await session.reply(sent, "the reply to the command reading the host's variables")).toBe(
      `${command}\n\n\`\`\`\n1|1|true|not a tty\n\`\`\``
    );
  }
);

// That environment is the host's own for a child shell, not the binary's whole process
// environment. The host drops the git location variables from it, because forwarding `GIT_DIR`
// makes a `git` the command runs ignore its `cwd` and write to the worktree or index that names,
// and it drops the values the launch directory's `.env` files loaded. The first session is
// launched under a `GIT_DIR` and over a workspace holding an `.env`, and neither value reaches the
// command. That the binary did load that `.env` is read off the other name in it: the command
// limit, which the session's own record says it armed the command with, where the default is two
// minutes. That limit is the time the row has left as the session starts (one millisecond more
// where the two are equal), so a machine that starts the shell late answers the command late
// rather than stopped. The second session's `.env` holds the 2 s limit the check names alone, and
// the session stops a `!sleep 600` at it, which its stop message names: a limit a `.env` sets
// holds for a command that does not end. One limit holds for every command of a session, so the
// two commands run in two sessions.
test.skipIf(skip)(
  "a Send reading `GIT_DIR` and a launch `.env` value answers with neither set",
  async () => {
    let limitMs = 0;
    const firstCleanup: Cleanup = [];
    caseCleanup.push(() => runSteps(firstCleanup));
    const session = await startSession({
      env: { GIT_DIR: "/elsewhere/.git" },
      teardown: firstCleanup,
      prepare: async ({ workspace }) => {
        const left = Math.ceil(timeLeft());
        limitMs = left === DEFAULT_SHELL_LIMIT_MS ? left + 1 : left;
        await Bun.write(
          path.join(workspace, ".env"),
          `LEGION_SURFACE_DOTENV=from the launch directory\nENVOY_SHELL_COMMAND_LIMIT_MS=${limitMs}\n`
        );
      },
    });
    const command = `!printf '%s|%s' "\${GIT_DIR-unset}" "\${LEGION_SURFACE_DOTENV-unset}"`;
    const sent = await session.send(command);
    expect(await session.reply(sent, "the reply to the command reading the two")).toBe(
      `${command}\n\n\`\`\`\nunset|unset\n\`\`\``
    );
    // The session's one command, armed with the `.env`'s limit, and ended by its own end.
    expect(await session.shellRecord()).toEqual([{ index: 0, armedMs: limitMs, endedBy: "exit" }]);
    await runSteps(firstCleanup);

    const limited = await startSession({
      teardown: caseCleanup,
      prepare: async ({ workspace }) => {
        await Bun.write(
          path.join(workspace, ".env"),
          `ENVOY_SHELL_COMMAND_LIMIT_MS=${SHELL_LIMIT_MS}\n`
        );
      },
    });
    const slept = await limited.send("!sleep 600");
    expect(await limited.reply(slept, "the reply to `!sleep 600` under the `.env` limit")).toBe(
      `!sleep 600\n\nThe command printed nothing.\n\nThe command was stopped after ${SHELL_LIMIT_MS} ms.`
    );
  }
);

// No login shell: a login shell reads the profile of the HOME it runs with, and this session's
// HOME holds one that prints a banner and runs a `cd` of its own, under each of the three names
// the shells this machine resolves read. The command answers with the session's own directory
// and with nothing but its own output, which is what R4 asks of it. The session's limit on a
// `!command` is the time the row has left as it starts, so counted from the command's own later
// start it runs past the row's deadline: a machine that starts the shell late answers the
// command late rather than stopped, and a row that runs long fails at the wait it ran out on.
test.skipIf(skip)(
  "a Send of `!pwd -P` answers the session's directory, though its HOME holds a profile",
  async () => {
    const session = await startSession({
      env: { ENVOY_SHELL_COMMAND_LIMIT_MS: String(Math.ceil(timeLeft())) },
      prepare: async ({ home }) => {
        const profile = `printf 'a banner\\n'\ncd ${shellQuote(home)}\n`;
        for (const name of [".profile", ".bash_profile", ".zprofile"]) {
          await Bun.write(path.join(home, name), profile);
        }
      },
    });
    const sent = await session.send("!pwd -P");
    expect(await session.reply(sent, "the reply to `!pwd -P` under a profile")).toBe(
      `!pwd -P\n\n\`\`\`\n${realpathSync(session.workspace)}\n\`\`\``
    );
  }
);

// An Aside is the person's turn too, so it takes the same path and is answered the same way.
test.skipIf(skip)("an Aside of `!printf hi` behaves as the Send does", async () => {
  const session = await shellSession();
  const turnsBefore = session.turns.length;

  const sent = await session.send("!printf aside", { mode: "aside" });
  expect(await session.reply(sent, "the reply to the person's Aside")).toBe(
    "!printf aside\n\n```\naside\n```"
  );
  const published = await framesFor(session, sent, "the frame of the Aside's command");
  expect(published).toHaveLength(1);
  expect(frameText(published[0]?.message ?? {})).toBe("!printf aside\n\n```\naside\n```");
  expect(session.turns.length).toBe(turnsBefore);
});

// Every `!` message is answered, one whose command printed nothing included: silence is an answer
// a person must be given, or the message looks lost.
test.skipIf(skip)("a Send of `!true` is answered, saying there was no output", async () => {
  const session = await shellSession();
  const sent = await session.send("!true");
  expect(await session.reply(sent, "the reply to `!true`")).toBe(
    "!true\n\nThe command printed nothing."
  );
});

// Dispatch cannot store U+0000 and refuses a whole reply holding one (400 NUL_CHARACTER), so a
// command that prints one would leave the person with no answer at all: it is dropped from what
// the three texts carry, as every control character but the line break and the tab is.
test.skipIf(skip)(
  "a Send of a command printing a NUL is answered with the NUL dropped",
  async () => {
    const session = await shellSession();
    const sent = await session.send("!printf 'a\\0b'");
    expect(await session.reply(sent, "the reply to the command printing a NUL")).toBe(
      "!printf 'a\\0b'\n\n```\nab\n```"
    );
    const published = await framesFor(session, sent, "the frame of the command printing a NUL");
    expect(published).toHaveLength(1);
    expect(frameText(published[0]?.message ?? {})).toBe("!printf 'a\\0b'\n\n```\nab\n```");
  }
);

test.skipIf(skip)(
  "a Send of `!exit 3` names the status in the frame and in the reply",
  async () => {
    const session = await shellSession();
    const sent = await session.send("!exit 3");
    const answer =
      "!exit 3\n\nThe command printed nothing.\n\nThe command ended with exit status 3.";
    expect(await session.reply(sent, "the reply to `!exit 3`")).toBe(answer);
    const published = await framesFor(session, sent, "the frame of `!exit 3`");
    expect(published).toHaveLength(1);
    expect(frameText(published[0]?.message ?? {})).toBe(answer);
  }
);

// A command that would run for ten minutes is stopped at the session's limit, and the answer says
// so rather than leaving the person waiting. One limit holds for every command of a session, and
// the shell session's is the command's guard, so this row's command runs in a session of its own
// whose limit is the 2 s the check names. That the command ran to the limit rather than being
// cut short is the session's own record of it (`SHELL_RECORD_FILE`, src/typed-shell.ts), written
// as the command ends and so before the reply is posted: the delay the session armed the limit
// for, and that the limit's timer, not a stop or the command's own end, is what ended it (the
// bound the session chose and the path that ended the command, read across the process boundary
// rather than timed). That it was stopped long before its ten minutes is the reply arriving at
// all, inside the deadline every wait in this file shares. src/typed-shell.test.ts holds the
// limit's timer on a fake clock.
test.skipIf(skip)("a Send of `!sleep 600` is stopped at the limit and says when", async () => {
  const session = await startSession({
    env: { ENVOY_SHELL_COMMAND_LIMIT_MS: String(SHELL_LIMIT_MS) },
    teardown: caseCleanup,
  });
  const recorded = (await session.shellRecord()).length;
  const sent = await session.send("!sleep 600");
  const reply = await session.reply(sent, "the reply to `!sleep 600`");
  expect(reply).toBe(
    `!sleep 600\n\nThe command printed nothing.\n\nThe command was stopped after ${SHELL_LIMIT_MS} ms.`
  );
  // The session runs one command at a time, so the one line written since the send is this
  // command's, and its index is the count of the lines before it.
  expect((await session.shellRecord()).slice(recorded)).toEqual([
    { index: recorded, armedMs: SHELL_LIMIT_MS, endedBy: "limit" },
  ]);
});

// One command runs for a session at a time: a second is answered naming the first rather than
// queued behind it. The first runs until the case releases it, on a session whose limit is the
// time the row has left as the session starts, so it is still running when the second is taken
// however long that takes: from the first command's own start that limit runs past the row's
// deadline, so the session never stops it while the row waits, and a row that runs long fails at
// the wait it ran out on. On the 2 s limit of the row above, the first command could end before
// the second was taken, and the second then ran; the limit's own answer is that row's. The case
// releases the first in a `finally`, and its loop also ends once the workspace is gone with the
// `holding` it wrote, so a case that fails leaves no shell spinning after the binary is stopped.
test.skipIf(skip)(
  "a second `!` sent while one runs is answered naming the command still running",
  async () => {
    const session = await startSession({
      env: { ENVOY_SHELL_COMMAND_LIMIT_MS: String(Math.ceil(timeLeft())) },
      teardown: caseCleanup,
    });
    const released = path.join(session.workspace, "released");
    const command =
      "!: > holding; while [ ! -f released ] && [ -f holding ]; do sleep 0.05; done; printf released";
    try {
      const first = await session.send(command);
      const second = await session.send("!printf hi");
      expect(await session.reply(second, "the reply to the second command")).toBe(
        `!printf hi\n\nThe command was not run: this session is still running ${command}.`
      );
      await Bun.write(released, "");
      expect(await session.reply(first, "the reply to the first command once released")).toBe(
        `${command}\n\n\`\`\`\nreleased\n\`\`\``
      );
    } finally {
      await Bun.write(released, "");
    }
  }
);

// A command that prints without end must not fill the bus, the person's page or the model's
// context: all three copies are cut at the same bound and say so.
test.skipIf(skip)(
  "a Send whose command prints 20000 characters is cut at 8000 in the frame and the model's copy",
  async () => {
    const session = await shellSession();
    const command = "!printf 'a%.0s' $(seq 1 20000)";
    const sent = await session.send(command);
    const cut = `${command}\n\n\`\`\`\n${"a".repeat(SHELL_OUTPUT_MAX)}\n\`\`\`\n\nThe output was cut at ${SHELL_OUTPUT_MAX} characters.`;
    expect(await session.reply(sent, "the reply to the long command")).toBe(cut);
    const published = await framesFor(session, sent, "the frame of the long command");
    expect(published).toHaveLength(1);
    expect(frameText(published[0]?.message ?? {})).toBe(cut);

    const request = await probe(session);
    expect(conversation(request)).toContain("a".repeat(SHELL_OUTPUT_MAX));
    expect(conversation(request)).not.toContain("a".repeat(SHELL_OUTPUT_MAX + 1));
  }
);

// The mark is one `!`, and the rest is the command whatever it starts with.
test.skipIf(skip)(
  "a Send of `!!printf hi` runs `!printf hi` and answers with that shell's failure",
  async () => {
    const session = await shellSession();
    const sent = await session.send("!!printf hi");
    const reply = await session.reply(sent, "the reply to `!!printf hi`");
    expect(reply).toStartWith("!!printf hi\n\n```\n");
    expect(reply).toContain("!printf");
    expect(reply).toEndWith("The command ended with exit status 127.");

    // Nothing is hidden from the model: it reads the same report.
    const request = await probe(session);
    expect(conversation(request)).toContain("The command ended with exit status 127.");
  }
);

// A BTW is a side question the model answers, never a line the session runs.
test.skipIf(skip)("a BTW runs no command", async () => {
  const session = await shellSession();
  const from = session.frames.length;
  const sent = await session.send("!printf hi", { mode: "btw" });
  const side = await session.nextTurn("the BTW's side turn");
  expect(conversation(side.request)).toContain("!printf hi");
  side.reply([text("The model's answer.")]);
  expect(await session.reply(sent, "the BTW's reply")).toBe("The model's answer.");
  expect(
    messageFrames(session.frames.slice(from)).map((each) => frameText(each.message))
  ).not.toContain("!printf hi\n\n```\nhi\n```");
  await session.settled();
});

// A broadcast is no person's turn at all: it keeps its card, and the session runs nothing.
test.skipIf(skip)("a broadcast runs no command", async () => {
  const session = await shellSession();
  const from = session.frames.length;
  const sent = await session.send("!printf hi", {
    accepted: false,
    broadcastID: "66666666-6666-4666-8666-666666666666",
  });
  // The card starts a turn of its own, which carries the text the broadcast sent.
  const turn = await session.nextTurn("the turn the broadcast's card started");
  expect(conversation(turn.request)).toContain("!printf hi");
  turn.reply([text("Read the broadcast.")]);
  await session.settled();

  expect(session.replied(sent)).toBe(false);
  expect(
    messageFrames(session.frames.slice(from)).map((each) => frameText(each.message))
  ).not.toContain("!printf hi\n\n```\nhi\n```");
  expect(
    session.requests.some((request) =>
      request.path.startsWith(`/api/v1/messages/${sent.messageID}/deliveries/`)
    )
  ).toBe(false);
});

// A `!command` runs on its own promise, never inside the queued delivery task (D11): a command
// that runs for minutes must not hold the session's other Dispatch messages behind it. This
// session's limit on a `!command` is the time the row has left as the session starts, so from the
// command's own start it runs past the row's deadline: the session never stops the command while
// the row waits on it, and a row that runs long fails at the wait it ran out on. The command ends
// when the case says so, so the second message is answered with the first command demonstrably
// still running. The case releases it in a `finally`, and its loop also ends once the workspace
// is gone with the `holding` it wrote, so a case that fails leaves no shell spinning after the
// binary is stopped.
test.skipIf(skip)("a `!sleep` holds none of the session's other Dispatch messages", async () => {
  const session = await startSession({
    env: { ENVOY_SHELL_COMMAND_LIMIT_MS: String(Math.ceil(timeLeft())) },
    teardown: caseCleanup,
  });
  const release = path.join(session.workspace, "release");
  try {
    const waiting = await session.send(
      "!: > holding; while [ ! -f release ] && [ -f holding ]; do sleep 0.05; done; printf released"
    );

    const prompt = await session.send("Are you still taking messages?");
    const turn = await session.nextTurn("the turn the second message started");
    expect(conversation(turn.request)).toContain("Are you still taking messages?");
    // The first command is still running: its own answer is not on Dispatch yet.
    expect(session.replied(waiting)).toBe(false);
    turn.reply([text("Still taking them.")]);
    await session.settled();
    expect(session.replied(waiting)).toBe(false);
    expect(session.replied(prompt)).toBe(false);

    await Bun.write(release, "");
    expect(await session.reply(waiting, "the reply once the command ended")).toEndWith(
      "```\nreleased\n```"
    );
  } finally {
    await Bun.write(release, "");
  }
});

// dispatch://INFRA-5271's red check (`accept-5195-liveview-brief-red.sh`) on the real Oh My Pi:
// an agent a session launcher made gets its brief as a message its claimer publishes to the
// agent's role, which the listener stores and the session's consumer relays, and the session
// shows it as an Envoy card. The check greps the live view's replay for the brief's opening, up to
// its `;`, and before this the stream carried no card, so the brief was on the terminal and not on
// the page.
// The envelope is the listener's role forward of that publish (card-delivery-omp.test.ts's
// `forwardedRoleEnvelope`): source `envoy`, no sending session, no reply wanted.
test.skipIf(skip)(
  "the brief a role message brings is in the live view's replay, saying who sent it, before the reply it started",
  async () => {
    useRowGuard(120_000);
    const session = await startSession();
    await session.arm();
    const brief = [
      "alice started you with the session launcher; this is their request:",
      "",
      "Work on the Dispatch issue ACME-1: https://dispatch.example/issues/ACME-1.",
    ].join("\n");
    const label = `brief-${randomUUID()}`;
    await session.relay(
      JSON.stringify({
        event_id: `evt-${label}`,
        source: "envoy",
        source_event_id: `source-${label}`,
        topic: "notifications.role.alice-acme-1",
        dedupe_key: `envoy.role.forward.publish.${randomUUID().replaceAll("-", "")}`,
        issued_at: Date.now(),
        payload: brief,
        payload_summary: `${brief.slice(0, 60)}…`,
        expects_reply: false,
        trace_id: `trace-${label}`,
      }),
      "the brief"
    );
    const opening = brief.split(";")[0] ?? brief;
    // The card starts a turn, which the stand-in holds until it is answered.
    const turn = await session.nextTurn("the turn the brief started");
    expect(conversation(turn.request)).toContain(opening);
    turn.reply([text("ready")]);
    await session.settled();

    const replayed = await session.replay();
    // What the red check greps the live view's stream for.
    expect(JSON.stringify(replayed)).toContain(opening);
    const messages = replayed.frames
      .filter((frame) => frame.kind === "message")
      .map((frame) => frame.message as Record<string, unknown>);
    // The session may have shown a card of its own while it started, so the brief's is found by
    // what it says, and then held to all of it.
    const card = messages.findIndex((message) => frameText(message).includes(brief));
    expect(String(messages[card]?.id)).toStartWith("c");
    expect(messages[card]).toMatchObject({ role: "user", streaming: false });
    expect(frameText(messages[card] ?? {})).toBe(`Envoy message from envoy:\n\n${brief}`);
    const reply = messages.findIndex((message) => frameText(message) === "ready");
    expect(reply).toBeGreaterThan(card);
  }
);

// A pod's restart ends the session's omp and starts another on the same session with
// `--continue`, which resumes it from its transcript: the terminal shows every earlier turn, and
// the live view replayed none of them (dispatch://INFRA-5990, R1). The replay after the restart
// holds the same message frames in the same order, apart from process-local ordering numbers:
// the Dispatch instructions marker, a prompt and its reply, a person's Send still tagged with
// its Dispatch message so the page shows it once, and an Envoy card with the reply it started.
test.skipIf(skip)(
  "after omp restarts on the session it resumes, the live view's replay holds the turns it held before",
  async () => {
    useRowGuard(120_000);
    const session = await startSession();
    await session.arm();
    await session.command({ type: "prompt", message: "What is the first question?" });
    (await session.nextTurn("the prompt's model request")).reply([text("The first answer.")]);
    await session.settled();
    const sent = await session.send("What is the second question?");
    (await session.nextTurn("the turn the person's Send started")).reply([
      text("The second answer."),
    ]);
    await session.settled();
    const label = `card-${randomUUID()}`;
    const note = "Please check the second answer.";
    await session.relay(
      JSON.stringify({
        event_id: `evt-${label}`,
        source: "envoy",
        source_event_id: `source-${label}`,
        topic: "notifications.role.alice-acme-1",
        dedupe_key: `envoy.role.forward.publish.${randomUUID().replaceAll("-", "")}`,
        issued_at: Date.now(),
        payload: note,
        payload_summary: note,
        expects_reply: false,
        trace_id: `trace-${label}`,
      }),
      "the card"
    );
    (await session.nextTurn("the turn the card started")).reply([text("The card's answer.")]);
    await session.settled();

    const conversationOf = async () =>
      (await session.replay()).frames
        .filter((frame) => frame.kind === "message")
        .map(({ seq: _seq, message, ...frame }) => {
          const { order: _order, ...visible } = message as Record<string, unknown>;
          return { ...frame, message: visible };
        });
    const markerSchema = z.object({
      id: z.string().min(1),
      timestamp: z.string(),
      data: z.object({ content: z.string().min(1) }),
      content: z.undefined().optional(),
    });
    const instructionEntries = async () =>
      (await session.entries())
        .filter(Boolean)
        .map((line) => JSON.parse(line) as Record<string, unknown>)
        .filter((entry) => entry.type === "custom" && entry.customType === DISPATCH_FIRST_ENTRY)
        .map((entry) => markerSchema.parse(entry));
    const isInstructionsRow = ({ message }: { readonly message: Record<string, unknown> }) =>
      message.id === "e:omp:dispatch-first";
    const before = await conversationOf();
    const said = before.map((frame) => frameText(frame.message));
    expect(said).toEqual(
      expect.arrayContaining([
        "What is the first question?",
        "The first answer.",
        "What is the second question?",
        "The second answer.",
        `Envoy message from envoy:\n\n${note}`,
        "The card's answer.",
      ])
    );
    const send = before.find(
      (frame) => frameText(frame.message) === "What is the second question?"
    );
    expect(send?.message.dispatchMessageId).toBe(sent.messageID);
    const markers = await instructionEntries();
    expect(markers).toHaveLength(1);
    expect(markers[0]?.data.content).toContain("<dispatch-first-skill>");
    const instructions = before.filter(isInstructionsRow);
    expect(instructions).toMatchObject([
      {
        kind: "message",
        message: {
          at: Date.parse(markers[0]?.timestamp ?? ""),
          id: "e:omp:dispatch-first",
          parts: [
            { text: "Envoy Dispatch instructions:", type: "text" },
            { text: markers[0]?.data.content, type: "text" },
          ],
          role: "user",
          streaming: false,
        },
      },
    ]);

    await session.restart();
    await session.arm();
    const after = await conversationOf();
    // A card the new process shows as it starts comes after every turn before it.
    expect(after.slice(0, before.length)).toEqual(before);
    expect(after.filter(isInstructionsRow)).toEqual(instructions);
    expect(await instructionEntries()).toEqual(markers);
    await session.command({ type: "prompt", message: "What is the question after restart?" });
    (await session.nextTurn("the prompt after restart")).reply([text("The answer after restart.")]);
    await session.settled();
    expect((await conversationOf()).filter(isInstructionsRow)).toEqual(instructions);
    expect(await instructionEntries()).toEqual(markers);
  }
);

// A take-up of a session this process is already serving — a `/new` and a `/resume` back onto it
// here, a rollback or a move the heartbeat's pass learns of late on a pod — happens with the ring
// in hand: it holds the turns the fill brought back and the turns this process has recorded
// since. What a viewer is replayed then holds each turn once, in the order the session said it,
// and the newest turn is still its last word (`AgentStreamPublisher.restore`). The ring here
// holds 6 messages — the four turns and each process's own start notice — against a bound of
// 200, so nothing of it is near the bound, which is what the fill's order decides: that is what
// agent-stream.test.ts's bound rows measure. This row is the real path through the host: one
// omp, one session, taken up twice.
test.skipIf(skip)(
  "after omp moves off the session and back onto it, the replay holds each turn once, the newest last",
  async () => {
    useRowGuard(120_000);
    const session = await startSession();
    await session.arm();
    await session.command({ type: "prompt", message: "What is the first question?" });
    (await session.nextTurn("the prompt's model request")).reply([text("The first answer.")]);
    await session.settled();

    // The restart fills the ring from the transcript; the turn after it is this process's own.
    await session.restart();
    await session.arm();
    await session.command({ type: "prompt", message: "What is the second question?" });
    (await session.nextTurn("the resumed session's model request")).reply([
      text("The second answer."),
    ]);
    await session.settled();

    const conversationOf = async () =>
      (await session.replay()).frames
        .filter((frame) => frame.kind === "message")
        .map((frame) => frameText(frame.message as Record<string, unknown>));
    const turns = [
      "What is the first question?",
      "The first answer.",
      "What is the second question?",
      "The second answer.",
    ];
    const before = await conversationOf();
    expect(before.filter((said) => turns.includes(said))).toEqual(turns);

    await session.moveAwayAndBack();
    await session.arm();
    const after = await conversationOf();
    expect(after.filter((said) => turns.includes(said))).toEqual(turns);
    // A card the take-up shows comes after every frame the view held before it: nothing the ring
    // held was dropped, replaced or said twice.
    expect(after.slice(0, before.length)).toEqual(before);
  }
);
