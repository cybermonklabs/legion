/**
 * A test's checks of the contracts its program writes (docs/contracts.md at the repository root),
 * the TypeScript twin of the Go package `packages/envoy/contracttest`.
 *
 * `answer` checks one answer a stand-in of a server serves against the server's emitted OpenAPI
 * document, as the document states it. `cases` runs a case table, the one table of a rule that
 * both languages run, as one test per case.
 */

import { describe, test } from "bun:test";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { basename, dirname, join } from "node:path";
import type { ErrorObject, ValidateFunction } from "ajv";
import { Ajv2020 } from "ajv/dist/2020";
import addFormats from "ajv-formats";

/** The OpenAPI formats that take any value, as the readers' checks take them
 * (`packages/contracts/scripts/contracts-ajv.ts`): a JSON number is a TypeScript number, and an
 * encoding is the writer's to keep. */
const ANY_VALUE_FORMATS = ["int32", "int64", "float", "double", "base64"];

/** Where each document's Ajv holds it, so each reference of the document resolves within it. */
const DOCUMENT_ID = "urn:contracttest:document";

type JsonObject = { readonly [key: string]: unknown };

const isObject = (value: unknown): value is JsonObject =>
  value !== null && typeof value === "object" && !Array.isArray(value);

/** The Ajv of each document `answer` read, so the stand-in that checks many answers against one
 * document compiles each schema once. The document is held as given: no schema is opened. */
const ajvs = new WeakMap<object, Ajv2020>();

function ajvOf(document: object): Ajv2020 {
  const found = ajvs.get(document);
  if (found !== undefined) return found;
  const ajv = new Ajv2020({ strict: false, allErrors: true });
  addFormats(ajv);
  for (const format of ANY_VALUE_FORMATS) ajv.addFormat(format, true);
  ajv.addSchema({ ...document, $id: DOCUMENT_ID });
  ajvs.set(document, ajv);
  return ajv;
}

/** Whether `segment` is a template's parameter, such as `{id}`. */
const isParameter = (segment: string) =>
  segment.length > 2 && segment.startsWith("{") && segment.endsWith("}");

/** Whether the template of `parts` holds a literal segment where `other` holds a parameter, at the
 * first segment where the two differ in that. */
function moreLiteral(parts: string[], other: string[]): boolean {
  for (const [index, part] of parts.entries()) {
    const theirs = isParameter(other[index] ?? "");
    if (isParameter(part) !== theirs) return theirs;
  }
  return false;
}

/**
 * The template of `paths`, a document's paths, that a request of `method` to `path` is on: of the
 * templates that declare `method` and whose segments match `path`'s, a literal segment matching
 * itself and a parameter (`{id}`) any one segment that is not empty, the one that holds a literal
 * segment where the others hold a parameter, at the first segment where they differ. A query or a
 * fragment is no part of the path. Undefined where no template matches. The Go helper runs the same
 * rule, and both read the table `packages/test-fixtures/testdata/cases/answer-route.json`.
 */
