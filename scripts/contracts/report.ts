// The report `bun run contracts:check` makes of each schema an entry's readers read
// (docs/contracts.md, "Readers check what they read"): each answer schema of an OpenAPI document,
// and each schema of a JSON Schema document, which holds a message, an event, a frame, a record or
// a file. It reads each schema as the document holds it, before a reader's checker opens it, and
// has three parts, each on unless the entry's report_off turns it off with its reason:
//
//   closed-objects      a schema with `additionalProperties: false`
//   closed-sets         a schema with an `enum`
//   unbounded-integers  a schema with an `int64` member whose `maximum` is not at or below
//                       9007199254740991, the greatest integer a TypeScript number holds exactly
//
// The check fails on each schema a part that is on finds, naming the part and the schema. A part
// that is off hides nothing of another part.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  type Entry,
  fileId,
  isFile,
  isGlob,
  REPORT_PARTS,
  type SchemaEntry,
} from "../../packages/contracts/scripts/contracts-register";
import type { Problem } from "./problems";

export type ReportPart = (typeof REPORT_PARTS)[number];

/** What one part finds in one schema: the schema, by its JSON pointer in its document, and the
 * pointer of each place in it where the part finds what it looks for. */
export interface Finding {
  part: ReportPart;
  schema: string;
  at: string[];
}

type JsonObject = Record<string, unknown>;

