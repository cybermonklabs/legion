
const heard = (host: Host): readonly string[] =>
  [...new Set([...host.shown("").map(({ content }) => content), ...host.journal().cards("").map((card) => JSON.stringify(card))])];

describe("ENTRYTENT relay", () => {
  test.each(["only in Dispatch's list", "also as a message"] as const)(
    "relay: a request %s",
    async (how) =>
      await inRow(async () => {
        const { dispatch, open, reports } = requestingDispatch();
        const first = await following(`e10t-${how.length}`, { dispatch });
        const kept = await killed(first);
        open.push({ ...requestNow(), requested_at: "0001-01-01T00:00:00Z" });
        const next = await bootRecordedHost(`e10t-${how.length}-next`, kept, {
          dispatch,
          followedAtListener: [RECORDED_AGENT, ...FORMS],
        });
        await until("the report", rowProbe(() => reports.length > 0));
        if (how === "also as a message") next.relay(1, removalNotice());
        await settle();
        await settle();
        console.log("PLAY told relay", how, JSON.stringify({
          followed: FORMS.filter(next.listed),
          saved: followsIn(next.journal().rows)?.topics,
          heard: heard(next).map((text) => text.slice(0, 400)),
        }, undefined, 1));
      })()
  );
});

describe("ENTRYTENT native", () => {
  useNativePath();
  const AT = { logId: "log-a", listSeq: 1n, write: "write-a" };
  const followingOnNative = async (label: string, options: RecordedHostOptions) => {
    const { host, envoy } = await start(label, new StandInEnvoy(), options);
    await host.follow(TOPIC);
    const answered = envoy.library.changes.splice(0).map(({ id }) => id);
    await envoy.library.save({ answered, list: { topics: FORMS, leavesOut: [], at: AT } });
    return { host, envoy };
  };
  test.each(["only in Dispatch's list", "also as a message"] as const)(
    "native: a request %s",
    async (how) =>
      await inRow(async () => {
        const { dispatch, open, reports } = requestingDispatch();
        const { host } = await followingOnNative(`e10tn-${how.length}`, { dispatch });
        const kept = await killed(host);
        open.push({ ...requestNow(), requested_at: "0001-01-01T00:00:00Z" });
        const { envoy, host: next } = await start(`e10tn-${how.length}-next`, new StandInEnvoy(), { dispatch }, kept);
        await until("the unfollow", rowProbe(() => envoy.library.changes.length > 0));
        if (how === "also as a message") await envoy.library.give("m-1", removalNotice());
        await settle();
        const answered = envoy.library.changes.map(({ id }) => id);
        await envoy.library.save({ answered, list: { topics: [], leavesOut: [], at: { ...AT, listSeq: 2n } } });
        await until("the report", rowProbe(() => reports.length > 0));
        await settle();
        console.log("PLAY told native", how, JSON.stringify({
          saved: followsIn(next.journal().rows)?.topics,
          heard: heard(next).map((text) => text.slice(0, 400)),
        }, undefined, 1));
      })()
  );
});
