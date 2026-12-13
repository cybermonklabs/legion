// The bounded controls of the plan v157 ledger, run before any full comparison:
//
//   bun preflight.ts <root> <contracts.json> [<helpers dir>]
//
// <root> is a checkout whose pinned parser every control reads with. <contracts.json> is the
// reviewer's contract file (`reviewer-item37-fixtures.json`). The application rows run the
// newline and Tab helpers in <helpers dir>, by default the checkout's own; the model rows run
// this directory's modules. Each ledger row prints `CONTROL <id> hold` or `CONTROL <id> fail`
// with the failing cases, and the run exits 1 when any row fails.
import { createHash } from "node:crypto";
import { dirname, resolve } from "node:path";
import { definitionsOf, linkSplitAlike, listBlocks, listItems, markdownLeaves, asTasks, blocksAsTasks } from "./items.ts";
import { classify } from "./named.ts";
import { itemPlaces, offsetOf, planSet, type ItemPlaces } from "./cases.ts";
import { noOpOf, plainMoveAt, plainNewlineAt, readBackRefusalAt } from "./noop.ts";

const [root, contractsFile, helpersArg] = process.argv.slice(2);
if (root === undefined || contractsFile === undefined) throw new Error("usage: bun preflight.ts <root> <contracts.json> [<helpers dir>]");
const tests = `${root}/packages/dispatch/web/src/__tests__`;
const parserPath = Bun.resolveSync("mdast-util-from-markdown", tests);
const { fromMarkdown } = await import(parserPath);
const { gfm } = await import(Bun.resolveSync("micromark-extension-gfm", tests));
const { gfmFromMarkdown } = await import(Bun.resolveSync("mdast-util-gfm", tests));
const { decodeNamedCharacterReference } = await import(Bun.resolveSync("decode-named-character-reference", dirname(parserPath)));
const helpers = resolve(helpersArg ?? `${root}/packages/dispatch/web/src/features/conversation`);
const newline = await import(`${helpers}/textarea-list-newline.ts`);
const tab = await import(`${helpers}/textarea-list-tab.ts`);
const typing = await import(`${helpers}/textarea-list-typing.ts`);

type Node = { type: string; value?: string; url?: string; children?: Node[] };
const parse = (text: string): Node => fromMarkdown(text, { extensions: [gfm()], mdastExtensions: [gfmFromMarkdown()] });
const read = (text: string) => asTasks(listItems(text, parse(text) as never));
const readBlocks = (text: string) => blocksAsTasks(listBlocks(text, parse(text) as never));
const isReference = (name: string) => decodeNamedCharacterReference(name) !== false;
const placesOf = (text: string): ItemPlaces[] => itemPlaces(text, parse(text) as never, isReference);
const leaves = (text: string) => {
  const tree = parse(text);
  const definitions = definitionsOf(tree as never);
  const out: unknown[] = [];
  const visit = (node: Node) => {
    if (node.type === "listItem") {
      const first = node.children?.[0];
      out.push(first?.type === "paragraph" ? markdownLeaves(text, (first.children ?? []) as never, definitions) : []);
    }
    for (const child of node.children ?? []) visit(child);
  };
  visit(tree);
  return out;
};
const words = (node: Node): string => node.value ?? (node.children ?? []).map(words).join("");
/** Each list item as [words of its first paragraph or "", depth], in document order. */
const itemDepths = (text: string): [string, number][] => {
  const out: [string, number][] = [];
  const visit = (node: Node, depth: number) => {
    const inner = depth + (node.type === "listItem" ? 1 : 0);
    if (node.type === "listItem") out.push([node.children?.[0]?.type === "paragraph" ? words(node.children[0]) : "", inner]);
    for (const child of node.children ?? []) visit(child, inner);
  };
  visit(parse(text), 0);
  return out;
};
const nodesOf = (text: string, type: string): Node[] => {
  const out: Node[] = [];
  const visit = (node: Node) => {
    if (node.type === type) out.push(node);
    for (const child of node.children ?? []) visit(child);
  };
  visit(parse(text));
  return out;
};
/** The first paragraph's words of the list item nearest above the paragraph `target`. */
const holderOf = (text: string, target: string): string | null | undefined => {
  const find = (node: Node, holder: string | null): string | null | undefined => {
    if (node.type === "paragraph" && words(node) === target) return holder;
    const next = node.type === "listItem" ? (node.children?.[0]?.type === "paragraph" ? words(node.children[0]) : "") : holder;
    for (const child of node.children ?? []) {
      const found = find(child, next);
      if (found !== undefined) return found;
    }
    return undefined;
  };
  return find(parse(text), null);
};

