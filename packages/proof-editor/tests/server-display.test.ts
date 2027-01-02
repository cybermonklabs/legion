import { beforeAll, describe, expect, test } from "bun:test";
import { placesCases, treeCases, treeOf } from "../scripts/display-cases.js";
import { createServerText, type ServerText } from "../src/server-text.js";
import { serverBlockSchema } from "./block-schema-fixture";

let text: ServerText;

beforeAll(async () => {
  text = await createServerText(serverBlockSchema);
});

test("every difference has a reason", () => {
  const unexplained = [...treeCases(), ...placesCases()]
    .filter((row) => (row.go === undefined) !== ((row.why ?? "") === ""))
    .map((row) => `${row.name}, ${row.mode}`);
  expect(unexplained).toEqual([]);
});

describe("displayTrees", () => {
  for (const row of treeCases()) {
    test(`${row.name}, ${row.mode}`, () => {
      expect(treeOf(text, row)).toEqual(row.tree);
    });
  }

  test("reads the next text after a refused one", () => {
    const wide = "| a |\n| - |\n| b | c |\n";
    const [refused, next, strict] = [wide, "*x*", "*x*"].map((markdown, index) =>
      index < 2
        ? text.displayTrees([{ markdown, mode: "latest" }])[0]
        : text.readPieces([{ markdown, place: "whole", source: "stored" }])[0].kind
    );
    expect(refused).toContain("hardbreak");
    expect(JSON.parse(next).content[0].content[0].marks).toEqual([
      { type: "emphasis", attrs: { marker: "*" } },
    ]);
    expect(strict).toBe("answered");
  });
});
