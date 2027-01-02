import { uuidV4 } from "@legion/contracts/ids";
import { DOMSerializer, Fragment, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import {
  type EditorState,
  Plugin,
  PluginKey,
  type Selection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { CellSelection } from "@milkdown/kit/prose/tables";
import {
  __draggedNode,
  __dragMoves,
  __prefersPlainPaste,
  type EditorView,
} from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { COPY_TOKEN_ATTR, carriesCopyToken } from "./clipboard-html";
import { captureOutlineMove } from "./move-capture";
import { isTheDocumentsOwn } from "./progressive-build";

export interface OwnCopy {
  readonly token: string;
  readonly copy: Fragment;
}

export interface OwnCut extends OwnCopy {
  readonly left: ProseMirrorNode;
}

export interface Arrival {
  readonly kind: "paste" | "drop";
  readonly local: boolean;
  readonly move: boolean;
  readonly plain: boolean;
  readonly grid: boolean;
  readonly handle: boolean;
  readonly cut: OwnCut | null;
  readonly own: OwnCopy | null;
}

export interface Cut {
  readonly kind: "cut";
  readonly cut: OwnCut;
}

export type Transfer = Arrival | Cut;

const transferKey = new PluginKey<OwnCut | null>("proof-transfers");

const transfers = new WeakMap<Transaction, Transfer>();

export function transferOf(tr: Transaction): Transfer | undefined {
  return transfers.get(tr);
}

export function arrivalOf(transactions: readonly Transaction[]): Arrival | undefined {
  return transactions
    .map(transferOf)
    .find((transfer): transfer is Arrival => transfer !== undefined && transfer.kind !== "cut");
}

export function withTransfer(tr: Transaction, transfer: Transfer): Transaction {
  transfers.set(tr, transfer);
  return tr;
}

const HANDLE_DROP: Arrival = {
  kind: "drop",
  local: true,
  move: true,
  plain: false,
  grid: false,
  handle: true,
  cut: null,
  own: null,
};

export function clipboardText(data: DataTransfer): string {
  const text = data.getData("text/plain") || data.getData("Text");
  if (text) return text;
  return data.getData("text/uri-list").replace(/\r?\n/g, " ");
}

export function pasteEventOf(
  view: EditorView,
  formats: Iterable<readonly [string, string]>,
  files: Iterable<File> = []
): ClipboardEvent {
  const page = view.dom.ownerDocument.defaultView ?? window;
  const clipboardData = new page.DataTransfer();
  for (const [type, data] of formats) clipboardData.setData(type, data);
  for (const file of files) clipboardData.items.add(file);
  return new page.ClipboardEvent("paste", { cancelable: true, clipboardData });
}

function namedIn<T extends OwnCopy>(copy: T | null, html: string): T | null {
  return copy !== null && html !== "" && carriesCopyToken(html, copy.token) ? copy : null;
}

interface Kept {
  readonly spent: OwnCut | null;
  readonly last: OwnCopy | null;
}

function namedOf({ spent, last }: Kept, html: string): Pick<Arrival, "cut" | "own"> {
  const cut = namedIn(spent, html);
  return { cut, own: cut ?? namedIn(last, html) };
}

function readsAsText(view: EditorView, data: DataTransfer, prefers: boolean): boolean {
  const inCode = view.state.selection.$from.parent.type.spec.code === true;
  return clipboardText(data) !== "" && (prefers || data.getData("text/html") === "" || inCode);
}

function pasteArrival(view: EditorView, plain: boolean, html: string, kept: Kept): Arrival {
  return {
    kind: "paste",
    local: false,
    move: false,
    plain,
    grid: view.state.selection instanceof CellSelection,
    handle: false,
    ...namedOf(kept, plain ? "" : html),
  };
}

function dropArrival(
  view: EditorView,
  plain: boolean,
  html: string,
  kept: Kept,
  event: DragEvent
): Arrival {
  const dragging = view.dragging;
  return {
    kind: "drop",
    local: dragging !== null,
    move: dragging !== null && __dragMoves(view, event),
    plain: dragging === null && plain,
    grid: false,
    handle: false,
    ...namedOf(kept, dragging !== null || plain ? "" : html),
  };
}

function wouldDeleteWhatItDidNotDrag(view: EditorView, event: DragEvent): boolean {
  const dragging = view.dragging;
  if (dragging === null || __draggedNode(view) !== undefined || !__dragMoves(view, event)) {
    return false;
  }
  return !view.serializeForClipboard(view.state.selection.content()).slice.eq(dragging.slice);
}

interface Open {
  readonly arrival: Arrival;
  readonly event: Event | null;
  readonly prefers?: boolean;
  deferred: boolean;
}

interface Channel {
  arriving(): Arrival | null;
  prefers(): boolean | undefined;
  cutting(): boolean;
  defer(event: Event): void;
  later<T>(event: Event, clipboard: DataTransfer, prefers: boolean, run: () => T): T;
  handleDrop(): Arrival;
}

const channels = new WeakMap<EditorView, Channel>();

const nativeDropHistory = new WeakMap<
  EditorView,
  (source: Selection, dispatch: () => void) => void
>();

export function setNativeDropHistory(
  view: EditorView,
  record: ((source: Selection, dispatch: () => void) => void) | undefined
): void {
  if (record === undefined) nativeDropHistory.delete(view);
  else nativeDropHistory.set(view, record);
}

export function arrivingIn(view: EditorView): Arrival | null {
  return channels.get(view)?.arriving() ?? null;
}

export function prefersPlainPaste(view: EditorView): boolean {
  return channels.get(view)?.prefers() ?? __prefersPlainPaste(view);
}

export function cuttingIn(view: EditorView): boolean {
  return channels.get(view)?.cutting() ?? false;
}

export function deferArrival(view: EditorView, event: Event): void {
  channels.get(view)?.defer(event);
}

export function arriveLater<T>(
  view: EditorView,
  event: Event,
  clipboard: DataTransfer,
  prefers: boolean,
  run: () => T
): T {
  const channel = channels.get(view);
  return channel === undefined ? run() : channel.later(event, clipboard, prefers, run);
}

export function handleDrop(view: EditorView): Arrival {
  return channels.get(view)?.handleDrop() ?? HANDLE_DROP;
}

export function createTransfersPlugin(): Plugin<OwnCut | null> {
  let editorView: EditorView | null = null;
  let serialized: OwnCopy | null = null;
  let last: OwnCopy | null = null;
  let copying = Fragment.empty;
  const spentCuts = new WeakSet<OwnCut>();
  let open: Open | null = null;
  let handling = false;
  const handoffs = new WeakMap<Event, OwnCut>();
  let taking: "copy" | "cut" | null = null;

  const spend = (state: EditorState): OwnCut | null => {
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
    const arrival = pasteArrival(view, plain, html, { spent: spend(view.state), last });
    const record: Open = { arrival, event: null, deferred: false };
    open = record;
    queueMicrotask(() => {
      if (open === record) open = null;
    });
  };

  const classify = (view: EditorView, event: Event, arrival: (kept: Kept) => Arrival) => {
    if (handling) return false;
    const spent = spend(view.state);
    const record: Open = { arrival: arrival({ spent, last }), event, deferred: false };
    handling = true;
    try {
      within(record, () => {
        if (record.arrival.local && record.arrival.move) {
          const source = __draggedNode(view) ?? view.state.selection;
          const recordDrop = nativeDropHistory.get(view);
          const dispatch = () => view.dispatchEvent(event);
          return captureOutlineMove(view.state, () => {
            if (recordDrop === undefined) dispatch();
            else recordDrop(source, dispatch);
          });
        }
        return view.dispatchEvent(event);
      });
    } finally {
      handling = false;
    }
    if (record.deferred && spent !== null) handoffs.set(event, spent);
    return true;
  };

  const take = (kind: "copy" | "cut") => (view: EditorView, event: ClipboardEvent) => {
    if (taking !== null || !event.clipboardData) return false;
    taking = kind;
    try {
      view.dispatchEvent(event);
    } finally {
      taking = null;
    }
    return true;
  };

  const channel = (view: EditorView): Channel => ({
    arriving: () => open?.arrival ?? null,
    prefers: () => open?.prefers,
    cutting: () => taking === "cut",
    defer(event) {
      if (open !== null && open.event === event) open.deferred = true;
    },
    later(event, clipboard, prefers, run) {
      const spent = handoffs.get(event) ?? null;
      handoffs.delete(event);
      const html = clipboard.getData("text/html");
      const plain = readsAsText(view, clipboard, prefers);
      const arrival = pasteArrival(view, plain, html, { spent, last });
      return within({ arrival, event, prefers, deferred: false }, run);
    },
    handleDrop() {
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
      serialized = { token, copy: copying };
      if (taking !== null) last = serialized;
      return dom;
    },
  } as unknown as DOMSerializer;

  return new Plugin<OwnCut | null>({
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
        if (serialized !== null) {
          withTransfer(tr, { kind: "cut", cut: { ...serialized, left: tr.doc } });
        }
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
        copy: take("copy"),
        cut: take("cut"),
        paste: (view, event) =>
          classify(view, event, (kept) => {
            const data: DataTransfer | null | undefined = event.clipboardData;
            const prefers = __prefersPlainPaste(view);
            if (!data) return pasteArrival(view, prefers, "", kept);
            const plain = readsAsText(view, data, prefers);
            return pasteArrival(view, plain, data.getData("text/html"), kept);
          }),
        drop: (view, event) => {
          if (!handling && wouldDeleteWhatItDidNotDrag(view, event)) {
            spend(view.state);
            view.dragging = null;
            event.preventDefault();
            return true;
          }
          return classify(view, event, (kept) => {
            const data: DataTransfer | null | undefined = event.dataTransfer;
            const html = data?.getData("text/html") ?? "";
            const plain = data ? clipboardText(data) !== "" && html === "" : false;
            return dropArrival(view, plain, html, kept, event);
          });
        },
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
