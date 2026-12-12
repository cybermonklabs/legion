/**
 * Which assembly of the engine a function belongs to: each write `createHeadlessProof` returns
 * (./lib-headless.ts), each parse made from one under a soft-break policy (`assemblyParse`), and
 * each guard around such a parse (`guardedParse`), under the options the assembly was built with.
 * The live editor's handle answers it for the functions Milkdown's `parserCtx` and
 * `serializerCtx` hold (./lib.ts, `markdownAssembly`), so a browser check reads from the page which
 * parser and writer the editor runs. It is an identity and holds no parse or write: no caller
 * reaches the engine through it.
 */

import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { HeadlessProofEditor, HeadlessProofOptions } from "./lib-headless.js";
import type { SoftBreaks } from "./markdown-policies.js";

/** One assembly, as a function of it is answered. */
export interface MarkdownAssembly {
  /** The assembly's number among those this page built, from 1. */
  readonly assembly: number;
  /** The options `createHeadlessProof` built the assembly with. */
  readonly options: Readonly<HeadlessProofOptions>;
  /** A parse's soft-break policy; absent for the write. */
  readonly softBreaks?: SoftBreaks | "inline";
  /** Present where a guard checks what the parse answers (`guardedParse`). */
  readonly guarded?: true;
}

type Parse = (markdown: string) => ProseMirrorNode;

const assemblies = new WeakMap<object, MarkdownAssembly>();
let built = 0;

/** Records `serialize`, the write of an assembly `createHeadlessProof` just built with
 *  `options`. */
export function registerAssembly(
  serialize: HeadlessProofEditor["serializeMarkdown"],
  options: HeadlessProofOptions
): void {
  built += 1;
  assemblies.set(
    serialize,
    Object.freeze({ assembly: built, options: Object.freeze({ ...options }) })
  );
}

/** The assembly `value` is the write of, a parse of, or a guard around a parse of; `undefined` for
 *  any other value. */
export function markdownAssemblyOf(value: unknown): MarkdownAssembly | undefined {
  return typeof value === "function" ? assemblies.get(value) : undefined;
}

/** `engine`'s parse under `softBreaks`, as one function of its assembly. */
export function assemblyParse(
  engine: Pick<HeadlessProofEditor, "parseMarkdown" | "serializeMarkdown">,
  softBreaks: SoftBreaks | "inline"
): Parse {
  const parse: Parse = (markdown) => engine.parseMarkdown(markdown, softBreaks);
  const assembly = assemblies.get(engine.serializeMarkdown);
  if (assembly !== undefined) assemblies.set(parse, Object.freeze({ ...assembly, softBreaks }));
  return parse;
}

/** `parse`, with `guard` called on each document it answers before it is answered: a function of
 *  `parse`'s assembly, where it has one. */
export function guardedParse(parse: Parse, guard: (doc: ProseMirrorNode) => void): Parse {
  const guarded: Parse = (markdown) => {
    const doc = parse(markdown);
    guard(doc);
    return doc;
  };
  const assembly = assemblies.get(parse);
  if (assembly !== undefined) {
    assemblies.set(guarded, Object.freeze({ ...assembly, guarded: true as const }));
  }
  return guarded;
}
