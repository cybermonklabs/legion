import { describe, expect, spyOn, test } from "bun:test";
import {
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts";
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { settled, until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { AGENT_STREAM_BRANCH_ENTRY } from "../src/transcript-branch";
import { replayAnswer } from "../test/agent-stream-harness";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  rowProbe,
  rowSessionShutdown,
  sessionContext,
  settle,
  useExtensionHarness,
} from "../test/extension-harness";
import {
  inRow,
  natsState,
  responseWithRegistration,
  standInFetch,
} from "../test/listener-stand-in";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();

describe("envoy OMP extension", () => {
  test("pages the active OMP branch, announces navigation and quiet clear, and resumes the same chain", async () => {
    useRowGuard(30_000);
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-precompaction-history"
    );
    let fixture = createPi();
    const session = "ses_history";
    const base = sessionContext(session);
    let historyBodyReads = 0;
    let excludedBodyReads = 0;
    const turn = (
      id: string,
      parentId: string | null,
      at: number,
      text: string,
      read: () => void
    ) => ({
      id,
      message: {
        get content() {
          read();
          return [{ text, type: "text" }];
        },
        role: "assistant",
        timestamp: at,
      },
      parentId,
      type: "message",
    });
    const reset = { id: "reset", parentId: "pre-reset", type: "reset_boundary" };
    const compacted = turn("compacted", reset.id, 30, "active branch before compaction", () => {
      historyBodyReads += 1;
    });
    const kept = turn("kept", compacted.id, 40, "active replay", () => undefined);
    const preReset = turn("pre-reset", null, 10, "private pre-reset turn", () => {
      excludedBodyReads += 1;
    });
    const sibling = turn("sibling", reset.id, 20, "private sibling turn", () => {
      excludedBodyReads += 1;
    });
    const compaction = {
      firstKeptEntryId: kept.id,
      id: "compaction",
      parentId: kept.id,
      type: "compaction",
    };
    const laterReset = { id: "later-reset", parentId: compaction.id, type: "reset_boundary" };
    const afterClear = turn("after-clear", laterReset.id, 50, "after /clear", () => undefined);
    let branch: (
      | typeof preReset
      | typeof reset
      | typeof compaction
      | { customType: string; data: unknown; id: string; parentId: string | null; type: "custom" }
    )[] = [preReset, reset, compacted, kept, compaction];
    let markers = 0;
    let branchReads = 0;
    const manager = {
      ...base.sessionManager,
      getBranch: () => {
        branchReads += 1;
        return branch;
      },
      getEntries: () => [
        ...branch,
        sibling,
        ...fixture.lines.filter(
          (line) => Reflect.get(line, "customType") !== AGENT_STREAM_BRANCH_ENTRY
        ),
      ],
      getEntry: (id: string) => branch.find((entry) => entry.id === id),
      getLeafId: () => branch.at(-1)?.id ?? null,
    };
    const context: SessionContext = { ...base, sessionManager: manager };
    const start = async () => {
      await envoyExtension({
        ...fixture.pi,
        appendEntry: (customType, data) => {
          fixture.pi.appendEntry(customType, data);
          if (customType !== AGENT_STREAM_BRANCH_ENTRY) return;
          branch = [
            ...branch,
            {
              customType,
              data,
              id: `marker-${++markers}`,
              parentId: manager.getLeafId(),
              type: "custom",
            },
          ];
        },
      });
      await fixture.handlers.get("session_start")?.({}, context);
    };
    await start();
    try {
      const control = () => {
        const subscribed = natsState.controls.get(`agentstream.${session}.control`);
        if (subscribed === undefined) throw new Error("Expected a live control subscription");
        return subscribed;
      };
      const publishHistory = (before: string, inbox: string) =>
        control().push(
          JSON.stringify({ before, type: "history", v: AGENT_STREAM_PROTOCOL }),
          inbox
        );
      const answerOn = (inbox: string) =>
        natsState.published.find((entry) => entry.subject === inbox);

      publishHistory(AGENT_STREAM_HISTORY_PROBE, "inbox-unwatched-history");
      await settle();
      expect(answerOn("inbox-unwatched-history")).toBeUndefined();
      const replay = await replayAnswer(session, "inbox-history-replay");
      expect(replay.frames.filter(({ kind }) => kind === "message")).toHaveLength(1);
      expect(historyBodyReads).toBe(0);
      const before = replay.earlier;
      if (typeof before !== "string") throw new Error("Expected a precompaction cursor");

      const readsAfterReplay = branchReads;
      publishHistory(AGENT_STREAM_HISTORY_PROBE, "inbox-history-probe");
      const probe = await until("the history probe answer", () => answerOn("inbox-history-probe"));
      const decoder = new TextDecoder();
      // A viewer armed again hears the present notice once more, the same frame.
      const notices = () =>
        [
          ...new Set(
            natsState.published
              .filter(({ subject }) => subject === agentStreamFramesSubject(session))
              .map(({ data }) => decoder.decode(data))
          ),
        ]
          .map((frame) => JSON.parse(frame))
          .filter(({ changed, kind }) => changed === true && kind === "conversation");
      expect(JSON.parse(decoder.decode(probe.data))).toEqual({
        frames: [],
        kind: "history",
        session_id: session,
        transcriptSources: { kind: "incomplete", sessions: [] },
        v: 1,
      });
      expect(branchReads).toBe(readsAfterReplay);

      publishHistory(before, "inbox-history-page");
      const answer = await until("the earlier history page", () => answerOn("inbox-history-page"));
      expect(JSON.parse(decoder.decode(answer.data))).toEqual({
        frames: [
          {
            kind: "message",
            message: {
              at: 30,
              historyTie: expect.stringMatching(/^[A-Za-z0-9_-]{43}$/),
              id: "a30",
              parts: [{ text: "active branch before compaction", type: "text" }],
              role: "assistant",
              streaming: false,
            },
            seq: 1,
            v: 1,
          },
        ],
        kind: "history",
        session_id: session,
        transcriptSources: { kind: "incomplete", sessions: [] },
        v: 1,
      });
      expect(historyBodyReads).toBe(1);
      expect(excludedBodyReads).toBe(0);

      const active = branch;
      branch = [preReset, reset];
      await fixture.handlers.get("session_tree")?.({ newLeafId: reset.id }, context);
      expect(notices()).toHaveLength(1);
      const root = await replayAnswer(session, "inbox-history-at-reset");
      expect(root.frames.filter(({ kind }) => kind === "message")).toHaveLength(0);
      expect(root.earlier).toBeNull();
      expect(root.conversation?.id).not.toBe(replay.conversation?.id);
      expect(notices().at(-1)).toMatchObject(root.conversation ?? {});

      branch = active;
      await fixture.handlers.get("session_tree")?.({ newLeafId: compaction.id }, context);
      expect(notices()).toHaveLength(2);
      const restored = await replayAnswer(session, "inbox-history-restored");
      const restoredBefore = restored.earlier;
      if (typeof restoredBefore !== "string") throw new Error("Expected the restored cursor");
      expect(restoredBefore).not.toBe(before);
      expect(restored.conversation?.id).not.toBe(root.conversation?.id);
      expect(notices().at(-1)).toMatchObject(restored.conversation ?? {});
      expect(markers).toBe(2);

      await fixture.handlers.get("session_shutdown")?.({}, context);
      fixture = createPi();
      await start();
      const resumed = await replayAnswer(session, "inbox-history-resumed");
      expect(resumed.conversation?.id).toBe(restored.conversation?.id);
      expect(resumed.frames.filter(({ kind }) => kind === "message")).toHaveLength(1);
      expect(markers).toBe(2);
      const resumedBefore = resumed.earlier;
      if (typeof resumedBefore !== "string") throw new Error("Expected the resumed cursor");
      expect(resumedBefore).not.toBe(restoredBefore);
      publishHistory(restoredBefore, "inbox-before-restart");

      branch = [...branch, { ...laterReset, parentId: manager.getLeafId() ?? "" }];
      control().push(JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }));
      await until("the quiet clear's notice", () => notices().length === 3);
      publishHistory(resumedBefore, "inbox-cleared-history");
      const cleared = await replayAnswer(session, "inbox-cleared-replay");
      expect(answerOn("inbox-before-restart")).toBeUndefined();
      expect(answerOn("inbox-cleared-history")).toBeUndefined();
      expect(cleared.earlier).toBeNull();
      expect(cleared.frames.filter(({ kind }) => kind === "message")).toHaveLength(0);
      expect(cleared.conversation?.id).not.toBe(resumed.conversation?.id);
      expect(notices().at(-1)).toMatchObject(cleared.conversation ?? {});

      branch = [...branch, afterClear];
      await fixture.handlers.get("message_end")?.({ message: afterClear.message }, context);
      const appended = await replayAnswer(session, "inbox-after-clear");
      expect(appended.conversation?.id).toBe(cleared.conversation?.id);
      expect(appended.frames.filter(({ kind }) => kind === "message")).toMatchObject([
        { message: { id: "a50" } },
      ]);
      expect(notices()).toHaveLength(3);
      expect(markers).toBe(2);
      expect(excludedBodyReads).toBe(0);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  }, 30_000);

  test.each(["quiet clear", "reattach"])(
    "an OMP history page does not hold watch/replay or publish after %s",
    async (move) => {
      useRowGuard(30_000);
      globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
      process.env.ENVOY_RESUBSCRIBE_DELAY_MS = "10";
      const entry = `./envoy.ts?agent-stream-pending-page-${move.replace(" ", "-")}`;
      const { default: envoyExtension }: EnvoyModule = await import(entry);
      const fixture = createPi();
      const session = "ses_pending_history";
      const base = sessionContext(session);
      const turns = ["older", "kept"].map((id, index) => ({
        id,
        message: {
          content: [{ text: id, type: "text" }],
          role: "assistant",
          timestamp: 10 + index,
        },
        type: "message",
      }));
      let branch: readonly unknown[] = [
        ...turns,
        { firstKeptEntryId: "kept", id: "compaction", type: "compaction" },
      ];
      const context: SessionContext = {
        ...base,
        sessionManager: {
          ...base.sessionManager,
          getBranch: () => branch,
          getEntries: () => [...branch, ...fixture.lines],
        },
      };
      await envoyExtension(fixture.pi);
      await fixture.handlers.get("session_start")?.({}, context);
      const read = Promise.withResolvers<AgentStreamHistoryPage | undefined>();
      const release = Promise.withResolvers<void>();
      const originalHistory = AgentStreamPublisher.prototype.history;
      const history = spyOn(AgentStreamPublisher.prototype, "history").mockImplementationOnce(
        async function (this: AgentStreamPublisher, sessionID, before) {
          const page = await originalHistory.call(this, sessionID, before);
          read.resolve(page);
          await release.promise;
          return page;
        }
      );
      try {
        const attached = await replayAnswer(session, "inbox-pending-attached");
        if (typeof attached.earlier !== "string") throw new Error("Expected an earlier cursor");
        const subject = agentStreamControlSubject(session);
        const subscription = natsState.controls.get(subject);
        if (subscription === undefined) throw new Error("Expected a control subscription");
        subscription.push(
          JSON.stringify({ before: attached.earlier, type: "history", v: AGENT_STREAM_PROTOCOL }),
          "inbox-pending-old-page"
        );
        expect(await settled("the old page to be read", read.promise)).toMatchObject({
          frames: [{ kind: "message", message: { id: "a10" } }],
        });

        const quick = await replayAnswer(session, "inbox-pending-quick-replay");
        expect(quick.conversation).toEqual(attached.conversation);
        expect(quick.frames.filter(({ kind }) => kind === "message")).toMatchObject([
          { message: { id: "a11" } },
        ]);

        if (move === "quiet clear") {
          branch = [...branch, { id: "clear", type: "reset_boundary" }];
        } else {
          const connection = natsState.connections[0];
          if (connection === undefined) throw new Error("Expected a NATS connection");
          await connection.close();
          subscription.end();
          await until("the replacement control subscription", () => {
            const next = natsState.controls.get(subject);
            return next !== subscription && next?.active() === true;
          });
        }
        const publishedBeforeRelease = natsState.published.length;
        release.resolve();
        await settle();
        expect(
          natsState.published.find(({ subject }) => subject === "inbox-pending-old-page")
        ).toBeUndefined();

        if (move === "quiet clear") {
          expect(
            natsState.published.slice(publishedBeforeRelease).map(({ subject }) => subject)
          ).not.toContain(agentStreamFramesSubject(session));
        }
        const current = await replayAnswer(session, "inbox-pending-current");
        if (move === "quiet clear") {
          expect(current.conversation?.id).not.toBe(attached.conversation?.id);
          expect(current.earlier).toBeNull();
          expect(current.frames.filter(({ kind }) => kind === "message")).toEqual([]);
        } else {
          expect(current.conversation).toEqual(attached.conversation);
        }
      } finally {
        release.resolve();
        history.mockRestore();
        await fixture.handlers.get("session_shutdown")?.({}, context);
      }
    },
    30_000
  );

  test("a follow-up written after later turns keeps the position live gave it in a restore and in a page, and a cursor issued at it reads on", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-follow-up-order"
    );
    const session = "ses_follow_up";
    const base = sessionContext(session);
    const said = (text: string) => [{ text, type: "text" }];
    const entry = (id: string, parentId: string | null, message: object) => ({
      id,
      message,
      parentId,
      type: "message",
    });
    const request = entry("request", null, {
      content: said("the request"),
      role: "user",
      timestamp: 60,
    });
    const working = entry("working", request.id, {
      content: said("working on it"),
      role: "assistant",
      timestamp: 100,
    });
    const done = entry("done", working.id, {
      content: Array.from({ length: 12_000 }, () => ({ text: "x".repeat(40), type: "text" })),
      role: "assistant",
      timestamp: 150,
    });
    const followUp = entry("follow-up", done.id, {
      content: said("a follow-up queued during the run"),
      role: "user",
      timestamp: 65,
    });
    const answer = entry("answer", followUp.id, {
      content: said("the answer to it"),
      role: "assistant",
      timestamp: 200,
    });
    const written = [request, working, done, followUp, answer];
    const compaction = (firstKeptEntryId: string) => ({
      firstKeptEntryId,
      id: `compaction-${firstKeptEntryId}`,
      parentId: answer.id,
      type: "compaction",
    });
    let branch: readonly { readonly id: string }[] = written.slice(0, 2);
    const manager = {
      ...base.sessionManager,
      getBranch: () => branch,
      getEntries: () => [...branch, ...fixture.lines],
      getEntry: (id: string) => branch.find((each) => each.id === id),
      getLeafId: () => branch.at(-1)?.id ?? null,
    };
    const context: SessionContext = { ...base, sessionManager: manager };
    let fixture = createPi();
    const start = async () => {
      fixture = createPi();
      await envoyExtension(fixture.pi);
      await fixture.handlers.get("session_start")?.({}, context);
    };
    const decoder = new TextDecoder();
    const placed = (frames: readonly unknown[]) =>
      (frames as readonly AgentStreamFrame[]).flatMap((frame) =>
        frame.kind === "message" ? [{ at: frame.message.at, id: frame.message.id }] : []
      );
    const page = async (before: unknown, inbox: string): Promise<AgentStreamHistoryPage> => {
      if (typeof before !== "string") throw new Error(`Expected a cursor to read ${inbox} with`);
      natsState.controls
        .get(agentStreamControlSubject(session))
        ?.push(JSON.stringify({ before, type: "history", v: AGENT_STREAM_PROTOCOL }), inbox);
      const answered = await until(`the history page on ${inbox}`, () =>
        natsState.published.find(({ subject }) => subject === inbox)
      );
      return JSON.parse(decoder.decode(answered.data));
    };

    await start();
    try {
      await replayAnswer(session, "inbox-follow-up-watch");
      for (const next of written.slice(2)) {
        await fixture.handlers.get("message_start")?.({ message: next.message }, context);
        branch = [...branch, next];
        await fixture.handlers.get("message_end")?.({ message: next.message }, context);
      }
      const live = placed(
        natsState.published
          .filter(({ subject }) => subject === agentStreamFramesSubject(session))
          .map(({ data }) => JSON.parse(decoder.decode(data)))
      );
      expect(live.filter(({ id }) => id === "u65")).toEqual([{ at: 151, id: "u65" }]);
      const replay = await replayAnswer(session, "inbox-follow-up-live-replay");
      expect(placed(replay.frames)).toEqual([
        { at: 151, id: "u65" },
        { at: 200, id: "a200" },
      ]);
      await fixture.handlers.get("session_shutdown")?.({}, context);

      branch = [...written, compaction(working.id)];
      await start();
      const restored = await replayAnswer(session, "inbox-follow-up-restored");
      expect(placed(restored.frames)).toEqual([
        { at: 151, id: "u65" },
        { at: 200, id: "a200" },
      ]);
      const beforeRestored = await page(restored.earlier, "inbox-follow-up-restored-page");
      expect(placed(beforeRestored.frames)).toEqual([{ at: 150, id: "a150" }]);
      await fixture.handlers.get("session_shutdown")?.({}, context);

      branch = [...written, compaction(followUp.id)];
      await start();
      const atCut = await replayAnswer(session, "inbox-follow-up-at-cut");
      expect(placed(atCut.frames)).toEqual([
        { at: 151, id: "u65" },
        { at: 200, id: "a200" },
      ]);
      const beforeCut = await page(atCut.earlier, "inbox-follow-up-at-cut-page");
      expect(placed(beforeCut.frames)).toEqual([{ at: 150, id: "a150" }]);
      const firstTurns = await page(beforeCut.earlier, "inbox-follow-up-at-cut-first");
      expect(placed(firstTurns.frames)).toEqual([
        { at: 60, id: "u60" },
        { at: 100, id: "a100" },
      ]);
      expect(firstTurns.earlier).toBeUndefined();
      await fixture.handlers.get("session_shutdown")?.({}, context);

      branch = [...written, compaction(answer.id)];
      await start();
      const cut = await replayAnswer(session, "inbox-follow-up-cut");
      expect(placed(cut.frames)).toEqual([{ at: 200, id: "a200" }]);
      const first = await page(cut.earlier, "inbox-follow-up-first-page");
      expect(placed(first.frames)).toEqual([{ at: 151, id: "u65" }]);
      const second = await page(first.earlier, "inbox-follow-up-second-page");
      expect(placed(second.frames)).toEqual([{ at: 150, id: "a150" }]);
      const third = await page(second.earlier, "inbox-follow-up-third-page");
      expect(placed(third.frames)).toEqual([
        { at: 60, id: "u60" },
        { at: 100, id: "a100" },
      ]);
      expect(third.earlier).toBeUndefined();
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });
});

