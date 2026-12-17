import { createHash } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { basename, dirname, isAbsolute, join, resolve } from "node:path";
import type * as TypeScript from "typescript";
import type { Block, CallExpression, ExpressionStatement, FunctionDeclaration, IfStatement, Node, ReturnStatement, SourceFile, Statement } from "typescript";
import { type CaseSpec, generateTexts, itemPlaces, offsetOf, pieceFamilyErrors, planSet, type TextPlan } from "./cases.ts";
import { type CensusText, frozenSet, SAMPLED_LINES, sampledSet } from "./key-census-corpus.ts";
import { hangingKey, hangPressNamed } from "./hang-key.ts";
import { boundRule, countWholeReads, type Overrun, PRESS_CHILD, PressChild, READS_PER_PRESS, readTally, servePresses, type TimeAndMemory, wholeReads, wholeReadStacks } from "./presses.ts";

const USAGE = "usage: bun reader-steps.ts <root> [<out.json>] [--set 1|2] [--texts <regexp> | --ids <ids.json> | --slice <i>/<n>]";
const CONVERSATION = "packages/dispatch/web/src/features/conversation";
const KEY = "textarea-list-newline.ts";
const EMPTY = "textarea-list-newline-empty.ts";
const INTENT = "textarea-list-newline-intent.ts";
const FORMS = "textarea-list-newline-forms.ts";
const BOX_READING = "textarea-list-box-reading.ts";
const BYTES = "textarea-list-newline-bytes.ts";
const RUNS = "textarea-list-newline-runs.ts";
const ESCAPES = "textarea-list-newline-escapes.ts";
const SEAM_MODULES = [KEY, EMPTY, INTENT, FORMS, BOX_READING, BYTES, RUNS, ESCAPES] as const;
const OBSERVER = "__readerCensus";
// The own-line form is the plain form written with the new marker on a line of its own, and its
// blank-line forms take their names after `OWN_LINE`, so each counts as the form it is.
const FORM_PATHS: Readonly<Record<string, string>> = {
  "the plain form": "form1",
  "the own-line form": "form1",
  "a blank line before the empty marker's line": "form2",
  "a blank line before the difference-(2) run": "form3",
  "both blank lines": "form4",
};
const OWN_LINE = "the own-line form with ";
// The architect's ruling on PL5 names the refusal of a move that would make a kept `[\t]` box's
// task words, which runs through X1's code path, apart from X1, and counts it under this name.
const R2_KEPT_BYTES = "R2 kept bytes (moved [\\t] box)";
const PATHS = ["form1", "form2", "form3", "form4", "X1", "X2", "X3", "X4", R2_KEPT_BYTES, "browser-owned", "unlisted"] as const;
type CensusPath = (typeof PATHS)[number];
type Compiler = typeof TypeScript;
const PATH_CODES: Readonly<Record<CensusPath, string>> = {
  form1: "1", form2: "2", form3: "3", form4: "4", X1: "A", X2: "B", X3: "C", X4: "D", [R2_KEPT_BYTES]: "K", "browser-owned": "o", unlisted: "U",
};
// A press over a bound (presses.ts) took no path: its row is its bound's letter.
const OVERRUN_CODES: Readonly<Record<Overrun, string>> = { hang: "H", memory: "M" };
// A census Job's container holds 6Gi (jobs/launch.sh); on set 1 the census process takes about
// 0.8 GiB and its press child at most 0.34 GiB, so a child stopped here leaves half of it free. A
// text whose read takes more memory than the sets' texts raises its presses' bound above it.
const PRESS_MEBIBYTES = 1024;
const GENERATORS: Readonly<Record<"generated" | "1" | "2", readonly string[]>> = {
  generated: ["cases.ts", "items.ts"],
  "1": ["key-census-corpus.ts", "build-key-census.ts", "key-census-set1.json.gz"],
  "2": ["key-census-corpus.ts", "reader-equivalence.ts", "key-census-reviewer-probe-texts.json", "key-census-set1.json.gz", "cases.ts", "items.ts", "named.ts", "noop.ts", "typing.ts"],
};

class SetupError extends Error {}

interface Slice {
  readonly index: number;
  readonly count: number;
}

interface Args {
  readonly root: string;
  readonly out: string | undefined;
  readonly texts: string | undefined;
  readonly ids: string | undefined;
  readonly slice: Slice | undefined;
  readonly set: "1" | "2" | undefined;
}

function parseArgs(argv: readonly string[]): Args {
  const positional: string[] = [];
  let texts: string | undefined;
  let ids: string | undefined;
  let set: "1" | "2" | undefined;
  let slice: Slice | undefined;
  for (let index = 0; index < argv.length; index++) {
    const arg = argv[index];
    if (arg === "--texts") {
      if (texts !== undefined) throw new SetupError(`--texts is given twice; ${USAGE}`);
      texts = argv[++index];
      if (texts === undefined || texts.startsWith("--")) throw new SetupError(`--texts takes a regexp; ${USAGE}`);
    } else if (arg === "--ids") {
      if (ids !== undefined) throw new SetupError(`--ids is given twice; ${USAGE}`);
      ids = argv[++index];
      if (ids === undefined || ids.startsWith("--")) throw new SetupError(`--ids takes a JSON file of text ids; ${USAGE}`);
      ids = resolve(ids);
    } else if (arg === "--set") {
      if (set !== undefined) throw new SetupError(`--set is given twice; ${USAGE}`);
      const value = argv[++index];
      if (value !== "1" && value !== "2") throw new SetupError(`--set takes 1 or 2; ${USAGE}`);
      set = value;
    } else if (arg === "--slice") {
      if (slice !== undefined) throw new SetupError(`--slice is given twice; ${USAGE}`);
      const match = /^([1-9][0-9]*)\/([1-9][0-9]*)$/.exec(argv[++index] ?? "");
      if (match === null || Number(match[1]) > Number(match[2])) throw new SetupError(`--slice takes <i>/<n> with 1 <= i <= n; ${USAGE}`);
      slice = { count: Number(match[2]), index: Number(match[1]) };
    } else if (arg.startsWith("--")) {
      throw new SetupError(`unknown argument ${arg}; ${USAGE}`);
    } else {
      positional.push(arg);
    }
  }
  if (positional.length < 1 || positional.length > 2) throw new SetupError(USAGE);
  if (ids !== undefined && texts !== undefined) throw new SetupError(`--ids and --texts select texts two ways; give one; ${USAGE}`);
  if (ids !== undefined && set === undefined) throw new SetupError(`--ids selects census texts and needs --set; ${USAGE}`);
  if (slice !== undefined && (ids !== undefined || texts !== undefined)) {
    throw new SetupError(`--slice and ${ids !== undefined ? "--ids" : "--texts"} select texts two ways; give one; ${USAGE}`);
  }
  if (slice !== undefined && set === undefined) throw new SetupError(`--slice selects census texts and needs --set; ${USAGE}`);
  return { ids, out: positional[1] === undefined ? undefined : resolve(positional[1]), root: resolve(positional[0]), set, slice, texts };
}

// One Enter costs about as much as 341 UTF-16 units of its text: the eight set-1 census Jobs at tools
// f82f2421 fit 4.9 ms per Enter plus 14.5 µs per unit of the text per Enter, so a few long texts
// outweigh thousands of short ones.
const ENTER_COST = 341;

/** Slice `index` of `count` of a set's plans, in the set's order. A plan costs its Enter rows times
 * ENTER_COST plus its text's length; costliest first (the earlier plan on a tie), each plan goes to the
 * slice whose cost is the lowest so far (the lower slice on a tie). The slices of one count are disjoint,
 * together hold every plan once, and cost about the same. */
