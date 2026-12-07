// The source paths of an emitter entry name the Go its document is reflected from
// (docs/contracts.md, "The writer holds the one source"): each repository Go file of an emitter
// step's Go closure that declares a type the step's document carries as a component schema lies
// under one of the entry's source paths. The emitter names a component after its Go type, the
// first letter upper-cased (`packages/envoy/internal/dispatch/api/openapi.go#openAPISchemaName`),
// and gives a struct's component a property for each member encoding/json writes. So a
// declaration matches a component by that name and by its shape (carriedTypes), and a type of the
// same name and another shape, which other packages declare, asks for no source path. A type the
// emitter renames (its schemaNames table) is not matched.
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import {
  type Entry,
  expandGlob,
  fileId,
  isGlob,
} from "../../packages/contracts/scripts/contracts-register";
import { goSourceFiles } from "./inputs";
import type { Problem } from "./problems";

/** A top-level type declaration, `type <name> ...`, and the rest of its line. */
const DECLARATION = /^type\s+([A-Za-z_]\w*)(.*)$/;
/** One declaration of a `type (...)` group, indented one tab as gofmt writes it. */
const GROUPED = /^\t([A-Za-z_]\w*)(.*)$/;
/** The rest of an alias's line: its type parameters, if any, then `=`. */
const ALIAS = /^\s*(?:\[[^\]]*\])?\s*=/;
/** A declaration's type parameters, before its type. */
const TYPE_PARAMETERS = /^\s*\[[^\]]*\]/;
/** A field's tag, a raw string at the end of its line. */
const TAG = /`([^`]*)`\s*$/;
/** A field with names: one or more names, then its type. A field without is an embedded type. */
const NAMED = /^([A-Za-z_]\w*(?:\s*,\s*[A-Za-z_]\w*)*)\s+(\S.*)$/;
/** The value of a tag's json key, as reflect.StructTag reads it. */
const JSON_KEY = /(?:^|\s)json:"([^"]*)"/;
const EXPORTED = /^[A-Z]/;

/** A field of a struct: its names, none for an embedded type, its type and its tag. */
interface Field {
  names: string[];
  type: string;
  tag: string;
}

/** A type a Go file declares at its top level: a struct, with its fields, or another type. */
interface Declaration {
  name: string;
  fields?: Field[];
}

/** `line` up to its comment, and how many more braces it opens than it closes, outside strings
 * and runes. */
function scan(line: string): { code: string; depth: number } {
  let depth = 0;
  for (let i = 0; i < line.length; i++) {
    const char = line.charAt(i);
    if (char === "/" && line.charAt(i + 1) === "/") return { code: line.slice(0, i), depth };
    if (char === "`" || char === '"' || char === "'") {
      let end = i + 1;
      while (end < line.length && line.charAt(end) !== char)
        end += char !== "`" && line.charAt(end) === "\\" ? 2 : 1;
      i = end;
    } else if (char === "{") depth++;
    else if (char === "}") depth--;
  }
  return { code: line, depth };
}

/** The field one line of a struct declares, with `tag` where the line holds none, or none for a
 * line with no code. */
function parseField(code: string, tag = ""): Field | undefined {
  let text = code.trim();
  const tagged = TAG.exec(text);
  if (tagged !== null) {
    tag = tagged[1] ?? "";
    text = text.slice(0, tagged.index).trim();
  }
  if (text === "") return undefined;
  const [, names, type] = NAMED.exec(text) ?? [];
  if (names === undefined || type === undefined) return { names: [], type: text, tag };
  return { names: names.split(",").map((name) => name.trim()), type, tag };
}

/** The fields of a struct, from the lines of its declaration as gofmt writes them: on one line,
 * separated by `;`, or one a line, a nested struct's tag on the line that closes it. */
