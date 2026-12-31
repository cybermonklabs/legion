import { expect, test } from "bun:test";
import { deleteSelection } from "@milkdown/kit/prose/commands";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { ySyncPluginKey, yUndoPluginKey } from "y-prosemirror";
import * as Y from "yjs";

import { EditorUndoManager } from "../src/shared-undo";
import { pressKey, typeText } from "./marks-editor";
import { seeded } from "./seeded";
import { RELAY, type Room, SHARED_UNDO, withTwoEditors } from "./two-editors";

type Next = (count: number) => number;
type Letters = ReadonlySet<string>;

const linesOf = (doc: Y.Doc) => doc.getXmlFragment("prosemirror");

function textOf(line: unknown): Y.XmlText {
  const text = line instanceof Y.XmlElement ? line.get(0) : undefined;
  if (!(text instanceof Y.XmlText)) throw new Error("the line holds no text");
  return text;
}

const lettersOf = (text: Y.XmlText) =>
  (text.toDelta() as { insert: string }[]).map(({ insert }) => insert).join("");

const read = (doc: Y.Doc) =>
  linesOf(doc)
    .toArray()
    .map((line) =>
      (line as Y.XmlElement)
        .toArray()
        .map((part) => (part instanceof Y.XmlText ? lettersOf(part) : "|"))
        .join("")
    )
    .join("\n");

interface Writer {
  readonly doc: Y.Doc;
  readonly manager: EditorUndoManager;
}

function managerOf(view: EditorView): EditorUndoManager {
  const manager: unknown = yUndoPluginKey.getState(view.state)?.undoManager;
  if (!(manager instanceof EditorUndoManager)) throw new Error("the editor has no shared Undo");
  return manager;
}

function write({ doc, manager }: Writer, change: (lines: Y.XmlFragment) => void): void {
  manager.lastChange = 0;
  doc.transact((transaction) => {
    transaction.meta.set("addToHistory", true);
    change(linesOf(doc));
  }, ySyncPluginKey);
}

interface Played {
  readonly pages: readonly Y.Doc[];
  readonly seed: Uint8Array;
  readonly sent: readonly Uint8Array[];
  readonly server: Y.Doc;
}

function sidesOf({ pages, seed, sent, server }: Played, next: Next): Record<string, string> {
  const fresh = (update: Uint8Array) => {
    const doc = new Y.Doc();
    Y.applyUpdate(doc, update);
    return doc;
  };
  const whole = (doc: Y.Doc) => read(fresh(Y.encodeStateAsUpdate(doc)));
  const mixed = fresh(seed);
  const left = [...sent];
  while (left.length > 0) {
    for (const update of left.splice(next(left.length), 1)) Y.applyUpdate(mixed, update);
  }
  Y.applyUpdate(mixed, Y.encodeStateAsUpdate(server, Y.encodeStateVector(mixed)));
  return {
    ...Object.fromEntries(
      pages.flatMap((page, at) => [
        [`page ${at + 1}`, read(page)],
        [`page ${at + 1} as a whole`, whole(page)],
      ])
    ),
    "the changes in another order": read(mixed),
    "the changes one by one": read(server),
    "the server's document as a whole": whole(server),
  };
}

async function expectEverywhere(
  markdown: string,
  acts: (alice: EditorView, writer: Writer) => readonly (() => unknown)[],
  text: string
): Promise<void> {
  await withTwoEditors(
    markdown,
    ({ alice, aliceDoc, bobDoc, server, sync }) => {
      aliceDoc.clientID = 1;
      bobDoc.clientID = 2;
      const seed = Y.encodeStateAsUpdate(server);
      const sent: Uint8Array[] = [];
      server.on("update", (update: Uint8Array) => sent.push(update));
      for (const act of acts(alice, { doc: aliceDoc, manager: managerOf(alice) })) {
        act();
        sync();
      }
      const sides = sidesOf({ pages: [aliceDoc, bobDoc], seed, sent, server }, seeded(1));
      expect(sides).toEqual(Object.fromEntries(Object.keys(sides).map((side) => [side, text])));
    },
    SHARED_UNDO
  );
}

const undo = (view: EditorView) => pressKey(view, "Mod-z");