const failures: string[] = [];
function row(id: string, failed: string[]) {
  console.log(`CONTROL ${id} ${failed.length === 0 ? "hold" : "fail"}${failed.length === 0 ? "" : ` ${JSON.stringify(failed)}`}`);
  if (failed.length > 0) failures.push(id);
}

// Application rows: the reviewer's contracts, each judged by its own `expect`.
type Contract = { id: string; key: "nl" | "tab" | "stab"; text: string; caret?: number | null; selection?: [number, number] | null; expect: string; expectCaret?: number | null; expectItems?: [string, number][] | null; typedItems?: [string, number][] | null };
const contracts = JSON.parse(await Bun.file(contractsFile).text()) as Contract[];
const contractIds = contracts.map(({ id }) => id);
if (
  createHash("sha256").update(JSON.stringify(contractIds)).digest("hex") !==
  "93fa79402eeca15ea9402b4bc0c1bf42e6dc700f9cee2dae69f16fba0cd770ab"
) {
  throw new Error("the contract file must contain the reviewed 240 v43 IDs in their reviewed order");
}
function judge(contract: Contract): string | undefined {
  const { key, text } = contract;
  const [from, to] = contract.selection ?? [contract.caret!, contract.caret!];
  let after = text;
  let marks = from === to ? [from] : [from, to];
  let outcome: "edit" | "no edit" | "browser's own" = "edit";
  if (key === "nl") {
    const edit = newline.listNewlineEdit(text, from);
    if (edit === undefined) {
      outcome = "browser's own";
      after = `${text.slice(0, from)}\n${text.slice(from)}`;
      marks = [from + 1];
    } else {
      marks = [edit.caret];
      if (edit.start === edit.end && edit.text === "") outcome = "no edit";
      else after = text.slice(0, edit.start) + edit.text + text.slice(edit.end);
    }
  } else {
    const outdent = key === "stab";
    const edit = from === to ? tab.listTabEdit(text, from, outdent) : tab.listSelectionTabEdit(text, from, to, outdent);
    if (edit === undefined) outcome = "browser's own";
    else {
      marks = marks.map((at) => edit.map(at));
      if (edit.start === edit.end && edit.replacement === "") outcome = "no edit";
      else after = text.slice(0, edit.start) + edit.replacement + text.slice(edit.end);
    }
  }
  const { expect } = contract;
  if (expect.startsWith("kid stays")) {
    const depth = (markdown: string) => {
      const found = (node: Node, inner: number): number | null => {
        if (node.type === "paragraph" && words(node) === "kid") return inner;
        for (const child of node.children ?? []) {
          const at = found(child, inner + (node.type === "listItem" ? 1 : 0));
          if (at !== null) return at;
        }
        return null;
      };
      return found(parse(markdown), 0);
    };
    return outcome === "edit" && depth(after) === depth(text) ? undefined : `${outcome} ${JSON.stringify(after)}`;
  }
  if (expect.startsWith("no fenced code block")) {
    const plain = itemDepths(after).length === 2 ? listTextWords(after) : [];
    const ok = outcome === "edit" && nodesOf(after, "code").length === 0 && nodesOf(after, "inlineCode").length === 2 && JSON.stringify(plain) === JSON.stringify(["a", "z"]);
    return ok ? undefined : `${outcome} ${JSON.stringify(after)}`;
  }
  if (expect.startsWith("moves; reads expectItems")) {
    const lineStart = text.lastIndexOf("\n", from - 1) + 1;
    const placed = expect.includes("at the end of the text") ? after.length : after.lastIndexOf("b");
    const ok =
      outcome === "edit" &&
      JSON.stringify(itemDepths(after)) === JSON.stringify(contract.expectItems) &&
      marks.length === 1 &&
      marks[0] === placed &&
      after.slice(0, lineStart) === text.slice(0, lineStart);
    return ok ? undefined : `${outcome} ${JSON.stringify(after)} ${JSON.stringify(marks)} ${JSON.stringify(itemDepths(after))}`;
  }
  // An exact contract. An unchanged text needs the key to take it: the browser's own Tab leaves
  // the box, and its own newline writes a line break.
  if (after !== expect) return `${outcome} ${JSON.stringify(after)}`;
  if (expect === text && outcome !== "no edit") return outcome;
  if (expect === text && (marks[0] !== from || marks.at(-1) !== to)) return `caret ${JSON.stringify(marks)}`;
  if (contract.expectCaret != null && (marks.length !== 1 || marks[0] !== contract.expectCaret)) return `caret ${JSON.stringify(marks)}`;
  if (contract.typedItems != null) {
    const at = marks[0];
    const edit = typing.listTypingEdit(after, at, "Zed");
    const typed = edit === undefined
      ? `${after.slice(0, at)}Zed${after.slice(at)}`
      : after.slice(0, edit.start) + edit.text + after.slice(edit.end);
    if (JSON.stringify(itemDepths(typed)) !== JSON.stringify(contract.typedItems))
      return `typedItems ${JSON.stringify(itemDepths(typed))}`;
  }
  return undefined;
}
/** Each list item's text, its inline code left out and trimmed. */
function listTextWords(markdown: string): string[] {
  const text = (node: Node): string => (node.type === "inlineCode" ? "" : node.type === "text" ? node.value ?? "" : (node.children ?? []).map(text).join(""));
  return nodesOf(markdown, "listItem").map((item) => text(item.children?.[0] ?? { type: "none" }).trim());
}

