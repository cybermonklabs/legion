import * as Y from "yjs";

export interface FragmentJSONNode {
  attrs?: Record<string, unknown>;
  content?: FragmentJSONNode[];
  marks?: { attrs?: Record<string, unknown>; type: string }[];
  text?: string;
  type: string;
}

const HASHED_MARK_NAME = /(.*)(--[a-zA-Z0-9+/=]{8})$/;

interface TextRun {
  readonly insert: string;
  readonly attributes?: Record<string, Record<string, unknown>>;
}

function nodesOf(item: unknown): FragmentJSONNode[] {
  if (item instanceof Y.XmlText) {
    const runs: TextRun[] = item.toDelta();
    return runs.map(({ attributes, insert }) => {
      const text: FragmentJSONNode = { text: insert, type: "text" };
      if (attributes) {
        text.marks = Object.entries(attributes).map(([name, attrs]) => ({
          attrs,
          type: HASHED_MARK_NAME.exec(name)?.[1] ?? name,
        }));
      }
      return text;
    });
  }
  if (item instanceof Y.XmlElement) {
    const node: FragmentJSONNode = { type: item.nodeName };
    const attrs = item.getAttributes();
    if (Object.keys(attrs).length > 0) node.attrs = attrs;
    const children = item.toArray();
    if (children.length > 0) node.content = children.flatMap(nodesOf);
    return [node];
  }
  throw new Error("a Yjs fragment holds a type that is neither an element nor a text");
}

export function fragmentJSON(fragment: Y.XmlFragment): FragmentJSONNode {
  return { content: fragment.toArray().flatMap(nodesOf), type: "doc" };
}

export function docJSON(doc: Y.Doc): FragmentJSONNode {
  return fragmentJSON(doc.getXmlFragment("prosemirror"));
}