for (const { acts, name, text } of [
  {
    acts: [
      (line: Y.XmlText) => line.insert(1, "abcd"),
      (line: Y.XmlText) => line.delete(3, 2),
      undefined,
      (line: Y.XmlText) => line.insert(4, "X"),
    ],
    name: "the neighbours of a restored letter lie crosswise",
    text: "=abcXd",
  },
  {
    acts: [
      (line: Y.XmlText) => line.insert(1, "abcde"),
      (line: Y.XmlText) => line.delete(3, 3),
      undefined,
      (line: Y.XmlText) => line.delete(4, 1),
      (line: Y.XmlText) => line.insert(5, "XY"),
    ],
    name: "the restored text before a letter was cut since",
    text: "=abceXY",
  },
]) {
  test(`a line that an Undo brings back a second time reads the same on every side where ${name} (yjs/yjs#864)`, () =>
    expectEverywhere(
      "First.\n\n=\n",
      (alice, writer) => [
        ...acts.map((act) => () => {
          if (act === undefined) undo(alice);
          else write(writer, (lines) => act(textOf(lines.get(1))));
        }),
        () => write(writer, (lines) => lines.delete(1, 1)),
        () => undo(alice),
      ],
      `First.\n${text}`
    ));
}

const select = (view: EditorView, from: number, to = from) =>
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));

function cut(view: EditorView, from: number, to: number): void {
  select(view, from, to);
  deleteSelection(view.state, view.dispatch);
}

function type(view: EditorView, at: number, letters: string): void {
  select(view, at);
  for (const letter of letters) typeText(view, letter);
}

function breakLine(view: EditorView, at: number): void {
  const { hardbreak } = view.state.schema.nodes;
  if (hardbreak === undefined) throw new Error("the schema holds no line break");
  select(view, at);
  view.dispatch(view.state.tr.replaceSelectionWith(hardbreak.create()));
}

test("a text that is broken, deleted and brought back within one step of the Undo reads the same on every side", () =>
  expectEverywhere(
    "Words one.\n",
    (alice) => [
      () => breakLine(alice, 8),
      () => undo(alice),
      () => type(alice, 9, "b"),
      () => cut(alice, 1, alice.state.doc.content.size - 1),
      () => breakLine(alice, 1),
      () => undo(alice),
    ],
    "Words one."
  ));

test("a line that is written, cut, dropped and brought back at a person's pace reads the same on every side", () =>
  expectEverywhere(
    "First.\n\nSecond line.\n",
    (alice, { manager }) =>
      [
        () => type(alice, 14, "abc"),
        () => undo(alice),
        () => cut(alice, 13, 21),
        () => undo(alice),
        () => cut(alice, 9, 11),
        () => type(alice, 14, "abc"),
        () => cut(alice, 7, 22),
        () => undo(alice),
      ].map((act) => () => {
        manager.lastChange = 0;
        act();
      }),
    "First.\ncond abcline."
  ));

const FIRST_LETTER = 0x4e00;
const WRITING = ["type", "type", "cut", "cut", "drop", "undo", "undo", "undo", "redo"];
const MOVING = [...WRITING, "split", "join"];
const RESTORED_TWICE = ["cut to the end", "undo", "type", "drop", "undo"];
const STEPS = 22;

function acted(writer: Writer, act: string, next: Next, letter: () => string): void {
  if (act === "undo" || act === "redo") {
    writer.manager[act]();
    return;
  }
  write(writer, (lines) => {
    const at = act === "drop" || act === "join" ? lines.length - 1 : next(lines.length);
    const text = textOf(lines.get(at));
    const { length } = text;
    const place = next(length + 1);
    switch (act) {
      case "type":
        text.insert(place, Array.from({ length: 1 + next(3) }, letter).join(""));
        break;
      case "cut":
        if (place < length) text.delete(place, Math.min(1 + next(5), length - place));
        break;
      case "cut to the end":
        if (place < length) text.delete(place, length - place);
        break;
      case "split": {
        const tail = lettersOf(text).slice(place);
        const line = new Y.XmlElement("paragraph");
        if (tail) text.delete(place, tail.length);
        line.insert(0, [new Y.XmlText(tail)]);
        lines.insert(at + 1, [line]);
        break;
      }
      case "join":
        if (at > 0) {
          const before = textOf(lines.get(at - 1));
          before.insert(before.length, lettersOf(text));
          lines.delete(at, 1);
        }
        break;
      case "drop":
        if (at > 0) lines.delete(at, 1);
        break;
    }
  });
}

