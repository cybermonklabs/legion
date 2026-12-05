import type { NodeType, Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { headingIdGenerator, headingSchema } from "@milkdown/preset-commonmark";
import { changedSince } from "./changed-document-range";

type Heading = { block: number; offset: number; base: string; id: string };

function headingsIn(
  block: ProseMirrorNode,
  index: number,
  type: NodeType,
  getId: (node: ProseMirrorNode) => string
) {
  let found: Heading[] | undefined;
  const collect = (node: ProseMirrorNode, offset: number) => {
    if (node.type === type) {
      if (node.textContent.trim()) {
        found ??= [];
        found.push({ base: getId(node), block: index, id: node.attrs.id, offset });
      }
      return false;
    }
    return !node.isLeaf && !node.isTextblock;
  };
  if (collect(block, 0)) {
    block.descendants((node, pos) => collect(node, pos + 1));
  }
  return found;
}

/** Like CommonMark's sync, but a plain edit never inspects any unchanged block's headings.
 *  `visit` is called for each top-level block whose headings it reads. */
export function createIndexedHeadingIds(
  type: NodeType,
  getId: (node: ProseMirrorNode) => string,
  visit?: () => void
): Plugin {
  const key = new PluginKey("MILKDOWN_HEADING_ID");
  let pending: Transaction[] = [];

  return new Plugin({
    key,
    state: {
      init: () => null,
      apply(tr) {
        if (tr.docChanged && !tr.getMeta(key)) pending.push(tr);
        return null;
      },
    },
    view(view) {
      // Sparse, by top-level index: no entry per paragraph. Offsets within a block do not
      // move when a preceding block grows. Only look up absolute positions for id writes.
      const blocks = new Map<number, Heading[]>();
      const byBase = new Map<string, Set<Heading>>();
      let previous: ProseMirrorNode | undefined;
      // The document the plugin's own id write starts from, while the editor takes that write.
      let writing: ProseMirrorNode | undefined;
      // The names whose id write the editor did not take, renumbered again at its next change.
      const owed = new Set<string>();
      const sync = (view: EditorView) => {
        const { state } = view;
        const { doc } = state;
        if (doc === previous || view.composing) return;
        // An editor may refuse the id write, as Dispatch's row editor refuses every edit of its own
        // while it holds no block (`holdEditsToBlock`), or undo it in a transaction it appends. It
        // still updates this view, with a document that reads as the one the write started from:
        // nothing changed there, and writing again would be refused again, inside this write.
        if (writing !== undefined && doc.eq(writing)) return;
        const range = changedSince(previous, doc, pending);
        let from = 0;
        let to = doc.childCount;
        let changedIds: Set<string> | undefined;
        if (range) {
          from = range.from;
          to = range.newEnd;
          const shift = to - range.oldEnd;
          for (let i = from; i < range.oldEnd; i++) {
            const headings = blocks.get(i);
            if (headings === undefined) continue;
            for (const heading of headings) {
              changedIds ??= new Set();
              changedIds.add(heading.base);
              byBase.get(heading.base)?.delete(heading);
            }
            blocks.delete(i);
          }
          if (shift !== 0) {
            const suffix = [...blocks].filter(([index]) => index >= range.oldEnd);
            for (const [index] of suffix) blocks.delete(index);
            for (const [index, headings] of suffix) {
              const next = index + shift;
              blocks.set(next, headings);
              for (const heading of headings) heading.block = next;
            }
          }
        } else {
          blocks.clear();
          byBase.clear();
        }
        for (let i = from; i < to; i++) {
          visit?.();
          const headings = headingsIn(doc.child(i), i, type, getId);
          if (headings === undefined) continue;
          blocks.set(i, headings);
          for (const heading of headings) {
            changedIds ??= new Set();
            changedIds.add(heading.base);
            let group = byBase.get(heading.base);
            if (group === undefined) {
              group = new Set();
              byBase.set(heading.base, group);
            }
            group.add(heading);
          }
        }
        pending = [];
        previous = doc;
        for (const base of owed) {
          changedIds ??= new Set();
          changedIds.add(base);
        }
        owed.clear();
        if (changedIds === undefined) return;

        // A changed heading can renumber later duplicates, not headings of any other name.
        // Use the preset's object-based counting, including inherited names like `constructor`.
        const counts: Record<string, number> = {};
        let tr: Transaction | undefined;
        // Each heading whose id the write changes, with the id the document holds.
        const written: [Heading, string][] = [];
        for (const base of changedIds) {
          const group = byBase.get(base);
          if (group === undefined || group.size === 0) {
            byBase.delete(base);
            continue;
          }
          const ordered = [...group].sort((a, b) => a.block - b.block || a.offset - b.offset);
          for (const heading of ordered) {
            let id = base;
            if (counts[id]) {
              counts[id] += 1;
              id += `-#${counts[id]}`;
            } else counts[id] = 1;
            if (id === heading.id) continue;
            const pos = doc.resolve(0).posAtIndex(heading.block) + heading.offset;
            const node = doc.nodeAt(pos);
            if (node === null) continue;
            tr ??= state.tr.setMeta("addToHistory", false).setMeta(key, true);
            tr.setNodeMarkup(pos, undefined, { ...node.attrs, id });
            written.push([heading, heading.id]);
            heading.id = id;
          }
        }
        if (tr) {
          // The plugin already applied these id-only changes to its index. Reentrant updates
          // from this dispatch need to read only any further changes made by other plugins.
          previous = tr.doc;
          const outer = writing;
          writing = doc;
          try {
            view.dispatch(tr);
          } finally {
            writing = outer;
          }
          const taken = view.state.doc;
          if (taken !== previous && taken.eq(doc)) {
            // The editor refused the write or undid it: the index reads the document it holds,
            // and the next change asks again for each id the write held.
            previous = taken;
            pending = [];
            for (const [heading, id] of written) {
              heading.id = id;
              owed.add(heading.base);
            }
          }
        }
      };
      sync(view);
      return { update: sync };
    },
  });
}

export const indexedHeadingIds = $prose((ctx) =>
  createIndexedHeadingIds(headingSchema.type(ctx), ctx.get(headingIdGenerator.key))
);
