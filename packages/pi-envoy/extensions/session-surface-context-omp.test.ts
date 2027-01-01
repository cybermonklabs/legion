import { expect, test } from "bun:test";
import { isSummarization } from "@legion/pi-shared/test/omp-harness";
import { z } from "zod";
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

const OmpState = z.object({ contextUsage: z.object({ tokens: z.number() }) });

const { startSession } = createSurfaceFixture();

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
    await session.until("the context frame the session's start was owed", () =>
      contextFrames(session.frames).length > 0 ? true : undefined
    );
    return session;
  })();
  return contextSessionPromise;
}

function tokensOf(reply: string): number {
  return Math.ceil(reply.length / 4);
}

async function replayedReading(
  session: SurfaceSession
): Promise<{ readonly seq: number; readonly tokens: number }> {
  const replayed = await session.replay();
  const kept = replayed.frames.findLast((frame) => frame.kind === "context");
  if (kept === undefined) throw new Error("the replay holds no context frame");
  return { seq: Number(kept.seq), tokens: Number(kept.tokens) };
}

async function ompReading(session: SurfaceSession): Promise<number> {
  const state = await session.command({ type: "get_state" });
  return OmpState.parse(state.data).contextUsage.tokens;
}

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a turn publishes its frame as it starts, its figures go out once an interval at most, each held no longer than the interval it was read in, and the figure after the reply follows it",
  async () => {
    const session = await contextSession();
    await settledReading(session);
    const from = session.frames.length;
    const before = contextFrames(session.frames.slice(0, from)).at(-1);
    if (before === undefined) throw new Error("no context frame went out before the turn");
    await session.command({ type: "prompt", message: "What is the first case?" });
    const turn = await session.nextTurn("the first model request");
    const first = await session.until("the turn's own context frame", () =>
      contextFrames(session.frames.slice(from)).at(0)
    );
    const words = Array.from({ length: 400 }, (_, index) => (index * 7_919 + 1_000).toString(36));
    const answer = words.join(" ");
    turn.reply([text(answer)], first.tokens, tokensOf(answer));
    await session.settled();
    await settledReading(session);
    const expected = await ompReading(session);
    const kept = await replayedReading(session);
    expect(expected).toBeGreaterThanOrEqual(first.tokens);
    expect(kept.tokens).toBe(expected);
    const seen = session.frames.slice(from);
    const reply = messageFrames(seen).findLast(
      (each) => each.message.role === "assistant" && each.message.streaming === false
    );
    if (reply === undefined) throw new Error("the turn published no settled reply");
    const followers = contextFrames(seen).filter((each) => each.seq > reply.seq);
    if (expected === first.tokens) {
      expect(followers).toEqual([]);
      expect(contextFrames(session.frames).at(-1)?.tokens).toBe(expected);
    } else {
      expect(followers.at(-1)?.tokens).toBe(expected);
      expect(
        followers
          .slice(1)
          .filter((frame, index) => frame.readAt < (followers[index] as Reading).at)
          .map((frame) => frame.interval)
      ).toEqual([]);
    }
    const turnFrames = contextFrames(seen);
    const chain = [before, ...turnFrames];
    const I = CONTEXT_INTERVAL_MS;

    const steps = chain
      .slice(1)
      .map((frame, index) => ({ frame, previous: chain[index] as Reading }));
    const heldInside = steps.filter(({ frame, previous }) => frame.readAt < previous.at + I);
    expect(heldInside.map(({ frame }) => frame.interval)).toEqual(
      heldInside.map(({ previous }) => previous.interval + 1)
    );
    expect(
      chain
        .filter((each) => !(each.at >= each.readAt && each.at - each.readAt <= I))
        .map((each) => each.interval)
    ).toEqual([]);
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
    const firstMessage = messageFrames(session.frames.slice(from))
      .filter(({ message }) => typeof message.id === "string" && !message.id.startsWith("e:"))
      .sort((one, other) => one.seq - other.seq)[0];
    if (firstMessage === undefined) throw new Error("the turn published no ordinary message");
    expect(firstMessage.message.role).toBe("user");
    expect(frameText(firstMessage.message)).toBe("What is the first case?");
    expect(first.seq).toBeLessThan(firstMessage.seq);
    expect(first.contextWindow).toBe(200_000);
    expect(first.tokens).toBeGreaterThan(0);
    expect(expected).toBeLessThan(200_000);
  }
);

test.skipIf(skip)(
  "a message after the interval publishes its frame at once, before its turn settles, the next the session numbers after that message's",
  async () => {
    const session = await contextSession();
    await settledReading(session);

    const from = session.frames.length;
    await session.command({ type: "prompt", message: "What is the second case?" });
    const turn = await session.nextTurn("the second model request");
    const atStart = await session.until("the turn's own context frame", () => {
      const published = contextFrames(session.frames.slice(from));
      return published.length > 0 ? published[0] : undefined;
    });
    await settledReading(session);
    const held = session.frames.length;
    const answer = "The second case.";
    turn.reply([text(answer)], atStart.tokens, tokensOf(answer));
    await session.settled();

    const expected = await ompReading(session);
    const kept = await replayedReading(session);
    expect(expected).toBeGreaterThanOrEqual(atStart.tokens);
    expect(kept.tokens).toBe(expected);
    if (expected === atStart.tokens) {
      await settledReading(session);
      expect(contextFrames(session.frames.slice(held))).toEqual([]);
      expect(contextFrames(session.frames).at(-1)?.tokens).toBe(expected);
      return;
    }
    await session.flushed();
    const seen = session.frames.slice(held);
    const published = contextFrames(seen);
    expect(published).toHaveLength(1);
    const frame = published[0] as Reading;
    expect(frame.seq).toBe(kept.seq);
    expect(frame.tokens).toBe(expected);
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
    expect(frame.seq).toBe(message.seq + 1);
    expect(frame.at).toBe(frame.readAt);
  }
);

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
    const beforeCompaction = (await settledReading(session)) ?? atSummary;

    const from = session.frames.length;
    summary.reply([text("The conversation so far.")]);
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
