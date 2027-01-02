p='/legion/scratch/tmp/impl/roleend/wt/packages/envoy-client/src/host/session-mail-host.test.ts'
s=open(p).read()
a='''  test("a topic that another process left on the relay, and that nobody follows since, is told as ended where Envoy then takes it off as changed elsewhere", async () => {
'''
assert s.count(a)==1
s=s.replace(a,'''  test.each([
    { since: "follows again", before: ["builds"], again: true, after: [], isTold: true },
    { since: "does not follow again", before: ["builds"], after: [], isTold: false },
    { since: "still follows in its other spelling", before: [OLDER, NEWEST], after: [], isTold: true },
    { since: "keeps in its other spelling", before: [OLDER, NEWEST], after: [NEWEST], isTold: false },
  ])(
    "an end of a topic that the agent left, whose unsubscribe is open, and that it $since, is told once: $isTold",
    async ({ before: [left = "", ...kept], again = false, after, isTold }) => {
      const before = ["alerts", left, ...kept];
      const world = new World(follows(...before));
      const { mail } = await world.start();
      await mail.host.save(news({ list: list(...before) }));
      const answered = idsOf(await handedOn(mail, [{ topic: left, kind: "unfollow" }]));
      if (again) await world.relayRecords().saveFollows({ topics: before });
      const { native: between } = await world.view();
      expect([...between.changes.values()].map(({ kind }) => kind)).toEqual(["unfollow"]);
      expect(await topicsOf(world)).toEqual(["alerts", ...kept, ...(again ? [left] : [])]);
      const reason = after.length === 0 ? "person" : "changed_elsewhere";
      const removal = { topic: left, reason } as const;
      const listed = ["alerts", ...after];
      await mail.host.save(news({ list: later(0n, ...listed), takenOff: [removal] }));
      await mail.host.save(news({ list: later(1n, ...listed), answered }));
      expect({ saved: await topicsOf(world), told: await toldIn(world) }).toEqual({
        saved: listed,
        told: isTold ? [refusedWords(removal)] : [],
      });
    }
  );

'''+a)
open(p,'w').write(s)
