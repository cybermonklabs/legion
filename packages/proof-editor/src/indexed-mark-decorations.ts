import { prosePluginsCtx } from "@milkdown/core";
import type { MilkdownPlugin } from "@milkdown/ctx";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { EditorState } from "@milkdown/kit/prose/state";
import { Mapping, StepMap } from "@milkdown/kit/prose/transform";
import { Decoration, DecorationSet } from "@milkdown/kit/prose/view";
import {
  getMarks,
  marksCtx,
  marksPlugin,
  marksPluginKey,
  type StoredMark,
} from "proof-sdk-upstream/src/editor/plugins/marks";
import { noteTransactions } from "./changed-document-range";
import {
  createMarkAnchorIndex,
  type MarkSpan,
  PAINTED_MARK_KINDS,
  type PaintedMarkKind,
} from "./mark-anchor-index";

type Range = { from: number; to: number };
type Anchor = {
  id: string;
  kind: PaintedMarkKind;
  ranges: Range[];
  content?: string;
  createdAt?: string;
  status?: string;
};
type Drawing = Pick<Anchor, "id" | "kind" | "ranges" | "content"> & { at: string };

function visibleKind(kind: string | undefined): kind is PaintedMarkKind {
  return PAINTED_MARK_KINDS.some((painted) => painted === kind);
}

/** The drawings of the records whose text carries no span of their id, from the SDK's own
 *  anchors, given the anchors the spans drew. */
type Recovery = (
  state: EditorState,
  metadata: Record<string, StoredMark>,
  anchors: ReadonlyMap<string, Anchor>
) => readonly Drawing[];

/** A `Recovery` that reads the SDK's anchors again only for another document or another
 *  metadata object. */
function createRecovery(): Recovery {
  let last:
    | { doc: ProseMirrorNode; metadata: Record<string, StoredMark>; drawings: Drawing[] }
    | undefined;
  return (state, metadata, anchors) => {
    if (last?.doc === state.doc && last.metadata === metadata) return last.drawings;
    const drawings: Drawing[] = [];
    let detached = false;
    for (const id in metadata) {
      const mark = metadata[id];
      if (Object.hasOwn(metadata, id) && mark && !anchors.has(id) && visibleKind(mark.kind)) {
        detached = true;
        break;
      }
    }
    if (detached) {
      for (const mark of getMarks(state)) {
        if (anchors.has(mark.id) || !mark.range || !visibleKind(mark.kind)) continue;
        const data = mark.data;
        if (mark.kind === "comment" && data && "resolved" in data && data.resolved) continue;
        if (mark.kind !== "comment" && (!data || !("status" in data) || data.status !== "pending"))
          continue;
        const content =
          data && "content" in data && typeof data.content === "string" ? data.content : undefined;
        drawings.push({ id: mark.id, kind: mark.kind, ranges: [mark.range], content, at: mark.at });
      }
    }
    last = { doc: state.doc, metadata, drawings };
    return drawings;
  };
}

function anchorDrawings(
  state: EditorState,
  metadata: Record<string, StoredMark>,
  spans: readonly MarkSpan[],
  recover: Recovery
) {
  const anchors = new Map<string, Anchor>();
  for (const { id, kind, from, to, attrs } of spans) {
    let anchor = anchors.get(id);
    if (!anchor) {
      anchor = { id, kind, ranges: [] };
      anchors.set(id, anchor);
    }
    if (typeof attrs.content === "string") anchor.content = attrs.content;
    if (typeof attrs.createdAt === "string" && attrs.createdAt.trim())
      anchor.createdAt = attrs.createdAt;
    if (attrs.status === "pending" || attrs.status === "accepted" || attrs.status === "rejected")
      anchor.status = attrs.status;
    if (anchor.kind !== kind) continue;
    const last = anchor.ranges.at(-1);
    if (last && from <= last.to) last.to = Math.max(last.to, to);
    else anchor.ranges.push({ from, to });
  }

  const drawings: Drawing[] = [];
  for (const anchor of anchors.values()) {
    const entry = metadata[anchor.id];
    if (anchor.kind === "comment") {
      if (typeof entry?.text !== "string" || !entry.text.trim() || entry.resolved) continue;
    } else if ((entry?.status ?? anchor.status ?? "pending") !== "pending") continue;
    const first = anchor.ranges[0];
    const last = anchor.ranges.at(-1);
    const content =
      anchor.kind === "replace" && first && last
        ? (entry?.content ??
          anchor.content ??
          state.doc.textBetween(first.from, last.to, "\n", "\n").replace(/\s+/gu, " ").trim())
        : undefined;
    drawings.push({
      id: anchor.id,
      kind: anchor.kind,
      ranges: anchor.ranges,
      content,
      at: entry?.createdAt ?? (entry as { at?: string } | undefined)?.at ?? anchor.createdAt ?? "",
    });
  }

  // A detached record can still have an SDK-relative anchor. Keep that uncommon recovery path;
  // it is not the normal case of a mark whose text already carries the id.
  for (const drawing of recover(state, metadata, anchors)) drawings.push(drawing);
  return drawings;
}

