import { expect, test } from "bun:test";
import { setImmediate } from "node:timers/promises";
import * as Y from "yjs";
import { type MarksEditor, typeText, withMarksEditor } from "../tests/marks-editor";
import { endOfText, placeCaret } from "../tests/paste";
import {
  bindSharedUndoHistory,
  createUndoHistoryConnection,
  sharedUndoHistoryOf,
  type UndoHistoryRevision,
} from "./durable-undo-history";
import { BLOCK_ID_ATTR, blockIdOf } from "./editor/schema/block-ids";
import { moveOutlineRange } from "./outliner-structure";
import { createProofDoc } from "./proof-doc";
import { dispatchAsOwnUndoStep, separateUndoStep } from "./shared-undo";
import { createDocumentUndoBinding } from "./undo-history-binding";
import { type MoveUndoHistory, readMoveUndoHistory } from "./undo-move-mappings";

const oakId = "981598ba-f434-40f6-a346-209b75058a5e";
const reedId = "1dbd40ab-4ca3-4a25-8786-d76f62ba9e32";
const scope = { artifactId: "doc", tabId: "tab", login: "alice", generation: "1" };

function paragraph(id: string, body: string): Y.XmlElement {
  const element = new Y.XmlElement("paragraph");
  const text = new Y.XmlText();
  element.setAttribute(BLOCK_ID_ATTR, id);
  text.insert(0, body);
  element.insert(0, [text]);
  return element;
}

function childOf(element: Y.XmlElement): Y.XmlText {
  const child = element.get(0);
  if (!(child instanceof Y.XmlText)) throw new Error("The fixture paragraph has no text");
  return child;
}

function characterAt(text: Y.XmlText, index: number): Y.ID {
  const { item } = Y.createRelativePositionFromTypeIndex(text, index);
  if (item === null) throw new Error(`No character at ${index}`);
  return item;
}

test.each([
  ["the history arrives before the editor mounts", false],
  ["the history arrives after the editor mounts and the writer types", true],
] as const)("reloaded shared Undo removes just the writer's words when %s", async (_, late) => {
  const server = createProofDoc();
  const author = createProofDoc();
  const reloaded = createProofDoc();
  const oaks = "Oaks stand";
  const reeds = "Reeds sway";
  const movedWord = " tall";
  const unrelatedWord = " far";
  const peerWord = " at noon";
  try {
    const root = server.getXmlFragment("prosemirror");
    root.insert(0, [paragraph(oakId, oaks), paragraph(reedId, reeds)]);
    Y.applyUpdate(author, Y.encodeStateAsUpdate(server));
    const oldHistory = createUndoHistoryConnection({ scope });
    bindSharedUndoHistory(author, oldHistory.port);
    let frozen: UndoHistoryRevision | undefined;
    await withMarksEditor(
      author,
      ({ view }) => {
        placeCaret(view, endOfText(view.state.doc, oaks));
        typeText(view, movedWord);
        separateUndoStep(view);
        placeCaret(view, endOfText(view.state.doc, reeds));
        typeText(view, unrelatedWord);
        frozen = oldHistory.pending.freeze();
        expect(frozen.history.undo.map((step) => step.kind)).toEqual(["yjs", "yjs"]);
      },
      { access: "edit", undo: "shared" }
    );

    Y.applyUpdate(server, Y.encodeStateAsUpdate(author, Y.encodeStateVector(server)));
    const original = root.get(0);
    if (!(original instanceof Y.XmlElement)) throw new Error("The first paragraph is missing");
    const source = characterAt(childOf(original), oaks.length);
    expect(source.client).toBe(author.clientID);
    const moved = original.clone();
    server.transact(() => {
      root.delete(0, 1);
      root.insert(1, [moved]);
      childOf(moved).insert(oaks.length + movedWord.length, peerWord);
    });
    const destination = characterAt(childOf(moved), oaks.length);
    expect(destination.client).not.toBe(author.clientID);
    const mappings = readMoveUndoHistory(
      JSON.stringify({
        generation: scope.generation,
        deletes: 0,
        characters: [
          {
            source: { start: source, length: movedWord.length },
            destination: { start: destination, length: movedWord.length },
          },
        ],
        elements: [],
        slots: [],
        closed: [],
      })
    );
    Y.applyUpdate(reloaded, Y.encodeStateAsUpdate(server));
    const restored = createUndoHistoryConnection({
      scope,
      stored: frozen,
      translate: mappings?.translate,
    });
    if (!late) bindSharedUndoHistory(reloaded, restored.port);
    await withMarksEditor(
      reloaded,
      ({ view, press }) => {
        const text = () => view.state.doc.children.map((node) => node.textContent);
        const ids = () => view.state.doc.children.map(blockIdOf);
        expect(text()).toEqual([reeds + unrelatedWord, oaks + movedWord + peerWord]);
        expect(ids()).toEqual([reedId, oakId]);
        if (late) {
          const newWord = " now";
          placeCaret(view, view.state.doc.child(0).nodeSize - 1);
          typeText(view, newWord);
          expect(text()).toEqual([reeds + unrelatedWord + newWord, oaks + movedWord + peerWord]);
          bindSharedUndoHistory(reloaded, restored.port);
          press("Mod-z");
          expect(text()).toEqual([reeds + unrelatedWord, oaks + movedWord + peerWord]);
        }
        press("Mod-z");
        expect(text()).toEqual([reeds, oaks + movedWord + peerWord]);
        press("Mod-z");
        expect(text()).toEqual([reeds, oaks + peerWord]);
        expect(ids()).toEqual([reedId, oakId]);
      },
      { access: "edit", undo: "shared" }
    );
  } finally {
    reloaded.destroy();
    author.destroy();
    server.destroy();
  }
});

