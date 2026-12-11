// The task form's fixtures under the live editor's soft-break and table-alignment policies:
// the trees gen.ts records in testdata/task-form-live.json, beside pm_json, and their sources.
//
// The live editor reads a soft break as hardbreak{isInline: true}, drawn as a space, where the
// headless engine reads a space. MAIN's raw tree ties to pm_json (tiesToPmJson) after only replacing
// each such hard break by one space and joining texts with the same marks. Every other field is
// exact. testdata/task-form-live-main.json keeps that raw capture unchanged.
//
// The current live-policy tree is derived through withNullAlignmentsAsNone: a table cell or
// header whose alignment is null holds "none"; explicit left/center/right and every other field
// stay exact. The live editor adopted this policy in https://github.com/cybermonklabs/legion/pull/8501
// (48cd1b3b8b52de45347581d332d277f31ba66537); the headless engine still reads null.
//
// A fixture whose reading this repository has not changed takes MAIN's raw tree before that
// derivation. A fixture whose reading the head corrects (CORRECTED) takes the head's live tree,
// which must tie to the head's pm_json with the same alignment rule applied to pm_json. MAIN's
// raw tree must not tie to that corrected pm_json. A refused fixture (REFUSED) keeps MAIN's refusal.
import { createHash } from "node:crypto";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type { LiveReading } from "../../../../../proof-editor/tests/live-paste.ts";

/** The commit of main whose live editor reads each fixture whose reading this repository has not
 *  changed. */
export const MAIN = "f6e969538d9747d457ad3cf40e39593b7e7e07c6";

/** The schema of testdata/task-form-live-main.json. */
export const MAIN_FILE_SCHEMA = "pmdoc/task-form-live-main/v1";

/** The one alignment rule applied to the live and paste expectations, not to the raw capture. */
export const LIVE_ALIGNMENT_POLICY = {
  rule: 'table_cell/table_header alignment null -> "none"; preserve explicit left/center/right and every other field',
  implementation: "packages/proof-editor/src/table-cell-alignment.ts#withNullAlignmentsAsNone",
  pull_request: "https://github.com/cybermonklabs/legion/pull/8501",
  commit: "48cd1b3b8b52de45347581d332d277f31ba66537",
  raw_capture: "task-form-live-main.json: existing pinned-main captures remain unchanged",
} as const;

/**
 * The fixtures whose reading the head corrects on purpose: a box that opens the paragraph right
 * after an empty list item stays that paragraph's text, as Go's reader reads it
 * (packages/proof-editor/src/task-check-outside-item.ts), where MAIN's parsers drop the box.
 */
const CORRECTED: ReadonlySet<string> = new Set([
  "task-after-empty-browser-code",
  "task-after-empty-browser-heading",
  "task-after-empty-browser-table",
  "task-after-empty-in-quote",
  "task-after-empty-ordered",
  "task-after-empty-second-item",
  "task-after-empty-tab",
  "task-after-empty-unchecked",
  "task-after-empty-upper",
  "task-after-empty-words",
  "task-emptied-browser",
]);

/** The live editor's refusal of a typed block it cannot create yet. */
const PLAN_ROLE = 'this editor cannot create typed block "plan_role" yet';

/** The fixtures the live editor refuses, each with its refusal: a plan_role block in a task, and
 *  the control that holds one outside any task, which shows the refusal is the block type's. */
const REFUSED: ReadonlyMap<string, string> = new Map([
  ["task-form-typed-plan_role", PLAN_ROLE],
  ["plan-role-outside-task", PLAN_ROLE],
]);

/** Which table holds a fixture: the corpus's (fixtures.json) or the near set's
 *  (task-form-near.json). */
type TaskFormSet = "corpus" | "near";

/** A fixture of the task form: a corpus file whose name opens with `task-`, or a file of the near
 *  set. */
interface TaskFormInput {
  readonly name: string;
  readonly set: TaskFormSet;
  readonly markdown: string;
}

/** The fixtures of the task form under `testdata`, in gen.ts's order: the corpus's, then the near
 *  set's, each by file name. */
