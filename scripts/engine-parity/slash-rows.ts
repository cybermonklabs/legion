// slash-rows.ts - c-html-unquoted-slash's caller comparison, row by row (slash-callers.sh): for
// each constructed input, each server caller's answer from pmdoc at the base and at the head
// (their stage-2 dumps) and each browser caller's from the page at the base and at the head
// (callers/web/browser-callers.ts), whether the two are the same canonical tree, refusal or
// value, and the class positions the head's native HTML ranges give the text. The inputs are the
// fixture's public rows, so ids, texts and answers are printed. --own-inputs takes inputs other
// than the slash inputs (slash-callers.sh --inputs), so it does not require a row of each.
//
//   bun slash-rows.ts --root <head tree> --inputs <inputs.jsonl> --server-base <dump>
//       --server-head <dump> --browser-base <dump> --browser-head <dump> --out <rows.jsonl>
//       [--own-inputs]
import { parseArgs } from "node:util";
import { canonicalTree, stableJSON } from "./canonical.ts";
import { createParityEngine, type JSONNode } from "./engine.ts";
import { htmlSlashPositions } from "./html-slash.ts";
import { jsonlWriter, records } from "./jsonl.ts";
import { slashInputs } from "./slash-inputs.ts";

const { values } = parseArgs({
  options: {
    root: { type: "string" },
    inputs: { type: "string" },
    "server-base": { type: "string" },
    "server-head": { type: "string" },
    "browser-base": { type: "string" },
    "browser-head": { type: "string" },
    out: { type: "string" },
    "own-inputs": { type: "boolean", default: false },
  },
});
for (const name of [
  "root",
  "inputs",
  "server-base",
  "server-head",
  "browser-base",
  "browser-head",
  "out",
] as const) {
  if (!values[name]) {
    console.error(`usage: bun slash-rows.ts --${name} is required`);
    process.exit(2);
  }
}

interface Answer {
  tree?: JSONNode;
  value?: unknown;
  refusal?: { message?: string; classes?: string[]; types?: string[] };
  unsupported?: string;
}
interface Record {
  id: string;
  reads?: { [name: string]: Answer };
  facts?: { [name: string]: Answer };
  write?: { markdown?: string; refusal?: { message?: string }; read_back?: Answer };
}
interface Input {
  id: string;
  source: string;
  md?: string;
  tree?: JSONNode;
}

const engine = await createParityEngine(values.root as string, "headless");
const index = (path: string) =>
  new Map([...records<Record>(path)].map((record) => [record.id, record]));
const serverBase = index(values["server-base"] as string);
const serverHead = index(values["server-head"] as string);
const browserBase = index(values["browser-base"] as string);
const browserHead = index(values["browser-head"] as string);
// Every input of the shared slash file at the head and of the reader rows is a row here, unless
// the inputs are the caller's own.
const inputIds = new Set([...records<Input>(values.inputs as string)].map((input) => input.id));
const missing = values["own-inputs"]
  ? []
  : slashInputs(values.root as string).filter((input) => !inputIds.has(input.id));
if (missing.length > 0) {
  console.error(
    `slash-rows: ${missing.length} slash inputs have no row, the first ${missing[0]?.id}`
  );
  process.exit(1);
}

/** One answer in the form two are compared in: a canonical tree without ids, a refusal's words, a
 *  value's stable JSON, or the answer's absence. */
function shape(answer: Answer | undefined): string {
  if (answer === undefined) return "no answer";
  if (answer.tree !== undefined) {
    return stableJSON(canonicalTree(answer.tree, engine.schema, { dropIds: true }));
  }
  if (answer.refusal !== undefined)
    return `refusal: ${answer.refusal.message ?? stableJSON(answer.refusal)}`;
  if (answer.unsupported !== undefined) return `unsupported: ${answer.unsupported}`;
  return stableJSON(answer.value);
}

const callers = (base: Record | undefined, head: Record | undefined) => {
  const answers: { [field: string]: { same: boolean; base: string; head: string } } = {};
  const fields = new Set<string>();
  for (const record of [base, head]) {
    for (const name of Object.keys(record?.reads ?? {})) fields.add(`read:${name}`);
    for (const name of Object.keys(record?.facts ?? {})) {
      if (name !== "html_ranges" && name !== "display_blocks_alone" && name !== "lone_cr_lf_form") {
        fields.add(`fact:${name}`);
      }
    }
    if (record?.write) fields.add("write:markdown").add("write:read_back");
  }
  const of = (record: Record | undefined, field: string): Answer | undefined => {
    const [kind, name] = field.split(/:(.*)/s) as [string, string];
    if (kind === "read") return record?.reads?.[name];
    if (kind === "fact") return record?.facts?.[name];
    if (name === "markdown") {
      return record?.write?.markdown !== undefined
        ? { value: record.write.markdown }
        : record?.write?.refusal && { refusal: record.write.refusal };
    }
    return record?.write?.read_back;
  };
  for (const field of [...fields].sort()) {
    const left = shape(of(base, field));
    const right = shape(of(head, field));
    answers[field] = { same: left === right, base: left, head: right };
  }
  return answers;
};

const out = jsonlWriter(values.out as string);
const changed = new Map<string, string[]>();
let rows = 0;
for (const input of records<Input>(values.inputs as string)) {
  const head = serverHead.get(input.id);
  const positions =
    input.md === undefined
      ? []
      : (htmlSlashPositions(input.md, head?.facts?.html_ranges?.value) ?? []);
  const server = callers(serverBase.get(input.id), head);
  const browser =
    input.md === undefined ? {} : callers(browserBase.get(input.id), browserHead.get(input.id));
  for (const [side, answers] of [
    ["server", server],
    ["browser", browser],
  ] as const) {
    for (const [field, answer] of Object.entries(answers)) {
      if (answer.same) continue;
      const key = `${side} ${field}`;
      changed.set(key, [...(changed.get(key) ?? []), input.id]);
    }
  }
  out.write({ id: input.id, md: input.md, tree: input.tree, positions, server, browser });
  rows++;
}
out.close();
console.log(`slash-rows: ${rows} inputs`);
for (const [key, ids] of [...changed].sort(([a], [b]) => (a < b ? -1 : 1))) {
  console.log(`${key}\tchanged in ${ids.length}\t${ids.join(" ")}`);
}
