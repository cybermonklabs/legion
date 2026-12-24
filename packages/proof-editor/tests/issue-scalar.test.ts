import { expect, test } from "bun:test";
import { EditorState } from "@milkdown/kit/prose/state";
import { Window } from "happy-dom";
import { assertCreatable, type BlockSchema, typedBlockSpec } from "../src/block-schema";
import { createHeadlessProof } from "../src/lib-headless";
import { createTypedBlockCommands } from "../src/typed-block-commands";
import { withMarksEditor } from "./marks-editor";
import { pasteHtml, pastePlainText, withHTMLElementGlobal } from "./paste";

const issueSchema = {
  version: 18,
  types: [
    {
      name: "plan_task",
      content: "paragraph+",
      render: "host",
      attributes: { issue: { kind: "issue", since: 17, creatable_since: 18 } },
    },
  ],
} as const satisfies BlockSchema;
const reference = "dispatch://ACME-2";
const markdown = `:::plan_task{#child issue="${reference}"}\nBuild the parser.\n:::\n`;
const invalid = [
  "",
  "ACME-2",
  "dispatch://acme-2",
  "dispatch://ACME-02",
  "dispatch://ACME-0",
  "dispatch://ACME-2/",
  "dispatch://ACME-2/spec",
  "dispatch://ACME-2/spec#b-build",
  "dispatch://ACME-2/ask/a1",
  "dispatch://ACME-2/plan",
  "dispatch://ACME-2/steps",
  "dispatch://ACME-2/verification",
  "dispatch://ACME-2/conversation",
  "dispatch://ACME-2/log",
  "dispatch://ACME-2@v1",
  "dispatch://ACME-2?tab=plan",
  "dispatch://ACME-2#b-build",
  "dispatch://ACME-2.",
  " dispatch://ACME-2",
  "dispatch://ACME-2 ",
  "see dispatch://ACME-2",
  "dispatch://ACME-2 dispatch://ACME-3",
  "https://dispatch.example/issues/ACME-2",
];

test("an issue scalar roundtrips and command and paste may name a different child", async () => {
  const proof = await createHeadlessProof({ blockSchema: issueSchema });
  const parsed = proof.parseMarkdown(markdown);
  expect(parsed.child(0).attrs.issue).toBe(reference);
  expect(proof.serializeMarkdown(parsed)).toBe(markdown);
  const documentRef = "dispatch://ACME-1/artifact/plan-md";
  let state = EditorState.create({ schema: proof.schema, doc: parsed });
  const commands = createTypedBlockCommands({
    blockSchema: issueSchema,
    documentRef,
    getState: () => state,
    dispatch: (tr) => {
      state = state.apply(tr);
    },
  });
  expect(commands.setBlockAttributes("child", { issue: "dispatch://ACME-3" })).toBe(true);
  expect(state.doc.child(0).attrs.issue).toBe("dispatch://ACME-3");
  const rule = typedBlockSpec(issueSchema.types[0], undefined, 18, { documentRef }).parseDOM?.[0];
  if (rule === undefined || !("tag" in rule) || rule.getAttrs === undefined) {
    throw new Error("the issue scalar has no DOM attribute parse rule");
  }
  const window = new Window();
  const section = window.document.createElement("section");
  section.setAttribute("data-proof-block-attr-issue", reference);
  expect(rule.getAttrs(section as unknown as HTMLElement)).toMatchObject({ issue: reference });
  for (const value of invalid) {
    expect(() =>
      proof.parseMarkdown(`:::plan_task{#child issue="${value}"}\nBuild.\n:::\n`)
    ).toThrow("is not an issue");
    const before = state.doc;
    expect(() => commands.setBlockAttributes("child", { issue: value })).toThrow("is not an issue");
    expect(state.doc).toBe(before);
    section.setAttribute("data-proof-block-attr-issue", value);
    expect(rule.getAttrs(section as unknown as HTMLElement)).toBe(false);
  }
  for (const issue of [true, [reference]]) {
    expect(() => commands.setBlockAttributes("child", { issue })).toThrow(
      "must be an issue reference"
    );
  }
  await window.happyDOM.close();
});

test("the reader keeps issue but creates none before the writer release and uses a null default", async () => {
  const staged = { ...issueSchema, version: 17 };
  const proof = await createHeadlessProof({ blockSchema: staged });
  const read = proof.parseMarkdown(markdown);
  expect(read.child(0).attrs.issue).toBe(reference);
  expect(() => assertCreatable(staged, read.content)).toThrow();
  expect(
    proof.parseMarkdown(":::plan_task{#plain}\nBuild.\n:::\n").child(0).attrs.issue
  ).toBeNull();
  const writer = await createHeadlessProof({ blockSchema: issueSchema });
  expect(() => assertCreatable(issueSchema, writer.parseMarkdown(markdown).content)).not.toThrow();
  expect(
    writer.parseMarkdown(":::plan_task{#plain}\nBuild.\n:::\n").child(0).attrs.issue
  ).toBeNull();
});

test("live markdown and HTML paste preserve another child's issue only in a writer editor", async () => {
  const documentRef = "dispatch://ACME-1/artifact/plan-md";
  await withMarksEditor(
    "Before",
    ({ handle, view }) => {
      withHTMLElementGlobal(() => pastePlainText(view, markdown));
      const issues: unknown[] = [];
      view.state.doc.descendants((node) => {
        if (node.type.name === "plan_task") issues.push(node.attrs.issue);
      });
      expect(issues).toContain(reference);
      expect(handle.insertTypedBlock("plan_task", { issue: "dispatch://ACME-3" })).toBe(true);
      withHTMLElementGlobal(() =>
        pasteHtml(
          view,
          '<section data-proof-block-type="plan_task" data-proof-block-attr-issue="dispatch://ACME-4"><p>Build another parser.</p></section>'
        )
      );
      const pasted: unknown[] = [];
      view.state.doc.descendants((node) => {
        if (node.type.name === "plan_task") pasted.push(node.attrs.issue);
      });
      expect(pasted).toContain("dispatch://ACME-4");
    },
    { blockSchema: issueSchema, documentRef }
  );
  const staged = { ...issueSchema, version: 17 };
  await withMarksEditor(
    "Before",
    ({ handle, view }) => {
      expect(() => withHTMLElementGlobal(() => pastePlainText(view, markdown))).toThrow();
      expect(() => handle.setMarkdown(markdown)).toThrow();
      expect(() => handle.insertTypedBlock("plan_task", { issue: reference })).toThrow();
      withHTMLElementGlobal(() =>
        pasteHtml(
          view,
          `<section data-proof-block-type="plan_task" data-proof-block-attr-issue="${reference}"><p>Keep this text.</p></section>`
        )
      );
      expect(view.state.doc.textContent).toContain("Keep this text.");
      view.state.doc.descendants((node) => {
        expect(node.type.name).not.toBe("plan_task");
      });
    },
    { blockSchema: staged, documentRef }
  );
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown(markdown);
      expect(view.state.doc.child(0).attrs.issue).toBe(reference);
    },
    { blockSchema: staged, documentRef, access: "read" }
  );
});