function isObject(value: unknown): value is JsonObject {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

/** `key` as one token of a JSON pointer. */
export function token(key: string): string {
  return key.replaceAll("~", "~0").replaceAll("/", "~1");
}

/** The keywords whose value is one schema, a list of schemas, or schemas by name. `items` is a
 * schema or, in an older draft, a list of them. */
const ONE = [
  "additionalItems",
  "additionalProperties",
  "contains",
  "else",
  "if",
  "items",
  "not",
  "propertyNames",
  "then",
  "unevaluatedItems",
  "unevaluatedProperties",
];
const LIST = ["allOf", "anyOf", "items", "oneOf", "prefixItems"];
const NAMED = ["$defs", "definitions", "dependentSchemas", "patternProperties", "properties"];

export const SCHEMA_KEYWORDS = { one: ONE, list: LIST, named: NAMED };

/** Calls `visit` on `schema` and on each schema inside it, with its pointer; never on a value
 * that only annotates a schema (`example`, `default`, `const`, an `x-` key), and, with `defs`
 * false, never under `$defs` or `definitions`, whose schemas are each one of their own. */
function walk(
  schema: JsonObject,
  pointer: string,
  visit: (node: JsonObject, pointer: string) => void,
  defs = true
) {
  visit(schema, pointer);
  for (const keyword of ONE) {
    const value = schema[keyword];
    if (isObject(value)) walk(value, `${pointer}/${keyword}`, visit);
  }
  for (const keyword of LIST) {
    const value = schema[keyword];
    if (!Array.isArray(value)) continue;
    value.forEach((item, index) => {
      if (isObject(item)) walk(item, `${pointer}/${keyword}/${index}`, visit);
    });
  }
  for (const keyword of NAMED) {
    const value = schema[keyword];
    if (!isObject(value) || (!defs && (keyword === "$defs" || keyword === "definitions"))) continue;
    for (const [name, item] of Object.entries(value)) {
      if (isObject(item)) walk(item, `${pointer}/${keyword}/${token(name)}`, visit);
    }
  }
}

/** What each part finds in one schema, not counting the schemas it reaches through `$ref`, which
 * are each one of their own. */
function findings(schema: JsonObject, pointer: string, defs: boolean): Finding[] {
  const at: Record<ReportPart, string[]> = {
    "closed-objects": [],
    "closed-sets": [],
    "unbounded-integers": [],
  };
  walk(
    schema,
    pointer,
    (node, where) => {
      if (node.additionalProperties === false) at["closed-objects"].push(where);
      if (Array.isArray(node.enum)) at["closed-sets"].push(where);
      const bounded = typeof node.maximum === "number" && node.maximum <= Number.MAX_SAFE_INTEGER;
      if (node.format === "int64" && !bounded) at["unbounded-integers"].push(where);
    },
    defs
  );
  return REPORT_PARTS.filter((part) => at[part].length > 0).map((part) => ({
    part,
    schema: pointer,
    at: at[part],
  }));
}

const METHODS: Record<string, true> = {
  get: true,
  put: true,
  post: true,
  delete: true,
  options: true,
  head: true,
  patch: true,
  trace: true,
};
const COMPONENT = /^#\/components\/schemas\/([^/]+)$/;

/** The schema at the local `pointer` of `document`, or undefined. */
export function resolve(document: JsonObject, pointer: string): JsonObject | undefined {
  const value = pointerValue(document, pointer);
  return isObject(value) ? value : undefined;
}

/** A local JSON pointer's value, including a boolean schema. */
export function pointerValue(document: JsonObject, pointer: string): unknown {
  let value: unknown = document;
  for (const raw of pointer.replace(/^#\/?/, "").split("/")) {
    if (raw === "") continue;
    const key = raw.replaceAll("~1", "/").replaceAll("~0", "~");
    value = isObject(value) || Array.isArray(value) ? Reflect.get(value, key) : undefined;
  }
  return value;
}

/** Each answer schema of an OpenAPI document: each schema an operation answers with, by its
 * pointer, and each component schema one of them reaches through `$ref`, at any depth. */
function answerSchemas(document: JsonObject): [string, JsonObject][] {
  const schemas = new Map<string, JsonObject>();
  const queue: [string, JsonObject][] = [];
  const add = (pointer: string, schema: JsonObject) => {
    if (schemas.has(pointer)) return;
    schemas.set(pointer, schema);
    queue.push([pointer, schema]);
  };
  const paths = isObject(document.paths) ? document.paths : {};
  for (const [path, item] of Object.entries(paths)) {
    if (!isObject(item)) continue;
    for (const [method, operation] of Object.entries(item)) {
      if (METHODS[method] !== true || !isObject(operation) || !isObject(operation.responses))
        continue;
      for (const [status, listed] of Object.entries(operation.responses)) {
        const response =
          isObject(listed) && typeof listed.$ref === "string"
            ? resolve(document, listed.$ref)
            : listed;
        if (!isObject(response) || !isObject(response.content)) continue;
        for (const [media, content] of Object.entries(response.content)) {
          if (isObject(content) && isObject(content.schema)) {
            add(
              `#/paths/${token(path)}/${method}/responses/${status}/content/${token(media)}/schema`,
              content.schema
            );
          }
        }
      }
    }
  }
  while (queue.length > 0) {
    const [pointer, schema] = queue.shift() as [string, JsonObject];
    walk(schema, pointer, (node) => {
      const ref = typeof node.$ref === "string" ? COMPONENT.exec(node.$ref) : null;
      const target = ref === null ? undefined : resolve(document, ref[0]);
      if (ref !== null && target !== undefined) add(ref[0], target);
    });
  }
  return [...schemas];
}

/** Whether `document` is an OpenAPI document or a JSON Schema, the two kinds the report reads. */
export function documentKind(document: unknown): "openapi" | "json-schema" | undefined {
  if (!isObject(document)) return undefined;
  if (typeof document.openapi === "string") return "openapi";
  if (typeof document.$schema === "string") return "json-schema";
  return undefined;
}

/** What each part finds in `document`: in each answer schema of an OpenAPI document, or in a JSON
 * Schema's root and in each schema of its `$defs` and `definitions`. A document of neither kind
 * holds no schema the report reads. */
export function reportOf(document: unknown): Finding[] {
  const kind = documentKind(document);
  if (kind === undefined || !isObject(document)) return [];
  if (kind === "openapi") {
    return answerSchemas(document).flatMap(([pointer, schema]) => findings(schema, pointer, true));
  }
  const schemas: [string, JsonObject][] = [["#", document]];
  for (const keyword of ["$defs", "definitions"]) {
    const defs = document[keyword];
    if (!isObject(defs)) continue;
    for (const [name, schema] of Object.entries(defs)) {
      if (isObject(schema)) schemas.push([`#/${keyword}/${token(name)}`, schema]);
    }
  }
  return schemas.flatMap(([pointer, schema]) => findings(schema, pointer, pointer !== "#"));
}

/** Where each document of `entry` is, by its repository path: each JSON output of its steps but a
 * values output, as the run wrote it under `out`, and each JSON file a source path names by
 * itself, as the tree at `root` holds it. The report and the copy scan read their schemas. */
export function documentPlaces(root: string, out: string, entry: SchemaEntry): Map<string, string> {
  const places = new Map<string, string>();
  for (const step of entry.steps) {
    for (const output of step.outputs) {
      if (output.kind === undefined && output.path.endsWith(".json"))
        places.set(output.path, join(out, output.path));
    }
  }
  for (const path of entry.source?.paths ?? []) {
    if (!places.has(path) && path.endsWith(".json") && !isGlob(path) && isFile(root, path))
      places.set(path, join(root, path));
  }
  return places;
}

/** The documents of `entry` the report reads, by path: each of its document places that holds an
 * OpenAPI document or a JSON Schema. */
export function entryDocuments(root: string, out: string, entry: Entry): Map<string, unknown> {
  const documents = new Map<string, unknown>();
  for (const [path, file] of documentPlaces(root, out, entry)) {
    let document: unknown;
    try {
      document = JSON.parse(readFileSync(file, "utf8"));
    } catch {
      continue;
    }
    if (documentKind(document) !== undefined) documents.set(path, document);
  }
  return documents;
}

const FOUND: Record<ReportPart, string> = {
  "closed-objects": "additionalProperties: false",
  "closed-sets": "an enum",
  "unbounded-integers": `an int64 member with no maximum at or below ${Number.MAX_SAFE_INTEGER}`,
};

/** A problem for each schema of `documents` a part finds that `entry` does not turn off. */
export function entryReportProblems(entry: Entry, documents: Map<string, unknown>): Problem[] {
  const id = entry.id ?? fileId(entry);
  const problems: Problem[] = [];
  for (const [path, document] of documents) {
    for (const { part, schema, at } of reportOf(document)) {
      if (entry.report_off[part] !== undefined) continue;
      problems.push({
        kind: "report",
        entry: id,
        file: path,
        message: `${id}: ${part}: ${schema} of ${path} holds ${FOUND[part]} (${at.join(", ")}); change the schema, or turn ${part} off in report_off with the reason it stays`,
      });
    }
  }
  return problems;
}

/** The report of every entry, over the documents its run wrote under `out` and its source
 * documents in the tree at `root`. */
export function reportProblems(root: string, out: string, entries: Entry[]): Problem[] {
  return entries.flatMap((entry) => entryReportProblems(entry, entryDocuments(root, out, entry)));
}
