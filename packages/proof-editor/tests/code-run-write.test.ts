import { expect, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { yUndoPluginKey } from "y-prosemirror";
import * as Y from "yjs";

import { createProofDoc } from "../src/proof-doc";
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

type MarkAct = (text: Y.XmlText, elsewhere: Y.XmlText) => void;

const comment = (hash: string, id: string) => ({ [`proofComment--${hash}`]: { by: "bob", id } });

const PAST_THE_FIRST_BATCH = Array.from({ length: 12 }, (_, index) => `Line ${index}.`).join(
  "\n\n"
);

const headingOf = (doc: Y.Doc) => doc.getXmlFragment("prosemirror").get(12) as Y.XmlElement;

function marksIn(doc: Y.Doc): string[] {
  const held: string[] = [];
  const text = headingOf(doc).get(0) as Y.XmlText;
  for (let item = text._start; item !== null; item = item.right) {
    if (item.deleted || !(item.content instanceof Y.ContentFormat)) continue;
    held.push(`${item.content.key} ${JSON.stringify(item.content.value)}`);
  }
  return held;
}

for (const { act, name } of [
  {
    act: (text) => {
      text.format(0, 3, comment("AAAAAAAA", "c1"));
      text.format(0, 3, comment("BBBBBBBB", "c2"));
    },
    name: "two comments stand on the same words",
  },
  {
    act: (text) => {
      text.format(0, 1, comment("AAAAAAAA", "c1"));
      text.format(1, 2, comment("BBBBBBBB", "c1"));
    },
    name: "one comment is stored under one key on its first letter and under another on the rest",
  },
  {
    act: (text, elsewhere) => {
      text.format(1, 1, { strong: { marker: "*" } });
      elsewhere.delete(1, 1);
    },
    name: "a mark covers no text, since its word was deleted as it was set",
  },
] satisfies { act: MarkAct; name: string }[]) {
  test(`a page that writes a heading's id leaves its marks alone where ${name}`, async () => {
    let stored: string[] = [];
    await withTwoEditors(
      `${PAST_THE_FIRST_BATCH}\n\n## abc rest\n\nEnd.\n`,
      async ({ aliceDoc }: Room) => {
        const heading = headingOf(aliceDoc);
        await until("the page wrote the heading's id", () => heading.getAttribute("id") !== "");

        expect(marksIn(aliceDoc)).toEqual(stored);
      },
      {
        store: (server) => {
          headingOf(server).setAttribute("id", "");
          const elsewhere = createProofDoc();
          Y.applyUpdate(elsewhere, Y.encodeStateAsUpdate(server));
          const textOf = (doc: Y.Doc) => headingOf(doc).get(0) as Y.XmlText;
          act(textOf(server), textOf(elsewhere));
          Y.applyUpdate(server, Y.encodeStateAsUpdate(elsewhere));
          stored = marksIn(server);
          expect(stored.length, "the marks of the heading").toBeGreaterThan(0);
        },
      }
    );
  });
}

test("a comment put in place of another is stored where that one was stored under two keys", async () => {
  await withTwoEditors(
    "Say ab now.\n",
    ({ alice, bob, sync }: Room) => {
      const from = 5;
      const comments = (view: Room["alice"]) =>
        view.state.doc.nodeAt(from)?.marks.map(({ attrs }) => attrs.id);
      expect(comments(alice)).toEqual(["c1", "c1"]);

      const [first] = alice.state.doc.nodeAt(from)?.marks ?? [];
      if (first === undefined) throw new Error("the word holds no comment");
      const without = alice.state.tr.removeMark(from, from + 2, first);
      const second = first.type.create({ ...first.attrs, id: "c2" });
      alice.dispatch(without.addMark(from, from + 2, second));
      sync();

      expect(comments(alice)).toContain("c2");
      expect(comments(bob)).toContain("c2");
    },
    {
      store: (server) => {
        const paragraph = server.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
        const text = paragraph.get(0) as Y.XmlText;
        text.format(4, 2, { ...comment("AAAAAAAA", "c1"), ...comment("BBBBBBBB", "c1") });
      },
    }
  );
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
