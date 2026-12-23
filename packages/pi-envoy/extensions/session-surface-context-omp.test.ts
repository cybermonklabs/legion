import { expect, test } from "bun:test";
import { isSummarization } from "@legion/pi-shared/test/omp-harness";
import {
  CONTEXT_INTERVAL_MS,
  contextFrames,
  createSurfaceFixture,
  frameText,
  messageFrames,
  type Reading,
  type SurfaceSession,
  settledReading,
  skip,
  text,
} from "../test/session-surface-omp-fixture";

const { startSession } = createSurfaceFixture();

/** The context session, booted once: the `ENVOY_CONTEXT_FRAME_INTERVAL_MS` the check names, and a
 *  compaction threshold its last case reaches with one reply's reported usage. */
let contextSessionPromise: Promise<SurfaceSession> | undefined;
async function contextSession(): Promise<SurfaceSession> {
  contextSessionPromise ??= (async () => {
    const session = await startSession({
      config: [
        "compaction:",
        "  thresholdTokens: 100000",
        "  asyncEnabled: false",
        "  autoContinue: false",
        "  keepRecentTokens: 1",
        "  methodOrder: [soft]",
        "  midTurnEnabled: false",
      ],
      env: { ENVOY_CONTEXT_FRAME_INTERVAL_MS: String(CONTEXT_INTERVAL_MS) },
    });
    await session.arm();
    // The reading the session's start is owed reaches this case by the arming replay's state or
    // soon after it, and until it is here no case can tell the publisher owes nothing: a turn
    // started first would find that reading in its own window.
    await session.until("the context frame the session's start was owed", () =>
      contextFrames(session.frames).length > 0 ? true : undefined
    );
    return session;
  })();
  return contextSessionPromise;
}

// The figures the frame carries are the host's own (`getContextUsage`), and the window is the
// model's: the harness's models.yml gives the stand-in model a 200000-token window. One turn of a
// real conversation ends several messages - the person's own and the assistant's - and the
// publisher reads the figures at the turn's start and after each of them. The turn's start puts
// its reading on the wire at once and opens the interval; the publisher puts one frame on the wire
// in each interval at most, and a reading taken inside an interval is held until it is up rather
// than dropped, and goes out as it stood at that message. Without the held frame the ring would
// hold the turn's first figure for as long as the session then stayed idle, however much the reply
// added to it.
//
// How many intervals the turn spans is the host's to decide, and a loaded machine stretches it, so
// the row proves the promise for any length of turn, from the session's own record alone: each
// frame's number, when it went out under it and when its reading was taken (the session's clock),
// and its place in the stream the session numbers (`seq`). From the last frame before the turn to
// the frame after the reply: every frame went out at most one interval after its reading and not
// before it; the numbers rise by at least one and by no more than the whole intervals between two
// frames on the session's clock, so no two frames share an interval and no number is missing that
// the clock does not account for; a reading taken inside the interval the frame before it opened
// goes out under the number after that frame's; the turn's frame comes before the person's
// prompt; and the figure after the reply comes after the reply's own message and carries what the
// reply added. The row reads no clock of its own. envoy.test.ts's "the session's context frame"
// rows hold the interval with a host stand-in.
test.skipIf(skip)(
  "a turn publishes its frame as it starts, its figures go out once an interval at most, each held no longer than the interval it was read in, and the figure after the reply follows it",
  async () => {
    const session = await contextSession();
    // The turn opens the interval it is measured from: a session writes a message of its own while
    // it starts, and the reading that message is owed goes out before this case begins.
    await settledReading(session);
    const from = session.frames.length;
    const before = contextFrames(session.frames.slice(0, from)).at(-1);
    if (before === undefined) throw new Error("no context frame went out before the turn");
    await session.command({ type: "prompt", message: "What is the first case?" });
    const turn = await session.nextTurn("the first model request");
    // Four hundred distinct words, hundreds of tokens on the host's estimate, against the handful
    // the person's message adds: a figure read before the reply ended is within a few tokens of
    // the turn's frame, and one read after it is hundreds above it. No word repeats, as the
    // host's loop guard cuts a reply that repeats itself short and asks the model again.
    const words = Array.from({ length: 400 }, (_, index) => (index * 7_919 + 1_000).toString(36));
    turn.reply([text(words.join(" "))]);
    await session.settled();
    // The reply's own message, as the session settled it, and the first context frame after it.
    // The frames reach this test over NATS and the settle over RPC, so the reply's frame can still
    // be on its way here.
    const { reply, after } = await session.until(
      "the frame carrying the reading the reply was owed",
      () => {
        const seen = session.frames.slice(from);
        const settledReply = messageFrames(seen).findLast(
          (each) => each.message.role === "assistant" && each.message.streaming === false
        );
        if (settledReply === undefined) return undefined;
        const next = contextFrames(seen).find((each) => each.seq > settledReply.seq);
        return next === undefined ? undefined : { reply: settledReply, after: next };
      }
    );
    const turnFrames = contextFrames(session.frames.slice(from)).filter(
      (each) => each.seq <= after.seq
    );
    const chain = [before, ...turnFrames];
    const I = CONTEXT_INTERVAL_MS;

    const steps = chain
      .slice(1)
      .map((frame, index) => ({ frame, previous: chain[index] as Reading }));
    // A reading taken inside the interval the frame before it opened goes out under the number
    // after that frame's: no interval can have opened between them.
    const heldInside = steps.filter(({ frame, previous }) => frame.readAt < previous.at + I);
    expect(heldInside.map(({ frame }) => frame.interval)).toEqual(
      heldInside.map(({ previous }) => previous.interval + 1)
    );
    // Each frame went out at most one interval after its reading was taken, and not before it: a
    // held reading waits out the interval it was read in and no more.
    expect(
      chain
        .filter((each) => !(each.at >= each.readAt && each.at - each.readAt <= I))
        .map((each) => each.interval)
    ).toEqual([]);
    // The numbers rise by at least one and by no more than the whole intervals between two frames
    // on the session's clock, and the readings are in the order they were taken.
    expect(
      steps
        .filter(
          ({ frame, previous }) =>
            frame.interval - previous.interval < 1 ||
            frame.interval - previous.interval > Math.floor((frame.at - previous.at) / I) ||
            frame.readAt < previous.readAt
        )
        .map(({ frame }) => frame.interval)
    ).toEqual([]);
    // The request's context hook can publish supplemental journal rows before `turn_start`.
    // The turn's own frame still precedes its first ordinary message, the person's prompt.
    const first = turnFrames[0] as Reading;
    const firstMessage = messageFrames(session.frames.slice(from))
      .filter(({ message }) => typeof message.id === "string" && !message.id.startsWith("e:"))
      .sort((one, other) => one.seq - other.seq)[0];
    if (firstMessage === undefined) throw new Error("the turn published no ordinary message");
    expect(firstMessage.message.role).toBe("user");
    expect(frameText(firstMessage.message)).toBe("What is the first case?");
    expect(first.seq).toBeLessThan(firstMessage.seq);
    expect(after.seq).toBeGreaterThan(reply.seq);
    expect(first.contextWindow).toBe(200_000);
    expect(first.tokens).toBeGreaterThan(0);
    // The figure the reply left, read when the reply ended rather than when the frame went out:
    // the host answers for the turn that is running, and a reading taken later, with the session
    // idle, is a figure of its own; a reading taken before the reply ended has none of it.
    expect(after.tokens).toBeGreaterThan(first.tokens + 100);
    expect(after.tokens).toBeLessThan(200_000);
  }
);

