/**
 * Keyed lookups into the rows a session reducer's state keeps in an array, which a fold over many
 * entries would otherwise search from the start for each one. The array stays the state, so JSON
 * keeps its order and every key as written, a prototype name or a numeric one included; each
 * index is a `Map` beside it, built from the array the first time a key function asks of it, and
 * kept in step by `pushRow`. An array a bound or a JSON round trip makes anew is indexed anew. A
 * row's key goes to its first place in the array, as a search from the start finds it. Rows are
 * added only through `pushRow` and replaced in place only by a row of the same keys.
 */

type KeyOf<Row> = (row: Row) => string;

const indexes = new WeakMap<readonly unknown[], Map<unknown, Map<string, number>>>();

function indexOf<Row>(rows: readonly Row[], keyOf: KeyOf<Row>): Map<string, number> {
  let byKey = indexes.get(rows);
  if (byKey === undefined) {
    byKey = new Map();
    indexes.set(rows, byKey);
  }
  let index = byKey.get(keyOf);
  if (index === undefined) {
    index = new Map();
    for (const [at, row] of rows.entries()) {
      const key = keyOf(row);
      if (!index.has(key)) index.set(key, at);
    }
    byKey.set(keyOf, index);
  }
  return index;
}

/** The place in `rows` of the first row whose key (`keyOf`) is `key`, if any. */
export function rowAt<Row>(
  rows: readonly Row[],
  keyOf: KeyOf<Row>,
  key: string
): number | undefined {
  return indexOf(rows, keyOf).get(key);
}

/** The first row of `rows` whose key (`keyOf`) is `key`, if any. */
export function findRow<Row>(
  rows: readonly Row[],
  keyOf: KeyOf<Row>,
  key: string
): Row | undefined {
  const at = rowAt(rows, keyOf, key);
  return at === undefined ? undefined : rows[at];
}

/** Appends `row` to `rows`, and to every index built of them. */
export function pushRow<Row>(rows: Row[], row: Row): void {
  for (const [keyOf, index] of indexes.get(rows) ?? []) {
    const key = (keyOf as KeyOf<Row>)(row);
    if (!index.has(key)) index.set(key, rows.length);
  }
  rows.push(row);
}
