import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import type { BlockSchema } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema as manifest } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";
import { pasteHtml, pastePlainText, withHTMLElementGlobal } from "./paste";

function names(entries: readonly { name: string }[] | undefined): string[] {
  return (entries ?? []).map(({ name }) => name).sort();
}

test("the ProseMirror schema the editor builds has exactly the manifest's nodes and marks", async () => {
  const wantNodes = [...names(manifest.nodes), ...names(manifest.types)].sort();
  const wantMarks = names(manifest.marks);
  expect(names(manifest.nodes)).toHaveLength(21);
  expect(wantMarks).toHaveLength(11);

  await withMarksEditor(
    "Before",
    ({ view }) => {
      expect(Object.keys(view.state.schema.nodes).sort()).toEqual(wantNodes);
      expect(Object.keys(view.state.schema.marks).sort()).toEqual(wantMarks);
    },
    { blockSchema: manifest }
  );
  const headless = await createHeadlessProof({ blockSchema: manifest });
  expect(Object.keys(headless.schema.nodes).sort()).toEqual(wantNodes);
  expect(Object.keys(headless.schema.marks).sort()).toEqual(wantMarks);
});

const stagedVersion = manifest.version + 1;

const laterManifest = {
  ...manifest,
  version: stagedVersion,
  nodes: manifest.nodes?.map((node) =>
    node.name === "hr"
      ? { ...node, since: stagedVersion, creatable_since: stagedVersion + 1 }
      : node
  ),
  marks: manifest.marks?.map((mark) =>
    mark.name === "strike_through"
      ? { ...mark, since: stagedVersion, creatable_since: stagedVersion + 1 }
      : mark
  ),
  types: [
    ...manifest.types.map((type) => {
      if (type.name === "callout") {
        return {
          ...type,
          attributes: {
            ...type.attributes,
            tone: {
              kind: "enum",
              choices: ["plain", "loud"],
              default: "plain",
              since: stagedVersion,
              creatable_since: stagedVersion + 1,
            },
          },
        };
      }
      if (type.name === "ask") {
        const urgency = type.attributes.urgency;
        return {
          ...type,
          attributes: {
            ...type.attributes,
            urgency: {
              ...urgency,
              choices: [...(urgency?.choices ?? []), "critical"],
              choice_versions: {
                critical: { since: stagedVersion, creatable_since: stagedVersion + 1 },
              },
            },
          },
        };
      }
      if (type.name === "check") {
        // Keep selector refusal coverage independent of the shipped creation version.
        return {
          ...type,
          attributes: {
            ...type.attributes,
            ci_target: {
              ...type.attributes.ci_target,
              creatable_since: stagedVersion + 1,
            },
            ci_test: {
              ...type.attributes.ci_test,
              creatable_since: stagedVersion + 1,
            },
            ci_config: {
              ...type.attributes.ci_config,
              creatable_since: stagedVersion + 1,
            },
          },
        };
      }
      return type;
    }),
    {
      name: "future",
      content: "block+",
      render: "host",
      attributes: {},
      since: stagedVersion,
      creatable_since: stagedVersion + 1,
    },
  ],
} as BlockSchema;

function blockOfType(doc: ProseMirrorNode, typeName: string): ProseMirrorNode {
  let found: ProseMirrorNode | undefined;
  doc.descendants((node) => {
    if (found === undefined && node.type.name === typeName) found = node;
    return found === undefined;
  });
  if (found === undefined) throw new Error(`the document holds no ${typeName}`);
  return found;
}

test("the editor reads but never offers a typed block, attribute or value it cannot create yet", async () => {
  expect(laterManifest.version).toBe(stagedVersion);
  await withMarksEditor(
    "Before",
    ({ handle, view }) => {
      expect(view.state.schema.nodes.future).toBeDefined();
      const labels = handle.blockMenuItems().map(({ label }) => label);
      expect(labels).toContain("Insert Callout");
      expect(labels.filter((label) => label.includes("Future"))).toEqual([]);
      expect(() => handle.insertTypedBlock("future")).toThrow();

      expect(handle.insertTypedBlock("callout")).toBe(true);
      const callout = blockOfType(view.state.doc, "callout");
      expect(callout.attrs.kind).toBe("note");
      expect(callout.attrs.tone).toBeNull();
      expect(() => handle.setBlockAttributes(callout.attrs.blockId, { tone: "loud" })).toThrow();

      expect(handle.insertTypedBlock("ask")).toBe(true);
      const ask = blockOfType(view.state.doc, "ask");
      expect(() => handle.setBlockAttributes(ask.attrs.blockId, { urgency: "critical" })).toThrow();
      expect(handle.setBlockAttributes(ask.attrs.blockId, { urgency: "high" })).toBe(true);
    },
    { blockSchema: laterManifest }
  );
});

function uncreatable(doc: ProseMirrorNode): string[] {
  const found = new Set<string>();
  doc.descendants((node) => {
    if (node.type.name === "future") found.add("future");
    if (node.type.name === "hr") found.add("hr");
    if (node.type.name === "callout" && node.attrs.tone === "loud") found.add("tone loud");
    if (node.type.name === "ask" && node.attrs.urgency === "critical")
      found.add("urgency critical");
    if (node.marks.some((mark) => mark.type.name === "strike_through")) found.add("strike_through");
  });
  return [...found].sort();
}

const everyUncreatable = ["future", "hr", "strike_through", "tone loud", "urgency critical"];