const applicationRows: [string, RegExp][] = [
  ["A1", /^Q-code-/],
  ["A2", /^P-para-/],
  ["A3", /^D-def-/],
  ["A4", /^Q-(nospace|space)-/],
  ["A5", /^(E-code-after-list|E-heading-quote-code|E-code-after-empty-list|K-code-|K-fence-bullet)/],
  ["A6", /^M-pad-/],
  ["A7", /^T-(task-start|new-task|lift-tab)/],
];
const judged = new Map(contracts.map((contract) => [contract.id, judge(contract)]));
for (const [id, pattern] of applicationRows) {
  const ids = contracts.filter((contract) => pattern.test(contract.id)).map((contract) => contract.id);
  if (ids.length === 0) throw new Error(`no contract for ledger row ${id}`);
  row(id, ids.filter((each) => judged.get(each) !== undefined).map((each) => `${each}: ${judged.get(each)}`));
}
row("A-all", [...judged].filter(([, failed]) => failed !== undefined).map(([each, failed]) => `${each}: ${failed}`));

// Equality rows (E1, E2): classify as fixtures.ts calls it.
const classOf = (fixture: Record<string, unknown> & { box: string; editor: string }) => {
  const f = fixture as Record<string, never> & { box: string; editor: string };
  const docItems = f.docItems ?? read(f.editor);
  return classify(
    {
      afterTyping: f.afterTyping ?? false,
      beforeKey: f.beforeKey ?? f.box,
      beforeTyping: f.beforeTyping,
      docItems,
      key: f.key ?? "Enter",
      leaves,
      linkSplit: f.linkSplit,
      noOp: f.noOp,
      parse,
      read,
      readBlocks,
      scope: "caret",
      shape: "fixture",
      textareaBlocks: readBlocks(f.box),
      textareaItems: read(f.box),
      textareaText: f.box,
      typedAt: f.box.includes("Zed") ? f.box.indexOf("Zed") : undefined,
      typing: f.typing,
    } as never,
    { blocks: readBlocks(f.editor), document: { blocks: readBlocks(f.editor), items: docItems }, items: read(f.editor), markdown: f.editor } as never,
    true,
    true
  );
};
const pasteTyping = { path: "paste" as const, pathDiffers: false, words: "Zed\nMore" };
const pasted = (before: string, box: string, editor: string) =>
  classOf({ afterTyping: true, beforeKey: before, beforeTyping: { caret: before.length, text: before }, box, editor, typing: pasteTyping });
