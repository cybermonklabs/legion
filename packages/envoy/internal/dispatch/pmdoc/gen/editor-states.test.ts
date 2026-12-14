import { expect, test } from "bun:test";
import { editorStates } from "./editor-states.ts";

// The comparison of the writers reads these states, so it writes the class's whole product only
// while each of its trees is a state; writers_keep_tree_test.go's TestTheClassProductIsWrittenOut
// holds the Go rows to the same names.
test("the editor states hold the class's whole product, each tree named by its five coordinates", () => {
  const names = new Set(editorStates.map((state) => state.name));
  const product = ["a first paragraph of one hard break alone, ", "two empty paragraphs, "].flatMap(
    (opening) =>
      ["a plain item", "an emptied task", "an emptied checked task"].flatMap((kind) =>
        ["`-`", "`*` right after a `-` list", "`1.`"].flatMap((marker) =>
          ["top level", "in a quote"].flatMap((place) =>
            ["tight", "spread"].map(
              (spread) =>
                `an empty first paragraph before After: ${opening}${kind} under ${marker}, ${place}, ${spread}`
            )
          )
        )
      )
  );
  expect(product.filter((name) => !names.has(name))).toEqual([]);
});
