/*
 * `creatable`, `knownNames`, `parseAttribute`, `TypedAttributeValue`, `absentAsNullSince`,
 * `writtenDefault`, `directiveAttrs` and `typedBlockRefusal` are moved from `src/block-schema.ts`,
 * a copy of the `sjawhar/proof-sdk` fork's file at commit
 * 24a5fc94915cda5704897c497af6312c140db40d, with the edits `docs/copied-files.md` lists (94).
 *
 * Under the fork's MIT License (its `LICENSE` file, as this package's `LICENSE`):
 *
 * MIT License
 *
 * Copyright (c) 2026 Every
 *
 * Permission is hereby granted, free of charge, to any person obtaining a copy
 * of this software and associated documentation files (the "Software"), to deal
 * in the Software without restriction, including without limitation the rights
 * to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
 * copies of the Software, and to permit persons to whom the Software is
 * furnished to do so, subject to the following conditions:
 *
 * The above copyright notice and this permission notice shall be included in all
 * copies or substantial portions of the Software.
 *
 * THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
 * IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
 * FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
 * AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
 * LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
 * OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
 * SOFTWARE.
 */

// No editor stack: the web app's held text reads typed blocks' openers through this module.
import type {
  BlockAttributeSchema,
  BlockElementVersions,
  BlockSchema,
  BlockTypeSchema,
} from "@legion/contracts";

import { assertScalarReference, parseBlockPointers } from "./block-pointers.js";
import { parseMinutesAttribute, parseWrittenMinutesAttribute } from "./minutes-attribute.js";

export function creatable(version: number, element: BlockElementVersions | undefined): boolean {
  return (element?.creatable_since ?? 1) <= version;
}

function knownNames(schema: BlockSchema): string {
  return [...schema.types]
    .map(({ name }) => name)
    .sort()
    .join(", ");
}

export function parseAttribute(
  typeName: string,
  name: string,
  attribute: BlockAttributeSchema,
  value: string,
  written = false
): string | boolean | number | string[] {
  switch (attribute.kind) {
    case "string":
    case "actor":
    case "timestamp":
      return value;
    case "ask":
    case "issue":
      assertScalarReference(typeName, name, attribute.kind, value);
      return value;
    case "bool":
      if (value !== "true" && value !== "false")
        throw new Error(
          `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must be true or false`
        );
      return value === "true";
    case "minutes":
      return written
        ? parseWrittenMinutesAttribute(typeName, name, value)
        : parseMinutesAttribute(typeName, name, value);
    case "enum":
      if (!attribute.choices?.includes(value)) {
        throw new Error(
          `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must be one of ${attribute.choices?.join(", ")}, got ${JSON.stringify(value)}`
        );
      }
      return value;
    case "string[]": {
      let values: unknown;
      try {
        values = JSON.parse(value);
      } catch {
        throw new Error(
          `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must be a JSON string array`
        );
      }
      if (!Array.isArray(values) || values.some((item) => typeof item !== "string")) {
        throw new Error(
          `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must be a JSON string array`
        );
      }
      return values;
    }
    case "block[]":
      return parseBlockPointers(typeName, name, value);
  }
}

export type TypedAttributeValue = string | boolean | number | readonly string[] | null | undefined;

/**
 * An attribute with no default introduced below this manifest version keeps its
 * unset key (`writtenDefault`). One introduced at this version or later holds null
 * when absent. y-prosemirror omits null attributes from new Yjs elements, so older
 * readers receive no unknown keys. An older reader rejects an unknown attribute
 * even when its key has no value.
 */
const absentAsNullSince = 6;

/**
 * The value a block that names none holds for `attribute`, in an editor of schema version
 * `version`, as the document service's writtenDefault reads it: the attribute's default, with
 * exceptions that hold none. A server attribute: the server writes it into a block or nobody does,
 * and a block it is not written into - an ask's `state` once the fleet keeps an answer on the ask's
 * node alone - is read without it, so an edit inside the block never writes a value for it into the
 * live document (y-prosemirror writes every attribute the editor's node holds into the shared one;
 * a node the editor creates, as a paste does, carries it as undefined, which y-prosemirror writes
 * as a key with no value and the server reads as null, so as absent: pmdoc's nullReadsAbsent).
 * And an attribute this editor may not create yet, and one with no default that manifest version
 * `absentAsNullSince` or a later one added, once the editor may create it, which hold null:
 * y-prosemirror omits null attributes from new Yjs elements, but writes undefined ones, and an
 * older reader that does not know the attribute rejects even an unset key. Each staged attribute
 * (its `creatable_since` above its `since`) is such an attribute, and so is one that its version
 * both reads and creates.
 */
export function writtenDefault(
  attribute: BlockAttributeSchema,
  version: number
): TypedAttributeValue {
  if (!creatable(version, attribute)) return null;
  if (attribute.default === undefined && (attribute.since ?? 1) >= absentAsNullSince) return null;
  return attribute.server ? undefined : attribute.default;
}

// An attribute whose `markdown` field is false (pmdoc `InMarkdown`) is never written into markdown,
// and markdown that names it is read as if it did not, since its value lives on the block's node.
// A write's parse (`written`) reads a value of an attribute the editor creates as a write sets it,
// as pmdoc's typedDirectiveRefusal does.
export function directiveAttrs(
  type: BlockTypeSchema,
  attrs: Record<string, string> | undefined,
  version: number,
  written = false
): Record<string, TypedAttributeValue> {
  const parsed: Record<string, TypedAttributeValue> = {};
  for (const [name, attribute] of Object.entries(type.attributes)) {
    const value = attribute.markdown === false ? undefined : attrs?.[name];
    parsed[name] =
      value === undefined
        ? writtenDefault(attribute, version)
        : parseAttribute(
            type.name,
            name,
            attribute,
            value,
            written && creatable(version, attribute)
          );
  }
  for (const name of Object.keys(attrs ?? {})) {
    if (name !== "id" && name !== "className" && !(name in type.attributes)) {
      throw new Error(
        `typed block ${JSON.stringify(type.name)} does not declare attribute ${JSON.stringify(name)}`
      );
    }
    if (name === "className") {
      throw new Error(
        `typed block ${JSON.stringify(type.name)} does not declare attribute "class"`
      );
    }
  }
  if (attrs?.id) parsed.blockId = attrs.id;
  return parsed;
}

export function typedBlockRefusal(
  schema: BlockSchema,
  node: { name?: string; attributes?: Record<string, string> },
  written = false
): string | undefined {
  const name = node.name ?? "";
  const type = schema.types.find((candidate) => candidate.name === name);
  if (!type)
    return `unknown typed block ${JSON.stringify(name)} (known types: ${knownNames(schema)})`;
  try {
    directiveAttrs(type, node.attributes, schema.version, written);
  } catch (error) {
    return (error as Error).message;
  }
  return undefined;
}
