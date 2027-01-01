import { expect, test } from "bun:test";
import * as Y from "yjs";
import { createProofDoc } from "../src/proof-doc";

const BOLD = { strong: {} };

function twoWriters(change: (text: Y.Text) => void) {
  const first = new Y.Doc();
  first.getText("p").insert(0, " rest", {});
  first.getText("p").insert(0, "Word", BOLD);
  const state = Y.encodeStateAsUpdate(first);
  const second = new Y.Doc();
  Y.applyUpdate(second, state);
  const updates: Uint8Array[] = [];
  second.on("update", (update: Uint8Array) => updates.push(update));
  change(second.getText("p"));
  return { state, updates, written: second.getText("p").toDelta() };
}

test("a document that gets a change in pieces deletes no mark whose word is in a later piece", () => {
  const { state, updates, written } = twoWriters((text) => {
    text.applyDelta([{ retain: 1 }, { attributes: BOLD, insert: "Term" }]);
    text.applyDelta([{ delete: 1 }]);
    text.applyDelta([{ retain: 4 }, { delete: 3 }]);
  });
  const [insertion, ...deletions] = updates;
  expect(written).toEqual([{ attributes: BOLD, insert: "Term" }, { insert: " rest" }]);

  for (const taken of [createProofDoc(), createProofDoc({ gc: false })]) {
    const text = taken.getText("p");
    Y.applyUpdate(taken, state);
    const own: Uint8Array[] = [];
    taken.on(
      "update",
      (update: Uint8Array, _origin: unknown, _doc: Y.Doc, { local }: Y.Transaction) => {
        if (local) own.push(update);
      }
    );
    for (const deletion of deletions) Y.applyUpdate(taken, deletion);
    if (insertion !== undefined) Y.applyUpdate(taken, insertion);

    expect(text.toDelta()).toEqual(written);
    expect(own).toEqual([]);
  }
});
