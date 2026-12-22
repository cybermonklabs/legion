/**
 * The page's creation state (`../src/creation-hold.ts`), which the real transport reads from the
 * frame right after Authenticated, and the editor's declines while it is not `allowed`
 * (`../src/creation-hold-editor.ts`): every character the person typed, pasted or dropped stays as
 * plain text, each decline reports once, a document that already holds widened content takes
 * more, and the shared document's own changes land.
 */

import { afterEach, expect, test } from "bun:test";
import { DOCUMENT_SCHEMA_CLOSE_CODE } from "@legion/contracts/dispatch-api-constants";
import type { CreationHoldShown } from "@legion/contracts/dispatch-api-limits";
import {
  DOCUMENT_BUSY_CLOSE_CODE,
  DOCUMENT_BUSY_CLOSE_REASON,
  DOCUMENT_TOO_LARGE_CLOSE_CODE,
  DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
  DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX,
} from "@legion/contracts/dispatch-api-limits";
import { span, until } from "@legion/test-fixtures/wait";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import {
  type CreationHold,
  type CreationHoldSource,
  type CreationState,
  createCreationHold,
  HELD_BY_THE_ROLL,
} from "../src/creation-hold";
import type { EditorCreationHold } from "../src/creation-hold-editor";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless.js";
import { readKeptRows } from "../src/pending-edits";
import { serverBlockSchema } from "./block-schema-fixture";
import { withFakeIndexedDB } from "./fake-indexeddb";
import { type MarksEditor, press, typeText, withMarksEditor } from "./marks-editor";
import { HOST, items, key } from "./menu-dom";
import { DOM_GLOBALS, drag, pasteClipboard, pastePlainText, withDomGlobals } from "./paste";
import { artifactId, closeStores, statelessFrame, syncStatusFrame } from "./pending-fixture";
import { admit, creationWord, syncPayloads, withConnection } from "./socket-harness";

withFakeIndexedDB();
afterEach(closeStores);

const HELD_WORDS = "Held words.";
const DOCUMENT = `Before words.\n\n:::requirement{#r-held}\n${HELD_WORDS}\n:::\n\nAfter words.\n`;

/** A held word naming a daemon below the contract and a hidden one. */
const HELD_BY_DAEMONS: CreationHoldShown = {
  daemons: [{ cause: "below", declared: 3, project: "legion" }],
  hidden: true,
  roll: false,
  state: "held",
};

/** The editor of the document `seed` (or `DOCUMENT`) over `hold`, with each decline it reported. */
async function withHold(
  hold: CreationHold,
  run: (editor: MarksEditor, declines: CreationState[]) => void | Promise<void>,
  seed: string | Y.Doc = DOCUMENT
): Promise<void> {
  const declines: CreationState[] = [];
  const creationHold: EditorCreationHold = { hold, onDeclined: (state) => declines.push(state) };
  await withMarksEditor(seed, (editor) => run(editor, declines), {
    blockSchema: serverBlockSchema,
    creationHold,
    proofMarks: false,
    undo: "shared",
  });
}

/** A creation state the page learned `word` into, or none where `word` is `none`. */
function holdAt(word: CreationHoldShown | undefined | "none"): CreationHoldSource {
  const hold = createCreationHold();
  if (word !== "none") hold.learn(word);
  return hold;
}

/** The requirement the document holds. */
function requirement(doc: ProseMirrorNode, id = "r-held"): ProseMirrorNode {
  let found: ProseMirrorNode | undefined;
  doc.descendants((node) => {
    if (found === undefined && node.attrs[BLOCK_ID_ATTR] === id) found = node;
    return found === undefined;
  });
  if (found === undefined) throw new Error(`the document holds no ${id}`);
  return found;
}

/** The requirement's children, as each child's type and text. */
function childrenOf(node: ProseMirrorNode): [string, string][] {
  const children: [string, string][] = [];
  node.forEach((child) => {
    children.push([child.type.name, child.textContent]);
  });
  return children;
}

/** Puts the caret `offset` into the one text block that reads `words`, and focuses the editor. */
function caretIn(view: EditorView, words: string, offset = 0): void {
  let at = -1;
  view.state.doc.descendants((node, pos) => {
    if (at === -1 && node.isTextblock && node.textContent === words) at = pos + 1 + offset;
    return at === -1;
  });
  if (at === -1) throw new Error(`no text block reads ${JSON.stringify(words)}`);
  view.dom.focus();
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
}

function sharedText(ydoc: Y.Doc): string {
  return ydoc.getXmlFragment("prosemirror").toString();
}

