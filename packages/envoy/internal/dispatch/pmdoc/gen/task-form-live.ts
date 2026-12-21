// The task form's fixtures under the live editor's soft-break, schema-default and alignment
// policies: the trees gen.ts records in testdata/task-form-live.json, beside pm_json, and their sources.
//
// The live editor reads a soft break as hardbreak{isInline: true}, drawn as a space, where the
// headless engine reads a space. tiesToPmJson replaces only those breaks and joins texts with
// the same marks; every other field is exact. task-form-live-main.json keeps MAIN's raw capture
// unchanged, and CORRECTED names only readings the head changes on purpose.
//
// gen.ts derives the current live-policy tree through the head's documentFromJSON(schema, json)
// and withNullAlignmentsAsNone. The derivation may add only absent plan_task size/skills/docs
// (block schema version 16, #8725, c45f34c8) and issue (version 17, #8196, d32f68c9), absent
// check branches (version 18, #6335, aa8dc2d4) and ci_target/ci_test/ci_config (version 20,
// #11212), each as null, and change only table_cell/table_header alignment null to "none"
// (#8501, 48cd1b3b8).
// assertLiveDerivation refuses every other difference.
// The derived capture ties to the head's pm_json with those same policies applied.
//
// A fixture whose reading the head corrects takes the head's live tree, which must tie to the
// derived pm_json; the derived capture must not tie to it. A fixture MAIN's live editor refuses for
// a block type the head creates (CREATED) takes the head's live tree, which must tie to the derived
// pm_json, while MAIN's raw capture must still hold that refusal.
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
  raw_capture: "task-form-live-main.json: pinned-main captures without live-policy derivation",
} as const;

/** The schema-default rule applied to live and paste expectations, never to the raw capture. */
export const LIVE_SCHEMA_DEFAULT_POLICY = {
  rule: "plan_task size/skills/docs/issue and check branches/ci_target/ci_test/ci_config absent -> null; preserve every other attribute, text, mark and node",
  implementation: "packages/proof-editor/src/document-json.ts#documentFromJSON",
  sources: [
    {
      node: "plan_task",
      attributes: ["size", "skills", "docs"],
      block_schema_version: 16,
      pull_request: "https://github.com/cybermonklabs/legion/pull/8725",
      commit: "c45f34c8894d6a032bc1ceb82ce8cdf506eeb754",
    },
    {
      node: "plan_task",
      attributes: ["issue"],
      block_schema_version: 17,
      pull_request: "https://github.com/cybermonklabs/legion/pull/8196",
      commit: "d32f68c975525d044be20acb3deb455818487cab",
    },
    {
      node: "check",
      attributes: ["branches"],
      block_schema_version: 18,
      pull_request: "https://github.com/cybermonklabs/legion/pull/6335",
      commit: "aa8dc2d493a6bf87db13eeed418ff02ef512e217",
    },
    {
      node: "check",
      attributes: ["ci_target", "ci_test", "ci_config"],
      block_schema_version: 20,
      pull_request: "https://github.com/cybermonklabs/legion/pull/11212",
    },
  ],
  raw_capture: "task-form-live-main.json: pinned-main captures without live-policy derivation",
} as const;

/** Each node type's attributes the derivation may add as null, from LIVE_SCHEMA_DEFAULT_POLICY. */
const LIVE_NULL_DEFAULTS: ReadonlyMap<string, ReadonlySet<string>> = new Map(
  [...new Set(LIVE_SCHEMA_DEFAULT_POLICY.sources.map(({ node }) => node))].map((node) => [
    node,
    new Set(
      LIVE_SCHEMA_DEFAULT_POLICY.sources
        .filter((source) => source.node === node)
        .flatMap(({ attributes }) => attributes)
    ),
  ])
);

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

/** MAIN's live editor's refusal of a plan_role block, a type it could not create. */
const PLAN_ROLE = 'this editor cannot create typed block "plan_role" yet';

/** The fixtures MAIN's live editor refuses for a block type the head creates, each with MAIN's
 *  refusal: a plan_role block in a task, and the control that holds one outside any task, which
 *  shows the refusal is the block type's. */
