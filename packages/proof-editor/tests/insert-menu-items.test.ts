import { expect, test } from "bun:test";
import { CommandManager, CommandsReady, commandsCtx, schemaCtx } from "@milkdown/core";
import { Clock, Container, Ctx } from "@milkdown/kit/ctx";
import type { Node as ProseMirrorNode, ResolvedPos, Schema } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import {
  createCodeBlockCommand,
  wrapInBlockquoteCommand,
  wrapInBulletListCommand,
  wrapInHeadingCommand,
  wrapInOrderedListCommand,
} from "@milkdown/preset-commonmark";
import { yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import * as Y from "yjs";
import type { BlockSchema } from "../src/block-schema";
import { type InsertBlock, insertBlockFits, insertBlockTransaction } from "../src/insert-blocks";
import type { ProofEditorHandle } from "../src/lib";
import { openLinkBox } from "../src/link-box";
import { run } from "../src/table-commands";
import { serverBlockSchema } from "./block-schema-fixture";
import { keyEvent, typeText, withMarksEditor } from "./marks-editor";
import { control, emptyLine, HOST, INSERT_ITEMS, items, key, LINE, labels, menu } from "./menu-dom";
import { placeCaret } from "./paste";
import { endOfParagraph, withTwoEditors } from "./two-editors";

interface Block {
  label: string;
  /** What a person types at the start of an empty line to make the block. */
  typed: string;
  /** Whether the caret is in the new block's text. */
  caretIn($head: ResolvedPos): boolean;
}

const heading =
  (level: number) =>
  ($head: ResolvedPos): boolean =>
    $head.parent.type.name === "heading" && $head.parent.attrs.level === level;

const BLOCKS: readonly Block[] = [
  {
    label: "Bullet list",
    typed: "- ",
    caretIn: ($head) =>
      $head.node(-2).type.name === "bullet_list" && $head.node(-1).attrs.checked == null,
  },
  {
    label: "Numbered list",
    typed: "1. ",
    caretIn: ($head) => $head.node(-2).type.name === "ordered_list",
  },
  {
    label: "Task list",
    typed: "- [ ] ",
    caretIn: ($head) =>
      $head.node(-2).type.name === "bullet_list" && $head.node(-1).attrs.checked === false,
  },
  { label: "Heading 1", typed: "# ", caretIn: heading(1) },
  { label: "Heading 2", typed: "## ", caretIn: heading(2) },
  { label: "Heading 3", typed: "### ", caretIn: heading(3) },
  {
    label: "Quote",
    typed: "> ",
    caretIn: ($head) =>
      $head.parent.type.name === "paragraph" && $head.node(-1).type.name === "blockquote",
  },
  {
    label: "Code block",
    typed: "``` ",
    caretIn: ($head) => $head.parent.type.name === "code_block",
  },
  {
    label: "Divider",
    typed: "---",
    caretIn: ($head) =>
      $head.parent.type.name === "paragraph" &&
      $head.node(-1).child($head.index(-1) - 1).type.name === "hr",
  },
];

type Opening = "button" | "slash" | "key";
const OPENINGS: readonly Opening[] = ["button", "slash", "key"];
type Pick = "pointer" | "filter";
const PICKS: readonly Pick[] = ["pointer", "filter"];

function readyLine(view: EditorView, handle: ProofEditorHandle): void {
  emptyLine(view);
  view.focus();
  handle.setInsertHost(HOST);
}

/** Opens the menu by `opening`, which offers `offered`: every item where the editor may make
 *  every block. */
function open(view: EditorView, opening: Opening, offered: string[] = INSERT_ITEMS): void {
  if (opening === "button") {
    const button = control(view, "Insert");
    if (!button) throw new Error("no Insert button beside the empty line");
    button.click();
  } else if (opening === "slash") {
    typeText(view, "/");
  } else {
    expect(key(view, "/", true)).toBe(true);
  }
  expect(labels(view)).toEqual(offered);
}

/** Types `label`'s name into the open menu, which filters it to that item alone. */
function filter(view: EditorView, label: string): void {
  for (const character of label.toLowerCase()) typeText(view, character);
  expect(labels(view)).toEqual([label]);
}

/** Picks `label` with the pointer, or with Enter once `filter` has left it alone. */
function choose(view: EditorView, label: string, how: Pick): void {
  if (how === "pointer") {
    const item = items(view).find((button) => button.textContent === label);
    if (!item) throw new Error(`the menu offers no ${label}`);
    item.click();
  } else {
    expect(labels(view)).toEqual([label]);
    expect(key(view, "Enter")).toBe(true);
  }
  expect(menu(view)).toBeNull();
}

function pick(view: EditorView, label: string, how: Pick): void {
  if (how === "filter") filter(view, label);
  choose(view, label, how);
}

/** The document without its block ids, which each editor mints for itself. */
function tree(doc: ProseMirrorNode): unknown {
  return JSON.parse(
    JSON.stringify(doc.toJSON(), (name, value) => (name === "blockId" ? undefined : value))
  );
}

function undo(view: EditorView): void {
  const event = keyEvent("Mod-z");
  expect(view.someProp("handleKeyDown", (handle) => handle(view, event))).toBe(true);
}

interface Typed {
  markdown: string;
  tree: unknown;
  selection: unknown;
}

const typedCache = new Map<string, Typed>();

/**
 * What typing `typed` at the start of the empty line of `seed` stores, through the editor's own
 * input rules, in an editor of `blockSchema` where one is given. That editor records no
 * authorship: typing the Markdown that an input rule then takes away leaves an authorship mark on
 * a character of another block (here, of "After"), which is no part of the block, while the menu
 * writes no characters a person typed.
 */
async function typedAt(seed: string, typed: string, blockSchema?: BlockSchema): Promise<Typed> {
  const cacheKey = `${seed}\u0000${typed}`;
  const cached = blockSchema ? undefined : typedCache.get(cacheKey);
  if (cached) return cached;
  let result: Typed | undefined;
  await withMarksEditor(
    seed,
    ({ handle, view }) => {
      readyLine(view, handle);
      for (const character of typed) typeText(view, character);
      result = {
        markdown: handle.getMarkdown(),
        tree: tree(view.state.doc),
        selection: view.state.selection.toJSON(),
      };
    },
    { proofMarks: false, blockSchema }
  );
  if (!result) throw new Error("the typing editor did not run");
  if (!blockSchema) typedCache.set(cacheKey, result);
  return result;
}

for (const block of BLOCKS) {
  for (const opening of OPENINGS) {
    for (const how of PICKS) {
      test(`R7/R8: ${block.label} from the menu opened by ${opening}, picked by ${how}, stores what typing ${JSON.stringify(block.typed)} stores, in one undo step`, async () => {
        const typed = await typedAt(LINE, block.typed);
        await withMarksEditor(
          LINE,
          ({ depths, handle, view }) => {
            readyLine(view, handle);
            open(view, opening);
            if (how === "filter") filter(view, block.label);
            const before = view.state.doc;
            const depth = depths().yjs;
            choose(view, block.label, how);
            // The empty line became the block, with the caret in its text, as typing leaves both.
            expect(block.caretIn(view.state.selection.$head)).toBe(true);
            expect(view.state.selection.toJSON()).toEqual(typed.selection);
            expect(view.hasFocus()).toBe(true);
            expect(handle.getMarkdown()).toBe(typed.markdown);
            expect(tree(view.state.doc)).toEqual(typed.tree);
            expect(depths().yjs).toBe(depth + 1);
            undo(view);
            expect(tree(view.state.doc)).toEqual(tree(before));
          },
          { undo: "shared" }
        );
      });
    }
  }
}

for (const block of BLOCKS) {
  test(`R8: ${block.label} from the menu is one step of the editor's own history`, async () => {
    await withMarksEditor(LINE, ({ depths, handle, press, view }) => {
      readyLine(view, handle);
      open(view, "slash");
      const before = view.state.doc;
      const depth = depths().history;
      pick(view, block.label, "pointer");
      expect(depths().history).toBe(depth + 1);
      press("Mod-z");
      expect(tree(view.state.doc)).toEqual(tree(before));
    });
  });
}

for (const block of BLOCKS) {
  test(`R8: ${block.label} from the menu reaches another reader as typing does, and so does its undo`, async () => {
    const typed = await typedAt(LINE, block.typed);
    await withTwoEditors(
      LINE,
      ({ alice, aliceHandle, bob, bobHandle, sync }) => {
        emptyLine(alice);
        sync();
        alice.focus();
        aliceHandle.setInsertHost(HOST);
        open(alice, "slash");
        filter(alice, block.label);
        sync();
        const before = tree(bob.state.doc);
        choose(alice, block.label, "filter");
        sync();
        expect(bob.state.doc.toJSON()).toEqual(alice.state.doc.toJSON());
        expect(bobHandle.getMarkdown()).toBe(typed.markdown);
        expect(tree(bob.state.doc)).toEqual(typed.tree);
        undo(alice);
        sync();
        expect(tree(bob.state.doc)).toEqual(before);
      },
      { undo: "shared" }
    );
  });
}

// Typing a list's or a quote's Markdown on the line right after one joins it, as the preset's input
// rule does; a numbered list joins only where 1 is its next number.
for (const [label, seed] of [
  ["Bullet list", "- One\n\nBlank\n\nAfter"],
  ["Task list", "- [ ] One\n\nBlank\n\nAfter"],
  ["Numbered list", "1. One\n\nBlank\n\nAfter"],
  ["Quote", "> One\n\nBlank\n\nAfter"],
] as const) {
  test(`R8: ${label} on the line after one stores what typing its Markdown there stores`, async () => {
    const block = BLOCKS.find((candidate) => candidate.label === label);
    if (!block) throw new Error(`no block ${label}`);
    const typed = await typedAt(seed, block.typed);
    await withMarksEditor(seed, ({ handle, view }) => {
      readyLine(view, handle);
      open(view, "key");
      pick(view, label, "pointer");
      expect(block.caretIn(view.state.selection.$head)).toBe(true);
      expect(view.state.selection.toJSON()).toEqual(typed.selection);
      expect(handle.getMarkdown()).toBe(typed.markdown);
      expect(tree(view.state.doc)).toEqual(typed.tree);
    });
  });
}

for (const opening of OPENINGS) {
  test(`R7: Escape closes the menu opened by ${opening} and changes nothing`, async () => {
    await withMarksEditor(LINE, ({ handle, view }) => {
      readyLine(view, handle);
      open(view, opening);
      const doc = view.state.doc;
      expect(key(view, "Escape")).toBe(true);
      expect(menu(view)).toBeNull();
      expect(view.state.doc).toBe(doc);
      expect(view.state.doc.child(1).textContent).toBe(opening === "slash" ? "/" : "");
      expect(view.hasFocus()).toBe(true);
    });
  });
}

test("R7: a slash typed inside a word stays text and opens no menu", async () => {
  await withMarksEditor(LINE, ({ handle, view }) => {
    readyLine(view, handle);
    for (const character of "and/or") typeText(view, character);
    expect(menu(view)).toBeNull();
    expect(view.state.doc.child(1).textContent).toBe("and/or");
    expect(view.state.doc.child(1).type.name).toBe("paragraph");
  });
});

test("R7: a slash followed by words no item starts with stays text", async () => {
  await withMarksEditor(LINE, ({ handle, view }) => {
    readyLine(view, handle);
    for (const character of "/usr") typeText(view, character);
    expect(menu(view)).toBeNull();
    expect(view.state.doc.child(1).textContent).toBe("/usr");
  });
});

test("R7: the menu's key opens nothing on a line that holds words", async () => {
  await withMarksEditor(LINE, ({ handle, view }) => {
    handle.setInsertHost(HOST);
    view.focus();
    placeCaret(view, endOfParagraph(view.state.doc, 1));
    const doc = view.state.doc;
    expect(key(view, "/", true)).toBe(false);
    expect(menu(view)).toBeNull();
    expect(view.state.doc).toBe(doc);
  });
});

for (const opening of ["button", "key"] as const) {
  test(`R7: in the menu opened by ${opening}, a letter starts the query and a space is text`, async () => {
    await withMarksEditor(LINE, ({ handle, view }) => {
      readyLine(view, handle);
      open(view, opening);
      typeText(view, "h");
      expect(view.state.doc.child(1).textContent).toBe("/h");
      expect(labels(view)).toEqual(["Heading 1", "Heading 2", "Heading 3"]);
      expect(key(view, "Escape")).toBe(true);
      expect(view.state.doc.child(1).textContent).toBe("/h");
      const end = endOfParagraph(view.state.doc, 1);
      view.dispatch(view.state.tr.delete(end - 2, end));
      expect(view.state.doc.child(1).childCount).toBe(0);
      open(view, opening);
      typeText(view, " ");
      expect(menu(view)).toBeNull();
      expect(view.state.doc.child(1).textContent).toBe(" ");
    });
  });
}

test("R7: a digit typed into the menu the plus opened stays a digit and closes the menu", async () => {
  await withMarksEditor(LINE, ({ handle, view }) => {
    readyLine(view, handle);
    open(view, "button");
    typeText(view, "1");
    expect(menu(view)).toBeNull();
    expect(view.state.doc.child(1).textContent).toBe("1");
  });
});

const INSERT_BLOCKS: readonly InsertBlock[] = [
  "bullet-list",
  "numbered-list",
  "task-list",
  "heading-1",
  "heading-2",
  "heading-3",
  "quote",
  "code-block",
  "divider",
];

/**
 * A context whose command manager holds the commonmark preset's own commands for `schema`, as an
 * editor's does: each command plugin runs against it once, and keeps the `run` an editor gave it.
 */
async function presetCommands(schema: Schema): Promise<Ctx> {
  const ctx = new Ctx(new Container(), new Clock());
  const manager = new CommandManager();
  manager.setCtx(ctx);
  ctx.inject(schemaCtx, schema).inject(commandsCtx, manager).record(CommandsReady);
  const commands = [
    wrapInBulletListCommand,
    wrapInOrderedListCommand,
    wrapInBlockquoteCommand,
    wrapInHeadingCommand,
    createCodeBlockCommand,
  ];
  const runs = commands.map(({ run }) => run);
  // Each plugin waits for the timer before it registers its command, and the timer's `done`
  // reaches only a wait that has started, so every plugin starts before it.
  const registered = commands.map((command) => command(ctx)());
  ctx.done(CommandsReady);
  await Promise.all(registered);
  for (const [index, command] of commands.entries()) Object.assign(command, { run: runs[index] });
  return ctx;
}

for (const [where, markdown] of [
  ["a paragraph", LINE],
  ["a table cell", "Before\n\n| H |\n| --- |\n| Blank |\n| Other |"],
  ["a list item", "Before\n\n- Blank\n\nAfter"],
  ["a quote", "Before\n\n> Blank\n\nAfter"],
] as const) {
  test(`R7: in ${where}, insertBlockFits answers as insertBlockTransaction does for each block`, async () => {
    await withMarksEditor(markdown, async ({ view }) => {
      let blank = -1;
      view.state.doc.descendants((node, pos) => {
        if (node.isText && node.text === "Blank") blank = pos;
      });
      expect(blank).toBeGreaterThan(0);
      emptyLine(view, blank);
      const ctx = await presetCommands(view.state.schema);
      const empty = view.state;
      const query = empty.apply(empty.tr.insertText("/q"));
      const fits: InsertBlock[] = [];
      for (const state of [empty, query]) {
        for (const block of INSERT_BLOCKS) {
          const fit = insertBlockFits(ctx, state, block);
          expect(fit).toBe(insertBlockTransaction(ctx, state, block) !== undefined);
          if (state === empty && fit) fits.push(block);
        }
      }
      // The four places tell the answers apart: a line of the document or a quote takes every
      // block, and a cell or a list item's first line takes none.
      const everyBlock = where === "a paragraph" || where === "a quote";
      expect(fits).toEqual(everyBlock ? [...INSERT_BLOCKS] : []);
    });
  });
}

function linkBox(): { form: HTMLFormElement; input: HTMLInputElement } {
  const form = document.querySelector<HTMLFormElement>(".proof-link-box");
  const input = form?.querySelector("input");
  if (!form || !input) throw new Error("the link address box is not open");
  return { form, input };
}

function submit(form: HTMLFormElement): void {
  form.dispatchEvent(new window.Event("submit", { bubbles: true, cancelable: true }));
}

const ADDRESS = "https://example.com/page";
const TYPIST = "human:alice";
const OTHER_AUTHOR = "human:bob";

for (const opening of OPENINGS) {
  for (const how of PICKS) {
    test(`R7/R8: Link from the menu opened by ${opening}, picked by ${how}, opens the address box, and its link is one undo step`, async () => {
      await withMarksEditor(
        LINE,
        ({ depths, handle, view }) => {
          readyLine(view, handle);
          open(view, opening);
          pick(view, "Link", how);
          const { form, input } = linkBox();
          expect(form.getAttribute("role")).toBe("dialog");
          expect(form.getAttribute("aria-label")).toBe("Link address");
          expect(document.activeElement).toBe(input);
          expect(input.value).toBe("");
          // The menu's query is gone: the box writes on the empty line.
          expect(view.state.doc.child(1).childCount).toBe(0);
          const before = view.state.doc;
          const depth = depths().yjs;
          input.value = ADDRESS;
          submit(form);
          expect(document.querySelector(".proof-link-box")).toBeNull();
          expect(view.hasFocus()).toBe(true);
          const line = view.state.doc.child(1);
          expect(line.type.name).toBe("paragraph");
          expect(line.textContent).toBe(ADDRESS);
          expect(line.childCount).toBe(1);
          // The address is the typist's, as typed text is.
          const marks = line.child(0).marks;
          expect(marks.map((mark) => [mark.type.name, mark.attrs.href ?? mark.attrs.by])).toEqual([
            ["link", ADDRESS],
            ["proofAuthored", TYPIST],
          ]);
          expect(view.state.selection.empty).toBe(true);
          expect(view.state.selection.$head.parentOffset).toBe(ADDRESS.length);
          expect(view.state.selection.$head.parent).toBe(line);
          expect(depths().yjs).toBe(depth + 1);
          typeText(view, "!");
          expect(view.state.doc.child(1).lastChild?.text).toBe("!");
          const after = view.state.doc.child(1).lastChild?.marks.map((mark) => mark.type.name);
          expect(after).not.toContain("link");
          undo(view);
          undo(view);
          expect(tree(view.state.doc)).toEqual(tree(before));
        },
        { undo: "shared" }
      );
    });
  }
}

test("R7: Escape closes the address box, returns the focus and writes nothing", async () => {
  await withMarksEditor(LINE, ({ handle, view }) => {
    readyLine(view, handle);
    open(view, "button");
    pick(view, "Link", "pointer");
    const { input } = linkBox();
    input.value = ADDRESS;
    const doc = view.state.doc;
    input.dispatchEvent(
      new window.KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })
    );
    expect(document.querySelector(".proof-link-box")).toBeNull();
    expect(view.hasFocus()).toBe(true);
    expect(view.state.doc).toBe(doc);
    expect(view.state.doc.child(1).childCount).toBe(0);
  });
});

