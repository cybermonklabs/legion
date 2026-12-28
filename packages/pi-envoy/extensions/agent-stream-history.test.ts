import { describe, expect, spyOn, test } from "bun:test";
import {
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_PROTOCOL,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts";
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream";
import { LOOP_SLICE_MS } from "@legion/pi-shared/loop-slice";
import type { HostEntry, SessionReducer } from "@legion/pi-shared/pi-types";
import { TestSessionHistoryNotLoadedError } from "@legion/pi-shared/test/host-registry";
import { fullAnswer, resumedAcross } from "@legion/pi-shared/test/session-reducers";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { settled, until } from "@legion/test-fixtures/wait";
import { AGENT_STREAM_BRANCH_ENTRY } from "../src/transcript-branch";
import { replayAnswer } from "../test/agent-stream-harness";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  type PiFixture,
  sessionContext,
  settle,
  useExtensionHarness,
} from "../test/extension-harness";
import { natsState, responseWithRegistration } from "../test/listener-stand-in";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();

describe("envoy OMP extension", () => {
  // If this test fails because it is brittle, delete it.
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
      getEntries: () => [...branch, sibling],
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

  // If this test fails because it is brittle, delete it.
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
          getEntries: () => branch,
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

  // If this test fails because it is brittle, delete it.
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
      getEntries: () => branch,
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

  test("a partial OMP resume starts the stream from its reducers and loads older entries only for a viewer's arm", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-partial-history"
    );
    const session = "ses_partial_history";
    const base = sessionContext(session);
    const origin = Date.now() - 60_000;
    const stamp = (at: number) => new Date(origin + at).toISOString();
    const preCut = (bodies: readonly string[]) =>
      bodies.filter((id) => id === "pre-reset" || id === "earlier");
    const transcript = () => {
      const bodies: string[] = [];
      const turn = (id: string, parentId: string | null, at: number): HostEntry => ({
        id,
        message: {
          get content() {
            bodies.push(id);
            return [{ text: `${id} turn`, type: "text" }];
          },
          role: "assistant",
          timestamp: at,
        },
        parentId,
        timestamp: stamp(at),
        type: "message",
      });
      const entries: HostEntry[] = [
        turn("pre-reset", null, 10),
        { id: "reset", parentId: "pre-reset", timestamp: stamp(15), type: "reset_boundary" },
        turn("earlier", "reset", 20),
        {
          customType: AGENT_STREAM_BRANCH_ENTRY,
          data: { id: "before-cut" },
          id: "marker",
          parentId: "earlier",
          timestamp: stamp(25),
          type: "custom",
        },
        turn("kept", "marker", 30),
        {
          firstKeptEntryId: "kept",
          id: "compaction",
          parentId: "kept",
          timestamp: stamp(35),
          type: "compaction",
        },
        turn("tail", "compaction", 40),
      ];
      return { bodies, entries };
    };
    const host = (
      { bodies, entries }: { readonly bodies: string[]; readonly entries: HostEntry[] },
      partial: boolean
    ) => {
      let leaf = String(entries.at(-1)?.id);
      let loaded = !partial;
      const counts = { fenced: 0, loads: 0 };
      const entry = (id: unknown) => entries.find((each) => each.id === id);
      const path = (): HostEntry[] => {
        const found: HostEntry[] = [];
        for (let at = entry(leaf); at !== undefined; at = entry(at.parentId)) found.unshift(at);
        return found;
      };
      const cut = entries.findIndex((each) => each.id === "kept");
      const behindCut = <T>(read: () => T): T => {
        if (loaded) return read();
        counts.fenced += 1;
        throw new TestSessionHistoryNotLoadedError("read the entries before the cut");
      };
      const fromCut = {
        isHistoryLoaded: () => loaded,
        loadHistory: async () => {
          counts.loads += 1;
          loaded = true;
        },
        readReducer<State, Answer, Query>(
          reducer: SessionReducer<State, Answer, Query>,
          query: Query
        ): Answer {
          return loaded
            ? fullAnswer(reducer, entries, path(), Date.now(), query)
            : resumedAcross(reducer, entries, path(), query, ["kept"], Date.now());
        },
      };
      const manager = {
        ...base.sessionManager,
        getBranch: () => behindCut(path),
        getEntries: () => behindCut(() => [...entries]),
        getEntry: (id: string) => {
          const index = entries.findIndex((each) => each.id === id);
          return index < cut ? behindCut(() => entries[index]) : entries[index];
        },
        getLeafId: () => leaf,
        ...(partial ? fromCut : {}),
      };
      const context: SessionContext = { ...base, sessionManager: manager };
      return {
        bodies,
        context,
        counts,
        entries,
        append: (made: Record<string, unknown>, id: string) => {
          entries.push({ ...made, id, parentId: leaf, timestamp: new Date().toISOString() });
          leaf = id;
        },
        navigate: (id: string) => {
          leaf = id;
        },
      };
    };
    const start = async (current: {
      readonly context: SessionContext;
      readonly append: (made: Record<string, unknown>, id: string) => void;
    }) => {
      const fixture = createPi();
      let markers = 0;
      await envoyExtension({
        ...fixture.pi,
        appendEntry: (customType, data) => {
          fixture.pi.appendEntry(customType, data);
          if (customType !== AGENT_STREAM_BRANCH_ENTRY) return;
          markers += 1;
          current.append({ customType, data, type: "custom" }, `navigation-${markers}`);
        },
      });
      await fixture.handlers.get("session_start")?.({}, current.context);
      return fixture;
    };
    const markersOf = (fixture: PiFixture) =>
      fixture.entries.filter(({ customType }) => customType === AGENT_STREAM_BRANCH_ENTRY).length;
    const decoder = new TextDecoder();
    const messagesOf = (frames: readonly Record<string, unknown>[]) =>
      frames.filter(({ kind }) => kind === "message").map(({ message }) => message);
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
    const notices = () =>
      natsState.published
        .filter(({ subject }) => subject === agentStreamFramesSubject(session))
        .map(({ data }) => JSON.parse(decoder.decode(data)))
        .filter(({ changed, kind }) => changed === true && kind === "conversation");

    const whole = host(transcript(), false);
    let fixture = await start(whole);
    let current = whole;
    try {
      const wholeReplay = await replayAnswer(session, "inbox-partial-whole-replay");
      const wholePage = await page(wholeReplay.earlier, "inbox-partial-whole-page");
      expect(wholeReplay.conversation?.id).toBe("branch:before-cut");
      expect(messagesOf(wholeReplay.frames)).toMatchObject([
        { id: "a30" },
        { id: "e:omp:compaction" },
        { id: "a40" },
      ]);
      expect(messagesOf(wholePage.frames)).toMatchObject([{ id: "a20" }]);
      await fixture.handlers.get("session_shutdown")?.({}, whole.context);

      const resumed = host(transcript(), true);
      current = resumed;
      fixture = await start(resumed);
      expect(resumed.counts).toEqual({ fenced: 0, loads: 0 });
      expect(preCut(resumed.bodies)).toEqual([]);
      const replay = await replayAnswer(session, "inbox-partial-replay");
      expect(resumed.counts).toEqual({ fenced: 0, loads: 1 });
      expect(replay.conversation?.id).toBe(wholeReplay.conversation?.id);
      expect(messagesOf(replay.frames)).toEqual(messagesOf(wholeReplay.frames));
      expect(preCut(resumed.bodies)).toEqual([]);
      const earlier = await page(replay.earlier, "inbox-partial-page");
      expect(earlier.frames).toEqual(wholePage.frames);
      expect(preCut(resumed.bodies)).toEqual(["earlier"]);
      expect(resumed.counts).toEqual({ fenced: 0, loads: 1 });
      await fixture.handlers.get("session_shutdown")?.({}, resumed.context);

      const cleared = host(transcript(), true);
      current = cleared;
      fixture = await start(cleared);
      cleared.append({ type: "reset_boundary" }, "clear");
      const after = {
        content: [{ text: "after /clear", type: "text" }],
        role: "assistant",
        timestamp: 50,
      };
      await fixture.handlers.get("message_start")?.({ message: after }, cleared.context);
      cleared.append({ message: after, type: "message" }, "after-clear");
      await fixture.handlers.get("message_end")?.({ message: after }, cleared.context);
      const reset = await replayAnswer(session, "inbox-partial-cleared");
      expect(cleared.counts).toEqual({ fenced: 0, loads: 0 });
      expect(reset.conversation?.id).toBe("reset:clear");
      expect(reset.earlier).toBeNull();
      expect(messagesOf(reset.frames)).toMatchObject([{ id: "a50" }]);

      const announced = notices().length;
      cleared.navigate("tail");
      await fixture.handlers.get("session_tree")?.({ newLeafId: "tail" }, cleared.context);
      expect(cleared.counts).toEqual({ fenced: 0, loads: 1 });
      expect(markersOf(fixture)).toBe(1);
      expect(notices()).toHaveLength(announced + 1);
      const navigated = await replayAnswer(session, "inbox-partial-navigated");
      expect(navigated.conversation?.id).toMatch(/^branch:/);
      expect(navigated.conversation?.id).not.toBe(wholeReplay.conversation?.id);
      expect(notices().at(-1)).toMatchObject(navigated.conversation ?? {});
      expect(messagesOf(navigated.frames)).toEqual(messagesOf(wholeReplay.frames));
      expect(markersOf(fixture)).toBe(1);
      await fixture.handlers.get("session_shutdown")?.({}, cleared.context);

      const continued = host({ bodies: [], entries: cleared.entries }, true);
      current = continued;
      fixture = await start(continued);
      expect(continued.counts).toEqual({ fenced: 0, loads: 0 });
      const restored = await replayAnswer(session, "inbox-partial-navigation-resumed");
      expect(restored.conversation?.id).toBe(navigated.conversation?.id);
      expect(messagesOf(restored.frames)).toEqual(messagesOf(wholeReplay.frames));
      expect(continued.counts).toEqual({ fenced: 0, loads: 1 });
      expect(markersOf(fixture)).toBe(0);
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, current.context);
    }
  });

  test("refreshes and answers queued behind a partial OMP session's history load act only while that session is open", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-queued-owner"
    );
    const firstSession = "ses_queued_first";
    const secondSession = "ses_queued_second";
    const base = sessionContext(firstSession);
    const stamp = (at: number) => new Date(Date.now() - 60_000 + at).toISOString();
    const load = Promise.withResolvers<void>();
    const opened = (
      id: string,
      written: (
        turn: (name: string, parentId: string | null, at: number) => HostEntry
      ) => HostEntry[],
      cut?: string
    ) => {
      const bodies: string[] = [];
      const entries = written((name, parentId, at) => ({
        id: name,
        message: {
          get content() {
            bodies.push(name);
            return [{ text: `${name} turn`, type: "text" }];
          },
          role: "assistant",
          timestamp: at,
        },
        parentId,
        timestamp: stamp(at),
        type: "message",
      }));
      let leaf = String(entries.at(-1)?.id);
      let loaded = cut === undefined;
      const counts = { loads: 0, reads: 0 };
      const entry = (at: unknown) => entries.find((each) => each.id === at);
      const path = (): HostEntry[] => {
        const found: HostEntry[] = [];
        for (let at = entry(leaf); at !== undefined; at = entry(at.parentId)) found.unshift(at);
        return found;
      };
      const behind = entries.findIndex((each) => each.id === cut);
      const behindCut = <T>(read: () => T): T => {
        if (loaded) return read();
        throw new TestSessionHistoryNotLoadedError("read the entries before the cut");
      };
      return {
        bodies,
        counts,
        entries,
        id,
        append: (made: Record<string, unknown>, appended: string) => {
          entries.push({ ...made, id: appended, parentId: leaf, timestamp: stamp(200) });
          leaf = appended;
        },
        navigate: (to: string) => {
          leaf = to;
        },
        manager: {
          getBranch: () => behindCut(path),
          getEntries: () => behindCut(() => [...entries]),
          getEntry: (at: string) => {
            const index = entries.findIndex((each) => each.id === at);
            return index < behind ? behindCut(() => entries[index]) : entries[index];
          },
          getLeafId: () => leaf,
          isHistoryLoaded: () => loaded,
          loadHistory: async () => {
            counts.loads += 1;
            await load.promise;
            loaded = true;
          },
          readReducer<State, Answer, Query>(
            reducer: SessionReducer<State, Answer, Query>,
            query: Query
          ): Answer {
            counts.reads += 1;
            return loaded
              ? fullAnswer(reducer, entries, path(), Date.now(), query)
              : resumedAcross(reducer, entries, path(), query, [String(cut)], Date.now());
          },
        },
      };
    };
    const first = opened(
      firstSession,
      (turn) => [
        turn("earlier", null, 20),
        turn("kept", "earlier", 30),
        {
          firstKeptEntryId: "kept",
          id: "compaction",
          parentId: "kept",
          timestamp: stamp(35),
          type: "compaction",
        },
        turn("tail", "compaction", 40),
      ],
      "kept"
    );
    const second = opened(secondSession, (turn) => [
      turn("second-first", null, 100),
      turn("second-last", "second-first", 110),
    ]);
    let open = first;
    const manager = {
      ...base.sessionManager,
      getSessionId: () => open.id,
      getBranch: () => open.manager.getBranch(),
      getEntries: () => open.manager.getEntries(),
      getEntry: (id: string) => open.manager.getEntry(id),
      getLeafId: () => open.manager.getLeafId(),
      isHistoryLoaded: () => open.manager.isHistoryLoaded(),
      loadHistory: () => open.manager.loadHistory(),
      readReducer: <State, Answer, Query>(
        reducer: SessionReducer<State, Answer, Query>,
        query: Query
      ): Answer => open.manager.readReducer(reducer, query),
    };
    const context: SessionContext = { ...base, sessionManager: manager };
    const fixture = createPi();
    let markers = 0;
    await envoyExtension({
      ...fixture.pi,
      appendEntry: (customType, data) => {
        fixture.pi.appendEntry(customType, data);
        if (customType !== AGENT_STREAM_BRANCH_ENTRY) return;
        markers += 1;
        open.append({ customType, data, type: "custom" }, `navigation-${markers}`);
      },
    });
    await fixture.handlers.get("session_start")?.({}, context);
    const decoder = new TextDecoder();
    const control = (id: string) => natsState.controls.get(agentStreamControlSubject(id));
    const answerOn = (inbox: string) =>
      natsState.published.find(({ subject }) => subject === inbox);
    const messagesOf = (frames: readonly Record<string, unknown>[]) =>
      frames.filter(({ kind }) => kind === "message").map(({ message }) => message);
    try {
      control(firstSession)?.push(JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }));
      await until("the first session's load", () => first.counts.loads === 1);
      control(firstSession)?.push(
        JSON.stringify({ type: "replay", v: AGENT_STREAM_PROTOCOL }),
        "inbox-queued-replay"
      );
      control(firstSession)?.push(
        JSON.stringify({ type: "interrupt", turnId: "no-turn", v: AGENT_STREAM_PROTOCOL }),
        "inbox-queued-stop"
      );
      const stopped = await until("the Stop's answer while the load waits", () =>
        answerOn("inbox-queued-stop")
      );
      expect(JSON.parse(decoder.decode(stopped.data))).toEqual({
        outcome: "nothing_to_stop",
        v: AGENT_STREAM_PROTOCOL,
      });
      const started = fixture.handlers.get("message_start")?.(
        {
          message: {
            content: [{ text: "a turn the first session started", type: "text" }],
            role: "assistant",
            timestamp: 45,
          },
        },
        context
      );

      open = second;
      const released = natsState.published.length;
      load.resolve();
      await settled("the first session's queued message", Promise.resolve(started));
      await settle();
      expect(first.counts.loads).toBe(1);
      expect(second.counts.reads).toBe(0);
      expect(markers).toBe(0);
      expect(second.entries.map(({ id }) => id)).toEqual(["second-first", "second-last"]);
      const firstFrames = agentStreamFramesSubject(firstSession);
      const afterRelease = natsState.published.slice(released);
      expect(afterRelease.filter(({ subject }) => subject === firstFrames)).toEqual([]);
      expect(answerOn("inbox-queued-replay")).toBeUndefined();

      await fixture.handlers.get("session_switch")?.({ reason: "resume" }, context);
      const replay = await replayAnswer(secondSession, "inbox-queued-second");
      expect(replay.conversation?.id).toBe(`session:${secondSession}`);
      expect(messagesOf(replay.frames)).toMatchObject([{ id: "a100" }, { id: "a110" }]);
      expect(markers).toBe(0);
      expect(answerOn("inbox-queued-replay")).toBeUndefined();

      const reads = second.counts.reads;
      const bodies = [...second.bodies];
      second.navigate("second-first");
      control(secondSession)?.push(
        JSON.stringify({
          before: AGENT_STREAM_HISTORY_PROBE,
          type: "history",
          v: AGENT_STREAM_PROTOCOL,
        }),
        "inbox-queued-moved-probe"
      );
      await settle();
      expect(answerOn("inbox-queued-moved-probe")).toBeUndefined();
      expect(second.counts.reads).toBeGreaterThan(reads);
      expect(second.bodies).toEqual(bodies);
    } finally {
      load.resolve();
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a viewer's whole-transcript walk that the host leaves for another session between slices reads nothing of that session and publishes nothing for the one it left", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-walk-left"
    );
    const hosts = await switchingHosts(envoyExtension, "ses_walk_left", "ses_walk_moved_to");
    const { context, first, fixture, second } = hosts;
    const realNow = performance.now.bind(performance);
    let skipped = 0;
    const clock = spyOn(performance, "now").mockImplementation(() => realNow() + skipped);
    const realSetTimeout = globalThis.setTimeout;
    let pausing = false;
    const paused: (() => void)[] = [];
    const timers = spyOn(globalThis, "setTimeout").mockImplementation(((
      callback: () => void,
      delay?: number
    ) => {
      if (pausing && !delay) {
        pausing = false;
        paused.push(callback);
        return realSetTimeout(() => undefined, 0);
      }
      return realSetTimeout(callback, delay);
    }) as typeof setTimeout);
    hosts.onEarlyOrigins(() => {
      skipped += LOOP_SLICE_MS;
      pausing = true;
    });
    try {
      hosts.control(first.id)?.push(JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }));
      await until("the walk's first slice to end", () => paused.length > 0);
      expect(first.counts.loads).toBe(1);

      hosts.moveTo(second);
      const moved = natsState.published.length;
      for (let next = paused.shift(); next !== undefined; next = paused.shift()) next();
      await settle();
      expect(second.counts).toEqual({ entries: 0, loads: 0, reads: 0 });
      const firstFrames = agentStreamFramesSubject(first.id);
      expect(
        natsState.published.slice(moved).filter(({ subject }) => subject === firstFrames)
      ).toEqual([]);

      await fixture.handlers.get("session_switch")?.({ reason: "resume" }, context);
      const replay = await replayAnswer(second.id, "inbox-walk-left-second");
      expect(replay.conversation?.id).toBe(`session:${second.id}`);
      expect(
        replay.frames.filter(({ kind }) => kind === "message").map(({ message }) => message)
      ).toMatchObject([{ id: "a100" }, { id: "a110" }]);
    } finally {
      timers.mockRestore();
      clock.mockRestore();
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test("a history page whose host moved to another session while the page was built reads nothing of that session", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-page-left"
    );
    const hosts = await switchingHosts(envoyExtension, "ses_page_left", "ses_page_moved_to");
    const { context, first, fixture, second } = hosts;
    try {
      const replay = await replayAnswer(first.id, "inbox-page-left-replay");
      const before = replay.earlier;
      if (typeof before !== "string") throw new Error("Expected a cursor before the cut");
      expect(first.counts.loads).toBe(1);

      hosts.moveAfterNextBranchRead(second);
      hosts
        .control(first.id)
        ?.push(
          JSON.stringify({ before, type: "history", v: AGENT_STREAM_PROTOCOL }),
          "inbox-page-left"
        );
      await until("the host to move during the page", () => hosts.open() === second);
      await settle();
      expect(second.counts).toEqual({ entries: 0, loads: 0, reads: 0 });
      expect(
        natsState.published.find(({ subject }) => subject === "inbox-page-left")
      ).toBeUndefined();
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  test.each([
    ["is loaded", "loaded"],
    ["loads for the page", "loading"],
  ] as const)(
    "a history page whose host moves to another session in the settlement before the page resumes, while that session's history %s, places none of its rows",
    async (_history, path) => {
      globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
      const { default: envoyExtension }: EnvoyModule = await import(
        `./envoy.ts?agent-stream-page-rows-${path}`
      );
      const hosts = await switchingHosts(
        envoyExtension,
        `ses_page_rows_${path}`,
        `ses_page_rows_${path}_moved_to`
      );
      const { context, first, fixture, second } = hosts;
      const inbox = `inbox-page-rows-${path}`;
      try {
        const replay = await replayAnswer(first.id, `${inbox}-replay`);
        const before = replay.earlier;
        if (typeof before !== "string") throw new Error("Expected a cursor before the cut");
        if (path === "loading") first.unload();
        hosts.moveAfterNextBranchRead(second);
        hosts
          .control(first.id)
          ?.push(JSON.stringify({ before, type: "history", v: AGENT_STREAM_PROTOCOL }), inbox);
        await until("the host to move during the page", () => hosts.open() === second);
        await settle();
        expect(first.rowsReadAway()).toBe(0);
        expect(natsState.published.find(({ subject }) => subject === inbox)).toBeUndefined();
        expect(first.counts.loads).toBe(path === "loading" ? 2 : 1);
      } finally {
        await fixture.handlers.get("session_shutdown")?.({}, context);
      }
    }
  );
});