export function slicePlans(plans: readonly TextPlan[], slice: Slice): TextPlan[] {
  const costs = plans.map(({ cases, spec }) => cases.filter(({ key }) => key === "Enter").length * (ENTER_COST + spec.text.length));
  const order = plans.map((_, position) => position).sort((a, b) => costs[b] - costs[a] || a - b);
  const totals = new Array<number>(slice.count).fill(0);
  const owners = new Array<number>(plans.length);
  for (const position of order) {
    let owner = 0;
    for (let each = 1; each < slice.count; each++) if (totals[each] < totals[owner]) owner = each;
    owners[position] = owner;
    totals[owner] += costs[position];
  }
  return plans.filter((_, position) => owners[position] === slice.index - 1);
}

/** Set 1's plans: one per frozen text, in the file's order, with an Enter case at each caret 0 through its length. */
export function frozenPlans(texts: readonly CensusText[]): TextPlan[] {
  let next = 0;
  return texts.map(({ id, text }): TextPlan => ({
    cases: Array.from({ length: text.length + 1 }, (_, caret): CaseSpec => ({ from: { item: 0, name: `at-${caret}` }, id: next++, key: "Enter", scope: "caret", textId: id })),
    items: [],
    spec: { id, kind: "bullet", shape: "census-all-carets", text },
  }));
}

/** The sum modulo 2^256 of the SHA-256 of each id, as 64 hex digits: the sums of disjoint slices add up to
 * the sum of their union, so a log line per slice shows that the slices hold the set's ids. */
export function idSum(ids: Iterable<string>): string {
  let sum = 0n;
  for (const id of ids) sum = (sum + BigInt(`0x${sha256(id)}`)) % (1n << 256n);
  return sum.toString(16).padStart(64, "0");
}

function sha256(source: string | Uint8Array): string {
  return createHash("sha256").update(source).digest("hex");
}

interface ErrorReport {
  readonly name: string;
  readonly message: string;
}

function errorOf(error: unknown): ErrorReport {
  return error instanceof Error ? { message: error.message, name: error.name } : { message: String(error), name: "ThrownValue" };
}

interface Patch {
  readonly start: number;
  readonly end: number;
  readonly text: string;
}

class CopySource {
  readonly file: SourceFile;
  readonly patches: Patch[] = [];
  readonly seams: { name: string; line: number; source: string }[] = [];

  constructor(readonly ts: Compiler, readonly path: string, readonly source: string) {
    this.file = ts.createSourceFile(path, source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TS);
  }

  nodes(root: Node = this.file): Node[] {
    const nodes: Node[] = [];
    const visit = (node: Node) => {
      nodes.push(node);
      this.ts.forEachChild(node, visit);
    };
    visit(root);
    return nodes;
  }

  one<T>(matches: readonly T[], name: string): T {
    if (matches.length !== 1) throw new SetupError(`${this.path}: ${name} occurs ${matches.length} times, expected once`);
    return matches[0];
  }

  ownReturns(root: Node): ReturnStatement[] {
    const returns: ReturnStatement[] = [];
    const visit = (node: Node) => {
      if (node !== root && this.ts.isFunctionLike(node)) return;
      if (this.ts.isReturnStatement(node)) returns.push(node);
      this.ts.forEachChild(node, visit);
    };
    visit(root);
    return returns;
  }

  fn(name: string, returns: number): FunctionDeclaration {
    const fn = this.one(
      this.file.statements.filter(
        (node): node is FunctionDeclaration => this.ts.isFunctionDeclaration(node) && node.name?.text === name && node.body !== undefined
      ),
      name
    );
    const count = this.ownReturns(fn.body!).length;
    if (count !== returns) throw new SetupError(`${this.path}: ${name} has ${count} returns, expected ${returns}`);
    return fn;
  }

  signature(source: string): string {
    const scanner = this.ts.createScanner(this.ts.ScriptTarget.Latest, true, this.ts.LanguageVariant.Standard, source);
    const tokens: (readonly [number, string])[] = [];
    for (let kind = scanner.scan(); kind !== this.ts.SyntaxKind.EndOfFileToken; kind = scanner.scan()) {
      tokens.push([kind, scanner.getTokenText()]);
    }
    return JSON.stringify(tokens);
  }

  seam(fn: FunctionDeclaration, source: string | readonly string[], name: string): Node {
    const candidates = typeof source === "string" ? [source] : source;
    const matches = candidates.flatMap((candidate) => {
      const expected = this.ts.createSourceFile("seam.ts", candidate, this.ts.ScriptTarget.Latest, true).statements[0];
      const signature = this.signature(candidate);
      return this.nodes(fn.body).filter((each) => each.kind === expected.kind && this.signature(each.getText(this.file)) === signature);
    });
    const node = this.one(matches, `${fn.name?.text}: ${name}`);
    this.seams.push({ line: this.file.getLineAndCharacterOfPosition(node.getStart(this.file)).line + 1, name, source: node.getText(this.file) });
    return node;
  }

  /** The seam `source` as `fn`'s last statement, where an earlier statement can hold the same one. */
  last(fn: FunctionDeclaration, source: string, name: string): Node {
    const node = fn.body!.statements.at(-1);
    if (node === undefined || this.signature(node.getText(this.file)) !== this.signature(source)) {
      throw new SetupError(`${this.path}: ${fn.name?.text}: ${name} is not its last statement`);
    }
    this.seams.push({ line: this.file.getLineAndCharacterOfPosition(node.getStart(this.file)).line + 1, name, source: node.getText(this.file) });
    return node;
  }

  /** The seam `source` among the module's own statements. */
  statement(source: string, name: string): Statement {
    const signature = this.signature(source);
    const node = this.one(this.file.statements.filter((each) => this.signature(each.getText(this.file)) === signature), name);
    this.seams.push({ line: this.file.getLineAndCharacterOfPosition(node.getStart(this.file)).line + 1, name, source: node.getText(this.file) });
    return node;
  }

  /** The seam `source`, an expression, inside `root`. */
  expression(root: Node, source: string, name: string): Node {
    const expected = (this.ts.createSourceFile("seam.ts", source, this.ts.ScriptTarget.Latest, true).statements[0] as ExpressionStatement).expression;
    const signature = this.signature(source);
    const node = this.one(this.nodes(root).filter((each) => each.kind === expected.kind && this.signature(each.getText(this.file)) === signature), name);
    this.seams.push({ line: this.file.getLineAndCharacterOfPosition(node.getStart(this.file)).line + 1, name, source: node.getText(this.file) });
    return node;
  }

  /** The call of `callee` inside `root`, whose arguments a seam does not pin. */
  call(root: Node, callee: string, name: string): CallExpression {
    const node = this.one(
      this.nodes(root).filter((each): each is CallExpression => this.ts.isCallExpression(each) && each.expression.getText(this.file) === callee),
      name
    );
    this.seams.push({ line: this.file.getLineAndCharacterOfPosition(node.getStart(this.file)).line + 1, name, source: node.getText(this.file) });
    return node;
  }

  markReturn(node: Node, observation: string): void {
    const returned = this.one(this.ownReturns(node), "the observed return");
    const value = returned.expression;
    if (value === undefined) throw new SetupError(`${this.path}: the observed return has no value`);
    this.replace(value, `(${OBSERVER}.${observation}, ${value.getText(this.file)})`);
  }

  enter(block: Block, observation: string): void {
    const at = block.getStart(this.file) + 1;
    this.patches.push({ end: at, start: at, text: `\n${OBSERVER}.${observation};` });
  }

  after(node: Node, text: string): void {
    this.patches.push({ end: node.getEnd(), start: node.getEnd(), text });
  }

  replace(node: Node, text: string): void {
    this.patches.push({ end: node.getEnd(), start: node.getStart(this.file), text });
  }

  written(observer: string | undefined): string {
    let source = this.source;
    let boundary = source.length;
    for (const patch of [...this.patches].sort((a, b) => b.start - a.start)) {
      if (patch.end > boundary) throw new SetupError(`${this.path}: overlapping instrumentation`);
      source = source.slice(0, patch.start) + patch.text + source.slice(patch.end);
      boundary = patch.start;
    }
    return observer === undefined ? source : `import * as ${OBSERVER} from ${JSON.stringify(observer)};\n${source}`;
  }
}