test("R7: the address box refuses an address no link may hold and keeps the line", async () => {
  await withMarksEditor(LINE, ({ handle, view }) => {
    readyLine(view, handle);
    open(view, "slash");
    pick(view, "Link", "filter");
    const { form, input } = linkBox();
    const doc = view.state.doc;
    input.value = "javascript:alert(1)";
    submit(form);
    expect(document.querySelector(".proof-link-box")).toBe(form);
    expect(input.validationMessage).toBe("Enter a valid link address.");
    expect(view.state.doc).toBe(doc);
  });
});

test("R8: the menu's link reaches another reader", async () => {
  await withTwoEditors(
    LINE,
    ({ alice, aliceHandle, bob, sync }) => {
      emptyLine(alice);
      sync();
      alice.focus();
      aliceHandle.setInsertHost(HOST);
      open(alice, "slash");
      pick(alice, "Link", "filter");
      const { form, input } = linkBox();
      input.value = ADDRESS;
      submit(form);
      sync();
      const linked = bob.state.doc.child(1);
      expect(linked.textContent).toBe(ADDRESS);
      expect(linked.child(0).marks.map((mark) => mark.attrs.href)).toEqual([ADDRESS]);
    },
    { undo: "shared" }
  );
});

/** The text of each run that links to `ADDRESS`. */
function linkedRuns(doc: ProseMirrorNode): string[] {
  const runs: string[] = [];
  doc.descendants((node) => {
    const linked = node.marks.some(
      (mark) => mark.type.name === "link" && mark.attrs.href === ADDRESS
    );
    if (node.isText && linked) runs.push(node.text ?? "");
  });
  return runs;
}

