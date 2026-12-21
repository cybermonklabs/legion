import {
  HARD_BREAK_PIECE,
  referenceReading,
  type WordsPiece,
  wordsFormatting,
  wordsPieceUnder,
} from "@legion/contracts/dispatch-mentions";
import type { DOMSerializer, Mark, Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { RenderSpecWithAttrs } from "./display-decorations";

/**
 * `@legion/proof-editor/reference-titles`: what the editor's reference titles are and how one is
 * drawn, with no editor, no view and no class of ProseMirror's own, so a host that draws a text
 * before its editor is built draws each reference exactly as the editor will
 * (`./reference-decorations.ts` draws the editor's from the same functions). It imports
 * ProseMirror's types alone: the host hands in the serializer it already holds.
 */

/** One reference the host's reader finds in a run of the editor's own text: `start` is the index
 *  of its first character, `end` one past its last, and `key` what the host resolves it by
 *  (`EditorReferences.targets`). Two candidates with the same key name the same target. */
export interface ReferenceCandidate {
  readonly start: number;
  readonly end: number;
  readonly key: string;
}

/** One distinct reference the document's candidates name, as the editor offers it to the host
 *  (`EditorReferences.onKeys`): `key` the reader's key for it, and `mention` whether a mention
 *  names it - a link whose words are a mention's (`@legion/contracts`'s `referenceReading`: they
 *  open with the mention sign, with no code among them and no formatting over a part of them)
 *  and whose whole address is that key - which the host answers in `EditorReferences.mentions`
 *  rather than in `targets`. A key both a mention and a candidate of another kind name is
 *  offered once as each. */
export interface OfferedReference {
  readonly key: string;
  readonly mention: boolean;
}

/** What a candidate resolves to: `href` is the `dispatch://` reference the drawn title carries as
 *  `data-dispatch-href` (the host's click handler and hover card read it), absent for a target
 *  that opens no page - a person, whom no page shows - whose title is drawn as words and no link;
 *  `title` the words the editor draws in place of the stored text; `status` an issue's status,
 *  whose mark (`EditorReferences.statusMark`) the editor draws before the title; `label` the
 *  drawn title's accessible name where the words drawn are not all it names - an issue drawn as
 *  its mark and its key, whose title the host gives here and the editor draws nowhere; and
 *  `length` how many
 *  of the candidate's characters, from its start, the title stands for, when that is fewer than
 *  all of them: the rest stay drawn as stored text (a `#q2-` whose question is q2 draws its
 *  title for `#q2` and keeps the `-`, so no character the reference does not name is ever hidden
 *  from the author who typed it). */
export interface ReferenceTarget {
  readonly href?: string;
  readonly title: string;
  readonly status?: string;
  readonly label?: string;
  readonly length?: number;
}

/** The host's side of the editor's reference titles, the whole of it in one value, as
 *  `ChangeDecorations` carries a whole change set: the reader that says what a run of text cites,
 *  what each candidate resolves to, and the callback that asks for the rest.
 *  `ProofEditorHandle.setReferences` replaces the last one. */
export interface EditorReferences extends ReferenceTitles {
  /** What each candidate key resolves to; a key absent from the map or mapped to `null` stays
   *  drawn as the words the author wrote. */
  readonly targets: ReadonlyMap<string, ReferenceTarget | null>;
  /** What a mention of each key draws (`OfferedReference.mention`), by the same terms as
   *  `targets`: the host answers a key only where its address names a party it draws by name,
   *  as `@legion/contracts`'s `mentionName` writes one, and every other mention keeps the words
   *  its author wrote. */
  readonly mentions: ReadonlyMap<string, ReferenceTarget | null>;
  /** Called with the distinct references the document's candidates name, sorted by key and a
   *  key's plain candidate before its mention, whenever that set changes, so the host resolves
   *  exactly what the document holds. */
  onKeys(keys: readonly OfferedReference[]): void;
}

/** What a candidate key, or a mention's, resolves to (`ReferenceTitles.targets`): a key it
 *  answers undefined or `null` for stays drawn as the words the author wrote. */
export type TitleAnswers = Pick<ReadonlyMap<string, ReferenceTarget | null>, "get">;

/** What drawing the titles takes: the reader, the answers and the status mark of
 *  `EditorReferences`, without the callback that asks for more, and with answers that need only
 *  be read key by key. A host that draws a text before its editor is built hands one to
 *  `serializeWithTitles`. */
export interface ReferenceTitles {
  /** Every reference candidate in `text`, in order and not overlapping. The text is one text
   *  block's, with code and a link's own text masked out; the same text must answer the same
   *  candidates, since the editor re-reads a block only when an edit touches it. */
  scan(text: string): readonly ReferenceCandidate[];
  /** What each candidate key resolves to. */
  readonly targets: TitleAnswers;
  /** What a mention of each key draws (`OfferedReference.mention`). */
  readonly mentions: TitleAnswers;
  /** The mark of `status`, as an element of `document`, which the editor draws before the title
   *  or the words of a target that names a status (`ReferenceTarget.status`): the host's, so the
   *  editor draws the mark every other surface of the host draws. */
  statusMark(document: Document, status: string): Element;
}

/** The class that hides a resolved candidate's stored text while its title is drawn. */
export const REFERENCE_TEXT_CLASS = "dispatch-reference-text";
/** The class of the drawn title. */
export const REFERENCE_TITLE_CLASS = "dispatch-reference";

/** Stands in for the characters of a link's text and an inline node other than a hard break: no
 *  reference can start right after it or run through it, and a key right before it ends there, as
 *  the `[` or `)` of the link's stored Markdown would. */
const LINK_MASK = "<";
/** Stands in for code's characters, as its stored backtick does: a reference may start or end
 *  beside it, never inside it. */
const CODE_MASK = "`";

/** What stands in for a run of code's text, as its stored backtick does; undefined for text read
 *  as written. A link's text is masked by the walk below, which keeps the run itself. */
function maskFor(marks: readonly Mark[]): string | undefined {
  return marks.some((mark) => mark.type.spec.code === true) ? CODE_MASK : undefined;
}

function linkOf(marks: readonly Mark[]): Mark | undefined {
  return marks.find((mark) => mark.type.name === "link");
}

/** A run of text one link mark covers, in the block's own offsets, and the formatting over each
 *  text node of it (`@legion/contracts`'s `wordsPieceUnder`), which says how its words are
 *  formatted: words formatted in part are their author's, and a code span's `@` is the code's
 *  characters, never a mention's sign. */
interface LinkRun {
  readonly mark: Mark;
  readonly start: number;
  readonly pieces: WordsPiece[];
  end: number;
  text: string;
}

/** One candidate of a text block, in the block's own offsets (`ReferenceCandidate`), whether it is
 *  a mention, which `ReferenceTitles.mentions` answers, and the marks its title is drawn inside:
 *  those of its first character but a link. */
export interface TextblockCandidate extends ReferenceCandidate {
  readonly mention: boolean;
  readonly marks: readonly Mark[];
}

/**
 * The candidates of one text block, in the block's own offsets and in the order they stand in it.
 * The text read is the block's with code and links masked, so it is as long as the block's own
 * text and a candidate's offsets are its positions. A link is read by the rule every reader of a
 * record reads one by
 * (`@legion/contracts`'s `referenceReading`): one whose text is its own address - the autolink a
 * document stores as `[dispatch://…](dispatch://…)` - is one candidate of that address; one whose
 * words are a mention - they open with the mention sign, with no code among them and no formatting
 * or hard break over a part of them - is one mention of that address, which the host draws as the
 * party's current name or leaves as the words; and one whose text its author wrote any other way
 * keeps those words and is never drawn over. A hard break holds no mark, so a link whose words one
 * cuts is a run of text on each side of it with the same link, which is read as the one link it is
 * (`HARD_BREAK_PIECE`). A code block holds no candidate: its caller passes none
 * (`readsReferences`).
 */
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
    // Whether the address names a party is the host's to say, so every link whose words are a
    // mention's is offered as one.
    const reads = referenceReading({
      address: href,
      party: true,
      words: run.text,
      wordsFormatting: wordsFormatting(run.pieces),
    });
    if (reads === "words") continue;
    // The whole address and nothing else: the reader must read the link's destination as one
    // reference running end to end.
    const [only, ...others] = scan(href);
    if (only !== undefined && others.length === 0 && only.start === 0 && only.end === href.length) {
      found.push({ end: run.end, key: only.key, mention: reads === "mention", start: run.start });
    }
  }

  // The scan's candidates and the links' are read apart, and a link's text is masked from the
  // scan, so the two never overlap; one order serves both callers, the editor's decoration set and
  // the drawing that walks the block from its start (`serializeWithTitles`).
  found.sort((one, other) => one.start - other.start);
  return found.map((candidate) => ({
    ...candidate,
    // A link's marks but the link itself, so the title stands beside its anchor, never inside
    // it: a link inside a link is no link at all.
    marks:
      block.childAfter(candidate.start).node?.marks.filter((mark) => mark.type.name !== "link") ??
      [],
  }));
}

