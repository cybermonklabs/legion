import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { MINUTES_ATTRIBUTE_MAX } from "@legion/contracts/dispatch-api-limits";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import minutesAttributeValues from "../../contracts/fixtures/minutes-attribute-values.json";
import type { BlockSchema, TypedBlockAttributes } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { UncreatableShapeError } from "../src/uncreatable-shape-error";
import { corpusFile, readerBlockSchema } from "./content-shapes-fixture";
import { typeText, withMarksEditor } from "./marks-editor";
import { HOST, labels } from "./menu-dom";
import { pasteHtml, pastePlainText, withHTMLElementGlobal } from "./paste";

/** The document schema manifest the document service embeds and serves. */
const manifest = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
) as BlockSchema;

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

/** Whether `doc` holds a requirement whose content breaks its own `paragraph+` rule. */
function holdsWidenedRequirement(doc: ProseMirrorNode): boolean {
  let widened = false;
  doc.descendants((node) => {
    if (
      node.type.name === "requirement" &&
      !node.type.contentMatch.matchFragment(node.content)?.validEnd
    )
      widened = true;
    return !widened;
  });
  return widened;
}

test("no write of the editor creates a requirement holding a list, whose content shape it reads and may not create, and a paragraph-only requirement is still created and edited", async () => {
  const requirement = corpusFile("requirement", "paragraph-then-list");
  const listMarkdown = "Before\n\n- First item\n- Second item\n";
  await withMarksEditor(
    listMarkdown,
    ({ handle, view }) => {
      const list = view.state.doc.child(1);
      expect(list.type.name).toBe("bullet_list");
      expect(handle.retypeBlock(list.attrs.blockId, "requirement")).toBe(false);
      expect(view.state.doc.child(1).type.name).toBe("bullet_list");

      expect(handle.insertTypedBlock("requirement")).toBe(true);
      const inserted = blockOfType(view.state.doc, "requirement");
      let line = -1;
      view.state.doc.descendants((node, pos) => {
        if (node === inserted) line = pos + 2;
        return line === -1;
      });
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, line)));
      typeText(view, "Words");
      expect(blockOfType(view.state.doc, "requirement").textContent).toBe("Words");
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, line)));
      typeText(view, "-");
      typeText(view, " ");
      expect(blockOfType(view.state.doc, "requirement").textContent).toBe("- Words");
      expect(holdsWidenedRequirement(view.state.doc)).toBe(false);

      const emptied = view.state.tr.delete(line, line + "- Words".length);
      view.dispatch(emptied.setSelection(TextSelection.create(emptied.doc, line)));
      expect(blockOfType(view.state.doc, "requirement").textContent).toBe("");
      view.focus();
      handle.setInsertHost(HOST);
      typeText(view, "/");
      expect(labels(view)).toEqual(["Image", "Link"]);
      const slash = view.state.selection.from;
      view.dispatch(view.state.tr.delete(slash - 1, slash));

      withHTMLElementGlobal(() => pastePlainText(view, requirement.markdown));
      expect(holdsWidenedRequirement(view.state.doc)).toBe(false);
      expect(view.state.doc.textContent).toContain("late-requirement-1");
      withHTMLElementGlobal(() =>
        pasteHtml(
          view,
          '<section data-proof-block-type="requirement"><p>Pasted words</p><ul><li><p>Pasted item</p></li></ul></section>'
        )
      );
      expect(holdsWidenedRequirement(view.state.doc)).toBe(false);
      expect(view.state.doc.textContent).toContain("Pasted item");

      const before = view.state.doc;
      expect(() => handle.setMarkdown(requirement.markdown)).toThrow(UncreatableShapeError);
      expect(view.state.doc).toBe(before);
    },
    { blockSchema: readerBlockSchema }
  );
});

/** The version from which an editor creates a task's size, which also creates plan_role, a task's
 * issue and a check's ci_repo and branches. */
const sizeCreatableSince = 19;

/** This manifest as the version before `sizeCreatableSince` declares it: its editor reads each
 *  element created from `sizeCreatableSince` and creates none of them, and it declares no content
 *  shape, which a later version reads first. */
const beforeSizeManifest = {
  ...manifest,
  version: sizeCreatableSince - 1,
  types: manifest.types.map(({ content_versions: _, ...type }) => type),
} as BlockSchema;

