import { expect, test } from "bun:test";
import { yUndoPluginKey } from "y-prosemirror";
import * as Y from "yjs";

import { RELAY, type Room, SHARED_UNDO, withTwoEditors } from "./two-editors";

test("a code word that becomes the same word in bold in one step is written as bold", async () => {
  await withTwoEditors("Say `ab` now.\n", ({ alice, bob, sync }: Room) => {
    const from = 5;
    const { inlineCode, strong } = alice.state.schema.marks;
    if (inlineCode === undefined || strong === undefined) {
      throw new Error("the schema lacks code or bold");
    }
    const marks = (view: Room["alice"]) =>
      view.state.doc.nodeAt(from)?.marks.map(({ type }) => type.name);
    expect(marks(alice)).toEqual(["inlineCode"]);

    const bold = alice.state.tr.removeMark(from, from + 2, inlineCode);
    alice.dispatch(bold.addMark(from, from + 2, strong.create()));
    sync();

    expect(marks(alice)).toEqual(["strong"]);
    expect(marks(bob)).toEqual(["strong"]);
  });
});

test("words typed into an empty paragraph that somebody else also wrote into stand once after each message of the page, and no Undo doubles them", async () => {
  await withTwoEditors(
    "",
    ({ alice, aliceDoc, server }: Room) => {
      const paragraph = () => server.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
      const sent: Uint8Array[] = [];
      aliceDoc.on("update", (update: Uint8Array, origin: unknown) => {
        if (origin !== RELAY) sent.push(update);
      });
      aliceDoc.clientID = 2;
      server.clientID = 1;
      alice.dispatch(alice.state.tr.insertText("Typed.", 1));
      paragraph().insert(0, [new Y.XmlText("Agent.")]);
      const manager: Y.UndoManager | undefined = yUndoPluginKey.getState(alice.state)?.undoManager;
      const steps = manager?.undoStack.length;
      expect(steps, "the steps of what was typed").toBe(1);

      Y.applyUpdate(aliceDoc, Y.encodeStateAsUpdate(server), RELAY);
      const after = sent.map((update) => {
        Y.applyUpdate(server, update, RELAY);
        return paragraph().toArray().join("");
      });
      expect(after, "after the words, and after their move").toEqual([
        "Agent.Typed.",
        "Agent.Typed.",
      ]);
      expect(paragraph().length, "the texts of the paragraph").toBe(1);
      expect(alice.state.doc.textContent).toBe("Agent.Typed.");

      expect(manager?.undoStack.length, "the steps after the move").toBe(steps);
      for (const step of ["undo", "redo"] as const) {
        manager?.[step]();
        expect(alice.state.doc.textContent, `after ${step}`).not.toContain("Typed.Typed.");
      }
    },
    SHARED_UNDO
  );
});