function structFields(lines: string[]): Field[] {
  const first = scan(lines[0] ?? "").code;
  if (lines.length === 1) {
    return first
      .slice(first.indexOf("{") + 1, first.lastIndexOf("}"))
      .split(";")
      .flatMap((part) => parseField(part) ?? []);
  }
  const fields: Field[] = [];
  let depth = 1;
  let nested: Field | undefined;
  for (const line of lines.slice(1)) {
    const { code, depth: change } = scan(line);
    const before = depth;
    depth += change;
    if (before === 1 && depth === 1) {
      const field = parseField(code);
      if (field !== undefined) fields.push(field);
    } else if (before === 1 && depth > 1) {
      nested = parseField(code.slice(0, code.lastIndexOf("{")));
    } else if (before > 1 && depth === 1 && nested !== undefined) {
      fields.push({ ...nested, tag: TAG.exec(code)?.[1] ?? "" });
      nested = undefined;
    }
  }
  return fields;
}

/** The types a gofmt-formatted Go file declares at its top level, alone or in a `type (...)`
 * group. An alias declares no type of its own, since reflection names the type it stands for, so
 * it is left out, and so is a type declared inside a function. */
function declarations(text: string): Declaration[] {
  const lines = text.split("\n");
  const found: Declaration[] = [];
  let grouped = false;
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i] ?? "";
    let head: RegExpExecArray | null = null;
    if (grouped) {
      if (line.startsWith(")")) grouped = false;
      else head = GROUPED.exec(line);
    } else if (/^type\s*\(/.test(line)) grouped = true;
    else head = DECLARATION.exec(line);
    if (head === null) continue;
    const [, name = "", rest = ""] = head;
    const declared = [line];
    for (let depth = scan(line).depth; depth > 0 && i + 1 < lines.length; ) {
      i++;
      declared.push(lines[i] ?? "");
      depth += scan(lines[i] ?? "").depth;
    }
    if (ALIAS.test(rest)) continue;
    const struct = /^struct\s*\{/.test(rest.replace(TYPE_PARAMETERS, "").trim());
    found.push({ name, fields: struct ? structFields(declared) : undefined });
  }
  return found;
}

/** The names encoding/json gives the members of a struct: a field's json tag name, else its own
 * name where it is exported, none for a `json:"-"`; and the members of an embedded struct the file
 * declares. `open` where it embeds a type the file does not declare, whose members it cannot
 * read. */
