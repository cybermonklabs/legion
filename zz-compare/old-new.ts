// Old against new: the textarea's list keys at two checkouts, called on the same inputs, must give
// the same results. A change meant to keep behaviour (a split by module, a faster reader) shows here
// that it kept it, key by key and place by place.
//
//   bun <tools>/zz-compare/old-new.ts <old root> <new root> <set> <i>/<n> <out.jsonl> [--texts <regexp>]
//
// <set> is `generated`, `census1` or `census2`; <i>/<n> is shard i of n of the set's units, each a
// run of a text's carets and the selections that start there, dealt by cost; --texts keeps the
// shard's units whose text id matches. README.md ("Old against new") says what each text is
// pressed with. Each root runs in a worker thread of its own, so each loads its own modules and
// installs its own parser nesting bound. Every difference goes to <out.jsonl>, the first 20 also
// to stdout, and the last line is `OLD_NEW <json>`. Exit 0 when every result agrees,
// 1 when one differs, 2 on a setup error.
import { closeSync, openSync, readdirSync, readFileSync, writeSync } from "node:fs";
import { join, resolve } from "node:path";
import { isMainThread, parentPort, Worker, workerData } from "node:worker_threads";
import type * as TypeScript from "typescript";
import { generateTexts, itemPlaces, type MdNode, offsetOf, planSet } from "./cases.ts";
import { frozenSet, sampledCarets, sampledSet } from "./key-census-corpus.ts";
import { idSum } from "./reader-steps.ts";
import { shapesAt } from "./typing.ts";

const USAGE = "usage: bun old-new.ts <old root> <new root> <generated|census1|census2> <i>/<n> <out.jsonl> [--texts <regexp>]";
const CONVERSATION = "packages/dispatch/web/src/features/conversation";
const ENTRIES = ["listNewlineEdit", "listTabEdit", "listSelectionTabEdit", "listTypingEdit"] as const;
const SETS = ["generated", "census1", "census2"] as const;
const CARET_KEYS = ["Enter", "Tab", "Shift-Tab"] as const;
const SELECTION_KEYS = ["selection Tab", "selection Shift-Tab"] as const;
// A census text's selections end at line starts and list item line ends at most this many lines
// apart: every pair in all but the longest 1% of texts, and a bounded number in those.
const SELECTION_LINES = 8;
// An Enter costs about as much as this many UTF-16 units of its text (reader-steps.ts, ENTER_COST),
// and a Tab, a selection's Tab or a typed stage about an eighth of an Enter (810b8d60, in a pod).
const CALL_COST = 341;
const LIGHT_CALLS_PER_ENTER = 8;
// A text's carets go to shards in runs of at most this many: set 1 holds texts of several thousand
// units whose Enter takes up to half a second a caret, which whole would hold one shard for an hour.
const CARET_UNIT = 256;
const SHOWN_DIFFERENCES = 20;

type Entry = (typeof ENTRIES)[number];
type SetName = (typeof SETS)[number];
type CaretKey = (typeof CARET_KEYS)[number];
type SelectionKey = (typeof SELECTION_KEYS)[number];
type Key = (...args: unknown[]) => unknown;
type Parse = (text: string) => MdNode;
type Selection = readonly [number, number];

/** One unit of work: carets `from` to `to` - 1 of `text`, and the selections that start there. */
interface Request {
  readonly index: number;
  readonly text: string;
  readonly from: number;
  readonly to: number;
  readonly selections: readonly Selection[];
}

/** One root's results for one unit, each the `shown` result or `throw <error>`: per caret, for the
 *  caret keys and the typed stage after each (empty where the key leaves none); per selection for
 *  the selection keys; and how many words the typed stages typed. */
type Pressed = { readonly index: number; typings: number } & Record<CaretKey | SelectionKey, string[]> & {
  readonly typed: Record<CaretKey, string[]>;
};

interface After {
  readonly text: string;
  readonly caret: number;
}

/** The checkout's four key entries, each found by its export name in whichever `textarea-list-*.ts`
 *  module exports it, and the modules that do. */