const MARKERS = [
  "- ",
  "* ",
  "+ ",
  "1. ",
  "- [ ] ",
  "> ",
  "---",
  "# ",
  "## ",
  "### ",
  "#### ",
  "##### ",
  "###### ",
  "``` ",
];

for (const marker of MARKERS) {
  test(`typing ${JSON.stringify(marker)} inside a requirement while creation is held keeps the characters as text and reports once`, async () => {
    await withHold(holdAt(undefined), ({ view, ydoc }, declines) => {
      caretIn(view, HELD_WORDS);
      for (const character of marker) typeText(view, character);
      expect(childrenOf(requirement(view.state.doc))).toEqual([
        ["paragraph", `${marker}${HELD_WORDS}`],
      ]);
      expect(sharedText(ydoc)).toContain(`${marker}${HELD_WORDS}`);
      expect(declines).toEqual([HELD_BY_THE_ROLL]);
    });
  });
}

test("the list commands inside a requirement while held do nothing and report", async () => {
  await withHold(holdAt(undefined), ({ view }, declines) => {
    const before = view.state.doc;
    for (const chord of ["8", "7"]) {
      caretIn(view, HELD_WORDS, 2);
      press(view, chord, { altKey: true, ctrlKey: true, keyCode: chord.charCodeAt(0) });
      expect(view.state.doc.eq(before)).toBe(true);
    }
    expect(declines).toEqual([HELD_BY_THE_ROLL, HELD_BY_THE_ROLL]);
  });
});

for (const [query, choice] of [
  ["bu", "Bullet list"],
  ["nu", "Numbered list"],
  ["tas", "Task list"],
  ["tab", "Table"],
  ["he", "Heading 1"],
  ["qu", "Quote"],
  ["co", "Code block"],
  ["di", "Divider"],
] as const) {
  test(`the Insert menu's ${choice} inside a requirement while held does nothing and reports`, async () => {
    await withHold(holdAt(undefined), ({ handle, view }, declines) => {
      caretIn(view, HELD_WORDS, HELD_WORDS.length);
      handle.setInsertHost(HOST);
      key(view, "Enter");
      for (const character of `/${query}`) typeText(view, character);
      expect(items(view)[0]?.textContent).toBe(choice);
      const before = view.state.doc;
      key(view, "Enter");
      expect(view.state.doc.eq(before)).toBe(true);
      expect(childrenOf(requirement(view.state.doc))).toEqual([
        ["paragraph", HELD_WORDS],
        ["paragraph", `/${query}`],
      ]);
      expect(declines).toEqual([HELD_BY_THE_ROLL]);
    });
  });
}

test("a plain-text paste inside a requirement while held goes in as paragraphs, every character kept, its list markers included", async () => {
  await withHold(holdAt(undefined), ({ view, ydoc }, declines) => {
    caretIn(view, HELD_WORDS, HELD_WORDS.length);
    withDomGlobals(DOM_GLOBALS, () => pastePlainText(view, " - one\n- two\n1. three"));
    expect(childrenOf(requirement(view.state.doc))).toEqual([
      ["paragraph", `${HELD_WORDS} - one`],
      ["paragraph", "- two"],
      ["paragraph", "1. three"],
    ]);
    expect(sharedText(ydoc)).toContain("1. three");
    expect(declines).toEqual([HELD_BY_THE_ROLL]);
  });
});

test("an HTML paste of a list inside a requirement while held keeps its items' text in paragraphs, in order", async () => {
  await withHold(holdAt(undefined), ({ view }, declines) => {
    caretIn(view, HELD_WORDS, HELD_WORDS.length);
    withDomGlobals(DOM_GLOBALS, () =>
      pasteClipboard(view, {
        html: "<ul><li>one</li><li>two<ul><li>three</li></ul></li></ul>",
        text: "one\ntwo\nthree",
      })
    );
    const children = childrenOf(requirement(view.state.doc));
    expect(children.map(([type]) => type)).toEqual(["paragraph", "paragraph", "paragraph"]);
    expect(children.map(([, text]) => text).join("|")).toBe(`${HELD_WORDS}one|two|three`);
    expect(declines).toEqual([HELD_BY_THE_ROLL]);
  });
});

test("a drop of a list inside a requirement while held is the paste it carries", async () => {
  await withHold(holdAt(undefined), ({ view }, declines) => {
    caretIn(view, HELD_WORDS, 1);
    const dataTransfer = new window.DataTransfer();
    dataTransfer.setData("text/html", "<ul><li>one</li><li>two</li></ul>");
    dataTransfer.setData("text/plain", "one\ntwo");
    const { $head } = view.state.selection;
    withDomGlobals(DOM_GLOBALS, () =>
      drag(view, "drop", dataTransfer, { inside: $head.before(), pos: $head.pos })
    );
    const children = childrenOf(requirement(view.state.doc));
    expect(children.map(([type]) => type).every((type) => type === "paragraph")).toBe(true);
    expect(children.map(([, text]) => text).join("|")).toContain("one|two");
    expect(declines).toEqual([HELD_BY_THE_ROLL]);
  });
});

