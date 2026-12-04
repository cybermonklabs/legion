import { expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { serverBlockSchema as blockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";
import {
  cellPositions,
  pasteClipboard,
  pasteHtml,
  pastePlainText,
  placeCaret,
  selectCells,
  withDomGlobals,
  withHTMLElementGlobal,
} from "./paste";

/**
 * What `clipboardPastePlugin` (src/clipboard-paste.ts) makes of a paste, in the editor Dispatch
 * runs: a paste keeps the caret's typed block whole, a soft line break is pasted as a hard break,
 * and tab-separated text pasted onto selected cells is a grid. Those were two `legion:` regions of
 * a patch of `@milkdown/plugin-clipboard`, so the first row holds that no such region comes back
 * with a patch of that package. The last row holds the pastes the plugin leaves to Milkdown's own
 * clipboard plugin, which stays installed after it.
 *
 * Each paste goes through `view.someProp("handlePaste", ...)`, as a browser paste does
 * (tests/paste.ts).
 */

// Resolved from this file, never from `process.cwd()`: the suite runs from the package root, and
// CI may run it from anywhere else.
const packageDir = join(import.meta.dir, "..");
const repoRoot = join(packageDir, "..", "..");

/** The package whose patch held the paste behaviour this file reads. */
const CLIPBOARD_PACKAGE = "@milkdown/plugin-clipboard";

function clipboardPatchKeys(patched: Record<string, string> | undefined): string[] {
  return Object.keys(patched ?? {}).filter((key) => key.startsWith(`${CLIPBOARD_PACKAGE}@`));
}

test("clipboard patch holds no legion region or is retired cleanly", () => {
  const manifest = JSON.parse(readFileSync(join(repoRoot, "package.json"), "utf8")) as {
    patchedDependencies?: Record<string, string>;
  };
  const lock = Bun.JSONC.parse(readFileSync(join(repoRoot, "bun.lock"), "utf8")) as {
    packages: Record<string, unknown[]>;
    patchedDependencies?: Record<string, string>;
  };
  const keys = clipboardPatchKeys(manifest.patchedDependencies);
  if (keys.length === 0) {
    // Retired: nothing is left for Bun to apply, and no patch file is left behind.
    expect(clipboardPatchKeys(lock.patchedDependencies), "bun.lock's patchedDependencies").toEqual(
      []
    );
    expect(
      readdirSync(join(repoRoot, "patches")).filter((name) =>
        name.startsWith(encodeURIComponent(CLIPBOARD_PACKAGE))
      ),
      "patches/"
    ).toEqual([]);
    return;
  }
  // Kept for a hunk of upstream's own: it holds no legion region, it applies to a version the
  // lockfile resolves, and docs/upstream.md names it beside the rows that fail without it.
  const resolved = new Set(Object.values(lock.packages).map((entry) => entry[0]));
  const upstream = readFileSync(join(packageDir, "docs", "upstream.md"), "utf8").split("\n");
  for (const key of keys) {
    const patchPath = join(repoRoot, manifest.patchedDependencies?.[key] ?? "");
    expect(existsSync(patchPath), `${key}'s patch file`).toBe(true);
    expect(readFileSync(patchPath, "utf8").match(/legion:/g) ?? [], `${key}'s patch`).toEqual([]);
    expect(resolved.has(key), `bun.lock's packages resolve ${key}`).toBe(true);
    expect(
      upstream.some((line) => line.includes(key) && /tests\/[\w./-]+\.test\.ts/.test(line)),
      `docs/upstream.md names ${key} beside the test rows that fail without it`
    ).toBe(true);
  }
});

/** The document position right after the first occurrence of `quote`. */
function positionAfter(view: EditorView, quote: string): number {
  let found: number | undefined;
  view.state.doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    const index = node.isText ? (node.text ?? "").indexOf(quote) : -1;
    if (index >= 0) found = pos + index + quote.length;
    return found === undefined;
  });
  if (found === undefined) throw new Error(`the document holds no ${JSON.stringify(quote)}`);
  return found;
}

/** Each top-level block of the document, as its type and text. */
function topBlocks(view: EditorView): [string, string][] {
  const blocks: [string, string][] = [];
  view.state.doc.forEach((node) => {
    blocks.push([node.type.name, node.textContent]);
  });
  return blocks;
}

