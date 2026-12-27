import { DOMSerializer, Fragment } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import { CellSelection } from "@milkdown/kit/prose/tables";
import { __dragMoves, __prefersPlainPaste, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { COPY_TOKEN_ATTR, carriesCopyToken } from "./clipboard-html";
import { uuidV4 } from "./editor/schema/uuid";
import { isTheDocumentsOwn } from "./progressive-build";

/** The editor's open cut: the token its clipboard HTML carries, and what it copied: the copied
 *  slice's content, with the open ancestors that prosemirror-view writes into the clipboard's
 *  `data-pm-slice` rather than its HTML and that a paste of it restores. */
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
   *  from the drop event (`dragMoves`), whatever was held as the drag began, so the drop of the
   *  editor's own drag reads it there too, through the same function (`__dragMoves`). */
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

const transferKey = new PluginKey<OpenCut | null>("proof-transfers");

const transfers = new WeakMap<Transaction, Transfer>();

/** The transfer `tr` applies: a cut, or the paste or drop it inserts. */
export function transferOf(tr: Transaction): Transfer | undefined {
  return transfers.get(tr);
}

/** `tr`, carrying `transfer` beside it rather than as its meta: a meta makes the transaction not
 *  generic, and Milkdown's list-order sync passes over every batch holding one, so a pasted
 *  ordered list would keep the bullet marker its parse gives each item. */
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

function clipboardText(data: DataTransfer): string {
  const text = data.getData("text/plain") || data.getData("Text");
  if (text) return text;
  return data.getData("text/uri-list").replace(/\r?\n/g, " ");
}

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
    move: dragging !== null && (event === null ? dragging.move : __dragMoves(view, event)),
    plain: dragging === null && plain,
    grid: false,
    handle: false,
    cut: dragging !== null || plain ? null : namedIn(spent, html),
  };
}

interface Open {
  readonly arrival: Arrival;
  readonly event: Event | null;
  deferred: boolean;
}

interface Channel {
  arriving(): Arrival | null;
  cutting(): boolean;
  defer(event: Event): void;
  later<T>(event: Event, data: PasteData, run: () => T): T;
  handleDrop(): Arrival;
}

const channels = new WeakMap<EditorView, Channel>();

/** The paste or drop being parsed or applied in `view`, or null where none is. */
export function arrivingIn(view: EditorView): Arrival | null {
  return channels.get(view)?.arriving() ?? null;
}

/** Whether `view` is serializing the copy of a cut: from the `cut` event to the cut's own
 *  transaction, or to the end of the event's task where prosemirror-view makes no cut. */
export function cuttingIn(view: EditorView): boolean {
  return channels.get(view)?.cutting() ?? false;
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

/**
 * The classifier's plugin itself, for a view built over a bare `EditorState`. Its paste and drop
 * handlers, which run before every later plugin's and before prosemirror-view's own, classify
 * each event and run its handling once more, inside, with the decision open (`arrivingIn`); an
 * event a page builds may carry no clipboard data at all, and is classified as holding none. Each
 * transaction dispatched to the view that changes the document while the decision is open
 * carries it (`transferOf`); one that an earlier plugin's `appendTransaction` adds is filtered
 * against the state it makes, not the view's, and carries none. A paste or a drag that code makes
 * with no event is classified at its parse, and stays open until its insert, or until the
 * synchronous run that parsed it ends where it inserts nothing. The editor's copy writes a fresh
 * token on each top-level element of its clipboard HTML, a cut makes that copy the open cut, and
 * the next paste or drop of any kind spends it. The open cut holds the copy as this plugin's
 * `transformCopied` sees it, before the block-id plugin, which `src/lib.ts` installs after this
 * one, marks the block ids a cut's clipboard carries (`cuttingIn`).
 */
export function createTransfersPlugin(): Plugin<OpenCut | null> {
  let editorView: EditorView | null = null;
  let copied: OpenCut | null = null;
  let copying = Fragment.empty;
  const spentCuts = new WeakSet<OpenCut>();
  let open: Open | null = null;
  let handling = false;
  let held: { spent: OpenCut | null; event: Event } | null = null;
  let cutting = false;

  const spend = (state: EditorState): OpenCut | null => {
    const cut = transferKey.getState(state) ?? null;
    if (cut === null || spentCuts.has(cut)) return null;
    spentCuts.add(cut);
    return cut;
  };

  const within = <T>(next: Open, run: () => T): T => {
    const outer = open;
    open = next;
    try {
      return run();
    } finally {
      open = outer;
    }
  };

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
    cutting: () => cutting,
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
      copied = { token, copy: copying };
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
    filterTransaction(tr, state) {
      if (editorView === null || state !== editorView.state || transferOf(tr) !== undefined) {
        return true;
      }
      if (isTheDocumentsOwn(tr)) return true;
      if (tr.getMeta("uiEvent") === "cut") {
        cutting = false;
        if (copied !== null) withTransfer(tr, { kind: "cut", cut: copied });
      } else if (open !== null && tr.docChanged) {
        withTransfer(tr, open.arrival);
        if (open.event === null) open = null;
      }
      return true;
    },
    props: {
      clipboardSerializer,
      transformCopied(slice) {
        copying = slice.content;
        return slice;
      },
      handleDOMEvents: {
        cut: () => {
          cutting = true;
          queueMicrotask(() => {
            cutting = false;
          });
          return false;
        },
        paste: (view, event) =>
          classify(view, event, (spent) => {
            const data: DataTransfer | null | undefined = event.clipboardData;
            const prefers = __prefersPlainPaste(view);
            if (!data) return pasteArrival(view, prefers, "", spent);
            const html = data.getData("text/html");
            const plain = readsAsText(view, { text: clipboardText(data), html, prefers });
            return pasteArrival(view, plain, html, spent);
          }),
        drop: (view, event) =>
          classify(view, event, (spent) => {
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