function sync(source: Y.Doc, destination: Y.Doc) {
  Y.applyUpdate(destination, Y.encodeStateAsUpdate(source, Y.encodeStateVector(destination)));
}

function textIn(root: Y.XmlFragment, index: number): Y.XmlText {
  const element = root.get(index);
  if (!(element instanceof Y.XmlElement)) throw new Error(`No paragraph at ${index}`);
  return childOf(element);
}

interface CharacterLink {
  source: { start: Y.ID; length: number };
  destination: { start: Y.ID; length: number };
}

function movedCharacters(
  root: Y.XmlFragment,
  from: number,
  to: number,
  offset: number,
  length: number
): CharacterLink {
  const element = root.get(from);
  if (!(element instanceof Y.XmlElement)) throw new Error(`No paragraph at ${from}`);
  const source = { start: characterAt(childOf(element), offset), length };
  const copy = element.clone();
  root.doc?.transact(() => {
    root.delete(from, 1);
    root.insert(to, [copy]);
  });
  return { source, destination: { start: characterAt(childOf(copy), offset), length } };
}

function mappingsFor(...characters: CharacterLink[]): MoveUndoHistory {
  const history = readMoveUndoHistory(
    JSON.stringify({
      generation: scope.generation,
      deletes: 0,
      characters,
      elements: [],
      slots: [],
      closed: [],
    })
  );
  if (!history) throw new Error("The fixture history is unavailable");
  return history;
}

async function withUndoBinding(
  run: (
    editor: MarksEditor,
    peer: Y.Doc,
    setRequest: (request: () => Promise<MoveUndoHistory | undefined>) => void
  ) => Promise<void>
) {
  const peer = createProofDoc();
  const author = createProofDoc();
  let request: () => Promise<MoveUndoHistory | undefined> = async () => mappingsFor();
  const binding = createDocumentUndoBinding({
    doc: author,
    artifactId: scope.artifactId,
    login: scope.login,
    requestHistory: () => request(),
  });
  try {
    peer
      .getXmlFragment("prosemirror")
      .insert(0, [paragraph(oakId, "Oaks stand"), paragraph(reedId, "Reeds sway")]);
    sync(peer, author);
    await withMarksEditor(
      author,
      async (editor) => {
        Object.defineProperty(window.navigator, "locks", { value: undefined });
        await binding.admitted(true);
        expect(sharedUndoHistoryOf(author)).toBeDefined();
        await run(editor, peer, (next) => {
          request = next;
        });
      },
      { access: "edit", undo: "shared" }
    );
  } finally {
    binding.destroy();
    author.destroy();
    peer.destroy();
  }
}

