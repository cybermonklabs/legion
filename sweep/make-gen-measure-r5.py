#!/usr/bin/env python3
"""make-gen-measure-r5.py ROOT: writes ROOT/packages/proof-editor/tests/gen-measure.test.ts, the
collab file with a MEASURE line per generated seed and these env switches:
MEASURE_MARKER=off (the server writes no answer-start marker; each play's oracle is told so, as the
collab file's own NO_MARKER control tells it), MEASURE_MODE_BEFORE=0|1|2 and MEASURE_MODE_DROP=0|1
(one delivery for every seed), MEASURE_MAIN=1 (no carry planned, as at main), MEASURE_RULE=off (the
no-marker rule lifted, as withoutTheUnmarkedRule lifts it), MEASURE_LIVE=1 (the other-writers
generator also plays LIVE_FRAME_SEEDS, which its windows leave out), MEASURE_ACCOUNT=1 (the
other-writers generator also plays main and records Bob's typed hard breaks by item) and
MEASURE_SAW_ACCOUNT=1 (the saw generator also plays main, `carry: false`, and records by item Bob's
Y and the breaks Alice deleted in the head, the run with no structural edit and main).
Saw and breaks record every surface's text and looks; others records every surface's looks."""
import pathlib
import sys

tests = pathlib.Path(sys.argv[1]) / "packages/proof-editor/tests"
text = (tests / "structural-carry-collab.test.ts").read_text()


def once(old: str, new: str) -> None:
    global text
    assert text.count(old) == 1, (text.count(old), old)
    text = text.replace(old, new)


def once_any(*pairs: tuple[str, str]) -> None:
    """Replaces the one `old` of `pairs` that the file holds, once; the others it must not hold."""
    global text
    counts = [text.count(old) for old, _ in pairs]
    assert sorted(counts) == [0] * (len(pairs) - 1) + [1], (counts, [old for old, _ in pairs])
    old, new = pairs[counts.index(1)]
    text = text.replace(old, new)