/** Patches the seams of `source` where it is one of `SEAM_MODULES`, and adds the form names it
 * holds to `formNames`; true where the patched copy reports to the observer. */
function instrument(source: CopySource, formNames: string[]): boolean {
  if (source.nodes().some((node) => source.ts.isIdentifier(node) && node.text === OBSERVER)) {
    throw new SetupError(`${source.path}: the observer name is already used`);
  }
  const literals = (node: Node): string[] =>
    source.ts.isStringLiteral(node)
      ? [node.text]
      : source.ts.isConditionalExpression(node)
        ? [...literals(node.whenTrue), ...literals(node.whenFalse)]
        : [];
  const names = (fn: FunctionDeclaration): string[] =>
    source.nodes(fn.body).flatMap((node) =>
      source.ts.isPropertyAssignment(node) && node.name.getText(source.file) === "name" ? literals(node.initializer) : []
    );
  const base = basename(source.path);
  if (base === EMPTY) {
    const empty = source.fn("emptyItemPlan", 5);
    source.markReturn(source.seam(empty, 'if (found.after.length > 0) return "unchanged";', "X2 parent blocks"), 'note("X2")');
    const liftGuard = source.seam(empty, [
      'if (parent === undefined || parent.indent === current.indent) return "unchanged";',
      'if (lift === "unchanged") return "unchanged";',
    ], "inherited unnamed guard");
    const extracted = source.signature(liftGuard.getText(source.file)) === source.signature('if (lift === "unchanged") return "unchanged";');
    if (extracted) source.seam(empty, "const lift = itemLiftPlan(text, found);", "extracted lift plan");
    source.markReturn(liftGuard, extracted
      ? 'note("unlisted", { guard: "itemLiftPlan returned unchanged" })'
      : 'note("unlisted", { guard: parent === undefined ? "unreadable parent marker" : "no-column-change lift" })');
    return true;
  }
  if (base === KEY) {
    const key = source.fn("listNewlineEdit", 3);
    source.seam(key, "const plan = newlinePlan(text, caret);", "real planner");
    source.markReturn(source.seam(key, "if (plan === undefined) return undefined;", "browser-owned"), 'note("browser-owned")');
    source.seam(key, 'if (plan === "unchanged") return { caret, end: caret, start: caret, text: "" };', "unchanged output");
    source.seam(key, "return checkedNewline(text, plan, caret);", "checked output");
    return true;
  }
  if (base === FORMS) {
    formNames.push(...names(source.fn("blankForms", 2)));
    return false;
  }
  // A person's press after typing finds no reading of its text kept, so the copy forgets what it
  // keeps between presses before each press (`forget`) and counts its reads from none.
  if (base === BOX_READING) {
    const kept = [
      source.statement("const readings = new Map<string, Reading>();", "kept readings"),
      source.statement("let lastChainLines: ReadonlyMap<string, boolean> = new Map();", "last chain lines"),
    ];
    source.after(kept[0].getEnd() > kept[1].getEnd() ? kept[0] : kept[1], `\n${OBSERVER}.kept(() => {\n  readings.clear();\n  lastChainLines = new Map();\n});`);
    return true;
  }
  if (base === BYTES) {
    const words = source.statement(
      "let lastWords: | { readonly text: string; readonly from: number; readonly to: number; readonly bytes: readonly WordByte[]; } | undefined;",
      "last cut words"
    );
    source.after(words, `\n${OBSERVER}.kept(() => {\n  lastWords = undefined;\n});`);
    return true;
  }
  // The check reads every mark put back that the pairing arithmetic (`mayReadAlike`) does not read
  // otherwise in one GFM read (`readsAlikeTogether`), or one read each where that read has no
  // paragraph to put them in; each mark the arithmetic reads alike that GFM reads otherwise is an
  // error of the arithmetic.
  if (base === RUNS) {
    const pairing = source.fn("mayReadAlike", 5);
    source.enter(pairing.body!, "pairing()");
    const alike = source.seam(pairing, `if (now !== undefined && readsSameCells(before, cellsRead(chars, now, after), changed)) {
      alike.add(mark);
    }`, "the pairing reads a mark put back alike") as IfStatement;
    source.enter(alike.thenStatement as Block, "pairedAlike(mark)");
    const together = source.fn("readsAlikeTogether", 3);
    const some = source.call(together.body!, "starts.some", "the judgment of each mark put back");
    const judge = some.arguments[0];
    if (some.arguments.length !== 1 || !source.ts.isArrowFunction(judge) || judge.parameters.map((each) => each.getText(source.file)).join(", ") !== "start, index") {
      throw new SetupError(`${source.path}: readsAlikeTogether: the judgment of each mark put back takes other than one (start, index) callback`);
    }
    source.replace(judge, `${OBSERVER}.eachTogether(${judge.getText(source.file)})`);
    const needed = source.fn("changesNeeded", 3);
    source.seam(needed, "const confirmed = [...backs].filter(([mark]) => unsure === undefined || unsure.has(mark));", "the marks put back to read");
    const read = source.expression(needed, "readsAlikeTogether(written, at, runs, confirmed.map(([, back]) => back))", "the one read of the marks put back");
    source.replace(read, `${OBSERVER}.judgeTogether(written, confirmed, () => ${read.getText(source.file)})`);
    const alone = source.seam(needed, `for (const [, back] of confirmed) {
      const own = written
        .split("")
        .map((char, offset) => (back.has(offset) ? otherDelimiter(char) : char))
        .join("");
      if (readsAlike(own)) return false;
    }`, "the read of each mark put back alone");
    const each = source.seam(needed, "if (readsAlike(own)) return false;", "the read of a mark put back alone") as IfStatement;
    if (each.getStart(source.file) < alone.getStart(source.file) || each.getEnd() > alone.getEnd()) {
      throw new SetupError(`${source.path}: changesNeeded: the read of a mark put back alone stands outside its loop`);
    }
    source.replace(each.expression, `${OBSERVER}.confirmAlone(back, own, ${each.expression.getText(source.file)})`);
    return true;
  }
  // The key puts the openers of the item's paragraph lines in at once where one GFM read of them
  // agrees with its rule (`batchedOpeningEscapes`), and judges them one after another where that
  // read disagrees, a failure, or has nothing to judge by, which is no failure.
  if (base === ESCAPES) {
    const batched = source.fn("batchedOpeningEscapes", 8);
    source.enter(batched.body!, "openingBatch()");
    source.markReturn(source.seam(batched, "if (takes !== chosen.has(plain.words)) return undefined;", "the read disagrees"), "openingsDisagree()");
    const escapes = source.fn("paragraphOpeningEscapes", 1);
    const order = source.seam(escapes, `return (
      batchedOpeningEscapes(text, context, tagAt, edits, caret) ??
      sequentialOpeningEscapes(text, context, tagAt, edits, caret)
    );`, "the openers one after another where the batch gives none");
    const sequential = source.call(order, "sequentialOpeningEscapes", "the openers one after another");
    source.replace(sequential, `${OBSERVER}.openingsAlone(() => ${sequential.getText(source.file)})`);
    return true;
  }
  if (base !== INTENT) return false;
  const checked = source.fn("checkedNewline", 4);
  source.seam(checked, "const { intent } = plan;", "before-derived intent");
  source.enter(checked.body!, "intent(plan.intent)");
  formNames.push(...names(checked));
  source.one(
    source.nodes(checked.body).filter((node) => source.ts.isTemplateExpression(node) && node.head.text === OWN_LINE),
    "checkedNewline: the own-line blank-line form names"
  );
  const afterOpenHtml = source.seam(
    checked,
    `if (opening !== undefined) {
      judgedAsClosed(text, plan, caret, opening);
      return { caret, end: caret, start: caret, text: "" };
    }`,
    "empty item after an open HTML block"
  );
  // The key judges such a plan by calling itself on a copy of the text with the block closed, so
  // that call's paths are the closed control's: they are kept out of this press's trace.
  source.replace(
    source.seam(checked, "judgedAsClosed(text, plan, caret, opening);", "the judgment with the block closed"),
    `${OBSERVER}.quiet(() => judgedAsClosed(text, plan, caret, opening));`
  );
  source.markReturn(afterOpenHtml, 'note("X1")');
  source.markReturn(
    source.seam(
      checked,
      `if (failure === undefined) {
        const joined = joinEdits(text, made[0].start, made[made.length - 1].end, made);
        return { caret: left, end: joined.end, start: joined.start, text: joined.replacement };
      }`,
      "first passing named form"
    ),
    "form(name, failed)"
  );
  source.seam(checked, `if (refusal(intent, sublistSplit, failed, plain, first.raw, empties) !== undefined) {
    return { caret, end: caret, start: caret, text: "" };
  }`, "named refusal output");
  const refusal = source.fn("refusal", 7);
  // A plan that misplaces a block takes no refusal but a removal's held code: the key throws
  // `unlisted`'s error, whose own observation then names this guard.
  source.seam(refusal, "const heldCode = empties.some((at) => at !== undefined && holdsCodeOpen(plain, raw, at));", "held code");
  source.markReturn(source.seam(refusal, `if (failed.some(({ failure }) => failure.misplaced) && !(intent.kind === "remove" && heldCode)) {
    return undefined;
  }`, "misplaced plan"), 'guard("misplaced plan", failed)');
  for (const [guard, path] of [
    ['if (failed.some(({ failure }) => failure.check === 4)) return "typedWord";', "X3"],
    ['if (heldCode) return "heldCode";', "X4"],
    ['if (failed.every(({ failure }) => failure.keptTabBox)) return "keptTabBox";', R2_KEPT_BYTES],
    ['if (emptyOrBare && failed.every(({ failure }) => failure.later)) return "laterBlock";', "X1"],
    [
      `if (
        sublistSplit &&
        failed.every(({ failure }) => failure.later || failure.check <= 2) &&
        failed.some(({ failure }) => failure.later)
      ) {
        return "laterBlock";
      }`,
      "X1",
    ],
  ]) {
    source.markReturn(source.seam(refusal, guard, path), `note(${JSON.stringify(path)}, failed)`);
  }
  source.last(refusal, "return undefined;", "no named refusal");
  const unlisted = source.fn("unlisted", 1);
  source.seam(unlisted, "const report = JSON.stringify({ caret, failures, intent, text });", "unlisted failure payload");
  source.enter(unlisted.body!, 'note("unlisted", { intent, failures })');
  return true;
}

