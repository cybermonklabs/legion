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

const deltaOf = (text: Y.XmlText) =>
  text.toDelta() as { attributes?: Record<string, unknown>; insert: string }[];

const lettersOf = (text: Y.XmlText) =>
  deltaOf(text)
    .map(({ insert }) => insert)
    .join("");

const boldShown = (text: Y.XmlText) =>
  deltaOf(text)
    .map(({ attributes, insert }) =>
      attributes?.strong ? insert.replaceAll(/./gu, "$&\u0332") : insert
    )
    .join("");

const read = (doc: Y.Doc, textShown = lettersOf) =>
  linesOf(doc)
    .toArray()
    .map((line) =>
      (line as Y.XmlElement)
        .toArray()
        .map((part) => (part instanceof Y.XmlText ? textShown(part) : "|"))
        .join("")
    )
    .join("\n");

const readWithBold = (doc: Y.Doc) => read(doc, boldShown);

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
  manager.closeStep();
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
        manager.closeStep();
        act();
      }),
    "First.\ncond abcline."
  ));

const FIRST_LETTER = 0x4e00;
const WRITING = [
  "type",
  "type",
  "cut",
  "cut",
  "bold",
  "plain",
  "drop",
  "undo",
  "undo",
  "undo",
  "undo",
  "redo",
];
const MOVING = [...WRITING, "split", "join", "move"];
const RESTORED_TWICE = ["cut to the end", "undo", "type", "drop", "undo"];
const STEPS = 22;

interface Change {
  readonly taken: Letters;
  readonly written: Letters;
}

const lettersIn = (text: string) => [...text.replaceAll("\n", "")];

const minus = (one: Letters, other: Letters): Letters =>
  new Set([...one].filter((letter) => !other.has(letter)));

const newLine = (words: string) => {
  const line = new Y.XmlElement("paragraph");
  line.insert(0, [new Y.XmlText(words)]);
  return line;
};

function textToWriteIn(lines: Y.XmlFragment, at: number): Y.XmlText {
  if (lines.length === 0) lines.insert(0, [newLine("")]);
  const line = lines.get(at);
  if (line instanceof Y.XmlElement && line.length === 0) line.insert(0, [new Y.XmlText()]);
  return textOf(line);
}

function wrote(lines: Y.XmlFragment, act: string, next: Next, letter: () => string): void {
  const at = next(lines.length);
  const text = textToWriteIn(lines, at);
  const place = next(text.length + 1);
  const rest = text.length - place;
  const few = Math.min(1 + next(5), rest);
  switch (act) {
    case "type":
      text.insert(place, Array.from({ length: 1 + next(3) }, letter).join(""));
      break;
    case "cut":
      if (few > 0) text.delete(place, few);
      break;
    case "cut to the end":
      if (rest > 0) text.delete(place, rest);
      break;
    case "bold":
      if (few > 0) text.format(place, few, { strong: {} });
      break;
    case "plain":
      if (few > 0) text.format(place, few, { strong: null });
      break;
    case "drop":
      if (lines.length > 1) lines.delete(at, 1);
      break;
    case "move": {
      const line = newLine(lettersOf(text));
      lines.delete(at, 1);
      lines.insert(next(lines.length + 1), [line]);
      break;
    }
    case "split": {
      const line = newLine(lettersOf(text).slice(place));
      if (rest > 0) text.delete(place, rest);
      lines.insert(at + 1, [line]);
      break;
    }
    case "join":
      if (at > 0) {
        const before = textToWriteIn(lines, at - 1);
        before.insert(before.length, lettersOf(text));
        lines.delete(at, 1);
      }
      break;
  }
}