test("task skills and docs are created at 16, size is read from 16 and created from 19, and a version-15 editor knows none of them", async () => {
  const task = manifest.types.find((type) => type.name === "plan_task");
  if (task === undefined) throw new Error("the manifest declares no plan_task");
  for (const name of ["skills", "docs"]) {
    expect(task.attributes[name]).toMatchObject({ since: 16, creatable_since: 16 });
  }
  expect(task.attributes.size).toMatchObject({
    kind: "minutes",
    since: 16,
    creatable_since: sizeCreatableSince,
  });
  expect(manifest.version).toBeGreaterThanOrEqual(sizeCreatableSince);
  const reader = await createHeadlessProof({ blockSchema: manifest });
  for (const { written, minutes } of minutesAttributeValues.valid) {
    const doc = reader.parseMarkdown(
      `:::plan_task{#task size="${written}" skills="[&#x22;developing-ci&#x22;]" docs="[&#x22;README.md&#x22;]"}\nBody.\n:::`
    );
    const attrs = blockOfType(doc, "plan_task").attrs;
    expect(attrs.size).toBe(minutes);
    expect(attrs.skills).toEqual(["developing-ci"]);
    expect(attrs.docs).toEqual(["README.md"]);
    expect(reader.serializeMarkdown(doc)).toContain(`size="${minutes}"`);
  }
  // A document an earlier build of 16 stored can hold a size as its total minutes followed by one
  // `m`, any whole count (`0m`, `12000m`), and a later write keeps a count outside the bound as the
  // plain count (`12000`): the editor reads each as that count and writes the plain count, as
  // pmdoc's parseStoredTypedAttributeValue reads them.
  for (const { written, minutes } of [
    ...minutesAttributeValues.stored,
    ...minutesAttributeValues.held,
  ]) {
    const doc = reader.parseMarkdown(`:::plan_task{#task size="${written}"}\nBody.\n:::`);
    expect(blockOfType(doc, "plan_task").attrs.size).toBe(minutes);
    expect(reader.serializeMarkdown(doc)).toContain(`size="${minutes}"`);
  }
  // A block that names none of them holds null for each, which y-prosemirror writes no key for,
  // so a build before 16, which reads plan_task but none of them, still reads the block.
  const plain = reader.parseMarkdown(":::plan_task{#task}\nBody.\n:::");
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(plain, ydoc.getXmlFragment("prosemirror"));
  const element = ydoc.getXmlFragment("prosemirror").get(0);
  if (!(element instanceof Y.XmlElement)) throw new Error("the task wrote no Yjs element");
  for (const name of ["size", "skills", "docs"]) {
    expect(blockOfType(plain, "plan_task").attrs[name]).toBeNull();
    expect(Object.keys(element.getAttributes())).not.toContain(name);
  }
  // A load refuses every invalid value, hours among them: no build stores a size in hours, so
  // pmdoc's parseStoredTypedAttributeValue reads none.
  for (const size of minutesAttributeValues.invalid) {
    expect(() =>
      reader.parseMarkdown(
        `:::plan_task{#task size="${size.replaceAll("\n", "&#xA;")}"}\nBody.\n:::`
      )
    ).toThrow(`must be a whole number of minutes from 1 to ${MINUTES_ATTRIBUTE_MAX}`);
  }
  // A build of version 15 declares no content shape: each is read from this manifest's version.
  const older: BlockSchema = {
    ...manifest,
    version: 15,
    types: manifest.types.map(({ content_versions: _, ...type }) =>
      type.name === "plan_task"
        ? {
            ...type,
            attributes: Object.fromEntries(
              Object.entries(type.attributes).filter(
                ([name]) => !["size", "skills", "docs"].includes(name)
              )
            ),
          }
        : type
    ),
  };
  await withMarksEditor(
    ":::plan_task{#task}\nBody.\n:::",
    ({ handle }) => {
      const unsupported: readonly TypedBlockAttributes[] = [
        { size: 45 },
        { skills: ["developing-ci"] },
        { docs: ["README.md"] },
      ];
      for (const attributes of unsupported) {
        expect(() => handle.setBlockAttributes("task", attributes)).toThrow();
      }
    },
    { blockSchema: older }
  );
  // The editor of the version before `sizeCreatableSince` writes skills and docs and refuses a size
  // it cannot create yet.
  await withMarksEditor(
    ":::plan_task{#task}\nBody.\n:::",
    ({ handle, view }) => {
      expect(() => handle.setBlockAttributes("task", { size: 90 })).toThrow(
        'this editor cannot write 90 into typed block "plan_task" attribute "size" yet'
      );
      expect(
        handle.setBlockAttributes("task", { skills: ["developing-ci"], docs: ["README.md"] })
      ).toBe(true);
      expect(blockOfType(view.state.doc, "plan_task").attrs.size).toBeNull();
    },
    { blockSchema: beforeSizeManifest }
  );
});