// The next message after the interval publishes the next frame, and the figures reach the viewer
// in the same breath as that message: the publisher reads them in the host's `message_end`, right
// after the message's own frame, and sends them there rather than holding them for a timer. The
// model request is held until the publisher owes nothing and its interval has run out, so the
// assistant's message is the next reading and goes out at once. "At once" is checked by order and
// by the session's own record, not by time: the host settles the turn only after its message
// events, so the reading taken in the reply's `message_end` is the one the publisher keeps by the
// time the turn has settled, while a reading held for the interval would still be waiting on its
// timer then; the context frame is the very next one the session numbers after the message's; and
// it carries the moment it was read as the moment it went out.
test.skipIf(skip)(
  "a message after the interval publishes its frame at once, before its turn settles, the next the session numbers after that message's",
  async () => {
    const session = await contextSession();
    await settledReading(session);

    const from = session.frames.length;
    await session.command({ type: "prompt", message: "What is the second case?" });
    const turn = await session.nextTurn("the second model request");
    // The turn has started and its user message is written: that is the interval this case opens.
    const atStart = await session.until("the turn's own context frame", () => {
      const published = contextFrames(session.frames.slice(from));
      return published.length > 0 ? published[0] : undefined;
    });
    await settledReading(session);
    const held = session.frames.length;
    turn.reply([text("The second case.")]);
    await session.settled();

    // The reading the publisher keeps once the turn has settled is the reply's own.
    const replayed = await session.replay();
    const kept = replayed.frames.findLast((frame) => frame.kind === "context");
    expect(Number(kept?.tokens)).toBeGreaterThan(atStart.tokens);
    // It went out on the wire, as the one frame since the reply and after the assistant's
    // message it was read at.
    await session.flushed();
    const seen = session.frames.slice(held);
    const published = contextFrames(seen);
    expect(published).toHaveLength(1);
    const frame = published[0] as Reading;
    expect(frame.seq).toBe(Number(kept?.seq));
    expect(frame.tokens).toBe(Number(kept?.tokens));
    const replied = seen.findIndex(
      (each) =>
        each.frame.kind === "message" &&
        (each.frame.message as Record<string, unknown>).role === "assistant" &&
        (each.frame.message as Record<string, unknown>).streaming === false
    );
    expect(replied).not.toBe(-1);
    expect(seen.findIndex((each) => each.frame.kind === "context")).toBeGreaterThan(replied);
    const message = messageFrames(seen)
      .filter((each) => each.seq < frame.seq)
      .sort((one, other) => one.seq - other.seq)
      .at(-1);
    if (message === undefined) throw new Error("no message frame came before the context frame");
    // Nothing the session published came between the message's own frame and the figures.
    expect(frame.seq).toBe(message.seq + 1);
    // And it went out at once, not on the trailing timer: a frame published as it is read carries
    // the moment it was read as its own, where one the timer held carries the end of the interval
    // instead (`refreshAgentStreamContext`, extensions/envoy.ts). envoy.test.ts holds that timer
    // on a fake clock.
    expect(frame.at).toBe(frame.readAt);
  }
);