const uncreatableMarkdown: [string, string][] = [
  [":::future\nFuture text\n:::", 'this editor cannot create typed block "future" yet'],
  [
    ':::callout{tone="loud"}\nLoud text\n:::',
    'this editor cannot write "loud" into typed block "callout" attribute "tone" yet',
  ],
  [
    ':::ask{urgency="critical"}\nCritical question?\n:::',
    'this editor cannot write "critical" into typed block "ask" attribute "urgency" yet',
  ],
  ["~~Struck text~~", 'this editor cannot create mark "strike_through" yet'],
  ["Above\n\n***\n\nBelow", 'this editor cannot create node "hr" yet'],
];

const storedMarkdown = uncreatableMarkdown.map(([markdown]) => markdown).join("\n\n");

async function storedDocument(): Promise<ProseMirrorNode> {
  const reader = await createHeadlessProof({ blockSchema: laterManifest, readOnly: true });
  return reader.parseMarkdown(storedMarkdown);
}

function receive(ydoc: Y.Doc, doc: ProseMirrorNode): void {
  const collaborator = new Y.Doc();
  prosemirrorToYXmlFragment(doc, collaborator.getXmlFragment("prosemirror"));
  Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(collaborator));
}

test("a markdown paste or import of an element the editor cannot create yet is refused, and a stored document holding it still reads", async () => {
  const stored = await storedDocument();
  expect(uncreatable(stored)).toEqual(everyUncreatable);

  await withMarksEditor(
    "Before",
    ({ handle, view, ydoc }) => {
      for (const [markdown, refusal] of uncreatableMarkdown) {
        expect(() => withHTMLElementGlobal(() => pastePlainText(view, markdown))).toThrow(refusal);
        expect(() => handle.setMarkdown(markdown)).toThrow(refusal);
      }
      expect(view.state.doc.textContent).toBe("Before");

      withHTMLElementGlobal(() => pastePlainText(view, ':::callout{kind="warning"}\nFine\n:::'));
      expect(blockOfType(view.state.doc, "callout").attrs.kind).toBe("warning");
      expect(uncreatable(view.state.doc)).toEqual([]);

      receive(ydoc, stored);
      expect(uncreatable(view.state.doc)).toEqual(everyUncreatable);
    },
    { blockSchema: laterManifest }
  );

  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown(storedMarkdown);
      expect(uncreatable(view.state.doc)).toEqual(everyUncreatable);
    },
    { blockSchema: laterManifest, access: "read" }
  );
});

test("an HTML paste drops each element the editor cannot create yet and keeps its text, and a stored document holding it still reads", async () => {
  const stored = await storedDocument();

  await withMarksEditor(
    "Before",
    ({ view, ydoc }) => {
      const pastes: [string, string][] = [
        ['<section data-proof-block-type="future"><p>Future text</p></section>', "Future text"],
        [
          '<section data-proof-block-type="callout" data-proof-block-attr-tone="loud"><p>Loud text</p></section>',
          "Loud text",
        ],
        [
          '<section data-proof-block-type="ask" data-proof-block-attr-urgency="critical"><p>Critical question?</p></section>',
          "Critical question?",
        ],
        ["<p><del>Struck text</del></p>", "Struck text"],
        ["<p>Above</p><hr><p>Below</p>", "Below"],
      ];
      for (const [html, text] of pastes) {
        withHTMLElementGlobal(() => pasteHtml(view, html));
        expect(view.state.doc.textContent).toContain(text);
        expect(uncreatable(view.state.doc)).toEqual([]);
      }

      withHTMLElementGlobal(() =>
        pasteHtml(
          view,
          '<section data-proof-block-type="callout" data-proof-block-attr-kind="warning"><p>Fine</p></section>'
        )
      );
      expect(blockOfType(view.state.doc, "callout").attrs.kind).toBe("warning");

      receive(ydoc, stored);
      expect(uncreatable(view.state.doc)).toEqual(everyUncreatable);
    },
    { blockSchema: laterManifest }
  );
});

test("stored target selectors survive editor and markdown reads without enabling creation", async () => {
  const markdown =
    ':::check{#target ci_target="@@//example:checks_test" ci_test="TestA/sub" ci_config="natslive race"}\nThe exact case passes.\n:::\n';
  const selectors = {
    ci_target: "@@//example:checks_test",
    ci_test: "TestA/sub",
    ci_config: "natslive race",
  };
  const reader = await createHeadlessProof({ blockSchema: laterManifest, readOnly: true });
  const stored = reader.parseMarkdown(markdown);
  const attrs = (doc: ProseMirrorNode) => {
    const block = blockOfType(doc, "check");
    return Object.fromEntries(Object.keys(selectors).map((name) => [name, block.attrs[name]]));
  };
  expect(attrs(reader.parseMarkdown(reader.serializeMarkdown(stored)))).toEqual(selectors);

  await withMarksEditor(
    markdown,
    ({ handle, view }) => {
      expect(attrs(view.state.doc)).toEqual(selectors);
      expect(attrs(reader.parseMarkdown(handle.getMarkdown()))).toEqual(selectors);
      expect(() => handle.setMarkdown(markdown)).toThrow();
      expect(handle.insertTypedBlock("check")).toBe(true);
      let fresh: ProseMirrorNode | undefined;
      view.state.doc.descendants((node) => {
        if (node.type.name === "check" && node.attrs.blockId !== "target") fresh = node;
      });
      if (fresh === undefined) throw new Error("the editor inserted no check");
      const blockId = fresh.attrs.blockId;
      const before = handle.getMarkdown();
      for (const [name, value] of Object.entries(selectors)) {
        expect(() => handle.setBlockAttributes(blockId, { [name]: value })).toThrow();
      }
      expect(handle.getMarkdown()).toBe(before);
    },
    { blockSchema: laterManifest }
  );
});