test("this manifest's editor creates a task's size, as the plain integer, and keeps a stored count outside the bound it sets none of", async () => {
  await withMarksEditor(
    ":::plan_task{#task}\nBody.\n:::",
    ({ handle, view }) => {
      expect(handle.setBlockAttributes("task", { size: 90 })).toBe(true);
      expect(blockOfType(view.state.doc, "plan_task").attrs.size).toBe(90);
      expect(handle.getMarkdown()).toContain('size="90"');
    },
    { blockSchema: manifest }
  );
  // That editor keeps a stored count outside the bound when it sets another attribute of the task,
  // writes it as the plain count, and sets no count outside the bound.
  await withMarksEditor(
    ':::plan_task{#task size="12000m"}\nBody.\n:::',
    ({ handle, view }) => {
      expect(blockOfType(view.state.doc, "plan_task").attrs.size).toBe(12000);
      expect(handle.setBlockAttributes("task", { skills: ["developing-ci"] })).toBe(true);
      expect(blockOfType(view.state.doc, "plan_task").attrs.size).toBe(12000);
      expect(handle.getMarkdown()).toContain('size="12000"');
      for (const size of [0, MINUTES_ATTRIBUTE_MAX + 1, 12001]) {
        expect(() => handle.setBlockAttributes("task", { size })).toThrow(
          `must be a whole number of minutes from 1 to ${MINUTES_ATTRIBUTE_MAX}`
        );
      }
      expect(blockOfType(view.state.doc, "plan_task").attrs.size).toBe(12000);
    },
    { blockSchema: manifest }
  );
});

test("this manifest's editor creates plan_role, a task's issue and a check's ci_repo and branches, which the editor of version 18 cannot", async () => {
  const markdown = ":::plan_task{#task}\nBody.\n:::\n\n:::check{#check}\nCheck it.\n:::";
  const attributes: [string, string, TypedBlockAttributes][] = [
    ["task", "plan_task", { issue: "dispatch://ACME-1" }],
    ["check", "check", { ci_repo: "acme/widgets" }],
    ["check", "check", { branches: "legion/ACME-1-p1" }],
  ];
  await withMarksEditor(
    markdown,
    ({ handle, view }) => {
      expect(handle.insertTypedBlock("plan_role")).toBe(true);
      expect(blockOfType(view.state.doc, "plan_role").type.name).toBe("plan_role");
      for (const [id, , attrs] of attributes) {
        expect(handle.setBlockAttributes(id, attrs)).toBe(true);
      }
      const written = handle.getMarkdown();
      expect(written).toContain(":::plan_role");
      expect(written).toContain('issue="dispatch://ACME-1"');
      expect(written).toContain('ci_repo="acme/widgets"');
      expect(written).toContain('branches="legion/ACME-1-p1"');
    },
    { blockSchema: manifest }
  );
  await withMarksEditor(
    markdown,
    ({ handle }) => {
      expect(() => handle.insertTypedBlock("plan_role")).toThrow(
        'this editor cannot create typed block "plan_role" yet'
      );
      for (const [id, type, attrs] of attributes) {
        const [[name, value]] = Object.entries(attrs);
        expect(() => handle.setBlockAttributes(id, attrs)).toThrow(
          `this editor cannot write ${JSON.stringify(value)} into typed block ${JSON.stringify(type)} attribute ${JSON.stringify(name)} yet`
        );
      }
    },
    { blockSchema: beforeSizeManifest }
  );
});

