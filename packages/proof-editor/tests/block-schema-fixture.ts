import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Transform } from "@milkdown/kit/prose/transform";
import type { BlockSchema } from "../src/block-schema.js";
import { BLOCK_ID_ATTR } from "../src/lib-headless.js";

export const serverBlockSchema: BlockSchema = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
);

export function withoutBlockIds(doc: ProseMirrorNode): unknown {
  return JSON.parse(
    JSON.stringify(doc.toJSON(), (key, value) => (key === BLOCK_ID_ATTR ? undefined : value))
  );
}

export function emptyTask(
  doc: ProseMirrorNode,
  words: string
): readonly [emptied: ProseMirrorNode, plain: ProseMirrorNode] {
  let at = -1;
  doc.descendants((node, pos) => {
    if (node.isText && node.text === words) at = pos;
  });
  const item = doc.resolve(at).before(-1);
  const emptied = new Transform(doc).delete(at, at + words.length).doc;
  return [emptied, new Transform(emptied).setNodeAttribute(item, "checked", null).doc];
}

export function readingDigest(doc: ProseMirrorNode): string {
  const json = JSON.stringify(withoutBlockIds(doc));
  return new Bun.CryptoHasher("sha256").update(json).digest("hex");
}

export function blocks(node: ProseMirrorNode): [string, string][] {
  const out: [string, string][] = [];
  node.forEach((child) => {
    out.push([child.type.name, child.textContent]);
  });
  return out;
}

export function runs(node: ProseMirrorNode): { text: string; marks: string[] }[] {
  const out: { text: string; marks: string[] }[] = [];
  node.forEach((child) => {
    out.push({ text: child.text ?? "", marks: child.marks.map((mark) => mark.type.name) });
  });
  return out;
}