interface Trace {
  readonly intent?: unknown;
  readonly events: readonly { readonly path: string; readonly details?: unknown }[];
}

/** What a copied press's batched reads did: the marks put back that the pairing arithmetic reads
 *  alike and GFM read (`confirmReads`), each of them that GFM reads otherwise, with the text the
 *  mark put back writes (`confirmDisagreements`, errors of the arithmetic), the reads of the marks
 *  put back that gave no answer, so each was read alone (`respellingBatchFallbacks`), and the
 *  openers of paragraph lines judged one after another where one read of them disagreed with the
 *  rule (`escapeFallbacks`, failures) or had nothing to judge by (`escapeBatchNotApplicable`). */
interface Checks {
  readonly confirmReads: number;
  readonly confirmDisagreements: readonly { readonly mark: number; readonly own: string }[];
  readonly respellingBatchFallbacks: number;
  readonly escapeFallbacks: number;
  readonly escapeBatchNotApplicable: number;
}

// A guard that returns no refusal is no terminal path of its own: it names itself in the next
// observation, the throw's `unlisted`. The batched reads of a press are its own, whichever trace
// is current.
const OBSERVER_SOURCE = `
let trace: { intent?: unknown; events: { path: string; details?: unknown }[] } = { events: [] };
let pending: { guard: string; guarded: unknown } | undefined;
let paired = new Set<number>();
let together: { written: string; marks: number[]; backs: Set<number>[] } | undefined;
let disagreed = false;
const fresh = () => ({ confirmReads: 0, confirmDisagreements: [] as { mark: number; own: string }[], respellingBatchFallbacks: 0, escapeFallbacks: 0, escapeBatchNotApplicable: 0 });
let checks = fresh();
const keeps: (() => void)[] = [];
export function reset() { trace = { events: [] }; pending = undefined; paired = new Set(); together = undefined; checks = fresh(); }
export function take() { return trace; }
export function checked() { return checks; }
export function kept(clear: () => void) { keeps.push(clear); }
export function forget() { for (const clear of keeps) clear(); }
export function pairing() { paired = new Set(); }
export function pairedAlike(mark: number) { paired.add(mark); }
function confirm(mark: number, alike: boolean, own: () => string) {
  if (!paired.has(mark)) return;
  checks.confirmReads++;
  if (!alike) checks.confirmDisagreements.push({ mark, own: own() });
}
export function judgeTogether<T>(written: string, confirmed: [number, Set<number>][], read: () => T): T {
  together = { backs: confirmed.map(([, back]) => back), marks: confirmed.map(([mark]) => mark), written };
  const answer = read();
  if (answer === undefined) checks.respellingBatchFallbacks++;
  return answer;
}
export function eachTogether(judge: (start: number, index: number) => boolean) {
  return (start: number, index: number) => {
    const alike = judge(start, index);
    const { backs, marks, written } = together!;
    confirm(marks[index], alike, () => written.replace(/[*_]/g, (char, offset) => (backs[index].has(offset) ? (char === "*" ? "_" : "*") : char)));
    return alike;
  };
}
export function confirmAlone(back: Set<number>, own: string, alike: boolean) {
  confirm(together!.marks[together!.backs.indexOf(back)], alike, () => own);
  return alike;
}
export function openingBatch() { disagreed = false; }
export function openingsDisagree() { disagreed = true; }
export function openingsAlone<T>(run: () => T): T {
  if (disagreed) checks.escapeFallbacks++;
  else checks.escapeBatchNotApplicable++;
  return run();
}
export function intent(value: unknown) { trace.intent = value; }
export function guard(name: string, guarded: unknown) { pending = { guard: name, guarded }; }
export function note(path: string, details?: unknown) {
  trace.events.push({ path, details: pending === undefined ? details : { ...(details as object), ...pending } });
  pending = undefined;
}
export function quiet<T>(run: () => T): T {
  const saved = trace;
  const held = pending;
  trace = { events: [] };
  try {
    return run();
  } finally {
    trace = saved;
    pending = held;
  }
}
export function form(name: string, failed: unknown) {
  const paths: Record<string, string> = ${JSON.stringify(FORM_PATHS)};
  const own = ${JSON.stringify(OWN_LINE)};
  note(paths[name.startsWith(own) ? name.slice(own.length) : name] ?? "unlisted", { failed, name });
}
`;

interface Edit {
  readonly start: number;
  readonly end: number;
  readonly text: string;
  readonly caret: number;
}
type Key = (text: string, caret: number) => Edit | undefined;
type Outcome =
  | { readonly kind: "browser-owned"; readonly text: string; readonly caret: number }
  | { readonly kind: "unchanged" | "edited"; readonly edit: Edit; readonly text: string; readonly caret: number }
  | { readonly kind: "throw"; readonly error: ErrorReport };

interface CaseEvidence {
  readonly caseId: number;
  readonly from: CaseSpec["from"];
  readonly scope: CaseSpec["scope"];
  readonly text: string;
  readonly textId: string;
  readonly actual: Outcome;
  readonly caret: number;
  readonly copied: Outcome;
  readonly trace: Trace;
}

interface SetUnlisted {
  readonly textId: string;
  readonly text: string;
  readonly caret: number | null;
  readonly reasons: readonly string[];
  readonly actual: Outcome;
  readonly copied: Outcome;
  readonly trace: Trace | null;
}

/** An Enter row whose press passed a bound (presses.ts): no outcome of either key, no trace; the
 *  press child's one GFM read of the text before its presses, and the bounds it set. */