async function entriesOf(root: string): Promise<{ keys: Record<Entry, Key>; files: Record<Entry, string[]> }> {
  const dir = join(root, CONVERSATION);
  const found = new Map<Entry, { key: Key; files: string[] }>();
  for (const name of readdirSync(dir).sort()) {
    if (!/^textarea-list-.*\.ts$/.test(name) || name.endsWith(".test.ts")) continue;
    const source = readFileSync(join(dir, name), "utf8");
    const named = ENTRIES.filter((entry) =>
      new RegExp(`^export\\s+(?:(?:async\\s+)?function\\*?|const|let|var)\\s+${entry}\\b|^export\\s*\\{[^}]*\\b${entry}\\b`, "m").test(source)
    );
    if (named.length === 0) continue;
    // Which modules hold the entries is the checkout's own layout, read only at run time.
    const module: Record<string, unknown> = await import(join(dir, name));
    for (const entry of named) {
      const key = module[entry];
      if (key === undefined) continue;
      if (typeof key !== "function") throw new Error(`${join(dir, name)} exports ${entry} as no function`);
      const seen = found.get(entry);
      if (seen === undefined) found.set(entry, { files: [name], key: key as Key });
      else if (seen.key !== key) throw new Error(`${dir}: ${seen.files[0]} and ${name} export two different ${entry}`);
      else seen.files.push(name);
    }
  }
  const keys = {} as Record<Entry, Key>;
  const files = {} as Record<Entry, string[]>;
  const missing: Entry[] = [];
  for (const entry of ENTRIES) {
    const each = found.get(entry);
    if (each === undefined) missing.push(entry);
    else [keys[entry], files[entry]] = [each.key, each.files];
  }
  if (missing.length > 0) throw new Error(`no textarea-list-*.ts module under ${dir} exports ${missing.join(", ")}`);
  return { files, keys };
}

/** The checkout's own GFM reader and named character references, as its tests resolve them. */
async function readersOf(root: string): Promise<{ parse: Parse; isReference: (name: string) => boolean }> {
  const tests = join(root, "packages/dispatch/web/src/__tests__");
  const { fromMarkdown } = await import(Bun.resolveSync("mdast-util-from-markdown", tests));
  const { gfm } = await import(Bun.resolveSync("micromark-extension-gfm", tests));
  const { gfmFromMarkdown } = await import(Bun.resolveSync("mdast-util-gfm", tests));
  const { decodeNamedCharacterReference } = await import(Bun.resolveSync("decode-named-character-reference", tests));
  return {
    isReference: (name) => decodeNamedCharacterReference(name) !== false,
    parse: (text) => fromMarkdown(text, { extensions: [gfm()], mdastExtensions: [gfmFromMarkdown()] }),
  };
}

/** A key's result as compared: `undefined`, or its JSON with every object's fields in name order and
 *  its `map` given as the offsets it maps `positions` to, the caret or selection the box then
 *  shows. */
function shown(result: unknown, positions: readonly number[]): string {
  if (result === undefined) return "undefined";
  return JSON.stringify(result, (name, value) => {
    if (typeof value === "function") return name === "map" ? positions.map((position) => value(position)) : `function ${name}`;
    if (value === null || typeof value !== "object" || Array.isArray(value)) return value;
    return Object.fromEntries(Object.entries(value).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)));
  });
}

function outcome(call: () => string): string {
  try {
    return call();
  } catch (error) {
    return `throw ${error instanceof Error ? `${error.name}: ${error.message}` : String(error)}`;
  }
}

function hasNumbers<N extends string>(value: unknown, ...names: N[]): value is Record<N, number> & Record<string, unknown> {
  return typeof value === "object" && value !== null && names.every((name) => typeof Reflect.get(value, name) === "number");
}

/** One root's results for every key at every place of one unit (`Pressed`). */
function press(keys: Record<Entry, Key>, parse: Parse, { from: first, index, selections, text, to: end }: Request): Pressed {
  const pressed: Pressed = {
    "Enter": [], index, "selection Shift-Tab": [], "selection Tab": [], "Shift-Tab": [], "Tab": [],
    typed: { "Enter": [], "Shift-Tab": [], "Tab": [] }, typings: 0,
  };
  const typedAfter = (after: After | undefined): string => {
    if (after === undefined) return "";
    return outcome(() => {
      const typed = shapesAt(after.text, after.caret, parse).map((words) => [words, outcome(() => shown(keys.listTypingEdit(after.text, after.caret, words), []))]);
      pressed.typings += typed.length;
      return JSON.stringify({ at: after.caret, typed });
    });
  };
  for (let caret = first; caret < end; caret++) {
    let after: After | undefined;
    pressed.Enter.push(outcome(() => {
      const edit = keys.listNewlineEdit(text, caret);
      // The browser's own newline, where the key leaves it the press, is typed after too.
      if (edit === undefined) after = { caret: caret + 1, text: `${text.slice(0, caret)}\n${text.slice(caret)}` };
      else if (hasNumbers(edit, "start", "end", "caret") && typeof edit.text === "string") {
        after = { caret: edit.caret, text: text.slice(0, edit.start) + edit.text + text.slice(edit.end) };
      }
      return shown(edit, []);
    }));
    pressed.typed.Enter.push(typedAfter(after));
    for (const key of ["Tab", "Shift-Tab"] as const) {
      let after: After | undefined;
      pressed[key].push(outcome(() => {
        const edit = keys.listTabEdit(text, caret, key === "Shift-Tab");
        const result = shown(edit, [caret]);
        if (hasNumbers(edit, "start", "end") && typeof edit.replacement === "string" && typeof edit.map === "function" &&
            (edit.start !== edit.end || edit.replacement !== "")) {
          after = { caret: edit.map(caret), text: text.slice(0, edit.start) + edit.replacement + text.slice(edit.end) };
        }
        return result;
      }));
      pressed.typed[key].push(typedAfter(after));
    }
  }
  for (const [from, to] of selections) {
    for (const key of SELECTION_KEYS) {
      pressed[key].push(outcome(() => shown(keys.listSelectionTabEdit(text, from, to, key === "selection Shift-Tab"), [from, to])));
    }
  }
  return pressed;
}

