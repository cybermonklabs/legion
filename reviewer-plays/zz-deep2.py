p='/legion/scratch/tmp/reviewer/n4/head/packages/envoy-client/src/host/'
s=open(p+'session-mail-host.test.ts').read()
a='''  describe("a topic of which a follow is open", () => {'''
assert s.count(a)==1
play='''  const zr = (c: readonly TopicChange[]) => c.map(({ kind, topic, id }) => `${kind} ${topic} ${id.slice(-4)}`);
  const FD = [{ topic: "deploys", kind: "follow" }] as const;
  const UD = [{ topic: "deploys", kind: "unfollow" }] as const;
  const ids = (c: readonly TopicChange[]) => c.map(({ id }) => id);
  const openOf = async (world: World) => zr([...(await world.view()).native.changes.values()]);
  async function zzTwo(...topics: string[]) {
    const world = new World(follows(...topics));
    const handed: TopicChange[] = [];
    const { mail } = await world.start({ handOn: (c) => void handed.push(...c) });
    return { world, handed, mail, other: (await world.openBeside()).mail };
  }
  test.each(["the host's unfollow", "the agent's own unfollow"] as const)("ZZR 3 %s waits, the agent follows again in B, and B's answer comes first", async (which) => {
    const { world, handed, mail, other } = await zzTwo("alerts");
    await mail.host.save(news({ list: list("alerts") }));
    const f0 = ids(await handedOn(mail, FD));
    let u: string[];
    if (which === "the host's unfollow") {
      await world.relayRecords().saveFollows({ topics: ["alerts"] });
      await mail.host.save(news({ list: later(1n, "alerts", "deploys"), answered: f0 }));
      u = ids(handed);
    } else {
      await mail.host.save(news({ list: later(1n, "alerts", "deploys"), answered: f0 }));
      u = ids(await handedOn(mail, UD));
    }
    const left = (await topicsOf(world)).join(" ");
    const f1 = ids(await handedOn(other, FD));
    const again = (await topicsOf(world)).join(" ");
    await other.host.save(news({ list: later(2n, "alerts", "deploys"), answered: f1 }));
    const afterB = (await topicsOf(world)).join(" ");
    await mail.host.save(news({ list: later(3n, "alerts"), answered: u }));
    await world.settle();
    console.log("ZZR 3", which, "| left:", left, "| followed again:", again, "| after B's answer:", afterB, "| after Envoy took the unfollow:", (await topicsOf(world)).join(" "), "| A", zr(handed), "| B", zr(world.handed), "| open", await openOf(world), "| told", [...(await world.view()).native.notices.values()].length);
  });
  test("ZZR 3b A hears B's list before its unfollow goes out", async () => {
    const { world, handed, mail, other } = await zzTwo("alerts");
    await mail.host.save(news({ list: list("alerts") }));
    const f0 = ids(await handedOn(mail, FD));
    await world.relayRecords().saveFollows({ topics: ["alerts"] });
    await mail.host.save(news({ list: later(1n, "alerts", "deploys"), answered: f0 }));
    const f1 = ids(await handedOn(other, FD));
    await mail.host.save(news({ list: later(2n, "alerts", "deploys", "more") }));
    const between = (await topicsOf(world)).join(" ");
    await other.host.save(news({ list: later(2n, "alerts", "deploys", "more"), answered: f1 }));
    console.log("ZZR 3b | A's next list:", between, "| B's answer:", (await topicsOf(world)).join(" "), "| open", await openOf(world), "| A", zr(handed));
  });
  test("ZZR 2 a leave while the answer that has the topic is being saved", async () => {
    const { world, handed, mail } = await zzTwo("alerts");
    await mail.host.save(news({ list: list("alerts") }));
    const f0 = ids(await handedOn(mail, FD));
    const free = holdFirst(world, ({ list: saved }) => saved?.topics.includes("deploys") === true);
    const saving = mail.host.save(news({ list: later(1n, "alerts", "deploys"), answered: f0 }));
    await world.settle();
    await world.relayRecords().saveFollows({ topics: ["alerts"] });
    free.resolve();
    await saving;
    const after = (await topicsOf(world)).join(" ");
    await mail.host.save(news({ list: later(2n, "alerts", "deploys", "more") }));
    console.log("ZZR 2 | after", after, "| next list", (await topicsOf(world)).join(" "), "| A", zr(handed));
  });
  test("ZZR 8 two processes hear the silent end at one time", async () => {
    const { world, handed, mail, other } = await zzTwo("alerts", "deploys");
    await mail.host.save(news({ list: list("alerts") }));
    await other.host.save(news({ list: list("alerts") }));
    const answered = ids(handed);
    await Promise.all([mail, other].map((each) => each.host.save(news({ list: later(1n, "alerts"), answered }))));
    await world.settle();
    console.log("ZZR 8 | told", world.read.length, "kept", [...(await world.view()).native.notices.values()].length, "| saved", (await topicsOf(world)).join(" "));
  });
  test("ZZR 9 a refusal after the agent left", async () => {
    const { world, mail } = await zzTwo("alerts");
    await mail.host.save(news({ list: list("alerts") }));
    const f0 = ids(await handedOn(mail, FD));
    await world.relayRecords().followsAnswered(["alerts", "deploys"]);
    await world.relayRecords().saveFollows({ topics: ["alerts"] });
    await mail.host.save(news({ answered: f0, refused: [{ topic: "deploys", reason: "no_right" }] } as never));
    await world.settle();
    console.log("ZZR 9 | told", JSON.stringify([...world.read, ...[...(await world.view()).native.notices.values()].map(({ text }) => text)]).slice(0, 250));
  });

'''
open(p+'zz-deep2.test.ts','w').write(s.replace(a,play+a))
