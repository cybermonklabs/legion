import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { realpathSync } from "node:fs";
import * as path from "node:path";
import { SHELL_OUTPUT_MAX } from "@legion/contracts/agent-stream";
import type { Cleanup, Request } from "@legion/pi-shared/test/omp-harness";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { observeAction } from "@legion/test-fixtures/action-observation";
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
  type Reading,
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

/** This file as a timing driver names its rows, from the repository's root. The timed case hands
 * `observeAction` its own title, the full name the driver selects it by, and asserts on what the
 * action returned once the action's time is recorded. */
const THIS_FILE = "packages/pi-envoy/extensions/session-surface-omp.test.ts";

/** What the case below read of its session, each part where the case reads it: what the case
 * asserts on, and all it asserts on. */
interface NoWindowSwitch {
  /** The newest frame of the context slot once the publisher owed nothing after the first turn,
   * or none. */
  readonly reading: Reading | undefined;
  /** `get_state`'s answer after the switch, read through `RpcStateSchema`: the state, or the
   * error its parse gave. */
  readonly state:
    | { readonly success: true; readonly data: z.infer<typeof RpcStateSchema> }
    | { readonly success: false; readonly error: unknown };
  /** The model the request on the model with no window named. */
  readonly requestModel: unknown;
  /** The clearing frame. */
  readonly cleared: Reading;
  /** Every frame since the switch, read once the publisher owed nothing after the clearing
   * frame. */
  readonly sinceSwitch: SurfaceSession["frames"];
  /** What the session answered the replay with, asked right after. */
  readonly replayed: { readonly frames: readonly Record<string, unknown>[] };
}

/** The whole action of the case below, with every reading its assertions read; it asserts
 * nothing, so a failed reading cannot end the action before its time is recorded. */
async function observeNoWindowSwitch(): Promise<NoWindowSwitch> {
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
  const reading = await settledReading(session);

  await session.command({ type: "set_model", ...NO_WINDOW_MODEL });
  const state = RpcStateSchema.safeParse((await session.command({ type: "get_state" })).data);

  const switched = session.frames.length;
  await session.command({ type: "prompt", message: "What is the second case?" });
  const turn = await session.nextTurn("the model request on the model with no window");
  const requestModel = turn.request.body.model;
  turn.reply([text("The second case.")]);
  await session.settled();
  const cleared = await session.until("the clearing frame", () =>
    contextFrames(session.frames.slice(switched)).find((each) => each.kind === "context-cleared")
  );
  await settledReading(session);
  const sinceSwitch = session.frames.slice(switched);

  const replayed = await session.replay();
  return { reading, state, requestModel, cleared, sinceSwitch, replayed };
}

test.skipIf(skip)(
  "a switch to a model with no context window publishes the clearing frame, and the replay keeps no reading",
  async () => {
    const {
      reading,
      state: stateRead,
      requestModel,
      cleared,
      sinceSwitch,
      replayed,
    } = await observeAction(
      {
        file: THIS_FILE,
        name: "a switch to a model with no context window publishes the clearing frame, and the replay keeps no reading",
      },
      observeNoWindowSwitch
    );

    if (reading === undefined) throw new Error("no context frame was published by the first turn");
    expect(reading.kind).toBe("context");
    expect(reading.contextWindow).toBe(200_000);

    if (!stateRead.success) throw stateRead.error;
    const state = stateRead.data;
    expect(state.model).toEqual({
      provider: NO_WINDOW_MODEL.provider,
      id: NO_WINDOW_MODEL.modelId,
      contextWindow: 0,
    });

    expect(requestModel).toBe(NO_WINDOW_MODEL.modelId);
    expect(cleared.seq).toBeGreaterThan(reading.seq);
    expect(cleared.at).toBe(cleared.readAt);
    expect(cleared.interval).toBeGreaterThan(reading.interval);
    expect(contextFrames(sinceSwitch).map((each) => each.kind)).toEqual(["context-cleared"]);

    const kinds = replayed.frames.map((frame) => frame.kind);
    expect(kinds.slice(-3)).toEqual(["settings", "context-cleared", "commands"]);
    expect(kinds).not.toContain("context");
    expect(replayed.frames.at(-2)?.seq).toBe(cleared.seq);
  }
);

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

const SHELL_HEADING = "A person ran this shell command in this session from Dispatch.";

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

