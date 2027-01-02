p='/legion/scratch/tmp/impl/roleend/wt/packages/envoy-client/src/host/session-mail-host.test.ts'
s=open(p).read()
a='''        expect(options.changes[0]?.id).not.toBe(before?.id);
      }
      expect(savedFollows(await world.view()).state?.topics).toEqual(topics);
    }
  );
'''
assert s.count(a)==1
s=s.replace(a,a+'''
  test.each([
    ["follow", ["alerts"], ["alerts", "deploys"]],
    ["unfollow", ["alerts", "deploys"], ["alerts"]],
  ] as const)(
    "a waiting %s that the relay overtook stays where another process takes the relay's word back as the start saves",
    async (waiting, overtaken, topics) => {
      const world = new World(follows(...topics.filter((topic) => topic !== "deploys")));
      if (waiting === "unfollow") world.seed(follows("alerts", "deploys"));
      const { mail } = await world.start();
      const asked = await handedOn(mail, [{ topic: "deploys", kind: waiting }]);
      await mail.close();
      const relay = world.relayRecords();
      await relay.saveFollows({ topics: overtaken });
      world.holdWrite = (batch) => {
        if (!batch.some((record) => newsOf(record)?.changes !== undefined)) return undefined;
        world.holdWrite = () => undefined;
        return relay.saveFollows({ topics }).then(() => undefined);
      };
      const { options } = (await world.start()).mail;
      expect({
        asked: options.changes.map(({ id, kind }) => ({ id, kind })),
        saved: savedFollows(await world.view()).state?.topics,
      }).toEqual({ asked: asked.map(({ id, kind }) => ({ id, kind })), saved: [...topics] });
    }
  );
''')
open(p,'w').write(s)
