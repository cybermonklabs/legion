import { isPendingPictureAddress, pendingPictureAddress } from "@legion/contracts";
import { Fragment, type Node, type ResolvedPos, Slice } from "@milkdown/kit/prose/model";
import { Plugin, type Transaction } from "@milkdown/kit/prose/state";
import { dropPoint } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import type { Parser } from "@milkdown/kit/transformer";
import { $prose } from "@milkdown/kit/utils";
import {
  absolutePositionToRelativePosition,
  relativePositionToAbsolutePosition,
  ySyncPluginKey,
} from "y-prosemirror";
import * as Y from "yjs";
import { uuidV4 } from "./editor/schema/uuid";
import { parsedHtmlSeeds, recordIncomingHtml } from "./html-atom-facts";
import { dispatchAsOwnUndoStep, separateUndoStep } from "./shared-undo";

export interface PendingPicture {
  address: string;
  name: string;
}

export interface FileInsertion {
  file: File;
  picture: PendingPicture;
}

export interface EditorInsertHost {
  receiveFiles(insertions: readonly FileInsertion[]): void;
}

/** The JSON of one Yjs relative position, kept only for Retry after a refusal. */
export interface RetryPlace {
  type?: Y.ID;
  tname?: string;
  item?: Y.ID;
  assoc?: number;
}

const insertHosts = new WeakMap<EditorView, EditorInsertHost>();

export function insertHostOf(view: EditorView): EditorInsertHost | undefined {
  return insertHosts.get(view);
}

export function setEditorInsertHost(view: EditorView, host: EditorInsertHost | null): void {
  if (view.isDestroyed) return;
  if (host) {
    if (insertHosts.get(view) === host) return;
    insertHosts.set(view, host);
  } else if (!insertHosts.delete(view)) {
    return;
  }
  // The host is not document state, but both menu views must redraw immediately.
  view.updateState(view.state);
}

function acceptsImage($pos: ResolvedPos): boolean {
  const index = $pos.index();
  return $pos.parent.canReplaceWith(index, index, $pos.doc.type.schema.nodes.image);
}

function dispatchInsertion(view: EditorView, tr: Transaction): boolean {
  const before = view.state.doc;
  dispatchAsOwnUndoStep(view, tr);
  return view.state.doc !== before;
}

function insertPendingPictures(view: EditorView, pos: number, files: readonly File[]): void {
  if (view.isDestroyed || !view.editable || files.length === 0) return;
  const host = insertHostOf(view);
  if (!host) return;
  const { doc, schema, tr } = view.state;
  const insertions: FileInsertion[] = files.map((file) => ({
    file,
    picture: { address: pendingPictureAddress(uuidV4()), name: file.name },
  }));
  const nodes = insertions.map(({ picture }) =>
    schema.nodes.image.create({ src: picture.address, alt: picture.name, title: "" })
  );
  const content = Fragment.fromArray(nodes);
  const insertion = acceptsImage(doc.resolve(pos))
    ? content
    : schema.nodes.paragraph.create(null, content);
  if (dispatchInsertion(view, tr.insert(pos, insertion))) host.receiveFiles(insertions);
}

export function takeChosenFiles(view: EditorView, files: readonly File[]): void {
  insertPendingPictures(view, view.state.selection.from, files);
}

function prefersClipboardHtml(html: string): boolean {
  if (!html) return false;
  // Parse in an inert document: clipboard markup must never enter the live DOM here.
  const parsed = new window.DOMParser().parseFromString(html, "text/html");
  if (parsed.querySelector("table")) return true;
  // Office's head can hold styles and metadata even when only a picture was copied.
  return (
    /urn:schemas-microsoft-com:office/iu.test(html) && /\S/u.test(parsed.body.textContent ?? "")
  );
}

export const fileIntakePlugin = $prose(
  () =>
    new Plugin({
      props: {
        handleDOMEvents: {
          paste(view, event) {
            const files = event.clipboardData?.files;
            if (!files?.length || view.isDestroyed || !view.editable || !insertHostOf(view)) {
              return false;
            }
            if (prefersClipboardHtml(event.clipboardData?.getData("text/html") ?? "")) return false;
            const { $to } = view.state.selection;
            if (!acceptsImage($to)) return false;
            event.preventDefault();
            insertPendingPictures(view, $to.pos, Array.from(files));
            return true;
          },
          drop(view, event) {
            const files = event.dataTransfer?.files;
            if (
              !files?.length ||
              view.isDestroyed ||
              !view.editable ||
              !insertHostOf(view) ||
              view.dragging
            ) {
              return false;
            }
            const target = view.posAtCoords({ left: event.clientX, top: event.clientY });
            if (!target) return false;
            const { doc, schema } = view.state;
            let pos: number | null = target.pos;
            if (!acceptsImage(doc.resolve(pos))) {
              const paragraph = schema.nodes.paragraph.create(null, schema.nodes.image.create());
              pos = dropPoint(doc, pos, new Slice(Fragment.from(paragraph), 0, 0));
            }
            if (pos === null) return false;
            event.preventDefault();
            insertPendingPictures(view, pos, Array.from(files));
            return true;
          },
        },
      },
    })
);