function jsonMembers(
  struct: Declaration,
  declared: Map<string, Declaration>,
  seen: Set<string>
): { names: Set<string>; open: boolean } {
  const names = new Set<string>();
  let open = false;
  for (const field of struct.fields ?? []) {
    const json = JSON_KEY.exec(field.tag)?.[1];
    if (json === "-") continue;
    const tagged = json?.split(",")[0] ?? "";
    if (field.names.length > 0) {
      for (const name of field.names) if (EXPORTED.test(name)) names.add(tagged || name);
    } else if (tagged !== "") names.add(tagged);
    else {
      const typeName = field.type.replace(/^\*/, "").replace(/\[.*$/, "");
      const embedded = declared.get(typeName);
      if (embedded === undefined) open = true;
      else if (embedded.fields === undefined) {
        if (EXPORTED.test(typeName)) names.add(typeName);
      } else if (!seen.has(typeName)) {
        const inner = jsonMembers(embedded, declared, new Set([...seen, typeName]));
        for (const name of inner.names) names.add(name);
        open ||= inner.open;
      }
    }
  }
  return { names, open };
}

/** The component schemas of an emitted document, by name. */
export type Components = Record<string, unknown>;

/** The names of `components` that the gofmt-formatted Go file `text` declares a type of: by name,
 * the type's own with its first letter upper-cased, and by shape. A struct matches a component
 * whose properties are its JSON members (jsonMembers), or hold them where it embeds a type the
 * file does not declare; another named type matches a component with no properties. */
export function carriedTypes(text: string, components: Components): string[] {
  const found = declarations(text);
  const declared = new Map(found.map((declaration) => [declaration.name, declaration]));
  return found.flatMap((declaration) => {
    const name = declaration.name.charAt(0).toUpperCase() + declaration.name.slice(1);
    if (!Object.hasOwn(components, name)) return [];
    const schema = components[name];
    const properties =
      schema !== null && typeof schema === "object" ? Reflect.get(schema, "properties") : undefined;
    const keys = new Set(
      properties !== null && typeof properties === "object" ? Object.keys(properties) : []
    );
    if (declaration.fields === undefined) return properties === undefined ? [name] : [];
    const members = jsonMembers(declaration, declared, new Set([declaration.name]));
    const within = [...members.names].every((member) => keys.has(member));
    return within && (members.open || members.names.size === keys.size) ? [name] : [];
  });
}

/** The component schemas of the OpenAPI document at `path`: none where no file is there, or the
 * file is no JSON or declares none. */
function componentSchemas(path: string): Components {
  if (!existsSync(path)) return {};
  let document: unknown;
  try {
    document = JSON.parse(readFileSync(path, "utf8"));
  } catch {
    return {};
  }
  const components =
    document !== null && typeof document === "object"
      ? Reflect.get(document, "components")
      : undefined;
  const schemas =
    components !== null && typeof components === "object"
      ? Reflect.get(components, "schemas")
      : undefined;
  return schemas !== null && typeof schemas === "object" ? { ...schemas } : {};
}

/** Whether a repository file lies under one of `patterns`: a file a glob matches, the file a path
 * names or a file under the directory it names. */
export function coveredBy(root: string, patterns: string[]): (file: string) => boolean {
  const globbed = new Set(patterns.filter(isGlob).flatMap((pattern) => expandGlob(root, pattern)));
  const named = patterns.filter((pattern) => !isGlob(pattern));
  return (file) =>
    globbed.has(file) || named.some((path) => file === path || file.startsWith(`${path}/`));
}

/** Each Go file of an emitter step's Go closure that declares a type the step's document, which
 * the check wrote under `out`, carries as a component schema, and that no source path of the
 * step's entry covers. A file a step wrote is read as that step wrote it. */
export function sourcePathProblems(root: string, out: string, entries: Entry[]): Problem[] {
  const problems: Problem[] = [];
  const closures = new Map<string, string[] | string>();
  for (const entry of entries) {
    const id = entry.id ?? fileId(entry);
    const covered = coveredBy(root, entry.source?.paths ?? []);
    for (const step of entry.steps) {
      if (step.kind !== "emitter" || step.inputs.go_closure === undefined) continue;
      const documents = step.outputs
        .map(({ path }) => ({ path, components: componentSchemas(join(out, path)) }))
        .filter(({ components }) => Object.keys(components).length > 0);
      if (documents.length === 0) continue;
      const key = JSON.stringify([step.inputs.go_closure, step.cwd ?? ".", step.env ?? {}]);
      let files = closures.get(key);
      if (files === undefined) {
        try {
          files = goSourceFiles(root, step);
        } catch (error) {
          files = error instanceof Error ? error.message : String(error);
        }
        closures.set(key, files);
      }
      if (typeof files === "string") {
        problems.push({
          kind: "register",
          entry: id,
          message: `${id}: step ${step.id}: its Go closure is unknown, so its source paths are unchecked: ${files}`,
        });
        continue;
      }
      for (const file of files) {
        if (covered(file)) continue;
        const text = readFileSync(join(existsSync(join(out, file)) ? out : root, file), "utf8");
        const carried = new Set<string>();
        const carriers: string[] = [];
        for (const { path, components } of documents) {
          const names = carriedTypes(text, components);
          if (names.length > 0) carriers.push(path);
          for (const name of names) carried.add(name);
        }
        if (carried.size === 0) continue;
        const schemas = carried.size === 1 ? "a component schema" : "component schemas";
        problems.push({
          kind: "register",
          entry: id,
          file,
          message: `${id}: ${file} declares ${[...carried].join(", ")}, ${schemas} of ${carriers.join(" and ")} by name and shape, and no source path covers it: name it in source.paths`,
        });
      }
    }
  }
  return problems;
}
