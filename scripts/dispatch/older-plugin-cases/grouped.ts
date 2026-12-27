/** Groups items by a key, each group and its items in the order of `items`. */
export function grouped<Item>(
  items: readonly Item[],
  key: (item: Item) => string
): Map<string, Item[]> {
  const groups = new Map<string, Item[]>();
  for (const item of items) {
    const group = groups.get(key(item));
    if (group === undefined) groups.set(key(item), [item]);
    else group.push(item);
  }
  return groups;
}
