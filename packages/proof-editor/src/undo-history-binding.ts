import { type Doc, type Transaction, XmlFragment } from "yjs";
import { bindSharedUndoHistory, createUndoHistoryConnection } from "./durable-undo-history";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";
import {
  bindPendingUndoHistory,
  readPendingUndoHistory,
  saveUndoHistoryOnly,
  settlePendingUndo,
} from "./pending-move-store";
import type { MoveUndoHistory } from "./undo-move-mappings";
import { openUndoTab, type UndoTab } from "./undo-tab";

interface UndoBindingOptions {
  doc: Doc;
  artifactId: string;
  login: string | undefined;
  requestHistory(): Promise<MoveUndoHistory | undefined>;
}

const tabs = new WeakMap<Window, Promise<UndoTab | undefined>>();

function tabIn(window: Window): Promise<UndoTab | undefined> {
  let tab = tabs.get(window);
  if (tab === undefined) {
    tab = openUndoTab(window).catch((error: unknown) => {
      console.error("Could not open this tab's document Undo history", error);
      return undefined;
    });
    tabs.set(window, tab);
  }
  return tab;
}

export function createDocumentUndoBinding({
  doc,
  artifactId,
  login,
  requestHistory,
}: UndoBindingOptions) {
  let latest: MoveUndoHistory | undefined;
  let ownerChanges = 0;
  let readAt: number | undefined;
  let refreshing: Promise<boolean> | undefined;
  let unbind: (() => void) | undefined;
  let destroyed = false;
  const observe = (transaction: Transaction) => {
    for (const [type, changed] of transaction.changed) {
      if (type instanceof XmlFragment && (changed.has(null) || changed.has(BLOCK_ID_ATTR))) {
        ownerChanges += 1;
        return;
      }
    }
  };
  doc.on("afterTransaction", observe);

  const refresh = (): Promise<boolean> => {
    if (refreshing !== undefined) return refreshing;
    const readThrough = ownerChanges;
    refreshing = Promise.resolve()
      .then(requestHistory)
      .then((fresh) => {
        if (destroyed || fresh === undefined || latest === undefined) return false;
        if (fresh.generation !== latest.generation || fresh.deletes !== latest.deletes)
          return false;
        if (readAt === undefined || readThrough >= readAt) {
          latest = fresh;
          readAt = readThrough;
        }
        return readAt === ownerChanges;
      })
      .finally(() => {
        refreshing = undefined;
      });
    return refreshing;
  };

  return {
    async admitted(restored: boolean): Promise<void> {
      if (destroyed || !restored || login === undefined || typeof window === "undefined") return;
      const readThrough = ownerChanges;
      const history = await requestHistory();
      if (destroyed || history === undefined) return;
      if (latest !== undefined) {
        if (
          readAt !== undefined &&
          readThrough >= readAt &&
          latest.generation === history.generation &&
          latest.deletes === history.deletes
        ) {
          latest = history;
          readAt = readThrough;
        }
        return;
      }
      const tab = await tabIn(window);
      if (destroyed || tab === undefined) return;
      const generation = `${history.generation}:${history.deletes}`;
      const scope = { artifactId, tabId: tab.id, login, generation };
      let stored: Awaited<ReturnType<typeof readPendingUndoHistory>>;
      try {
        stored = await readPendingUndoHistory([artifactId, tab.id, login, generation]);
      } catch (error) {
        console.error("Could not load the document's Undo history", error);
      }
      if (destroyed || latest !== undefined) return;
      latest = history;
      readAt = readThrough;
      const connection = createUndoHistoryConnection({
        scope,
        stored,
        translate: (range, purpose) => latest?.translate(range, purpose) ?? [],
        beforeMove: () => settlePendingUndo(doc),
        prepareAction: (force) => (force || readAt !== ownerChanges ? refresh() : undefined),
        historyChanged() {
          void saveUndoHistoryOnly(doc).catch((error: unknown) => {
            console.error("Could not store the document's Undo history", error);
          });
        },
      });
      const unbindEditor = bindSharedUndoHistory(doc, connection.port);
      const unbindPending = bindPendingUndoHistory(doc, connection.pending);
      unbind = () => {
        unbindPending();
        unbindEditor();
      };
    },
    destroy() {
      destroyed = true;
      unbind?.();
      doc.off("afterTransaction", observe);
    },
  };
}