export function taskFormInputs(testdata: string): TaskFormInput[] {
  const read = (set: TaskFormSet, directory: string, prefix: string): TaskFormInput[] =>
    readdirSync(join(testdata, directory))
      .filter((file) => file.endsWith(".md") && file.startsWith(prefix))
      .sort()
      .map((file) => ({
        name: file.replace(/\.md$/, ""),
        set,
        markdown: readFileSync(join(testdata, directory, file), "utf8"),
      }));
  return [...read("corpus", "corpus", "task-"), ...read("near", "task-form-near", "")];
}

/** The SHA-256 of a fixture's text, in hex: what ties a reading of MAIN's to the text it read. */
function markdownSha256(markdown: string): string {
  return createHash("sha256").update(markdown).digest("hex");
}

/** MAIN's live editor's reading of one fixture, as testdata/task-form-live-main.json holds it. */
interface MainReading {
  readonly name: string;
  readonly set: TaskFormSet;
  readonly markdown_sha256: string;
  readonly live_pm_json?: DocumentJSON;
  readonly live_err?: string;
}

/** testdata/task-form-live-main.json. */
export interface MainReadings {
  readonly schema: string;
  readonly main: string;
  readonly soft_breaks: string;
  readonly fixtures: readonly MainReading[];
}

/** `reading`, the live editor's of `input`, as testdata/task-form-live-main.json holds it. */
export function mainReading(input: TaskFormInput, reading: LiveReading): MainReading {
  const { name, set, markdown } = input;
  const named = { name, set, markdown_sha256: markdownSha256(markdown) };
  return "tree" in reading
    ? { ...named, live_pm_json: reading.tree }
    : { ...named, live_err: reading.err };
}

/** A fixture as a capture names it: its table, its name and its text's SHA-256. */
function identity(fixture: { readonly set: TaskFormSet; readonly name: string }, sha256: string) {
  return `${fixture.set}/${fixture.name} ${sha256}`;
}

/**
 * MAIN's readings of `inputs`, in their order, from `path`: refused unless the file holds MAIN's
 * live editor's reading, under its 'inline' soft-break policy, of each of them as its text is now.
 */
export function mainReadings(path: string, inputs: readonly TaskFormInput[]): MainReading[] {
  const again = `capture them again, from pmdoc: bun run gen/capture-main-live.ts --main <a checkout of ${MAIN}>`;
  if (!existsSync(path)) throw new Error(`${path} is missing; ${again}`);
  const file: MainReadings = JSON.parse(readFileSync(path, "utf8"));
  if (file.schema !== MAIN_FILE_SCHEMA || file.main !== MAIN || file.soft_breaks !== "inline") {
    throw new Error(`${path} holds no readings of ${MAIN}'s live editor (${file.main}); ${again}`);
  }
  const now = inputs.map((input) => identity(input, markdownSha256(input.markdown)));
  const then = file.fixtures.map((reading) => identity(reading, reading.markdown_sha256));
  if (now.join("\n") !== then.join("\n")) {
    const unread = now.filter((line) => !then.includes(line));
    const gone = then.filter((line) => !now.includes(line));
    throw new Error(
      `${path} does not hold ${MAIN}'s reading of each fixture as it is now (unread: ${unread.join(", ") || "none"}; no fixture now: ${gone.join(", ") || "none"}); ${again}`
    );
  }
  return [...file.fixtures];
}

/** `tree` with each hard break the live editor reads from a soft break (`isInline: true`) one
 *  space, joined with the texts beside it that carry the same marks: a soft break as the headless
 *  engine reads it. */
function softBreaksAsSpaces(tree: DocumentJSON): DocumentJSON {
  if (tree.content === undefined) return tree;
  const content: DocumentJSON[] = [];
  for (const child of tree.content) {
    const next: DocumentJSON =
      child.type === "hardbreak" && child.attrs?.isInline === true
        ? { type: "text", text: " " }
        : softBreaksAsSpaces(child);
    const last = content.at(-1);
    if (
      last?.type === "text" &&
      next.type === "text" &&
      Bun.deepEquals(last.marks ?? [], next.marks ?? [])
    ) {
      content[content.length - 1] = { ...last, text: `${last.text ?? ""}${next.text ?? ""}` };
    } else {
      content.push(next);
    }
  }
  return { ...tree, content };
}