PRELUDE = r'''
import { DeliberateDeleteLog } from "../src/structural-carry-log";
type SeriesState = {
  running?: { socket: unknown };
  kept?: unknown;
};
const shape = { drops: 0, windows: 0, liveInWindow: 0, unmarked: 0 };
let window: { live: number } | undefined;
const realSocketClosed = AnswerSeries.prototype.socketClosed;
spyOn(AnswerSeries.prototype, "socketClosed").mockImplementation(function (
  this: AnswerSeries,
  socket: unknown
) {
  const state = this as unknown as SeriesState;
  const ran = state.running !== undefined && state.running.socket === socket;
  realSocketClosed.call(this, socket);
  if (ran && state.kept !== undefined && window === undefined) {
    shape.drops += 1;
    window = { live: 0 };
  }
});
const realArriving = AnswerSeries.prototype.arriving;
spyOn(AnswerSeries.prototype, "arriving").mockImplementation(function (
  this: AnswerSeries,
  last: boolean
) {
  const state = this as unknown as SeriesState;
  if (state.running === undefined && state.kept !== undefined && window !== undefined) {
    if (last) {
      shape.unmarked += 1;
      window = undefined;
    } else window.live += 1;
  }
  realArriving.call(this, last);
});
const realOpened = AnswerSeries.prototype.opened;
spyOn(AnswerSeries.prototype, "opened").mockImplementation(function (
  this: AnswerSeries,
  socket: unknown
) {
  const state = this as unknown as SeriesState;
  if (state.kept !== undefined && window !== undefined) {
    if (window.live > 0) {
      shape.windows += 1;
      shape.liveInWindow += window.live;
    }
    window = undefined;
  }
  realOpened.call(this, socket);
});
const measure = (tag: string, seed: number, data: object): void => {
  console.log(`MEASURE ${tag} ${seed} ${JSON.stringify({ ...data, shape: { ...shape } })}`);
  shape.drops = 0;
  shape.windows = 0;
  shape.liveInWindow = 0;
  shape.unmarked = 0;
  window = undefined;
};
if (process.env.MEASURE_DEBUG !== undefined) {
  const traced = Number(process.env.MEASURE_DEBUG);
  const ds = (set: Y.Transaction["deleteSet"]) =>
    JSON.stringify([...set.clients].map(([c, r]) => [c, r.map((d) => [d.clock, d.len])]));
  const sv = (map: Map<number, number>) => JSON.stringify([...map].sort(([a], [b]) => a - b));
  const realReading = carryRead.answerReading;
  spyOn(carryRead, "answerReading").mockImplementation((transaction, ...rest) => {
    const reading = realReading(transaction, ...rest);
    if (transaction.doc.clientID === traced && !transaction.local) {
      console.log(
        `TRACE read origin ${String(transaction.origin)} inSeries ${reading.inSeries} whole ${reading.whole} before ${sv(transaction.beforeState)} after ${sv(transaction.afterState)} ds ${ds(transaction.deleteSet)} bob ${(transaction.doc.store.clients.get(traced) ?? []).map((s) => `${s.id.clock}+${s.length}${s.deleted ? "D" : ""}:${s instanceof Y.Item ? (s.content.constructor.name.replace("Content", "") + (s.content instanceof Y.ContentString ? s.content.str : s.content instanceof Y.ContentFormat ? s.content.key + "=" + JSON.stringify(s.content.value) : "") + " p" + (s.parent instanceof Y.AbstractType && s.parent._item ? s.parent._item.id.client + ":" + s.parent._item.id.clock + (s.parent._item.deleted ? "D" : "") : "")) : "GC"}`).join(" ")} xml ${transaction.doc.getXmlFragment("prosemirror").toString().replace(/ blockId="[^"]*"/g, "").slice(0, 700)}`
      );
    }
    return reading;
  });
  const realPlan = carryPlanner.planCarry;
  spyOn(carryPlanner, "planCarry").mockImplementation((transaction, ...rest) => {
    const plan = realPlan(transaction, ...rest);
    if (transaction.doc.clientID === traced) {
      console.log(
        `TRACE plan view-before ${sv(transaction.beforeState)} view-ds ${ds(transaction.deleteSet)} plan ${plan === undefined ? "none" : JSON.stringify({ deletes: plan.deletes, moves: plan.moves.length, pending: plan.pending.length, taken: plan.taken.length, units: JSON.stringify(plan.units).slice(0, 600), fallbacks: plan.fallbacks.length })}`
      );
    }
    return plan;
  });
}
if (process.env.MEASURE_MAIN === "1") spyOn(carryPlanner, "planCarry").mockReturnValue(undefined);
if (process.env.MEASURE_RULE === "off") {
  spyOn(AnswerSeries.prototype, "unmarkedCopies").mockReturnValue(undefined);
}
if (process.env.MEASURE_GUARD === "off") spyOn(parkedReading, "parksMore").mockReturnValue(false);
if (process.env.MEASURE_LOGGED !== undefined) {
  const traced = Number(process.env.MEASURE_LOGGED);
  const key = (id: { client: number; clock: number } | null) =>
    id === null ? "edge" : `${id.client}:${id.clock}`;
  const entry = (c: { content: string; id: { client: number; clock: number }; before: { client: number; clock: number } | null; after: { client: number; clock: number } | null }) =>
    `${c.content}@${key(c.id)}[${key(c.before)}..${key(c.after)}]`;
  const realRecord = DeliberateDeleteLog.prototype.record;
  spyOn(DeliberateDeleteLog.prototype, "record").mockImplementation(function (
    this: DeliberateDeleteLog,
    transaction: Y.Transaction,
    ...rest: unknown[]
  ) {
    // biome-ignore lint/suspicious/noExplicitAny: a probe reads the log's private entries
    const result = (realRecord as any).call(this, transaction, ...rest);
    if (transaction.doc.clientID === traced) {
      // biome-ignore lint/suspicious/noExplicitAny: a probe reads the log's private entries
      const entries = (this as any).characterEntries as Map<string, Map<number, Parameters<typeof entry>[0]>>;
      const all = [...entries.values()].flatMap((byNumber) => [...byNumber.values()].map(entry));
      console.log(`LOGGED after ${transaction.local ? "own" : "remote"} ${[...new Set(all)].join(" ")}`);
    }
    return result;
  });
  const realExplain = alignment.explainLogged;
  spyOn(alignment, "explainLogged").mockImplementation((unit, target, matches, replacer, logged, order, members, held, refused) => {
    const before = refused?.length ?? 0;
    const explained = realExplain(unit, target, matches, replacer, logged, order, members, held, refused);
    console.log(
      `EXPLAIN replacer ${replacer} unit ${unit.map((t) => `${t.key}@${t.client}:${t.clock}`).join(" ")} target ${target.map((t) => `${t.key}@${t.client}:${t.clock}${t.live ? "" : "(dead)"}`).join(" ")} matches ${[...matches].join(",")} logged ${logged.map((c) => entry(c as never)).join(" ")} members ${members === undefined ? "none" : members.length} explained ${explained.map(({ at, logged: c }) => `${c.content}@${key(c.id)}->${at}`).join(" ")} refused ${JSON.stringify((refused ?? []).slice(before))}`
    );
    return explained;
  });
}
'''