test("offline Undo and Redo change only a live local edit after a peer types", async () => {
  await withUndoBinding(async ({ view, press, ydoc }, peer, setRequest) => {
    placeCaret(view, endOfText(view.state.doc, "Oaks stand"));
    typeText(view, " tall");
    sync(ydoc, peer);
    const other = textIn(peer.getXmlFragment("prosemirror"), 1);
    other.insert(other.length, " at noon");
    sync(peer, ydoc);
    setRequest(async () => undefined);

    const text = () => view.state.doc.children.map((node) => node.textContent);
    expect(text()).toEqual(["Oaks stand tall", "Reeds sway at noon"]);
    press("Mod-z");
    expect(text()).toEqual(["Oaks stand", "Reeds sway at noon"]);
    press("Mod-Shift-z");
    expect(text()).toEqual(["Oaks stand tall", "Reeds sway at noon"]);
  });
});

test("an unrelated structural change does not block offline Undo of a local replacement", async () => {
  await withUndoBinding(async ({ view, press, ydoc }, peer, setRequest) => {
    const end = endOfText(view.state.doc, "Oaks stand");
    view.dispatch(view.state.tr.insertText("grow", end - "stand".length, end));
    sync(ydoc, peer);
    const root = peer.getXmlFragment("prosemirror");
    movedCharacters(root, 1, 0, 0, "Reeds".length);
    sync(peer, ydoc);
    setRequest(async () => undefined);

    const rows = () => view.state.doc.children.map((node) => [blockIdOf(node), node.textContent]);
    expect(rows()).toEqual([
      [reedId, "Reeds sway"],
      [oakId, "Oaks grow"],
    ]);
    press("Mod-z");
    expect(rows()).toEqual([
      [reedId, "Reeds sway"],
      [oakId, "Oaks stand"],
    ]);
    press("Mod-Shift-z");
    expect(rows()).toEqual([
      [reedId, "Reeds sway"],
      [oakId, "Oaks grow"],
    ]);
  });
});

test("a delayed mapped Undo leaves newer typing on top of the stack", async () => {
  await withUndoBinding(async ({ view, press, ydoc }, peer, setRequest) => {
    placeCaret(view, endOfText(view.state.doc, "Oaks stand"));
    typeText(view, " tall");
    sync(ydoc, peer);
    const root = peer.getXmlFragment("prosemirror");
    const history = mappingsFor(movedCharacters(root, 0, 1, "Oaks stand".length, " tall".length));
    const other = textIn(root, 0);
    other.insert(other.length, " at noon");
    sync(peer, ydoc);
    const reply = Promise.withResolvers<MoveUndoHistory>();
    setRequest(() => reply.promise);
    const text = () => view.state.doc.children.map((node) => node.textContent);

    press("Mod-z");
    expect(text()).toEqual(["Reeds sway at noon", "Oaks stand tall"]);
    placeCaret(view, endOfText(view.state.doc, "Reeds sway at noon"));
    typeText(view, " now");
    reply.resolve(history);
    await setImmediate();
    expect(text()).toEqual(["Reeds sway at noon now", "Oaks stand tall"]);

    press("Mod-z");
    expect(text()).toEqual(["Reeds sway at noon", "Oaks stand tall"]);
    press("Mod-z");
    expect(text()).toEqual(["Reeds sway at noon", "Oaks stand"]);
  });
});

