p='/legion/scratch/tmp/reviewer/n4/head/packages/envoy-client/src/host/'
s=open(p+'session-mail-host.test.ts').read()
a='''  describe("an ask that another native process of the session saved", () => {'''
assert s.count(a)==1
play='''  test.each(["ends", "catches up", "catches up, ask answered", "catches up, then registers"] as const)("ZZP an answer without a list beside an older list of another process, which then %s", async (then) => {
    const world = new World(follows("alerts", "deploys"));
    const handed: TopicChange[] = [];
    const say = (what: string, ...more: unknown[]) => console.log("ZZP", then, "|", what, ...more);
    const short = (c: readonly TopicChange[]) => c.map(({ kind, topic, id }) => `${kind} ${topic} ${id.slice(-4)}`);
    const { mail } = await world.start({ handOn: (c) => void handed.push(...c) });
    const other = await world.openBeside();
    await mail.host.save(news({ list: list("alerts") }));
    await mail.host.save(news({ list: later(1n, "alerts", "deploys") }));
    say("1 A saved list 5 with it:", (await topicsOf(world))?.join(" "), "A asked", short(handed));
    await other.mail.host.save(news({ list: list("alerts") }));
    say("2 B saved list 4 without it:", (await topicsOf(world))?.join(" "), "B was handed", short(world.handed));
    const answered = handed.map(({ id }) => id);
    await mail.host.save(news({ answered }));
    await world.settle();
    say("3 A's ask is answered, no list:", (await topicsOf(world))?.join(" "), "told", JSON.stringify([...(await world.view()).native.notices.values()]).slice(0, 300));
    if (then === "ends") other.end();
    else await other.mail.host.save(news({ list: later(1n, "alerts", "deploys"), ...(then === "catches up" ? {} : { answered }) }));
    if (then === "catches up, then registers") await registryOf(world, other.mail).follow((await topicsOf(world)) ?? []);
    await world.settle();
    say("4 after B:", (await topicsOf(world))?.join(" "), "B was handed", short(world.handed), "A", short(handed));
    await mail.host.save(news({ list: later(2n, "alerts", "deploys", "more") }));
    say("5 A hears list 6, which still has it:", (await topicsOf(world))?.join(" "), "A was handed", short(handed));
  });

'''
open(p+'zz-place.test.ts','w').write(s.replace(a,play+a))