describe("what a viewer is replayed", () => {
  test(
    "after a rollback with no event, a viewer of the session left is replayed nothing of the one returned to",
    inRow(async () => {
      globalThis.fetch = standInFetch(async (input, init) =>
        responseWithRegistration(input, init, [])
      );
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?agent-stream-ring-per-session"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const first = sessionContext("ses_ring_a");
      const stop = rowSessionShutdown(fixture, first);
      await fixture.handlers.get("session_start")?.({}, first);
      const second = sessionContext("ses_ring_b");
      await fixture.handlers.get("session_switch")?.({}, second);
      const control = natsState.controls.get("agentstream.ses_ring_b.control");
      expect(control?.active()).toBe(true);
      const say = (text: string, timestamp: number) => ({
        message: {
          content: [{ text, type: "text" }],
          role: "assistant",
          timestamp,
        },
      });
      const ownTurn = "a turn of the session switched to";
      await fixture.handlers.get("message_end")?.(say(ownTurn, 40), second);
      const returnedTurn = "a turn of the session returned to";
      await fixture.handlers.get("message_end")?.(say(returnedTurn, 50), first);

      control?.push(JSON.stringify({ type: "watch", v: 1 }));
      control?.push(JSON.stringify({ type: "replay", v: 1 }), "inbox-viewer-of-b");
      const answer = await until(
        "the replay's answer to B's viewer",
        rowProbe(() => natsState.published.find((each) => each.subject === "inbox-viewer-of-b"))
      );
      const replayed = new TextDecoder().decode(answer.data);
      expect(replayed).toContain(ownTurn);
      expect(replayed).not.toContain(returnedTurn);
      await stop();
    })
  );

  const replayFrames = async (session: string, inbox: string) =>
    (await replayAnswer(session, inbox)).frames;

  const viewerReplay = async (session: string, inbox: string) =>
    (await replayFrames(session, inbox)).flatMap((frame) => {
      if (frame.kind === "tool-result") {
        return [
          {
            call: z.object({ toolCallId: z.string() }).parse(frame.result).toolCallId,
          },
        ];
      }
      if (frame.kind !== "message") return [];
      const message = z
        .object({
          dispatchMessageId: z.string().optional(),
          id: z.string(),
          parts: z.array(z.unknown()),
          role: z.string(),
        })
        .parse(frame.message);
      const { dispatchMessageId, id, parts, role } = message;
      return [{ dispatchMessageId, id, role, ...(id.startsWith("e:") && { parts }) }];
    });

  const resumedTranscript = (sent: string): unknown[] => [
    {
      id: "e0",
      modelId: "claude-opus-5",
      provider: "anthropic",
      type: "model_change",
    },
    {
      customType: "envoy-dispatch-handled-attempt",
      data: { attempt: 1, message_id: sent },
      id: "e1",
      type: "custom",
    },
    {
      id: "e2",
      message: {
        content: [{ text: "What changed?", type: "text" }],
        role: "user",
        tag: sent,
        timestamp: 10,
      },
      type: "message",
    },
    {
      id: "e3",
      message: {
        content: [
          { text: "Reading it.", type: "text" },
          {
            arguments: { path: "a.ts" },
            id: "call-1",
            name: "read",
            type: "toolCall",
          },
        ],
        role: "assistant",
        timestamp: 20,
      },
      type: "message",
    },
    {
      id: "e4",
      message: {
        content: [{ text: "export {};", type: "text" }],
        isError: false,
        role: "toolResult",
        timestamp: 30,
        toolCallId: "call-1",
        toolName: "read",
      },
      type: "message",
    },
    {
      content: "A card the session showed.",
      customType: "envoy-message",
      details: { envoyCard: "card-1" },
      display: true,
      id: "e5",
      timestamp: new Date(40).toISOString(),
      type: "custom_message",
    },
    {
      content: "A card the session kept out of sight.",
      customType: "envoy-message",
      details: { envoyCard: "card-2" },
      display: false,
      id: "e6",
      timestamp: new Date(45).toISOString(),
      type: "custom_message",
    },
    {
      firstKeptEntryId: "e2",
      id: "e7",
      summary: "The conversation so far.",
      type: "compaction",
    },
    {
      id: "e8",
      message: {
        content: [{ text: "A line another input sent.", type: "text" }],
        role: "user",
        tag: "other-input",
        timestamp: 50,
      },
      type: "message",
    },
    {
      id: "e9",
      message: {
        content: [{ text: "Done.", type: "text" }],
        role: "assistant",
        timestamp: 60,
      },
      type: "message",
    },
  ];

  const resumedTurns = (sent: string) => [
    { dispatchMessageId: sent, id: `u10:${sent}`, role: "user" },
    { dispatchMessageId: undefined, id: "a20", role: "assistant" },
    { call: "call-1" },
    { dispatchMessageId: undefined, id: "c40:card-1", role: "user" },
    {
      dispatchMessageId: undefined,
      id: "e:omp:e6",
      parts: [
        { text: "Envoy notice:", type: "text" },
        { text: "A card the session kept out of sight.", type: "text" },
      ],
      role: "user",
    },
    { dispatchMessageId: undefined, id: "u50:other-input", role: "user" },
    { dispatchMessageId: undefined, id: "a60", role: "assistant" },
  ];

  test(
    "a session the host resumes at its start replays the turns its transcript holds",
    inRow(async () => {
      globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?agent-stream-resumed-start"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const sent = "22222222-2222-4222-8222-222222222222";
      const transcript = resumedTranscript(sent);
      const base = sessionContext("ses_resumed");
      const resumed: SessionContext = {
        ...base,
        sessionManager: {
          ...base.sessionManager,
          getBranch: () => transcript,
          getEntries: () => [...transcript, ...fixture.lines],
        },
      };
      await fixture.handlers.get("session_start")?.({}, resumed);

      expect(await viewerReplay("ses_resumed", "inbox-resumed-viewer")).toEqual(resumedTurns(sent));
      await fixture.handlers.get("session_shutdown")?.({}, resumed);
    })
  );

  test(
    "a resumed session's tool result keeps its output in the replay after the host prunes it",
    inRow(async () => {
      globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?agent-stream-pruned-after-take-up"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const transcript = resumedTranscript("44444444-4444-4444-8444-444444444444");
      const base = sessionContext("ses_pruned_later");
      const resumed: SessionContext = {
        ...base,
        sessionManager: {
          ...base.sessionManager,
          getBranch: () => transcript,
          getEntries: () => [...transcript, ...fixture.lines],
        },
      };
      await fixture.handlers.get("session_start")?.({}, resumed);
      const pruned = Object(transcript[4]);
      expect(Reflect.get(pruned, "id")).toBe("e4");
      Reflect.set(Reflect.get(pruned, "message"), "content", [
        { text: "[Superseded by a newer read of this file]", type: "text" },
      ]);

      const outputs = (await replayFrames("ses_pruned_later", "inbox-pruned-later-viewer")).flatMap(
        (frame) =>
          frame.kind === "tool-result"
            ? [z.object({ output: z.string() }).parse(frame.result).output]
            : []
      );
      expect(outputs).toEqual(["export {};"]);
      await fixture.handlers.get("session_shutdown")?.({}, resumed);
    })
  );

  test(
    "a session the host resumes by a switch replays its own transcript's turns alone",
    inRow(async () => {
      globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?agent-stream-resumed-switch"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const left = sessionContext("ses_left");
      await fixture.handlers.get("session_start")?.({}, left);
      const leftTurn = "a turn of the session the host left";
      await fixture.handlers.get("message_end")?.(
        {
          message: {
            content: [{ text: leftTurn, type: "text" }],
            role: "assistant",
            timestamp: 5,
          },
        },
        left
      );
      const sent = "33333333-3333-4333-8333-333333333333";
      const transcript = resumedTranscript(sent);
      const base = sessionContext("ses_switched_to");
      const switched: SessionContext = {
        ...base,
        sessionManager: {
          ...base.sessionManager,
          getBranch: () => transcript,
          getEntries: () => [...transcript, ...fixture.lines],
        },
      };
      await fixture.handlers.get("session_switch")?.({ reason: "resume" }, switched);

      expect(await viewerReplay("ses_switched_to", "inbox-switched-viewer")).toEqual(
        resumedTurns(sent)
      );
      await fixture.handlers.get("session_shutdown")?.({}, switched);
    })
  );

  test(
    "a session that starts fresh replays only the turns it records",
    inRow(async () => {
      globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?agent-stream-fresh-start"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const base = sessionContext("ses_fresh");
      const fresh: SessionContext = {
        ...base,
        sessionManager: {
          ...base.sessionManager,
          getBranch: () => [],
          getEntries: () => [],
        },
      };
      await fixture.handlers.get("session_start")?.({}, fresh);
      await fixture.handlers.get("message_end")?.(
        {
          message: {
            content: [{ text: "The first turn.", type: "text" }],
            role: "assistant",
            timestamp: 7,
          },
        },
        fresh
      );

      expect(await viewerReplay("ses_fresh", "inbox-fresh-viewer")).toEqual([
        { dispatchMessageId: undefined, id: "a7", role: "assistant" },
      ]);
      await fixture.handlers.get("session_shutdown")?.({}, fresh);
    })
  );

  test(
    "a session whose ring holds a turn recorded before its pass still replays its earlier turns",
    inRow(async () => {
      globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?agent-stream-ring-before-the-pass"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const earlier = [
        {
          id: "e0",
          message: {
            content: [{ text: "A turn of its own, before the move.", type: "text" }],
            role: "assistant",
            timestamp: 10,
          },
          type: "message",
        },
      ];
      const base = sessionContext("ses_rolled_back");
      const rolledBack: SessionContext = {
        ...base,
        sessionManager: {
          ...base.sessionManager,
          getBranch: () => earlier,
          getEntries: () => [...earlier, ...fixture.lines],
        },
      };
      await fixture.handlers.get("session_start")?.({}, rolledBack);
      await fixture.handlers.get("session_switch")?.(
        { reason: "new" },
        sessionContext("ses_other")
      );
      await fixture.handlers.get("message_end")?.(
        {
          message: {
            content: [{ text: "A turn after the move back.", type: "text" }],
            role: "assistant",
            timestamp: 20,
          },
        },
        rolledBack
      );
      await fixture.handlers.get("session_switch")?.({ reason: "new" }, rolledBack);

      expect(await viewerReplay("ses_rolled_back", "inbox-rolled-back-viewer")).toEqual([
        { dispatchMessageId: undefined, id: "a10", role: "assistant" },
        { dispatchMessageId: undefined, id: "a20", role: "assistant" },
      ]);
      await fixture.handlers.get("session_shutdown")?.({}, rolledBack);
    })
  );

  test(
    "a session taken up again while its ring is watched replays the turns the ring holds",
    inRow(async () => {
      globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
      const { default: envoyExtension }: EnvoyModule = await import(
        "./envoy.ts?agent-stream-filled-once"
      );
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      const { historyMessages } = AGENT_STREAM_LIMITS;
      const say = (at: number) => ({
        content: [{ text: `turn ${at}`, type: "text" }],
        role: "assistant",
        timestamp: at,
      });
      const transcript = Array.from({ length: historyMessages }, (_, index) => ({
        id: `e${index}`,
        message: say(index + 1),
        type: "message",
      }));
      const base = sessionContext("ses_filled_once");
      const watched: SessionContext = {
        ...base,
        sessionManager: {
          ...base.sessionManager,
          getBranch: () => transcript,
          getEntries: () => [...transcript, ...fixture.lines],
        },
      };
      await fixture.handlers.get("session_start")?.({}, watched);
      expect(await viewerReplay("ses_filled_once", "inbox-filled-first")).toHaveLength(
        historyMessages
      );
      await fixture.handlers.get("message_end")?.({ message: say(historyMessages + 1) }, watched);
      await fixture.handlers.get("session_switch")?.({ reason: "new" }, sessionContext("ses_away"));
      await fixture.handlers.get("session_switch")?.({ reason: "resume" }, watched);

      const replayed = await viewerReplay("ses_filled_once", "inbox-filled-again");
      expect(replayed).toHaveLength(historyMessages);
      expect(replayed.slice(0, 2).map((row) => ("id" in row ? row.id : row.call))).toEqual([
        "a2",
        "a3",
      ]);
      expect(replayed.at(-1)).toEqual({
        dispatchMessageId: undefined,
        id: `a${historyMessages + 1}`,
        role: "assistant",
      });
      await fixture.handlers.get("session_shutdown")?.({}, watched);
    })
  );
});
