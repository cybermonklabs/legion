import { describe, expect, test } from "bun:test";
import { OmpLiveRuns } from "./omp-live-runs";

/** The session S1's own subagent W and W's own subagent G, both bound in this process from `t0`
 *  on, and G's first run, the one W's call `w1` began, ended: the bindings, G's lifecycle frame on
 *  W's bus, a `/resume` of the host's agent from one session to another, and whether a run of G
 *  this process saw start owns G's own work G.x begun at `at`. */
function nested(live: OmpLiveRuns, t0: number) {
  const main = live.bind(() => undefined, 0);
  const agent = { id: "Main", kind: "main" } as const;
  main.sessionStarted(agent, "S1", false);
  main.toolStarted(agent, "S1", { toolCallId: "t1" });
  main.frame(
    { id: "W", parentToolCallId: "t1", sessionFile: "/s/S1/W.jsonl", status: "started" },
    t0,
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
  const frame = (status: string, at: number) =>
    worker.frame({ id: "G", parentToolCallId: "w1", status }, at);
  frame("started", t0 + 10);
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
    messages: [{ completedAt: t0 + 20, content: [], role: "assistant", stopReason: "stop" }],
  });
  frame("completed", t0 + 21);
  const away = (from: string, to: string, at: number) => {
    main.beforeSwitch(agent, from, false, at, `/s/${from}.jsonl`);
    main.switched(agent, to, "resume");
  };
  const owned = (at: number) => live.source("S1").owned(["W", "G", "G.x"], "t1", "G.x", at);
  return { away, child, frame, main, own, owned, worker };
}

/** A run's last reply at `at` calling a terminal `yield`, and that call's result a millisecond
 *  later, the messages of an `agent_end` the release may park the run at. */
function yielded(at: number) {
  return [
    {
      completedAt: at,
      content: [{ id: "y1", name: "yield", type: "toolCall" }],
      role: "assistant",
      stopReason: "toolUse",
    },
    { isError: false, role: "toolResult", timestamp: at + 1, toolCallId: "y1", toolName: "yield" },
  ];
}

/** The session S1's own subagent W from `t0` on, bound in this process unless `bound` says not,
 *  else one a worker thread runs, which reports only through its lifecycle frames; its first run
 *  ended, and after a `/resume` away and back, where `back` runs, a later run of it, a wake's,
 *  started at `t0 + 40`: the bindings, W's lifecycle frame on the session's bus while the host is
 *  on `hostFile`, a move of the host's agent from one session to another, a `/resume` unless
 *  `reason` names another, whether a run of W this process saw start owns W's own work begun at
 *  `at`, and whether a record of W's own file written at `at` is this process's. */
