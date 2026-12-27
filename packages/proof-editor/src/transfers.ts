/**
 * What a person moves into or out of the editor, decided once, from the event that moves it: a
 * copy, a cut, a paste, a paste onto selected table cells (a grid paste), a drop of a drag of this
 * editor's own, a drop from another editor or window, and a move of blocks by a block's handle.
 * Every plugin whose rule turns on how text arrived reads this one decision rather than inferring
 * it from the state: the block ids' (./editor/schema/block-ids-plugin.ts, ./block-id-transfers.ts),
 * the record marks' (./record-mark-copies.ts), the clipboard's (./clipboard-paste.ts), the paste
 * put off past a composition (./composition-paste.ts) and the block handle's
 * (./outliner-controls.ts).
 *
 * The plugin's `handleDOMEvents.paste` and `.drop`, which run before every later plugin's and
 * before prosemirror-view's own handlers, classify each paste and drop event and run its handling
 * once more, inside, with the decision open: the event's parse and its insert, prosemirror-view's
 * own or a later plugin's, read it (`arrivingIn`), and each transaction that changes the document
 * while it is open carries it (`transferOf`), which `filterTransaction` records before any plugin
 * applies the transaction. It is kept beside the transaction rather than as its meta: a meta makes
 * the transaction not generic, and Milkdown's list-order sync passes over every batch holding one,
 * so a pasted ordered list would keep the bullet marker its parse gives each item. A paste a later
 * task makes of the event (`deferArrival`, `arriveLater`) is classified again from what it holds
 * then. A paste or a drag that code makes with no event is classified at its parse. The block
 * handle's drop, which the handle's own capture-phase listener takes before any of these, is
 * classified there (`handleDrop`), and its move carries it.
 *
 * The editor's copy writes a fresh token on each top-level element of its clipboard HTML, and a cut
 * (a local transaction with `uiEvent` `cut`) makes that copy the open cut, which its transaction
 * carries. The next paste or drop of any kind spends it, and an undo or a redo between them does
 * not; where the HTML of the paste or the drop that spent it carries its token, that
 * paste or drop is the cut's move (`Arrival.cut`).
 *
 * Whether a paste prefers plain text (Shift+Ctrl+V, and not Shift+Insert) is read from
 * prosemirror-view's own input state through `__prefersPlainPaste`, which the repository's patch of
 * prosemirror-view exports (docs/upstream.md).
 */
