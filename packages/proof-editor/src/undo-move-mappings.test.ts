import { expect, test } from "bun:test";
import { translateRanges } from "./durable-y-undo";
import { readMoveUndoHistory } from "./undo-move-mappings";

const seed = {
  generation: "7",
  deletes: 2,
  characters: [
    {
      source: { start: { client: 10, clock: 4 }, length: 5 },
      destination: { start: { client: 20, clock: 30 }, length: 5 },
    },
    {
      source: { start: { client: 20, clock: 31 }, length: 2 },
      destination: { start: { client: 30, clock: 40 }, length: 2 },
    },
  ],
  elements: [{ source: { client: 10, clock: 0 }, destination: { client: 20, clock: 0 } }],
  slots: [{ source: { client: 10, clock: 2 }, destination: { client: 20, clock: 2 } }],
  closed: [{ client: 20, clock: 2 }],
};

test("Undo follows the same character clocks through two moves and leaves neighboring ranges alone", () => {
  const history = readMoveUndoHistory(JSON.stringify(seed));
  expect(history?.generation).toBe("7");
  expect(history?.deletes).toBe(2);
  const range = { client: 10, clock: 3, length: 7 };
  expect(translateRanges([range], (part) => history?.translate(part, "insertion") ?? [])).toEqual([
    { client: 10, clock: 3, length: 1 },
    { client: 20, clock: 30, length: 1 },
    { client: 30, clock: 40, length: 2 },
    { client: 20, clock: 33, length: 2 },
    { client: 10, clock: 9, length: 1 },
  ]);
});

test("a retired text owner affects caret restore without becoming an Undo insertion", () => {
  const history = readMoveUndoHistory(JSON.stringify(seed));
  expect(history?.translate({ client: 10, clock: 0, length: 1 }, "caret")).toEqual([
    { source: { client: 10, clock: 0, length: 1 }, target: { client: 20, clock: 0 } },
  ]);
  expect(history?.translate({ client: 10, clock: 2, length: 1 }, "caret")).toEqual([
    { source: { client: 10, clock: 2, length: 1 }, target: null },
  ]);
  expect(history?.translate({ client: 10, clock: 2, length: 1 }, "insertion")).toEqual([]);
});

test("ambiguous authored clocks cannot choose a different Undo target", () => {
  expect(() =>
    readMoveUndoHistory(
      JSON.stringify({ ...seed, characters: [...seed.characters, seed.characters[0]] })
    )
  ).toThrow("overlapping source IDs");
});
