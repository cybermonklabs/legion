import { expect, test } from "bun:test";
import * as Y from "yjs";

const block = (words: string) => {
  const map = new Y.Map<Y.Text>();
  map.set("content", new Y.Text(words));
  return map;
};

const content = (doc: Y.Doc, key = "k0") => {
  const text = (doc.getMap("blocks").get(key) as Y.Map<Y.Text> | undefined)?.get("content");
  if (text === undefined) throw new Error(`the document holds no block ${key}`);
  return text;
};

const loadedAgain = (doc: Y.Doc) => {
  const again = new Y.Doc();
  Y.applyUpdate(again, Y.encodeStateAsUpdate(doc));
  return again;
};

function blocksWithUndo(options?: { gc: boolean }) {
  const doc = new Y.Doc(options);
  const blocks = doc.getMap("blocks");
  const list = doc.getArray("list");
  const manager = new Y.UndoManager([blocks, list], { captureTimeout: 0 });
  return { blocks, doc, list, manager };
}

test("an Undo takes back all that was written, also where a mark parted what an earlier Undo had brought back (yjs/yjs#810, 7c99a766)", () => {
  const doc = new Y.Doc({ gc: false });
  const text = doc.getText("text");
  const manager = new Y.UndoManager(text, { captureTimeout: 0 });
  text.insert(0, "ef");
  text.delete(0, 2);
  manager.undo();
  text.format(1, 1, { bold: true });
  manager.undo();
  manager.undo();
  expect(text.toString()).toBe("");
});

test("an Undo brings back both parts of a text that it has to part itself (yjs/yjs#810, 104478d5)", () => {
  const { blocks, doc, manager } = blocksWithUndo();
  blocks.set("k0", block("ee "));
  content(doc).delete(1, 1);
  content(doc).insert(1, "e");
  content(doc).delete(2, 1);
  manager.undo();
  content(doc).format(0, 3, { bold: true });
  blocks.set("k0", block("e"));
  manager.undo();
  expect(content(doc).toDelta()).toEqual([{ attributes: { bold: true }, insert: "ee " }]);
});

test("an Undo puts a letter behind the last letter of what stood before it, also where that was parted since (yjs/yjs#810, bcad548f)", () => {
  const { blocks, doc, list, manager } = blocksWithUndo({ gc: false });
  blocks.set("k0", block("ee "));
  content(doc).delete(2, 1);
  doc.transact(() => {
    blocks.delete("k0");
    list.insert(0, [block("ee")]);
  });
  manager.undo();
  content(doc).format(1, 1, { bold: true });
  manager.undo();
  manager.undo();
  expect(content(doc).toString()).toBe("ee ");
  expect(content(loadedAgain(doc)).toString()).toBe("ee ");
});

test("a document loaded again reads as the one in which a line was parted twice, undone and redone (yjs/yjs#810, bf0a2c66)", () => {
  const { blocks, doc, manager } = blocksWithUndo();
  doc.clientID = 78;
  const split = (key: string, at: number, into: string) =>
    doc.transact(() => {
      const text = content(doc, key);
      const tail = text.toString().slice(at);
      text.delete(at, text.length - at);
      blocks.set(into, block(tail));
    });
  blocks.set("k0", block("ee "));
  content(doc).insert(3, "e");
  split("k0", 1, "k1");
  split("k1", 2, "k2");
  for (let count = 0; count < 4; count += 1) manager.undo();
  for (let count = 0; count < 2; count += 1) manager.redo();
  expect(content(doc).toString()).toBe("ee e");
  expect(content(loadedAgain(doc)).toString()).toBe("ee e");
});

test("an Undo puts a letter beside the text that stands, in a line that was brought back twice (yjs/yjs#810, ea4383f8)", () => {
  const { blocks, doc, list, manager } = blocksWithUndo();
  blocks.set("k0", block("ee "));
  content(doc).delete(1, 1);
  doc.transact(() => {
    blocks.delete("k0");
    list.insert(0, [block("e ")]);
  });
  manager.undo();
  expect(content(doc).toString()).toBe("e ");
  doc.transact(() => {
    const words = content(doc).toString();
    content(doc).delete(0, words.length);
    blocks.set("k1", block(words));
  });
  manager.undo();
  expect(content(doc).toString()).toBe("e ");
  manager.undo();
  expect(content(doc).toString()).toBe("ee ");
  expect(content(loadedAgain(doc)).toString()).toBe("ee ");
});

test("an Undo in a line that it had brought back and that somebody else then deleted does nothing and does not throw (yjs/yjs#818, 5c88f55c)", () => {
  const doc = new Y.Doc();
  doc.clientID = 1;
  const nodes = doc.getMap<Y.Map<string>>("nodes");
  for (const id of ["n1", "n2"]) {
    const node = new Y.Map<string>();
    node.set("name", "a");
    nodes.set(id, node);
  }
  const manager = new Y.UndoManager([nodes], {
    captureTimeout: 0,
    trackedOrigins: new Set(["mine"]),
  });
  const mine = (change: () => void) => doc.transact(change, "mine");
  mine(() => nodes.get("n1")?.set("name", "b"));
  mine(() => nodes.delete("n1"));
  manager.undo();
  mine(() => nodes.get("n1")?.set("name", "c"));
  manager.undo();
  mine(() => nodes.get("n2")?.set("name", "x"));
  const other = loadedAgain(doc);
  other.getMap("nodes").delete("n1");
  Y.applyUpdate(doc, Y.encodeStateAsUpdate(other, Y.encodeStateVector(doc)), "theirs");
  expect(manager.undo()).not.toBeNull();
  expect(manager.undo()).toBeNull();
  expect(nodes.toJSON()).toEqual({ n2: { name: "a" } });
});

test("an Undo beside a letter with the largest clock there can be brings the whole line back", () => {
  const seed = new Y.Doc();
  seed.getArray<Y.Text>("lines").push([new Y.Text("x")]);
  const other = loadedAgain(seed);
  other.clientID = 9;
  other.store.clients.set(9, [new Y.GC(Y.createID(9, 0), Number.MAX_SAFE_INTEGER - 1)]);
  other.getArray<Y.Text>("lines").get(0).insert(1, "a");
  const doc = loadedAgain(other);
  const lines = doc.getArray<Y.Text>("lines");
  const manager = new Y.UndoManager(lines, { captureTimeout: 0 });
  lines.get(0).insert(2, "b");
  lines.delete(0, 1);
  manager.undo();
  expect(lines.toJSON()).toEqual(["xab"]);
  expect(loadedAgain(doc).getArray("lines").toJSON()).toEqual(["xab"]);
});