import { DOMSerializer, type Fragment } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import { CellSelection } from "@milkdown/kit/prose/tables";
import { __prefersPlainPaste, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { COPY_TOKEN_ATTR, carriesCopyToken } from "./clipboard-html";
import { uuidV4 } from "./editor/schema/uuid";
import { isTheDocumentsOwn } from "./progressive-build";

/** The editor's open cut: the token its clipboard HTML carries, and what it copied. */
export interface OpenCut {
  readonly token: string;
  readonly copy: Fragment;
}

/** A paste or a drop, as its event shows it. */
export interface Arrival {
  readonly kind: "paste" | "drop";
  /** A drop of this editor's own drag (`view.dragging`) or of a block's handle, rather than of
   *  another editor's or window's; false for every paste. */
  readonly local: boolean;
  /** A local drop that deletes what it drags where it stood. prosemirror-view decides this again
   *  from the drop event's own keys (`dragMoves`), whatever was held as the drag began, so the
   *  drop of the editor's own drag reads it there too (`dropMoves`). */
  readonly move: boolean;
  /** Read from the clipboard's plain text alone, as prosemirror-view parses a paste that prefers
   *  plain text, a clipboard with no HTML and a paste into code. */
  readonly plain: boolean;
  /** A paste onto selected table cells, which the clipboard writes cell by cell. */
  readonly grid: boolean;
  /** A move of blocks by a block's handle. */
  readonly handle: boolean;
  /** The open cut this paste or drop spent, where its clipboard HTML carries that cut's token: the
   *  paste or drop is that cut's move. */
  readonly cut: OpenCut | null;
}

/** A cut: the open cut it makes. */
export interface Cut {
  readonly kind: "cut";
  readonly cut: OpenCut;
}

export type Transfer = Arrival | Cut;

/** The key of the plugin's state, the open cut. */
const transferKey = new PluginKey<OpenCut | null>("proof-transfers");

/** Each transaction's transfer, kept beside it so that it stays generic (see above). */
const transfers = new WeakMap<Transaction, Transfer>();

/** The transfer `tr` applies: a cut, or the paste or drop it inserts. */
export function transferOf(tr: Transaction): Transfer | undefined {
  return transfers.get(tr);
}

/** `tr`, carrying `transfer`. */
export function withTransfer(tr: Transaction, transfer: Transfer): Transaction {
  transfers.set(tr, transfer);
  return tr;
}

/**
 * The keys of `copied` that an edit removed: each that fewer holders held after the edit than
 * before it. A block id's holders are blocks and a record mark's are characters of text; their
 * places are not read. For a key one holder held, this is the Design's rule for a cut: the copy
 * holds it, the document before the cut holds it, and the document after it does not. Counting
 * keeps it for an id a peer's change left on two blocks, of which the cut took one.
 */
export function removedHolders<K>(
  copied: Iterable<K>,
  before: ReadonlyMap<K, number>,
  after: ReadonlyMap<K, number>
): Set<K> {
  const removed = new Set<K>();
  for (const key of copied) {
    if ((before.get(key) ?? 0) > (after.get(key) ?? 0)) removed.add(key);
  }
  return removed;
}

const HANDLE_DROP: Arrival = {
  kind: "drop",
  local: true,
  move: true,
  plain: false,
  grid: false,
  handle: true,
  cut: null,
};

/** The plain text of a clipboard, as prosemirror-view's `getText` reads it. */
function clipboardText(data: DataTransfer): string {
  const text = data.getData("text/plain") || data.getData("Text");
  if (text) return text;
  return data.getData("text/uri-list").replace(/\r?\n/g, " ");
}

/** The open cut `cut` where `html` carries its token, and null otherwise. */
function namedIn(cut: OpenCut | null, html: string): OpenCut | null {
  return cut !== null && html !== "" && carriesCopyToken(html, cut.token) ? cut : null;
}

/** What a paste holds, as its event or a capture of it gives it, and whether it preferred plain
 *  text when it was made. */
export interface PasteData {
  readonly text: string;
  readonly html: string;
  readonly prefers: boolean;
}

/** Whether prosemirror-view parses a paste of `data` as plain text (`parseFromClipboard`). */
function readsAsText(view: EditorView, data: PasteData): boolean {
  const inCode = view.state.selection.$from.parent.type.spec.code === true;
  return data.text !== "" && (data.prefers || data.html === "" || inCode);
}

function pasteArrival(
  view: EditorView,
  plain: boolean,
  html: string,
  spent: OpenCut | null
): Arrival {
  return {
    kind: "paste",
    local: false,
    move: false,
    plain,
    grid: view.state.selection instanceof CellSelection,
    handle: false,
    cut: plain ? null : namedIn(spent, html),
  };
}

const NAVIGATOR = typeof navigator === "undefined" ? null : navigator;

const COPY_MODIFIER =
  NAVIGATOR !== null &&
  ((/Apple Computer/.test(NAVIGATOR.vendor) &&
    (/Mobile\/\w+/.test(NAVIGATOR.userAgent) || NAVIGATOR.maxTouchPoints > 2)) ||
    /Mac/.test(NAVIGATOR.platform))
    ? "altKey"
    : "ctrlKey";

function dropMoves(view: EditorView, event: DragEvent): boolean {
  const moves = view.someProp("dragCopies", (copies) => !copies(event));
  return moves ?? !event[COPY_MODIFIER];
}

function dropArrival(
  view: EditorView,
  plain: boolean,
  html: string,
  spent: OpenCut | null,
  event: DragEvent | null
): Arrival {
  const dragging = view.dragging;
  return {
    kind: "drop",
    local: dragging !== null,
    move: dragging !== null && (event === null ? dragging.move : dropMoves(view, event)),
    plain: dragging === null && plain,
    grid: false,
    handle: false,
    cut: dragging !== null || plain ? null : namedIn(spent, html),
  };
}

/** One paste's or drop's decision while its parse and insert run, with its event, which a paste
 *  put off to a later task (`deferred`) carries on: none for a paste or a drag code makes. */
interface Open {
  readonly arrival: Arrival;
  readonly event: Event | null;
  deferred: boolean;
}

/** What one editor's classifier holds between its props and the readers outside the plugin. */
interface Channel {
  arriving(): Arrival | null;
  defer(event: Event): void;
  later<T>(event: Event, data: PasteData, run: () => T): T;
  handleDrop(): Arrival;
}

const channels = new WeakMap<EditorView, Channel>();

/** The paste or drop being parsed or applied in `view`, or null where none is. */
export function arrivingIn(view: EditorView): Arrival | null {
  return channels.get(view)?.arriving() ?? null;
}

/**
 * Puts off the paste of `event` to a later task, which pastes it inside `arriveLater` with the
 * same event: called during the event's handling, it hands that later paste the open cut the
 * event spent. A new paste or drop event drops that hand-off first.
 */
export function deferArrival(view: EditorView, event: Event): void {
  channels.get(view)?.defer(event);
}

/** Runs `run`, a paste of `event` that `deferArrival` put off, classified from what it holds now:
 *  its plain text, its HTML and whether it preferred plain text when it was made. */
export function arriveLater<T>(view: EditorView, event: Event, data: PasteData, run: () => T): T {
  const channel = channels.get(view);
  return channel === undefined ? run() : channel.later(event, data, run);
}

/** Classifies a drop that a block's handle takes before the editor's own drop handlers: it spends
 *  the open cut, and its move carries the answer (`withTransfer`). */
export function handleDrop(view: EditorView): Arrival {
  return channels.get(view)?.handleDrop() ?? HANDLE_DROP;
}

/** The classifier's plugin itself, for a view built over a bare `EditorState`. */
export function createTransfersPlugin(): Plugin<OpenCut | null> {
  let editorView: EditorView | null = null;
  /** The last fragment this editor serialized for the clipboard, with the token it wrote on it. */
  let copied: OpenCut | null = null;
  const spentCuts = new WeakSet<OpenCut>();
  /** The decision of the paste or drop whose handling runs now. */
  let open: Open | null = null;
  /** Whether this plugin is running an event's handling again. */
  let handling = false;
  /** The spent cut of an event whose paste was put off, until that paste or the next event. */
  let held: { spent: OpenCut | null; event: Event } | null = null;

  const spend = (state: EditorState): OpenCut | null => {
    const cut = transferKey.getState(state) ?? null;
    if (cut === null || spentCuts.has(cut)) return null;
    spentCuts.add(cut);
    return cut;
  };

  /** Opens `next` for `run`, and closes it after. */
  const within = <T>(next: Open, run: () => T): T => {
    const outer = open;
    open = next;
    try {
      return run();
    } finally {
      open = outer;
    }
  };

  /** A paste or a drop code makes with no event, classified at its parse and open until its
   *  insert, or until the synchronous run that parsed it ends where it inserts nothing. */
  const parsed = (view: EditorView, html: string, plain: boolean): void => {
    if (open !== null) return;
    const spent = spend(view.state);
    const arrival = view.dragging
      ? dropArrival(view, false, "", spent, null)
      : pasteArrival(view, plain, html, spent);
    const record: Open = { arrival, event: null, deferred: false };
    open = record;
    queueMicrotask(() => {
      if (open === record) open = null;
    });
  };

  const classify = (
    view: EditorView,
    event: Event,
    arrival: (spent: OpenCut | null) => Arrival
  ) => {
    if (handling) return false;
    held = null;
    const spent = spend(view.state);
    const record: Open = { arrival: arrival(spent), event, deferred: false };
    handling = true;
    try {
      within(record, () => view.dispatchEvent(event));
    } finally {
      handling = false;
    }
    if (record.deferred) held = { spent, event };
    return true;
  };

  const channel = (view: EditorView): Channel => ({
    arriving: () => open?.arrival ?? null,
    defer(event) {
      if (open !== null && open.event === event) open.deferred = true;
    },
    later(event, data, run) {
      const spent = held !== null && held.event === event ? held.spent : null;
      held = null;
      const arrival = pasteArrival(view, readsAsText(view, data), data.html, spent);
      return within({ arrival, event, deferred: false }, run);
    },
    handleDrop() {
      held = null;
      spend(view.state);
      return HANDLE_DROP;
    },
  });

  const clipboardSerializer = {
    serializeFragment(
      fragment: Fragment,
      options: { document?: Document } = {},
      target?: HTMLElement | DocumentFragment
    ): HTMLElement | DocumentFragment {
      const schema = fragment.firstChild?.type.schema ?? editorView?.state.schema;
      if (schema === undefined)
        return target ?? (options.document ?? document).createDocumentFragment();
      const dom = DOMSerializer.fromSchema(schema).serializeFragment(fragment, options, target);
      const token = uuidV4();
      for (const child of Array.from(dom.childNodes)) {
        if (child.nodeType === 1) (child as Element).setAttribute(COPY_TOKEN_ATTR, token);
      }
      copied = { token, copy: fragment };
      return dom;
    },
  } as unknown as DOMSerializer;

  return new Plugin<OpenCut | null>({
    key: transferKey,
    state: {
      init: () => null,
      apply(tr, cut) {
        const transfer = transferOf(tr);
        return transfer?.kind === "cut" ? transfer.cut : cut;
      },
    },
    view(view) {
      editorView = view;
      channels.set(view, channel(view));
      return {
        destroy() {
          channels.delete(view);
          editorView = null;
        },
      };
    },
    // A transaction an earlier plugin's `appendTransaction` adds is filtered against the state
    // that transaction makes, never the view's own: only a dispatched transaction is a transfer's.
    filterTransaction(tr, state) {
      if (editorView === null || state !== editorView.state || transferOf(tr) !== undefined) {
        return true;
      }
      if (isTheDocumentsOwn(tr)) return true;
      if (tr.getMeta("uiEvent") === "cut") {
        if (copied !== null) withTransfer(tr, { kind: "cut", cut: copied });
      } else if (open !== null && tr.docChanged) {
        withTransfer(tr, open.arrival);
        // A paste or a drag code makes is one parse and one insert: a later one is its own.
        if (open.event === null) open = null;
      }
      return true;
    },
    props: {
      clipboardSerializer,
      handleDOMEvents: {
        paste: (view, event) =>
          classify(view, event, (spent) => {
            // A paste event a page builds may hold no `clipboardData` at all.
            const data: DataTransfer | null | undefined = event.clipboardData;
            const prefers = __prefersPlainPaste(view);
            if (!data) return pasteArrival(view, prefers, "", spent);
            const html = data.getData("text/html");
            const plain = readsAsText(view, { text: clipboardText(data), html, prefers });
            return pasteArrival(view, plain, html, spent);
          }),
        drop: (view, event) =>
          classify(view, event, (spent) => {
            // A drop event a page builds may hold no `dataTransfer` at all.
            const data: DataTransfer | null | undefined = event.dataTransfer;
            const html = data?.getData("text/html") ?? "";
            const plain = data ? clipboardText(data) !== "" && html === "" : false;
            return dropArrival(view, plain, html, spent, event);
          }),
      },
      transformPastedHTML(html, view) {
        parsed(view, html, false);
        return html;
      },
      transformPasted(slice, view, plain) {
        parsed(view, "", plain);
        return slice;
      },
    },
  });
}

export const transfersPlugin = $prose(() => createTransfersPlugin());