interface SetOverrun {
  readonly class: Overrun;
  readonly caseId: number;
  readonly textId: string;
  readonly text: string;
  readonly caret: number;
  readonly key: "Enter";
  readonly read: TimeAndMemory;
  readonly bound: TimeAndMemory;
}

/** An Enter row whose copied press made more than `READS_PER_PRESS` whole-text GFM reads, and
 *  where it made each, the key's own calls that led to it (`readSite`). */
interface OverRead {
  readonly caseId: number;
  readonly textId: string;
  readonly text: string;
  readonly caret: number;
  readonly key: "Enter";
  readonly reads: number;
  readonly sites: readonly string[];
}

/** A mark put back that the pairing arithmetic of an Enter row's copied press reads alike and
 *  GFM reads otherwise (`Checks`): the mark, by the check's number for it, and the text with it put
 *  back. */
interface Disagreement {
  readonly caseId: number;
  readonly textId: string;
  readonly text: string;
  readonly caret: number;
  readonly key: "Enter";
  readonly mark: number;
  readonly own: string;
}

/** An Enter row and how many times its copied press did one of the things `Checks` counts; the
 *  text is in the output's `texts`. */
interface PressCount {
  readonly caseId: number;
  readonly textId: string;
  readonly caret: number;
  readonly key: "Enter";
  readonly count: number;
}

/** One census press: both keys' outcomes, the copy's trace, its whole-text GFM reads
 *  (`wholeReads`), where it made each where they pass `READS_PER_PRESS`, and what its batched
 *  reads did (`Checks`). */
interface CensusPressed {
  readonly actual: Outcome;
  readonly copied: Outcome;
  readonly trace: Trace;
  readonly reads: number;
  readonly sites?: readonly string[];
  readonly checks: Checks;
}

/** The modules the press child imports, the checkout's GFM parser it reads each text with, and
 *  the hang control's press (hang-key.ts). */
interface CensusChild {
  readonly real: string;
  readonly shadow: string;
  readonly observer: string;
  readonly parser: { readonly fromMarkdown: string; readonly gfm: string; readonly gfmTree: string };
  readonly hang?: { readonly text: string; readonly caret: number };
}

function invoke(key: Key, text: string, caret: number): Outcome {
  try {
    const result = key(text, caret);
    if (result === undefined) return { caret: caret + 1, kind: "browser-owned", text: `${text.slice(0, caret)}\n${text.slice(caret)}` };
    const edit = { caret: result.caret, end: result.end, start: result.start, text: result.text };
    return {
      caret: edit.caret,
      edit,
      kind: edit.start === edit.end && edit.text === "" && edit.caret === caret ? "unchanged" : "edited",
      text: text.slice(0, edit.start) + edit.text + text.slice(edit.end),
    };
  } catch (error) {
    return { error: errorOf(error), kind: "throw" };
  }
}

/** The innermost of the copied key's calls in `stack`, a read's, as `function (module) < caller
 *  (module) < …`: the copy's line numbers are its patched source's, so they are left out. */
function readSite(stack: string, copy: string): string {
  const calls = stack.split("\n").flatMap((line) => {
    const frame = /^\s*at (?:(.+?) \()?(.+?):\d+:\d+\)?$/.exec(line);
    return frame === null || dirname(frame[2]) !== copy ? [] : [`${frame[1] ?? "<anonymous>"} (${basename(frame[2])})`];
  });
  return calls.slice(0, 6).join(" < ");
}

/** The census's press, made in its press child: the real key, then the copied key, traced and its
 *  whole-text reads counted, with nothing it kept from the press before (`forget`). A press over
 *  `READS_PER_PRESS` is made once more so, which reads the same, to find where it made each read. */
async function censusPress({ hang, observer: observerPath, real: realPath, shadow: shadowPath }: CensusChild) {
  const real: { listNewlineEdit: Key } = await import(realPath);
  const shadow: { listNewlineEdit: Key } = await import(shadowPath);
  const observer: { reset(): void; forget(): void; take(): Trace; checked(): Checks } = await import(observerPath);
  const key = hang === undefined ? real.listNewlineEdit : hangingKey(real.listNewlineEdit, hang.text, hang.caret);
  return (text: string, caret: number): CensusPressed => {
    const actual = invoke(key, text, caret);
    observer.reset();
    observer.forget();
    let reads = 0;
    const copied = wholeReads(text, () => invoke(shadow.listNewlineEdit, text, caret), (counted) => {
      reads = counted;
    });
    const pressed = { actual, checks: observer.checked(), copied, reads, trace: observer.take() };
    if (reads <= READS_PER_PRESS) return pressed;
    observer.reset();
    observer.forget();
    const stacks = wholeReadStacks(text, () => invoke(shadow.listNewlineEdit, text, caret));
    return { ...pressed, sites: stacks.map((stack) => readSite(stack, dirname(shadowPath))) };
  };
}

/** One whole-text GFM read in the census's press child, with the parser the census reads with. */
async function censusRead({ fromMarkdown: parserPath, gfm: gfmPath, gfmTree: gfmTreePath }: CensusChild["parser"]) {
  const { fromMarkdown } = await import(parserPath);
  const { gfm } = await import(gfmPath);
  const { gfmFromMarkdown } = await import(gfmTreePath);
  return (text: string): unknown => fromMarkdown(text, { extensions: [gfm()], mdastExtensions: [gfmFromMarkdown()] });
}

/** How many presses `presses` holds, and how many times they did what it counts in all. */
function total(presses: readonly PressCount[]): { readonly presses: number; readonly times: number } {
  return { presses: presses.length, times: presses.reduce((sum, { count }) => sum + count, 0) };
}

/** A throw message keeps its fixed prefix: the key's unlisted report appends a JSON case after it. */
function outcomeKey(outcome: Outcome): string {
  if (outcome.kind !== "throw") return outcome.kind;
  const message = outcome.error.message.split("\n")[0].split("{")[0].replace(/[0-9]+/g, "#").trim().slice(0, 160);
  return `${outcome.error.name}: ${message}`;
}