const script = (acts: readonly string[], seed: number, next: Next) => [
  ...(seed % 2 === 0 ? RESTORED_TWICE : []),
  ...Array.from({ length: STEPS }, () => acts[next(acts.length)] ?? "undo"),
];

interface PlainRoom extends Played {
  readonly alice: Writer;
  readonly bob: Writer;
  readonly parted: string[];
  sync(): void;
}

function plainRoom(views: Pick<Room, "alice" | "bob">): PlainRoom {
  const server = new Y.Doc();
  linesOf(server).insert(
    0,
    ["abcdefgh", "ijklmnop"].map((words) => {
      const line = new Y.XmlElement("paragraph");
      line.insert(0, [new Y.XmlText(words)]);
      return line;
    })
  );
  const seed = Y.encodeStateAsUpdate(server);
  const sent: Uint8Array[] = [];
  const pending: { from: Y.Doc; update: Uint8Array }[] = [];
  const writer = (clientID: number, view: EditorView): Writer => {
    const doc = new Y.Doc();
    doc.clientID = clientID;
    Y.applyUpdate(doc, seed, RELAY);
    doc.on("update", (update: Uint8Array, origin: unknown) => {
      if (origin === RELAY) return;
      sent.push(update);
      pending.push({ from: doc, update });
    });
    return { doc, manager: new EditorUndoManager(view, linesOf(doc)) };
  };
  const alice = writer(1, views.alice);
  const bob = writer(2, views.bob);
  const pages = [alice.doc, bob.doc];
  const parted: string[] = [];
  return {
    alice,
    bob,
    pages,
    parted,
    seed,
    sent,
    server,
    sync() {
      for (const { from, update } of pending.splice(0)) {
        for (const doc of [server, ...pages]) if (doc !== from) Y.applyUpdate(doc, update, RELAY);
      }
      const texts = new Set([...pages, server].map(read));
      if (texts.size > 1) parted.push(`the sides hold ${JSON.stringify([...texts])}`);
    },
  };
}

function lettersFrom(first: number): () => string {
  let count = first;
  return () => String.fromCodePoint(count++);
}

const ROUNDS = 500;

function generated(
  name: string,
  acts: readonly string[],
  play: (room: PlainRoom, script: readonly string[], next: Next, letter: () => string) => string[],
  rule?: string
): void {
  test(`in ${ROUNDS} generated rounds of ${name}, on every side`, () =>
    withTwoEditors(
      "",
      (views) => {
        const failed: string[] = [];
        for (let seed = 1; seed <= ROUNDS; seed += 1) {
          const next = seeded(seed);
          const room = plainRoom(views);
          const wrong = play(room, script(acts, seed, next), next, lettersFrom(FIRST_LETTER));
          room.sync();
          const sides = sidesOf(room, next);
          wrong.push(...room.parted);
          if (new Set(Object.values(sides)).size > 1) wrong.push(JSON.stringify(sides));
          if (wrong.length > 0) failed.push(`seed ${seed}: ${wrong.slice(0, 3).join("; ")}`);
        }
        expect(failed, rule).toEqual([]);
      },
      SHARED_UNDO
    ));
}

generated(
  "one writer each Undo and Redo gives the text that stood there",
  MOVING,
  ({ alice, sync }, acts, next, letter) => {
    const { doc, manager } = alice;
    const past = [read(doc)];
    const future: string[] = [];
    for (const [step, act] of acts.entries()) {
      const undos = manager.undoStack.length;
      const redos = manager.redoStack.length;
      acted(alice, act, next, letter);
      sync();
      if (act === "undo" && undos > 0) future.push(...past.splice(-1));
      else if (act === "redo" && redos > 0) past.push(...future.splice(-1));
      else if (manager.undoStack.length > undos) {
        past.push(read(doc));
        future.length = 0;
      }
      if (read(doc) !== past.at(-1)) return [`${act} at ${step}: ${read(doc)}, not ${past.at(-1)}`];
    }
    return [];
  }
);

const othersTurn = (step: number, next: Next) => step >= RESTORED_TWICE.length && next(2) === 0;

generated(
  "two writers the text is the same",
  MOVING,
  ({ alice, bob, sync }, acts, next, letter) => {
    for (const [step, act] of acts.entries()) {
      acted(othersTurn(step, next) ? bob : alice, act, next, letter);
      if (next(3) > 0) sync();
    }
    return [];
  }
);