test("the editor keeps a stored task workspace on a prose edit but cannot add one", async () => {
  const markdown =
    'Original prose.\n\n:::plan_task{#placed workspace="worktree"}\nBuild it.\n:::\n\n' +
    ":::plan_task{#other}\nReview it.\n:::\n";
  await withMarksEditor(
    markdown,
    ({ handle, view }) => {
      expect(blockOfType(view.state.doc, "plan_task").attrs.workspace).toBe("worktree");
      view.dispatch(view.state.tr.insertText(" (edited)", "Original prose.".length + 1));
      expect(handle.getMarkdown()).toContain("Original prose. (edited)");
      expect(handle.getMarkdown()).toContain('workspace="worktree"');
      expect(() => handle.setBlockAttributes("other", { workspace: "pod" })).toThrow(
        'this editor cannot write "pod" into typed block "plan_task" attribute "workspace" yet'
      );
    },
    { blockSchema: manifest }
  );
});

test("the editor preserves a stored task pull request on a prose edit but cannot add one", async () => {
  const pullRequest = "acme/widgets#41";
  const markdown =
    `Original prose.\n\n:::plan_task{#imported pull_request="${pullRequest}"}\nReview it.\n:::\n\n` +
    ":::plan_task{#other}\nBuild it.\n:::\n";
  await withMarksEditor(
    markdown,
    ({ handle, view }) => {
      expect(blockOfType(view.state.doc, "plan_task").attrs.pull_request).toBe(pullRequest);
      view.dispatch(view.state.tr.insertText(" (edited)", "Original prose.".length + 1));
      expect(handle.getMarkdown()).toContain("Original prose. (edited)");
      expect(handle.getMarkdown()).toContain(`pull_request="${pullRequest}"`);
      expect(() => handle.setBlockAttributes("other", { pull_request: pullRequest })).toThrow(
        'this editor cannot write "acme/widgets#41" into typed block "plan_task" attribute "pull_request" yet'
      );
    },
    { blockSchema: manifest }
  );
});

test("a stored task keeps its attestation target but the reader cannot introduce it", async () => {
  const target = "dispatch://ACME-1/artifact/plan-md#b-build";
  const markdown =
    ":::plan_task{#build}\nBuild it.\n:::\n\n" +
    `:::plan_task{#review attests="${target}"}\nReview it.\n:::\n`;
  await withMarksEditor(
    markdown,
    ({ handle, view }) => {
      const review = view.state.doc.child(1);
      expect(review.attrs.attests).toEqual([target]);
      view.dispatch(view.state.tr.insertText(" after review", 2 + "Build it".length));
      expect(handle.getMarkdown()).toContain("Build it after review.");
      expect(handle.getMarkdown()).toContain(`attests="${target}"`);
      expect(() => handle.setBlockAttributes("build", { attests: [target] })).toThrow(
        /cannot write .* into typed block "plan_task" attribute "attests" yet/
      );
    },
    { blockSchema: manifest }
  );
});

test("a size a task holds as a build of 16 stored it is kept, which the editor of version 18 cannot change and this manifest's editor changes", async () => {
  await withMarksEditor(
    ':::plan_task{#task size="90m"}\nBody.\n:::',
    ({ handle, view }) => {
      expect(blockOfType(view.state.doc, "plan_task").attrs.size).toBe(90);
      expect(() => handle.setBlockAttributes("task", { size: 45 })).toThrow();
      expect(blockOfType(view.state.doc, "plan_task").attrs.size).toBe(90);
    },
    { blockSchema: beforeSizeManifest }
  );
  await withMarksEditor(
    ':::plan_task{#task size="90m"}\nBody.\n:::',
    ({ handle, view }) => {
      expect(blockOfType(view.state.doc, "plan_task").attrs.size).toBe(90);
      expect(handle.setBlockAttributes("task", { size: 45 })).toBe(true);
      expect(blockOfType(view.state.doc, "plan_task").attrs.size).toBe(45);
      expect(handle.getMarkdown()).toContain('size="45"');
    },
    { blockSchema: manifest }
  );
});

/** The size each task of `doc` holds, by the task's text. */
function taskSizes(doc: ProseMirrorNode): Record<string, unknown> {
  const sizes: Record<string, unknown> = {};
  doc.descendants((node) => {
    if (node.type.name === "plan_task") sizes[node.textContent] = node.attrs.size;
  });
  return sizes;
}