async function census(args: Args) {
  const filter = args.texts === undefined ? undefined : new RegExp(args.texts);
  const partial = filter !== undefined || args.ids !== undefined || (args.slice !== undefined && args.slice.count > 1);
  const temporary = process.env.TMPDIR;
  if (temporary === undefined || !isAbsolute(temporary)) throw new SetupError("TMPDIR must name an absolute scratch directory");
  const conversation = join(args.root, CONVERSATION);
  const tests = join(args.root, "packages/dispatch/web/src/__tests__");
  // The selected checkout, not the tools checkout, supplies the installed compiler and parsers.
  const compilerPath = Bun.resolveSync("typescript", args.root);
  const ts: Compiler = await import(compilerPath);
  const parserPath = Bun.resolveSync("mdast-util-from-markdown", tests);
  const { fromMarkdown } = await import(parserPath);
  const gfmPath = Bun.resolveSync("micromark-extension-gfm", tests);
  const gfmTreePath = Bun.resolveSync("mdast-util-gfm", tests);
  const { gfm } = await import(gfmPath);
  const { gfmFromMarkdown } = await import(gfmTreePath);
  const characterPath = Bun.resolveSync("decode-named-character-reference", dirname(parserPath));
  const { decodeNamedCharacterReference } = await import(characterPath);
  const copy = mkdtempSync(join(temporary, "reader-steps-"));
  const originals = new Map<string, string>();
  const sources: { path: string; originalSha256: string; copySha256: string; seams: CopySource["seams"] }[] = [];
  const dependencies = new Map<string, { path: string; sha256: string }>();
  const observerPath = join(copy, "observer.ts");
  const formNames: string[] = [];
  let presses: PressChild<number, CensusPressed> | undefined;
  try {
    writeFileSync(observerPath, OBSERVER_SOURCE);
    const copyModule = (path: string): string => {
      const target = join(copy, basename(path));
      if (originals.has(path)) return target;
      if (dirname(path) !== conversation || !path.endsWith(".ts")) throw new SetupError(`a copied helper has an unsupported local dependency: ${path}`);
      const text = readFileSync(path, "utf8");
      originals.set(path, text);
      const source = new CopySource(ts, path, text);
      const observed = instrument(source, formNames);
      for (const node of source.nodes()) {
        if (
          (ts.isCallExpression(node) && (node.expression.kind === ts.SyntaxKind.ImportKeyword || (ts.isIdentifier(node.expression) && node.expression.text === "require"))) ||
          ts.isImportEqualsDeclaration(node) || ts.isMetaProperty(node)
        ) throw new SetupError(`${path}: a non-static module reference cannot be copied faithfully`);
        if (!ts.isImportDeclaration(node) && !ts.isExportDeclaration(node)) continue;
        const specifier = node.moduleSpecifier;
        if (specifier === undefined || !ts.isStringLiteral(specifier)) continue;
        if ((ts.isImportDeclaration(node) && node.importClause?.isTypeOnly) || (ts.isExportDeclaration(node) && node.isTypeOnly)) continue;
        const dependency = Bun.resolveSync(specifier.text, dirname(path));
        const resolved = specifier.text.startsWith(".") ? copyModule(dependency) : dependency;
        if (!specifier.text.startsWith(".") && !dependencies.has(dependency)) {
          dependencies.set(dependency, { path: dependency, sha256: sha256(readFileSync(dependency, "utf8")) });
        }
        source.replace(specifier, JSON.stringify(resolved));
      }
      const written = source.written(observed ? observerPath : undefined);
      writeFileSync(target, written);
      sources.push({ copySha256: sha256(written), originalSha256: sha256(text), path, seams: source.seams });
      return target;
    };
    const shadowPath = copyModule(join(conversation, KEY));
    const unreached = SEAM_MODULES.filter((name) => !originals.has(join(conversation, name)));
    if (unreached.length > 0) throw new SetupError(`the copied key does not import the modules that hold seams: ${JSON.stringify(unreached)}`);
    if (JSON.stringify([...formNames].sort()) !== JSON.stringify(Object.keys(FORM_PATHS).sort())) {
      throw new SetupError(`checkedNewline and blankForms: form names changed: ${JSON.stringify(formNames)}`);
    }
    const changedSources = () => [...originals].filter(([path, text]) => readFileSync(path, "utf8") !== text).map(([path]) => path);
    const beforeImport = changedSources();
    if (beforeImport.length > 0) throw new SetupError(`helper source changed during copying: ${JSON.stringify(beforeImport)}`);
    // Loading the real helper installs the checkout's parser nesting bound before case generation;
    // the press child loads it again to press it.
    await import(join(conversation, KEY));
    const parse = (text: string) => fromMarkdown(text, { extensions: [gfm()], mdastExtensions: [gfmFromMarkdown()] });
    const coverageErrors: string[] = [];
    let generated: readonly { readonly id: string; readonly text: string }[];
    let set: { readonly plans: TextPlan[]; readonly total: number };
    let corpus: Record<string, unknown> | undefined;
    let sourcesOf: ReadonlyMap<string, readonly string[]> | undefined;
    if (args.set === "1") {
      const frozen = frozenSet();
      generated = frozen.corpus.texts;
      set = { plans: frozenPlans(frozen.corpus.texts), total: frozen.corpus.sizes.carets };
      sourcesOf = new Map(frozen.corpus.texts.map(({ id, sources }) => [id, sources.map(({ path }) => path)]));
      corpus = {
        definition: frozen.corpus.definition, normalized: frozen.corpus.normalized, path: frozen.path, sha256: frozen.sha256, sizes: frozen.corpus.sizes,
        sources: frozen.corpus.sources, textsSha256: frozen.corpus.textsSha256,
      };
    } else if (args.set === "2") {
      const sampled = sampledSet(ts, generateTexts(), parse);
      generated = sampled.texts;
      set = sampled;
      coverageErrors.push(...sampled.errors.map((each) => `list item lines could not be read: ${JSON.stringify(each)}`));
      corpus = {
        audit: sampled.source, definition: SAMPLED_LINES, entries: sampled.entries, lines: sampled.lines, normalized: sampled.normalized,
        repeats: Object.fromEntries(sampled.repeats), reviewer: sampled.reviewer, texts: sampled.plans.length,
      };
    } else {
      generated = generateTexts();
      set = planSet((text) => itemPlaces(text, parse(text), (name) => decodeNamedCharacterReference(name) !== false));
    }
    let chosen: { readonly path: string; readonly sha256: string; readonly count: number } | undefined;
    let wanted: ReadonlySet<string> | undefined;
    if (args.ids !== undefined) {
      const bytes = readFileSync(args.ids);
      const ids: unknown = JSON.parse(bytes.toString("utf8"));
      if (!Array.isArray(ids) || ids.length === 0 || !ids.every((id) => typeof id === "string")) throw new SetupError(`--ids ${args.ids} is no JSON array of text ids`);
      wanted = new Set(ids);
      if (wanted.size !== ids.length) throw new SetupError(`--ids ${args.ids} names an id more than once`);
      const known = new Set(set.plans.map(({ spec }) => spec.id));
      const unknown = ids.filter((id) => !known.has(id));
      if (unknown.length > 0) throw new SetupError(`--ids ${args.ids} names ${unknown.length} ids outside set ${args.set}, first ${JSON.stringify(unknown.slice(0, 5))}`);
      chosen = { count: ids.length, path: args.ids, sha256: sha256(bytes) };
    }
    const selected = args.slice !== undefined ? slicePlans(set.plans, args.slice) : set.plans.filter(({ spec }) => wanted !== undefined ? wanted.has(spec.id) :
      filter === undefined || filter.test(spec.id) || (sourcesOf?.get(spec.id) ?? []).some((path) => filter.test(path)));
    if (selected.length === 0 && args.slice !== undefined) throw new SetupError(`--slice ${args.slice.index}/${args.slice.count} holds none of the census's ${set.plans.length} texts`);
    if (selected.length === 0) throw new SetupError(`--texts matches no ${args.set === undefined ? "generated" : "census"} text: ${JSON.stringify(args.texts)}`);
    const enterRows = (plans: typeof set.plans) =>
      plans.reduce((count, plan) => count + plan.cases.filter((spec) => spec.key === "Enter").length, 0);
    const expected = { enterRows: enterRows(selected), texts: selected.length };
    if (expected.enterRows === 0) throw new SetupError(`the selected texts have no ${args.set === undefined ? "generated " : ""}Enter rows`);
    if (args.set === undefined) {
      coverageErrors.push(...pieceFamilyErrors(set.plans));
      if (generated.length !== set.plans.length || generated.some((spec, index) => JSON.stringify(spec) !== JSON.stringify(set.plans[index].spec))) {
        coverageErrors.push("planSet does not retain every generated text, in order, with its original specification");
      }
    } else if (generated.length !== set.plans.length || generated.some(({ id, text }, index) => set.plans[index].spec.id !== id || set.plans[index].spec.text !== text)) {
      coverageErrors.push("the census plans do not retain every input text, in order");
    }
    if (set.total !== set.plans.reduce((total, plan) => total + plan.cases.length, 0)) coverageErrors.push(args.set === undefined ? "planSet's total differs from its case rows" : "the census total differs from its case rows");
    const named = hangPressNamed((message) => {
      throw new SetupError(message);
    });
    let hang: CensusChild["hang"];
    if (named !== undefined) {
      const plan = selected.find(({ spec }) => spec.id === named.textId);
      if (plan === undefined || !plan.cases.some((spec) => spec.key === "Enter" && offsetOf(plan.items, spec.from) === named.caret)) {
        throw new SetupError(`HANG_PRESS ${named.textId}@${named.caret} names no Enter press of the selected texts`);
      }
      hang = { caret: named.caret, text: plan.spec.text };
    }
    const child: CensusChild = {
      hang, observer: observerPath, parser: { fromMarkdown: parserPath, gfm: gfmPath, gfmTree: gfmTreePath }, real: join(conversation, KEY), shadow: shadowPath,
    };
    presses = new PressChild([process.execPath, import.meta.path, PRESS_CHILD, JSON.stringify(child)], PRESS_MEBIBYTES);
    const counts = Object.fromEntries(PATHS.map((path) => [path, 0])) as Record<CensusPath, number>;
    const rows: { caseId: number; textId: string; caret: number | null; path: CensusPath | Overrun }[] = [];
    const textPaths: { textId: string; text: string; paths: string; carets?: number[] }[] = [];
    const unlisted: unknown[] = [];
    const facts: SetUnlisted[] = [];
    const errors: unknown[] = [];
    const shadowMismatches: CaseEvidence[] = [];
    const hangs: SetOverrun[] = [];
    const pressReads: number[] = [];
    const tooManyReads: OverRead[] = [];
    let confirmReads = 0;
    const confirmDisagreements: Disagreement[] = [];
    const respellingBatchFallbacks: PressCount[] = [];
    const escapeFallbacks: (PressCount & { readonly text: string })[] = [];
    const escapeBatchNotApplicable: PressCount[] = [];
    const processed = { enterRows: 0, realCalls: 0, shadowCalls: 0, texts: 0 };
    const inputs = createHash("sha256");
    for (const plan of selected) {
      let paths = "";
      const enter = plan.cases.filter((spec) => spec.key === "Enter").map((spec) => {
        try {
          return { caret: offsetOf(plan.items, spec.from), spec };
        } catch (error) {
          return { error, spec };
        }
      });
      const next = presses.presses(plan.spec.text, enter.flatMap((each) => ("error" in each ? [] : [each.caret])));
      for (const each of enter) {
        const { spec } = each;
        const input = { caseId: spec.id, from: spec.from, scope: spec.scope, text: plan.spec.text, textId: plan.spec.id };
        if ("error" in each) {
          const failure = { ...input, caret: null, error: errorOf(each.error) };
          errors.push(failure);
          unlisted.push(failure);
          facts.push({ actual: { error: failure.error, kind: "throw" }, caret: null, copied: { error: failure.error, kind: "throw" }, reasons: ["the census caret could not be read"], text: plan.spec.text, textId: plan.spec.id, trace: null });
          if (args.set === undefined) rows.push({ caret: null, caseId: spec.id, path: "unlisted", textId: plan.spec.id });
          else paths += PATH_CODES.unlisted;
          counts.unlisted++;
          processed.enterRows++;
          continue;
        }
        const { caret } = each;
        inputs.update(JSON.stringify([spec.id, plan.spec.id, plan.spec.text, caret]) + "\n");
        const pressed = await next();
        if (pressed.overrun !== undefined) {
          hangs.push({ bound: pressed.bound, caret, caseId: spec.id, class: pressed.overrun, key: "Enter", read: pressed.read, text: plan.spec.text, textId: plan.spec.id });
          if (args.set === undefined) rows.push({ caret, caseId: spec.id, path: pressed.overrun, textId: plan.spec.id });
          else paths += OVERRUN_CODES[pressed.overrun];
          processed.enterRows++;
          continue;
        }
        const { actual, checks, copied, reads, sites, trace } = pressed.result;
        const row = { caret, caseId: spec.id, key: "Enter" as const, text: plan.spec.text, textId: plan.spec.id };
        const counted = { caret, caseId: spec.id, key: "Enter" as const, textId: plan.spec.id };
        pressReads.push(reads);
        if (reads > READS_PER_PRESS) tooManyReads.push({ ...row, reads, sites: sites ?? [] });
        confirmReads += checks.confirmReads;
        for (const { mark, own } of checks.confirmDisagreements) confirmDisagreements.push({ ...row, mark, own });
        if (checks.respellingBatchFallbacks > 0) respellingBatchFallbacks.push({ ...counted, count: checks.respellingBatchFallbacks });
        if (checks.escapeFallbacks > 0) escapeFallbacks.push({ ...row, count: checks.escapeFallbacks });
        if (checks.escapeBatchNotApplicable > 0) escapeBatchNotApplicable.push({ ...counted, count: checks.escapeBatchNotApplicable });
        processed.realCalls++;
        processed.shadowCalls++;
        const reasons: string[] = [];
        const event = trace.events[0];
        let path: CensusPath = "unlisted";
        if (trace.events.length !== 1) reasons.push(`the copy recorded ${trace.events.length} terminal paths, expected one`);
        else if (!PATHS.includes(event.path as CensusPath)) reasons.push(`unknown copied path ${JSON.stringify(event.path)}`);
        else path = event.path as CensusPath;
        const expectedKind = path.startsWith("form") ? "edited" : path === "browser-owned" ? "browser-owned" : "unchanged";
        if (path === "unlisted") reasons.push("the copy reached an unlisted path");
        else if (copied.kind !== expectedKind) reasons.push(`${path} returned ${copied.kind}, expected ${expectedKind}`);
        const evidence: CaseEvidence = { ...input, actual, caret, copied, trace };
        if (actual.kind === "throw" || copied.kind === "throw") {
          errors.push(evidence);
          reasons.push("the real key or copied key threw");
        }
        if (JSON.stringify(actual) !== JSON.stringify(copied)) shadowMismatches.push(evidence);
        if (reasons.length > 0) {
          path = "unlisted";
          unlisted.push({ ...evidence, reasons });
          facts.push({ actual, caret, copied, reasons, text: plan.spec.text, textId: plan.spec.id, trace });
        }
        if (args.set === undefined) rows.push({ caret, caseId: spec.id, path, textId: plan.spec.id });
        else paths += PATH_CODES[path];
        counts[path]++;
        processed.enterRows++;
      }
      if (args.set !== undefined) {
        textPaths.push({ ...(args.set === "2" ? { carets: plan.cases.map((spec) => offsetOf(plan.items, spec.from)) } : {}), paths, text: plan.spec.text, textId: plan.spec.id });
      }
      processed.texts++;
    }
    // A press over a bound was made: it fails as `hangs`, not as a gap in coverage.
    if (processed.texts !== expected.texts || processed.enterRows !== expected.enterRows ||
        processed.realCalls + hangs.length !== expected.enterRows || processed.shadowCalls + hangs.length !== expected.enterRows) {
      coverageErrors.push("not every selected generated Enter was invoked on both keys");
    }
    const changed = changedSources();
    if (changed.length > 0) coverageErrors.push(`helper source changed during the census: ${JSON.stringify(changed)}`);
    const failures = [
      ...(coverageErrors.length > 0 ? ["coverage"] : []),
      ...(errors.length > 0 ? ["errors"] : []),
      ...(unlisted.length > 0 ? ["unlisted"] : []),
      ...(shadowMismatches.length > 0 ? ["shadow-mismatch"] : []),
      ...(hangs.length > 0 ? ["hangs"] : []),
      ...(tooManyReads.length > 0 ? ["too-many-reads"] : []),
      ...(confirmDisagreements.length > 0 ? ["confirm-disagreements"] : []),
      ...(escapeFallbacks.length > 0 ? ["escape-fallbacks"] : []),
    ];
    const reads = { bound: READS_PER_PRESS, ...readTally(pressReads) };
    const batched = { confirmDisagreements, confirmReads, escapeBatchNotApplicable, escapeFallbacks, respellingBatchFallbacks };
    const coverage = {
      all: { enterRows: enterRows(set.plans), texts: generated.length },
      errors: coverageErrors,
      expected,
      omitted: { enterRows: enterRows(set.plans) - expected.enterRows, texts: generated.length - expected.texts },
      processed,
      processedInputsSha256: inputs.digest("hex"),
      unseenPaths: PATHS.filter((path) => path !== "unlisted" && counts[path] === 0),
    };
    const provenance = {
      bun: Bun.version,
      compiler: { path: compilerPath, version: ts.version },
      dependencies: [...dependencies.values()],
      generator: GENERATORS[args.set ?? "generated"].map((name) => ({ path: join(import.meta.dir, name), sha256: sha256(readFileSync(join(import.meta.dir, name))) })),
      inputProtocol: args.set === undefined ? "planSet/itemPlaces; every Enter, including duplicate offsets; offsetOf without remapping" : corpus!.definition,
      lockfile: { path: join(args.root, "bun.lock"), sha256: sha256(readFileSync(join(args.root, "bun.lock"), "utf8")) },
      observerSha256: sha256(OBSERVER_SOURCE),
      parser: { characters: characterPath, fromMarkdown: parserPath, gfm: gfmPath, gfmTree: gfmTreePath },
      root: args.root,
      sources,
      tool: { path: import.meta.path, sha256: sha256(readFileSync(import.meta.path, "utf8")) },
    };
    const verdict = failures.length > 0 ? "FAIL" : partial ? "PARTIAL" : "PASS";
    if (args.set !== undefined) {
      const groups = new Map<string, { count: number; texts: Set<string>; example: SetUnlisted }>();
      const bySource = new Map<string, { carets: number; texts: Set<string> }>();
      for (const fact of facts) {
        const events = fact.trace?.events ?? [];
        const guard = events.flatMap(({ details }) =>
          typeof details === "object" && details !== null && "guard" in details && typeof details.guard === "string" ? [details.guard] : []);
        const key = [fact.reasons.join("; "), `trace ${events.map(({ path }) => path).join(",") || "none"}${guard.length > 0 ? ` (${guard.join(",")})` : ""}`,
          `real ${outcomeKey(fact.actual)}`, `copy ${outcomeKey(fact.copied)}`].join(" | ");
        const group = groups.get(key) ?? { count: 0, example: fact, texts: new Set<string>() };
        group.count++;
        group.texts.add(fact.textId);
        groups.set(key, group);
        for (const source of sourcesOf?.get(fact.textId) ?? [fact.textId.slice(0, fact.textId.indexOf("/"))]) {
          const each = bySource.get(source) ?? { carets: 0, texts: new Set<string>() };
          each.carets++;
          each.texts.add(fact.textId);
          bySource.set(source, each);
        }
      }
      return {
        ...batched,
        corpus,
        counts: { enter: processed.enterRows, ...counts },
        coverage,
        errors,
        failures,
        filter: args.texts ?? null,
        ...(hangs.length > 0 ? { hangs } : {}),
        idSums: { all: idSum(set.plans.map(({ spec }) => spec.id)), selected: idSum(selected.map(({ spec }) => spec.id)) },
        ids: chosen ?? null,
        mode: partial ? "PARTIAL" : "FULL",
        pathCodes: PATH_CODES,
        provenance,
        reads,
        schema: `newline-key-census-set${args.set}-v192` as const,
        shadowMismatches,
        slice: args.slice ?? null,
        texts: textPaths,
        tooManyReads,
        unlisted: facts,
        unlistedBySource: Object.fromEntries([...bySource].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)).map(([source, { carets, texts }]) => [source, { carets, texts: texts.size }])),
        unlistedGroups: [...groups].sort(([, a], [, b]) => b.count - a.count).map(([key, { count, example, texts }]) => ({ count, example, key, texts: texts.size })),
        verdict,
      };
    }
    return {
      ...batched,
      counts: { enter: processed.enterRows, ...counts },
      coverage,
      errors,
      failures,
      filter: args.texts ?? null,
      ...(hangs.length > 0 ? { hangs } : {}),
      mode: partial ? "PARTIAL" : "FULL",
      provenance,
      reads,
      rows,
      schema: "newline-path-census-v177" as const,
      shadowMismatches,
      texts: selected.map(({ spec }) => ({ text: spec.text, textId: spec.id })),
      tooManyReads,
      unlisted,
      verdict,
    };
  } finally {
    await presses?.close();
    rmSync(copy, { force: true, recursive: true });
  }
}

