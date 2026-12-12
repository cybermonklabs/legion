/**
 * The room each level of a document's nesting keeps for its text (`./nesting-room.css`): a list's
 * item, a quote and a typed block indent their content while the box that holds them leaves room
 * for that indent and twenty zeros of the widest font a text block inside them is drawn in, the
 * blocks of the levels they hold included. A heading at the bottom of a deep list needs that room
 * in its own font at every level above it, which a level's own `20ch` does not leave it.
 *
 * CSS has no length that is twenty characters of another element's font, so this plugin reads
 * the fonts off the drawing and gives each level the width as the custom property
 * `--proof-nesting-room`, in a node decoration: a host writes nothing into the editor's own
 * nodes, and a decoration is in no saved document. A level whose widest text is in its own font
 * is given nothing, so its gate reads `20ch` as it did before this plugin. A custom property is
 * inherited, so a level is given a width only where it differs from the one the level around it
 * has, and `20ch` where its widest text is in its own font inside a level that keeps more.
 *
 * A level is the element a gate is on: an `li`, a `blockquote` and a typed block's `section`
 * (`data-proof-block-type`). A text block is a `p`, a heading or a `pre` at any depth inside it,
 * an empty one too, since the reader types into it next. Neither is read inside what a node view
 * or a widget draws that is not the document (`contenteditable="false"`). Twenty zeros are drawn
 * in each font in a probe on the page's body, outside the editor's DOM, and taken out again in
 * the same frame.
 *
 * The reading waits for the next animation frame after a change of the document or of the view's
 * props, and reads each element's font again then, since a node view can keep an element while
 * its attributes or the host's styles change. A face that loads also reads every width again, and
 * a change of the editor's width, where a media query can set another font, every font. A change
 * of the selection reads nothing, and the reading waits out a composition. The transaction
 * that carries the decorations changes no document, and the decorations change no font and no
 * width of the editor, so they start no reading of their own.
 */
import { type EditorState, Plugin, PluginKey, type PluginView } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { afterTheComposition, canReadTheCaret, readThePage } from "./progressive-build";
import { resizeObserverOf } from "./scroller-names";

/** The custom property a level's gate reads its room from (`./nesting-room.css`). */
const ROOM = "--proof-nesting-room";

/** The room of a level whose widest text is in its own font, which its gate reads without one. */
const OWN_FONT = "20ch";

/** The elements the document's text is drawn in: a paragraph, a heading and a code block. */
const TEXT_BLOCKS: Readonly<Record<string, true>> = {
  H1: true,
  H2: true,
  H3: true,
  H4: true,
  H5: true,
  H6: true,
  P: true,
  PRE: true,
};

/** The elements of a list's item and a quote; a typed block's `section` is named by its type. */
const LEVELS: Readonly<Record<string, true>> = { BLOCKQUOTE: true, LI: true };

/** The computed properties that decide how wide a run of zeros is drawn. */
const FONT_PROPERTIES = [
  "font-family",
  "font-feature-settings",
  "font-kerning",
  "font-optical-sizing",
  "font-size",
  "font-stretch",
  "font-style",
  "font-variant",
  "font-variation-settings",
  "font-weight",
  "letter-spacing",
  "text-rendering",
] as const;

const key = new PluginKey<DecorationSet>("nesting-room");

/** One level of the drawing: its element, the level that holds it, its own font and the fonts of
 *  the text blocks it holds outside the levels it holds; once their widths are read, the widest
 *  twenty zeros of all the text it holds, and the room it keeps. */
interface Level {
  readonly element: Element;
  readonly holder: Level | undefined;
  readonly font: string;
  readonly texts: Set<string>;
  widest: number;
  room: string;
}

/** The levels drawn under `root`, each before the levels it holds, with the fonts `fontOf` reads.
 *  A text block no level holds is read for no font. */
