// Old against new: the textarea's list keys at two checkouts, called on the same inputs, must give
// the same result, text and caret, or the same thrown error. A change meant to keep behaviour (a
// split by module, a faster reader) shows here that it kept it, case by case.
//
//   bun <tools>/zz-compare/old-new.ts <old root> <new root> [--set 1|2] [--slice i/n] [--texts <regexp>]
//
// It presses every generated case of the comparison's set (or of census set 1 or 2): the newline
// key at its caret, Tab and Shift-Tab at a caret or over a selection, and, at each caret, the
// typing rule with each word shape the comparison types. Exit 0 when every result agrees, 1 when
// one differs (each difference is printed, up to 50, then counted), 2 on a setup error.
import { readdirSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { generateTexts, itemPlaces, offsetOf, planSet, type TextPlan } from "./cases.ts";
import { frozenSet, sampledSet } from "./key-census-corpus.ts";
import { frozenPlans, slicePlans } from "./reader-steps.ts";

const CONVERSATION = "packages/dispatch/web/src/features/conversation";
const WORDS = ["Zed", " Zed", "Zed ", "Zed\nMore", "- Zed", "1. Zed", "**Zed"];

type Key = (...args: unknown[]) => unknown;
interface Keys {
  readonly newline: Key;
  readonly tab: Key;
  readonly selection: Key;
  readonly typing: Key;
}

/** The checkout's exported key functions, wherever its modules define them. */
async function keysOf(root: string): Promise<Keys> {
  const dir = join(root, CONVERSATION);
  const found = new Map<string, Key>();
  for (const name of readdirSync(dir)) {
    if (!/^textarea-list-.*\.ts$/.test(name) || name.endsWith(".test.ts")) continue;
    const source = readFileSync(join(dir, name), "utf8");
    const wanted = ["listNewlineEdit", "listTabEdit", "listSelectionTabEdit", "listTypingEdit"].filter((fn) =>
      new RegExp(`^export function ${fn}\\(`, "m").test(source)
    );
    if (wanted.length === 0) continue;
    const module: Record<string, Key> = await import(join(dir, name));
    for (const fn of wanted) found.set(fn, module[fn]);
  }
  const need = (fn: string): Key => {
    const key = found.get(fn);
    if (key === undefined) throw new Error(`${root} exports no ${fn} from ${CONVERSATION}`);
    return key;
  };
  return { newline: need("listNewlineEdit"), selection: need("listSelectionTabEdit"), tab: need("listTabEdit"), typing: need("listTypingEdit") };
}

function outcome(key: Key, ...args: unknown[]): string {
  try {
    return JSON.stringify(key(...args) ?? null);
  } catch (error) {
    return `throw ${error instanceof Error ? `${error.name}: ${error.message}` : String(error)}`;
  }
}

function parseArgs(argv: readonly string[]) {
  const [oldRoot, newRoot, ...rest] = argv;
  if (oldRoot === undefined || newRoot === undefined) throw new Error("usage: bun old-new.ts <old root> <new root> [--set 1|2] [--slice i/n] [--texts <regexp>]");
  let set: "1" | "2" | undefined;
  let slice: { index: number; count: number } | undefined;
  let texts: RegExp | undefined;
  for (let at = 0; at < rest.length; at += 2) {
    const [flag, value] = [rest[at], rest[at + 1]];
    if (value === undefined) throw new Error(`${flag} needs a value`);
    if (flag === "--set" && (value === "1" || value === "2")) set = value;
    else if (flag === "--slice" && /^\d+\/\d+$/.test(value)) {
      const [index, count] = value.split("/").map(Number);
      if (index < 1 || index > count) throw new Error(`--slice ${value} is no i/n with 1 <= i <= n`);
      slice = { count, index };
    } else if (flag === "--texts") texts = new RegExp(value);
    else throw new Error(`unknown option ${flag} ${value}`);
  }
  return { newRoot: resolve(newRoot), oldRoot: resolve(oldRoot), set, slice, texts };
}

async function main() {
  const args = parseArgs(process.argv.slice(2));
  const tests = join(args.newRoot, "packages/dispatch/web/src/__tests__");
  const { fromMarkdown } = await import(Bun.resolveSync("mdast-util-from-markdown", tests));
  const { gfm } = await import(Bun.resolveSync("micromark-extension-gfm", tests));
  const { gfmFromMarkdown } = await import(Bun.resolveSync("mdast-util-gfm", tests));
  const { decodeNamedCharacterReference } = await import(Bun.resolveSync("decode-named-character-reference", tests));
  const parse = (text: string) => fromMarkdown(text, { extensions: [gfm()], mdastExtensions: [gfmFromMarkdown()] });
  const isReference = (name: string) => decodeNamedCharacterReference(name) !== false;
  const [before, after] = [await keysOf(args.oldRoot), await keysOf(args.newRoot)];
  let plans: TextPlan[];
  if (args.set === "1") plans = frozenPlans(frozenSet().corpus.texts);
  else if (args.set === "2") plans = sampledSet(await import(Bun.resolveSync("typescript", args.newRoot)), generateTexts(), parse).plans;
  else plans = planSet((text) => itemPlaces(text, parse(text), isReference)).plans;
  if (args.slice !== undefined) plans = slicePlans(plans, args.slice);
  if (args.texts !== undefined) plans = plans.filter((plan) => args.texts?.test(plan.spec.id));
  if (plans.length === 0) throw new Error("no text selected");
  const counts = { calls: 0, differ: 0, texts: plans.length };
  const say = (line: string) => process.stdout.write(`${line}\n`);
  const compare = (label: string, textId: string, fn: keyof Keys, ...input: unknown[]) => {
    counts.calls++;
    const [old, now] = [outcome(before[fn], ...input), outcome(after[fn], ...input)];
    if (old === now) return;
    counts.differ++;
    if (counts.differ <= 50) say(`DIFFERS ${textId} ${label} ${JSON.stringify(input)}\n  old ${old}\n  new ${now}`);
  };
  for (const plan of plans) {
    const text = plan.spec.text;
    const carets = new Set<number>();
    for (const spec of plan.cases) {
      const from = offsetOf(plan.items, spec.from);
      const to = spec.to === undefined ? from : offsetOf(plan.items, spec.to);
      carets.add(from);
      if (spec.key === "Enter") compare("Enter", plan.spec.id, "newline", text, from);
      else if (spec.scope === "selection") compare(spec.key, plan.spec.id, "selection", text, Math.min(from, to), Math.max(from, to), spec.key === "Shift-Tab");
      else compare(spec.key, plan.spec.id, "tab", text, from, spec.key === "Shift-Tab");
    }
    for (const caret of carets) for (const words of WORDS) compare("typing", plan.spec.id, "typing", text, caret, words);
  }
  say(`OLD_NEW ${JSON.stringify({ old: args.oldRoot, new: args.newRoot, set: args.set ?? "generated", slice: args.slice ?? null, ...counts })}`);
  process.exit(counts.differ === 0 ? 0 : 1);
}

main().catch((error) => {
  process.stderr.write(`old-new: ${error instanceof Error ? error.stack : String(error)}\n`);
  process.exit(2);
});