export const PENDING_PICTURE_SETTLE_META = "pending-picture-settle";

function picturePositions(doc: Node, address: string): number[] {
  const positions: number[] = [];
  const { image } = doc.type.schema.nodes;
  doc.descendants((node, pos) => {
    if (node.type === image && node.attrs.src === address) positions.push(pos);
  });
  return positions;
}

function dispatchSettlement(view: EditorView, tr: Transaction, address: string): boolean {
  const before = view.state.doc;
  view.dispatch(tr.setMeta("addToHistory", false).setMeta(PENDING_PICTURE_SETTLE_META, address));
  return view.state.doc !== before;
}

export function resolvePendingPicture(
  view: EditorView,
  parser: Parser,
  address: string,
  markdown: string
): boolean {
  if (view.isDestroyed || !view.editable || !isPendingPictureAddress(address)) return false;
  const { doc, schema } = view.state;
  const positions = picturePositions(doc, address);
  if (positions.length === 0) return false;
  const parsed = parser(markdown);
  const paragraph = parsed.firstChild;
  if (paragraph?.type !== schema.nodes.paragraph) return false;
  const tr = view.state.tr;
  const parsedImage = paragraph.firstChild;
  if (paragraph.childCount === 1 && parsedImage?.type === schema.nodes.image) {
    for (const pos of positions) {
      tr.setNodeAttribute(pos, "src", parsedImage.attrs.src);
      if (doc.nodeAt(pos)?.attrs.title !== "") tr.setNodeAttribute(pos, "title", "");
    }
  } else {
    for (let index = positions.length - 1; index >= 0; index--) {
      const pos = positions[index];
      const before = tr.doc.resolve(pos).nodeBefore?.text?.slice(-1);
      const after = tr.doc.resolve(pos + 1).nodeAfter?.text?.[0];
      let content = paragraph.content;
      if (before && /\S/.test(before)) content = Fragment.from(schema.text(" ")).append(content);
      if (after && /\S/.test(after)) content = content.append(Fragment.from(schema.text(" ")));
      const slice = new Slice(content, 0, 0);
      const roles = parsedHtmlSeeds(parsed, 0, paragraph.nodeSize);
      recordIncomingHtml(tr, slice, roles, (transaction) => {
        transaction.replaceWith(pos, pos + 1, content);
      });
    }
  }
  const changed = dispatchSettlement(view, tr, address);
  if (changed) separateUndoStep(view);
  return changed;
}

export function removePendingPicture(view: EditorView, address: string): RetryPlace | undefined {
  if (view.isDestroyed || !view.editable || !isPendingPictureAddress(address)) return undefined;
  const positions = picturePositions(view.state.doc, address);
  if (positions.length === 0) return undefined;
  const tr = view.state.tr;
  for (let index = positions.length - 1; index >= 0; index--) {
    const pos = positions[index];
    tr.delete(pos, pos + 1);
  }
  if (!dispatchSettlement(view, tr, address)) return undefined;
  const sync = ySyncPluginKey.getState(view.state);
  if (!sync) return undefined;
  // Read after dispatch: the text on either side of the removed node is now one Yjs text.
  const pos = tr.mapping.map(positions[0]);
  return Y.relativePositionToJSON(
    absolutePositionToRelativePosition(pos, sync.type, sync.binding.mapping)
  );
}

export function insertPendingPicture(
  view: EditorView,
  place: RetryPlace,
  picture: PendingPicture
): boolean {
  if (view.isDestroyed || !view.editable || !isPendingPictureAddress(picture.address)) return false;
  const sync = ySyncPluginKey.getState(view.state);
  if (!sync) return false;
  const pos = relativePositionToAbsolutePosition(
    sync.doc,
    sync.type,
    Y.createRelativePositionFromJSON(place),
    sync.binding.mapping
  );
  const { doc, schema } = view.state;
  if (pos === null || !acceptsImage(doc.resolve(pos))) return false;
  const image = schema.nodes.image.create({ src: picture.address, alt: picture.name, title: "" });
  return dispatchInsertion(view, view.state.tr.insert(pos, image));
}
