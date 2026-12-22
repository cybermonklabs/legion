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
 * Text and inline changes inside text blocks schedule nothing. A text block's wrapper can also
 * be replaced just to synchronize its derived id. That replacement needs no font read only when
 * the applicable stylesheets prove ids irrelevant; otherwise attribute and element changes
 * refresh the whole drawing because contextual selectors can affect fonts outside their subtree.
 * The observer stays connected during decoration writes: it ignores only style changes confined
 * to the room this plugin last assigned, not other changes made in the same update. A missing
 * room is read again because document replacement can drop decorations while retaining DOM.
 * New host props, loaded faces and editor width changes also refresh the drawing. Reads wait
 * out composition, and late decoration writes first synchronize the caret with the page.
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

interface StyleIdCache {
  snapshot: readonly string[] | undefined;
  ids: ReadonlySet<string> | undefined;
  dirty: boolean;
}

const MAX_STYLE_SNAPSHOT_ENTRIES = 1024;
const MAX_STYLE_SNAPSHOT_CHARACTERS = 1_048_576;

/** What one top-level rule tells `idsUsedByStyles`: whether it and every rule nested in it leave
 *  ids irrelevant to fonts, and the ids its selectors name. */
interface RuleVerdict {
  readonly safe: boolean;
  readonly ids: readonly string[];
}

/** Each top-level rule's verdict by its kind and its text, which hold all the verdict reads: a
 *  grouping rule's text holds its nested rules' selectors and declarations. A page reads its sheets
 *  again at every change of any of them (a code-split chunk's sheet arriving, a host taking out a
 *  rule and putting it back), so a rule read before is not read again. Shared by every editor of
 *  this realm, as a verdict depends on nothing else. Its keys hold at most four snapshots' worth
 *  of text; past that it starts again empty. */
const ruleVerdicts = new Map<string, RuleVerdict>();
const MAX_RULE_VERDICT_CHARACTERS = 4 * MAX_STYLE_SNAPSHOT_CHARACTERS;
let ruleVerdictCharacters = 0;

/** Whether `rule`, and each rule nested in it, leaves ids irrelevant to fonts. The ids its
 *  selectors name are added to `ids`. */