// A view that opens or wakes draws its ring from the replay, so the newest figures ride in its
// tail beside the settings and the command list, in that order, with no new message since. The
// newest is the last frame on the wire once the publisher owes nothing (`settledReading`): the
// same frame, under the same sequence number.
test.skipIf(skip)(
  "a replay after the turn carries the context frame in its tail, beside the settings and the commands",
  async () => {
    const session = await contextSession();
    const live = await settledReading(session);
    if (live === undefined) throw new Error("no context frame was published before this case");
    const turnsBefore = session.turns.length;

    const replayed = await session.replay();
    expect(session.turns.length).toBe(turnsBefore);
    const tail = replayed.frames.slice(-3).map((frame) => frame.kind);
    expect(tail).toEqual(["settings", "context", "commands"]);
    const frame = replayed.frames.at(-2) as {
      readonly tokens: number;
      readonly contextWindow: number;
      readonly seq: number;
    };
    expect(frame.contextWindow).toBe(200_000);
    expect(frame.tokens).toBe(live.tokens);
    expect(frame.seq).toBe(live.seq);
  }
);

// A compaction is the one moment the figures fall, and a ring left at the old reading would tell a
// person the session is still as full as it was. The publisher reads them after a compaction too,
// with no message of a turn to carry them: the reply below reports usage past the threshold, the
// host compacts, and the summary call is held past the publisher's interval so the frame that
// follows it is the compaction's own.
test.skipIf(skip)(
  "a compaction publishes a frame of its own, with no further message",
  async () => {
    const session = await contextSession();
    await settledReading(session);

    const opened = session.frames.length;
    await session.command({ type: "prompt", message: "What is the third case?" });
    const turn = await session.nextTurn("the third model request");
    turn.reply([text("The third case.")], 150_000);
    const summary = await session.nextTurn("the automatic compaction's summary request");
    expect(isSummarization(summary.request)).toBe(true);
    const atSummary = await session.until("the turn's own context frame", () =>
      contextFrames(session.frames.slice(opened)).at(-1)
    );
    // Past the trailing read the turn's own messages are owed too, so the next frame is the
    // compaction's own.
    const beforeCompaction = (await settledReading(session)) ?? atSummary;

    const from = session.frames.length;
    summary.reply([text("The conversation so far.")]);
    // A compaction can make more than one summary call (a split turn's prefix is summarised on
    // its own), and the frame comes once the compaction has ended, so each is answered as it
    // arrives.
    const after = await session.until("the compaction's context frame", async () => {
      for (const call of session.turns.slice(summary.index + 1)) {
        if (isSummarization(call.request)) call.reply([text("The conversation so far.")]);
      }
      const published = contextFrames(session.frames.slice(from));
      return published.length > 0 ? published[0] : undefined;
    });
    await session.settled();
    const recorded = (await session.entries())
      .filter(Boolean)
      .map((line) => JSON.parse(line) as Record<string, unknown>)
      .findLast((entry) => entry.type === "compaction");
    expect(recorded?.summary).toContain("The conversation so far.");

    // Only the summary enters the stream: no new conversation turn ran or repeated an old reply.
    expect(
      session.frames
        .slice(from)
        .map(({ frame }) => frame)
        .filter(
          ({ kind }) =>
            kind === "message" || kind === "tool-result" || kind === "conversation-cleared"
        )
        .map(({ kind, message }) => {
          if (kind !== "message") return { kind };
          const { id, parts, role, streaming } = message as Record<string, unknown>;
          return { kind, id, parts, role, streaming };
        })
    ).toEqual([
      {
        kind: "message",
        id: `e:omp:${recorded?.id}`,
        parts: [
          { text: "Oh My Pi compaction summary:", type: "text" },
          { text: recorded?.summary, type: "text" },
        ],
        role: "user",
        streaming: false,
      },
    ]);
    expect(
      session.turns.slice(summary.index + 1).filter((call) => !isSummarization(call.request))
    ).toEqual([]);
    expect(after.contextWindow).toBe(200_000);
    expect(after.tokens).not.toBe(beforeCompaction.tokens);
  }
);