test("this manifest's editor pastes a size only as a base-10 integer from 1 to the bound", async () => {
  // A paste brings a new block, so it sets every size it carries, and reads it as pmdoc's write
  // parse reads a value it sets: the plain count alone, so the stored `<n>m` form, hours and a
  // held count outside the bound are refused, where a load keeps the stored form and the count.
  const set = minutesAttributeValues.valid;
  // A value that holds white space or none is left out: it would change the paste around it.
  const refused = [
    ...minutesAttributeValues.stored.map(({ written }) => written),
    ...minutesAttributeValues.held.map(({ written }) => written),
    ...minutesAttributeValues.invalid.filter((written) => /^\S+$/.test(written)),
  ];
  const pasted: Record<string, Record<string, unknown>> = {};
  const kept: string[] = [];
  await withMarksEditor(
    "Before",
    ({ handle, view }) => {
      const paste = (size: string): void => {
        handle.setMarkdown("Before");
        withHTMLElementGlobal(() =>
          pasteHtml(
            view,
            `<section data-proof-block-type="plan_task" data-proof-block-attr-size="${size}"><p>html ${size}</p></section>`
          )
        );
        pasted[`html ${size}`] = taskSizes(view.state.doc);
        if (view.state.doc.textContent.includes(`html ${size}`)) kept.push(`html ${size}`);
        handle.setMarkdown("Before");
        withHTMLElementGlobal(() =>
          pastePlainText(view, `:::plan_task{size="${size}"}\ntext ${size}\n:::`)
        );
        pasted[`text ${size}`] = taskSizes(view.state.doc);
        if (view.state.doc.textContent.includes(`text ${size}`)) kept.push(`text ${size}`);
      };
      for (const size of refused) paste(size);
      for (const { written } of set) paste(written);
    },
    { blockSchema: manifest }
  );
  const want: Record<string, Record<string, unknown>> = {};
  for (const size of refused) {
    want[`html ${size}`] = {};
    want[`text ${size}`] = {};
  }
  for (const { written, minutes } of set) {
    want[`html ${written}`] = { [`html ${written}`]: minutes };
    want[`text ${written}`] = { [`text ${written}`]: minutes };
  }
  expect(pasted).toEqual(want);
  expect(kept).toEqual(Object.keys(want));
});

test("this manifest's editor loads a stored size in the plain count and the `<n>m` form, and refuses one in hours", async () => {
  const reader = await createHeadlessProof({ blockSchema: manifest });
  for (const written of ["90", "90m"]) {
    const markdown = `:::plan_task{#task size="${written}"}\nninety\n:::`;
    expect(taskSizes(reader.parseMarkdown(markdown))).toEqual({ ninety: 90 });
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        handle.setMarkdown(markdown);
        expect(taskSizes(view.state.doc)).toEqual({ ninety: 90 });
      },
      { blockSchema: manifest }
    );
  }
  const hours = ':::plan_task{#task size="1h30m"}\nninety\n:::';
  expect(() => reader.parseMarkdown(hours)).toThrow(
    `must be a whole number of minutes from 1 to ${MINUTES_ATTRIBUTE_MAX}`
  );
  // The live editor's load draws a typed block it refuses as its lines (remarkLiveTypedBlocks).
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown(hours);
      expect(taskSizes(view.state.doc)).toEqual({});
      expect(view.state.doc.textContent).toContain('size="1h30m"');
    },
    { blockSchema: manifest }
  );
});

test("this manifest's editor loads a stored size as its count, in the `<n>m` form and outside the bound", async () => {
  const stored = [
    ':::plan_task{#ninety size="90m"}\nninety\n:::',
    ':::plan_task{#zero size="0m"}\nzero\n:::',
    `:::plan_task{#above size="${MINUTES_ATTRIBUTE_MAX + 1}m"}\nabove\n:::`,
  ].join("\n\n");
  for (const access of ["edit", "read"] as const) {
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        handle.setMarkdown(stored);
        expect(taskSizes(view.state.doc)).toEqual({
          ninety: 90,
          zero: 0,
          above: MINUTES_ATTRIBUTE_MAX + 1,
        });
      },
      { blockSchema: manifest, access }
    );
  }
});
