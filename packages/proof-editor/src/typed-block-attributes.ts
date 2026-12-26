/*
 * `creatable`, `knownNames`, `parseAttribute`, `TypedAttributeValue`, `absentAsNullSince`,
 * `writtenDefault`, `directiveAttrs` and `typedBlockRefusal` are moved from `src/block-schema.ts`,
 * a copy of the `sjawhar/proof-sdk` fork's file at commit
 * 24a5fc94915cda5704897c497af6312c140db40d, with the edits `docs/copied-files.md` lists (95).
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

const absentAsNullSince = 6;

export function writtenDefault(
  attribute: BlockAttributeSchema,
  version: number
): TypedAttributeValue {
  if (!creatable(version, attribute)) return null;
  if (attribute.default === undefined && (attribute.since ?? 1) >= absentAsNullSince) return null;
  return attribute.server ? undefined : attribute.default;
}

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
