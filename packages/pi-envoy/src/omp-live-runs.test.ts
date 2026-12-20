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
});