interface Step {
  readonly heard: number;
  readonly taken: Letters;
  readonly written: Letters;
}

interface Own {
  heard: number;
  readonly redo: Step[];
  readonly undo: Step[];
  readonly writer: Writer;
}

const minus = (one: Letters, other: Letters): Letters =>
  new Set([...one].filter((letter) => !other.has(letter)));

const RIGHT =
  "an Undo brings back only letters that this writer's step took and takes only letters that it wrote, all of them where nothing arrived from the other since, and no letters change their order but those that come back while the other writes between them";

const lettersIn = (text: string) => [...text.replaceAll("\n", "")];

class LetterOrder {
  private readonly behind = new Map<string, Set<string>>();

  changesIn(text: string): string[] {
    const letters = lettersIn(text);
    const changes: string[] = [];
    for (const [at, one] of letters.entries()) {
      const behind = this.behind.get(one) ?? new Set();
      this.behind.set(one, behind);
      for (const other of letters.slice(at + 1)) {
        if (this.behind.get(other)?.has(one))
          changes.push(`${one}${other} stood the other way round`);
        behind.add(other);
      }
    }
    return changes;
  }

  forget(letters: Letters): void {
    for (const letter of letters) this.behind.delete(letter);
    for (const behind of this.behind.values()) for (const letter of letters) behind.delete(letter);
  }
}

function holdsLetterTwice(text: string): boolean {
  const letters = lettersIn(text);
  return new Set(letters).size < letters.length;
}

generated(
  "two writers each Undo and Redo is right for its writer",
  WRITING,
  ({ alice, bob, pages, server, sync }, acts, next, letter) => {
    const wrong: string[] = [];
    const order = new LetterOrder();
    const broughtBack = new Set<string>();
    const ofWriter = (writer: Writer): Own => {
      const own: Own = { heard: 0, redo: [], undo: [], writer };
      writer.doc.on("update", (_update: Uint8Array, origin: unknown) => {
        if (origin === RELAY) own.heard += 1;
      });
      return own;
    };
    const [one, other] = [ofWriter(alice), ofWriter(bob)];
    for (const [step, act] of acts.entries()) {
      const own = othersTurn(step, next) ? other : one;
      const { doc, manager } = own.writer;
      const redos = manager.redoStack.length;
      const undos = manager.undoStack.length;
      const held: Letters = new Set(read(doc));
      acted(own.writer, act, next, letter);
      const holds: Letters = new Set(read(doc));
      const redone = manager.redoStack.length - redos;
      const undone = manager.undoStack.length - undos;
      const made: Step = {
        heard: own.heard,
        taken: minus(held, holds),
        written: minus(holds, held),
      };
      if (act === "undo" || act === "redo") {
        const popped = own[act].splice(own[act].length + (act === "undo" ? undone : redone));
        const back: Letters = new Set(popped.flatMap(({ taken }) => [...taken]));
        const away: Letters = new Set(popped.flatMap(({ written }) => [...written]));
        const moved = [...minus(made.written, back), ...minus(made.taken, away)].filter(
          (letter) => letter !== "\n"
        );
        const left = [...minus(back, holds), ...[...away].filter((letter) => holds.has(letter))];
        if (moved.length > 0) wrong.push(`the ${act} at ${step} moved ${moved.join("")}`);
        if (left.length > 0 && popped.every(({ heard }) => heard === own.heard)) {
          wrong.push(`the ${act} at ${step} left out ${left.join("")}`);
        }
      } else if (undone > 0) own.redo.length = 0;
      if (undone > 0) own.undo.push(made);
      else if (redone > 0) own.redo.push(made);
      if ([...pages, server].some((side) => holdsLetterTwice(read(side)))) return [];
      wrong.push(...order.changesIn(read(doc)));
      if (act === "undo" || act === "redo") {
        for (const letter of made.written) broughtBack.add(letter);
      }
      if (next(3) > 0) {
        sync();
        order.forget(broughtBack);
        broughtBack.clear();
      }
      if (holdsLetterTwice(read(server))) return [];
      for (const side of [...pages, server]) wrong.push(...order.changesIn(read(side)));
      if (wrong.length > 0) return wrong;
    }
    return wrong;
  },
  RIGHT
);
