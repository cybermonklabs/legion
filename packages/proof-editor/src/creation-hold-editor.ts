/**
 * The editor's half of the creation hold (`./creation-hold.ts`): while its connection's creation
 * state is not `allowed`, the editor gives a document that holds no widened content none of its
 * own, and keeps every character the person typed or pasted as plain text.
 *
 * - An input rule whose edit would give the document its first widened content (`- `, `1. `,
 *   `- [ ] `, `> `, `---`, `# `, a code fence inside a requirement, a check, a plan task or a
 *   reading) makes no transaction, so the typed characters go in as text.
 * - A paste or a drop inside one of those blocks goes in as paragraphs of its text: a plain-text
 *   paste line by line, in place of its Markdown read, its list markers kept; an HTML paste or a
 *   drop with each list item, heading, quote and code line as a paragraph, in order.
 * - A last filter declines any other local transaction after which the document would hold
 *   widened content while it held none: a list command, an Insert menu choice, a table. It judges
 *   by the manifest's own content rule, as pmdoc's `ContentSince` does, never by the editor's type
 *   rule, which takes a creatable entry (`typedBlockContent`); it reads only the blocks a
 *   transaction changes, and keeps its answer for each document it judged. It lets through every
 *   transaction that is the shared document's own (`isTheDocumentsOwn`), so another writer's list
 *   lands, and a shared Undo or Redo, which is a Yjs write, goes to the room.
 *
 * A document that already holds widened content takes more. Each decline tells the host once,
 * with the state it was declined under.
 */

import type { BlockSchema } from "@legion/contracts";
import { inputRulesCtx, parserCtx } from "@milkdown/core";
import {
  Fragment,
  type NodeType,
  type Node as ProseMirrorNode,
  type ResolvedPos,
  Slice,
} from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import { dropPoint } from "@milkdown/kit/prose/transform";
import { $prose } from "@milkdown/kit/utils";
import { contentShapes } from "./content-shape-entries";
import { holdsWidenedContent, keepsContentShape } from "./content-shapes";
import type { CreationHold, CreationState } from "./creation-hold";
import { isTheDocumentsOwn } from "./progressive-build";

/** What a host whose connection reads the creation hold gives the editor. */
export interface EditorCreationHold {
  /** The connection's creation state (`DocumentConnection.creation`). */
  readonly hold: CreationHold;
  /** Told of each decline, once, with the creation state the editor declined under. */
  onDeclined(state: CreationState): void;
}

type InputRuleHandler = (
  state: EditorState,
  match: RegExpMatchArray,
  start: number,
  end: number
) => Transaction | null;

/** The paragraphs of the text `fragment` holds, in order: each text block's content, each line of
 *  a code block, and each run of inline content beside blocks. */
function paragraphsOf(fragment: Fragment, paragraph: NodeType): ProseMirrorNode[] {
  const paragraphs: ProseMirrorNode[] = [];
  let run: ProseMirrorNode[] = [];
  const endRun = () => {
    if (run.length > 0) paragraphs.push(paragraph.create(null, run));
    run = [];
  };
  fragment.forEach((node) => {
    if (node.isInline) {
      run.push(node);
      return;
    }
    endRun();
    if (node.type.spec.code) {
      for (const line of node.textContent.split("\n")) {
        paragraphs.push(paragraph.create(null, line === "" ? null : paragraph.schema.text(line)));
      }
    } else if (node.isTextblock) {
      paragraphs.push(paragraph.create(null, node.content));
    } else {
      paragraphs.push(...paragraphsOf(node.content, paragraph));
    }
  });
  endRun();
  return paragraphs;
}

/** A paragraph for each line of `text` that holds a character, as it is. */
function linesOf(text: string, paragraph: NodeType): ProseMirrorNode[] {
  return text
    .split(/\r\n|\r|\n/)
    .filter((line) => line !== "")
    .map((line) => paragraph.create(null, paragraph.schema.text(line)));
}

/** The editor plugins of the creation hold, for an editor of `blockSchema` whose host gives
 *  `creation`; none where it gives no creation hold. */