const e1: [string, string, string][] = [
  ["valid", pasted("- Alpha\n- ", "- Alpha\n- Zed\n  More", "* Alpha\n* Zed\\\n  More\n"), "typed-syntax"],
  ["typed-word", pasted("- Alpha\n- ", "- Alpha\n- Zed\n  More", "* Alpha\n* Zod\\\n  More\n"), "differs"],
  ["typed-mark", pasted("- Alpha\n- ", "- Alpha\n- Zed\n  More", "* Alpha\n* **Zed**\\\n  More\n"), "differs"],
  ["typed-items", pasted("- Alpha\n- ", "- Alpha\n- Zed\n  More", "* Alpha\n* Zed\n* More\n"), "differs"],
  ["old-hard-break-kept", pasted("- Alpha\\\n  Beta\n- ", "- Alpha\\\n  Beta\n- Zed\n  More", "* Alpha\\\n  Beta\n* Zed\\\n  More\n"), "typed-syntax"],
  ["old-hard-break-lost", pasted("- Alpha\\\n  Beta\n- ", "- Alpha\\\n  Beta\n- Zed\n  More", "* Alpha\n  Beta\n* Zed\\\n  More\n"), "differs"],
  ["double-space", pasted("- Alpha  Beta\n- ", "- Alpha  Beta\n- Zed\n  More", "* Alpha Beta\n* Zed\\\n  More\n"), "typed-syntax"],
  ["tab", pasted("- Alpha\tBeta\n- ", "- Alpha\tBeta\n- Zed\n  More", "* Alpha Beta\n* Zed\\\n  More\n"), "typed-syntax"],
  ["soft-break", pasted("- Alpha\n  Beta\n- ", "- Alpha\n  Beta\n- Zed\n  More", "* Alpha Beta\n* Zed\\\n  More\n"), "typed-syntax"],
  ["other-word", pasted("- Alpha\n- ", "- Alpha\n- Zed\n  More", "* Beta\n* Zed\\\n  More\n"), "differs"],
  ["other-mark", pasted("- **Alpha**\n- ", "- **Alpha**\n- Zed\n  More", "* Alpha\n* Zed\\\n  More\n"), "differs"],
  ["inline-code", pasted("- `x  y`\n- ", "- `x  y`\n- Zed\n  More", "* `x y`\n* Zed\\\n  More\n"), "differs"],
  ["inline-html", pasted('- a <b title="x  y">z</b>\n- ', '- a <b title="x  y">z</b>\n- Zed\n  More', '* a <b title="x y">z</b>\n* Zed\\\n  More\n'), "differs"],
  ["code-block", pasted("```\nAlpha  Beta\n```\n\n- ", "```\nAlpha  Beta\n```\n\n- Zed\n  More", "```\nAlpha Beta\n```\n\n* Zed\\\n  More\n"), "differs"],
  ["html-block", pasted("<pre>Alpha  Beta</pre>\n\n- ", "<pre>Alpha  Beta</pre>\n\n- Zed\n  More", "<pre>Alpha Beta</pre>\n\n* Zed\\\n  More\n"), "differs"],
];
row("E1", e1.filter(([, value, expected]) => value !== expected).map(([name, value, expected]) => `${name}: ${value}, wanted ${expected}`));
const joinedLeft = (other: string) => read(`- [a\\\n](https://x.y)\n- ${other}`);
const joinedDocument = (link: string, other: string) => [[`[a](${link})\\\n`, null, 1, null], ...read(`- ${other}`)];
const e2: [string, boolean, boolean][] = [
  ["kid", linkSplitAlike(joinedLeft("kid"), joinedDocument("https://x.y", "kid") as never), true],
  ["double-space", linkSplitAlike(joinedLeft("Alpha  Beta"), joinedDocument("https://x.y", "Alpha Beta") as never), true],
  ["soft-break", linkSplitAlike(joinedLeft("Alpha\n  Beta"), joinedDocument("https://x.y", "Alpha Beta") as never), true],
  ["other-word", linkSplitAlike(joinedLeft("Alpha  Beta"), joinedDocument("https://x.y", "Alpha Gamma") as never), false],
  ["other-address", linkSplitAlike(joinedLeft("kid"), joinedDocument("https://x.z", "kid") as never), false],
  ["other-mark", linkSplitAlike(joinedLeft("**kid**"), joinedDocument("https://x.y", "kid") as never), false],
  ["hard-break", linkSplitAlike(joinedLeft("Alpha\\\n  Beta"), joinedDocument("https://x.y", "Alpha Beta") as never), false],
  ["inline-code", linkSplitAlike(joinedLeft("`x  y`"), joinedDocument("https://x.y", "`x y`") as never), false],
];
row("E2", e2.filter(([, value, expected]) => value !== expected).map(([name, value]) => `${name}: ${value}`));

