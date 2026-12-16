// Controls of the classes that hold a kept key to the editor's own document and judge what the
// box's own code did besides its text: each row breaks one rule and keeps a correct case beside
// it. Run from <root>/packages/proof-editor:
//   bun <tool>/fixtures-oracle.ts <root> [--only <regex>]
import { strict as assert } from "node:assert";
import { dirname, join } from "node:path";
import { itemPlaces, type MdNode } from "./cases.ts";
import { loadEditor, loadHelper, type Helper } from "./editor.ts";
import { asTasks, blocksAsTasks, listBlocks, listItems } from "./items.ts";
import {
  BOX_THREW,
  classify,
  FAILING,
  HELD_EDITOR_MOVED,
  HELD_NO_OP,
  HELD_UNWITNESSED,
  judgedClass,
  NATIVE_EDIT_BREACH,
  NO_OP_CHANGED,
  type HeldKey,
  type ReadBackWitness,
} from "./named.ts";
import { plainMoveAt, readBackRefusalAt } from "./noop.ts";
import { openTyping, textareaKey, type BoxConduct, type TypingHelper } from "./typing.ts";

const [root, flag, pattern] = process.argv.slice(2);
if (root === undefined || (flag !== undefined && (flag !== "--only" || pattern === undefined)) || process.argv.length > 5)
  throw new Error("usage: bun fixtures-oracle.ts <root> [--only <regex>]");
const only = pattern === undefined ? undefined : new RegExp(pattern);
const tests = join(root, "packages/dispatch/web/src/__tests__");
// The checkout selected at run time supplies the parser and its own dependencies.
const parser = Bun.resolveSync("mdast-util-from-markdown", tests);
const { fromMarkdown } = await import(parser);
const { gfm } = await import(Bun.resolveSync("micromark-extension-gfm", tests));
const { gfmFromMarkdown } = await import(Bun.resolveSync("mdast-util-gfm", tests));
const { decodeNamedCharacterReference } = await import(Bun.resolveSync("decode-named-character-reference", dirname(parser)));
const parse = (text: string): MdNode => fromMarkdown(text, { extensions: [gfm()], mdastExtensions: [gfmFromMarkdown()] });
const read = (text: string) => asTasks(listItems(text, parse(text)));
const blocks = (text: string) => blocksAsTasks(listBlocks(text, parse(text)));
const happyDom = Bun.resolveSync("happy-dom", join(root, "packages/proof-editor"));
const helper = await loadHelper(root);
const input = "- Alpha\n- Bravo";
const moved = "- Alpha\n  - Bravo";
const changed = "- Alpha\n- BZedvo";

function heldClass(held: HeldKey, markdown = moved): string {
  const items = read(markdown);
  const ownBlocks = blocks(markdown);
  const classified = classify({
    afterTyping: false,
    atKey: undefined,
    beforeKey: input,
    beforeTyping: undefined,
    docItems: items,
    key: "Tab",
    keyCaret: undefined,
    leaves: () => [],
    noOp: held,
    parse,
    read,
    readBlocks: blocks,
    scope: "caret",
    shape: "oracle",
    textareaBlocks: blocks(input),
    textareaItems: read(input),
    textareaText: input,
    typedAt: undefined,
  }, { blocks: ownBlocks, document: { blocks: ownBlocks, items }, items, markdown }, true, true);
  return judgedClass(classified, undefined, held);
}

async function keyWith(handle: NonNullable<TypingHelper["textareaListKey"]>, plan: Helper = helper) {
  const stub = {
    ...plan,
    listTabEdit: () => ({ start: 11, end: 13, replacement: "Zed", map: (at: number) => at }),
    textareaListKey: handle,
  };
  const typing = await openTyping(happyDom, stub);
  try {
    return textareaKey(stub, typing, input, "Tab", 11, undefined);
  } finally {
    await typing.close();
  }
}

async function typedWith(stub: TypingHelper, words = "Zed") {
  const typing = await openTyping(happyDom, stub);
  try {
    return typing.type(input, 11, words);
  } finally {
    await typing.close();
  }
}

function rejected(conduct: BoxConduct, expected: string): string {
  const verdict = judgedClass("same", conduct, undefined);
  assert.equal(verdict, expected);
  assert.equal(FAILING.includes(verdict), true);
  return verdict;
}

