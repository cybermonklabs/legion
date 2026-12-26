import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

export type Block = "list_item" | "blockquote" | null;

export const WRITERS = ["go", "headless", "live"] as const;
export type Writer = (typeof WRITERS)[number];

export function writingKey(writer: Writer, label: string): string {
  return `${writer}-${label}`;
}

export interface DocNode {
  readonly type: string;
  readonly text?: string;
  readonly marks?: readonly { readonly type: string }[];
  readonly content?: readonly DocNode[];
}

export interface ProbeTree {
  readonly name: string;
  readonly block: Block;
  readonly doc: DocNode;
  readonly params: { readonly shape: string };
}

export interface Writings {
  readonly name: string;
  readonly built?: DocNode;
  readonly headless?: string;
  readonly live?: string;
}

export function readJson<T>(path: string): T {
  return JSON.parse(readFileSync(path, "utf8")) as T;
}

export function readWritings(out: string, label: string): Writings[] {
  const prefix = `js-${label}-`;
  return readdirSync(out)
    .filter((file) => file.startsWith(prefix) && /^\d+\.json$/.test(file.slice(prefix.length)))
    .map((file) => ({ file, from: Number.parseInt(file.slice(prefix.length), 10) }))
    .sort((a, b) => a.from - b.from)
    .flatMap(({ file }) => readJson<Writings[]>(join(out, file)));
}
