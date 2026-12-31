import {
  everyRow,
  pageSlots,
  type RowsPage,
} from "../../../packages/dispatch/web/src/api/every-row";

/** Every row of a paged Dispatch list. It throws when the list's totals and rows never agree. */
export function everyItem<Row extends { id: string }>(
  what: string,
  readPage: (offset: number) => Promise<RowsPage<Row>>
): Promise<Row[]> {
  return everyRow(readPage, {
    ifItKeepsMoving: { error: `${what} kept changing while they were read` },
    keyOf: ({ id }) => id,
    slot: pageSlots(),
    totalsMustHold: true,
  });
}
