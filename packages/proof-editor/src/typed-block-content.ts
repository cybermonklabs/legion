/*
 * `admittedAfterContent` and `typedBlockContent` are moved from `src/block-schema.ts`, a copy of
 * the `sjawhar/proof-sdk` fork's file at commit 24a5fc94915cda5704897c497af6312c140db40d, with the
 * edits `docs/copied-files.md` lists (95); the rest of this file is legion's own.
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

import type { BlockSchema, BlockTypeSchema } from "@legion/contracts";

export function admittedAfterContent(schema: BlockSchema, parent: string): string[] {
  return schema.types
    .filter((type) => type.parents?.includes(parent) === true)
    .map((type) => type.name);
}

export function typedBlockContent(type: BlockTypeSchema, admitted: readonly string[]): string {
  return [type.content, ...admitted.map((name) => `${name}*`)].join(" ");
}

export const BLOCK_GROUP_NODES: readonly string[] = [
  "paragraph",
  "heading",
  "blockquote",
  "code_block",
  "hr",
  "bullet_list",
  "ordered_list",
  "table",
  "footnote_definition",
  "frontmatter",
];

interface ContentTerm {
  readonly types: ReadonlySet<string>;
  readonly min: number;
  readonly max: number;
}

const TERM = /^([a-z_]+)([+*?]?)$/;

function contentTerms(schema: BlockSchema, type: BlockTypeSchema): ContentTerm[] {
  const expression = typedBlockContent(type, admittedAfterContent(schema, type.name));
  return expression.split(" ").map((token) => {
    const term = TERM.exec(token);
    if (term === null) {
      throw new Error(
        `typed block ${JSON.stringify(type.name)} has a content term this reader does not read: ${JSON.stringify(token)}`
      );
    }
    const [, name, quantifier] = term;
    const types =
      name === "block"
        ? new Set([
            ...BLOCK_GROUP_NODES,
            ...schema.types
              .filter((candidate) => (candidate.parents?.length ?? 0) === 0)
              .map((candidate) => candidate.name),
          ])
        : new Set([name]);
    return {
      max: quantifier === "" || quantifier === "?" ? 1 : Number.POSITIVE_INFINITY,
      min: quantifier === "" || quantifier === "+" ? 1 : 0,
      types,
    };
  });
}

export function contentFits(
  schema: BlockSchema,
  name: string,
  children: readonly string[]
): boolean {
  const type = schema.types.find((candidate) => candidate.name === name);
  if (type === undefined) return true;
  const terms = contentTerms(schema, type);
  let states = closed(
    terms,
    terms.map((term, index) => [index, term.min] as const)
  );
  for (const child of children) {
    const next: (readonly [number, number])[] = [];
    for (const [index, taken] of states) {
      const term = terms[index];
      if (term !== undefined && taken < term.max && term.types.has(child)) {
        next.push([index, Math.min(taken + 1, 2)]);
      }
    }
    states = closed(terms, next);
    if (states.length === 0) return false;
  }
  return true;
}

export function standsIn(schema: BlockSchema, name: string, holder: string | undefined): boolean {
  const parents = schema.types.find((candidate) => candidate.name === name)?.parents ?? [];
  return parents.length === 0 || (holder !== undefined && parents.includes(holder));
}

function closed(
  terms: readonly ContentTerm[],
  states: readonly (readonly [number, number])[]
): (readonly [number, number])[] {
  const all = [...states];
  for (let at = 0; at < all.length; at += 1) {
    const [index, taken] = all[at];
    const term = terms[index];
    if (term === undefined || taken < term.min) continue;
    if (!all.some(([other, count]) => other === index + 1 && count === 0)) {
      all.push([index + 1, 0]);
    }
  }
  return all;
}