/** Whether `live` is `pm` but for how the two read a soft break (softBreaksAsSpaces), exactly:
 *  every attribute, block id, mark, text and white space included, as the JSON files hold them. */
function tiesToPmJson(live: DocumentJSON, pm: DocumentJSON): boolean {
  const asStored = (tree: DocumentJSON): unknown => JSON.parse(JSON.stringify(tree));
  return Bun.deepEquals(asStored(softBreaksAsSpaces(live)), asStored(pm), true);
}

/** A fixture's live-policy tree, or the live editor's refusal of it, and whose editor read it:
 *  MAIN's, or the head's where the head corrects the reading. */
interface LiveFixture {
  readonly name: string;
  readonly set: TaskFormSet;
  readonly parser: "main" | "head";
  readonly live_pm_json?: DocumentJSON;
  readonly live_err?: string;
}

/**
 * The live-policy tree of each of `inputs` (the file's head says which tree), from `main`, MAIN's
 * readings of them in their order (mainReadings), `pmJson`, each fixture's pm_json by name,
 * `readAtHead`, the head's live editor, and `withLiveAlignments`, gen.ts's application of
 * withNullAlignmentsAsNone. Raw MAIN trees retain their soft-break-only tie. CORRECTED trees tie
 * to pm_json with that alignment rule applied. Throws for a failed tie, a refusal REFUSED does
 * not name, and a name in CORRECTED or REFUSED that is not a fixture.
 */
export function liveFixtures(
  inputs: readonly TaskFormInput[],
  main: readonly MainReading[],
  pmJson: ReadonlyMap<string, DocumentJSON>,
  readAtHead: (markdown: string) => LiveReading,
  withLiveAlignments: (tree: DocumentJSON) => DocumentJSON
): LiveFixture[] {
  for (const name of [...CORRECTED, ...REFUSED.keys()]) {
    if (!inputs.some((input) => input.name === name)) {
      throw new Error(`${name}, named in gen/task-form-live.ts, is no fixture of the task form`);
    }
  }
  return inputs.map(({ name, set, markdown }, index): LiveFixture => {
    const reading = main[index];
    const pm = pmJson.get(name);
    if (pm === undefined) {
      throw new Error(`${name}: the headless engine reads no pm_json to tie a live tree to`);
    }
    const refusal = REFUSED.get(name);
    if (refusal !== undefined) {
      if (reading.live_err?.includes(refusal) !== true) {
        throw new Error(`${name}: ${MAIN}'s live editor does not refuse it with "${refusal}"`);
      }
      return { name, set, parser: "main", live_err: reading.live_err };
    }
    const tree = reading.live_pm_json;
    if (tree === undefined) {
      throw new Error(
        `${name}: ${MAIN}'s live editor refuses it (${reading.live_err}), and REFUSED does not name it`
      );
    }
    if (!CORRECTED.has(name)) {
      if (!tiesToPmJson(tree, pm)) {
        throw new Error(
          `${name}: ${MAIN}'s live tree does not tie to pm_json; a reading the head changes on purpose is named in CORRECTED`
        );
      }
      return { name, set, parser: "main", live_pm_json: withLiveAlignments(tree) };
    }
    if (tiesToPmJson(tree, pm)) {
      throw new Error(`${name} is named in CORRECTED, but ${MAIN}'s live tree ties to pm_json`);
    }
    const head = readAtHead(markdown);
    if (!("tree" in head) || !tiesToPmJson(head.tree, withLiveAlignments(pm))) {
      throw new Error(
        `${name}: the head's live tree does not tie to pm_json: ${JSON.stringify(head)}`
      );
    }
    return { name, set, parser: "head", live_pm_json: head.tree };
  });
}