async function switchingHosts(
  envoyExtension: EnvoyModule["default"],
  firstSession: string,
  secondSession: string
) {
  const base = sessionContext(firstSession);
  const stamp = (at: number) => new Date(Date.now() - 60_000 + at).toISOString();
  let openID = firstSession;
  const opened = (
    id: string,
    written: (
      turn: (name: string, parentId: string | null, at: number, role?: string) => HostEntry
    ) => HostEntry[],
    cut?: string
  ) => {
    const away = { rows: 0 };
    const entries = written((name, parentId, at, role = "assistant") => ({
      id: name,
      message: {
        content: [{ text: `${name} turn`, type: "text" }],
        get role() {
          if (openID !== id) away.rows += 1;
          return role;
        },
        timestamp: at,
      },
      parentId,
      timestamp: stamp(at),
      type: "message",
    }));
    const leaf = String(entries.at(-1)?.id);
    let loaded = cut === undefined;
    const counts = { entries: 0, loads: 0, reads: 0 };
    const entry = (at: unknown) => entries.find((each) => each.id === at);
    const path = (): HostEntry[] => {
      const found: HostEntry[] = [];
      for (let at = entry(leaf); at !== undefined; at = entry(at.parentId)) found.unshift(at);
      return found;
    };
    const behind = entries.findIndex((each) => each.id === cut);
    const behindCut = <T>(read: () => T): T => {
      if (loaded) return read();
      throw new TestSessionHistoryNotLoadedError("read the entries before the cut");
    };
    return {
      counts,
      id,
      rowsReadAway: () => away.rows,
      unload: () => {
        loaded = false;
      },
      manager: {
        getBranch: () => behindCut(path),
        getEntries: () => {
          counts.entries += 1;
          return behindCut(() => [...entries]);
        },
        getEntry: (at: string) => {
          const index = entries.findIndex((each) => each.id === at);
          return index < behind ? behindCut(() => entries[index]) : entries[index];
        },
        getLeafId: () => leaf,
        isHistoryLoaded: () => loaded,
        loadHistory: async () => {
          counts.loads += 1;
          loaded = true;
        },
        readReducer<State, Answer, Query>(
          reducer: SessionReducer<State, Answer, Query>,
          query: Query
        ): Answer {
          counts.reads += 1;
          return loaded
            ? fullAnswer(reducer, entries, path(), Date.now(), query)
            : resumedAcross(reducer, entries, path(), query, [String(cut)], Date.now());
        },
      },
    };
  };
  const first = opened(
    firstSession,
    (turn) => [
      turn("asked-early", null, 10, "user"),
      turn("earlier", "asked-early", 20),
      turn("asked-later", "earlier", 25, "user"),
      turn("kept", "asked-later", 30),
      {
        firstKeptEntryId: "kept",
        id: "compaction",
        parentId: "kept",
        timestamp: stamp(35),
        type: "compaction",
      },
      turn("tail", "compaction", 40),
    ],
    "kept"
  );
  const second = opened(secondSession, (turn) => [
    turn("second-first", null, 100),
    turn("second-last", "second-first", 110),
  ]);
  type Opened = typeof first;
  let open: Opened = first;
  let earlyOrigins: (() => void) | undefined;
  let afterBranchRead: Opened | undefined;
  const manager = {
    ...base.sessionManager,
    getSessionId: () => open.id,
    getBranch: () => {
      const branch = open.manager.getBranch();
      const to = afterBranchRead;
      if (to !== undefined) {
        afterBranchRead = undefined;
        queueMicrotask(() => {
          open = to;
          openID = to.id;
        });
      }
      return branch;
    },
    getEntries: () => open.manager.getEntries(),
    getEntry: (id: string) => open.manager.getEntry(id),
    getLeafId: () => open.manager.getLeafId(),
    isHistoryLoaded: () => open.manager.isHistoryLoaded(),
    loadHistory: () => open.manager.loadHistory(),
    readReducer: <State, Answer, Query>(
      reducer: SessionReducer<State, Answer, Query>,
      query: Query
    ): Answer => {
      if (Array.isArray(query) && query.includes("asked-early")) {
        const spend = earlyOrigins;
        earlyOrigins = undefined;
        spend?.();
      }
      return open.manager.readReducer(reducer, query);
    },
  };
  const context: SessionContext = { ...base, sessionManager: manager };
  const fixture = createPi();
  await envoyExtension(fixture.pi);
  await fixture.handlers.get("session_start")?.({}, context);
  return {
    context,
    first,
    fixture,
    second,
    control: (id: string) => natsState.controls.get(agentStreamControlSubject(id)),
    open: () => open,
    moveTo: (to: Opened) => {
      open = to;
      openID = to.id;
    },
    moveAfterNextBranchRead: (to: Opened) => {
      afterBranchRead = to;
    },
    onEarlyOrigins: (spend: () => void) => {
      earlyOrigins = spend;
    },
  };
}
