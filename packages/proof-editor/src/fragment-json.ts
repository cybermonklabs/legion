import * as Y from "yjs";

/** A node of ProseMirror's JSON, as a Yjs fragment holds it: no attribute default is filled in. */
export interface FragmentJSONNode {
  attrs?: Record<string, unknown>;
  content?: FragmentJSONNode[];
  marks?: { attrs?: Record<string, unknown>; type: string }[];
  text?: string;
  type: string;
}

/** The name y-prosemirror gives a mark that may overlap itself ends in `--` and an 8-character
 *  hash; the mark's own name is what comes before it (y-prosemirror's `yattr2markname`, which
 *  the package does not export). */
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

/**
 * The document that `fragment` holds, as ProseMirror's JSON, read from the Yjs types alone: each
 * element's name, attributes and children, and each text's runs with their marks. It reads no
 * schema and writes nothing to the document.
 *
 * It reads what y-prosemirror 1.3.7's `yXmlFragmentToProsemirrorJSON` reads. That version
 * deprecates it for `yXmlFragmentToProseMirrorRootNode`, which builds each node with a schema and,
 * as it reads, moves a text into the text before it and deletes from the shared document an
 * element whose node the schema refuses.
 */
export function fragmentJSON(fragment: Y.XmlFragment): FragmentJSONNode {
  return { content: fragment.toArray().flatMap(nodesOf), type: "doc" };
}

/** The document of `doc`'s fragment `prosemirror`, where the editor binds it, as `fragmentJSON`
 *  reads it. */
export function docJSON(doc: Y.Doc): FragmentJSONNode {
  return fragmentJSON(doc.getXmlFragment("prosemirror"));
}