type PeerEdit = "before" | "after" | "both sides" | "range";

/** Another reader's change while the box is open: words before the box's line, words after it,
 *  both in one transaction, or the range's own text (for a caret, its empty line). */
function peerEdit(bob: EditorView, edit: PeerEdit): void {
  const { doc } = bob.state;
  const tr = bob.state.tr;
  if (edit === "range") {
    const at = doc.child(0).nodeSize;
    const line = doc.child(1);
    if (line.content.size === 0) tr.delete(at, at + line.nodeSize);
    else tr.delete(at + 1, at + 1 + line.content.size);
  } else {
    if (edit !== "before") tr.insertText(" peer", doc.content.size - 1);
    if (edit !== "after") tr.insertText("Peer ", 1);
  }
  bob.dispatch(tr);
}

for (const path of ["selected text", "empty line"] as const) {
  for (const edit of ["before", "after", "both sides", "range"] as const) {
    const outcome =
      edit === "range"
        ? "change to the range's own text closes it"
        : `change ${edit === "both sides" ? "on both sides of" : edit} the range keeps it, its address and its place`;
    test(`R7: in the address box over ${path}, another reader's ${outcome}`, async () => {
      await withTwoEditors(
        LINE,
        ({ alice, aliceHandle, bob, sync }) => {
          if (path === "empty line") emptyLine(alice);
          sync();
          alice.focus();
          aliceHandle.setInsertHost(HOST);
          if (path === "empty line") {
            open(alice, "button");
            pick(alice, "Link", "pointer");
          } else {
            const start = alice.state.doc.child(0).nodeSize + 1;
            expect(openLinkBox(alice, { from: start, to: start + "Blank".length })).toBe(true);
          }
          const { form, input } = linkBox();
          input.value = ADDRESS;
          peerEdit(bob, edit);
          sync();
          if (edit === "range") {
            expect(form.isConnected).toBe(false);
            submit(form);
            expect(linkedRuns(alice.state.doc)).toEqual([]);
            return;
          }
          expect(form.isConnected).toBe(true);
          expect(document.activeElement).toBe(input);
          expect(input.value).toBe(ADDRESS);
          submit(form);
          expect(form.isConnected).toBe(false);
          expect(linkedRuns(alice.state.doc)).toEqual([path === "empty line" ? ADDRESS : "Blank"]);
          const { doc } = alice.state;
          expect(doc.child(0).textContent).toBe(edit === "after" ? "Before" : "Peer Before");
          expect(doc.child(2).textContent).toBe(edit === "before" ? "After" : "After peer");
          sync();
          expect(linkedRuns(bob.state.doc)).toEqual(linkedRuns(doc));
        },
        { undo: "shared" }
      );
    });
  }
}