let rows = 0;
async function row(name: string, run: () => Promise<unknown> | unknown) {
  if (only !== undefined && !only.test(name)) return;
  const result = await run();
  rows++;
  console.log(`PASS ${name}: ${JSON.stringify(result)}`);
}

await row("O1-held-editor", async () => {
  const { editor } = await loadEditor(root);
  let editorChanged = false;
  await editor.open(input, ({ view }) => {
    const before = JSON.stringify(view.state.doc.toJSON());
    editor.select(view, 12, 12);
    editor.pressKey(view, "Tab");
    editorChanged = JSON.stringify(view.state.doc.toJSON()) !== before;
  });
  assert.equal(editorChanged, true);
  const held: HeldKey = { editorChanged, kept: true, kind: "first-item", witness: undefined };
  assert.equal(heldClass(held), HELD_EDITOR_MOVED);
  assert.equal(heldClass({ ...held, kind: "first-level" }), HELD_EDITOR_MOVED);
  assert.equal(FAILING.includes(heldClass(held)), true);
  assert.equal(heldClass({ ...held, editorChanged: false }), HELD_NO_OP);
  assert.equal(heldClass({ ...held, kept: false }), NO_OP_CHANGED);
  return [heldClass(held), HELD_NO_OP];
});

await row("O2-refusal-witness", () => {
  const text = "- a\n-\n\n  para\n    - x";
  const places = itemPlaces(text, parse(text), (name) => decodeNamedCharacterReference(name) !== false);
  const spec = { from: { item: 1, name: "line-end" as const }, key: "Tab" as const, scope: "caret" as const };
  const refusal = readBackRefusalAt(text, parse, places, spec);
  assert.ok(refusal !== undefined);
  const witness: ReadBackWitness = { ...refusal, input: text, plainMove: plainMoveAt(text, parse, places, spec) };
  const held: HeldKey = { editorChanged: true, kept: true, kind: "read-back-refusal", witness };
  assert.equal(heldClass(held), HELD_NO_OP);
  for (const broken of [undefined, { ...witness, unit: "" }, { ...witness, expected: witness.actual }, { ...witness, plainMove: text }]) {
    assert.equal(heldClass({ ...held, witness: broken }), HELD_UNWITNESSED);
    assert.equal(FAILING.includes(heldClass({ ...held, witness: broken })), true);
  }
  assert.equal(heldClass({ ...held, editorChanged: false, witness: undefined }), HELD_NO_OP);
  return [HELD_UNWITNESSED, HELD_NO_OP, witness.reason, witness.unit];
});

await row("O3-key-throw", async () => {
  const press = await keyWith(() => { throw new Error("oracle key threw"); });
  assert.ok(press.errors?.some((error) => error.includes("oracle key threw")));
  rejected(press, BOX_THREW);
  const throwingHelper = { ...helper, listTabEdit: () => { throw new Error("oracle helper threw"); } };
  const typing = await openTyping(happyDom, throwingHelper);
  try {
    const planned = textareaKey(throwingHelper, typing, input, "Tab", 11, undefined);
    assert.ok(planned.errors?.some((error) => error.includes("oracle helper threw")));
    rejected(planned, BOX_THREW);
  } finally {
    await typing.close();
  }
  const correct = await keyWith((_event, field) => {
    field.setSelectionRange(11, 13);
    return field.ownerDocument.execCommand("insertText", false, "Zed");
  });
  assert.equal(judgedClass("same", correct, undefined), "same");
  return [BOX_THREW, "same"];
});

await row("O4-listener-throw", async () => {
  const paths = await typedWith({
    listenListTyping: (field) => {
      const listener = (event: Event) => {
        if ((event as InputEvent).data === " Zed") throw new Error("oracle word shape threw");
      };
      field.addEventListener("beforeinput", listener);
      return () => field.removeEventListener("beforeinput", listener);
    },
  }, " Zed");
  const path = paths.find((each) => each.path === "insert-text")!;
  assert.equal(path.text, "- Alpha\n- B Zedravo");
  assert.ok(path.errors?.some((error) => error.includes("oracle word shape threw")));
  rejected(path, BOX_THREW);
  const correct = await typedWith({});
  assert.ok(correct.every((each) => judgedClass("same", each, undefined) === "same"));
  return { class: BOX_THREW, text: path.text, path: path.path, correct: "same" };
});

