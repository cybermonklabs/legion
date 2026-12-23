import { expect, test } from "bun:test";
import { grownWalk } from "./grown-fold";
import { LOOP_SLICE_MS } from "./loop-slice";

/** `count` entries from one root, each its own object, as the host keeps a session's entries. */
const entriesOf = (count: number, prefix: string) =>
  Array.from({ length: count }, (_, index) => ({ id: `${prefix}${index}` }));

test("a grown walk reads only the entries an array gained since the last call, and answers what it found in order", () => {
  const read: string[] = [];
  const walk = grownWalk((entry) => {
    const { id } = entry as { id: string };
    read.push(id);
    return id.endsWith("0") ? id : undefined;
  });
  const branch = entriesOf(25, "e");
  expect(walk(branch.slice(0, 20))).toEqual(["e0", "e10"]);
  read.length = 0;
  // The host hands a new array on each call, holding the same objects and more.
  expect(walk(branch.slice())).toEqual(["e0", "e10", "e20"]);
  expect(read).toEqual(["e20", "e21", "e22", "e23", "e24"]);
});

test("a grown walk walks again from the start an array that does not hold what it walked, and keeps walks of the arrays it is handed in turn", () => {
  const read: string[] = [];
  const walk = grownWalk((entry) => {
    read.push((entry as { id: string }).id);
    return (entry as { id: string }).id;
  });
  const shared = entriesOf(10, "s");
  const left = [...shared, ...entriesOf(5, "l")];
  const right = [...shared, ...entriesOf(5, "r")];
  expect(walk(left)).toEqual(left.map(({ id }) => id));
  // Another branch from the same root, which moved away after the shared entries, and a shorter
  // branch: each is walked from its start.
  read.length = 0;
  expect(walk(right)).toEqual(right.map(({ id }) => id));
  expect(read).toHaveLength(right.length);
  read.length = 0;
  expect(walk(shared.slice(0, 4))).toEqual(["s0", "s1", "s2", "s3"]);
  expect(read).toHaveLength(4);
  // The branches walked before are still known, and grow by what they gained alone.
  read.length = 0;
  const grown = [...left, ...entriesOf(2, "g")];
  expect(walk(grown)).toEqual(grown.map(({ id }) => id));
  expect(read).toEqual(["g0", "g1"]);
});

test("an advance folds what an array gained so the next call folds none of it, and a call that takes the walk further while it yields folds no entry twice", async () => {
  const read: string[] = [];
  const walk = grownWalk((entry) => {
    const { id } = entry as { id: string };
    read.push(id);
    // Each entry takes long enough that the advance yields between entries.
    const end = performance.now() + LOOP_SLICE_MS + 1;
    while (performance.now() < end) {}
    return id;
  });
  const branch = entriesOf(6, "a");
  const advanced = walk.advance(branch.slice(0, 4));
  // The advance yielded after its first slice; this call folds the rest of a longer array.
  expect(read).toEqual(["a0"]);
  expect(walk(branch.slice())).toEqual(branch.map(({ id }) => id));
  await advanced;
  expect(read).toEqual(branch.map(({ id }) => id));
  read.length = 0;
  expect(walk(branch.slice())).toEqual(branch.map(({ id }) => id));
  expect(read).toEqual([]);
});

test("a step that throws leaves the walk after the entries it folded, so the next call folds none of them twice", () => {
  let unreadable = true;
  const walk = grownWalk((entry) => {
    const { id } = entry as { id: string };
    if (id === "t2" && unreadable) {
      unreadable = false;
      throw new Error("the record could not be read");
    }
    return id;
  });
  const branch = entriesOf(4, "t");
  expect(() => walk(branch.slice())).toThrow("the record could not be read");
  expect(walk(branch.slice())).toEqual(["t0", "t1", "t2", "t3"]);
});
