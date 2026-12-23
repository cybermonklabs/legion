import { describe, expect, test } from "bun:test";
import { OmpLiveRuns } from "./omp-live-runs";

describe("what this Oh My Pi process's events say of a session's subagents", () => {
  test("a subagent's own entry is read off its binding by id, an entry off its branch included, until the binding stops", () => {
    const live = new OmpLiveRuns();
    const main = live.bind(() => undefined, 0);
    main.sessionStarted(undefined, "S", false);
    const sub = live.bind(() => undefined, 0);
    const held = { id: "held", type: "message" };
    sub.sessionStarted(
      { id: "C", kind: "sub", parentId: "Main" },
      "S-C",
      true,
      () => [],
      () => undefined,
      (entryId) => (entryId === "held" ? held : undefined)
    );
    const source = live.source("S");
    const bound = [source.entry("C", "held"), source.entry("C", "other")];
    sub.stop();
    const stopped = source.entry("C", "held");
    main.stop();
    expect([bound, stopped]).toEqual([[held, undefined], undefined]);
  });

  // A run starts only once a switch returned (`session/agent-session.ts:20309-20313`, `:20473`),
  // so a turn that starts while the host's id is still the session the switch left ends a switch
  // another extension cancelled, which sends no event (`:20092-20094`).
  test("a turn after a switch another extension cancelled ends the switch, so a call under the id a heal then gives is that serving's", () => {
    const live = new OmpLiveRuns();
    const main = live.bind(() => undefined, 0);
    const agent = { id: "Main", kind: "main" } as const;
    main.sessionStarted(agent, "S1", false);
    main.beforeSwitch(agent, "S1", false, 10);
    main.agentStarted(agent, "S1");
    main.toolStarted(agent, "S2", { toolCallId: "c1" });
    const owned = live.source("S2").owned([], "c1");
    main.stop();
    expect(owned).toBe(true);
  });

  test("a session the host left while its facts are kept for a view is served by no serving, and its subagent's own records after the move are the process's own while it ran that subagent on", () => {
    const live = new OmpLiveRuns();
    const main = live.bind(() => undefined, 0);
    const agent = { id: "Main", kind: "main" } as const;
    const frame = (status: string, at: number) =>
      main.frame(
        { id: "H", parentToolCallId: "t1", sessionFile: "/s/S1/H.jsonl", status },
        at,
        "/s/S1.jsonl"
      );
    main.sessionStarted(agent, "S1", false);
    main.toolStarted(agent, "S1", { toolCallId: "t1" });
    frame("started", 5);
    main.beforeSwitch(agent, "S1", false, 10);
    main.switched(agent, "S2", "resume");
    const served = () => live.source("S1").served();
    const left = served();
    frame("completed", 20);
    const ran = () => [served().ran?.("H", 10), served().ran?.("H", 25)];
    const kept = ran();
    main.dropped("S1");
    const dropped = ran();
    main.stop();
    expect([left.start, left.earlier, left.ran?.("H", 10), kept, dropped]).toEqual([
      Number.POSITIVE_INFINITY,
      [{ end: 10, start: 0 }],
      true,
      [true, false],
      [true, false],
    ]);
  });

  test("a worker subagent's own record between servings is the process's own only from the run it saw start to that run's end, an end frame that came once the facts went included", () => {
    const live = new OmpLiveRuns();
    const main = live.bind(() => undefined, 0);
    const agent = { id: "Main", kind: "main" } as const;
    const frame = (status: string, at: number, hostFile: string) =>
      main.frame(
        { id: "H", parentToolCallId: "t1", sessionFile: "/s/S1/H.jsonl", status },
        at,
        hostFile
      );
    main.sessionStarted(agent, "S1", false);
    main.toolStarted(agent, "S1", { toolCallId: "t1" });
    frame("started", 5, "/s/S1.jsonl");
    main.beforeSwitch(agent, "S1", false, 10, "/s/S1.jsonl");
    const left = main.switched(agent, "S2", "resume");
    if (left === undefined) throw new Error("the move to S2 cancelled nothing");
    main.cut(left, [{ agentId: "H", id: "H", status: "cancelled" }]);
    const ran = (at: number) => live.source("S1").served().ran?.("H", at);
    const kept = [ran(3), ran(15)];
    main.dropped("S1");
    frame("completed", 20, "/s/S2.jsonl");
    const ended = [ran(15), ran(25)];
    main.stop();
    expect([kept, ended]).toEqual([
      [false, true],
      [true, false],
    ]);
  });

  test("a worker subagent's own record between two of its runs this process saw start is no record of this process's", () => {
    const live = new OmpLiveRuns();
    const main = live.bind(() => undefined, 0);
    const agent = { id: "Main", kind: "main" } as const;
    const frame = (status: string, at: number) =>
      main.frame(
        { id: "H", parentToolCallId: "t1", sessionFile: "/s/S1/H.jsonl", status },
        at,
        "/s/S1.jsonl"
      );
    main.sessionStarted(agent, "S1", false);
    main.toolStarted(agent, "S1", { toolCallId: "t1" });
    frame("started", 5);
    frame("completed", 10);
    frame("started", 30);
    frame("completed", 40);
    const ran = (at: number) => live.source("S1").served().ran?.("H", at);
    const seen = [ran(7), ran(20), ran(35)];
    main.stop();
    expect(seen).toEqual([true, false, true]);
  });

  test("the end frame of a subagent whose job a move cut, of no run this process saw start, makes none of its own records this process's", () => {
    const live = new OmpLiveRuns();
    const main = live.bind(() => undefined, 0);
    const agent = { id: "Main", kind: "main" } as const;
    main.sessionStarted(agent, "S1", false);
    main.beforeSwitch(agent, "S1", false, 10, "/s/S1.jsonl");
    const left = main.switched(agent, "S2", "resume");
    if (left === undefined) throw new Error("the move to S2 cancelled nothing");
    main.cut(left, [{ agentId: "H", id: "H", status: "cancelled" }]);
    main.dropped("S1");
    main.frame(
      { id: "H", parentToolCallId: "t0", sessionFile: "/s/S1/H.jsonl", status: "completed" },
      20,
      "/s/S2.jsonl"
    );
    const source = live.source("S1");
    const seen = [source.served().ran?.("H", 15), source.earlierEnd("H")?.end?.at];
    main.stop();
    expect(seen).toEqual([false, 20]);
  });

  test("a bound subagent's own record is the process's own from the run it saw start until its binding stops, a record after that run's end, as its dispose's exit, included", () => {
    const live = new OmpLiveRuns();
    const main = live.bind(() => undefined, 0);
    const agent = { id: "Main", kind: "main" } as const;
    main.sessionStarted(agent, "S1", false);
    main.toolStarted(agent, "S1", { toolCallId: "t1" });
    main.frame(
      { id: "C", parentToolCallId: "t1", sessionFile: "/s/S1/C.jsonl", status: "started" },
      100,
      "/s/S1.jsonl"
    );
    const sub = live.bind(() => undefined, 0);
    const spawned = { id: "C", kind: "sub", parentId: "Main" } as const;
    sub.sessionStarted(
      spawned,
      "S1-C",
      true,
      () => [],
      () => undefined,
      () => undefined
    );
    sub.agentEnded(spawned, {
      messages: [{ completedAt: 200, content: [], role: "assistant", stopReason: "stop" }],
    });
    const ran = (at: number) => live.source("S1").served().ran?.("C", at);
    const bound = [ran(50), ran(300)];
    sub.stop();
    const after = ran(Date.now() + 1_000);
    main.stop();
    expect([bound, after]).toEqual([[false, true], false]);
  });

  test("a bound subagent's own record after its binding stopped is no record of this process's, though its session's facts went with the view before that stop", () => {
    const live = new OmpLiveRuns();
    const main = live.bind(() => undefined, 0);
    const agent = { id: "Main", kind: "main" } as const;
    main.sessionStarted(agent, "S1", false);
    main.toolStarted(agent, "S1", { toolCallId: "t1" });
    main.frame(
      { id: "C", parentToolCallId: "t1", sessionFile: "/s/S1/C.jsonl", status: "started" },
      100,
      "/s/S1.jsonl"
    );
    const sub = live.bind(() => undefined, 0);
    const spawned = { id: "C", kind: "sub", parentId: "Main" } as const;
    sub.sessionStarted(
      spawned,
      "S1-C",
      true,
      () => [],
      () => undefined,
      () => undefined
    );
    main.beforeSwitch(agent, "S1", false, 150, "/s/S1.jsonl");
    main.switched(agent, "S2", "resume");
    main.dropped("S1");
    sub.agentEnded(spawned, {
      messages: [{ completedAt: 200, content: [], role: "assistant", stopReason: "aborted" }],
    });
    sub.stop();
    const ran = (at: number) => live.source("S1").served().ran?.("C", at);
    const seen = [ran(300), ran(Date.now() + 1_000)];
    main.stop();
    expect(seen).toEqual([true, false]);
  });

  test("a subagent's start frame on the bus of a subagent whose run a move cut reaches the session's next serving where it names a call that subagent started before the move", () => {
    const live = new OmpLiveRuns();
    const main = live.bind(() => undefined, 0);
    const agent = { id: "Main", kind: "main" } as const;
    main.sessionStarted(agent, "S1", false);
    main.toolStarted(agent, "S1", { toolCallId: "t1" });
    main.frame(
      { id: "A", parentToolCallId: "t1", sessionFile: "/s/S1/A.jsonl", status: "started" },
      5,
      "/s/S1.jsonl"
    );
    const sub = live.bind(() => undefined, 0);
    const spawned = { id: "A", kind: "sub", parentId: "Main" } as const;
    sub.sessionStarted(
      spawned,
      "S1-A",
      true,
      () => [],
      () => undefined,
      () => undefined
    );
    sub.toolStarted(spawned, "S1-A", { toolCallId: "a1" });
    main.beforeSwitch(agent, "S1", false, 10);
    main.switched(agent, "S2", "resume");
    main.beforeSwitch(agent, "S2", false, 20);
    main.switched(agent, "S1", "resume");
    sub.frame({ id: "H", parentToolCallId: "a1", status: "started" }, 30);
    const runs = live.source("S1").runs("H");
    sub.stop();
    main.stop();
    expect(runs?.map(({ start }) => start)).toEqual([30]);
  });

  // W's own subagent G, bound in this process, parks a later run at a terminal `yield`, which a
  // `/resume` away and back carries into the session's next serving, where its end frame
  // finalizes it; the host then moves away again with the view kept, and another process's run of
  // G starts G.x.
  test("a later run a move carried into the session's next serving owns no work begun after it ended, read from a view kept while the host is away as after the next move back", () => {
    const live = new OmpLiveRuns();
    const main = live.bind(() => undefined, 0);
    const agent = { id: "Main", kind: "main" } as const;
    const away = (from: string, to: string) => {
      main.beforeSwitch(agent, from, false, Date.now(), `/s/${from}.jsonl`);
      main.switched(agent, to, "resume");
    };
    main.sessionStarted(agent, "S1", false);
    main.toolStarted(agent, "S1", { toolCallId: "t1" });
    main.frame(
      { id: "W", parentToolCallId: "t1", sessionFile: "/s/S1/W.jsonl", status: "started" },
      Date.now(),
      "/s/S1.jsonl"
    );
    const worker = live.bind(() => undefined, 0);
    const spawned = { id: "W", kind: "sub", parentId: "Main" } as const;
    worker.sessionStarted(
      spawned,
      "S1-W",
      true,
      () => [],
      () => undefined,
      () => undefined
    );
    worker.toolStarted(spawned, "S1-W", { toolCallId: "w1" });
    const frame = (status: string) =>
      worker.frame({ id: "G", parentToolCallId: "w1", status }, Date.now());
    frame("started");
    const own = live.bind(() => undefined, 0);
    const child = { id: "G", kind: "sub", parentId: "W" } as const;
    own.sessionStarted(
      child,
      "S1-G",
      true,
      () => [],
      () => undefined,
      () => undefined
    );
    own.agentStarted(child, "S1-G");
    own.agentEnded(child, {
      messages: [{ completedAt: Date.now(), content: [], role: "assistant", stopReason: "stop" }],
    });
    frame("completed");
    frame("started");
    own.agentStarted(child, "S1-G");
    const begun = Date.now();
    const yielded = [
      {
        completedAt: Date.now(),
        content: [{ id: "y1", name: "yield", type: "toolCall" }],
        role: "assistant",
        stopReason: "toolUse",
      },
      {
        isError: false,
        role: "toolResult",
        timestamp: Date.now(),
        toolCallId: "y1",
        toolName: "yield",
      },
    ];
    own.agentEnded(child, { messages: yielded });
    away("S1", "S2");
    away("S2", "S1");
    frame("completed");
    away("S1", "S2");
    const after = Date.now() + 1_000;
    const owned = () =>
      [begun, after].map((at) => live.source("S1").owned(["W", "G", "G.x"], "t1", "G.x", at));
    const kept = owned();
    away("S2", "S1");
    const back = owned();
    own.stop();
    worker.stop();
    main.stop();
    expect([kept, back]).toEqual([
      [true, false],
      [true, false],
    ]);
  });

  // The release ends a run past its last reply's calls, at a terminal `yield` or at the run's
  // deadline (`packages/agent/src/agent-loop.ts:2664-2666`, `:2728-2731`), so their results, and
  // the work those calls began, are dated after the stamp of that reply (`:4637`,
  // `session/agent-session.ts:7301`), the time the run's end keeps.
  test("a run owns the work its last reply's calls began after that reply, until the run settled, also once a later run started", () => {
    const live = new OmpLiveRuns();
    const main = live.bind(() => undefined, 0);
    const agent = { id: "Main", kind: "main" } as const;
    const t0 = Date.now() - 60_000;
    const frame = (status: string, at: number) =>
      main.frame(
        { id: "W", parentToolCallId: "t1", sessionFile: "/s/S1/W.jsonl", status },
        at,
        "/s/S1.jsonl"
      );
    main.sessionStarted(agent, "S1", false);
    main.toolStarted(agent, "S1", { toolCallId: "t1" });
    frame("started", t0);
    const worker = live.bind(() => undefined, 0);
    const spawned = { id: "W", kind: "sub", parentId: "Main" } as const;
    worker.sessionStarted(
      spawned,
      "S1-W",
      true,
      () => [],
      () => undefined,
      () => undefined
    );
    worker.agentStarted(spawned, "S1-W");
    worker.agentEnded(spawned, {
      messages: [{ completedAt: t0 + 10, content: [], role: "assistant", stopReason: "stop" }],
    });
    frame("completed", t0 + 11);
    main.beforeSwitch(agent, "S1", false, t0 + 20, "/s/S1.jsonl");
    main.switched(agent, "S2", "resume");
    main.beforeSwitch(agent, "S2", false, t0 + 30, "/s/S2.jsonl");
    main.switched(agent, "S1", "resume");
    frame("started", t0 + 40);
    worker.agentStarted(spawned, "S1-W");
    const ran = [
      {
        completedAt: t0 + 50,
        content: [{ id: "b1", name: "bash", type: "toolCall" }],
        role: "assistant",
        stopReason: "toolUse",
      },
      {
        isError: false,
        role: "toolResult",
        timestamp: t0 + 60,
        toolCallId: "b1",
        toolName: "bash",
      },
    ];
    worker.agentEnded(spawned, { messages: ran });
    const owned = (at: number) => live.source("S1").owned(["W"], "t1", undefined, at);
    const settled = [owned(t0 + 60), owned(Date.now() + 60_000)];
    frame("started", Date.now());
    const woken = owned(t0 + 60);
    worker.stop();
    main.stop();
    expect([settled, woken]).toEqual([[true, false], true]);
  });
});