/** The shared document of `DOCUMENT`, with a writer's list put into its requirement after `at`
 *  of its children. */
async function withRequirementList(ydoc: Y.Doc): Promise<void> {
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const listed = parseMarkdown(":::requirement{#r-other}\n- A writer's item.\n:::\n");
  const scratch = new Y.Doc();
  prosemirrorToYXmlFragment(listed, scratch.getXmlFragment("prosemirror"));
  const element = (scratch.getXmlFragment("prosemirror").get(0) as Y.XmlElement).get(
    0
  ) as Y.XmlElement;
  const target = ydoc
    .getXmlFragment("prosemirror")
    .toArray()
    .find(
      (child): child is Y.XmlElement =>
        child instanceof Y.XmlElement && child.getAttribute(BLOCK_ID_ATTR) === "r-held"
    );
  if (target === undefined) throw new Error("the document holds the requirement");
  ydoc.transact(() => target.insert(target.length, [element.clone()]), "a writer");
}

test("a list from the shared document lands while held", async () => {
  await withHold(holdAt(undefined), async ({ view, ydoc }, declines) => {
    await withRequirementList(ydoc);
    expect(childrenOf(requirement(view.state.doc))).toEqual([
      ["paragraph", HELD_WORDS],
      ["bullet_list", "A writer's item."],
    ]);
    expect(declines).toEqual([]);
  });
});

test("before any admission the editor declines a list", async () => {
  await withHold(holdAt("none"), ({ view }, declines) => {
    caretIn(view, HELD_WORDS);
    for (const character of "- ") typeText(view, character);
    expect(childrenOf(requirement(view.state.doc))).toEqual([["paragraph", `- ${HELD_WORDS}`]]);
    expect(declines).toEqual([{ state: "none" }]);
  });
});

test("an allowing word lets the editor create", async () => {
  await withHold(holdAt({ state: "allowed" }), ({ view }, declines) => {
    caretIn(view, HELD_WORDS);
    for (const character of "- ") typeText(view, character);
    expect(childrenOf(requirement(view.state.doc))).toEqual([["bullet_list", HELD_WORDS]]);
    expect(declines).toEqual([]);
  });
});

test("a held word declines and its line names the causes", async () => {
  await withHold(holdAt(HELD_BY_DAEMONS), ({ view }, declines) => {
    caretIn(view, HELD_WORDS);
    for (const character of "1. ") typeText(view, character);
    expect(childrenOf(requirement(view.state.doc))).toEqual([["paragraph", `1. ${HELD_WORDS}`]]);
    expect(declines).toEqual([HELD_BY_DAEMONS]);
  });
});

test("an unread word declines with the unread line", async () => {
  await withHold(holdAt({ state: "unread" }), ({ view }, declines) => {
    caretIn(view, HELD_WORDS);
    for (const character of "> ") typeText(view, character);
    expect(childrenOf(requirement(view.state.doc))).toEqual([["paragraph", `> ${HELD_WORDS}`]]);
    expect(declines).toEqual([{ state: "unread" }]);
  });
});

test("a document that already holds widened content takes more while held", async () => {
  const seed = `${DOCUMENT}\n:::requirement{#r-listed}\n- An item already there.\n:::\n`;
  await withHold(
    holdAt(undefined),
    ({ view }, declines) => {
      caretIn(view, HELD_WORDS);
      for (const character of "- ") typeText(view, character);
      expect(childrenOf(requirement(view.state.doc))).toEqual([["bullet_list", HELD_WORDS]]);
      expect(declines).toEqual([]);
    },
    seed
  );
});

// The rows below read the creation state the real transport learns from a socket's admission.

const NAME = () => artifactId();

test("an admission with no word is held by the roll", async () => {
  const name = NAME();
  await withConnection(name, serverBlockSchema, async ({ connection, socket }) => {
    expect(connection.creation.current()).toEqual({ state: "none" });
    admit(await socket(0), new Y.Doc(), name, undefined);
    expect(connection.creation.current()).toEqual(HELD_BY_THE_ROLL);
  });
});

