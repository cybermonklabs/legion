// Schema identity ignores names and annotations, but keeps validation keywords and literal data.
import { createHash } from "node:crypto";
import { pointerValue, SCHEMA_KEYWORDS } from "./report";

type ObjectValue = Record<string, unknown>;
const object = (value: unknown): value is ObjectValue =>
  value !== null && typeof value === "object" && !Array.isArray(value);
const annotations = ["title", "description", "examples", "default"];

/** Computes shape fingerprints one document at a time. A local reference is its target's shape;
 * a back-reference is its position among the containing schemas, never its component name.
 * Hashing child shapes avoids expanding a shared reference into a large repeated JSON string. */
export function schemaShapes(document: ObjectValue): (pointer: string) => string {
  const memo = new Map<object, string>();
  const resolving = new Set<object>();
  const hash = (value: unknown) => createHash("sha256").update(JSON.stringify(value)).digest("hex");
  const data = (value: unknown): unknown =>
    Array.isArray(value)
      ? value.map(data)
      : object(value)
        ? Object.fromEntries(
            Object.keys(value)
              .sort()
              .map((key) => [key, data(value[key])])
          )
        : value;
  const visit = (value: unknown, stack: object[]): { shape: string; cyclic: boolean } => {
    if (!object(value)) return { shape: hash(data(value)), cyclic: false };
    const at = stack.indexOf(value);
    if (at >= 0) return { shape: hash(["cycle", at]), cyclic: true };
    const known = memo.get(value);
    if (known !== undefined) return { shape: known, cyclic: false };
    const next = [...stack, value];
    let cyclic = false;
    const child = (node: unknown) => {
      const result = visit(node, next);
      cyclic ||= result.cyclic;
      return result.shape;
    };
    const fields: Record<string, unknown> = {};
    for (const key of Object.keys(value).sort()) {
      if (annotations.includes(key) || key.startsWith("x-") || key === "$ref") continue;
      const item = value[key];
      if (SCHEMA_KEYWORDS.named.includes(key) && object(item))
        fields[key] = Object.fromEntries(
          Object.keys(item)
            .sort()
            .map((name) => [name, child(item[name])])
        );
      else if (SCHEMA_KEYWORDS.list.includes(key) && Array.isArray(item))
        fields[key] = item.map(child);
      else if (SCHEMA_KEYWORDS.one.includes(key)) fields[key] = child(item);
      else fields[key] = data(item);
    }
    let shape: string;
    if (typeof value.$ref === "string") {
      if (!value.$ref.startsWith("#"))
        throw new Error(`a schema refers outside its document: ${value.$ref}`);
      const target = pointerValue(document, value.$ref);
      if (target === undefined) throw new Error(`the document has no schema at ${value.$ref}`);
      // A reference adds no schema nesting level; spelling it inline has the same cycle positions.
      if (resolving.has(value)) return { shape: hash(["cycle", stack.length]), cyclic: true };
      resolving.add(value);
      const result = visit(target, stack);
      resolving.delete(value);
      cyclic ||= result.cyclic;
      shape =
        Object.keys(fields).length === 0
          ? result.shape
          : hash(["reference with siblings", result.shape, fields]);
    } else shape = hash(["schema", fields]);
    if (!cyclic) memo.set(value, shape);
    return { shape, cyclic };
  };
  return (pointer) => {
    const schema = pointerValue(document, pointer);
    if (schema === undefined) throw new Error(`the document has no schema at ${pointer}`);
    return visit(schema, []).shape;
  };
}