if (import.meta.main && process.argv[2] === PRESS_CHILD) {
  countWholeReads();
  const child: CensusChild = JSON.parse(process.argv[3]);
  await servePresses(await censusPress(child), await censusRead(child.parser));
} else if (import.meta.main) {
  let args: Args | undefined;
  try {
    args = parseArgs(process.argv.slice(2));
    const result = await census(args);
    if (args.out !== undefined) writeFileSync(args.out, `${JSON.stringify(result, null, 1)}\n`);
    console.log(`READER_STEPS ${JSON.stringify({
      confirmDisagreements: result.confirmDisagreements.length,
      confirmReads: result.confirmReads,
      counts: result.counts,
      coverage: result.coverage,
      errors: result.errors.length,
      failures: result.failures,
      ...(result.hangs === undefined ? {} : { bound: boundRule(PRESS_MEBIBYTES), hangs: result.hangs.length }),
      escapeBatchNotApplicable: total(result.escapeBatchNotApplicable),
      escapeFallbacks: total(result.escapeFallbacks),
      mode: result.mode,
      ...(result.schema !== "newline-path-census-v177" ?
        { idSums: result.idSums, ids: result.ids, set: args.set, slice: result.slice, unlistedGroups: result.unlistedGroups.length } : {}),
      reads: { distribution: result.reads.distribution, max: result.reads.max },
      respellingBatchFallbacks: total(result.respellingBatchFallbacks),
      shadowMismatches: result.shadowMismatches.length,
      tooManyReads: result.tooManyReads.length,
      unlisted: result.unlisted.length,
      verdict: result.verdict,
    })}`);
    for (const each of result.hangs ?? []) console.log(`READER_HANG ${JSON.stringify(each)}`);
    for (const each of result.tooManyReads) console.log(`READER_TOO_MANY_READS ${JSON.stringify(each)}`);
    for (const each of result.escapeFallbacks) console.log(`READER_ESCAPE_FALLBACK ${JSON.stringify(each)}`);
    for (const each of result.respellingBatchFallbacks) console.log(`READER_RESPELLING_BATCH_FALLBACK ${JSON.stringify(each)}`);
    for (const { caret, caseId, key, mark, text, textId } of result.confirmDisagreements) {
      console.log(`READER_CONFIRM_DISAGREEMENT ${JSON.stringify({ caret, caseId, key, mark, text, textId })}`);
    }
    if (result.schema !== "newline-path-census-v177") {
      // The complete evidence, traces included, is in the output file; the log keeps one line per case.
      for (const { count, example, key, texts } of result.unlistedGroups) {
        console.log(`READER_UNLISTED_GROUP ${JSON.stringify({ count, example: { caret: example.caret, text: example.text, textId: example.textId }, key, texts })}`);
      }
      for (const fact of result.unlisted) {
        console.log(`READER_UNLISTED ${JSON.stringify({ caret: fact.caret, copied: outcomeKey(fact.copied), real: outcomeKey(fact.actual), reasons: fact.reasons, text: fact.text, textId: fact.textId })}`);
      }
      for (const each of result.shadowMismatches) {
        console.log(`READER_SHADOW_MISMATCH ${JSON.stringify({ caret: each.caret, copied: each.copied, real: each.actual, text: each.text, textId: each.textId })}`);
      }
    } else {
      for (const each of result.unlisted) console.log(`READER_UNLISTED ${JSON.stringify(each)}`);
      for (const each of result.shadowMismatches) console.log(`READER_SHADOW_MISMATCH ${JSON.stringify(each)}`);
    }
    process.exitCode = result.verdict === "FAIL" ? 1 : result.verdict === "PARTIAL" ? 3 : 0;
  } catch (error) {
    const full = args?.texts === undefined && args?.ids === undefined && (args?.slice?.count ?? 1) === 1;
    const result = { error: errorOf(error), mode: full ? "FULL" : "PARTIAL", verdict: "SETUP_ERROR" };
    if (args?.out !== undefined) writeFileSync(args.out, `${JSON.stringify(result, null, 1)}\n`);
    console.error(`READER_STEPS ${JSON.stringify(result)}`);
    process.exitCode = 2;
  }
}