test("an allowing word gives way to a later admission with no word, and a list typed then is declined", async () => {
  const name = NAME();
  await withConnection(name, serverBlockSchema, async ({ connection, socket }) => {
    const server = new Y.Doc();
    const first = await socket(0);
    admit(first, server, name, creationWord({ state: "allowed" }, name));
    expect(connection.creation.current()).toEqual({ state: "allowed" });
    first.closeWith(1006);
    admit(await socket(1), server, name, statelessFrame("another peer's message", name));
    expect(connection.creation.current()).toEqual(HELD_BY_THE_ROLL);
    await withHold(connection.creation, ({ view }, declines) => {
      caretIn(view, HELD_WORDS);
      for (const character of "- ") typeText(view, character);
      expect(childrenOf(requirement(view.state.doc))).toEqual([["paragraph", `- ${HELD_WORDS}`]]);
      expect(declines).toEqual([HELD_BY_THE_ROLL]);
    });
  });
});

test("a later creation word, another peer's broadcast, changes nothing", async () => {
  const name = NAME();
  await withConnection(name, serverBlockSchema, async ({ connection, socket }) => {
    const live = await socket(0);
    admit(live, new Y.Doc(), name, creationWord(HELD_BY_DAEMONS, name));
    live.receive(creationWord({ state: "allowed" }, name));
    expect(connection.creation.current()).toEqual(HELD_BY_DAEMONS);
  });
});

for (const [word, creates] of [
  [{ state: "allowed" }, true],
  [HELD_BY_DAEMONS, false],
] as const) {
  test(`offline after ${creates ? "an allowing" : "a held"} admission keeps ${creates ? "creating" : "declining"}`, async () => {
    const name = NAME();
    await withConnection(name, serverBlockSchema, async ({ connection, socket }) => {
      const live = await socket(0);
      admit(live, new Y.Doc(), name, creationWord(word, name));
      live.closeWith(1006);
      expect(connection.creation.current()).toEqual(word);
      await withHold(connection.creation, ({ view }, declines) => {
        caretIn(view, HELD_WORDS);
        for (const character of "- ") typeText(view, character);
        expect(childrenOf(requirement(view.state.doc))[0]?.[0]).toBe(
          creates ? "bullet_list" : "paragraph"
        );
        expect(declines).toEqual(creates ? [] : [word]);
      });
    });
  });
}

test("an allowing word sends the list", async () => {
  const name = NAME();
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const server = new Y.Doc();
  prosemirrorToYXmlFragment(parseMarkdown(DOCUMENT), server.getXmlFragment("prosemirror"));
  await withConnection(name, serverBlockSchema, async ({ connection, socket }) => {
    const live = await socket(0);
    admit(live, server, name, creationWord({ state: "allowed" }, name));
    await withHold(
      connection.creation,
      async ({ view }) => {
        caretIn(view, HELD_WORDS);
        for (const character of "- ") typeText(view, character);
        await until("the list's update written to the socket", () => {
          const copy = new Y.Doc();
          Y.applyUpdate(copy, Y.encodeStateAsUpdate(server));
          for (const update of syncPayloads(live, name, 2)) Y.applyUpdate(copy, update);
          const listed = copy.getXmlFragment("prosemirror").toString().includes("<bullet_list");
          copy.destroy();
          return listed;
        });
      },
      connection.doc
    );
  });
});

test("a hold refusal holds creation with its causes and keeps the row with the hold", async () => {
  const name = NAME();
  await withConnection(name, serverBlockSchema, async ({ connection, refused, socket }) => {
    const live = await socket(0);
    admit(live, new Y.Doc(), name, creationWord({ state: "allowed" }, name));
    const fragment = connection.doc.getXmlFragment("prosemirror");
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.insert(0, [new Y.XmlText("A refused edit.")]);
    fragment.insert(fragment.length, [paragraph]);
    await until("the edit written", () => syncPayloads(live, name, 2).length > 0);
    await until("the edit stored", async () => (await readKeptRows(name, "alice")).rows.length > 0);
    live.receive(
      statelessFrame(
        `${DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX}${JSON.stringify({
          held: HELD_BY_DAEMONS,
          items: [[connection.doc.clientID, 0]],
        })}`,
        name
      )
    );
    live.receive(syncStatusFrame(false, name));
    live.closeWith(DOCUMENT_TOO_LARGE_CLOSE_CODE, DOCUMENT_UPDATE_REFUSED_CLOSE_REASON);
    expect(connection.creation.current()).toEqual(HELD_BY_DAEMONS);
    await until("the refusal handed to the host", () => refused[0]);
    await refused[0];
    const kept = (await readKeptRows(name, "alice")).rows.filter((row) => row.parked);
    expect(kept.map((row) => row.held)).toEqual([HELD_BY_DAEMONS]);
  });
});