function woken(
  live: OmpLiveRuns,
  t0: number,
  { bound = true, back }: { readonly bound?: boolean; readonly back?: () => void } = {}
) {
  const main = live.bind(() => undefined, 0);
  const agent = { id: "Main", kind: "main" } as const;
  const frame = (status: string, at: number, hostFile = "/s/S1.jsonl") =>
    main.frame(
      { id: "W", parentToolCallId: "t1", sessionFile: "/s/S1/W.jsonl", status },
      at,
      hostFile
    );
  main.sessionStarted(agent, "S1", false);
  main.toolStarted(agent, "S1", { toolCallId: "t1" });
  frame("started", t0);
  const worker = bound ? live.bind(() => undefined, 0) : undefined;
  const spawned = { id: "W", kind: "sub", parentId: "Main" } as const;
  worker?.sessionStarted(
    spawned,
    "S1-W",
    true,
    () => [],
    () => undefined,
    () => undefined
  );
  worker?.agentStarted(spawned, "S1-W");
  worker?.agentEnded(spawned, {
    messages: [{ completedAt: t0 + 10, content: [], role: "assistant", stopReason: "stop" }],
  });
  frame("completed", t0 + 11);
  const away = (from: string, to: string, at: number, reason = "resume") => {
    main.beforeSwitch(agent, from, false, at, `/s/${from}.jsonl`);
    return main.switched(agent, to, reason);
  };
  away("S1", "S2", t0 + 20);
  away("S2", "S1", t0 + 30);
  back?.();
  frame("started", t0 + 40);
  worker?.agentStarted(spawned, "S1-W");
  const owned = (at: number) => live.source("S1").owned(["W"], "t1", undefined, at);
  const ran = (at: number) => live.source("S1").served().ran?.("W", at);
  return { away, frame, main, owned, ran, spawned, worker };
}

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
    const leftRan = left.ran?.("H", 10);
    frame("completed", 20);
    const ran = () => [served().ran?.("H", 10), served().ran?.("H", 25)];
    const kept = ran();
    main.dropped("S1");
    const dropped = ran();
    main.stop();
    expect([left.start, left.earlier, leftRan, kept, dropped]).toEqual([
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

  test("a bound subagent's own record after its binding stopped is no record of this process's, though its session's facts went with the view before that stop, and though the host came back to the session before it", () => {
    const reads = (back: boolean): unknown[] => {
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
      if (back) {
        main.beforeSwitch(agent, "S2", false, 250, "/s/S2.jsonl");
        main.switched(agent, "S1", "resume");
      }
      sub.stop();
      const ran = (at: number) => live.source("S1").served().ran?.("C", at);
      const seen = [ran(220), ran(Date.now() + 1_000)];
      main.stop();
      return seen;
    };
    expect([reads(false), reads(true)]).toEqual([
      [true, false],
      [true, false],
    ]);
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

  // G parks a later run at a terminal `yield`, which a `/resume` away and back carries into the
  // session's next serving, where its end frame finalizes it; the host then moves away again with
  // the view kept, and another process's run of G starts G.x.
  test("a later run a move carried into the session's next serving owns no work begun after it ended, read from a view kept while the host is away as after the next move back", () => {
    const live = new OmpLiveRuns();
    const t0 = Date.now() - 60_000;
    const { away, child, frame, main, own, owned, worker } = nested(live, t0);
    frame("started", t0 + 40);
    own.agentStarted(child, "S1-G");
    own.agentEnded(child, { messages: yielded(t0 + 50) });
    away("S1", "S2", t0 + 60);
    away("S2", "S1", t0 + 65);
    frame("completed", t0 + 70);
    away("S1", "S2", t0 + 80);
    const after = Date.now() + 1_000;
    const kept = [owned(t0 + 45), owned(after)];
    away("S2", "S1", t0 + 90);
    const back = [owned(t0 + 45), owned(after)];
    own.stop();
    worker.stop();
    main.stop();
    expect([kept, back]).toEqual([
      [true, false],
      [true, false],
    ]);
  });

  // The first message of a later run's turn dates its start where the release recorded it, before
  // the start frame arrived, after what was kept of that run as the view went.
  test("a later run whose turn's first message moved its start after its session's view was dropped ran from that start on, owns no work begun after it ended, and runs no record of its own past its binding's stop", () => {
    const live = new OmpLiveRuns();
    const t0 = Date.now() - 60_000;
    const { away, child, frame, main, own, owned, worker } = nested(live, t0);
    frame("started", t0 + 40);
    own.agentStarted(child, "S1-G");
    away("S1", "S2", t0 + 50);
    main.dropped("S1");
    own.messageEnded(child, { content: "Wake", role: "user", timestamp: t0 + 35 });
    const ran = (at: number) => live.source("S1").served().ran?.("G", at);
    const meanwhile = [ran(t0 + 30), ran(t0 + 37)];
    own.agentEnded(child, {
      messages: [{ completedAt: t0 + 60, content: [], role: "assistant", stopReason: "stop" }],
    });
    away("S2", "S1", t0 + 70);
    const after = Date.now() + 1_000;
    const seen = [owned(t0 + 45), owned(after)];
    own.stop();
    const stopped = ran(after);
    worker.stop();
    main.stop();
    expect([meanwhile, seen, stopped]).toEqual([[false, true], [true, false], false]);
  });

  test("a later run a move carried on before its turn's first message moved its start owns no work begun after it ended, read from the view kept while the host is away, after that view was dropped, and after the next move back", () => {
    const reads = (keepView: boolean): unknown[] => {
      const live = new OmpLiveRuns();
      const t0 = Date.now() - 60_000;
      const { away, child, frame, main, own, owned, worker } = nested(live, t0);
      frame("started", t0 + 40);
      own.agentStarted(child, "S1-G");
      away("S1", "S2", t0 + 50);
      away("S2", "S1", t0 + 55);
      own.messageEnded(child, { content: "Wake", role: "user", timestamp: t0 + 35 });
      own.agentEnded(child, {
        messages: [{ completedAt: t0 + 60, content: [], role: "assistant", stopReason: "stop" }],
      });
      away("S1", "S2", t0 + 70);
      if (!keepView) main.dropped("S1");
      const after = Date.now() + 1_000;
      const meanwhile = owned(after);
      away("S2", "S1", t0 + 80);
      const back = [owned(t0 + 45), owned(after)];
      own.stop();
      worker.stop();
      main.stop();
      return [meanwhile, back];
    };
    expect([reads(true), reads(false)]).toEqual([
      [false, [true, false]],
      [false, [true, false]],
    ]);
  });

  // The release ends a run past its last reply's calls, at a terminal `yield` or at the run's
  // deadline (`packages/agent/src/agent-loop.ts:2664-2666`, `:2728-2731`), so their results, and
  // the work those calls began, are dated after the stamp of that reply (`:4637`,
  // `session/agent-session.ts:7301`), the time the run's end keeps.
  test("a run owns the work its last reply's calls began after that reply, until the run settled, also once a later run started", () => {
    const live = new OmpLiveRuns();
    const t0 = Date.now() - 60_000;
    const { frame, main, owned, spawned, worker } = woken(live, t0);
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
    worker?.agentEnded(spawned, { messages: ran });
    const settled = [owned(t0 + 60), owned(Date.now() + 60_000)];
    frame("started", Date.now());
    const later = owned(t0 + 60);
    worker?.stop();
    main.stop();
    expect([settled, later]).toEqual([[true, false], true]);
  });

  test("a run parked at a terminal yield owns the work its last reply's calls began until it settled, also once the process let go of it past the runs it keeps whole", () => {
    const live = new OmpLiveRuns();
    const t0 = Date.now() - 60_000;
    const { frame, main, owned, spawned, worker } = woken(live, t0);
    worker?.agentEnded(spawned, { messages: yielded(t0 + 50) });
    const first = () => live.source("S1").runs("W")?.[0]?.index ?? Number.POSITIVE_INFINITY;
    const parked = live.source("S1").runs("W")?.at(-1)?.index ?? Number.NEGATIVE_INFINITY;
    const held = owned(t0 + 55);
    for (let woke = 0; woke < 100 && first() <= parked; woke += 1) {
      const at = Date.now();
      frame("started", at);
      frame("completed", at);
    }
    const letGo = [first() > parked, owned(t0 + 55)];
    worker?.stop();
    main.stop();
    expect([held, letGo]).toEqual([true, [true, true]]);
  });

  // The move away cancels the job of W's wake, which ends that run alone; its `agent_end` comes
  // once the host is back, in a serving that carried no run of W.
  test("a later run whose end came only in a later serving owns no work begun after that end, its session's view dropped meanwhile", () => {
    const live = new OmpLiveRuns();
    const t0 = Date.now() - 60_000;
    const { away, main, owned, ran, spawned, worker } = woken(live, t0);
    away("S1", "S2", t0 + 50);
    main.dropped("S1");
    away("S2", "S1", t0 + 55);
    worker?.agentEnded(spawned, {
      messages: [{ completedAt: t0 + 52, content: [], role: "assistant", stopReason: "aborted" }],
    });
    const after = Date.now() + 1_000;
    const seen = [owned(t0 + 45), owned(after), ran(after)];
    worker?.stop();
    main.stop();
    expect(seen).toEqual([true, false, true]);
  });

  // W's binding hears no end of its wake's run, which the move's cancel ended, before its next
  // wake starts once the host is back.
  test("a bound subagent's later run whose end this process never heard owns no work begun after its next run started, while its binding runs on", () => {
    const live = new OmpLiveRuns();
    const t0 = Date.now() - 60_000;
    const { away, frame, main, owned, worker } = woken(live, t0);
    away("S1", "S2", t0 + 50);
    away("S2", "S1", t0 + 55);
    frame("started", t0 + 60);
    frame("completed", t0 + 70);
    const seen = [owned(t0 + 45), owned(t0 + 65), owned(t0 + 80)];
    worker?.stop();
    main.stop();
    expect(seen).toEqual([true, true, false]);
  });

  test("a worker subagent's later run whose end frame came only in a later serving owns no work begun after that end and runs no record of its own past it, its session's view dropped meanwhile", () => {
    const live = new OmpLiveRuns();
    const t0 = Date.now() - 60_000;
    const { away, frame, main, owned, ran } = woken(live, t0, { bound: false });
    away("S1", "S2", t0 + 50);
    main.dropped("S1");
    away("S2", "S1", t0 + 55);
    frame("aborted", t0 + 60);
    const after = Date.now() + 1_000;
    const seen = [owned(t0 + 45), owned(after), ran(after)];
    main.stop();
    expect(seen).toEqual([true, false, false]);
  });

  // A kept-alive subagent's later run sends its end frame before its binding goes
  // (`task/executor.ts:3232-3243`, `:3949-3953`), which writes its records, its dispose's exit
  // among them, until then.
  test("a bound subagent's later run whose end frame came only in a later serving owns no work begun after it, while its records are this process's own until its binding stops, with the session's view kept or dropped meanwhile", () => {
    const reads = (keepView: boolean): unknown[] => {
      const live = new OmpLiveRuns();
      const t0 = Date.now() - 60_000;
      const { away, frame, main, owned, ran, worker } = woken(live, t0);
      away("S1", "S2", t0 + 50);
      if (!keepView) main.dropped("S1");
      away("S2", "S1", t0 + 55);
      frame("aborted", t0 + 60);
      const after = Date.now() + 1_000;
      const bound = [owned(after), ran(after)];
      worker?.stop();
      const stopped = ran(after);
      main.stop();
      return [bound, stopped];
    };
    expect([reads(true), reads(false)]).toEqual([
      [[false, true], false],
      [[false, true], false],
    ]);
  });

  test("a bound subagent's end frame that came while the host was away, the move away having cut its job, ends the run that job ran, held by the serving the host left or by the one its binding reports to, and leaves its records this process's own until its binding stops, with the session's view kept, dropped, or dropped and the binding stopped before the host came back", () => {
    const reads = (view: "kept" | "dropped" | "stopped"): unknown[] => {
      const live = new OmpLiveRuns();
      const t0 = Date.now() - 60_000;
      const { away, frame, main, owned, ran, worker } = woken(live, t0);
      const left = away("S1", "S2", t0 + 50);
      if (left === undefined) throw new Error("the move to S2 cancelled nothing");
      main.cut(left, [{ agentId: "W", id: "W", status: "cancelled" }]);
      if (view !== "kept") main.dropped("S1");
      frame("aborted", t0 + 60, "/s/S2.jsonl");
      const after = Date.now() + 1_000;
      const bound = ran(after);
      if (view === "stopped") worker?.stop();
      away("S2", "S1", t0 + 70);
      const back = [owned(t0 + 45), owned(t0 + 65)];
      if (view !== "stopped") worker?.stop();
      const stopped = ran(after);
      main.stop();
      return [bound, back, stopped];
    };
    expect([reads("kept"), reads("dropped"), reads("stopped")]).toEqual([
      [true, [true, false], false],
      [true, [true, false], false],
      [true, [true, false], false],
    ]);
  });

  test("a subagent the session's work forgot owns the work its later run began, as what was kept of its runs gives", () => {
    const live = new OmpLiveRuns();
    const t0 = Date.now() - 60_000;
    const { main, owned, worker } = woken(live, t0);
    live.source("S1").forgotten("W");
    const seen = owned(t0 + 45);
    worker?.stop();
    main.stop();
    expect(seen).toBe(true);
  });

  test("a subagent the session's work forgot while its last run went on owns no work begun after that run's end: after it settled, where its agent_end came with the session's view kept or dropped, else after its end frame", () => {
    const reads = (end: "kept" | "dropped" | "frame"): unknown[] => {
      const live = new OmpLiveRuns();
      const t0 = Date.now() - 60_000;
      const { away, frame, main, owned, spawned, worker } = woken(live, t0);
      live.source("S1").forgotten("W");
      if (end === "frame") {
        frame("completed", t0 + 60);
      } else {
        away("S1", "S2", t0 + 50);
        if (end === "dropped") main.dropped("S1");
        worker?.agentEnded(spawned, {
          messages: [{ completedAt: t0 + 60, content: [], role: "assistant", stopReason: "stop" }],
        });
        away("S2", "S1", t0 + 70);
      }
      const seen = [owned(t0 + 55), owned(t0 + 65), owned(Date.now() + 1_000)];
      worker?.stop();
      main.stop();
      return seen;
    };
    expect([reads("kept"), reads("dropped"), reads("frame")]).toEqual([
      [true, true, false],
      [true, true, false],
      [true, false, false],
    ]);
  });

  test("a subagent the session's work forgot while the release parked its last run at a terminal yield owns the work begun until that run settled, and none after, once its end frame finalized it", () => {
    const live = new OmpLiveRuns();
    const t0 = Date.now() - 60_000;
    const { frame, main, owned, spawned, worker } = woken(live, t0);
    worker?.agentEnded(spawned, { messages: yielded(t0 + 50) });
    live.source("S1").forgotten("W");
    frame("completed", t0 + 60);
    const seen = [owned(t0 + 65), owned(Date.now() + 1_000)];
    worker?.stop();
    main.stop();
    expect(seen).toEqual([true, false]);
  });

  test("a subagent the session's work forgot while its last run went on runs no record of its own past its binding's stop, with the session's view kept or dropped", () => {
    const reads = (keepView: boolean): unknown => {
      const live = new OmpLiveRuns();
      const t0 = Date.now() - 60_000;
      const { away, main, ran, worker } = woken(live, t0);
      live.source("S1").forgotten("W");
      away("S1", "S2", t0 + 50);
      if (!keepView) main.dropped("S1");
      worker?.stop();
      const seen = ran(Date.now() + 1_000);
      main.stop();
      return seen;
    };
    expect([reads(true), reads(false)]).toEqual([false, false]);
  });

  // A view built after the move back forgets W past its limit, while W's binding still reports to
  // the serving before that move, so the wake that comes next lands in no facts.
  test("a bound subagent the session's work forgot in a later serving than the one its binding reports to runs no record of its own past that binding's stop, with the host on the session, or away with its view dropped", () => {
    const reads = (keepView: boolean): unknown[] => {
      const live = new OmpLiveRuns();
      const t0 = Date.now() - 60_000;
      const { away, main, ran, worker } = woken(live, t0, {
        back: () => live.source("S1").forgotten("W"),
      });
      if (!keepView) {
        away("S1", "S2", t0 + 50);
        main.dropped("S1");
      }
      const bound = ran(t0 + 45);
      worker?.stop();
      const seen = [bound, ran(Date.now() + 1_000)];
      main.stop();
      return seen;
    };
    expect([reads(true), reads(false)]).toEqual([
      [true, false],
      [true, false],
    ]);
  });

  // The move away cancels the job of W's wake; the `agent_end` that parks that run comes once the
  // host is back, in a serving that carried no run of W.
  test("a later run parked only in a later serving owns the work begun until it settled, and none after, once its end frame finalized it or a notice turn ended it, with the session's view kept or dropped meanwhile", () => {
    const reads = (keepView: boolean, ended: "frame" | "notice"): unknown[] => {
      const live = new OmpLiveRuns();
      const t0 = Date.now() - 60_000;
      const { away, frame, main, owned, spawned, worker } = woken(live, t0);
      away("S1", "S2", t0 + 50);
      if (!keepView) main.dropped("S1");
      away("S2", "S1", t0 + 55);
      worker?.agentEnded(spawned, { messages: yielded(t0 + 60) });
      if (ended === "frame") {
        frame("completed", t0 + 70);
      } else {
        worker?.beforeAgentStart(spawned, { reason: "prompt" });
        worker?.agentStarted(spawned, "S1-W");
        worker?.agentEnded(spawned, {
          messages: [{ completedAt: t0 + 70, content: [], role: "assistant", stopReason: "stop" }],
        });
      }
      const seen = [owned(t0 + 75), owned(Date.now() + 1_000)];
      worker?.stop();
      main.stop();
      return seen;
    };
    expect([
      reads(true, "frame"),
      reads(false, "frame"),
      reads(true, "notice"),
      reads(false, "notice"),
    ]).toEqual([
      [true, false],
      [true, false],
      [true, false],
      [true, false],
    ]);
  });

  // W's wake parks at a terminal yield; the end frame that finalizes it comes while the host is on
  // S2, where no serving places it by its call. A fork's copy holds every record of S1 and the
  // conversation goes on there (`session/agent-session.ts:18464`, `session/session-tools.ts:
  // 5282-5294`), W with it, so the run is read on S2 while the host is there, and S1, which the
  // /resume back reaches as the file the fork left, holds no run of W.
  test("a later run the release parked at a terminal yield and finalized while the host was away owns no work begun after it settled, read before the host comes back, on the fork where the conversation went, and after, after a fork or a /resume, with the session's view kept or dropped", () => {
    const reads = (reason: "fork" | "resume", keepView: boolean): unknown[] => {
      const live = new OmpLiveRuns();
      const t0 = Date.now() - 60_000;
      const { away, frame, main, spawned, worker } = woken(live, t0);
      const owned = (session: string, at: number) =>
        live.source(session).owned(["W"], "t1", undefined, at);
      worker?.agentEnded(spawned, { messages: yielded(t0 + 50) });
      away("S1", "S2", t0 + 55, reason);
      if (!keepView) main.dropped("S1");
      frame("completed", t0 + 60, "/s/S2.jsonl");
      const after = Date.now() + 1_000;
      const away1 = reason === "fork" ? "S2" : "S1";
      const before = [owned(away1, t0 + 52), owned(away1, after)];
      away("S2", "S1", t0 + 70);
      const back = [owned("S1", t0 + 52), owned("S1", after)];
      const end = live.source("S1").earlierEnd("W")?.end;
      worker?.stop();
      main.stop();
      return [before, back, end && [end.at - t0, end.state]];
    };
    // With the view dropped and the host away, the session has no serving that owns work; back on
    // it, a take-up reads the run's own end, the parked reply's, with the frame's judgment.
    expect([
      reads("fork", true),
      reads("fork", false),
      reads("resume", true),
      reads("resume", false),
    ]).toEqual([
      [[true, false], [false, false], undefined],
      [[true, false], [false, false], undefined],
      [
        [true, false],
        [true, false],
        [50, "completed"],
      ],
      [
        [false, false],
        [true, false],
        [50, "completed"],
      ],
    ]);
  });

  // W's wake parks at a terminal yield, and the release goes on from it with its notice turn, a
  // prompt inside the run (`task/executor.ts:2845-2868`); no reply of that turn comes before the
  // end frame finalizes the run, so its last reply is the yield's. A /resume away cuts the wake's
  // job, and the frame comes while the host is on S2.
  test("a later run the release went on from with a notice turn after parking it at a terminal yield ends at that yield's agent_end once its end frame finalizes it, read in the serving, and by a take-up after a /resume away, with the session's view kept or dropped", () => {
    const reads = (host: "stays" | "kept" | "dropped"): unknown => {
      const live = new OmpLiveRuns();
      const t0 = Date.now() - 60_000;
      const { away, frame, main, spawned, worker } = woken(live, t0);
      worker?.agentEnded(spawned, { messages: yielded(t0 + 50) });
      worker?.beforeAgentStart(spawned, { reason: "prompt" });
      worker?.agentStarted(spawned, "S1-W");
      if (host !== "stays") away("S1", "S2", t0 + 60);
      if (host === "dropped") main.dropped("S1");
      frame("aborted", t0 + 70, host === "stays" ? "/s/S1.jsonl" : "/s/S2.jsonl");
      const run = live.source("S1").runs("W")?.at(-1);
      if (host !== "stays") away("S2", "S1", t0 + 80);
      const end =
        host === "stays"
          ? { at: run?.end, state: run?.state }
          : live.source("S1").earlierEnd("W")?.end;
      worker?.stop();
      main.stop();
      return end && [(end.at ?? t0) - t0, end.state];
    };
    expect([reads("stays"), reads("kept"), reads("dropped")]).toEqual([
      [50, "incomplete"],
      [50, "incomplete"],
      [50, "incomplete"],
    ]);
  });

  // W's wake starts the worker C and ends while C runs on. A move away and back carries C's run into
  // the session's next serving, but not W's, so W's binding goes on reporting to the serving before,
  // whose facts of C the next serving shares; then the host leaves again.
  test("a worker child of a bound subagent whose binding reports to an earlier serving runs no record of its own past its end frame, with the session's view kept or dropped as the host leaves again, and with that subagent forgotten in the session's next serving", () => {
    const reads = (end: "kept" | "dropped" | "forgotten"): unknown[] => {
      const live = new OmpLiveRuns();
      const t0 = Date.now() - 60_000;
      const { away, main, spawned, worker } = woken(live, t0);
      worker?.toolStarted(spawned, "S1-W", { toolCallId: "w2" });
      const child = (status: string, at: number) =>
        worker?.frame({ id: "C", parentToolCallId: "w2", status }, at);
      child("started", t0 + 42);
      worker?.agentEnded(spawned, {
        messages: [{ completedAt: t0 + 45, content: [], role: "assistant", stopReason: "stop" }],
      });
      away("S1", "S2", t0 + 50);
      away("S2", "S1", t0 + 55);
      if (end === "forgotten") live.source("S1").forgotten("W");
      away("S1", "S2", t0 + 60);
      if (end === "dropped") main.dropped("S1");
      child("completed", t0 + 70);
      const ran = (at: number) => live.source("S1").served().ran?.("C", at);
      const seen = [ran(t0 + 65), ran(t0 + 75)];
      worker?.stop();
      main.stop();
      return seen;
    };
    expect([reads("kept"), reads("dropped"), reads("forgotten")]).toEqual([
      [true, false],
      [true, false],
      [true, false],
    ]);
  });

  // The host's list at the move away gives no job of W's wake as cut, so only the file W's own file
  // lies beside places its end frame, sent while the host is on S2; W wakes again once the host is
  // back. A /resume to another session cancels the wake's job, a fork none; after a fork, W's run
  // is the fork's (`session/agent-session.ts:18464`), read on S2.
  test("a worker subagent's later run whose end frame came while the host was away runs records until that frame, and owns work until it, or until the move where that move cut its job, and none past the start of its next run, after a fork, read on the fork, or a /resume, with the session's view kept or dropped meanwhile", () => {
    const reads = (reason: "fork" | "resume", keepView: boolean): unknown[] => {
      const live = new OmpLiveRuns();
      const t0 = Date.now() - 60_000;
      const { away, frame, main, owned, ran } = woken(live, t0, { bound: false });
      const held = live.source(reason === "fork" ? "S2" : "S1");
      away("S1", "S2", t0 + 50, reason);
      if (!keepView) main.dropped("S1");
      frame("completed", t0 + 60, "/s/S2.jsonl");
      away("S2", "S1", t0 + 65);
      const ended = [
        held.owned(["W"], "t1", undefined, t0 + 55),
        held.served().ran?.("W", t0 + 55),
        held.owned(["W"], "t1", undefined, t0 + 62),
        held.served().ran?.("W", t0 + 62),
      ];
      frame("started", t0 + 70);
      frame("completed", t0 + 80);
      const after = Date.now() + 1_000;
      const next = [owned(t0 + 75), owned(after), ran(after)];
      main.stop();
      return [ended, next];
    };
    expect([
      reads("fork", true),
      reads("fork", false),
      reads("resume", true),
      reads("resume", false),
    ]).toEqual([
      [
        [true, true, false, false],
        [true, false, false],
      ],
      [
        [true, true, false, false],
        [true, false, false],
      ],
      [
        [false, true, false, false],
        [true, false, false],
      ],
      [
        [false, true, false, false],
        [true, false, false],
      ],
    ]);
  });

  // A fork cancels no job of the session it leaves, and the conversation goes on in its copy, W's
  // wake with it (`session/agent-session.ts:18464`, `session/session-tools.ts:5282-5294`), so the
  // run is read on S2; the /resume from S2 back to S1 then cancels every job the agent owns, W's
  // wake among them (`#cancelOwnAsyncJobs`, `session/agent-session.ts:5343-5356`, `:20584`), as a
  // /resume away from S1 does, which ends the work it owns for good, while the release writes its
  // records until it sends its end frame, after the take-up or never.
  test("a worker subagent's later run a fork carried runs on until the next move cuts its job, while one a /resume cut owns no work past that move, its records running to its end frame, read back on the session that holds the run before that frame and after it or with no frame at all, with the view of the session it left kept or dropped meanwhile", () => {
    const reads = (reason: "fork" | "resume", keepView: boolean, late: boolean): unknown[] => {
      const live = new OmpLiveRuns();
      const t0 = Date.now() - 60_000;
      const { away, frame, main } = woken(live, t0, { bound: false });
      const held = live.source(reason === "fork" ? "S2" : "S1");
      const owned = (at: number) => held.owned(["W"], "t1", undefined, at);
      const ran = (at: number) => held.served().ran?.("W", at);
      away("S1", "S2", t0 + 50, reason);
      if (!keepView) main.dropped("S1");
      away("S2", "S1", t0 + 70);
      const back = [owned(t0 + 65), ran(t0 + 65)];
      if (late) frame("completed", t0 + 80);
      const ended = [owned(t0 + 65), ran(t0 + 65), owned(t0 + 85), ran(t0 + 85)];
      main.stop();
      return [back, ended];
    };
    const cases = (late: boolean) => [
      reads("fork", true, late),
      reads("fork", false, late),
      reads("resume", true, late),
      reads("resume", false, late),
    ];
    const fork = (late: boolean) => [
      [true, true],
      [true, true, false, !late],
    ];
    const resume = (late: boolean) => [
      [false, true],
      [false, true, false, !late],
    ];
    expect([cases(true), cases(false)]).toEqual([
      [fork(true), fork(true), resume(true), resume(true)],
      [fork(false), fork(false), resume(false), resume(false)],
    ]);
  });

  // W's own child G ends its first run with no end frame yet; the host leaves with a /resume, which
  // cancels only the jobs of the session's own agent, so G's run goes on, and the session's view
  // goes; then the release's reminder to answer through `yield` goes on with that run
  // (`task/executor.ts:2736-2790`).
  test("a subagent's own child's run the release went on with after its end, once its session's facts went, gives a take-up no end", () => {
    const live = new OmpLiveRuns();
    const t0 = Date.now() - 60_000;
    const main = live.bind(() => undefined, 0);
    const agent = { id: "Main", kind: "main" } as const;
    main.sessionStarted(agent, "S1", false);
    main.toolStarted(agent, "S1", { toolCallId: "t1" });
    main.frame(
      { id: "W", parentToolCallId: "t1", sessionFile: "/s/S1/W.jsonl", status: "started" },
      t0,
      "/s/S1.jsonl"
    );
    const worker = live.bind(() => undefined, 0);
    const spawned = { id: "W", kind: "sub", parentId: "Main" } as const;
    const none = () => undefined;
    worker.sessionStarted(spawned, "S1-W", true, () => [], none, none);
    worker.toolStarted(spawned, "S1-W", { toolCallId: "w1" });
    worker.frame({ id: "G", parentToolCallId: "w1", status: "started" }, t0 + 10);
    const own = live.bind(() => undefined, 0);
    const child = { id: "G", kind: "sub", parentId: "W" } as const;
    own.sessionStarted(child, "S1-G", true, () => [], none, none);
    own.agentStarted(child, "S1-G");
    own.agentEnded(child, {
      messages: [{ completedAt: t0 + 20, content: [], role: "assistant", stopReason: "stop" }],
    });
    main.beforeSwitch(agent, "S1", false, t0 + 30, "/s/S1.jsonl");
    main.switched(agent, "S2", "resume");
    main.dropped("S1");
    const ended = live.source("S1").earlierEnd("G")?.end?.at;
    own.beforeAgentStart(child, { reason: "prompt" });
    own.agentStarted(child, "S1-G");
    const earlier = live.source("S1").earlierEnd("G");
    own.stop();
    worker.stop();
    main.stop();
    expect([ended === undefined ? undefined : ended - t0, earlier]).toEqual([20, undefined]);
  });

  // After the move back, the release moves the session to a new id, as it does when another process
  // takes its file, with no event (`session/session-manager.ts:3879-3925`).
  test("a worker subagent's later run a /resume cut owns no work past that move under the id a later heal gives the session, its records running on, with the session's view kept or dropped meanwhile", () => {
    const reads = (keepView: boolean): unknown[] => {
      const live = new OmpLiveRuns();
      const t0 = Date.now() - 60_000;
      const { away, main } = woken(live, t0, { bound: false });
      away("S1", "S2", t0 + 50);
      if (!keepView) main.dropped("S1");
      away("S2", "S1", t0 + 70);
      main.served({ id: "Main", kind: "main" }, "S1x");
      const healed = live.source("S1x");
      const seen = [
        healed.owned(["W"], "t1", undefined, t0 + 65),
        healed.served().ran?.("W", t0 + 65, []),
      ];
      main.stop();
      return seen;
    };
    expect([reads(true), reads(false)]).toEqual([
      [false, true],
      [false, true],
    ]);
  });

  // The host's list at the /resume gives W's job as cancelled; back on S1, the release moves the
  // session to a new id, with no event, or a fork copies the whole session to one, where the
  // conversation goes on with its jobs (`session/agent-session.ts:18464`).
  test("a job a move away cut is the cut of the session under the id a later heal or whole-session fork gives it", () => {
    const reads = (move: "heal" | "fork"): unknown => {
      const live = new OmpLiveRuns();
      const t0 = Date.now() - 60_000;
      const { away, main } = woken(live, t0);
      const left = away("S1", "S2", t0 + 50);
      if (left === undefined) throw new Error("the move to S2 cancelled nothing");
      main.cut(left, [{ agentId: "W", id: "W", startTime: t0 + 40, status: "cancelled" }]);
      away("S2", "S1", t0 + 70);
      if (move === "heal") main.served({ id: "Main", kind: "main" }, "S1x");
      else away("S1", "S1x", t0 + 80, "fork");
      const cut = live.source("S1x").cutOf("W", t0 + 40);
      main.stop();
      return cut && { ...cut, at: cut.at - t0 };
    };
    expect([reads("heal"), reads("fork")]).toEqual([
      { at: 50, here: true, later: true },
      { at: 50, here: true, later: true },
    ]);
  });

  // A's job is cut by the /new before A launched, so the release sends A's aborted end frame with
  // no run of A begun (`task/executor.ts:3231-3245`); it comes once the host is back on S1, where
  // only the file A's own lies beside places it. A fork of the whole session then copies S1.
  test("an end frame placed only by the file it lies beside, of a subagent no run of which this process saw, lists no run of it, before or after a whole-session fork, whose list gives its job's cut", () => {
    const live = new OmpLiveRuns();
    const t0 = Date.now() - 60_000;
    const main = live.bind(() => undefined, 0);
    const agent = { id: "Main", kind: "main" } as const;
    const away = (from: string, to: string, at: number, reason: string) => {
      main.beforeSwitch(agent, from, false, at, `/s/${from}.jsonl`);
      return main.switched(agent, to, reason);
    };
    main.sessionStarted(agent, "S1", false);
    main.toolStarted(agent, "S1", { toolCallId: "t1" });
    const left = away("S1", "S2", t0 + 10, "new");
    if (left === undefined) throw new Error("the move to S2 cancelled nothing");
    main.cut(left, [{ agentId: "A", id: "A", startTime: t0, status: "cancelled" }]);
    away("S2", "S1", t0 + 20, "resume");
    main.frame(
      { id: "A", parentToolCallId: "t1", sessionFile: "/s/S1/A.jsonl", status: "aborted" },
      t0 + 30,
      "/s/S1.jsonl"
    );
    const before = live.source("S1").runs("A");
    away("S1", "S3", t0 + 40, "fork");
    const forked = live.source("S3");
    const cut = forked.cutOf("A", t0);
    const seen = [before, forked.runs("A"), cut && { ...cut, at: cut.at - t0 }];
    main.stop();
    expect(seen).toEqual([undefined, undefined, { at: 10, here: true, later: false }]);
  });

  // W's wake ends before a /resume away and back, which carries no run of W into S1's next
  // serving; then the release parks W, whose binding stops reporting to that serving.
  test("a bound subagent whose binding stops in a serving that holds no run of it gives a take-up there the end its last run had", () => {
    const live = new OmpLiveRuns();
    const t0 = Date.now() - 60_000;
    const { away, frame, main, spawned, worker } = woken(live, t0);
    worker?.agentEnded(spawned, {
      messages: [{ completedAt: t0 + 50, content: [], role: "assistant", stopReason: "stop" }],
    });
    frame("completed", t0 + 51);
    away("S1", "S2", t0 + 60);
    away("S2", "S1", t0 + 70);
    worker?.stop();
    const source = live.source("S1");
    const end = source.earlierEnd("W")?.end;
    const seen = [source.runs("W"), end && [end.at - t0, end.state]];
    main.stop();
    expect(seen).toEqual([[], [50, "completed"]]);
  });

  // The fork's copy holds every record of S1 and the conversation goes on there with its jobs
  // (`session/agent-session.ts:18464`), so the serving of S1 goes on under the fork's id.
  test("a whole-session fork ends no serving: the serving goes on under the fork's id from the start it had", () => {
    const live = new OmpLiveRuns();
    const t0 = Date.now() - 60_000;
    const main = live.bind(() => undefined, t0);
    const agent = { id: "Main", kind: "main" } as const;
    main.sessionStarted(agent, "S1", false);
    main.beforeSwitch(agent, "S1", false, t0 + 10, "/s/S1.jsonl");
    main.switched(agent, "S2", "fork");
    const { earlier, start } = live.source("S2").served();
    main.stop();
    expect([earlier, start - t0]).toEqual([[], 0]);
  });

  // The move's cut ends W's wake, the release drops its end frame, and W's own file records its end
  // at t0 + 51; another process may wake W after that.
  test("a worker subagent's later run whose end frame never came runs records only until the first end its own file records after its start, with the session's view kept or dropped meanwhile", () => {
    const reads = (keepView: boolean): unknown[] => {
      const live = new OmpLiveRuns();
      const t0 = Date.now() - 60_000;
      const { away, main } = woken(live, t0, { bound: false });
      away("S1", "S2", t0 + 50);
      if (!keepView) main.dropped("S1");
      away("S2", "S1", t0 + 120);
      const own = [t0 + 12, t0 + 51, t0 + 110];
      const ran = (at: number) => live.source("S1").served().ran?.("W", at, own);
      const seen = [ran(t0 + 45), ran(t0 + 51), ran(t0 + 105)];
      main.stop();
      return seen;
    };
    expect([reads(true), reads(false)]).toEqual([
      [true, true, false],
      [true, true, false],
    ]);
  });
});