/** The text of the document's block `index` in runs, each with the author its `proofAuthored`
 *  mark names, or null where no authorship mark covers it. */
function authorship(doc: ProseMirrorNode, index: number): [string, string | null][] {
  const runs: [string, string | null][] = [];
  doc.child(index).forEach((child) => {
    const mark = child.marks.find((each) => each.type.name === "proofAuthored");
    const by = (mark?.attrs.by as string | undefined) ?? null;
    const last = runs.at(-1);
    if (last !== undefined && last[1] === by) last[0] += child.text ?? "";
    else runs.push([child.text ?? "", by]);
  });
  return runs;
}

for (const proofMarks of [true, false]) {
  test(`R8: the address the box puts in at a caret is ${proofMarks ? "the typist's, as typed text is," : "nobody's"} in the editor and in the shared document, with authorship marks ${proofMarks ? "on" : "off"}`, async () => {
    await withMarksEditor(
      LINE,
      ({ handle, view, ydoc }) => {
        readyLine(view, handle);
        open(view, "button");
        pick(view, "Link", "pointer");
        const { form, input } = linkBox();
        input.value = ADDRESS;
        submit(form);
        // The shared Yjs document is where Dispatch stores authorship.
        const fragment = ydoc.getXmlFragment("prosemirror");
        const stored = yXmlFragmentToProseMirrorRootNode(fragment, view.state.schema);
        for (const doc of [view.state.doc, stored]) {
          expect(linkedRuns(doc)).toEqual([ADDRESS]);
          expect(authorship(doc, 1)).toEqual([[ADDRESS, proofMarks ? TYPIST : null]]);
        }
      },
      { proofMarks }
    );
  });
}