// Model rows: the independent model's own move, from the original text and the approved rules.
const specAt = (text: string, caret: number) => {
  const items = placesOf(text);
  const item = items.findLastIndex((each) => each.lineStart <= caret);
  return { items, spec: { from: { item, name: `at-${caret}` }, key: "Enter" as const, scope: "caret" as const } };
};
const planned = planSet(placesOf).plans;
const generated = new Map(planned.map(({ spec }) => [spec.id, spec.text]));
const named = (id: string, item: number, place: string) => {
  const text = generated.get(id);
  if (text === undefined) throw new Error(`no generated text ${id}`);
  const items = placesOf(text);
  return { items, spec: { from: { item, name: place }, key: "Enter" as const, scope: place === "words-start" ? ("mid-line" as const) : ("caret" as const) }, text };
};
/** The model's move for a key it must take, or why it does not take it. */
function modelMove(text: string, items: ItemPlaces[], spec: never): { text: string; caret: number } | string {
  const refusal = readBackRefusalAt(text, parse as never, items, spec);
  if (refusal !== undefined) return `refused ${JSON.stringify(refusal)}`;
  const kind = noOpOf(text, parse as never, items, spec, { before: [], after: [], taken: true } as never);
  if (kind !== undefined) return `no-op ${kind}`;
  const move = plainNewlineAt(text, parse as never, items, spec);
  return move ?? "no move";
}

// A1's model counterpart must refuse the same-line quote without repairing away its code context.
row(
  "A1-model",
  (
    [
      ["same-line", "    code\n- > - b", 15, "    code\n- > - \n  > - b", "empty-item-read-as-words"],
      ["nested", "    code\n- > > - b", 17, "    code\n- > > - \n  > > - b", "empty-item-read-as-words"],
      ["top", "    code\n> - b", 13, "    code\n> - \n> - b", "empty-item-read-as-words"],
      ["earlier-line", "    code\n- >\n  > - b", 19, "    code\n- >\n  > - \n  > - b", undefined],
    ] as const
  ).flatMap(([name, text, caret, expected, reason]) => {
    const { items, spec } = specAt(text, caret);
    const move = plainNewlineAt(text, parse as never, items, spec as never);
    const refusal = readBackRefusalAt(text, parse as never, items, spec as never);
    return move?.text === expected && refusal?.reason === reason
      ? []
      : [`${name}: ${JSON.stringify({ move, refusal })}`];
  })
);

