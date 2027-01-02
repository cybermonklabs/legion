for tree in ('n4/head','n3/head'):
    p=f'/legion/scratch/tmp/reviewer/{tree}/packages/envoy-client/src/host/'
    s=open(p+'session-mail-host.test.ts').read()
    if 'import { notAtEnvoy }' not in s:
        s=s.replace('import {\n  COMMAND_NOT_RUN,','import { notAtEnvoy } from "./session-mail-news";\nimport {\n  COMMAND_NOT_RUN,',1)
    a='''  test.each([
    ["older", "newer", "CORE-1", "CORE.CORE-1"],
    ["newer", "older", "CORE.CORE-1", "CORE-1"],
  ])(
    "a topic stays saved where another process leaves its %s spelling and follows its %s one",'''
    assert s.count(a)==1
    play='''  test.each(["person", "changed_elsewhere", "no end"] as const)("ZZDEEP2 %s", async (reason) => {
    for (const withList of [true, false]) {
      const T = "builds";
      const world = new World(follows("alerts", T), native({ list: { topics: ["alerts", T], leavesOut: [], at: SAVED_AT } }));
      const { mail } = await world.start();
      const ids: string[] = [];
      for (const kind of ["unfollow", "follow", "unfollow"] as const)
        for (const { id } of await handedOn(mail, [{ topic: T, kind }])) ids.push(id);
      await world.relayRecords().saveFollows({ topics: ["alerts", T] });
      const takenOff = reason === "no end" ? [] : [{ topic: T, reason }];
      await mail.host.save(news({ ...(withList ? { list: newer("alerts") } : {}), takenOff }));
      const first = `${(await topicsOf(world))?.join(" ")} ask ${notAtEnvoy(await world.view()).length} open ${(await world.view()).native.changes.size}`;
      await mail.host.save(news({ list: { ...newer("alerts"), at: { ...NEWER, listSeq: NEWER.listSeq + 1n } }, answered: ids }));
      const view = await world.view();
      console.log("ZZ", process.env["ZZ"], "| 2 |", reason, withList ? "with list" : "no list", "| then:", first, "| all answered:", (await topicsOf(world))?.join(" "), "ask", notAtEnvoy(view).length, "told", JSON.stringify([...view.native.notices.values()].map(({ text }) => text.slice(0, 60))));
    }
  });
  test("ZZDEEP3", async () => {
    for (const withList of [true, false]) {
      const T = "builds";
      const world = new World(follows("alerts", T), native({ list: { topics: ["alerts", T], leavesOut: [], at: SAVED_AT } }));
      const { mail } = await world.start();
      await world.relayRecords().saveFollows({ topics: ["alerts"] });
      await world.relayRecords().saveFollows({ topics: ["alerts", T] });
      const toAsk = notAtEnvoy(await world.view());
      if (toAsk.length > 0) await handedOn(mail, toAsk.map((topic) => ({ topic, kind: "follow" as const })));
      await mail.host.save(news({ ...(withList ? { list: newer("alerts") } : {}), takenOff: [{ topic: T, reason: "changed_elsewhere" }] }));
      const view = await world.view();
      console.log("ZZ", process.env["ZZ"], "| 3 |", withList ? "with list" : "no list", "| asked", toAsk.length, "| saved", (await topicsOf(world))?.join(" "), "| told", JSON.stringify([...view.native.notices.values()].map(({ text }) => text)));
    }
  });

'''
    open(p+'zz-deep.test.ts','w').write(s.replace(a,play+a))
