/**
 * The files of a probe run that collect.ts and compare.ts both read, in the output directory the
 * runners write to.
 */
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

export type Block = "list_item" | "blockquote" | null;

/** The writers the probe runs, in the order collect.ts puts their Markdown in allmd.json. */
export const WRITERS = ["go", "headless", "live"] as const;
export type Writer = (typeof WRITERS)[number];

/** The key of allmd-index.json for a writer's Markdown at a label. */
export function writingKey(writer: Writer, label: string): string {
  return `${writer}-${label}`;
}

/** A ProseMirror node's JSON, as far as the probe reads it. */
export interface DocNode {
  readonly type: string;
  readonly text?: string;
  readonly marks?: readonly { readonly type: string }[];
  readonly content?: readonly DocNode[];
}

/**
 * A tree that gen-trees.ts, gen-u0085-trees.ts or gen-first-set.ts writes, as far as the probe
 * reads it.
 */
export interface ProbeTree {
  readonly name: string;
  readonly block: Block;
  readonly doc: DocNode;
  readonly params: { readonly shape: string };
}

/**
 * One tree's entry of js-<label>-<from>.json, which
 * tests/fixtures/touching-marks-probe/writers.probe.ts writes.
 */
export interface Writings {
  readonly name: string;
  readonly built?: DocNode;
  readonly headless?: string;
  readonly live?: string;
}

export function readJson<T>(path: string): T {
  return JSON.parse(readFileSync(path, "utf8")) as T;
}

/** Every entry of <out>/js-<label>-<from>.json, the files in the order of <from>. */
export function readWritings(out: string, label: string): Writings[] {
  const prefix = `js-${label}-`;
  return readdirSync(out)
    .filter((file) => file.startsWith(prefix) && /^\d+\.json$/.test(file.slice(prefix.length)))
    .map((file) => ({ file, from: Number.parseInt(file.slice(prefix.length), 10) }))
    .sort((a, b) => a.from - b.from)
    .flatMap(({ file }) => readJson<Writings[]>(join(out, file)));
}
