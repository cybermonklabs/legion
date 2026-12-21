// Lays into the collab file, given as the argument, a census of the third-writer family's typed
// breaks: per seed of CENSUS_FROM to CENSUS_TO, own delivery, with a third writer or Bob's Undo,
// each hard break Bob inserted that stands in his view, read by item on the server against the
// trace's case names, the run with nothing replaced, and the carry's break writes.
const path = process.argv[2];
let s = await Bun.file(path).text();
const swap = (anchor: string, replace: (a: string) => string) => {
  if (s.split(anchor).length !== 2) throw new Error(`anchor not once: ${anchor.slice(0, 60)}`);
  s = s.replace(anchor, () => replace(anchor));
};
swap("      const bobTyped = bobView.flatMap(", (a) => `      const censusBox = globalThis as unknown as { CENSUS?: Record<string, CensusRecord> };
      if (censusBox.CENSUS) {
        censusBox.CENSUS[mode] = {
          bobView: [...bobView],
          bobsText: bobsText.map(({ id }) => id),
          bobClient: String(bob.doc.clientID),
          cases: new Map(
            dropped.flatMap((each) =>
              each.name.startsWith("break ") ? [[each.name, each.named] as const] : []
            )
          ),
          retyped: new Set(retypedBreaks.keys()),
          inserted: [...bobs.inserted.values()],
          insertedByName: new Map([...bobs.inserted].map(([index, id]) => [\`break \${index}\`, id])),
        };
      }
${a}`);
swap("  interface Played {", (a) => `  interface CensusRecord {
    readonly bobView: readonly string[];
    readonly bobsText: readonly string[];
    readonly bobClient: string;
    readonly cases: ReadonlyMap<string, string | undefined>;
    readonly retyped: ReadonlySet<string>;
    readonly inserted: readonly string[];
    readonly insertedByName: ReadonlyMap<string, string>;
  }
` + a);
const anchor = `  test("seed 4, a reconnect whose socket first drops`;
swap(anchor, (a) => `  test("CENSUS of the typed breaks", async () => {
    const box = globalThis as unknown as { CENSUS?: Record<string, CensusRecord> };
    const from = Number(process.env.CENSUS_FROM ?? "1");
    const to = Number(process.env.CENSUS_TO ?? "60");
    const isBreak = (token: Token) => token.look.startsWith("<");
    for (let run = from; run <= to; run++) {
      box.CENSUS = {};
      const head = await play(run, "the carry");
      const bare = await play(run, "no structural edit");
      const census = box.CENSUS["the carry"];
      box.CENSUS = undefined;
      if (head.twoWriters) continue;
      const read = head.reads.get("server") ?? [];
      const bareIds = new Set((bare.reads.get("server") ?? []).map(({ id }) => id));
      const carried = head.carries(read);
      const credited = new Set(carried.values());
      const held = new Set(read.map(({ id }) => id));
      const names = read.map(({ id }) => head.nameOf(id));
      const view: string[] = census.bobView;
      for (const [at, name] of view.entries()) {
        if (!name.startsWith("break ")) continue;
        // The break's own item, by item: y-prosemirror's diff can write a new break on either side
        // of an equal one, so the item at its place in his text may be another.
        const id = census.insertedByName.get(name) ?? census.bobsText[at];
        const letterBefore = view.slice(0, at).reverse().find((each) => !each.includes("break"));
        const letterAfter = view.slice(at + 1).find((each) => !each.includes("break"));
        const lo = letterBefore === undefined ? -1 : names.indexOf(letterBefore);
        const hi = letterAfter === undefined ? read.length : names.indexOf(letterAfter);
        const written = read
          .map((token, k) => ({ k, token }))
          .filter(
            ({ token }) =>
              isBreak(token) &&
              token.id.split(":")[0] === census.bobClient &&
              !carried.has(token.id) &&
              !census.inserted.includes(token.id)
          );
        let kind: string;
        if (held.has(id) || credited.has(id)) kind = "kept by item";
        else if (census.retyped.has(name)) kind = "lost: the sixth case";
        else if (census.cases.get(name) === "fourth") kind = "lost: the fourth case";
        else if (census.cases.get(name) === "collected items") kind = "lost: the collected-items limit";
        else if (!bareIds.has(id)) kind = "no loss: typed over, lost with no replacement too";
        else if (lo >= 0 && hi >= 0 && read.slice(lo + 1, hi).some((token) => isBreak(token) && head.nameOf(token.id) === "break"))
          kind = "no loss: the seed's equal break held at its place";
        else if (written.some(({ k }) => k > lo && k < hi)) kind = "no loss: written by his page at its place";
        else if (written.some(({ k }) => k === lo - 1 || k === hi + 1)) kind = "no loss: written by his page one letter off";
        else kind = "unclassified";
        console.log(\`CENSUS seed \${run} \${name} \${id}: \${kind}\`);
      }
      // A break Bob inserted that stands in his document where his view, read by place, names
      // another token: outside the census, listed apart.
      for (const [name, id] of census.insertedByName) {
        const at = census.bobsText.indexOf(id);
        if (at < 0 || view.includes(name)) continue;
        const kept = held.has(id) || credited.has(id);
        console.log(\`CENSUS-APART seed \${run} \${name} \${id}, live but not in his view: \${kept ? "kept by item" : "not held"}\`);
      }
    }
  });
` + a);
await Bun.write(path, s);