test("R8: a link the box puts on selected text keeps the text's author, in the editor and in the shared document", async () => {
  const seed = `Before\n\n<span data-proof="authored" data-by="${OTHER_AUTHOR}">Blank</span>\n\nAfter`;
  await withMarksEditor(seed, ({ view, ydoc }) => {
    expect(authorship(view.state.doc, 1)).toEqual([["Blank", OTHER_AUTHOR]]);
    view.focus();
    const start = view.state.doc.child(0).nodeSize + 1;
    expect(openLinkBox(view, { from: start, to: start + "Blank".length })).toBe(true);
    const { form, input } = linkBox();
    input.value = ADDRESS;
    submit(form);
    const fragment = ydoc.getXmlFragment("prosemirror");
    const stored = yXmlFragmentToProseMirrorRootNode(fragment, view.state.schema);
    for (const doc of [view.state.doc, stored]) {
      expect(linkedRuns(doc)).toEqual(["Blank"]);
      expect(authorship(doc, 1)).toEqual([["Blank", OTHER_AUTHOR]]);
    }
  });
});

test("R7: an editor whose schema may not create a link yet offers no Link", async () => {
  const blockSchema: BlockSchema = {
    ...structuredClone(serverBlockSchema),
    marks: [
      ...(serverBlockSchema.marks ?? []).filter((mark) => mark.name !== "link"),
      { name: "link", since: 1, creatable_since: serverBlockSchema.version + 1 },
    ],
  };
  await withMarksEditor(
    LINE,
    ({ handle, view }) => {
      readyLine(view, handle);
      typeText(view, "/");
      expect(labels(view)).toEqual(INSERT_ITEMS.filter((label) => label !== "Link"));
    },
    { blockSchema }
  );
});