test.skipIf(skip)(
  "a Send of `!printf hi` is run by the session, and all three answers carry it",
  async () => {
    const session = await shellSession();
    const turnsBefore = session.turns.length;

    const sent = await session.send("!printf hi");
    const reply = await session.reply(sent, "the reply to the person's command");
    expect(reply).toBe("!printf hi\n\n```\nhi\n```");

    const published = await framesFor(session, sent, "the frame of `!printf hi`");
    expect(published).toHaveLength(1);
    const message = published[0]?.message ?? {};
    expect(message.role).toBe("user");
    expect(frameText(message)).toBe("!printf hi\n\n```\nhi\n```");

    expect(session.turns.length).toBe(turnsBefore);
    const request = await probe(session);
    const messages = messagesOf(request);
    expect(messages.filter((each) => each.includes(SHELL_HEADING))).toHaveLength(1);
    expect(conversation(request)).toContain("!printf hi\\n\\n```\\nhi\\n```");
    expect(conversation(request).split("!printf hi").length - 1).toBe(1);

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

test.skipIf(skip)("a Send of `!pwd` answers the session's own directory", async () => {
  const session = await shellSession();
  const sent = await session.send("!pwd -P");
  expect(await session.reply(sent, "the reply to `!pwd -P`")).toBe(
    `!pwd -P\n\n\`\`\`\n${realpathSync(session.workspace)}\n\`\`\``
  );
});

// If this test fails because it is brittle, delete it.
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

test.skipIf(skip)("a Send of `!true` is answered, saying there was no output", async () => {
  const session = await shellSession();
  const sent = await session.send("!true");
  expect(await session.reply(sent, "the reply to `!true`")).toBe(
    "!true\n\nThe command printed nothing."
  );
});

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
  expect((await session.shellRecord()).slice(recorded)).toEqual([
    { index: recorded, armedMs: SHELL_LIMIT_MS, endedBy: "limit" },
  ]);
});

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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a Send of `!!printf hi` runs `!printf hi` and answers with that shell's failure",
  async () => {
    const session = await shellSession();
    const sent = await session.send("!!printf hi");
    const reply = await session.reply(sent, "the reply to `!!printf hi`");
    expect(reply).toStartWith("!!printf hi\n\n```\n");
    expect(reply).toContain("!printf");
    expect(reply).toEndWith("The command ended with exit status 127.");

    const request = await probe(session);
    expect(conversation(request)).toContain("The command ended with exit status 127.");
  }
);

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

test.skipIf(skip)("a broadcast runs no command", async () => {
  const session = await shellSession();
  const from = session.frames.length;
  const sent = await session.send("!printf hi", {
    accepted: false,
    broadcastID: "66666666-6666-4666-8666-666666666666",
  });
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

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "the brief a role message brings is in the live view's replay, saying who sent it, before the reply it started",
  async () => {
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
    const turn = await session.nextTurn("the turn the brief started");
    expect(conversation(turn.request)).toContain(opening);
    turn.reply([text("ready")]);
    await session.settled();

    const replayed = await session.replay();
    expect(JSON.stringify(replayed)).toContain(opening);
    const messages = replayed.frames
      .filter((frame) => frame.kind === "message")
      .map((frame) => frame.message as Record<string, unknown>);
    const card = messages.findIndex((message) => frameText(message).includes(brief));
    expect(String(messages[card]?.id)).toStartWith("c");
    expect(messages[card]).toMatchObject({ role: "user", streaming: false });
    expect(frameText(messages[card] ?? {})).toBe(`Envoy message from envoy:\n\n${brief}`);
    const reply = messages.findIndex((message) => frameText(message) === "ready");
    expect(reply).toBeGreaterThan(card);
  }
);

test.skipIf(skip)(
  "after omp restarts on the session it resumes, the live view's replay holds the turns it held before",
  async () => {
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

test.skipIf(skip)(
  "after omp moves off the session and back onto it, the replay holds each turn once, the newest last",
  async () => {
    const session = await startSession();
    await session.arm();
    await session.command({ type: "prompt", message: "What is the first question?" });
    (await session.nextTurn("the prompt's model request")).reply([text("The first answer.")]);
    await session.settled();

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
    expect(after.slice(0, before.length)).toEqual(before);
  }
);
