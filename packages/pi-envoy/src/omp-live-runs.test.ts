import { describe, expect, test } from "bun:test";
import { OmpLiveRuns } from "./omp-live-runs";

describe("what this Oh My Pi process's events say of a session's subagents", () => {
  test("a subagent's own entry is read off its binding by id, an entry off its branch included, until the binding stops", () => {
    const live = new OmpLiveRuns();
    const main = live.bind(() => undefined);
    main.sessionStarted(undefined, "S", false);
    const sub = live.bind(() => undefined);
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
});
