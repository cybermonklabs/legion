/**
 * The host's drawing under a paragraph that holds one link and nothing else, such as the lines a
 * GitHub line link names. The drawing is view state: a widget decoration placed after the paragraph,
 * which ProseMirror reads no mutation of and which is no part of the document, its Markdown or a
 * Yjs update, so the paragraph stays the editable link it is. The host says which addresses it
 * draws (`previews`) and fills each widget itself (`draw`); a widget it leaves empty shows nothing.
 *
 * A paragraph at any depth gets one: in a quote, and in a list item, loose or tight, a task item's
 * and one followed by a nested list among them, where the widget sits after the paragraph and
 * before the rest of the item, so the item and the list around it stay as they are.
 */
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";

/** What the host draws under a paragraph that holds one link and nothing else. */
export interface LinkPreviewDrawer {
  /** Whether the host draws anything for the link's address; a link it does not gets no widget. */
  previews(href: string): boolean;
  /** Fills `container`, the widget the editor places after the paragraph, and answers its cancel,
   *  which the editor calls when the widget leaves the view. */
  draw(href: string, container: HTMLElement): () => void;
}

const key = new PluginKey<DecorationSet>("link-previews");

/** The address of the one link `node` holds, where `node` is a paragraph whose every inline node
 *  is under one link mark of that address, whatever other marks it carries: text, or an inline
 *  formula, which carries its surrounding marks itself while its source takes none (`./math.ts`).
 *  A link under emphasis, or whose words hold a formula, is still the paragraph's one link, as a
 *  rendered body reads it; undefined for every other node, one holding words beside the link or
 *  another inline node among them. */
function standaloneLinkHref(node: ProseMirrorNode): string | undefined {
  if (node.type.name !== "paragraph" || node.childCount === 0) return undefined;
  let href: string | undefined;
  for (let index = 0; index < node.childCount; index += 1) {
    const child = node.child(index);
    const marked = child.isText || child.type.name === "math_inline";
    const link = marked ? child.marks.find((mark) => mark.type.name === "link") : undefined;
    const address: unknown = link?.attrs.href;
    if (typeof address !== "string" || (href !== undefined && address !== href)) return undefined;
    href = address;
  }
  return href;
}

/** The editor's link previews, drawn by `drawLinkPreview`; without one, no paragraph gets any. */
export function linkPreviewsPlugin(drawLinkPreview?: LinkPreviewDrawer) {
  // The cancel of each widget's drawing, by the widget, which its decoration's destroy calls.
  const cancels = new WeakMap<Node, () => void>();
  // The address each textblock gets a preview of, null for none. A node never changes, and the
  // drawer is this plugin's for good, so a block a change left as it was is not read again.
  const previewed = new WeakMap<ProseMirrorNode, string | null>();
  function previewOf(node: ProseMirrorNode, drawer: LinkPreviewDrawer): string | null {
    let href = previewed.get(node);
    if (href === undefined) {
      const standalone = standaloneLinkHref(node);
      href = standalone !== undefined && drawer.previews(standalone) ? standalone : null;
      previewed.set(node, href);
    }
    return href;
  }
  function decorations(doc: ProseMirrorNode): DecorationSet {
    if (drawLinkPreview === undefined) return DecorationSet.empty;
    const widgets: Decoration[] = [];
    doc.descendants((node, position) => {
      if (!node.isTextblock) return true;
      const href = previewOf(node, drawLinkPreview);
      if (href !== null) {
        widgets.push(
          Decoration.widget(
            position + node.nodeSize,
            (view) => {
              const container = view.dom.ownerDocument.createElement("div");
              container.contentEditable = "false";
              container.dataset.linkPreview = "";
              cancels.set(container, drawLinkPreview.draw(href, container));
              return container;
            },
            {
              destroy: (widget) => cancels.get(widget)?.(),
              ignoreSelection: true,
              key: `link-preview ${href}`,
              side: -1,
              stopEvent: () => true,
            }
          )
        );
      }
      return false;
    });
    return DecorationSet.create(doc, widgets);
  }

  return $prose(
    () =>
      new Plugin<DecorationSet>({
        key,
        state: {
          init: (_, state) => decorations(state.doc),
          apply: (transaction, previous) =>
            transaction.docChanged ? decorations(transaction.doc) : previous,
        },
        props: { decorations: (state) => key.getState(state) },
      })
  );
}