function acted(writer: Writer, act: string, next: Next, letter: () => string): Change {
  const held: Letters = new Set(lettersIn(read(writer.doc)));
  if (act === "undo" || act === "redo") writer.manager[act]();
  else write(writer, (lines) => wrote(lines, act, next, letter));
  const holds: Letters = new Set(lettersIn(read(writer.doc)));
  return { taken: minus(held, holds), written: minus(holds, held) };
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

function plainRoom(views: Pick<Room, "alice" | "bob">, aliceForgets: boolean): PlainRoom {
  const server = new Y.Doc();
  linesOf(server).insert(0, ["abcdefgh", "ijklmnop"].map(newLine));
  const seed = Y.encodeStateAsUpdate(server);
  const sent: Uint8Array[] = [];
  const pending: { from: Y.Doc; update: Uint8Array }[] = [];
  const aliceDoc = new Y.Doc({ gc: aliceForgets });
  const bobDoc = new Y.Doc();
  aliceDoc.clientID = 1;
  bobDoc.clientID = 2;
  const pages = [aliceDoc, bobDoc];
  for (const page of pages) Y.applyUpdate(page, seed, RELAY);
  for (const doc of [server, ...pages]) {
    doc.on("update", (update: Uint8Array, origin: unknown) => {
      if (origin === RELAY) return;
      sent.push(update);
      pending.push({ from: doc, update });
    });
  }
  const parted: string[] = [];
  return {
    alice: { doc: aliceDoc, manager: new EditorUndoManager(views.alice, linesOf(aliceDoc)) },
    bob: { doc: bobDoc, manager: new EditorUndoManager(views.bob, linesOf(bobDoc)) },
    pages,
    parted,
    seed,
    sent,
    server,
    sync() {
      for (let one = pending.shift(); one !== undefined; one = pending.shift()) {
        const { from, update } = one;
        for (const doc of [server, ...pages]) if (doc !== from) Y.applyUpdate(doc, update, RELAY);
      }
      const texts = new Set([...pages, server].map(readWithBold));
      if (texts.size > 1) parted.push(`the sides hold ${JSON.stringify([...texts])}`);
    },
  };
}

type Turn = (writer: Writer, act: string) => Change;

const ROUNDS = 500;

function generated(
  name: string,
  acts: readonly string[],
  play: (room: PlainRoom, script: readonly string[], turn: Turn, next: Next) => string[],
  rule?: string
): void {
  test(`in ${ROUNDS} generated rounds of ${name}, on every side`, () =>
    withTwoEditors(
      "",
      (views) => {
        const failed: string[] = [];
        let broughtBackTwice = 0;
        for (let seed = 1; seed <= ROUNDS; seed += 1) {
          const next = seeded(seed);
          const room = plainRoom(views, seed % 4 !== 1);
          let letters = FIRST_LETTER;
          const letter = () => String.fromCodePoint(letters++);
          const broughtBack = new Map<string, number>();
          const turn: Turn = (writer, act) => {
            const change = acted(writer, act, next, letter);
            if (act === "undo" || act === "redo") {
              for (const one of change.written)
                broughtBack.set(one, (broughtBack.get(one) ?? 0) + 1);
            }
            return change;
          };
          const wrong = play(room, script(acts, seed, next), turn, next);
          room.sync();
          const sides = sidesOf(room, next);
          wrong.push(...room.parted);
          if (new Set(Object.values(sides)).size > 1) wrong.push(JSON.stringify(sides));
          if (wrong.length > 0) failed.push(`seed ${seed}: ${wrong.slice(0, 3).join("; ")}`);
          if ([...broughtBack.values()].some((times) => times > 1)) broughtBackTwice += 1;
        }
        expect(failed, rule).toEqual([]);
        expect(broughtBackTwice, "rounds that bring a text back twice").toBeGreaterThan(
          ROUNDS / 10
        );
      },
      SHARED_UNDO
    ));
}

generated(
  "one writer each Undo and Redo gives the text that stood there",
  MOVING,
  ({ alice, sync }, acts, turn) => {
    const { doc, manager } = alice;
    const past = [readWithBold(doc)];
    const future: string[] = [];
    for (const [step, act] of acts.entries()) {
      const undos = manager.undoStack.length;
      const redos = manager.redoStack.length;
      turn(alice, act);
      sync();
      const now = readWithBold(doc);
      if (act === "undo" && undos > 0) future.push(...past.splice(-1));
      else if (act === "redo" && redos > 0) past.push(...future.splice(-1));
      else if (manager.undoStack.length > undos) {
        past.push(now);
        future.length = 0;
      }
      if (now !== past.at(-1)) return [`${act} at ${step}: ${now}, not ${past.at(-1)}`];
    }
    return [];
  }
);

const othersTurn = (step: number, next: Next) => step >= RESTORED_TWICE.length && next(2) === 0;

generated("two writers the text is the same", MOVING, ({ alice, bob, sync }, acts, turn, next) => {
  for (const [step, act] of acts.entries()) {
    turn(othersTurn(step, next) ? bob : alice, act);
    if (next(3) > 0) sync();
  }
  return [];
});

interface Step extends Change {
  readonly heard: number;
}

interface Own {
  readonly broughtBack: Set<string>;
  heard: number;
  readonly redo: Step[];
  readonly undo: Step[];
  readonly unsent: Set<string>;
  readonly writer: Writer;
}

const RIGHT =
  "an Undo brings back only letters that this writer's step took and takes only letters that it wrote, all of them where nothing arrived from the other since, and no two letters change their order but where one comes back while the other writes between them";

class LetterOrder {
  private readonly behind = new Map<string, Set<string>>();

  changesIn(text: string): string[] {
    const letters = lettersIn(text);
    const changes: string[] = [];
    for (const [at, one] of letters.entries()) {
      const behind = this.behind.get(one) ?? new Set();
      this.behind.set(one, behind);
      for (const other of letters.slice(at + 1)) {
        if (this.behind.get(other)?.has(one)) {
          changes.push(`${one}${other} stood the other way round`);
        }
        behind.add(other);
      }
    }
    return changes;
  }

  forgetBetween(some: Letters, others: Letters): void {
    for (const one of some) {
      for (const other of others) {
        this.behind.get(one)?.delete(other);
        this.behind.get(other)?.delete(one);
      }
    }
  }
}

function holdsLetterTwice(doc: Y.Doc): boolean {
  const letters = lettersIn(read(doc));
  return new Set(letters).size < letters.length;
}

generated(
  "two writers each Undo and Redo is right for its writer",
  WRITING,
  ({ alice, bob, pages, server, sync }, acts, turn, next) => {
    const wrong: string[] = [];
    const order = new LetterOrder();
    order.changesIn(read(server));
    const ofWriter = (writer: Writer): Own => {
      const own: Own = {
        broughtBack: new Set(),
        heard: 0,
        redo: [],
        undo: [],
        unsent: new Set(),
        writer,
      };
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
      const made: Step = { ...turn(own.writer, act), heard: own.heard };
      const redone = manager.redoStack.length - redos;
      const undone = manager.undoStack.length - undos;
      if (act === "undo" || act === "redo") {
        const popped = own[act].splice(own[act].length + (act === "undo" ? undone : redone));
        const back: Letters = new Set(popped.flatMap(({ taken }) => [...taken]));
        const away: Letters = new Set(popped.flatMap(({ written }) => [...written]));
        const holds: Letters = new Set(lettersIn(read(doc)));
        const moved = [...minus(made.written, back), ...minus(made.taken, away)];
        const left = [...minus(back, holds), ...[...away].filter((letter) => holds.has(letter))];
        if (moved.length > 0) wrong.push(`the ${act} at ${step} moved ${moved.join("")}`);
        if (left.length > 0 && popped.every(({ heard }) => heard === own.heard)) {
          wrong.push(`the ${act} at ${step} left out ${left.join("")}`);
        }
        for (const letter of made.written) own.broughtBack.add(letter);
      } else if (undone > 0) own.redo.length = 0;
      if (undone > 0) own.undo.push(made);
      else if (redone > 0) own.redo.push(made);
      for (const letter of made.written) own.unsent.add(letter);
      if (holdsLetterTwice(doc)) return wrong;
      wrong.push(...order.changesIn(read(doc)));
      if (next(3) > 0) {
        sync();
        if (holdsLetterTwice(server)) return wrong;
        order.forgetBetween(one.broughtBack, other.unsent);
        order.forgetBetween(other.broughtBack, one.unsent);
        for (const { broughtBack, unsent } of [one, other]) {
          broughtBack.clear();
          unsent.clear();
        }
        for (const side of [...pages, server]) wrong.push(...order.changesIn(read(side)));
      }
      if (wrong.length > 0) return wrong;
    }
    return wrong;
  },
  RIGHT
);