const CREATED: ReadonlyMap<string, string> = new Map([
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

/** Holds the schema and alignment derivation to its two named rules, after JSON has omitted
 *  unwritten undefineds. A refusal identifies the fixture and the exact field that changed. */
function assertLiveDerivation(name: string, raw: DocumentJSON, derived: DocumentJSON): void {
  const refuse = (path: string, before: unknown, after: unknown): never => {
    throw new Error(
      `${name}: live-policy derivation changes ${path}: ${JSON.stringify(before) ?? "absent"} -> ${JSON.stringify(after) ?? "absent"}; only absent ${[...LIVE_NULL_DEFAULTS].map(([node, attributes]) => `${node} ${[...attributes].join("/")}`).join(" and ")} -> null and table_cell/table_header alignment null -> "none" are permitted`
    );
  };
  const compare = (before: unknown, after: unknown, path: string): void => {
    if (Object.is(before, after)) return;
    if (Array.isArray(before) && Array.isArray(after)) {
      if (before.length !== after.length) refuse(`${path}.length`, before.length, after.length);
      for (const [index, value] of before.entries())
        compare(value, after[index], `${path}[${index}]`);
      return;
    }
    if (
      before === null ||
      after === null ||
      typeof before !== "object" ||
      typeof after !== "object" ||
      Array.isArray(before) ||
      Array.isArray(after)
    ) {
      refuse(path, before, after);
    }
    const left = before as Record<string, unknown>;
    const right = after as Record<string, unknown>;
    for (const key of new Set([...Object.keys(left), ...Object.keys(right)])) {
      const field = `${path}.${key}`;
      if (key !== "attrs" || typeof left.type !== "string" || left.type !== right.type) {
        if (Object.hasOwn(left, key) !== Object.hasOwn(right, key)) {
          refuse(field, left[key], right[key]);
        }
        compare(left[key], right[key], field);
        continue;
      }
      const beforeAttrs = left.attrs as Record<string, unknown> | undefined;
      const afterAttrs = right.attrs as Record<string, unknown> | undefined;
      const attributes = new Set([
        ...Object.keys(beforeAttrs ?? {}),
        ...Object.keys(afterAttrs ?? {}),
      ]);
      if (attributes.size === 0) {
        compare(left.attrs, right.attrs, field);
        continue;
      }
      for (const attribute of attributes) {
        const wasPresent = Object.hasOwn(beforeAttrs ?? {}, attribute);
        const isPresent = Object.hasOwn(afterAttrs ?? {}, attribute);
        const was = beforeAttrs?.[attribute];
        const now = afterAttrs?.[attribute];
        if (
          typeof left.type === "string" &&
          LIVE_NULL_DEFAULTS.get(left.type)?.has(attribute) &&
          !wasPresent &&
          isPresent &&
          now === null
        ) {
          continue;
        }
        if (
          (left.type === "table_cell" || left.type === "table_header") &&
          attribute === "alignment" &&
          was === null &&
          now === "none"
        ) {
          continue;
        }
        if (wasPresent !== isPresent) refuse(`${field}.${attribute}`, was, now);
        compare(was, now, `${field}.${attribute}`);
      }
    }
  };
  compare(JSON.parse(JSON.stringify(raw)), JSON.parse(JSON.stringify(derived)), "root");
}

/** A fixture's live-policy tree, and whose editor read it: MAIN's, or the head's where the head
 *  corrects the reading or creates a block type MAIN's refused. */
interface LiveFixture {
  readonly name: string;
  readonly set: TaskFormSet;
  readonly parser: "main" | "head";
  readonly live_pm_json: DocumentJSON;
}

/**
 * Each input's live-policy tree, from MAIN's unchanged raw readings (mainReadings), pmJson,
 * the head's live reader and gen.ts's schema-and-alignment derivation (deriveLiveTree).
 * Both derived trees must tie exactly, apart from the live soft-break reading; the derivation
 * itself may change only the fields assertLiveDerivation permits. CORRECTED names only deliberate
 * reading changes, and CREATED names every fixture MAIN's live editor refuses.
 */
export function liveFixtures(
  inputs: readonly TaskFormInput[],
  main: readonly MainReading[],
  pmJson: ReadonlyMap<string, DocumentJSON>,
  readAtHead: (markdown: string) => LiveReading,
  deriveLiveTree: (tree: DocumentJSON) => DocumentJSON
): LiveFixture[] {
  for (const name of [...CORRECTED, ...CREATED.keys()]) {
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
    const expected = deriveLiveTree(pm);
    assertLiveDerivation(name, pm, expected);
    const readsAtHead = (): LiveFixture => {
      const head = readAtHead(markdown);
      if (!("tree" in head) || !tiesToPmJson(head.tree, expected)) {
        throw new Error(
          `${name}: the head's live tree does not tie to pm_json: ${JSON.stringify(head)}`
        );
      }
      return { name, set, parser: "head", live_pm_json: head.tree };
    };
    const refusal = CREATED.get(name);
    if (refusal !== undefined) {
      if (reading.live_err?.includes(refusal) !== true) {
        throw new Error(`${name}: ${MAIN}'s live editor does not refuse it with "${refusal}"`);
      }
      return readsAtHead();
    }
    const tree = reading.live_pm_json;
    if (tree === undefined) {
      throw new Error(
        `${name}: ${MAIN}'s live editor refuses it (${reading.live_err}), and CREATED does not name it`
      );
    }
    const derived = deriveLiveTree(tree);
    assertLiveDerivation(name, tree, derived);
    if (!CORRECTED.has(name)) {
      if (!tiesToPmJson(derived, expected)) {
        throw new Error(
          `${name}: ${MAIN}'s live tree does not tie to pm_json; a reading the head changes on purpose is named in CORRECTED`
        );
      }
      return { name, set, parser: "main", live_pm_json: derived };
    }
    if (tiesToPmJson(derived, expected)) {
      throw new Error(`${name} is named in CORRECTED, but ${MAIN}'s live tree ties to pm_json`);
    }
    return readsAtHead();
  });
}