await row("O5-two-commands", async () => {
  const press = await keyWith((_event, field) => {
    field.setSelectionRange(11, 13);
    field.ownerDocument.execCommand("insertText", false, "Z");
    field.ownerDocument.execCommand("insertText", false, "ed");
    return true;
  });
  assert.equal(press.text, changed);
  assert.equal(press.commands?.length, 2);
  assert.ok(press.breaches?.some((breach) => breach.includes("2 native commands")));
  return rejected(press, NATIVE_EDIT_BREACH);
});

for (const [name, end] of [["O6-wide-span", 14], ["O7-narrow-span", 12]] as const) {
  await row(name, async () => {
    const press = await keyWith((_event, field) => {
      field.setSelectionRange(11, end);
      field.ownerDocument.execCommand("insertText", false, "Zed");
      field.value = changed;
      return true;
    });
    assert.equal(press.text, changed);
    assert.equal(press.commands?.[0]?.end, end);
    assert.ok(press.breaches?.some((breach) => breach.includes(`over 11..${end}`)));
    return rejected(press, NATIVE_EDIT_BREACH);
  });
}

await row("O8-native-boundaries", async () => {
  rejected(await keyWith((_event, field) => { field.value = changed; return true; }), NATIVE_EDIT_BREACH);
  const typing = await openTyping(happyDom, helper);
  try {
    const movedKey = textareaKey(helper, typing, input, "Tab", 11, undefined);
    assert.equal(movedKey.text, moved);
    assert.equal(movedKey.commands?.length, 1);
    assert.equal(judgedClass("same", movedKey, undefined), "same");
    const held = textareaKey(helper, typing, input, "Tab", 2, undefined);
    assert.equal(held.text, input);
    assert.equal(held.commands, undefined);
    assert.equal(judgedClass(HELD_NO_OP, held, { editorChanged: false, kept: true, kind: "first-item", witness: undefined }), HELD_NO_OP);
    const ordinary = typing.type(input, 11, "Zed");
    assert.ok(ordinary.every((path) => path.commands === undefined && path.breaches === undefined && path.errors === undefined));
    const rewritten = typing.type("- Alpha\n- - Bravo", 10, "Zed");
    assert.ok(rewritten.every((path) => path.commands?.length === 1 && path.breaches === undefined && path.errors === undefined));
    return ["same", HELD_NO_OP, "plain input: no box command", "rewrite: one box command per path"];
  } finally {
    await typing.close();
  }
});

await row("O9-rewrite-two-commands", async () => {
  const rewrite = (twice: boolean): TypingHelper => ({
    listenListTyping: (field) => {
      const listener = (event: Event) => {
        field.setSelectionRange(11, 13);
        field.ownerDocument.execCommand("insertText", false, twice ? "Z" : "Zed");
        if (twice) field.ownerDocument.execCommand("insertText", false, "ed");
        event.preventDefault();
      };
      field.addEventListener("beforeinput", listener);
      return () => field.removeEventListener("beforeinput", listener);
    },
  });
  const broken = (await typedWith(rewrite(true))).find((path) => path.path === "insert-text")!;
  assert.equal(broken.text, changed);
  rejected(broken, NATIVE_EDIT_BREACH);
  const correct = (await typedWith(rewrite(false))).find((path) => path.path === "insert-text")!;
  assert.equal(correct.text, changed);
  assert.equal(judgedClass("same", correct, undefined), "same");
  return [NATIVE_EDIT_BREACH, "same"];
});

await row("O10-unchanged-command", async () => {
  const typing = await openTyping(happyDom, {
    textareaListKey: (_event, field) => field.ownerDocument.execCommand("insertText", false, ""),
  });
  try {
    const press = typing.press(input, 11, 11, "Tab")!;
    assert.equal(press.text, input);
    assert.equal(press.commands.length, 1);
    return rejected(press, NATIVE_EDIT_BREACH);
  } finally {
    await typing.close();
  }
});

assert.ok(rows > 0, "no oracle control matched --only");
console.log(`oracle fixtures: ${rows} rows passed`);
