import {
  HARD_BREAK_PIECE,
  referenceReading,
  type WordsPiece,
  wordsFormatting,
  wordsPieceUnder,
} from "@legion/contracts/dispatch-mentions";
import type { DOMSerializer, Mark, Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { RenderSpecWithAttrs } from "./display-decorations";

export interface ReferenceCandidate {
  readonly start: number;
  readonly end: number;
  readonly key: string;
}

export interface OfferedReference {
  readonly key: string;
  readonly mention: boolean;
}

export interface ReferenceTarget {
  readonly href?: string;
  readonly path?: string;
  readonly reference?: string;
  readonly title: string;
  readonly status?: string;
  readonly label?: string;
  readonly length?: number;
}

export interface EditorReferences extends ReferenceTitles {
  readonly targets: ReadonlyMap<string, ReferenceTarget | null>;
  readonly mentions: ReadonlyMap<string, ReferenceTarget | null>;
  onKeys(keys: readonly OfferedReference[]): void;
}

export type TitleAnswers = Pick<ReadonlyMap<string, ReferenceTarget | null>, "get">;

export interface ReferenceTitles {
  scan(text: string): readonly ReferenceCandidate[];
  readonly targets: TitleAnswers;
  readonly mentions: TitleAnswers;
  statusMark(document: Document, status: string): Element;
}

export const REFERENCE_TEXT_CLASS = "dispatch-reference-text";
export const REFERENCE_TITLE_CLASS = "dispatch-reference";

const LINK_MASK = "<";
const CODE_MASK = "`";

function maskFor(marks: readonly Mark[]): string | undefined {
  return marks.some((mark) => mark.type.spec.code === true) ? CODE_MASK : undefined;
}

function linkOf(marks: readonly Mark[]): Mark | undefined {
  return marks.find((mark) => mark.type.name === "link");
}

interface LinkRun {
  readonly mark: Mark;
  readonly start: number;
  readonly pieces: WordsPiece[];
  end: number;
  text: string;
}

export interface TextblockCandidate extends ReferenceCandidate {
  readonly mention: boolean;
  readonly marks: readonly Mark[];
}

export function textblockCandidates(
  block: ProseMirrorNode,
  scan: ReferenceTitles["scan"]
): TextblockCandidate[] {
  let text = "";
  const runs: LinkRun[] = [];
  block.forEach((child, offset, index) => {
    if (!child.isText) {
      const leaf = child.type.spec.leafText?.(child);
      text += leaf?.length === child.nodeSize ? leaf : LINK_MASK.repeat(child.nodeSize);
      const last = runs.at(-1);
      const next = block.maybeChild(index + 1);
      if (
        child.type.name === "hardbreak" &&
        last !== undefined &&
        last.end === offset &&
        next?.isText === true &&
        last.mark.isInSet(next.marks)
      ) {
        last.end += child.nodeSize;
        last.text += " ";
        last.pieces.push(HARD_BREAK_PIECE);
      }
      return;
    }
    const childText = child.text ?? "";
    const link = linkOf(child.marks);
    if (link !== undefined) {
      const last = runs.at(-1);
      if (last !== undefined && last.end === offset && last.mark.eq(link)) {
        last.end += childText.length;
        last.text += childText;
        last.pieces.push(wordsPieceUnder(child.marks));
      } else {
        runs.push({
          end: offset + childText.length,
          mark: link,
          pieces: [wordsPieceUnder(child.marks)],
          start: offset,
          text: childText,
        });
      }
      text += LINK_MASK.repeat(childText.length);
      return;
    }
    const mask = maskFor(child.marks);
    text += mask === undefined ? childText : mask.repeat(childText.length);
  });

  const found: Omit<TextblockCandidate, "marks">[] = [];
  let reached = 0;
  for (const candidate of scan(text)) {
    if (
      candidate.start < reached ||
      candidate.end <= candidate.start ||
      candidate.end > text.length
    ) {
      continue;
    }
    reached = candidate.end;
    found.push({ ...candidate, mention: false });
  }
  for (const run of runs) {
    const href = run.mark.attrs.href;
    if (typeof href !== "string") continue;
    const reads = referenceReading({
      address: href,
      party: true,
      words: run.text,
      wordsFormatting: wordsFormatting(run.pieces),
    });
    if (reads === "words") continue;
    const [only, ...others] = scan(href);
    if (only !== undefined && others.length === 0 && only.start === 0 && only.end === href.length) {
      found.push({ end: run.end, key: only.key, mention: reads === "mention", start: run.start });
    }
  }

  found.sort((one, other) => one.start - other.start);
  return found.map((candidate) => ({
    ...candidate,
    marks:
      block.childAfter(candidate.start).node?.marks.filter((mark) => mark.type.name !== "link") ??
      [],
  }));
}

export function readsReferences(block: ProseMirrorNode): boolean {
  return block.isTextblock && block.type.spec.code !== true;
}

export function titleOf(
  titles: Pick<ReferenceTitles, "mentions" | "targets">,
  candidate: Pick<TextblockCandidate, "key" | "mention">
): ReferenceTarget | null | undefined {
  return (candidate.mention ? titles.mentions : titles.targets).get(candidate.key);
}

export function titleEnd(from: number, to: number, target: ReferenceTarget): number {
  return target.length === undefined ? to : Math.min(to, from + target.length);
}

export function drawReferenceTitle(
  document: Document,
  target: ReferenceTarget,
  statusMark: ReferenceTitles["statusMark"],
  inLink = false
): HTMLElement {
  const { href, label, status, title } = target;
  const drawn = document.createElement(href === undefined || inLink ? "span" : "a");
  drawn.className = REFERENCE_TITLE_CLASS;
  if (href !== undefined) {
    if (!inLink) drawn.setAttribute("role", "link");
    drawn.dataset.dispatchHref = href;
    if (target.reference !== undefined) drawn.dataset.dispatchRef = target.reference;
    if (!inLink && target.path !== undefined) drawn.setAttribute("href", target.path);
  }
  if (label !== undefined) {
    drawn.setAttribute("aria-label", label);
  }
  if (status !== undefined) {
    drawn.append(statusMark(document, status), " ");
  }
  drawn.append(title);
  return drawn;
}

interface DrawnCandidate {
  readonly candidate: TextblockCandidate;
  readonly end: number;
  readonly target: ReferenceTarget;
}

function drawnCandidates(block: ProseMirrorNode, titles: ReferenceTitles): DrawnCandidate[] {
  if (!readsReferences(block)) return [];
  const drawn = [];
  for (const candidate of textblockCandidates(block, titles.scan)) {
    const target = titleOf(titles, candidate);
    if (!target) continue;
    const end = titleEnd(candidate.start, candidate.end, target);
    if (end > candidate.start) drawn.push({ candidate, end, target });
  }
  return drawn;
}

export function serializeWithTitles(
  doc: ProseMirrorNode,
  serializer: DOMSerializer,
  renderSpec: RenderSpecWithAttrs,
  titles: ReferenceTitles,
  document: Document,
  title: (target: ReferenceTarget, inLink: boolean) => Node
): DocumentFragment {
  const inMarks = (inner: Node, marks: readonly Mark[], inline: boolean): Node => {
    let outer = inner;
    for (let at = marks.length - 1; at >= 0; at -= 1) {
      const mark = marks[at];
      const markToDOM = mark === undefined ? undefined : serializer.marks[mark.type.name];
      if (mark === undefined || markToDOM === undefined) continue;
      const wrap = renderSpec(document, markToDOM(mark, inline), null, mark.attrs);
      (wrap.contentDOM ?? wrap.dom).appendChild(outer);
      outer = wrap.dom;
    }
    return outer;
  };
  const opened = (node: ProseMirrorNode): { outer: Node; content: HTMLElement | null } => {
    const toDOM = serializer.nodes[node.type.name];
    if (toDOM === undefined) return { content: null, outer: serializer.serializeNode(node) };
    const { contentDOM, dom } = renderSpec(document, toDOM(node), null, node.attrs);
    return { content: contentDOM ?? null, outer: inMarks(dom, node.marks, node.isInline) };
  };
  const drawnOf = new Map<ProseMirrorNode, DrawnCandidate[]>();
  const drawnIn = (block: ProseMirrorNode): DrawnCandidate[] => {
    let drawn = drawnOf.get(block);
    if (drawn === undefined) {
      drawn = drawnCandidates(block, titles);
      drawnOf.set(block, drawn);
    }
    return drawn;
  };
  const holdsTitles = (node: ProseMirrorNode): boolean => {
    let holds = false;
    node.descendants((child) => {
      if (holds) return false;
      if (!child.isTextblock) return true;
      holds = drawnIn(child).length > 0;
      return false;
    });
    return holds;
  };
  const append = (parent: Node, node: ProseMirrorNode): void => {
    if (node.isTextblock) {
      const drawn = drawnIn(node);
      const { content, outer } = drawn.length === 0 ? { content: null, outer: null } : opened(node);
      if (outer === null || content === null) {
        parent.appendChild(serializer.serializeNode(node));
        return;
      }
      let at = 0;
      for (const { candidate, end, target } of drawn) {
        if (candidate.start > at) {
          content.appendChild(serializer.serializeFragment(node.content.cut(at, candidate.start)));
        }
        const link = linkOf(node.childAfter(candidate.start).node?.marks ?? []);
        const marks = link?.addToSet(candidate.marks) ?? candidate.marks;
        content.appendChild(inMarks(title(target, link !== undefined), marks, true));
        const hidden = document.createElement("span");
        hidden.className = REFERENCE_TEXT_CLASS;
        hidden.appendChild(serializer.serializeFragment(node.content.cut(candidate.start, end)));
        content.appendChild(hidden);
        at = end;
      }
      if (at < node.content.size) {
        content.appendChild(serializer.serializeFragment(node.content.cut(at)));
      }
      parent.appendChild(outer);
      return;
    }
    if (node.isLeaf || !holdsTitles(node)) {
      parent.appendChild(serializer.serializeNode(node));
      return;
    }
    const { content, outer } = opened(node);
    if (content === null) {
      parent.appendChild(outer);
      return;
    }
    node.forEach((child) => {
      append(content, child);
    });
    parent.appendChild(outer);
  };
  const fragment = document.createDocumentFragment();
  doc.forEach((child) => {
    append(fragment, child);
  });
  return fragment;
}
