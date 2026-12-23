/**
 * The package's entries, read as a consumer reads them, through `@legion/proof-editor` and its
 * subpaths: every key of `package.json#exports` resolves, the editing entry builds an editor, the
 * headless entry parses with no DOM, and the display entry draws a shown document - the server's
 * display tree, its marks and the host's decorations - with no editor and with no collaboration
 * module in its module graph.
 *
 * Each entry is imported inside its row, so a missing entry fails that row by name and the rows
 * that do not need it still run.
 *
 * "No editor" is held two ways over the whole of each draw, the import and the schema included:
 * `Editor.make` throws, and the happy-dom window counts the `MutationObserver`s built on it, of
 * which every ProseMirror `EditorView` builds one for its `DOMObserver`, a view destroyed at once
 * included. The trap's own row shows that count sees a direct `EditorView`.
 */

import { expect, spyOn, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import type { DocumentJSON } from "@legion/proof-editor/display";
import { Editor } from "@milkdown/core";
import { Schema } from "@milkdown/kit/prose/model";
import { EditorState } from "@milkdown/kit/prose/state";
import { EditorView } from "@milkdown/kit/prose/view";
import type { Window } from "happy-dom";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { withDomWindow } from "./dom-window";

const manifest = JSON.parse(readFileSync(new URL("../package.json", import.meta.url), "utf8")) as {
  name: string;
  exports: Record<string, unknown>;
};

/** The entries the package must export: each key its `exports` map must hold. */
const REQUIRED_ENTRIES = [
  ".",
  "./display",
  "./headless",
  "./document-json",
  "./mermaid",
  "./mermaid-render",
  "./reading",
  "./raw-html",
  "./block-nesting",
  "./style.css",
  "./roots",
  "./sync-wire",
  "./testing",
  "./transport",
  "./textarea-history",
  "./pending-store",
  "./indexed-db",
  "./typed-block-attributes",
  "./typed-block-content",
];

/** The collaboration stack the display entry must not load: a package name, or a scope. */
const COLLABORATION = [
  "yjs",
  "y-prosemirror",
  "y-protocols",
  "@hocuspocus/",
  "@milkdown/plugin-collab",
];

/** A module of the editor stack, by its resolved path: Milkdown, ProseMirror, Yjs, Hocuspocus or
 *  the fork. */
const EDITOR_STACK =
  /node_modules\/(?:@milkdown\/|prosemirror-|yjs\/|y-prosemirror\/|y-protocols\/|@hocuspocus\/)|proof-sdk-upstream/;

/** The collaboration package `name` - a resolved path or an import specifier - belongs to. */
function collaborationPackage(name: string): string | undefined {
  return COLLABORATION.find((pkg) => {
    const prefix = pkg.endsWith("/") ? pkg : `${pkg}/`;
    return name === pkg || name.startsWith(prefix) || name.includes(`node_modules/${prefix}`);
  });
}

/** The runtime module graph of `specifier`, as a browser bundle of it holds it. */
async function moduleGraph(specifier: string): Promise<Bun.BuildMetafile["inputs"]> {
  const result = await Bun.build({
    entrypoints: [fileURLToPath(import.meta.resolve(specifier))],
    metafile: true,
    target: "browser",
  });
  if (result.metafile === undefined)
    throw new Error(`Bun.build wrote no metafile for ${specifier}`);
  return result.metafile.inputs;
}

/** Every module of `inputs`, and every import edge between them, that names a collaboration
 *  package, each as the module or edge it is. */
function collaborationModules(inputs: Bun.BuildMetafile["inputs"]): string[] {
  const found: string[] = [];
  for (const [path, input] of Object.entries(inputs)) {
    if (collaborationPackage(path) !== undefined) found.push(path);
    for (const edge of input.imports) {
      for (const name of [edge.path, edge.original]) {
        if (name !== undefined && collaborationPackage(name) !== undefined) {
          found.push(`${path} imports ${name}`);
        }
      }
    }
  }
  return found;
}

/**
 * Runs `run` with `Editor.make` throwing and every `MutationObserver` built on `window` counted,
 * and answers what `run` answered, the observers built and the calls `Editor.make` took.
 */
async function withEditorTrap<T>(
  window: Window,
  run: () => Promise<T> | T
): Promise<{ result: T; observers: number; makes: number }> {
  const make = spyOn(Editor, "make").mockImplementation(() => {
    throw new Error("Editor.make() was called");
  });
  const own = Object.getOwnPropertyDescriptor(window, "MutationObserver");
  const Base = window.MutationObserver as unknown as new (
    callback: MutationCallback
  ) => MutationObserver;
  let observers = 0;
  class CountingObserver extends Base {
    constructor(callback: MutationCallback) {
      super(callback);
      observers += 1;
    }
  }
  Object.defineProperty(window, "MutationObserver", {
    configurable: true,
    value: CountingObserver,
    writable: true,
  });
  try {
    const result = await run();
    return { result, observers, makes: make.mock.calls.length };
  } finally {
    if (own === undefined) Reflect.deleteProperty(window, "MutationObserver");
    else Object.defineProperty(window, "MutationObserver", own);
    make.mockRestore();
  }
}

/** The text of every element of `root` carrying `className`, in document order. */
function drawn(root: ParentNode, className: string): string[] {
  return Array.from(root.querySelectorAll(`.${className}`), (element) => element.textContent ?? "");
}

const ADDED = "dispatch-change-added";
const CHANGED = "dispatch-change-block";
const REMOVED = "dispatch-change-removed";
const REMOVED_WORDS = "dispatch-change-removed-words";

test("package.json exports every required and existing entry and each resolves", () => {
  const keys = Object.keys(manifest.exports);
  expect(REQUIRED_ENTRIES.filter((key) => !keys.includes(key))).toEqual([]);
  const unresolved: string[] = [];
  for (const key of keys) {
    const specifier = key === "." ? manifest.name : `${manifest.name}/${key.slice("./".length)}`;
    try {
      const resolved = fileURLToPath(import.meta.resolve(specifier));
      if (!existsSync(resolved)) unresolved.push(`${specifier} -> ${resolved}, which is missing`);
    } catch (error) {
      unresolved.push(`${specifier}: ${String(error)}`);
    }
  }
  console.log(`package.json exports ${keys.length} entries: ${keys.join(", ")}`);
  expect(unresolved).toEqual([]);
});

test("editing entry (.) constructs an editor and exposes handle API", async () => {
  const { createProofEditor } = await import("@legion/proof-editor");
  const { createHeadlessProof } = await import("@legion/proof-editor/headless");
  const { parseMarkdown } = await createHeadlessProof();
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(
    parseMarkdown("The plan ships behind a canary."),
    ydoc.getXmlFragment("prosemirror")
  );
  await withDomWindow(async (window) => {
    const root = window.document.body.appendChild(window.document.createElement("div"));
    // Configured as Dispatch's margin configures it, and as `withMarksEditor` does: the host
    // draws mark threads itself, so the editor installs no popover.
    const handle = await createProofEditor(root as unknown as HTMLElement, {
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      user: { color: "#0369a1", name: "alice" },
      ydoc,
    });
    try {
      expect(handle.view.dom.textContent).toBe("The plan ships behind a canary.");
      expect(handle.getMarkdown()).toBe("The plan ships behind a canary.\n");
      handle.setMarkdown("A second text.");
      expect(handle.getMarkdown()).toBe("A second text.\n");
      expect(ydoc.getXmlFragment("prosemirror").toString()).toContain("A second text.");
    } finally {
      await handle.destroy();
    }
  });
});

test("headless entry (./headless) parses markdown with no DOM global", async () => {
  expect("document" in globalThis).toBe(false);
  const { createHeadlessProof } = await import("@legion/proof-editor/headless");
  let minted = 0;
  const proof = await createHeadlessProof({ blockId: () => `block-${++minted}` });
  const doc = proof.parseMarkdown("# Plan\n\nShip **it** today.\n");
  expect(doc.childCount).toBe(2);
  expect(doc.child(0).type.name).toBe("heading");
  expect(doc.child(1).attrs.blockId).toBe("block-2");
  expect(proof.serializeMarkdown(doc)).toBe("# Plan\n\nShip **it** today.\n");
});

test("display entry runtime module graph holds no collaboration module", async () => {
  const inputs = await moduleGraph("@legion/proof-editor/display");
  const modules = Object.keys(inputs).length;
  console.log(`@legion/proof-editor/display: ${modules} modules in its runtime graph`);
  expect(modules).toBeGreaterThanOrEqual(1);
  expect(collaborationModules(inputs)).toEqual([]);
});

// The Inbox reads the store of unsent edits on every load, so the entry it reads it through loads
// none of the collaboration stack.
test("pending-store entry runtime module graph holds no collaboration module", async () => {
  const inputs = await moduleGraph("@legion/proof-editor/pending-store");
  expect(Object.keys(inputs).length).toBeGreaterThanOrEqual(1);
  expect(collaborationModules(inputs)).toEqual([]);
});

// The web app's held text reads each typed block's opener and its content rule through these
// entries, and the web app reaches the editor stack only through the editor's own entries, so
// these load none of it.
for (const entry of ["typed-block-attributes", "typed-block-content"]) {
  test(`${entry} entry runtime module graph holds no editor stack module`, async () => {
    const inputs = await moduleGraph(`@legion/proof-editor/${entry}`);
    expect(Object.keys(inputs).length).toBeGreaterThanOrEqual(1);
    expect(Object.keys(inputs).filter((path) => EDITOR_STACK.test(path))).toEqual([]);
  });
}

test("editing entry (.) runtime module graph reaches yjs, y-prosemirror, and @milkdown/plugin-collab", async () => {
  const inputs = await moduleGraph("@legion/proof-editor");
  const reached = new Set(Object.keys(inputs).map(collaborationPackage));
  console.log(`@legion/proof-editor: ${Object.keys(inputs).length} modules in its runtime graph`);
  for (const pkg of ["yjs", "y-prosemirror", "@milkdown/plugin-collab"]) {
    expect(reached).toContain(pkg);
  }
});

test("display entry draws a Go display tree (a-marked-snippet) with server marks and change decorations without constructing an editor", async () => {
  const trees = JSON.parse(
    readFileSync(
      new URL(
        "../../dispatch/web/src/features/refs/__fixtures__/display-trees.json",
        import.meta.url
      ),
      "utf8"
    )
  ) as { name: string; snippet?: DocumentJSON }[];
  const snippet = trees.find((tree) => tree.name === "a-marked-snippet")?.snippet;
  if (snippet === undefined)
    throw new Error("display-trees.json holds no a-marked-snippet snippet");

  await withDomWindow(async (window) => {
    const document = window.document as unknown as Document;
    const {
      makes,
      observers,
      result: fragment,
    } = await withEditorTrap(window, async () => {
      const { createDisplaySchema, DISPLAY_HIGHLIGHT_MARK, drawDisplayTree } = await import(
        "@legion/proof-editor/display"
      );
      expect(DISPLAY_HIGHLIGHT_MARK).toBe("searchHighlight");
      const schema = await createDisplaySchema({
        searchHighlightToDOM: () => ["mark", { "data-search-highlight": "" }, 0],
      });
      // "Stop the deploy and watch the port it listens on.": "deploy and" runs from offset 9 to
      // 19, across the end of the highlighted "deploy", and offset 20 stands before "watch".
      return drawDisplayTree(snippet, {
        changeDecorations: {
          text: [
            { blockIndex: 0, className: CHANGED },
            { blockIndex: 0, className: ADDED, range: { from: 9, to: 19 } },
          ],
          widgets: [
            { blockIndex: 0, className: REMOVED, text: "A removed paragraph." },
            { blockIndex: 0, className: REMOVED_WORDS, offset: 20, text: "then " },
          ],
        },
        document,
        schema,
      });
    });
    expect(makes).toBe(0);
    expect(observers).toBe(0);

    const host = document.createElement("div");
    host.appendChild(fragment);
    expect(host.querySelector(".ProseMirror")).toBeNull();
    expect(host.querySelector("[contenteditable]")).toBeNull();
    expect(host.textContent).toBe(
      "A removed paragraph.Stop the deploy and then watch the port it listens on."
    );

    const paragraph = host.querySelector("p");
    if (paragraph === null) throw new Error("the tree drew no paragraph");
    expect(paragraph.classList.contains(CHANGED)).toBe(true);
    expect(
      Array.from(host.querySelectorAll("mark[data-search-highlight]"), (mark) => mark.textContent)
    ).toEqual(["deploy", "port"]);

    expect(drawn(host, ADDED)).toEqual(["deploy", " and"]);
    expect(host.querySelector(`mark > span.${ADDED}`)?.textContent).toBe("deploy");

    const before = host.firstElementChild;
    expect(before?.tagName).toBe("DIV");
    expect(before?.className).toBe(REMOVED);
    expect(before?.textContent).toBe("A removed paragraph.");
    expect(before?.nextElementSibling).toBe(paragraph);
    expect(drawn(paragraph, REMOVED_WORDS)).toEqual(["then "]);
    expect(paragraph.querySelector(`span.${REMOVED_WORDS}`)?.nextSibling?.textContent).toBe(
      "watch the "
    );
  });
});

test("the editor trap counts a direct EditorView construction", async () => {
  const schema = new Schema({
    nodes: {
      doc: { content: "paragraph+" },
      paragraph: { content: "text*", toDOM: () => ["p", 0] },
      text: {},
    },
  });
  await withDomWindow(async (window) => {
    const { makes, observers } = await withEditorTrap(window, () => {
      expect(() => Editor.make()).toThrow("Editor.make() was called");
      const mount = window.document.body.appendChild(window.document.createElement("div"));
      const view = new EditorView(mount as unknown as HTMLElement, {
        state: EditorState.create({ schema }),
      });
      view.destroy();
    });
    expect(makes).toBe(1);
    expect(observers).toBeGreaterThanOrEqual(1);
  });
});

test("display entry draws proofComment marks, active highlights, block marks, and stamped block hosts without constructing an editor", async () => {
  const tree: DocumentJSON = {
    type: "doc",
    content: [
      {
        type: "paragraph",
        attrs: { blockId: "block-a" },
        content: [
          { type: "text", text: "Ship the " },
          {
            type: "text",
            text: "canary",
            marks: [{ type: "proofComment", attrs: { by: "alice", id: "comment-1" } }],
          },
          { type: "text", text: " today." },
        ],
      },
      { type: "paragraph", content: [{ type: "text", text: "Watch the port." }] },
      { type: "paragraph", content: [{ type: "text", text: "Roll back on errors." }] },
    ],
  };
  const quoted = 'block "c"] , *';

  await withDomWindow(async (window) => {
    const document = window.document as unknown as Document;
    const { makes, observers, result } = await withEditorTrap(window, async () => {
      const { createDisplaySchema, drawDisplayTree, findBlockHost } = await import(
        "@legion/proof-editor/display"
      );
      const schema = await createDisplaySchema();
      const fragment = drawDisplayTree(tree, {
        activeBlocks: new Set(["block-b"]),
        activeMarks: new Set(["comment-1"]),
        blockIds: ["ignored, the block carries its own", "block-b", quoted],
        blockMarks: [
          { blockId: "block-a", className: "dispatch-block-flagged", title: "Flagged by alice" },
        ],
        document,
        schema,
      });
      return { fragment, findBlockHost };
    });
    expect(makes).toBe(0);
    expect(observers).toBe(0);
    const { fragment, findBlockHost } = result;

    const host = document.createElement("div");
    host.appendChild(fragment);
    expect(host.querySelector("[contenteditable]")).toBeNull();
    const [first, second, third] = Array.from(host.querySelectorAll("p"));

    const comment = host.querySelector('span[data-proof="comment"]');
    expect(comment?.getAttribute("data-id")).toBe("comment-1");
    expect(comment?.textContent).toBe("canary");
    expect(comment?.classList.contains("dispatch-mark-active")).toBe(true);

    expect(first.getAttribute("data-block-id")).toBe("block-a");
    expect(first.classList.contains("dispatch-block-flagged")).toBe(true);
    expect(first.getAttribute("title")).toBe("Flagged by alice");
    expect(first.classList.contains("dispatch-block-active")).toBe(false);

    expect(second.getAttribute("data-block-id")).toBe("block-b");
    expect(second.classList.contains("dispatch-block-active")).toBe(true);
    expect(third.getAttribute("data-block-id")).toBe(quoted);

    expect(findBlockHost(host, "block-b")).toBe(second);
    expect(findBlockHost(host, quoted)).toBe(third);
    expect(findBlockHost(host, "block-z")).toBeNull();
  });
});

test("task form comment/display entry draws each task of the form with its box state and its block, and its comment as nothing, keeping the comment in the tree", async () => {
  const table = JSON.parse(
    readFileSync(
      new URL("../../envoy/internal/dispatch/pmdoc/testdata/fixtures.json", import.meta.url),
      "utf8"
    )
  ) as { name: string; pm_json: DocumentJSON }[];
  const forms = [
    ["task-form-checked-heading", "true", "H1"],
    ["task-form-unchecked-heading", "false", "H1"],
    ["task-form-checked-quote", "true", "BLOCKQUOTE"],
    ["task-form-unchecked-quote", "false", "BLOCKQUOTE"],
  ] as const;

  await withDomWindow(async (window) => {
    const document = window.document as unknown as Document;
    const { makes, observers, result } = await withEditorTrap(window, async () => {
      const { createDisplaySchema, drawDisplayTree } = await import("@legion/proof-editor/display");
      const schema = await createDisplaySchema();
      return forms.map(([name, checked, block]) => {
        const tree = table.find((entry) => entry.name === name)?.pm_json;
        if (tree === undefined) throw new Error(`fixtures.json holds no ${name}`);
        const before = structuredClone(tree);
        const host = document.createElement("div");
        host.appendChild(drawDisplayTree(tree, { document, schema }));
        return { block, before, checked, host, name, tree };
      });
    });
    expect(makes).toBe(0);
    expect(observers).toBe(0);
    for (const { block, before, checked, host, name, tree } of result) {
      const item = host.querySelector("li");
      expect(item?.getAttribute("data-item-type"), name).toBe("task");
      expect(item?.getAttribute("data-checked"), name).toBe(checked);
      const [paragraph, after] = Array.from(item?.children ?? []);
      expect([paragraph?.tagName, after?.tagName], name).toEqual(["P", block]);
      expect(paragraph?.childNodes.length, `${name}: the first paragraph draws empty`).toBe(0);
      expect(after?.textContent, name).toContain("CHARLIE");
      expect(host.querySelector('[data-type="html"]'), name).toBeNull();
      expect(host.textContent, name).not.toContain("<!--");
      expect(tree, `${name}: the tree drawn keeps its comment`).toEqual(before);
      expect(JSON.stringify(tree), name).toContain('"value":"<!-- -->"');
    }
  });
});