/** The typed stages `old` and `now` after one place's agreeing key, as differences: one per word
 *  shape typed at both with different results, or one of the whole stages where they typed at
 *  different carets or different shapes, or either left none. */
function typedDifferences(old: string, now: string): { place: Record<string, unknown>; old: string; new: string }[] {
  const read = (typed: string): { at: number; typed: [string, string][] } | undefined => {
    try {
      return JSON.parse(typed);
    } catch {
      return undefined;
    }
  };
  const [before, after] = [read(old), read(now)];
  if (before === undefined || after === undefined || before.at !== after.at ||
      JSON.stringify(before.typed.map(([words]) => words)) !== JSON.stringify(after.typed.map(([words]) => words))) {
    return [{ new: now, old, place: {} }];
  }
  return before.typed.flatMap(([words, result], at) =>
    result === after.typed[at][1] ? [] : [{ new: after.typed[at][1], old: result, place: { at: before.at, words } }]
  );
}

async function serve(root: string) {
  const port = parentPort;
  if (port === null) throw new Error("old-new.ts runs a root only as a worker thread");
  const { files, keys } = await entriesOf(root);
  const { parse } = await readersOf(root);
  port.on("message", (request: Request) => port.postMessage(press(keys, parse, request)));
  port.postMessage({ files });
}

/** The census selections of `text`: from each line start to each later line start, and on list
 *  item lines (`itemLines`, 0-based) from a line's start to the end of it or a later one and from a
 *  line's end to a later one's start, the two lines at most SELECTION_LINES apart. */
function lineSelections(text: string, itemLines: ReadonlySet<number>): Selection[] {
  const starts = [0];
  for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) starts.push(at + 1);
  const endOf = (line: number) => (line + 1 < starts.length ? starts[line + 1] - 1 : text.length);
  const pairs = new Map<string, Selection>();
  const add = (from: number, to: number) => {
    if (from < to) pairs.set(`${from},${to}`, [from, to]);
  };
  for (let line = 0; line < starts.length; line++) {
    for (let later = line; later <= Math.min(line + SELECTION_LINES, starts.length - 1); later++) {
      add(starts[line], starts[later]);
      if (itemLines.has(line) && itemLines.has(later)) {
        add(starts[line], endOf(later));
        add(endOf(line), starts[later]);
      }
    }
  }
  return [...pairs.values()].sort((a, b) => a[0] - b[0] || a[1] - b[1]);
}

/** The owner, 0 through count - 1, of each of `costs`: costliest first (the earlier on a tie), each
 *  goes to the shard whose cost is the lowest so far (the lower shard on a tie), as `slicePlans` in
 *  reader-steps.ts deals census texts. */
function dealt(costs: readonly number[], count: number): number[] {
  const order = costs.map((_, position) => position).sort((a, b) => costs[b] - costs[a] || a - b);
  const totals = new Array<number>(count).fill(0);
  const owners = new Array<number>(costs.length);
  for (const position of order) {
    let owner = 0;
    for (let each = 1; each < count; each++) if (totals[each] < totals[owner]) owner = each;
    owners[position] = owner;
    totals[owner] += costs[position];
  }
  return owners;
}