test("pasting multi-paragraph text into an isolating typed block flattens it instead of splitting the block", async () => {
  // An ask holds its question's paragraphs and one options list after them, so a paragraph and a
  // list pasted into its question fit nowhere inside it. Pasted as they are, they would close the
  // ask at the caret and open a second one for the ask's own options under an empty question.
  await withMarksEditor(
    ':::ask{#q1 urgency="med" multiple="false"}\nWhich here?\n\n- X\n- Y\n:::\n',
    ({ handle, view }) => {
      placeCaret(view, positionAfter(view, "Which here?"));
      withHTMLElementGlobal(() => pastePlainText(view, "one\n\n- x\n- y\n"));

      expect(topBlocks(view)).toEqual([["ask", "Which here?one x yXY"]]);
      const ask = view.state.doc.child(0);
      expect(ask.childCount).toBe(2);
      expect([ask.child(0).type.name, ask.child(0).textContent]).toEqual([
        "paragraph",
        "Which here?one x y",
      ]);
      expect([ask.child(1).type.name, ask.child(1).textContent]).toEqual(["bullet_list", "XY"]);
      expect(handle.getMarkdown()).toContain("Which here?one x y\n");
    },
    { blockSchema }
  );
});

/** The inline content of the paragraph that holds `quote`: each child's type, its text, and a
 *  hard break's `isInline`. */
function inlineOf(view: EditorView, quote: string): Array<Record<string, unknown>> {
  let paragraph: ProseMirrorNode | undefined;
  view.state.doc.descendants((node) => {
    if (paragraph !== undefined) return false;
    if (node.type.name === "paragraph" && node.textContent.includes(quote)) paragraph = node;
    return paragraph === undefined;
  });
  if (paragraph === undefined) throw new Error(`no paragraph holds ${JSON.stringify(quote)}`);
  const children: Array<Record<string, unknown>> = [];
  paragraph.forEach((child) => {
    children.push(
      child.isText
        ? { type: "text", text: child.text, marks: child.marks.length }
        : { type: child.type.name, isInline: child.attrs.isInline, marks: child.marks.length }
    );
  });
  return children;
}

test("pasting plain text with a soft line break preserves a visible hardbreak", async () => {
  await withMarksEditor("", ({ view }) => {
    pastePlainText(view, "alpha\nbeta");

    // `isInline: false` is the break the editor draws as a `<br>`; `true` draws as a space.
    expect(inlineOf(view, "alpha")).toEqual([
      { type: "text", text: "alpha", marks: 0 },
      { type: "hardbreak", isInline: false, marks: 0 },
      { type: "text", text: "beta", marks: 0 },
    ]);
  });
});

test("pasting TSV onto selected table cells writes each cell into the grid", async () => {
  await withMarksEditor(
    "| alpha one | beta two |\n| --- | --- |\n| gamma three | delta four |\n",
    ({ view }) => {
      const cells = cellPositions(view);
      const first = cells.at(0);
      const last = cells.at(-1);
      if (first === undefined || last === undefined) throw new Error("the table holds no cells");
      selectCells(view, first.pos, last.pos);
      withDomGlobals(["HTMLElement"], () =>
        pasteClipboard(view, { html: "", text: "a\tb\nc\td\n" })
      );

      const rows: string[][] = [];
      view.state.doc.descendants((node) => {
        if (!node.type.name.endsWith("_row")) return true;
        rows.push(node.children.map((cell) => `${cell.type.name}:${cell.textContent}`));
        return false;
      });
      // Each value lands in the cell under it, the header row's as header cells.
      expect(rows).toEqual([
        ["table_header:a", "table_header:b"],
        ["table_cell:c", "table_cell:d"],
      ]);
    }
  );
});

/** A clipboard event carrying VS Code's own type beside its plain text. */
function vscodeCopy(mode: string, text: string): ClipboardEvent {
  const data: Record<string, string> = {
    "text/plain": text,
    "vscode-editor-data": JSON.stringify({ mode }),
  };
  return {
    clipboardData: { getData: (type: string) => data[type] ?? "" },
  } as unknown as ClipboardEvent;
}

test("pasting into a code block and pasting vscode-editor-data still delegate past the paste plugin", async () => {
  await withMarksEditor("```\nold\n```\n", ({ view }) => {
    placeCaret(view, positionAfter(view, "old"));
    // No handler takes a paste into a code block, so ProseMirror inserts its text as it is.
    withHTMLElementGlobal(() => pasteHtml(view, "", "\n**not bold**\n- x"));

    expect(topBlocks(view)).toEqual([["code_block", "old\n**not bold**\n- x"]]);
  });

  await withMarksEditor("", ({ view }) => {
    const code = "const a = 1;\nconst b = 2;";
    view.someProp("handlePaste", (handlePaste) =>
      handlePaste(view, vscodeCopy("typescript", code), Slice.empty)
    );

    const blocks: Array<[string, unknown, string]> = [];
    view.state.doc.forEach((node) => {
      blocks.push([node.type.name, node.attrs.language, node.textContent]);
    });
    expect(blocks).toContainEqual(["code_block", "typescript", code]);
  });
});
