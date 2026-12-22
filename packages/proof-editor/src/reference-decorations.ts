import type { Mark, Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import { Mapping, StepMap } from "@milkdown/kit/prose/transform";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { fragmentDiff } from "./fragment-diff";
import { canReadTheCaret, readThePage } from "./progressive-build";
import {
  drawReferenceTitle,
  type EditorReferences,
  type OfferedReference,
  REFERENCE_TEXT_CLASS,
  type ReferenceTarget,
  readsReferences,
  textblockCandidates,
  titleEnd,
  titleOf,
} from "./reference-titles";

/** One candidate in the document. Kept as an undrawn inline decoration so mapping carries its
 *  range through an edit outside its text block. */
interface CandidateSpec {
  readonly key: string;
  /** Whether the candidate is a mention, which `EditorReferences.mentions` answers. */
  readonly mention: boolean;
  /** The marks its title is drawn inside: those of its first character. */
  readonly marks: readonly Mark[];
}

/** What the host answered for the document's candidates: `EditorReferences` without its reader. */
type ReferenceAnswers = Pick<EditorReferences, "mentions" | "targets">;

const NO_ANSWERS: ReferenceAnswers = { mentions: new Map(), targets: new Map() };

interface ReferenceDecorations {
  /** What the host last set, or `null` while it has set nothing. */
  readonly references: EditorReferences | null;
  readonly candidates: DecorationSet;
  /** The distinct references `candidates` name, sorted as `EditorReferences.onKeys` reports them;
   *  the same array while that set is unchanged. */
  readonly keys: readonly OfferedReference[];
  readonly focused: boolean;
  /** The ranges (`from:to`) of the resolved candidates the selection touches, joined by spaces. */
  readonly revealed: string;
  readonly decorations: DecorationSet;
}

type ReferenceChange =
  | { readonly kind: "references"; readonly references: EditorReferences | null }
  | { readonly kind: "focus"; readonly focused: boolean };

const referencesKey = new PluginKey<ReferenceDecorations>("dispatch-reference-decorations");

/** The candidates of one text block whose content starts at `start` (`textblockCandidates`), as
 *  undrawn inline decorations of the document. */
function blockCandidates(
  block: ProseMirrorNode,
  start: number,
  references: EditorReferences
): Decoration[] {
  return textblockCandidates(block, references.scan).map(
    ({ end, key, marks, mention, start: from }) => {
      const spec: CandidateSpec = { key, marks, mention };
      return Decoration.inline(start + from, start + end, {}, spec);
    }
  );
}

/** Every candidate in the text blocks `from` to `to` touches, code blocks excepted. */
function candidatesBetween(
  doc: ProseMirrorNode,
  from: number,
  to: number,
  references: EditorReferences
): Decoration[] {
  const found: Decoration[] = [];
  doc.nodesBetween(from, to, (node, pos) => {
    if (!node.isTextblock) return true;
    if (readsReferences(node)) found.push(...blockCandidates(node, pos + 1, references));
    return false;
  });
  return found;
}

function allCandidates(doc: ProseMirrorNode, references: EditorReferences): DecorationSet {
  return DecorationSet.create(doc, candidatesBetween(doc, 0, doc.content.size, references));
}

function candidateKeys(
  candidates: DecorationSet,
  previous: readonly OfferedReference[]
): readonly OfferedReference[] {
  const seen = new Set<string>();
  const keys: OfferedReference[] = [];
  for (const candidate of candidates.find()) {
    const { key, mention } = candidate.spec as CandidateSpec;
    const id = `${mention ? 1 : 0}${key}`;
    if (seen.has(id)) continue;
    seen.add(id);
    keys.push({ key, mention });
  }
  keys.sort((left, right) =>
    left.key === right.key
      ? Number(left.mention) - Number(right.mention)
      : left.key < right.key
        ? -1
        : 1
  );
  const same =
    keys.length === previous.length &&
    keys.every(
      (offered, index) =>
        offered.key === previous[index]?.key && offered.mention === previous[index]?.mention
    );
  return same ? previous : keys;
}

/** The candidates after `transaction`: the previous ones mapped past the part of the document it
 *  changed, with each text block that part touches read again. The part is where the document
 *  before and the document after differ, not the range each step names: y-prosemirror applies a
 *  peer's change as one step that replaces the whole document (its sync plugin's
 *  `_typeChanged`), built from the nodes it keeps for each block the peer left alone, so that
 *  step's range is every block, and mapping through it drops every candidate. The comparison
 *  steps over each node the two documents share without reading it and stops in the block the
 *  peer typed in; it finds the part any other kind of step changed as well. */
function nextCandidates(
  candidates: DecorationSet,
  transaction: Transaction,
  references: EditorReferences
): DecorationSet {
  const { before, doc } = transaction;
  const diff = fragmentDiff(before.content, doc.content);
  if (diff === null) return candidates;
  const { start, endA, endB } = diff;
  // The one replacement the comparison found, so every candidate outside it keeps its place.
  const next = candidates.map(new Mapping([new StepMap([start, endA - start, endB - start])]), doc);
  // The text blocks the changed part overlaps, read again as one run from the first one's start
  // to the last one's end. A block the change split is read whole, as the part runs from one of
  // its halves into the other, and so is a block it joined, which holds the whole part. A part
  // that overlaps no text block, as a whole block deleted, leaves mapping to carry every candidate.
  let from = -1;
  let to = -1;
  doc.nodesBetween(start, endB, (node, pos) => {
    if (!node.isTextblock) return true;
    if (from < 0) from = pos;
    to = pos + node.nodeSize;
    return false;
  });
  if (from < 0) return next;
  return next.remove(next.find(from, to)).add(doc, candidatesBetween(doc, from, to, references));
}

/** The ranges each resolved candidate's title stands for that the selection touches (a caret
 *  inside or at either end, or a range overlapping one), while the editor has focus; empty
 *  otherwise. */
function revealedRanges(
  state: EditorState,
  candidates: DecorationSet,
  answers: ReferenceAnswers,
  focused: boolean
): string {
  if (!focused) return "";
  const ranges: string[] = [];
  for (const range of state.selection.ranges) {
    for (const candidate of candidates.find(range.$from.pos, range.$to.pos)) {
      const target = titleOf(answers, candidate.spec as CandidateSpec);
      if (!target) continue;
      const to = titleEnd(candidate.from, candidate.to, target);
      if (to > candidate.from && range.$from.pos <= to) {
        ranges.push(`${candidate.from}:${to}`);
      }
    }
  }
  return ranges.sort().join(" ");
}

/** The title drawn over a resolved candidate (`drawReferenceTitle`), which a press neither moves
 *  the caret with nor focuses the editor by, so the title stays drawn until the click lands and
 *  the host follows it. */
function titleWidget(
  target: ReferenceTarget,
  statusMark: EditorReferences["statusMark"]
): (view: EditorView) => HTMLElement {
  return (view) => {
    const drawn = drawReferenceTitle(view.dom.ownerDocument, target, statusMark);
    drawn.addEventListener("mousedown", (event) => event.preventDefault());
    return drawn;
  };
}

function drawnDecorations(
  doc: ProseMirrorNode,
  candidates: DecorationSet,
  references: EditorReferences | null,
  revealed: string
): DecorationSet {
  if (references === null || (references.targets.size === 0 && references.mentions.size === 0)) {
    return DecorationSet.empty;
  }
  const shown = new Set(revealed === "" ? [] : revealed.split(" "));
  const decorations: Decoration[] = [];
  for (const candidate of candidates.find()) {
    const spec = candidate.spec as CandidateSpec;
    const target = titleOf(references, spec);
    if (!target) continue;
    const to = titleEnd(candidate.from, candidate.to, target);
    if (to <= candidate.from || shown.has(`${candidate.from}:${to}`)) continue;
    decorations.push(
      Decoration.inline(candidate.from, to, { class: REFERENCE_TEXT_CLASS }),
      Decoration.widget(candidate.from, titleWidget(target, references.statusMark), {
        ignoreSelection: true,
        // Widgets with the same key are interchangeable, so ProseMirror keeps the drawn one.
        key: JSON.stringify([target, spec.marks]),
        marks: spec.marks,
        side: 1,
        stopEvent: () => true,
      })
    );
  }
  return DecorationSet.create(doc, decorations);
}

function sameTargets(
  left: ReadonlyMap<string, ReferenceTarget | null>,
  right: ReadonlyMap<string, ReferenceTarget | null>
): boolean {
  if (left.size !== right.size) return false;
  for (const [key, target] of left) {
    const other = right.get(key);
    if (other === undefined) return false;
    if (target === null || other === null) {
      if (target !== other) return false;
    } else if (
      target.href !== other.href ||
      target.title !== other.title ||
      target.status !== other.status ||
      target.label !== other.label ||
      target.length !== other.length
    ) {
      return false;
    }
  }
  return true;
}

/** Whether two sets of references say the same thing, so a host that hands over a fresh value on
 *  every render of its own redraws nothing. */
function sameReferences(left: EditorReferences, right: EditorReferences): boolean {
  return (
    left.scan === right.scan &&
    left.onKeys === right.onKeys &&
    left.statusMark === right.statusMark &&
    sameTargets(left.targets, right.targets) &&
    sameTargets(left.mentions, right.mentions)
  );
}

function dispatchReferenceChange(view: EditorView, change: ReferenceChange): void {
  if (view.isDestroyed) return;
  view.dispatch(view.state.tr.setMeta(referencesKey, change).setMeta("addToHistory", false));
}

/**
 * The editor's reference titles, drawn without a change to the stored text. The host's reader
 * reads each text block (code blocks, code spans and a link's own text left out) and says what
 * each candidate's key resolves to, and what each mention draws; both reach the plugin through
 * `setReferences`, as a host's change marks reach `./editor-change-decorations.ts`, because a
 * host class written on editor DOM is read back as an edit. A resolved candidate is drawn as its
 * target's title, after the host's mark of the status the target names, a link carrying
 * `data-dispatch-href` (words and no link for a target that opens no page), with its stored text
 * hidden; while the focused editor's selection touches it,
 * the stored text shows instead, so an author edits what is stored. An edit, the author's or a
 * peer's, re-reads the text blocks from the first place it touched to the last; mapping carries
 * the other candidates.
 */
export const referenceDecorationsPlugin = $prose(
  () =>
    new Plugin<ReferenceDecorations>({
      key: referencesKey,
      state: {
        init: () => ({
          candidates: DecorationSet.empty,
          decorations: DecorationSet.empty,
          focused: false,
          keys: [],
          references: null,
          revealed: "",
        }),
        apply(transaction, value, _previous, state) {
          const change = transaction.getMeta(referencesKey) as ReferenceChange | undefined;
          const focused = change?.kind === "focus" ? change.focused : value.focused;
          const references = change?.kind === "references" ? change.references : value.references;
          let candidates = value.candidates;
          if (references === null) {
            candidates = DecorationSet.empty;
          } else if (references.scan !== value.references?.scan) {
            candidates = allCandidates(state.doc, references);
          } else if (transaction.docChanged) {
            candidates = nextCandidates(value.candidates, transaction, references);
          }
          const answers = references ?? NO_ANSWERS;
          const revealed = revealedRanges(state, candidates, answers, focused);
          if (
            candidates === value.candidates &&
            references === value.references &&
            revealed === value.revealed
          ) {
            return focused === value.focused ? value : { ...value, focused };
          }
          return {
            candidates,
            decorations: drawnDecorations(state.doc, candidates, references, revealed),
            focused,
            keys:
              candidates === value.candidates ? value.keys : candidateKeys(candidates, value.keys),
            references,
            revealed,
          };
        },
      },
      view(view) {
        let keys = referencesKey.getState(view.state)?.keys ?? [];
        return {
          update(updated) {
            const state = referencesKey.getState(updated.state);
            if (state === undefined || state.keys === keys) return;
            keys = state.keys;
            state.references?.onKeys(keys);
          },
        };
      },
      props: {
        decorations: (state: EditorState) => referencesKey.getState(state)?.decorations,
        handleDOMEvents: {
          focus(view) {
            dispatchReferenceChange(view, { focused: true, kind: "focus" });
            return false;
          },
          blur(view) {
            dispatchReferenceChange(view, { focused: false, kind: "focus" });
            return false;
          },
        },
      },
    })
);

/** Draws the references `references` resolves over the document, in place of whatever was drawn
 *  before; `null` draws none. A value saying what the current one says changes nothing. */
export function setReferences(view: EditorView, references: EditorReferences | null): void {
  // A host writes its references from an effect, and an effect of a child runs after the effect
  // of the parent that tore this editor down, so the write can arrive here after the view is
  // gone; `dispatchReferenceChange` reads the same flag.
  if (view.isDestroyed) return;
  const current = referencesKey.getState(view.state);
  if (current === undefined || current.references === references) return;
  if (
    current.references !== null &&
    references !== null &&
    sameReferences(current.references, references)
  ) {
    return;
  }
  // The host's answer for a title arrives whenever its read does, which can be after a key moved
  // the caret and before ProseMirror read the move, and the redraw of the titles has ProseMirror
  // write the selection it holds over the page's. So ProseMirror reads the page first, where
  // `canReadTheCaret` says it may, and the redraw writes the caret the page already shows. The read
  // is here and not in `dispatchReferenceChange`, which the plugin's own `focus` and `blur` DOM
  // handlers call too: prosemirror-view runs a plugin's `handleDOMEvents` before its own focus
  // handler sets `view.input.lastFocus`, which `DOMObserver.flush` reads to tell the browser's
  // reset of the caret to the document's start on a focus from the reader's own caret, so a read in
  // the plugin's `focus` handler could take that reset as the reader's caret.
  if (canReadTheCaret(view)) readThePage(view);
  dispatchReferenceChange(view, { kind: "references", references });
}
