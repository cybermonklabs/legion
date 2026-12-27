import type { Node as ProseMirrorNode, Schema } from "@milkdown/kit/prose/model";

export type DocumentMarkJSON = {
  readonly type: string;
  readonly attrs?: Record<string, unknown>;
};

export type DocumentJSON = {
  readonly type: string;
  readonly attrs?: Record<string, unknown>;
  readonly content?: readonly DocumentJSON[];
  readonly marks?: readonly DocumentMarkJSON[];
  readonly text?: string;
};

export function documentFromJSON(schema: Schema, json: DocumentJSON): ProseMirrorNode {
  const marks = json.marks?.map((mark) => {
    const markType = schema.marks[mark.type];
    if (markType === undefined) throw new RangeError(`this editor has no mark type "${mark.type}"`);
    return markType.create(mark.attrs);
  });
  if (json.type === "text") return schema.text(json.text ?? "", marks);
  const nodeType = schema.nodes[json.type];
  if (nodeType === undefined) throw new RangeError(`this editor has no node type "${json.type}"`);
  const content = json.content?.map((child) => documentFromJSON(schema, child));
  return nodeType.create(json.attrs, content, marks);
}