# The other-writers generator's account of Bob's typed hard breaks, for MEASURE_ACCOUNT=1.
ACCOUNT = r'''  /**
   * Main played for seed `run`, and each hard break that stands in Bob's view after his edits,
   * by its own item (`ownItem`), as held on each surface (in `surfaces` order) of the head (o: its
   * own item; c: the item a carry wrote for it, by `carries`; -: neither), of main and of the run
   * with no structural edit (o or -), and whether it stands between two letters on the server in
   * that run (bareMid); each play's count of inline nodes by surface; and the seed's trace.
   */
  async function accountOf(run: number, head: Played, bare: Played) {
    const main = await play(run, "main");
    const surfaces = [...head.reads.keys()];
    const measured = head as unknown as {
      measureBreaks: { readonly id: string }[];
      measureTyped: number;
      measureUndo: boolean;
      measureMidAny: boolean;
      measureNamesFourth: boolean;
    };
    const holds = (played: Played, surface: string, id: string) =>
      (played.reads.get(surface) ?? []).some((token) => token.id === id);
    const breaks = (played: Played) =>
      surfaces.map(
        (surface) =>
          (played.reads.get(surface) ?? []).filter(({ letter }) => letter === undefined).length
      );
    const bareServer = bare.reads.get("server") ?? [];
    const { bobLetter, edits, pretyped, undoes, unitText } = drawTrace(run);
    return {
      trace: { bobLetter: bobLetter ?? null, edits, pretyped, undoes, unitText },
      surfaces,
      typed: measured.measureTyped,
      undo: measured.measureUndo,
      midAny: measured.measureMidAny,
      twoWriters: head.twoWriters,
      namesFourth: measured.measureNamesFourth,
      casesFourth: head.cases.fourth,
      counts: { head: breaks(head), bare: breaks(bare), main: breaks(main) },
      breaks: measured.measureBreaks.map((each) => ({
        ...each,
        head: surfaces
          .map((surface) => {
            const read = head.reads.get(surface) ?? [];
            if (read.some((token) => token.id === each.id)) return "o";
            return [...head.carries(read).values()].includes(each.id) ? "c" : "-";
          })
          .join(""),
        bare: surfaces.map((surface) => (holds(bare, surface, each.id) ? "o" : "-")).join(""),
        bareMid: (() => {
          const at = bareServer.findIndex((token) => token.id === each.id);
          return (
            at > 0 &&
            at + 1 < bareServer.length &&
            bareServer[at - 1].letter !== undefined &&
            bareServer[at + 1].letter !== undefined
          );
        })(),
        main: surfaces.map((surface) => (holds(main, surface, each.id) ? "o" : "-")).join(""),
      })),
    };
  }
'''
# The fields `play` adds to what it returns: each break Bob put in that stands in his view after
# his edits, by name and own item, with whether it stood between two letters as he typed it (mid)
# and after all his edits (midEnd), and the case the checker names it under; and whether any break
# he put in, one he deleted later included, stood between two letters as he typed it.
RETURNED = r'''        measureBreaks: bobView.flatMap((source, at) => {
          if (!source.startsWith("break ")) return [];
          const entry = drawn.find((each) => each.name === source);
          const own = ownItem(at);
          return [
            {
              name: source,
              id: own,
              inserted: bobs.inserted.get(Number(source.slice("break ".length))) ?? null,
              bobs: own.split(":")[0] === String(bob.doc.clientID),
              mid: measureMid.get(source) === true,
              midEnd: letters.has(bobView[at - 1] ?? "") && letters.has(bobView[at + 1] ?? ""),
              named: entry?.named ?? (retypedBreaks.has(source) ? "retyped" : null),
              needed: entry?.needed ?? null,
            },
          ];
        }),
        measureTyped: edits.filter(({ kind }) => kind === "break").length,
        measureUndo: edits.some(({ kind }) => kind === "undo"),
        measureMidAny: [...measureMid.values()].some(Boolean),
        measureNamesFourth:
          drawn.some(({ named }) => named === "fourth") ||
          slots.some((slot) => slot?.named === "fourth"),
'''
# The saw play's own record for MEASURE_SAW_ACCOUNT, a field of `played` in `sawPlay`: what Bob did
# after Alice's last look, his Y by item, the breaks Alice deleted by item (gone) and as aimed, the
# breaks she kept, and each item a carry wrote, to the item it carries.
SAW_MEASURE = r'''        measure: (() => {
          // Each write of a page's carry pairs, in order, with the next run of that page's plans of
          // the same length, item for item; else, as the other-writers generator reads it, a run of
          // one inline node pairs with the one inline node a write added that also wrote the text
          // around it again.
          const carriedFrom = new Map<string, string>();
          let unpaired = 0;
          for (const [k, page] of room.pages.entries()) {
            const runs = (carryWork.carried ?? []).filter(
              (run) => run[0]?.client === page.doc.clientID
            );
            // A break Alice deleted may be collected on the page, so her breaks are known by id.
            const isNode = (id: { client: number; clock: number }) => {
              if (breakIds.includes(itemKey(id))) return true;
              const struct = Y.getItem(page.doc.store, Y.createID(id.client, id.clock));
              return struct instanceof Y.Item && struct.content instanceof Y.ContentType;
            };
            let next = 0;
            for (const { added } of measureWrites[k]) {
              const at = runs.findIndex((run, n) => n >= next && run.length === added.length);
              if (at >= 0) {
                next = at + 1;
                for (const [j, { id }] of added.entries()) carriedFrom.set(id, itemKey(runs[at][j]));
                continue;
              }
              const nodes = added.filter(({ letter }) => letter === undefined);
              const lone = runs.findIndex((run, n) => n >= next && run.length === 1 && isNode(run[0]));
              if (lone < 0 || nodes.length !== 1) {
                unpaired += 1;
                continue;
              }
              next = lone + 1;
              carriedFrom.set(nodes[0].id, itemKey(runs[lone][0]));
            }
          }
          return {
            later,
            y: view.find(({ letter }) => letter === "Y")?.id ?? null,
            gone: [...gone],
            aimed: [...deleted],
            kept: breakIds.filter((id) => !gone.has(id)),
            carriedFrom,
            unpaired,
          };
        })(),
'''
# The saw generator's account for MEASURE_SAW_ACCOUNT=1.
SAW_ACCOUNT = r'''  /**
   * Main played for seed `run` (`carry: false`), and by item on each surface in `reads` order
   * (Alice, Bob, the server): Bob's Y as his view holds it after his later edits, as its own item
   * (o), an item a carry wrote for it (c), another item of Y (y) or none (-); each break Alice's
   * editor deleted, as its own item (o), an item a carry wrote for it (c) or none (-); and on each
   * surface of each play, its breaks less the breaks she kept.
   */
  async function sawAccountOf(run: number, head: SawPlayed, bare: SawPlayed) {
    const main = await sawPlay(run, true, { carry: false });
    type SawMeasure = {
      readonly later: string;
      readonly y: string | null;
      readonly gone: readonly string[];
      readonly aimed: readonly string[];
      readonly kept: readonly string[];
      readonly carriedFrom: ReadonlyMap<string, string>;
      readonly unpaired: number;
    };
    const of = (played: SawPlayed) => (played as unknown as { measure: SawMeasure }).measure;
    const { aimed, gone, kept, later, y } = of(head);
    const held = (played: SawPlayed, id: string, letter?: string) =>
      played.reads
        .map((read) => {
          if (read.some((token) => token.id === id)) return "o";
          if (read.some((token) => of(played).carriedFrom.get(token.id) === id)) return "c";
          if (letter !== undefined && read.some((token) => token.letter === letter)) return "y";
          return "-";
        })
        .join("");
    // Her copy writes every break again under new items, so a break back reads by count: each
    // surface's breaks less those she kept.
    const extra = (played: SawPlayed) =>
      played.reads.map(
        (read) => read.filter(({ letter }) => letter === undefined).length - kept.length
      );
    return {
      later,
      y:
        y === null
          ? null
          : { id: y, head: held(head, y, "Y"), bare: held(bare, y, "Y"), main: held(main, y, "Y") },
      deleted: gone.map((id) => ({
        id,
        aimed: aimed.includes(id),
        head: held(head, id),
        bare: held(bare, id),
        main: held(main, id),
      })),
      aimed: aimed.length,
      extra: { head: extra(head), bare: extra(bare), main: extra(main) },
      unpaired: { head: of(head).unpaired, bare: of(bare).unpaired, main: of(main).unpaired },
    };
  }
'''