row(
  "H-model",
  ([
    ["H-chain-end", "bullet/dimensions/h-chain/plain", "line-end"],
    ["H-chain-end-num", "mixed/dimensions/h-chain/numbered", "line-end"],
    ["H-chain-end-quote", "bullet/dimensions/h-chain/quoted", "line-end"],
    ["H-chain-end-blank", "bullet/dimensions/h-chain/blank", "line-end"],
    ["H-chain-start", "bullet/dimensions/h-chain/plain", "words-start"],
  ] as const).flatMap(([id, textId, place]) => {
    const contract = contracts.find((each) => each.id === id);
    const text = generated.get(textId);
    if (contract === undefined || text === undefined) return [`${id}: missing contract or generated text`];
    const { items, spec } = named(textId, placesOf(text).length - 1, place);
    if (text !== contract.text || offsetOf(items, spec.from as never) !== contract.caret)
      return [`${id}: generated input or place differs`];
    const move = modelMove(text, items, spec as never);
    if (typeof move === "string") return [`${id}: ${move}`];
    const children = read(move.text).filter(([, parent]) => parent === "Bravo").map(([word]) => word);
    const expected = id === "H-chain-start" ? ["", "Charlie"] : ["Charlie", ""];
    return move.text === contract.expect && move.caret === contract.expectCaret &&
      JSON.stringify(children) === JSON.stringify(expected) ? [] : [`${id}: ${JSON.stringify({ move, children })}`];
  })
);

row(
  "H-lift-model",
  contracts.filter(({ id }) => id.startsWith("H-lift-")).flatMap((contract) => {
    const textId = [...generated].find(([id, text]) => id.includes("/h-chain/") && text === contract.text)?.[0];
    if (textId === undefined) return [`${contract.id}: missing generated text`];
    const { items, spec } = specAt(contract.text, contract.caret!);
    const move = modelMove(contract.text, items, spec as never);
    if (typeof move === "string") return [`${contract.id}: ${move}`];
    const typed = `${move.text.slice(0, move.caret)}Zed${move.text.slice(move.caret)}`;
    return move.text === contract.expect && move.caret === contract.expectCaret &&
      JSON.stringify(itemDepths(typed)) === JSON.stringify(contract.typedItems)
      ? [] : [`${contract.id}: ${JSON.stringify({ move, typedItems: itemDepths(typed) })}`];
  })
);

const rawContextRows = /^(N[12]-|N-chain-num-)/;
row(
  "N-model",
  contracts.filter(({ id }) => rawContextRows.test(id)).flatMap((contract) => {
    const { items, spec } = specAt(contract.text, contract.caret!);
    const move = modelMove(contract.text, items, spec as never);
    if (typeof move === "string") return [`${contract.id}: ${move}`];
    if (move.text !== contract.expect || move.caret !== contract.expectCaret)
      return [`${contract.id}: ${JSON.stringify(move)}`];
    const typed = `${move.text.slice(0, move.caret)}Zed${move.text.slice(move.caret)}`;
    return contract.typedItems == null ||
      JSON.stringify(itemDepths(typed)) === JSON.stringify(contract.typedItems)
      ? [] : [`${contract.id}: typedItems ${JSON.stringify(itemDepths(typed))}`];
  })
);
const typedAt = (move: { text: string; caret: number }) => `${move.text.slice(0, move.caret)}Zed${move.text.slice(move.caret)}`;