export function routeOf(paths: JsonObject, method: string, path: string): string | undefined {
  const segments = (path.split(/[?#]/, 1)[0] ?? "").split("/");
  let best: { template: string; parts: string[] } | undefined;
  for (const [template, operations] of Object.entries(paths)) {
    if (!isObject(operations) || !(method.toLowerCase() in operations)) continue;
    const parts = template.split("/");
    const matches =
      parts.length === segments.length &&
      parts.every((part, index) =>
        isParameter(part) ? segments[index] !== "" : part === segments[index]
      );
    if (!matches) continue;
    if (
      best === undefined ||
      moreLiteral(parts, best.parts) ||
      (!moreLiteral(best.parts, parts) && template < best.template)
    ) {
      best = { template, parts };
    }
  }
  return best?.template;
}

/** Whether `mediaType` names JSON: `application/json`, or a type ending `+json`. A stand-in serves
 * a body `answer` holds to such a type as JSON, and a body it holds to any other type as its text. */
export function isJson(mediaType: string): boolean {
  const type = (mediaType.split(";", 1)[0] ?? "").trim();
  return type === "application/json" || type.endsWith("+json");
}

/** One way a value is not of its schema, naming the member: where it is, and what is wrong. */
function described(error: ErrorObject): string {
  const at = error.instancePath === "" ? "the answer" : error.instancePath;
  const added =
    error.keyword === "additionalProperties"
      ? ` '${String(error.params["additionalProperty"])}'`
      : "";
  return `${at}: ${error.message ?? error.keyword}${added}`;
}

/**
 * Checks `body`, the answer a stand-in of a server serves with `status` to a request of `method` to
 * `path`, against the operation and the status the OpenAPI `document` declares, as the document
 * states it: a closed schema stays closed, and an open one takes a member it does not declare. It
 * throws, naming the member that does not match. The document is the writer's emitted document,
 * and its schemas are JSON Schema 2020-12, with the formats it names asserted.
 *
 * `path` is a concrete path, such as `/things/first`, on the template the document declares for
 * `method` (`routeOf`). The answer is the one the operation declares at `status`, else at the range
 * of `status` (`2XX`), else at `default`; where none is declared, `answer` throws naming the
 * method, the path and the status. A response that declares no content takes only no body, `null`.
 * A response that declares content takes a body that holds to one of its media types: a JSON type
 * (`application/json`, or a type ending `+json`, `isJson`) takes the JSON value the body is, and
 * any other type the body as text, a string, each held to the schema the type declares, if any. So
 * a `text/plain` answer is checked as text, and is no answer with no content: it takes no `null`.
 * This is Go's `contracttest.Answer`, whose body is bytes and whose no body is empty bytes.
 *
 * It returns the media type the body holds to, the first of the response's types in sorted order
 * that takes it, so a stand-in serves the body as that type; and `undefined` where the response
 * declares no content.
 */
export function answer(
  document: object,
  method: string,
  path: string,
  status: number,
  body: unknown
): string | undefined {
  method = method.toUpperCase();
  const paths = Reflect.get(document, "paths");
  const template = routeOf(isObject(paths) ? paths : {}, method, path);
  if (template === undefined || !isObject(paths)) {
    throw new Error(
      `the document declares no operation ${method} ${path}, so it declares no answer ${status} of it`
    );
  }
  const request = `${method} ${path} (${method} ${template} in the document)`;
  const operations = paths[template];
  const operation = isObject(operations) ? operations[method.toLowerCase()] : undefined;
  const responses = isObject(operation) ? operation["responses"] : undefined;
  const code = [String(status), `${Math.floor(status / 100)}XX`, "default"].find(
    (candidate) => isObject(responses) && candidate in responses
  );
  if (code === undefined || !isObject(responses)) {
    throw new Error(`${request} declares no answer ${status}`);
  }
  const response = responses[code];
  const content = isObject(response) ? response["content"] : undefined;
  const mediaTypes = isObject(content) ? Object.keys(content).sort() : [];
  if (mediaTypes.length === 0) {
    if (body !== null) {
      throw new Error(
        `${request} answers ${status} with no content, and the answer has a body: ${JSON.stringify(body)}`
      );
    }
    return undefined;
  }
  if (body === null) {
    throw new Error(
      `${request} answers ${status} with ${mediaTypes.join(" or ")}, and the answer has no body`
    );
  }
  const problems: string[] = [];
  for (const mediaType of mediaTypes) {
    const declared = isObject(content) ? content[mediaType] : undefined;
    if (!isJson(mediaType) && typeof body !== "string") {
      problems.push(`${mediaType}: the answer is no text: ${JSON.stringify(body)}`);
      continue;
    }
    if (!isObject(declared) || !("schema" in declared)) return mediaType;
    // Each token of a JSON pointer escapes `~` and `/` (RFC 6901).
    const pointer = [
      "paths",
      template,
      method.toLowerCase(),
      "responses",
      code,
      "content",
      mediaType,
    ]
      .map((part) => part.replaceAll("~", "~0").replaceAll("/", "~1"))
      .join("/");
    const validate: ValidateFunction | undefined = ajvOf(document).getSchema(
      `${DOCUMENT_ID}#/${pointer}/schema`
    );
    if (validate === undefined) {
      throw new Error(`the document holds no schema at /${pointer}/schema`);
    }
    if (validate(body)) return mediaType;
    problems.push(`${mediaType}: ${(validate.errors ?? []).map(described).join("; ")}`);
  }
  throw new Error(
    `the answer ${status} of ${request} holds to no media type the document declares there:\n${problems.join("\n")}`
  );
}

/** The repository's root: the first directory holding `.git` or `.jj`, found by climbing out of
 * the working directory, which `bun test` makes the package's directory or the root itself. It
 * reads the version-control marker, as Go's `contracttest.Cases` does. */
function repositoryRoot(): string {
  const here = process.cwd();
  for (let directory = here; ; directory = dirname(directory)) {
    if ([".git", ".jj"].some((marker) => existsSync(join(directory, marker)))) return directory;
    if (dirname(directory) === directory) {
      throw new Error(`no directory above ${here} holds .git or .jj`);
    }
  }
}

interface TableCase {
  readonly name: string;
  readonly input: unknown;
  readonly want: unknown;
}

/** Each way the keys of `object` are not exactly `keys`. */
function keysProblem(object: JsonObject, keys: readonly string[]): string | undefined {
  const missing = keys.find((key) => !(key in object));
  if (missing !== undefined) return `it has no ${missing}`;
  const unknown = Object.keys(object)
    .sort()
    .find((key) => !keys.includes(key));
  return unknown === undefined
    ? undefined
    : `it holds the key ${unknown}, which a case table does not know`;
}

const named = (value: unknown): value is string => typeof value === "string" && value.trim() !== "";

/** The cases of the table at `path`, under the repository's root, or why it is no case table. */
function readTable(path: string): TableCase[] | string {
  let root: string;
  try {
    root = repositoryRoot();
  } catch (error) {
    return `has no repository root: ${error instanceof Error ? error.message : String(error)}`;
  }
  const file = join(root, path);
  if (!existsSync(file)) return `does not exist under the repository's root ${root}`;
  let table: unknown;
  try {
    table = JSON.parse(readFileSync(file, "utf8"));
  } catch {
    return "is not JSON";
  }
  const malformed = (problem: string) => `is malformed: ${problem}`;
  if (!isObject(table)) return malformed("it is no object of rule, source and cases");
  const keys = keysProblem(table, ["rule", "source", "cases"]);
  if (keys !== undefined) return malformed(keys);
  for (const key of ["rule", "source"]) {
    if (!named(table[key])) return malformed(`its ${key} is no string that names something`);
  }
  if (table["rule"] !== basename(path, ".json")) {
    return malformed(
      `its rule ${String(table["rule"])} is not its file's name, as <rule>.json names it`
    );
  }
  const listed = table["cases"];
  if (!Array.isArray(listed) || !listed.every(isObject)) {
    return malformed("its cases are no list of objects");
  }
  if (listed.length === 0) {
    return malformed("it holds no case, and a case table holds one case at least");
  }
  const cases: TableCase[] = [];
  const seen = new Set<string>();
  for (const [index, each] of listed.entries()) {
    const caseKeys = keysProblem(each, ["name", "input", "want"]);
    if (caseKeys !== undefined) return malformed(`case ${index}: ${caseKeys}`);
    const name = each["name"];
    if (!named(name)) return malformed(`case ${index}: its name is no string that names something`);
    if (seen.has(name))
      return malformed(`two cases are named ${name}, and a case's name is its own`);
    seen.add(name);
    cases.push({ name, input: each["input"], want: each["want"] });
  }
  return cases;
}

/**
 * Registers the case table at `path`, a repository-relative path, as a `describe` of that path with
 * one test per case, named by the case: `fn` answers the case's input, and the test fails, naming
 * the case and the table, where that answer, as JSON, is not the case's want. A table is
 * `{"rule", "source", "cases": [{"name", "input", "want"}]}` (docs/contracts.md, "Case tables"),
 * and where the table is missing, is not JSON or is not of that shape, the `describe` holds one test
 * of the table alone, which fails naming the table: a key the table does not know, an empty rule or
 * source, a rule that is not the file's name, no case, two cases of one name, or a case with no
 * input or no want, even where JSON null is the value it would hold.
 *
 * The repository's root is the first directory, from the working directory up, that holds `.git`
 * or `.jj`, so a table is found from any package's directory. This is Go's `contracttest.Cases`.
 */
export function cases(path: string, fn: (input: unknown) => unknown): void {
  const table = readTable(path);
  describe(path, () => {
    if (typeof table === "string") {
      test("the case table", () => {
        throw new Error(`case table ${path} ${table}`);
      });
      return;
    }
    for (const { name, input, want } of table) {
      test(name, async () => {
        // An answer is read as JSON: undefined, which JSON has no word for, is null, as Go's nil is.
        const got: unknown = JSON.parse(JSON.stringify((await fn(input)) ?? null));
        if (!Bun.deepEquals(got, want)) {
          throw new Error(
            `case ${JSON.stringify(name)} of ${path}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`
          );
        }
      });
    }
  });
}

/**
 * Replays every recording under contracts/replay/<id>/<version>/ through read, unchanged.
 * Each row is named <version>/<file>; a reader error names that recording.
 * As with cases, the repository root is the first .git or .jj above the working directory.
 * An id with no recordings fails instead of passing without exercising its reader.
 */
export function replay(id: string, read: (recording: Uint8Array) => unknown): void {
  // The directory `replayDirectory` (packages/contracts/scripts/contracts-replay.ts) names for an
  // id with no pin, written out since this package imports no workspace package.
  const directory = `contracts/replay/${id}`;
  const recordings: string[] = [];
  let root = "";
  let problem: unknown;
  try {
    root = repositoryRoot();
    const visit = (path: string) => {
      for (const entry of readdirSync(join(root, directory, path), { withFileTypes: true }).sort(
        (a, b) => a.name.localeCompare(b.name)
      )) {
        const relative = join(path, entry.name);
        if (entry.isDirectory()) visit(relative);
        else recordings.push(relative);
      }
    };
    if (existsSync(join(root, directory))) {
      for (const version of readdirSync(join(root, directory), { withFileTypes: true }).sort(
        (a, b) => a.name.localeCompare(b.name)
      )) {
        if (version.isDirectory()) visit(version.name);
      }
    }
    if (recordings.length === 0) problem = new Error("no recordings");
  } catch (error) {
    problem = error;
  }
  describe(directory, () => {
    if (problem !== undefined) {
      test("the recordings", () => {
        throw new Error(
          `replay ${directory}: ${problem instanceof Error ? problem.message : String(problem)}`
        );
      });
      return;
    }
    for (const name of recordings) {
      test(name, async () => {
        const path = join(directory, name);
        try {
          await read(readFileSync(join(root, path)));
        } catch (error) {
          throw new Error(`${path}: ${error instanceof Error ? error.message : String(error)}`);
        }
      });
    }
  });
}