test("a busy close resends the frame once readmitted", async () => {
  const name = NAME();
  await withConnection(name, serverBlockSchema, async ({ connection, socket }) => {
    const server = new Y.Doc();
    const first = await socket(0);
    admit(first, server, name, creationWord(HELD_BY_DAEMONS, name));
    const fragment = connection.doc.getXmlFragment("prosemirror");
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.insert(0, [new Y.XmlText("Sent while busy.")]);
    fragment.insert(fragment.length, [paragraph]);
    await until("the edit written", () => syncPayloads(first, name, 2).length > 0);
    first.closeWith(DOCUMENT_BUSY_CLOSE_CODE, DOCUMENT_BUSY_CLOSE_REASON);
    expect(connection.creation.current()).toEqual(HELD_BY_DAEMONS);
    const second = await socket(1);
    admit(second, server, name, creationWord(HELD_BY_DAEMONS, name));
    expect(server.getXmlFragment("prosemirror").toString()).toContain("Sent while busy.");
    expect(connection.creation.current()).toEqual(HELD_BY_DAEMONS);
  });
});

test("after an outside-schema close typing is kept as pending rows, and reconnect opens one socket that sends them", async () => {
  const name = NAME();
  await withConnection(name, serverBlockSchema, async ({ closes, connection, opened, socket }) => {
    const server = new Y.Doc();
    const first = await socket(0);
    admit(first, server, name, creationWord({ state: "allowed" }, name));
    first.closeWith(DOCUMENT_SCHEMA_CLOSE_CODE, "DOC_SCHEMA");
    expect(closes).toEqual({ outsideSchema: 0, outsideSchemaClose: 1 });
    const fragment = connection.doc.getXmlFragment("prosemirror");
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.insert(0, [new Y.XmlText("Typed while closed.")]);
    fragment.insert(fragment.length, [paragraph]);
    await until("the edit kept as a pending row", async () => {
      const { rows } = await readKeptRows(name, "alice");
      return rows.some((row) => !row.parked);
    });
    const beforeReconnect = opened();
    connection.reconnect();
    const second = await socket(beforeReconnect);
    admit(second, server, name, creationWord({ state: "allowed" }, name));
    expect(opened()).toBe(beforeReconnect + 1);
    expect(server.getXmlFragment("prosemirror").toString()).toContain("Typed while closed.");
  });
});

test("after a restart's reconnect is refused as outside the schema before any message, the connection is offline, and reconnect opens one socket that sends the rows typed since", async () => {
  const name = NAME();
  await withConnection(
    name,
    serverBlockSchema,
    async ({ closes, connection, opened, socket, statuses }) => {
      const server = new Y.Doc();
      const first = await socket(0);
      admit(first, server, name, creationWord({ state: "allowed" }, name));
      first.closeWith(1001, "going away");
      const second = await socket(1);
      second.closeWith(DOCUMENT_SCHEMA_CLOSE_CODE, "DOC_SCHEMA");
      expect(closes).toEqual({ outsideSchema: 0, outsideSchemaClose: 1 });
      expect(statuses.at(-1), "the refused connection is offline").toBe("offline");
      const fragment = connection.doc.getXmlFragment("prosemirror");
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.insert(0, [new Y.XmlText("Typed while refused.")]);
      fragment.insert(fragment.length, [paragraph]);
      await until("the edit kept as a pending row", async () => {
        const { rows } = await readKeptRows(name, "alice");
        return rows.some((row) => !row.parked);
      });
      await span(
        1_500,
        "the provider retries a socket refused before any message after its least delay, 1 s with Math.random held at 0, and the page reconnects only after the reads of its refusal schedule, once that retry has stopped"
      );
      const beforeReconnect = opened();
      expect(beforeReconnect, "the stopped connection opens no socket on its own").toBe(2);
      connection.reconnect();
      const third = await socket(beforeReconnect);
      admit(third, server, name, creationWord({ state: "allowed" }, name));
      expect(opened()).toBe(beforeReconnect + 1);
      expect(server.getXmlFragment("prosemirror").toString()).toContain("Typed while refused.");
    }
  );
});

test("a host that gives no onOutsideSchemaClose is told of an outside-schema close as before", async () => {
  const name = NAME();
  await withConnection(
    name,
    serverBlockSchema,
    async ({ closes, socket }) => {
      const first = await socket(0);
      admit(first, new Y.Doc(), name, undefined);
      first.closeWith(DOCUMENT_SCHEMA_CLOSE_CODE, "DOC_SCHEMA");
      expect(closes).toEqual({ outsideSchema: 1, outsideSchemaClose: 0 });
    },
    { withOutsideSchemaClose: false }
  );
});
