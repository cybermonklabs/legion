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
    play = '''  test.each([
    ["A other spelling takes its place", false],
    ["B both spellings, Envoy ends one", true],
  ])("ZZAGAIN %s", async (what, both) => {
    for (const last of ["list alone", "changed_elsewhere", "person"] as const) {
      const spelled = (key: string) => `notifications.dispatch.issue.${key}.message`;
      const [L, R] = [spelled("CORE-1"), spelled("CORE.CORE-1")];
      const world = new World(follows("alerts", L, ...(both ? [R] : [])));
      const { host } = (await world.start()).mail;
      await host.save(news({ list: list("alerts", L, ...(both ? [R] : [])) }));
      await host.save(
        news({
          list: newer("alerts", R),
          takenOff: [{ topic: L, reason: "changed_elsewhere" }],
          ...(both ? {} : { takenOn: [{ topic: R, reason: "changed_elsewhere" as const }] }),
        })
      );
      const toAsk = notAtEnvoy(await world.view());
      await host.save(
        news({
          list: { ...newer("alerts"), at: { ...NEWER, listSeq: NEWER.listSeq + 1n } },
          ...(last === "list alone" ? {} : { takenOff: [{ topic: R, reason: last }] }),
        })
      );
      console.log("ZZ", process.env["ZZ"], "|", what, "| to ask of Envoy", toAsk.length, "| then", last, "-> saved", (await topicsOf(world))?.join(" "));
    }
  });

'''
    open(p + 'zz-again.test.ts', 'w').write(s.replace(a, play + a))
