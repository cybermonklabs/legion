for tree in ('n4/head', 'n3/head'):
    p = f'/legion/scratch/tmp/reviewer/{tree}/packages/envoy-client/src/host/'
    s = open(p + 'session-mail-host.test.ts').read()
    if 'import { notAtEnvoy }' not in s:
        s = s.replace('import {\n  COMMAND_NOT_RUN,', 'import { notAtEnvoy } from "./session-mail-news";\nimport {\n  COMMAND_NOT_RUN,', 1)
    a = '''  test.each([
    ["older", "newer", "CORE-1", "CORE.CORE-1"],
    ["newer", "older", "CORE.CORE-1", "CORE-1"],
  ])(
    "a topic stays saved where another process leaves its %s spelling and follows its %s one",'''
    assert s.count(a) == 1
    play = '''  const zzSay = (...a: unknown[]) => console.log("ZZ", process.env["ZZ"], "|", ...a);
  const zzOpen = async (world: World) =>
    [...(await world.view()).native.changes.values()].map(({ id, kind, topic, wasFollowed }) => `${kind} ${topic} ${id}${wasFollowed === true ? " marked" : ""}`);
  const zzAsk = async (world: World, mail: Process["mail"]) => {
    const topics = notAtEnvoy(await world.view());
    return topics.length === 0 ? [] : await handedOn(mail, topics.map((topic) => ({ topic, kind: "follow" as const })));
  };
  test("ZZTWO 1 another native process asks and dies before it sends", async () => {
    const world = new World(follows("alerts", "deploys"));
    const byA: TopicChange[] = [];
    const a = await world.start({ handOn: (c: readonly TopicChange[]) => void byA.push(...c) } as never);
    const b = await world.openBeside();
    await b.mail.host.save(news({ list: list("alerts") }));
    b.end();
    const registered = await zzAsk(world, a.mail);
    await a.mail.host.save(news({ list: newer("alerts") }));
    const registered2 = await zzAsk(world, a.mail);
    await a.mail.host.save(news({ list: { ...list("alerts"), at: { ...AT, listSeq: AT.listSeq + 2n } } }));
    zzSay("1 | A's library was given", byA.length + registered.length + registered2.length, "| saved", (await topicsOf(world))?.join(" "), "| open", await zzOpen(world));
  });
  test.each(["relay leave", "person"] as const)("ZZTWO 2 another process ends the topic while the list is saved: %s", async (how) => {
    const world = new World(follows("alerts", "deploys"));
    const given: TopicChange[] = [];
    const a = await world.start({ handOn: (c: readonly TopicChange[]) => void given.push(...c) } as never);
    const free = holdFirst(world, (saved) => saved.list !== undefined);
    const saving = a.mail.host.save(news({ list: list("alerts") }));
    await world.settle();
    await world.relayRecords().saveFollows({ topics: ["alerts"] });
    free.resolve();
    await saving;
    const between = (await topicsOf(world))?.join(" ");
    const toAsk = notAtEnvoy(await world.view());
    const open = await zzOpen(world);
    if (given.length > 0) await a.mail.host.save(news({ list: newer("alerts", "deploys"), answered: given.map(({ id }) => id) }));
    zzSay("2", how, "| saved after", between, "| given", given.length, "| open", open, "| registration asks", toAsk, "| saved at the end", (await topicsOf(world))?.join(" "));
  });
  test.each([false, true])("ZZTWO 4 a person ends the other spelling, registered %s", async (registers) => {
    const spelled = (key: string) => `notifications.dispatch.issue.${key}.message`;
    const [L, R] = [spelled("CORE-1"), spelled("CORE.CORE-1")];
    const world = new World(follows("alerts", L));
    const given: TopicChange[] = [];
    const a = await world.start({ handOn: (c: readonly TopicChange[]) => void given.push(...c) } as never);
    await a.mail.host.save(news({ list: list("alerts", R) }));
    if (registers) given.push(...(await zzAsk(world, a.mail)));
    const before = (await topicsOf(world))?.join(" ");
    await a.mail.host.save(news({ list: newer("alerts"), takenOff: [{ topic: R, reason: "person" }] }));
    zzSay("4 registers", registers, "| given", given.length, "| before", before, "| after", (await topicsOf(world))?.join(" "), "| open", await zzOpen(world));
  });
  test("ZZTWO 5 Envoy says it took the topic on, with the list that is not believed", async () => {
    const world = new World(follows("alerts", "builds"), native({ list: { topics: ["alerts", "builds"], leavesOut: [], at: SAVED_AT } }));
    const given: TopicChange[] = [];
    const a = await world.start({ handOn: (c: readonly TopicChange[]) => void given.push(...c) } as never);
    await world.relayRecords().saveFollows({ topics: ["alerts"] });
    await world.relayRecords().saveFollows({ topics: ["alerts", "builds"] });
    await a.mail.host.save(news({ list: newer("alerts", "builds"), takenOn: [{ topic: "builds", reason: "changed_elsewhere" }] }));
    zzSay("5 | given", given.length, "| open", await zzOpen(world), "| registration asks", notAtEnvoy(await world.view()));
  });
  test.each([true, false])("ZZTWO 9 the answer, a list without the topic and changed elsewhere in one piece of news, listener closed it first: %s", async (closes) => {
    const world = new World(follows("alerts", "builds"), native({ list: { topics: ["alerts", "builds"], leavesOut: [], at: SAVED_AT } }));
    const given: TopicChange[] = [];
    const a = await world.start({ handOn: (c: readonly TopicChange[]) => void given.push(...c) } as never);
    await world.relayRecords().saveFollows({ topics: ["alerts"] });
    await world.relayRecords().saveFollows({ topics: ["alerts", "builds"] });
    await a.mail.host.save(news({ list: newer("alerts") }));
    given.push(...(await zzAsk(world, a.mail)));
    if (closes) await world.relayRecords().followsAnswered(["alerts", "builds"]);
    const told = world.read.length + world.shown.length;
    await a.mail.host.save(news({ list: { ...list("alerts"), at: { ...AT, listSeq: AT.listSeq + 5n } }, answered: given.map(({ id }) => id), takenOff: [{ topic: "builds", reason: "changed_elsewhere" }] }));
    await world.settle();
    zzSay("9 closed first", closes, "| asked", given.length, "| saved", (await topicsOf(world))?.join(" "), "| told", world.read.length + world.shown.length - told, JSON.stringify(world.read.slice(-2)).slice(0, 300));
  });
  test("ZZTWO 8 the listener answers each ask first, Envoy lists it never", async () => {
    const world = new World(follows("alerts", "deploys"));
    const given: TopicChange[] = [];
    const a = await world.start({ handOn: (c: readonly TopicChange[]) => void given.push(...c) } as never);
    for (let n = 0n; n < 6n; n += 1n) {
      await a.mail.host.save(news({ list: { ...list("alerts"), at: { ...AT, listSeq: AT.listSeq + 1n + n } }, answered: given.map(({ id }) => id) }));
      await world.relayRecords().followsAnswered(["alerts", "deploys"]);
    }
    zzSay("8 | asks in 6 lists", given.length, "| saved", (await topicsOf(world))?.join(" "));
  });

'''
    open(p + 'zz-two.test.ts', 'w').write(s.replace(a, play + a))
