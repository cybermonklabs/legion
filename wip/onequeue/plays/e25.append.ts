
describe("ENTRY25", () => {
  const OPEN = "notifications.team.rows-e25-open";
  const WAITS = "notifications.team.rows-e25-waits";
  test.each([
    ["a subscribe", "stop"],
    ["a subscribe", "kill"],
    ["an unsubscribe", "stop"],
    ["an unsubscribe", "kill"],
  ] as const)("a follow behind %s that is open at a %s", async (what, end) => {
    const sessionID = `ses_rows_e25_${what.length}_${end}`;
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 71 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), { sessionID, entries });
    if (what === "an unsubscribe")
      await acted(scheduler, host, "begin", () => host.tool("envoy_subscribe", { topics: [OPEN] }));
    const held = listener.holdNext(({ op }) => op === (what === "a subscribe" ? "subscribe" : "unsubscribe"), "before-apply");
    const { pending: first } = await act(scheduler, host, "first", () =>
      host.tool(what === "a subscribe" ? "envoy_subscribe" : "envoy_unsubscribe", { topics: [OPEN] })
    );
    await held.reached;
    const { pending: second } = await act(scheduler, host, "second", () =>
      host.tool("envoy_subscribe", { topics: [WAITS] })
    );
    let answer: unknown = "no answer";
    void second.then((result) => (answer = result), (error: unknown) => (answer = `thrown ${String(error)}`));
    await scheduler.settle();
    const beforeTheEnd = answer;
    if (end === "stop") {
      const { pending: stopping } = await act(scheduler, host, "stop", () => host.shutdown());
      held.release();
      await scheduler.settled("the stop", Promise.allSettled([first, second, stopping]));
    } else processes.kill(host.process);
    await scheduler.settle();
    const off = { saved: savedIn(entries).state?.topics, row: listener.row(sessionID)?.topics };
    const next = await opened(processes, processes.start("p2", { offset: 2_000 }), { sessionID, entries });
    const seen = await seenOf(processes, listener, next, entries, [OPEN, WAITS]);
    console.log("PLAY e25", what, end, JSON.stringify({ beforeTheEnd, answer, off, seen }));
    await scheduler.settled("p2's shutdown", next.shutdown());
  });
});