/** Whether `block` is a text block the editor reads candidates in: every one but a code block. */
export function readsReferences(block: ProseMirrorNode): boolean {
  return block.isTextblock && block.type.spec.code !== true;
}

/** What `titles` answers for a candidate: a mention's answer is in `mentions`, every other
 *  candidate's in `targets`; undefined or null for one drawn as its words. */
export function titleOf(
  titles: Pick<ReferenceTitles, "mentions" | "targets">,
  candidate: Pick<TextblockCandidate, "key" | "mention">
): ReferenceTarget | null | undefined {
  return (candidate.mention ? titles.mentions : titles.targets).get(candidate.key);
}

/** Where a resolved candidate's title ends, from `from` to `to`: `length` characters into it, and
 *  never past its end, so a target naming more characters than the candidate holds - its words
 *  shortened by an edit the host has not answered for yet - hides no text beyond the words it was
 *  read from. */
export function titleEnd(from: number, to: number, target: ReferenceTarget): number {
  return target.length === undefined ? to : Math.min(to, from + target.length);
}

/** The title drawn over a resolved candidate: a link carrying its target's address, or, for a
 *  target that opens no page, the same words as no link; after the mark of the status the target
 *  names (`statusMark`), on the title's one line, and named by its `label` where it has one. */
export function drawReferenceTitle(
  document: Document,
  target: ReferenceTarget,
  statusMark: ReferenceTitles["statusMark"]
): HTMLElement {
  const { href, label, status, title } = target;
  const drawn = document.createElement(href === undefined ? "span" : "a");
  drawn.className = REFERENCE_TITLE_CLASS;
  if (href !== undefined) {
    drawn.setAttribute("role", "link");
    drawn.dataset.dispatchHref = href;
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

/** A candidate `titles` draws as a title, with its target and where its title ends (`titleEnd`). */
interface DrawnCandidate {
  readonly candidate: TextblockCandidate;
  readonly end: number;
  readonly target: ReferenceTarget;
}

/** One text block's candidates `titles` draws as titles, in order. */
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

/**
 * `doc`'s content as `serializer` writes it, each reference candidate `titles` resolves drawn as
 * the editor draws it over the same document (`./reference-decorations.ts`): the candidates found
 * by the same reader at the same places (`textblockCandidates`), and each resolved one's stored
 * text inside a `REFERENCE_TEXT_CLASS` span, which the editor's stylesheet hides, after its title,
 * which `title` makes and which stands inside the marks of the candidate's first character but a
 * link, as the editor's widget does. A host draws the title with `drawReferenceTitle`; it can hand
 * in a stand-in and put the title in later, after a pass over the fragment that would take a link
 * out. A node that holds no drawn title is serialized whole, as `serializer` writes it; one that
 * does is opened by `renderSpec` as the serializer opens it, its children written into it one by
 * one, and a text block's inline content written in pieces cut at its titles.
 */
export function serializeWithTitles(
  doc: ProseMirrorNode,
  serializer: DOMSerializer,
  renderSpec: RenderSpecWithAttrs,
  titles: ReferenceTitles,
  document: Document,
  title: (target: ReferenceTarget) => Node
): DocumentFragment {
  // `inner` inside each of `marks`, the first outermost, as the serializer wraps a node in its
  // marks; `inline` is what a mark's own rendering is told of what it wraps.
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
  // Each text block is scanned once, however many of its ancestors ask whether it holds a title.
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
        content.appendChild(inMarks(title(target), candidate.marks, true));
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