/** A manifest under which the editor reads a list item but may not make one yet, so it may make
 *  no task: typing a task's box makes none (`taskFromBox`). */
const STAGED_LIST_ITEMS: BlockSchema = {
  ...structuredClone(serverBlockSchema),
  nodes: [
    ...(serverBlockSchema.nodes ?? []).filter((node) => node.name !== "list_item"),
    { name: "list_item", since: 1, creatable_since: serverBlockSchema.version + 1 },
  ],
};

const STAGED_LIST_ITEMS_OFFERED = INSERT_ITEMS.filter((label) => label !== "Task list");

test("R8: an editor whose schema stages list items offers no Task list, and a forced pick of it writes nothing", async () => {
  await withMarksEditor(
    LINE,
    async ({ handle, view, ydoc }) => {
      readyLine(view, handle);
      open(view, "button", STAGED_LIST_ITEMS_OFFERED);
      const ctx = await presetCommands(view.state.schema);
      const doc = view.state.doc;
      const before = Y.encodeStateAsUpdate(ydoc);
      expect(insertBlockFits(ctx, view.state, "task-list")).toBe(false);
      // What the menu's pick of Task list runs.
      expect(run(view, insertBlockTransaction(ctx, view.state, "task-list"))).toBe(false);
      expect(view.state.doc).toBe(doc);
      expect(Y.encodeStateAsUpdate(ydoc)).toEqual(before);
    },
    { blockSchema: STAGED_LIST_ITEMS }
  );
});

for (const block of BLOCKS.filter(({ label }) => label !== "Task list")) {
  test(`R8: in an editor whose schema stages list items, ${block.label} from the menu stores what typing ${JSON.stringify(block.typed)} there stores`, async () => {
    const typed = await typedAt(LINE, block.typed, STAGED_LIST_ITEMS);
    await withMarksEditor(
      LINE,
      ({ handle, view }) => {
        readyLine(view, handle);
        open(view, "button", STAGED_LIST_ITEMS_OFFERED);
        pick(view, block.label, "pointer");
        expect(block.caretIn(view.state.selection.$head)).toBe(true);
        expect(view.state.selection.toJSON()).toEqual(typed.selection);
        expect(handle.getMarkdown()).toBe(typed.markdown);
        expect(tree(view.state.doc)).toEqual(typed.tree);
      },
      { blockSchema: STAGED_LIST_ITEMS }
    );
  });
}
