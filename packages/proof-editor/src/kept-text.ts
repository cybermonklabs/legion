import type * as Y from "yjs";

import { diffDocuments, type RenderedDocument, renderDocument } from "./document-diff";
import { addsParking, documentClients, ofAnotherHistory, scratchOf } from "./parking";
import type { KeptRow, PendingKey } from "./pending-rows";
import { summarizeUpdates, type UpdateSummary } from "./update-summary";

export interface EntrySummary extends UpdateSummary {
  exact: boolean;
  alreadyHeld: boolean;
}

export interface KeptEntry {
  keys: PendingKey[];
  from: number;
  to: number;
  summary: EntrySummary;
  applies: boolean;
  tabOnly: boolean;
  wholeCopy: boolean;
}

function entriesOf(rows: readonly KeptRow[]): KeptRow[][] {
  const entries: KeptRow[][] = [];
  for (const row of [...rows].sort(
    (left, right) =>
      left.key[0].localeCompare(right.key[0]) ||
      left.clientId - right.clientId ||
      left.seq - right.seq
  )) {
    const current = entries.at(-1);
    const last = current?.at(-1);
    if (
      current !== undefined &&
      last !== undefined &&
      last.key[0] === row.key[0] &&
      last.clientId === row.clientId &&
      last.seq + 1 === row.seq &&
      last.tabOnly === row.tabOnly &&
      last.kind !== "recovery" &&
      row.kind !== "recovery"
    ) {
      current.push(row);
    } else {
      entries.push([row]);
    }
  }
  return entries;
}

function timeRange(rows: readonly KeptRow[]): { from: number; to: number } {
  let from = Number.POSITIVE_INFINITY;
  let to = Number.NEGATIVE_INFINITY;
  for (const row of rows) {
    from = Math.min(from, row.at);
    to = Math.max(to, row.at);
  }
  return { from, to };
}

function afterRows(current: Y.Doc, rows: readonly KeptRow[]): Y.Doc | undefined {
  const held = documentClients(current);
  if (rows.some((row) => row.kind === "recovery" && ofAnotherHistory(held, row.update))) {
    return undefined;
  }
  const scratch = scratchOf(current);
  return rows.every((row) => !addsParking(scratch, row.update)) ? scratch : undefined;
}

export const DOCUMENT_SETTLE_MS = 200;

export function watchDocument(doc: Y.Doc, onChange: () => void): () => void {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const changed = (): void => {
    if (timer !== undefined) return;
    timer = setTimeout(() => {
      timer = undefined;
      onChange();
    }, DOCUMENT_SETTLE_MS);
  };
  doc.on("update", changed);
  return () => {
    doc.off("update", changed);
    clearTimeout(timer);
    timer = undefined;
  };
}

export function keptEntries(rows: readonly KeptRow[], current?: Y.Doc): KeptEntry[] {
  let rendered: RenderedDocument | undefined;
  return entriesOf(rows).map((entry) => {
    const after = current === undefined ? undefined : afterRows(current, entry);
    if (current !== undefined && after !== undefined) rendered ??= renderDocument(current);
    const change =
      rendered === undefined || after === undefined
        ? undefined
        : diffDocuments(rendered, renderDocument(after));
    const summary: EntrySummary =
      change === undefined
        ? {
            ...summarizeUpdates(entry.map((row) => row.update)),
            alreadyHeld: false,
            exact: false,
          }
        : {
            alreadyHeld: change.unchanged,
            changesFormatting: change.changesFormatting,
            deletesText: change.deletesText,
            exact: true,
            insertedText: change.insertedText,
            insertsText: change.insertsText,
          };
    return {
      ...timeRange(entry),
      applies: after !== undefined && !summary.alreadyHeld,
      keys: entry.map((row) => row.key),
      summary,
      tabOnly: entry.every((row) => row.tabOnly),
      wholeCopy: change === undefined && entry.some((row) => row.kind === "recovery"),
    };
  });
}
