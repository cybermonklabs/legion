/**
 * The marks Go's reader refuses, dropped where a document is imported.
 *
 * Go's reader of a Dispatch document refuses a text's mark that its textblock does not allow, and
 * one whose attribute value nests more arrays and objects inside one another than
 * `maxMarkAttrNesting` (`CheckMark`, `packages/envoy/internal/dispatch/pmdoc/membership.go`), and
 * the server refuses a page's update that inserts such a mark, which closes the page.
 * y-prosemirror writes each mark to the shared Yjs document as the editor holds it, so the editor
 * must not hold such a mark at all. An import can build one. A fenced code block's proof metadata
 * (` ```lang proof:<base64 JSON> `) names its marks' types and attributes as JSON, and
 * `proof-sdk-upstream`'s code-block schema opens each of them unchecked (`codeBlockSchemaExt`),
 * whatever type it names; and `setDocumentJSON` writes whatever mark the tree it is handed names
 * (`./document-json.ts`). ProseMirror's own node constructors check neither rule.
 *
 * A mark's place is the one ProseMirror's schema gives it (`NodeType.allowsMarkType`), which is
 * `CheckMark`'s for each textblock of the Proof schema: every mark in a paragraph or a heading,
 * Proof's five marks alone in a code block. A frontmatter allows no mark here, where `CheckMark`
 * admits any on its text, so this drops more than the server refuses there, never less.
 *
 * Every import seam that reads no DOM applies it beside `withoutLeafMarks`
 * (`src/lib-headless.ts`'s `parseMarkdown`, and `src/lib.ts`'s shared `parserCtx`, `setMarkdown`
 * and `setDocumentJSON`): a refused mark is dropped, and its text is kept with every other mark it
 * carries. A paste of HTML needs none: ProseMirror's DOM parser puts a mark only where its parent
 * allows it, and reads every attribute as the string a DOM attribute holds.
 *
 * The walk builds its result with `node.mark` and `node.copy`, as `./leaf-marks.ts` does and for
 * the same reason: `Node.fromJSON` and `doc.check()` validate attributes that ordinary documents
 * hold outside their declared types.
 */
import {
  Fragment,
  type Mark,
  type NodeType,
  type Node as ProseMirrorNode,
} from "@milkdown/kit/prose/model";

/**
 * How many arrays and objects one attribute value of a mark may nest inside one another: pmdoc's
 * `maxMarkAttrNesting` (`packages/envoy/internal/dispatch/pmdoc/nesting.go`). ygo stores a mark as
 * one value, the map of its attributes, nested at most 100 deep, so each attribute's value nests
 * one level less.
 */
const maxMarkAttrNesting = 99;

/**
 * Whether `value` nests more than `limit` arrays and objects inside one another: a scalar nests
 * none, and `[]` or `{}` one. It is pmdoc's `nestsPast`, and like it goes no deeper than the first
 * array or object past `limit`, so a value nested ever deeper is judged at the same depth.
 */
function nestsPast(value: unknown, limit: number): boolean {
  if (typeof value !== "object" || value === null) return false;
  if (limit < 1) return true;
  for (const item of Array.isArray(value) ? value : Object.values(value)) {
    if (nestsPast(item, limit - 1)) return true;
  }
  return false;
}

/** Whether one of `mark`'s attribute values, each judged on its own, nests past
 *  `maxMarkAttrNesting`. */
function nestsTooDeep(mark: Mark): boolean {
  for (const name in mark.attrs) {
    if (nestsPast(mark.attrs[name], maxMarkAttrNesting)) return true;
  }
  return false;
}

/** `marks`, a child's of a `parent` node, without each one Go's reader refuses there: one `parent`
 *  does not allow (`NodeType.allowedMarks`, which answers the same array when it drops none), and
 *  one whose attribute nests too deep. The same array when it refuses none. */
function admitted(parent: NodeType, marks: readonly Mark[]): readonly Mark[] {
  const allowed = parent.allowedMarks(marks);
  return allowed.some(nestsTooDeep) ? allowed.filter((mark) => !nestsTooDeep(mark)) : allowed;
}

/**
 * `doc` with every mark removed that Go's reader refuses, its text kept; the input is returned
 * unchanged - the same node, allocating nothing - when it carries none, which is every document
 * but a crafted one.
 */
export function withoutRefusedMarks(doc: ProseMirrorNode): ProseMirrorNode {
  // Children are copied only once a child below has changed, as in `withoutLeafMarks`; the copy
  // joins text nodes a dropped mark had kept apart (`Fragment.fromArray`).
  let children: ProseMirrorNode[] | null = null;
  for (let index = 0; index < doc.childCount; index += 1) {
    const child = doc.child(index);
    const inner = withoutRefusedMarks(child);
    const marks = admitted(doc.type, child.marks);
    const next = marks === child.marks ? inner : inner.mark(marks);
    if (next === child) {
      children?.push(child);
      continue;
    }
    if (children === null) {
      children = [];
      for (let earlier = 0; earlier < index; earlier += 1) children.push(doc.child(earlier));
    }
    children.push(next);
  }
  return children === null ? doc : doc.copy(Fragment.fromArray(children));
}