function readLevels(root: Element, fontOf: (element: Element) => string): Level[] {
  const levels: Level[] = [];
  const walk = (element: Element, holder: Level | undefined): void => {
    for (const child of element.children) {
      if (child.getAttribute("contenteditable") === "false") continue;
      if (TEXT_BLOCKS[child.tagName] === true) {
        holder?.texts.add(fontOf(child));
      } else if (LEVELS[child.tagName] === true || child.hasAttribute("data-proof-block-type")) {
        const level: Level = {
          element: child,
          font: fontOf(child),
          holder,
          room: OWN_FONT,
          texts: new Set(),
          widest: 0,
        };
        levels.push(level);
        walk(child, level);
      } else {
        walk(child, holder);
      }
    }
  };
  walk(root, undefined);
  return levels;
}

/** The width of twenty zeros in each of `fonts`, drawn in probes on `document`'s body and read in
 *  one layout. */
function twentyZeros(document: Document, fonts: readonly string[]): number[] {
  const probes = fonts.map((font) => {
    const probe = document.createElement("span");
    probe.textContent = "0".repeat(20);
    const values = JSON.parse(font) as string[];
    FONT_PROPERTIES.forEach((property, index) => {
      probe.style.setProperty(property, values[index] ?? "");
    });
    probe.style.setProperty("position", "fixed");
    probe.style.setProperty("left", "0");
    probe.style.setProperty("top", "0");
    probe.style.setProperty("visibility", "hidden");
    probe.style.setProperty("white-space", "pre");
    return probe;
  });
  document.body.append(...probes);
  const widths = probes.map((probe) => probe.getBoundingClientRect().width);
  for (const probe of probes) probe.remove();
  return widths;
}

/** The decoration that gives `room` to the node `element` draws, or to the node whose drawing
 *  wraps it (a block a thread is anchored to), from which `element` inherits it. */
function roomOf(view: EditorView, element: Element, room: string): Decoration | undefined {
  const $inside = view.state.doc.resolve(view.posAtDOM(element, 0));
  for (let depth = $inside.depth; depth > 0; depth -= 1) {
    const position = $inside.before(depth);
    if (view.nodeDOM(position)?.contains(element)) {
      const end = position + $inside.node(depth).nodeSize;
      return Decoration.node(position, end, { style: `${ROOM}: ${room}` }, { room });
    }
  }
  return undefined;
}

function roomsOf(decorations: readonly Decoration[]): string {
  return decorations
    .map(({ from, spec, to }) => `${from}:${to}:${spec.room}`)
    .sort()
    .join(" ");
}

class NestingRoom implements PluginView {
  /** Each element's font, as the JSON of its `FONT_PROPERTIES`. */
  private fonts = new WeakMap<Element, string>();
  /** The width of twenty zeros in each font. */
  private readonly widths = new Map<string, number>();
  private readonly sizes: ResizeObserver | undefined;
  private readonly faces: FontFaceSet | undefined;
  private frame: number | undefined;
  private width: number | undefined;
  private composing = false;
  private destroyed = false;

  constructor(private readonly view: EditorView) {
    const Sizes = resizeObserverOf(view);
    this.sizes = Sizes === undefined ? undefined : new Sizes(() => this.resized());
    this.sizes?.observe(view.dom);
    this.faces = view.dom.ownerDocument.fonts;
    this.faces?.addEventListener("loadingdone", this.fontsLoaded);
    this.schedule();
  }

  /** A new document, or new props, which can draw the same document anew (a host's node views). */
  update(view: EditorView, previous: EditorState): void {
    if (view.state.doc !== previous.doc || view.state === previous) {
      // Node views can retain their elements while attributes or host styles change the font.
      this.fonts = new WeakMap();
      this.schedule();
    }
  }

  destroy(): void {
    this.destroyed = true;
    if (this.frame !== undefined) {
      this.view.dom.ownerDocument.defaultView?.cancelAnimationFrame(this.frame);
    }
    this.sizes?.disconnect();
    this.faces?.removeEventListener("loadingdone", this.fontsLoaded);
  }

