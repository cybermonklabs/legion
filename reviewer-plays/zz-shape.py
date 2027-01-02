import sys
tree=sys.argv[1] if len(sys.argv)>1 else 'n4/head'
p=f'/legion/scratch/tmp/reviewer/{tree}/packages/envoy-client/src/host/'
s=open(p+'session-mail-host.test.ts').read()
a='''  describe("a topic of which a follow is open", () => {'''
assert s.count(a)==1
play='''  const zq = (c: readonly TopicChange[]) => c.map(({ kind, topic, id }) => `${kind} ${topic.split(".").slice(-3).join(".")} ${id.slice(-4)}`);
  const Z1 = "notifications.dispatch.issue.CORE-1.message";
  const Z2 = "notifications.dispatch.issue.CORE.CORE-1.message";
  test.each(["list", "agent"] as const)("ZZQ 1 both spellings followed, asked by %s, registrations before Envoy's answer", async (by) => {
    const world = new World(by === "list" ? follows("alerts", Z1, Z2) : follows("alerts"));
    const handed: TopicChange[] = [];
    const { mail } = await world.start({ handOn: (c) => void handed.push(...c) });
    await mail.host.save(news({ list: list("alerts") }));
    if (by === "agent") handed.push(...(await handedOn(mail, [{ topic: Z1, kind: "follow" }, { topic: Z2, kind: "follow" }])));
    const counts: number[] = [handed.length];
    for (let n = 0; n < 4; n += 1) { await registryOf(world, mail, handed).follow(await topicsOf(world)); counts.push(handed.length); }
    for (let n = 1n; n < 4n; n += 1n) { await mail.host.save(news({ list: later(n, "alerts") })); counts.push(handed.length); }
    console.log("ZZQ 1", by, "| handed after each step", counts.join(" "), "| open", zq([...(await world.view()).native.changes.values()]));
  });
  test("ZZQ 1b both spellings, another process's registration", async () => {
    const world = new World(follows("alerts", Z1, Z2));
    const handed: TopicChange[] = [];
    const { mail } = await world.start({ handOn: (c) => void handed.push(...c) });
    const other = (await world.openBeside()).mail;
    await mail.host.save(news({ list: list("alerts") }));
    for (let n = 0; n < 3; n += 1) await registryOf(world, other).follow(await topicsOf(world));
    console.log("ZZQ 1b | A", zq(handed), "| B", zq(world.handed));
  });
  test.each(["agent", "library"] as const)("ZZQ 2 left while the follow of the %s is open, in the orders of the audit", async (by) => {
    const world = new World(follows("alerts"));
    const handed: TopicChange[] = [];
    const { mail } = await world.start({ handOn: (c) => void handed.push(...c) });
    await mail.host.save(news({ list: list("alerts"), ...(by === "library" ? { changes: [made] } : {}) }));
    const asked = by === "agent" ? (await handedOn(mail, [{ topic: "deploys", kind: "follow" }])).map(({ id }) => id) : [made.id];
    const relay = world.relayRecords();
    if (by === "agent") {
      await relay.saveFollows({ topics: ["alerts"] });
      await relay.saveFollows({ topics: ["alerts", "deploys"] });
    }
    await relay.followsAnswered(["alerts", "deploys"]);
    await relay.saveFollows({ topics: ["alerts"] });
    const left = (await topicsOf(world)).join(" ");
    await mail.host.save(news({ list: later(1n, "alerts", "deploys"), answered: asked }));
    await world.settle();
    console.log("ZZQ 2", by, "| after it was left", left, "| after Envoy's answer", (await topicsOf(world)).join(" "), "| handed", zq(handed), "| told", JSON.stringify([...(await world.view()).native.notices.values()]).slice(0, 200));
  });
  test("ZZQ 3 no saved list: the follow of an ended process", async () => {
    const world = new World();
    const handed: TopicChange[] = [];
    const { mail } = await world.start({ handOn: (c) => void handed.push(...c) });
    const other = await world.openBeside();
    await handedOn(other.mail, [{ topic: "deploys", kind: "follow" }]);
    other.end();
    await mail.host.save(news({ list: list("alerts") }));
    const first = zq(handed);
    await mail.host.save(news({ list: later(1n, "alerts") }));
    console.log("ZZQ 3 | after the first list", first, "| after the second", zq(handed), "| saved", (await topicsOf(world)).join(" "));
  });

'''
open(p+'zz-shape.test.ts','w').write(s.replace(a,play+a))
