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
});