  private readonly fontsLoaded = (): void => {
    this.fonts = new WeakMap();
    this.widths.clear();
    this.schedule();
  };

  /** A change of the editor's width, not of its height, which the rooms themselves change. */
  private resized(): void {
    const width = this.view.dom.clientWidth;
    if (width === this.width) return;
    this.width = width;
    this.fonts = new WeakMap();
    this.schedule();
  }

  private schedule(): void {
    const win = this.view.dom.ownerDocument.defaultView;
    if (this.destroyed || this.frame !== undefined || win === null) return;
    this.frame = win.requestAnimationFrame(() => {
      this.frame = undefined;
      this.measure();
    });
  }

  private afterComposition(): void {
    if (this.composing) return;
    this.composing = true;
    void afterTheComposition(this.view).then(() => {
      this.composing = false;
      this.schedule();
    });
  }

  private measure(): void {
    const { view } = this;
    const win = view.dom.ownerDocument.defaultView;
    if (this.destroyed || view.isDestroyed || win === null) return;
    if (view.composing) {
      this.afterComposition();
      return;
    }
    const used = new Set<string>();
    const fontOf = (element: Element): string => {
      let font = this.fonts.get(element);
      if (font === undefined) {
        const style = win.getComputedStyle(element);
        font = JSON.stringify(FONT_PROPERTIES.map((property) => style.getPropertyValue(property)));
        this.fonts.set(element, font);
      }
      used.add(font);
      return font;
    };
    const levels = readLevels(view.dom, fontOf);
    const unread = [...used].filter((font) => !this.widths.has(font));
    if (unread.length > 0) {
      const widths = twentyZeros(view.dom.ownerDocument, unread);
      unread.forEach((font, index) => {
        this.widths.set(font, widths[index] ?? 0);
      });
    }
    for (let index = levels.length - 1; index >= 0; index -= 1) {
      const level = levels[index];
      for (const font of level.texts) {
        level.widest = Math.max(level.widest, this.widths.get(font) ?? 0);
      }
      if (level.holder !== undefined) {
        level.holder.widest = Math.max(level.holder.widest, level.widest);
      }
    }
    const decorations: Decoration[] = [];
    for (const level of levels) {
      const own = level.widest === 0 || level.widest === this.widths.get(level.font);
      level.room = own ? OWN_FONT : `${level.widest}px`;
      if (level.room === (level.holder?.room ?? OWN_FONT)) continue;
      const decoration = roomOf(view, level.element, level.room);
      if (decoration !== undefined) decorations.push(decoration);
    }
    const current = key.getState(view.state) ?? DecorationSet.empty;
    if (roomsOf(current.find()) === roomsOf(decorations)) return;
    // The dispatch has ProseMirror write the editor's selection over the page's, so it first reads
    // a caret move the page holds unread, as the editor's other late decorations do. A change it
    // reads moves the positions above and schedules a reading of its own.
    const { doc } = view.state;
    if (canReadTheCaret(view)) readThePage(view);
    if (view.state.doc !== doc) return;
    view.dispatch(
      view.state.tr
        .setMeta(key, DecorationSet.create(doc, decorations))
        .setMeta("addToHistory", false)
    );
  }
}

/** Gives each list item, quote and typed block the room its widest text needs, for the gates of
 *  `./nesting-room.css` and the host's own. */
export const nestingRoomPlugin = $prose(
  () =>
    new Plugin<DecorationSet>({
      key,
      state: {
        init: () => DecorationSet.empty,
        apply: (transaction, rooms) =>
          (transaction.getMeta(key) as DecorationSet | undefined) ??
          rooms.map(transaction.mapping, transaction.doc),
      },
      props: { decorations: (state) => key.getState(state) },
      view: (view) => new NestingRoom(view),
    })
);
