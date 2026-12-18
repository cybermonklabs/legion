import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { BlockSchema } from "../src/block-schema.js";
import { BLOCK_ID_ATTR } from "../src/lib-headless.js";

export const serverBlockSchema: BlockSchema = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
);

/** The server's schema one version on, where editors may create native math and draw math fences. */
export const mathBlockSchema: BlockSchema = {
  ...serverBlockSchema,
  version: serverBlockSchema.version + 1,
};

/** The sha256 of a reading's JSON with every block id taken out, which no two readings mint
 *  alike. */
export function readingDigest(doc: ProseMirrorNode): string {
  const json = JSON.stringify(doc.toJSON(), (key, value) =>
    key === BLOCK_ID_ATTR ? undefined : value
  );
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
