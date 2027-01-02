p='/legion/scratch/tmp/reviewer/n3/head/packages/envoy-client/src/host/'
s=open(p+'session-mail-host.test.ts').read()
a='''  describe("a topic that Envoy takes off", () => {'''
assert s.count(a)==1
play='''  const later = (after: bigint, ...topics: readonly string[]) => ({ ...list(...topics), at: { ...NEWER, listSeq: NEWER.listSeq + after } });
  const zm = (c: readonly TopicChange[]) => c.map(({ kind, topic, id }) => `${kind} ${topic} ${id.slice(-4)}`);
  const OLD1 = "notifications.dispatch.issue.CORE-1.message";
  const NEW1 = "notifications.dispatch.issue.CORE.CORE-1.message";
  const idsM = (c: readonly TopicChange[]) => c.map(({ id }) => id);
  const openM = async (world: World) => zm([...(await world.view()).native.changes.values()]);
  const toldM = async (world: World) => JSON.stringify([...world.read, ...[...(await world.view()).native.notices.values()].map(({ text }) => text)]).slice(0, 300);
  async function zzM(...topics: string[]) {
    const world = new World(follows(...topics));
    const handed: TopicChange[] = [];
    const { mail } = await world.start({ handOn: (c) => void handed.push(...c) });
    return { world, handed, mail };
  }
  for (const ending of ["changed_elsewhere", "list alone"] as const)
    for (const oldList of [true, false])
      for (const moved of [true, false])
        test(`ZZM 2 older left, newer followed on the relay, ${oldList ? "an old list first" : "control: no old list"}, ${moved ? "left and followed" : "control: nothing on the relay"}, then ${ending}`, async () => {
          const { world, handed, mail } = await zzM("alerts", OLD1);
          await mail.host.save(news({ list: list("alerts", OLD1) }));
          if (moved) await world.relayRecords().saveFollows({ topics: ["alerts", NEW1] });
          const moved1 = (await topicsOf(world)).join(" ");
          if (oldList) await mail.host.save(news({ list: later(1n, "alerts", OLD1, "more") }));
          const mid = (await topicsOf(world)).join(" ");
          await mail.host.save(news({ list: later(2n, "alerts", "more"), ...(ending === "changed_elsewhere" ? { takenOff: [{ topic: OLD1, reason: "changed_elsewhere" }] } : {}) } as never));
          await world.settle();
          console.log("ZZM 2", ending, "oldList", oldList, "moved", moved, "| relay:", moved1, "| old list:", mid, "| end:", (await topicsOf(world)).join(" "), "| A", zm(handed), "| open", await openM(world), "| told", await toldM(world));
        });
  for (const again of [true, false])
    test(`ZZM 3 own unsubscribe open, ${again ? "followed again on the relay" : "control: not followed again"}, then a person ends it`, async () => {
      const { world, handed, mail } = await zzM("alerts", "deploys");
      await mail.host.save(news({ list: list("alerts", "deploys") }));
      const u = idsM(await handedOn(mail, [{ topic: "deploys", kind: "unfollow" }]));
      const left = (await topicsOf(world)).join(" ");
      if (again) await world.relayRecords().saveFollows({ topics: ["alerts", "deploys"] });
      const back = (await topicsOf(world)).join(" ");
      await mail.host.save(news({ list: later(1n, "alerts"), takenOff: [{ topic: "deploys", reason: PERSON }] } as never));
      await world.settle();
      const ended = (await topicsOf(world)).join(" ");
      const told = await toldM(world);
      await mail.host.save(news({ list: later(2n, "alerts"), answered: u }));
      await world.settle();
      console.log("ZZM 3 again", again, "| left:", left, "| again:", back, "| person ends:", ended, "| told", told, "| answer:", (await topicsOf(world)).join(" "), "| A", zm(handed), "| open", await openM(world), "| told", await toldM(world));
    });

'''
import sys
open(p+'zz-marks.test.ts','w').write(s.replace(a,play.replace('PERSON','"%s"'%sys.argv[1])+a))