function ruleIsSafe(rule: CSSRule, ids: Set<string>): boolean {
  const styled = rule as CSSStyleRule;
  if (rule.type === 1) {
    // A hash escaped inside a utility class is not an id selector. Escapes elsewhere
    // remain uncertain, including escaped attribute names and pseudo-classes.
    const selector = styled.selectorText
      .replace(/\.(?:\\(?:[0-9a-f]{1,6}\s?|[^\r\n\f])|[-\w\u0080-\uffff])+/gi, "")
      .replace(/#([-\w\u0080-\uffff]+)/g, (_, id: string) => {
        ids.add(id.toLowerCase());
        return "";
      });
    if (/[#\\]|\[\s*(?:[-\w*]*\|)?id\b|:target\b|\/\*/i.test(selector)) return false;
  } else if (
    ![4, 5, 7, 8, 10, 12].includes(rule.type) &&
    rule.constructor.name !== "CSSLayerBlockRule" &&
    rule.constructor.name !== "CSSLayerStatementRule" &&
    rule.constructor.name !== "CSSContainerRule" &&
    rule.constructor.name !== "CSSNestedDeclarationsRule" &&
    rule.constructor.name !== "CSSPropertyRule"
  ) {
    return false;
  }
  const initial = (rule as CSSRule & { initialValue?: string }).initialValue ?? "";
  if (styled.style !== undefined || initial !== "") {
    const declarations = `${styled.style?.cssText ?? ""} ${initial}`
      .replace(/\\([0-9a-f]{1,6})\s?|\\(.)/gi, (_, hex: string | undefined, character: string) =>
        hex === undefined ? character : String.fromCodePoint(Number.parseInt(hex, 16))
      )
      .replace(/\/\*[\s\S]*?\*\//g, "");
    if (/\battr\(\s*(?:[-\w*]*\|)?id\b/i.test(declarations)) return false;
  }
  const nested = rule as CSSGroupingRule;
  if (nested.cssRules !== undefined) {
    for (const inner of nested.cssRules) if (!ruleIsSafe(inner, ids)) return false;
  }
  return true;
}

function idsUsedByStyles(root: Element, cache: StyleIdCache): ReadonlySet<string> | undefined {
  const document = root.ownerDocument;
  if (root.getRootNode() !== document) {
    cache.snapshot = undefined;
    cache.ids = undefined;
    cache.dirty = true;
    return undefined;
  }
  const snapshot: string[] = [];
  // Each top-level rule with its text, the snapshot's entry for it.
  const rules: { readonly rule: CSSRule; readonly text: string }[] = [];
  let cacheable = true;
  try {
    const sheets = [...document.styleSheets, ...(document.adoptedStyleSheets ?? [])];
    let characters = 0;
    for (const sheet of sheets) {
      const context = JSON.stringify([sheet.href, sheet.disabled, sheet.media.mediaText]);
      characters += context.length;
      if (
        snapshot.length === MAX_STYLE_SNAPSHOT_ENTRIES ||
        characters > MAX_STYLE_SNAPSHOT_CHARACTERS
      ) {
        cacheable = false;
        break;
      }
      snapshot.push(context);
      for (const rule of sheet.cssRules) {
        // A grouping rule's serialization includes its nested selectors and declarations.
        // An import serializes only its URL, not the imported sheet's changing contents.
        if (rule.type === 3) {
          cacheable = false;
          break;
        }
        const text = rule.cssText;
        characters += text.length;
        if (
          snapshot.length === MAX_STYLE_SNAPSHOT_ENTRIES ||
          characters > MAX_STYLE_SNAPSHOT_CHARACTERS
        ) {
          cacheable = false;
          break;
        }
        snapshot.push(text);
        rules.push({ rule, text });
      }
      if (!cacheable) break;
    }
    if (
      cacheable &&
      cache.snapshot !== undefined &&
      snapshot.length === cache.snapshot.length &&
      snapshot.every((text, index) => text === cache.snapshot?.[index])
    ) {
      return cache.ids;
    }
  } catch {
    cache.snapshot = undefined;
    cache.ids = undefined;
    cache.dirty = true;
    return undefined;
  }
  cache.snapshot = undefined;
  cache.ids = undefined;
  cache.dirty = true;
  if (!cacheable) return undefined;
  const ids = new Set<string>();
  try {
    for (const { rule, text } of rules) {
      const key = `${rule.constructor.name}\n${text}`;
      let verdict = ruleVerdicts.get(key);
      if (verdict === undefined) {
        const named = new Set<string>();
        verdict = { safe: ruleIsSafe(rule, named), ids: [...named] };
        if (ruleVerdictCharacters + key.length > MAX_RULE_VERDICT_CHARACTERS) {
          ruleVerdicts.clear();
          ruleVerdictCharacters = 0;
        }
        ruleVerdicts.set(key, verdict);
        ruleVerdictCharacters += key.length;
      }
      if (!verdict.safe) {
        // The same sheets give the same verdict, so they are kept, with no ids, and read again
        // only once they change.
        cache.snapshot = snapshot;
        return undefined;
      }
      for (const id of verdict.ids) ids.add(id);
    }
  } catch {
    // An opaque sheet can contain contextual selectors just as a readable one can.
    return undefined;
  }
  cache.snapshot = snapshot;
  cache.ids = ids;
  return ids;
}

function replacedTextBlock(
  record: MutationRecord,
  records: readonly MutationRecord[]
): { removal: MutationRecord; before: string | null; after: string | null } | undefined {
  if (record.addedNodes.length !== 1 || record.removedNodes.length > 1) return undefined;
  const after = record.addedNodes[0];
  const position = records.indexOf(record);
  const removal =
    record.removedNodes.length === 1
      ? record
      : records.find(
          (candidate, index) =>
            index > position &&
            candidate.target === record.target &&
            candidate.type === "childList" &&
            candidate.addedNodes.length === 0 &&
            candidate.removedNodes.length === 1 &&
            candidate.previousSibling === after
        );
  const before = removal?.removedNodes[0];
  if (after.nodeType !== 1 || before?.nodeType !== 1 || before.parentNode !== null) {
    return undefined;
  }
  const old = before as Element;
  const fresh = after as Element;
  if (
    TEXT_BLOCKS[old.tagName] !== true ||
    old.tagName !== fresh.tagName ||
    old.namespaceURI !== fresh.namespaceURI ||
    old.getAttribute("id") === fresh.getAttribute("id") ||
    /attr|\\/i.test(fresh.getAttribute("style") ?? "") ||
    old.attributes.length - Number(old.hasAttribute("id")) !==
      fresh.attributes.length - Number(fresh.hasAttribute("id"))
  ) {
    return undefined;
  }
  for (const attribute of old.attributes) {
    if (attribute.name !== "id" && fresh.getAttribute(attribute.name) !== attribute.value) {
      return undefined;
    }
  }
  if (
    removal === undefined ||
    after.parentNode !== record.target ||
    after.nextSibling !== removal.nextSibling ||
    (removal === record && after.previousSibling !== record.previousSibling)
  ) {
    return undefined;
  }
  // The later removal places the new wrapper immediately before the old one. Any other move
  // of either wrapper invalidates that positional proof, even if the final siblings agree.
  let children = 0;
  for (const candidate of records) {
    if (candidate.type !== "childList") continue;
    for (const added of candidate.addedNodes) {
      if (added === before || (added === after && candidate !== record)) return undefined;
    }
    for (const removed of candidate.removedNodes) {
      if (removed === after || (removed === before && candidate !== removal)) return undefined;
      if (candidate.target === before) {
        if (removed !== after.childNodes[children]) return undefined;
        children += 1;
      }
    }
  }
  if (old.hasChildNodes() || children === 0 || children !== after.childNodes.length) {
    return undefined;
  }
  return { removal, before: old.getAttribute("id"), after: fresh.getAttribute("id") };
}

class NestingRoom implements PluginView {
  private readonly widths = new Map<string, number>();
  private readonly styles: StyleIdCache = { snapshot: undefined, ids: undefined, dirty: true };
  private given = new WeakMap<Element, string>();
  private readonly scratch: CSSStyleDeclaration;
  private readonly mutations: MutationObserver | undefined;
  private readonly sizes: ResizeObserver | undefined;
  private readonly faces: FontFaceSet | undefined;
  private frame: number | undefined;
  private width: number | undefined;
  private composing = false;
  private destroyed = false;

  constructor(private readonly view: EditorView) {
    const document = view.dom.ownerDocument;
    const Sizes = resizeObserverOf(view);
    this.sizes = Sizes === undefined ? undefined : new Sizes(() => this.resized());
    this.sizes?.observe(view.dom);
    this.scratch = document.createElement("span").style;
    const Mutations = document.defaultView?.MutationObserver;
    this.mutations = Mutations === undefined ? undefined : new Mutations(this.changed);
    this.mutations?.observe(view.dom, {
      attributeOldValue: true,
      attributes: true,
      childList: true,
      subtree: true,
    });
    this.faces = document.fonts;
    this.faces?.addEventListener("loadingdone", this.fontsLoaded);
    this.schedule();
  }

  update(view: EditorView, previous: EditorState): void {
    if (view.state === previous) this.schedule();
  }

  destroy(): void {
    this.destroyed = true;
    if (this.frame !== undefined) {
      this.view.dom.ownerDocument.defaultView?.cancelAnimationFrame(this.frame);
    }
    this.mutations?.disconnect();
    this.sizes?.disconnect();
    this.faces?.removeEventListener("loadingdone", this.fontsLoaded);
    this.styles.snapshot = undefined;
    this.styles.ids = undefined;
  }

  private readonly fontsLoaded = (): void => {
    this.widths.clear();
    this.schedule();
  };

  private readonly changed = (records: readonly MutationRecord[]): void => {
    let ids: ReadonlySet<string> | undefined;
    let readIds = false;
    const unstyledId = (before: string | null, after: string | null): boolean => {
      if (!readIds) {
        ids = idsUsedByStyles(this.view.dom, this.styles);
        readIds = true;
      }
      return (
        !this.styles.dirty &&
        ids !== undefined &&
        !ids.has((before ?? "").toLowerCase()) &&
        !ids.has((after ?? "").toLowerCase())
      );
    };
    const replacements = new Set<MutationRecord>();
    for (const record of records) {
      if (replacements.has(record)) continue;
      if (record.target.nodeType !== 1) continue;
      const target = record.target as Element;
      if (record.type === "attributes") {
        const name = record.attributeName ?? "";
        if (record.oldValue === target.getAttribute(name)) continue;
        if (name === "style" && this.ownStyle(record, target)) continue;
        if (
          name === "id" &&
          TEXT_BLOCKS[target.tagName] === true &&
          !/attr|\\/i.test(target.getAttribute("style") ?? "") &&
          unstyledId(record.oldValue, target.getAttribute("id"))
        ) {
          continue;
        }
      } else {
        let elements = false;
        for (const node of record.addedNodes) {
          if (node.nodeType === 1) elements = true;
        }
        if (!elements) {
          for (const node of record.removedNodes) {
            if (node.nodeType === 1) elements = true;
          }
        }
        if (!elements) continue;
        const replacement = replacedTextBlock(record, records);
        if (replacement !== undefined && unstyledId(replacement.before, replacement.after)) {
          replacements.add(replacement.removal);
          continue;
        }
      }
      // readLevels reads neither inside text blocks (a typed mark wraps inline content there) nor
      // in slots and widgets. Attributes start at the parent so the target's own changes count.
      let at = record.type === "attributes" ? target.parentElement : target;
      while (at !== null && at !== this.view.dom) {
        if (TEXT_BLOCKS[at.tagName] === true || at.getAttribute("contenteditable") === "false") {
          break;
        }
        at = at.parentElement;
      }
      if (target !== this.view.dom && at !== this.view.dom) continue;
      this.schedule();
      return;
    }
  };

  private ownStyle(record: MutationRecord, element: Element): boolean {
    const { scratch } = this;
    scratch.cssText = record.oldValue ?? "";
    scratch.removeProperty(ROOM);
    const before = scratch.cssText;
    scratch.cssText = element.getAttribute("style") ?? "";
    const room = scratch.getPropertyValue(ROOM).trim();
    scratch.removeProperty(ROOM);
    return scratch.cssText === before && room === (this.given.get(element) ?? "");
  }

  /** A change of the editor's width, not of its height, which the rooms themselves change. */
  private resized(): void {
    const width = this.view.dom.clientWidth;
    if (width === this.width) return;
    this.width = width;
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
    // A changed stylesheet invalidates rooms even when its new selectors no longer use the id.
    idsUsedByStyles(view.dom, this.styles);
    const used = new Set<string>();
    const fontOf = (element: Element): string => {
      const style = win.getComputedStyle(element);
      const font = JSON.stringify(
        FONT_PROPERTIES.map((property) => style.getPropertyValue(property))
      );
      used.add(font);
      return font;
    };
    const levels = readLevels(view.dom, fontOf);
    this.styles.dirty = false;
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
    const same = roomsOf(current.find()) === roomsOf(decorations);
    const { doc } = view.state;
    if (!same) {
      // The dispatch writes the editor's selection over the page's, so first read any caret move
      // the page holds unread. A flushed edit invalidates the positions measured above.
      if (canReadTheCaret(view)) readThePage(view);
      if (view.state.doc !== doc) {
        this.schedule();
        return;
      }
    }
    this.given = new WeakMap();
    for (const decoration of decorations) {
      const element = view.nodeDOM(decoration.from);
      if (element?.nodeType === 1) this.given.set(element as Element, decoration.spec.room);
    }
    if (same) return;
    view.dispatch(
      view.state.tr
        .setMeta(key, DecorationSet.create(doc, decorations))
        .setMeta("addToHistory", false)
    );
  }
}

/** Gives each list item, quote and typed block the room its widest text needs, for the gates of
 *  `./nesting-room.css` and the host's own. */
export function nestingRoom(): Plugin<DecorationSet> {
  return new Plugin<DecorationSet>({
    key,
    state: {
      init: () => DecorationSet.empty,
      apply: (transaction, rooms) =>
        (transaction.getMeta(key) as DecorationSet | undefined) ??
        rooms.map(transaction.mapping, transaction.doc),
    },
    props: { decorations: (state) => key.getState(state) },
    view: (view) => new NestingRoom(view),
  });
}

export const nestingRoomPlugin = $prose(nestingRoom);