const e3: [string, string, number, string][] = [
  ["heading", "- Alpha # Bravo\n- Charlie", 7, "- Alpha\n-  \\# Bravo\n- Charlie"],
  ["break", "- Alpha ---\n- Charlie", 7, "- Alpha\n-  \\---\n- Charlie"],
  ["quote", "- Alpha > Bravo\n- Charlie", 7, "- Alpha\n-  \\> Bravo\n- Charlie"],
  ["backtick-fence", "- Alpha ```js\n- Charlie", 7, "- Alpha\n-  \\```js\n- Charlie"],
  ["tilde-fence", "- Alpha ~~~\n- Charlie", 7, "- Alpha\n-  \\~~~\n- Charlie"],
  ["html", "- Alpha <div>\n- Charlie", 7, "- Alpha\n-  \\<div>\n- Charlie"],
  ["dash", "- Alpha - Bravo\n- Charlie", 7, "- Alpha\n-  \\- Bravo\n- Charlie"],
  ["number", "- Alpha 1. Bravo\n- Charlie", 7, "- Alpha\n-  1\\. Bravo\n- Charlie"],
  ["strong", "- **a # b**", 5, "- **a**\n-  **# b**"],
  ["link", "- [a # b](https://x.y)", 4, "- [a](https://x.y)\n-  [# b](https://x.y)"],
  ["code", "- `a # b`", 4, "- `a`\n- ` # b`"],
  ["emphasis", "- *a > b*", 4, "- *a*\n-  *> b*"],
];
row(
  "E3",
  e3.flatMap(([name, text, caret, expected]) => {
    const { items, spec } = specAt(text, caret);
    const move = modelMove(text, items, spec as never);
    if (typeof move === "string") return [`${name}: ${move}`];
    const sameItems = JSON.stringify(read(move.text)) === JSON.stringify(read(expected));
    const sameBlocks = JSON.stringify(readBlocks(move.text)) === JSON.stringify(readBlocks(expected));
    return sameItems && sameBlocks ? [] : [`${name}: ${JSON.stringify(move)}`];
  })
);

const modelRow = (id: string, cases: [string, number, string][], holds: (move: { text: string; caret: number }, text: string) => string | undefined) =>
  row(
    id,
    cases.flatMap(([textId, item, place]) => {
      const { items, spec, text } = named(textId, item, place);
      const move = modelMove(text, items, spec as never);
      if (typeof move === "string") return [`${textId}: ${move}`];
      const failed = holds(move, text);
      return failed === undefined ? [] : [`${textId}: ${failed} ${JSON.stringify(move)}`];
    })
  );
modelRow(
  "M1",
  [["bullet/empty-child-middle", 2, "line-end"], ["bullet/dimensions/empty-child-middle/quotes", 2, "line-end"]],
  (move) => {
    const typed = typedAt(move);
    if (holderOf(typed, "Zed") !== "Alpha") return "typed words are not a paragraph of Alpha";
    return JSON.stringify(itemDepths(typed).filter(([w]) => w === "Charlie")) === JSON.stringify([["Charlie", 2]]) ? undefined : "Charlie left its sublist";
  }
);
modelRow(
  "M2",
  [["task/dimensions/empty-last/fenced-code", 2, "line-end"], ["mixed/dimensions/pieces/newline-widens-task-space-empty-paragraph", 1, "line-end"]],
  (move, text) => {
    if (move.text.includes("\\[")) return "escaped box";
    const boxes = (markdown: string) => markdown.split("\n").filter((line) => /^[ \t>]*[-+*] \[ \] ?$/.test(line)).length;
    if (boxes(move.text) !== boxes(text) + 1) return "no new empty task";
    const kept = text.split("\n").filter((line) => /\[[ x]\]/.test(line));
    return kept.every((line) => move.text.split("\n").includes(line) || move.text.split("\n").includes(line.trimEnd() + " ")) ? undefined : "box line changed";
  }
);
// The typed-word read-back that `modelMove` runs types the word as R7's typing rule writes it there.
modelRow("M3", [
  ["mixed/dimensions/pieces/newline-widens-bullet-space-empty-indented-code", 0, "line-end"],
  ["bullet/blank-deep-child", 0, "line-end"],
  ["mixed/newline-nested-9-nested-fence", 0, "line-end"],
  ["mixed/newline-nested-9-fence-tab", 0, "line-end"],
], (move) =>
  /^(?:[-+*]|\d+[.)]) /.test(move.text.slice(move.caret)) ? undefined : "caret not before the inner marker"
);
modelRow("M4", [["bullet/readback-v78-padded-empty-para", 0, "line-end"]], (move) =>
  move.text.split("\n").some((line) => /^\s*[-+*] +[-+*] *$/.test(line)) ? "joined markers" : undefined
);
modelRow("M5", [["bullet/tester-three-markers", 3, "words-start"]], (move) => {
  if (nodesOf(move.text, "thematicBreak").length > 0) return "thematic break";
  return itemDepths(move.text).some(([w]) => w === "Bravo") ? undefined : "Bravo is no item";
});
row(
  "M6",
  (
    [
      ["> - Alpha \tB\n> - Charlie", 9],
      ["> - Alpha \tB\n> - Charlie", 10],
      [">  - Alpha \tB\n>  - Charlie", 10],
      ["- Alpha \tB\n- Charlie", 7],
      ["> > - Alpha \tB\n> > - Charlie", 11],
    ] as const
  ).flatMap(([text, caret]) => {
    const { items, spec } = specAt(text, caret);
    const move = modelMove(text, items, spec as never);
    if (typeof move === "string") return [`${JSON.stringify(text)}@${caret}: ${move}`];
    const isWords = (markdown: string) => nodesOf(markdown, "code").length === 0 && itemDepths(markdown).some(([w]) => w.trim() === "B");
    if (!isWords(move.text)) return [`${JSON.stringify(text)}@${caret}: B is no words ${JSON.stringify(move)}`];
    // Measured from the line, a moved rest whose blanks keep B a paragraph is written as it was.
    const prefix = /^[> \t]*[-+*] /.exec(text)![0];
    const rest = text.slice(caret, text.indexOf("\n"));
    const verbatim = `${text.slice(0, caret).replace(/[ \t]+$/, "")}\n${prefix}${text.slice(caret)}`;
    if (isWords(verbatim) && !move.text.split("\n").includes(`${prefix}${rest}`)) return [`${JSON.stringify(text)}@${caret}: blanks before B not kept ${JSON.stringify(move)}`];
    return [];
  })
);