once('import { cutAsYgo, encodeUpdate, type Struct } from "./ygo-answer";\n', 'import { cutAsYgo, encodeUpdate, type Struct } from "./ygo-answer";\n' + PRELUDE)
once(
    "function beforeTheAnswerOf(run: number): BeforeTheAnswer {\n",
    "function beforeTheAnswerOf(run: number): BeforeTheAnswer {\n"
    '  if (process.env.MEASURE_BEFORE === "nothing") return "nothing";\n'
    "  if (process.env.MEASURE_MODE_BEFORE !== undefined) {\n"
    "    return ([\"nothing\", \"the last batch's updates\", \"the last batch's updates, then an awareness frame\"] as const)[Number(process.env.MEASURE_MODE_BEFORE)];\n"
    "  }\n",
)
once(
    """    const relay: Relay = pick(2) === 0 ? "sender" : "room";
    const via = VIAS[pick(VIAS.length)];
    const order = ORDERS[pick(ORDERS.length)];
    const moves = pick(2) === 0;
""",
    """    const relay: Relay = pick(2) === 0 ? "sender" : "room";
    const drawnVia = VIAS[pick(VIAS.length)];
    const via = (process.env.MEASURE_VIA as Via | undefined) ?? drawnVia;
    const order = ORDERS[pick(ORDERS.length)];
    const moves = pick(2) === 0;
""",
)
once(
    "function dropsFirstOf(run: number): boolean {\n",
    "function dropsFirstOf(run: number): boolean {\n"
    '  if (process.env.MEASURE_BEFORE === "nothing") return false;\n'
    '  if (process.env.MEASURE_MODE_DROP !== undefined) return process.env.MEASURE_MODE_DROP === "1";\n',
)
once(
    """  for (const run of seedRuns("STRUCTURAL_CARRY_BREAK", 150, PINNED)) {
    test(`seed ${run}`, async () => {
      const { failures, scenario } = await judgeBreaks(run);
""",
    """  for (const run of seedRuns("STRUCTURAL_CARRY_BREAK", 150, PINNED)) {
    test(`seed ${run}`, async () => {
      const judgedRun = await judgeBreaks(run);
      const { failures, scenario } = judgedRun;
      const surfaces = (judgedRun as unknown as { surfaces: { texts: string[]; looks: string[] } }).surfaces;
      measure("breaks", run, {
        via: breakTraceOf(run, false).via,
        failures,
        server: judgedRun.server,
        reads: surfaces.texts,
        looks: surfaces.looks,
      });
""",
)
once(
    """    test(`seed ${run}`, async () => {
      const { failures, scenario } = await sawRun(run);
""",
    """    test(`seed ${run}`, async () => {
      const { bare, failures, head, scenario } = await sawRun(run);
      measure("saw", run, {
        via: drawSaw(run).via,
        failures,
        reads: head.reads.map(textFrom),
        looks: head.reads.map((read) => read.map(({ look }) => describeLook(look)).join("|")),
        ...(process.env.MEASURE_SAW_ACCOUNT === "1"
          ? { account: await sawAccountOf(run, head, bare) }
          : {}),
      });
""",
)
once(
    "    return { failures, head, scenario: head.scenario, trace };\n",
    "    return { bare, failures, head, scenario: head.scenario, trace };\n",
)
once(
    "      const replaced = watchReplacement(room, bob, unitId, () => undefined);\n"
    "      if (!carry) carryOff(room);\n",
    "      const replaced = watchReplacement(room, bob, unitId, () => undefined);\n"
    "      const measureWrites = room.pages.map((page) => recordCarryWrites(page.doc));\n"
    "      if (!carry) carryOff(room);\n",
)
once(
    "      played = {\n        carryDeleted,\n",
    "      played = {\n" + SAW_MEASURE + "        carryDeleted,\n",
)
once(
    "  const looks = (played: SawPlayed) => played.reads.map((read) => read.map(({ look }) => look));\n",
    SAW_ACCOUNT
    + "  const looks = (played: SawPlayed) => played.reads.map((read) => read.map(({ look }) => look));\n",
)
once(
    """      const { atMain, bare, damaged, familyLetters, familyRuns, head, verdict, worse } =
        await judgeSeed(run);
      results.push({""",
    """      const { atMain, bare, damaged, familyLetters, familyRuns, head, verdict, worse } =
        await judgeSeed(run);
      measure("others", run, {
        via: drawTrace(run).via,
        carolSees: drawTrace(run).carolSees ?? null,
        cases: head.cases,
        comebacks: head.comebacks,
        failures: head.failures,
        reads: [...head.reads].map(([surface, read]) => [
          surface,
          read.map(({ look }) => describeLook(look)).join("|"),
        ]),
        verdict,
        worse,
        ...(process.env.MEASURE_ACCOUNT === "1" ? { account: await accountOf(run, head, bare) } : {}),
      });
      results.push({""",
)
once_any(
    (
        '          reconnect(page, answer = "as ygo cuts it", between, before) {\n',
        '          reconnect(page, answer = "as ygo cuts it", between, before) {\n'
        '            if (process.env.MEASURE_ANSWER === "one" && answer === "as ygo cuts it") answer = "in one frame";\n',
    ),
    (
        '          reconnect(page, answer = "as ygo cuts it", between, before, opening) {\n',
        '          reconnect(page, answer = "as ygo cuts it", between, before, opening) {\n'
        '            if (process.env.MEASURE_ANSWER === "one" && answer === "as ygo cuts it") answer = "in one frame";\n',
    ),
)
WINDOW = "  const windowSeeds = seedRuns(\"STRUCTURAL_CARRY\", 60, [...STATED.map(([run]) => run), ...PINNED]);\n"
once_any(
    (
        WINDOW + "  for (const run of windowSeeds.filter((each) => !LIVE_FRAME_SEEDS.has(each))) {\n",
        WINDOW
        + ACCOUNT
        + "  for (const run of windowSeeds.filter(\n"
        "    (each) => process.env.MEASURE_LIVE === \"1\" || !LIVE_FRAME_SEEDS.has(each)\n"
        "  )) {\n",
    ),
    (
        WINDOW + "  for (const run of windowSeeds) {\n",
        WINDOW + ACCOUNT + "  for (const run of windowSeeds) {\n",
    ),
)
once_any(
    (
        "    { dropBreaks = false, dropT0 = false, answer, before, drops, marker = true }: Controls = {}\n",
        "    {\n"
        "      dropBreaks = false,\n"
        "      dropT0 = false,\n"
        "      answer,\n"
        "      before,\n"
        "      drops,\n"
        "      marker = process.env.MEASURE_MARKER !== \"off\",\n"
        "    }: Controls = {}\n",
    ),
    (
        "      drops,\n      marker = true,\n      via: given,\n    }: Controls = {}\n",
        "      drops,\n      marker = process.env.MEASURE_MARKER !== \"off\",\n      via: given,\n    }: Controls = {}\n",
    ),
)
once_any(
    (
        "    { answer, before, carry = true, marker = true }: SawControls = {}\n",
        "    { answer, before, carry = true, marker = process.env.MEASURE_MARKER !== \"off\" }: SawControls = {}\n",
    ),
    (
        "    { answer, before, carry = true, marker = true, via: given }: SawControls = {}\n",
        "    {\n"
        "      answer,\n"
        "      before,\n"
        "      carry = true,\n"
        "      marker = process.env.MEASURE_MARKER !== \"off\",\n"
        "      via: given,\n"
        "    }: SawControls = {}\n",
    ),
)
once(
    "      judged.server = textOf(elementById(room.server, unitId));\n",
    "      judged.server = textOf(elementById(room.server, unitId));\n"
    "      const measured = [...room.pages.map((page) => page.doc), room.server];\n"
    "      Object.assign(judged, {\n"
    "        surfaces: {\n"
    "          texts: measured.map((doc) => textOf(elementById(doc, unitId))),\n"
    "          looks: measured.map((doc) =>\n"
    "            liveTokens(doc, unitId)\n"
    "              .map(({ look }) => describeLook(look))\n"
    "              .join(\"|\")\n"
    "          ),\n"
    "        },\n"
    "      });\n",
)
once(
    "      const bobRestored = new Set<string>();\n",
    "      const bobRestored = new Set<string>();\n"
    "      // Whether each break Bob put in stood between two letters of his view as he typed it.\n"
    "      const measureMid = new Map<string, boolean>();\n",
)
once(
    "          bobView.splice(edit.at, 0, `break ${index}`);\n",
    "          measureMid.set(\n"
    "            `break ${index}`,\n"
    "            letters.has(bobView[edit.at - 1] ?? \"\") && letters.has(bobView[edit.at] ?? \"\")\n"
    "          );\n"
    "          bobView.splice(edit.at, 0, `break ${index}`);\n",
)
once(
    "        breakNames: [...bobs.inserted.values()].map((id) => itemName(id) ?? \"?\"),\n",
    "        breakNames: [...bobs.inserted.values()].map((id) => itemName(id) ?? \"?\"),\n"
    + RETURNED,
)
once_any(
    (
        "            if (options.marker !== false) page.series.opened(page.socket);\n",
        '            if (options.marker !== false && process.env.MEASURE_MARKER !== "off")\n'
        "              page.series.opened(page.socket);\n",
    ),
    (
        "            if (options.marker !== false) page.series.marked(page.socket);\n",
        '            if (options.marker !== false && process.env.MEASURE_MARKER !== "off")\n'
        "              page.series.marked(page.socket);\n",
    ),
)
out = tests / "gen-measure.test.ts"
out.write_text(text)
print("wrote", out)