export function creationHoldPlugin(blockSchema?: BlockSchema, creation?: EditorCreationHold) {
  if (blockSchema === undefined || creation === undefined) return [];
  const shapes = contentShapes(blockSchema);
  return $prose((ctx) => {
    const holding = new WeakMap<ProseMirrorNode, boolean>();
    const holds = (doc: ProseMirrorNode): boolean => {
      let known = holding.get(doc);
      if (known === undefined) {
        known = holdsWidenedContent(blockSchema, doc);
        holding.set(doc, known);
      }
      return known;
    };
    // Whether the document `tr` leaves holds widened content its start held none of. A node whose
    // children changed stands around a range the transaction changed, or inside it.
    const givesFirstWidened = (tr: Transaction): boolean => {
      if (!tr.docChanged || holds(tr.before)) return false;
      const { doc } = tr;
      let found = false;
      tr.mapping.maps.forEach((map, index) => {
        const later = tr.mapping.slice(index + 1);
        map.forEach((_oldStart, _oldEnd, newStart, newEnd) => {
          if (found) return;
          const from = later.map(newStart, -1);
          const to = Math.max(from, later.map(newEnd, 1));
          for (const $pos of [doc.resolve(from), doc.resolve(to)]) {
            for (let depth = $pos.depth; depth >= 0 && !found; depth--) {
              found = keepsContentShape(blockSchema, $pos.node(depth));
            }
          }
          doc.nodesBetween(from, to, (node) => {
            if (found) return false;
            found = keepsContentShape(blockSchema, node);
            return !found && !node.isTextblock;
          });
        });
      });
      if (!found) holding.set(doc, false);
      return found;
    };
    const declining = (doc: ProseMirrorNode): boolean =>
      creation.hold.current().state !== "allowed" && !holds(doc);
    const insideShaped = ($pos: ResolvedPos): boolean => {
      for (let depth = $pos.depth; depth > 0; depth--) {
        if (shapes.has($pos.node(depth).type.name)) return true;
      }
      return false;
    };
    // One report for each document state a decline met: an input rule tried after another on the
    // same keystroke, or a paste's trial before its edit, is the same decline.
    let reportedFor: EditorState | undefined;
    const report = (state: EditorState): void => {
      if (reportedFor === state) return;
      reportedFor = state;
      creation.onDeclined(creation.hold.current());
    };
    // Whether `fragment` holds a block other than a paragraph, which a paste would have put in
    // the typed block.
    const holdsBlocks = (fragment: Fragment): boolean => {
      let found = false;
      fragment.forEach((node) => {
        found ||= !node.isInline && node.type.name !== "paragraph";
      });
      return found;
    };
    // The blocks the editor's Markdown read makes of `text`, none where it refuses the text.
    const markdownOf = (text: string): Fragment => {
      try {
        const doc = ctx.get(parserCtx)(text);
        return typeof doc === "string" || !doc ? Fragment.empty : doc.content;
      } catch {
        return Fragment.empty;
      }
    };
    const wrapped = new WeakSet<object>();
    return new Plugin({
      key: new PluginKey("LEGION_CREATION_HOLD"),
      filterTransaction(tr, state) {
        if (!tr.docChanged || isTheDocumentsOwn(tr) || !declining(state.doc)) return true;
        if (!givesFirstWidened(tr)) return true;
        report(state);
        return false;
      },
      props: {
        handlePaste(view, event, slice) {
          const { clipboardData } = event;
          const { selection, schema } = view.state;
          if (!clipboardData || !declining(view.state.doc)) return false;
          if (!insideShaped(selection.$from) && !insideShaped(selection.$to)) return false;
          const paragraph = schema.nodes.paragraph;
          if (paragraph === undefined) return false;
          const html = clipboardData.getData("text/html");
          const text = clipboardData.getData("text/plain");
          const fromHtml = html.length > 0 && slice.content.size > 0;
          const paragraphs = fromHtml
            ? paragraphsOf(slice.content, paragraph)
            : linesOf(text, paragraph);
          if (paragraphs.length === 0) return false;
          // The paste declines what it would have made of blocks: the slice's own, or what the
          // Markdown read of plain text, which `clipboardPastePlugin` makes, would hold.
          if (holdsBlocks(fromHtml ? slice.content : markdownOf(text))) report(view.state);
          view.dispatch(
            view.state.tr
              .replaceSelection(Slice.maxOpen(Fragment.from(paragraphs)))
              .scrollIntoView()
              .setMeta("paste", true)
              .setMeta("uiEvent", "paste")
          );
          return true;
        },
        handleDrop(view, event, slice, moved) {
          const { doc, schema } = view.state;
          if (!declining(doc)) return false;
          const target = view.posAtCoords({ left: event.clientX, top: event.clientY });
          if (target === null) return false;
          const $target = doc.resolve(target.pos);
          const paragraph = schema.nodes.paragraph;
          if (!insideShaped($target) || paragraph === undefined) return false;
          const paragraphs = paragraphsOf(slice.content, paragraph);
          if (paragraphs.length === 0) return false;
          if (holdsBlocks(slice.content)) report(view.state);
          const text = Slice.maxOpen(Fragment.from(paragraphs));
          const tr = view.state.tr;
          if (moved) tr.deleteSelection();
          const at = tr.mapping.map(dropPoint(doc, $target.pos, text) ?? $target.pos);
          tr.replaceRange(at, at, text);
          view.focus();
          view.dispatch(tr.setMeta("uiEvent", "drop"));
          return true;
        },
      },
      // The input rules plugin reads its rules from `inputRulesCtx` once the editor's state is
      // built, after every plugin has added its own, so each rule is wrapped here, as the view
      // starts, where all of them are known; a view the plugin set makes again wraps none twice.
      view() {
        for (const rule of ctx.get(inputRulesCtx)) {
          if (wrapped.has(rule)) continue;
          wrapped.add(rule);
          const held = rule as unknown as { handler: InputRuleHandler };
          const handler = held.handler;
          held.handler = (state, match, start, end) => {
            const tr = handler(state, match, start, end);
            if (tr === null || !declining(state.doc) || !givesFirstWidened(tr)) return tr;
            report(state);
            return null;
          };
        }
        return {};
      },
    });
  });
}
