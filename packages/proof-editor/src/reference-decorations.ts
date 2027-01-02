import type { Mark, Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import { Mapping, StepMap } from "@milkdown/kit/prose/transform";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { fragmentDiff } from "./fragment-diff";
import { canReadTheCaret, readThePage } from "./progressive-build";
import { asElement } from "./record-mark-target";
import {
  drawReferenceTitle,
  type EditorReferences,
  type OfferedReference,
  REFERENCE_TEXT_CLASS,
  REFERENCE_TITLE_CLASS,
  type ReferenceTarget,
  readsReferences,
  textblockCandidates,
  titleEnd,
  titleOf,
} from "./reference-titles";

interface CandidateSpec {
  readonly key: string;
  readonly mention: boolean;
  readonly marks: readonly Mark[];
}

type ReferenceAnswers = Pick<EditorReferences, "mentions" | "targets">;

const NO_ANSWERS: ReferenceAnswers = { mentions: new Map(), targets: new Map() };

interface ReferenceDecorations {
  readonly references: EditorReferences | null;
  readonly candidates: DecorationSet;
  readonly keys: readonly OfferedReference[];
  readonly focused: boolean;
  readonly revealed: string;
  readonly decorations: DecorationSet;
}

type ReferenceChange =
  | { readonly kind: "references"; readonly references: EditorReferences | null }
  | { readonly kind: "focus"; readonly focused: boolean };

const referencesKey = new PluginKey<ReferenceDecorations>("dispatch-reference-decorations");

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

function nextCandidates(
  candidates: DecorationSet,
  transaction: Transaction,
  references: EditorReferences
): DecorationSet {
  const { before, doc } = transaction;
  const diff = fragmentDiff(before.content, doc.content);
  if (diff === null) return candidates;
  const { start, endA, endB } = diff;
  const next = candidates.map(new Mapping([new StepMap([start, endA - start, endB - start])]), doc);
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

export function referenceAt(state: EditorState, pos: number): ReferenceTarget | undefined {
  const value = referencesKey.getState(state);
  if (value?.references == null) return undefined;
  for (const candidate of value.candidates.find(pos, pos)) {
    const target = titleOf(value.references, candidate.spec as CandidateSpec);
    if (target && pos <= titleEnd(candidate.from, candidate.to, target)) return target;
  }
  return undefined;
}

function titleWidget(
  target: ReferenceTarget,
  statusMark: EditorReferences["statusMark"],
  inLink: boolean
): (view: EditorView) => HTMLElement {
  return (view) => {
    const drawn = drawReferenceTitle(view.dom.ownerDocument, target, statusMark, inLink);
    if (view.editable && drawn.hasAttribute("href")) drawn.tabIndex = -1;
    drawn.addEventListener("mousedown", (event) => event.preventDefault());
    return drawn;
  };
}

export function updateLinkTabStops(view: EditorView, outlineRows: boolean): void {
  const selector = outlineRows ? "a[href]" : `a.${REFERENCE_TITLE_CLASS}[href]`;
  for (const anchor of view.dom.querySelectorAll(selector)) {
    if (view.editable) anchor.setAttribute("tabindex", "-1");
    else anchor.removeAttribute("tabindex");
  }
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
    const link = doc
      .resolve(candidate.from)
      .nodeAfter?.marks.find((mark) => mark.type.name === "link");
    const marks = link?.addToSet(spec.marks) ?? spec.marks;
    decorations.push(
      Decoration.inline(candidate.from, to, { class: REFERENCE_TEXT_CLASS }),
      Decoration.widget(
        candidate.from,
        titleWidget(target, references.statusMark, link !== undefined),
        {
          ignoreSelection: true,
          key: JSON.stringify([target, marks]),
          marks,
          side: 1,
          stopEvent: (event: Event) => {
            const activeRow = asElement(event.target)?.closest("[data-outline-row-mode]");
            if (!activeRow) return true;
            return (
              event.type !== "keydown" &&
              !(event.type === "click" && (event as MouseEvent).detail === 0)
            );
          },
        }
      )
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
      target.path !== other.path ||
      target.reference !== other.reference ||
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

export function setReferences(view: EditorView, references: EditorReferences | null): void {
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
  if (canReadTheCaret(view)) readThePage(view);
  dispatchReferenceChange(view, { kind: "references", references });
}