test("one correspondence reply is enough for a moved Undo when another peer edit arrives", async () => {
  await withUndoBinding(async ({ view, press, ydoc }, peer, setRequest) => {
    placeCaret(view, endOfText(view.state.doc, "Oaks stand"));
    typeText(view, " tall");
    sync(ydoc, peer);
    const root = peer.getXmlFragment("prosemirror");
    const history = mappingsFor(movedCharacters(root, 0, 1, "Oaks stand".length, " tall".length));
    sync(peer, ydoc);
    const reply = Promise.withResolvers<MoveUndoHistory>();
    let requests = 0;
    setRequest(() => {
      requests += 1;
      return requests === 1 ? reply.promise : new Promise(() => {});
    });
    const text = () => view.state.doc.children.map((node) => node.textContent);

    press("Mod-z");
    expect(text()).toEqual(["Reeds sway", "Oaks stand tall"]);
    const other = textIn(root, 0);
    other.insert(other.length, " at noon");
    sync(peer, ydoc);
    reply.resolve(history);
    await setImmediate();
    expect(requests).toBe(1);
    expect(text()).toEqual(["Reeds sway at noon", "Oaks stand"]);
    expect(view.state.doc.children.map(blockIdOf)).toEqual([reedId, oakId]);
  });
});

test("a structural move can be undone offline without removing peer typing", async () => {
  await withUndoBinding(async ({ view, press, ydoc }, peer, setRequest) => {
    const { doc, tr } = view.state;
    expect(moveOutlineRange(tr, 0, doc.child(0).nodeSize, doc.content.size)).toBe(true);
    dispatchAsOwnUndoStep(view, tr);
    sync(ydoc, peer);
    const moved = textIn(peer.getXmlFragment("prosemirror"), 1);
    moved.insert(moved.length, " at noon");
    sync(peer, ydoc);
    setRequest(async () => undefined);

    const rows = () => view.state.doc.children.map((node) => [blockIdOf(node), node.textContent]);
    expect(rows()).toEqual([
      [reedId, "Reeds sway"],
      [oakId, "Oaks stand at noon"],
    ]);
    press("Mod-z");
    expect(rows()).toEqual([
      [oakId, "Oaks stand at noon"],
      [reedId, "Reeds sway"],
    ]);
  });
});

test("a stale map after an inverse move keeps the intended Undo until its new target is known", async () => {
  await withUndoBinding(async ({ view, press, ydoc }, peer, setRequest) => {
    placeCaret(view, endOfText(view.state.doc, "Reeds sway"));
    typeText(view, " beside us");
    separateUndoStep(view);
    placeCaret(view, endOfText(view.state.doc, "Oaks stand"));
    typeText(view, " tall");
    sync(ydoc, peer);
    const root = peer.getXmlFragment("prosemirror");
    const forward = movedCharacters(root, 0, 1, "Oaks stand".length, " tall".length);
    const first = mappingsFor(forward);
    sync(peer, ydoc);
    setRequest(async () => first);
    await sharedUndoHistoryOf(ydoc)?.prepareAction?.();

    const back = movedCharacters(root, 1, 0, "Oaks stand".length, " tall".length);
    const oaks = textIn(root, 0);
    oaks.insert(oaks.length, " at noon");
    sync(peer, ydoc);
    const text = () => view.state.doc.children.map((node) => node.textContent);
    const beforeUndo = ["Oaks stand tall at noon", "Reeds sway beside us"];

    setRequest(async () => undefined);
    press("Mod-z");
    await setImmediate();
    expect(text()).toEqual(beforeUndo);
    setRequest(async () => first);
    press("Mod-z");
    await setImmediate();
    expect(text()).toEqual(beforeUndo);

    setRequest(async () => mappingsFor(forward, back));
    press("Mod-z");
    await setImmediate();
    expect(text()).toEqual(["Oaks stand at noon", "Reeds sway beside us"]);
    expect(view.state.doc.children.map(blockIdOf)).toEqual([oakId, reedId]);
    press("Mod-z");
    expect(text()).toEqual(["Oaks stand at noon", "Reeds sway"]);
  });
});