row("M7", ["1.", "01.", "10."].flatMap((token) => {
  const text = `- Alpha\n- \n  ${token} kid`;
  const caret = text.indexOf("\n  ");
  const { items, spec } = specAt(text, caret);
  const key = { ...spec, key: "Tab" as const };
  const move = plainMoveAt(text, parse as never, items, key as never);
  const expected = token === "1." ? "- Alpha\n  - 1. kid" : `- Alpha\n  - \n    ${token} kid`;
  const refusal = readBackRefusalAt(text, parse as never, items, key as never);
  return move === expected && refusal === undefined && read(move).some(([word]) => word === "kid")
    ? [] : [`${token}: ${JSON.stringify({ move, refusal })}`];
}));

// Coverage rows: each reviewer shape is a generated text whose places hold its caret.
const coverage = (pattern: RegExp, texts: Map<string, string>) =>
  contracts
    .filter((contract) => pattern.test(contract.id))
    .filter((contract) => {
      const ids = [...texts].filter(([, text]) => text === contract.text).map(([id]) => id);
      return !ids.some((id) => {
        const plan = planned.find(({ spec }) => spec.id === id);
        return plan?.cases.some((spec) =>
          spec.key === "Enter" && offsetOf(plan.items, spec.from) === contract.caret
        );
      });
    })
    .map((contract) => contract.id);
for (const [id, pattern] of [["G1", /^D-def-/], ["G2", /^Q-(nospace|space)-/], ["G3", /^H-(chain|lift)-/], ["G4", rawContextRows]] as const) {
  const missing = coverage(pattern, generated);
  const dropped = new Map([...generated].filter(([, text]) => !contracts.some((contract) => pattern.test(contract.id) && contract.text === text)));
  const control = coverage(pattern, dropped);
  row(id, [...missing.map((each) => `missing ${each}`), ...(control.length === 0 ? ["the dropped-family control finds nothing missing"] : [])]);
}

console.log(`PREFLIGHT ${failures.length === 0 ? "hold" : `fail ${JSON.stringify(failures)}`}`);
process.exit(failures.length === 0 ? 0 : 1);
