for tree in ('n4/head','n3/head'):
    p=f'/legion/scratch/tmp/reviewer/{tree}/packages/envoy-client/src/host/zz-again.test.ts'
    s=open(p).read()
    a='  test.each(["C relay drops'
    assert s.count(a)==1
    play='''  test("ZZAGAIN E left and followed again on the relay, Envoy lists it out, then in, then it ends elsewhere", async () => {
    const world = new World(follows("alerts", "builds"), native({ list: { topics: ["alerts", "builds"], leavesOut: [], at: SAVED_AT } }));
    const { host } = (await world.start()).mail;
    const at = (n: bigint) => ({ ...NEWER, listSeq: NEWER.listSeq + n });
    const reason = "changed_elsewhere" as const;
    const seen: string[] = [];
    const look = async (what: string) => seen.push(`${what}: saved ${(await topicsOf(world))?.join(" ")} ask ${notAtEnvoy(await world.view()).length}`);
    await world.relayRecords().saveFollows({ topics: ["alerts"] });
    await world.relayRecords().saveFollows({ topics: ["alerts", "builds"] });
    await look("again");
    await host.save(news({ list: newer("alerts"), takenOff: [{ topic: "builds", reason }] }));
    await look("out");
    await host.save(news({ list: { ...newer("alerts", "builds"), at: at(1n) }, takenOn: [{ topic: "builds", reason }] }));
    await look("in");
    await host.save(news({ list: { ...newer("alerts"), at: at(2n) }, takenOff: [{ topic: "builds", reason }] }));
    await look("ended elsewhere");
    console.log("ZZ", process.env["ZZ"], "| E |", seen.join(" | "));
  });

'''
    open(p,'w').write(s.replace(a,play+a))