function parseArgs(argv: readonly string[]) {
  const [oldRoot, newRoot, set, shard, out, ...rest] = argv;
  if (out === undefined) throw new Error(USAGE);
  if (!SETS.includes(set as SetName)) throw new Error(`${set} is no set; ${USAGE}`);
  const match = /^([1-9]\d*)\/([1-9]\d*)$/.exec(shard);
  if (match === null || Number(match[1]) > Number(match[2])) throw new Error(`${shard} is no <i>/<n> with 1 <= i <= n; ${USAGE}`);
  let texts: RegExp | undefined;
  if (rest.length === 2 && rest[0] === "--texts") texts = new RegExp(rest[1]);
  else if (rest.length > 0) throw new Error(`unknown arguments ${JSON.stringify(rest)}; ${USAGE}`);
  return { count: Number(match[2]), index: Number(match[1]), newRoot: resolve(newRoot), oldRoot: resolve(oldRoot), out: resolve(out), set: set as SetName, texts };
}

async function main() {
  const started = Date.now();
  const args = parseArgs(process.argv.slice(2));
  // The new root's entries, loaded here too, install its parser nesting bound before the set's texts
  // are read, as reader-steps.ts and run.ts read them.
  await entriesOf(args.newRoot);
  const { isReference, parse } = await readersOf(args.newRoot);
  let all: { id: string; text: string; selections?: Selection[]; itemLines?: readonly number[] }[];
  const unread = new Set<string>();
  if (args.set === "generated") {
    all = planSet((text) => itemPlaces(text, parse(text), isReference)).plans.map(({ cases, items, spec }) => {
      const pairs = new Map<string, Selection>();
      for (const each of cases) {
        if (each.scope !== "selection" || each.to === undefined) continue;
        const [from, to] = [offsetOf(items, each.from), offsetOf(items, each.to)];
        pairs.set(`${Math.min(from, to)},${Math.max(from, to)}`, [Math.min(from, to), Math.max(from, to)]);
      }
      return { id: spec.id, selections: [...pairs.values()], text: spec.text };
    });
  } else if (args.set === "census1") {
    all = frozenSet().corpus.texts.map(({ id, text }) => ({ id, text }));
  } else {
    // The checkout's compiler reads the audit's texts, as reader-steps.ts reads them.
    const ts: typeof TypeScript = await import(Bun.resolveSync("typescript", args.newRoot));
    const sampled = sampledSet(ts, generateTexts(), parse);
    for (const { textId } of sampled.errors) unread.add(textId);
    all = sampled.plans.map(({ spec }) => ({
      id: spec.id, itemLines: [...new Set((sampled.carets.get(spec.id) ?? []).map(({ line }) => line - 1))], text: spec.text,
    }));
  }
  const units = all.flatMap((each, text) => {
    const carets = each.text.length + 1;
    const lines = each.text.split("\n").length;
    let windowed = 0;
    for (let line = 0; line < lines; line++) windowed += Math.min(SELECTION_LINES, lines - 1 - line);
    const selections = each.selections?.length ?? 3 * windowed;
    return Array.from({ length: Math.ceil(carets / CARET_UNIT) }, (_, part) => {
      const [from, to] = [part * CARET_UNIT, Math.min(carets, (part + 1) * CARET_UNIT)];
      const light = 3 * (to - from) + (2 * selections * (to - from)) / carets;
      return { cost: (to - from + light / LIGHT_CALLS_PER_ENTER) * (CALL_COST + each.text.length), from, key: `${each.id}@${from}`, text, to };
    });
  });
  const owners = dealt(units.map(({ cost }) => cost), args.count);
  const chosen = units.filter((unit, position) => owners[position] === args.index - 1 && (args.texts === undefined || args.texts.test(all[unit.text].id)));
  if (chosen.length === 0) throw new Error(`shard ${args.index}/${args.count}${args.texts === undefined ? "" : ` with --texts ${args.texts.source}`} holds no text of ${args.set}`);
  const selectionsOf = new Map<number, readonly Selection[]>();
  const requests: Request[] = chosen.map(({ from, text, to }, index) => {
    let selections = selectionsOf.get(text) ?? all[text].selections;
    if (selections === undefined) {
      let lines = all[text].itemLines;
      if (lines === undefined) {
        try {
          lines = [...new Set(sampledCarets(all[text].text, parse).map(({ line }) => line - 1))];
        } catch {
          unread.add(all[text].id);
          lines = [];
        }
      }
      selections = lineSelections(all[text].text, new Set(lines));
    }
    selectionsOf.set(text, selections);
    return { from, index, selections: selections.filter(([start]) => start >= from && start < to), text: all[text].text, to };
  });
  const linesUnread = new Set(chosen.map(({ text }) => all[text].id).filter((id) => unread.has(id))).size;

  const calls: Record<CaretKey | SelectionKey | "typing", number> = {
    "Enter": 0, "selection Shift-Tab": 0, "selection Tab": 0, "Shift-Tab": 0, "Tab": 0, "typing": 0,
  };
  const differencesByKey: Record<string, number> = {};
  let differences = 0;
  const out = openSync(args.out, "w");
  const differ = (textId: string, key: string, place: Record<string, unknown>, old: string, now: string) => {
    differences++;
    differencesByKey[key] = (differencesByKey[key] ?? 0) + 1;
    const line = JSON.stringify({ key, new: now, old, place, set: args.set, textId });
    writeSync(out, `${line}\n`);
    if (differences <= SHOWN_DIFFERENCES) process.stdout.write(`DIFFERS ${line.slice(0, 2000)}\n`);
  };
  const compare = (request: Request, old: Pressed, now: Pressed) => {
    const textId = all[chosen[request.index].text].id;
    for (const key of CARET_KEYS) {
      for (let caret = request.from; caret < request.to; caret++) {
        const at = caret - request.from;
        calls[key]++;
        if (old[key][at] !== now[key][at]) differ(textId, key, { caret }, old[key][at], now[key][at]);
        else if (old.typed[key][at] !== now.typed[key][at]) {
          for (const each of typedDifferences(old.typed[key][at], now.typed[key][at])) differ(textId, "typing", { after: key, caret, ...each.place }, each.old, each.new);
        }
      }
    }
    request.selections.forEach(([from, to], at) => {
      for (const key of SELECTION_KEYS) {
        calls[key]++;
        if (old[key][at] !== now[key][at]) differ(textId, key, { from, to }, old[key][at], now[key][at]);
      }
    });
    calls.typing += old.typings;
  };

  const roots = [args.oldRoot, args.newRoot];
  const failed = Promise.withResolvers<never>();
  const workers = roots.map((root) => {
    const worker = new Worker(import.meta.path, { workerData: { root } });
    worker.on("error", (error) => failed.reject(new Error(`${root}: ${error instanceof Error ? error.stack : String(error)}`)));
    return worker;
  });
  const entries = await Promise.race([failed.promise, Promise.all(workers.map((worker) => {
    const ready = Promise.withResolvers<Record<Entry, string[]>>();
    worker.once("message", (message: { files: Record<Entry, string[]> }) => ready.resolve(message.files));
    return ready.promise;
  }))]);
  let done = 0;
  const progress = setInterval(() => {
    process.stdout.write(`OLD_NEW_PROGRESS ${JSON.stringify({ done, seconds: Math.round((Date.now() - started) / 1000), units: requests.length })}\n`);
  }, 60_000);
  const finished = Promise.withResolvers<void>();
  const waiting = [new Map<number, Pressed>(), new Map<number, Pressed>()];
  workers.forEach((worker, side) => {
    worker.on("message", (pressed: Pressed) => {
      const other = waiting[1 - side].get(pressed.index);
      if (other === undefined) {
        waiting[side].set(pressed.index, pressed);
        return;
      }
      waiting[1 - side].delete(pressed.index);
      compare(requests[pressed.index], side === 0 ? pressed : other, side === 0 ? other : pressed);
      if (++done === requests.length) finished.resolve();
    });
    worker.on("exit", (code) => {
      if (done < requests.length) failed.reject(new Error(`the worker of ${roots[side]} exited ${code} after ${done} of ${requests.length} units`));
    });
  });
  for (const request of requests) for (const worker of workers) worker.postMessage(request);
  await Promise.race([failed.promise, finished.promise]);
  clearInterval(progress);
  closeSync(out);
  process.stdout.write(`OLD_NEW ${JSON.stringify({
    calls, differences, differencesByKey, entries: { new: entries[1], old: entries[0] }, filter: args.texts?.source ?? null,
    idSums: { all: idSum(units.map(({ key }) => key)), selected: idSum(chosen.map(({ key }) => key)) }, linesUnread,
    new: args.newRoot, old: args.oldRoot, seconds: Math.round((Date.now() - started) / 1000), set: args.set,
    setCarets: units.reduce((sum, { from, to }) => sum + to - from, 0), setTexts: all.length, setUnits: units.length,
    shard: `${args.index}/${args.count}`, texts: new Set(chosen.map(({ text }) => text)).size, units: chosen.length,
  })}\n`);
  process.exit(differences === 0 ? 0 : 1);
}

if (isMainThread) {
  main().catch((error) => {
    process.stderr.write(`old-new: ${error instanceof Error ? error.stack : String(error)}\n`);
    process.exit(2);
  });
} else {
  await serve(workerData.root);
}