/** Keep the SDK's mark classes, replacement precedence, and compose highlight. */
function paint(state: EditorState, spans: readonly MarkSpan[], recover: Recovery): Decoration[] {
  const metadata = marksPluginKey.getState(state);
  if (!metadata) return [];
  const decorations: Decoration[] = [];
  const drawings = anchorDrawings(state, metadata.metadata, spans, recover);
  const compose = metadata.composeAnchorRange;
  if (compose) {
    const from = Math.max(0, Math.min(state.doc.content.size, compose.from));
    const to = Math.max(0, Math.min(state.doc.content.size, compose.to));
    if (to > from) {
      decorations.push(
        Decoration.inline(from, to, { class: "mark-compose-anchor" }, { paintKey: "compose" })
      );
    }
  }
  const replacements = new Map<string, Drawing>();
  const rangesKey = (ranges: Range[]) => ranges.map(({ from, to }) => `${from}:${to}`).join("|");
  for (const drawing of drawings) {
    if (drawing.kind !== "replace") continue;
    const key = rangesKey(drawing.ranges);
    const current = replacements.get(key);
    const newer = current === undefined ? 1 : Date.parse(drawing.at) - Date.parse(current.at);
    if (!current || newer > 0 || (newer === 0 && drawing.id.localeCompare(current.id) > 0)) {
      replacements.set(key, drawing);
    }
  }
  const now = Date.now();
  for (const drawing of drawings) {
    const { id, kind, ranges, at } = drawing;
    if (kind === "replace" && replacements.get(rangesKey(ranges)) !== drawing) continue;
    const active = kind === "comment" && metadata.activeMarkId === id ? " mark-active" : "";
    const glow = now - Date.parse(at) < 2_000 ? " proof-mark-new" : "";
    const className = `mark-${kind}${kind === "replace" ? " mark-delete" : ""}${active}${glow}`;
    for (const { from, to } of ranges) {
      decorations.push(
        Decoration.inline(
          from,
          to,
          {
            class: className,
            "data-mark-id": id,
            "data-mark-kind": kind,
          },
          { paintKey: `range:${id}:${className}` }
        )
      );
    }
    if (kind === "replace") {
      const to = ranges.at(-1)?.to;
      const content = drawing.content ?? "";
      if (to === undefined) continue;
      decorations.push(
        Decoration.widget(
          to,
          (view) => {
            const span = view.dom.ownerDocument.createElement("span");
            span.className = `mark-replace-insert mark-insert${glow}`;
            span.dataset.markId = id;
            span.dataset.markKind = "replace";
            span.textContent = content;
            return span;
          },
          { side: 1, key: `replace-insert-${id}-${content}`, paintKey: `widget:${id}:${content}` }
        )
      );
    }
  }
  return decorations;
}

type Painting = { doc: ProseMirrorNode; decorations: DecorationSet };

function carryPainting(previous: Painting, doc: ProseMirrorNode): DecorationSet {
  if (previous.doc === doc) return previous.decorations;
  const old = previous.doc.content;
  const next = doc.content;
  const from = old.findDiffStart(next);
  if (from === null) return previous.decorations;
  const end = old.findDiffEnd(next);
  if (!end) return DecorationSet.empty;
  // Where the two ends overlap - a letter typed beside its twin - both move on by the overlap,
  // as ProseMirror's own document comparison does, so the map keeps the insert.
  const overlap = Math.max(from - Math.min(end.a, end.b), 0);
  const mapping = new Mapping([
    new StepMap([from, end.a + overlap - from, end.b + overlap - from]),
  ]);
  return previous.decorations.map(mapping, doc);
}

function reconcilePainting(
  previous: Painting | undefined,
  doc: ProseMirrorNode,
  desired: Decoration[]
): Painting {
  if (previous === undefined) return { doc, decorations: DecorationSet.create(doc, desired) };
  const held = carryPainting(previous, doc);
  const paintKey = ({ from, to, spec }: Decoration) => `${from}:${to}:${spec.paintKey}`;
  const remove = new Map(held.find().map((decoration) => [paintKey(decoration), decoration]));
  const add = desired.filter((decoration) => !remove.delete(paintKey(decoration)));
  const kept = remove.size === 0 ? held : held.remove([...remove.values()]);
  return { doc, decorations: add.length === 0 ? kept : kept.add(doc, add) };
}

/** The pinned plugin still owns metadata, commands and styles. Replace only its decoration prop. */
const useIndexedDecorations: MilkdownPlugin = (ctx) => {
  const index = createMarkAnchorIndex();
  const recover = createRecovery();
  const useMetadata = marksPlugin(ctx);
  const useIndex = noteTransactions(index.note)(ctx);
  return async () => {
    const [removeMetadata, removeIndex] = await Promise.all([useMetadata(), useIndex()]);
    const plugin = ctx.get(prosePluginsCtx).find(({ spec }) => spec.key === marksPluginKey);
    if (!plugin) throw new Error("the mark metadata plugin did not register");
    let painted: Painting | undefined;
    plugin.props.decorations = (state) => {
      painted = reconcilePainting(painted, state.doc, paint(state, index.read(state.doc), recover));
      return painted.decorations;
    };
    return () => {
      removeIndex?.();
      removeMetadata?.();
    };
  };
};

export const indexedMarkDecorations = [marksCtx, useIndexedDecorations];
