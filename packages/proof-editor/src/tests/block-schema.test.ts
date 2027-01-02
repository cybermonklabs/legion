import { DISPATCH_BLOCK_POINTER_VALUES } from "@legion/contracts";
import { MINUTES_ATTRIBUTE_MAX } from "@legion/contracts/dispatch-api-limits";
import { DOMParser, DOMSerializer, Schema } from "@milkdown/kit/prose/model";
import { EditorState } from "@milkdown/kit/prose/state";
import { yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import * as Y from "yjs";
import minutesAttributeValues from "../../../contracts/fixtures/minutes-attribute-values.json";
import { withMarksEditor } from "../../tests/marks-editor.js";
import { pasteHtml, pastePlainText, withHTMLElementGlobal } from "../../tests/paste.js";
import {
  type BlockSchema,
  type BlockTypeSchema,
  typedBlockSpec,
  validateBlockSchema,
} from "../block-schema.js";
import { createHeadlessProof } from "../lib-headless.js";
import { createTypedBlockCommands } from "../typed-block-commands.js";
import { test } from "./harness.js";

function assert(condition: boolean, message: string): asserts condition {
  if (!condition) throw new Error(message);
}

const blockSchema = {
  version: 1,
  types: [
    {
      name: "callout",
      content: "paragraph+",
      render: "host",
      attributes: {
        kind: { kind: "enum", choices: ["note", "warning"], default: "note" },
        title: { kind: "string", default: "" },
      },
    },
    {
      name: "transcript",
      content: "block+",
      render: "host",
      attributes: {},
    },
    {
      name: "ask",
      content: "paragraph+ bullet_list?",
      render: "host",
      attributes: {},
    },
  ],
} as const;

console.log("\n=== Block schema ===");

await test("headless Proof registers a typed block and round-trips its remark-directive form", async () => {
  let id = 0;
  const proof = await createHeadlessProof({ blockId: () => `b-${++id}`, blockSchema });
  const markdown = ':::callout{#callout-1 kind="warning" title="Read this"}\nBody text.\n:::\n';
  const doc = proof.parseMarkdown(markdown);
  const callout = doc.child(0);
  assert(callout.type.name === "callout", `parsed node type = ${callout.type.name}`);
  assert(callout.attrs.blockId === "callout-1", `callout id = ${callout.attrs.blockId}`);
  assert(callout.attrs.kind === "warning", `callout kind = ${callout.attrs.kind}`);
  assert(callout.attrs.title === "Read this", `callout title = ${callout.attrs.title}`);
  assert(proof.serializeMarkdown(doc) === markdown, "typed block markdown did not round-trip");
});

await test("a host drawing of a headless typed block keeps the block's copy attributes", async () => {
  const proof = await createHeadlessProof({
    blockId: () => "callout-id",
    blockSchema,
    renderBlock: () =>
      ["section", {}, ["header", {}, "H"], ["div", { "data-proof-block-content": "" }, 0]] as never,
  });
  const node = proof
    .parseMarkdown(':::callout{kind="warning" title="Risk"}\nCareful.\n:::')
    .child(0);
  assert(node.type.name === "callout", `parsed node type = ${node.type.name}`);
  assert(node.attrs.blockId === "callout-id", `callout id = ${node.attrs.blockId}`);
  const drawn = JSON.stringify(proof.schema.nodes.callout.spec.toDOM!(node));
  const expected = JSON.stringify([
    "section",
    {
      "data-proof-block-attr-kind": "warning",
      "data-proof-block-attr-title": "Risk",
      "data-block-id": node.attrs.blockId,
    },
    ["header", {}, "H"],
    ["div", { "data-proof-block-content": "" }, 0],
  ]);
  assert(drawn === expected, `host-drawn toDOM = ${drawn}`);
});

const serverOwnedSchema = {
  version: 1,
  types: [
    {
      name: "ask",
      content: "paragraph+",
      render: "host",
      attributes: {
        state: {
          kind: "enum",
          choices: ["open", "answered", "resolved"],
          default: "open",
          server: true,
        },
        answered_by: { kind: "actor", server: true },
        answered_at: { kind: "timestamp", server: true },
        selected: { kind: "string[]", server: true },
        answer: { kind: "string", server: true },
      },
    },
  ],
} as const;

await test("headless Proof preserves explicitly supplied server-owned attributes", async () => {
  const proof = await createHeadlessProof({ blockSchema: serverOwnedSchema });
  const markdown = [
    ':::ask{#ask-1 state="answered" answered_by="actor-1" answered_at="2026-09-12T13:00:00Z" selected="[]" answer="Ship it"}',
    "Which option?",
    ":::",
    "",
  ].join("\n");
  const doc = proof.parseMarkdown(markdown);
  const ask = doc.child(0);
  assert(ask.attrs.state === "answered", `ask state = ${ask.attrs.state}`);
  assert(ask.attrs.answered_by === "actor-1", `answered_by = ${ask.attrs.answered_by}`);
  assert(
    ask.attrs.answered_at === "2026-09-12T13:00:00Z",
    `answered_at = ${ask.attrs.answered_at}`
  );
  assert(
    JSON.stringify(ask.attrs.selected) === "[]",
    `selected = ${JSON.stringify(ask.attrs.selected)}`
  );
  assert(ask.attrs.answer === "Ship it", `answer = ${ask.attrs.answer}`);
  assert(proof.serializeMarkdown(doc) === markdown, "server-owned attributes did not round-trip");
});

await test("headless Proof round-trips non-empty server-owned string arrays", async () => {
  const proof = await createHeadlessProof({ blockSchema: serverOwnedSchema });
  const paragraph = proof.schema.nodes.paragraph.create(null, proof.schema.text("Which option?"));
  const ask = proof.schema.nodes.ask.create(
    {
      blockId: "ask-1",
      state: "answered",
      answered_by: "actor-1",
      answered_at: "2026-09-12T13:00:00Z",
      selected: ["Ship"],
      answer: "Ship it",
    },
    paragraph
  );
  const markdown = proof.serializeMarkdown(proof.schema.nodes.doc.create(null, ask));
  const parsed = proof.parseMarkdown(markdown).child(0);
  assert(
    JSON.stringify(parsed.attrs.selected) === '["Ship"]',
    `selected = ${JSON.stringify(parsed.attrs.selected)}`
  );
  assert(
    proof.serializeMarkdown(proof.parseMarkdown(markdown)) === markdown,
    "server string array did not round-trip"
  );
});

await test("headless Proof omits unset server-owned attributes that have no schema default", async () => {
  const proof = await createHeadlessProof({ blockSchema: serverOwnedSchema });
  const markdown = [':::ask{#ask-1 state="open"}', "Which option?", ":::", ""].join("\n");
  const ask = proof.parseMarkdown(markdown).child(0);
  assert(ask.attrs.answered_by === undefined, `answered_by = ${ask.attrs.answered_by}`);
  assert(ask.attrs.answered_at === undefined, `answered_at = ${ask.attrs.answered_at}`);
  assert(ask.attrs.selected === undefined, `selected = ${JSON.stringify(ask.attrs.selected)}`);
  assert(ask.attrs.answer === undefined, `answer = ${ask.attrs.answer}`);
  assert(
    proof.serializeMarkdown(proof.parseMarkdown(markdown)) === markdown,
    "unset server attrs did not round-trip"
  );
});
await test("headless Proof round-trips a typed block with arbitrary block children", async () => {
  let id = 0;
  const proof = await createHeadlessProof({ blockId: () => `b-${++id}`, blockSchema });
  const markdown = [
    ":::transcript{#transcript-1}",
    "Opening paragraph.",
    "",
    "* First point",
    "* Second point",
    "",
    "```ts",
    "const answer = 42;",
    "```",
    "",
    "> Quoted context.",
    ":::",
    "",
  ].join("\n");
  const doc = proof.parseMarkdown(markdown);
  const transcript = doc.child(0);
  assert(transcript.type.name === "transcript", `parsed node type = ${transcript.type.name}`);
  const serialized = proof.serializeMarkdown(doc);
  assert(
    serialized === markdown,
    `block+ typed block markdown did not round-trip: ${JSON.stringify(serialized)}`
  );
});

await test("headless Proof accepts a paragraph sequence followed by an optional bullet list", async () => {
  let id = 0;
  const proof = await createHeadlessProof({ blockId: () => `b-${++id}`, blockSchema });
  const markdown = [
    ":::ask{#ask-1}",
    "Which option?",
    "",
    "* First option",
    "* Second option",
    ":::",
    "",
  ].join("\n");
  const doc = proof.parseMarkdown(markdown);
  const ask = doc.child(0);
  assert(ask.type.name === "ask", `parsed node type = ${ask.type.name}`);
  const serialized = proof.serializeMarkdown(doc);
  assert(
    serialized === markdown,
    `paragraph+ bullet_list? typed block markdown did not round-trip: ${JSON.stringify(serialized)}`
  );
});

await test("headless Proof round-trips directive-like content in fenced code blocks", async () => {
  const proof = await createHeadlessProof({ blockSchema });
  for (const markdown of [
    "```md\n::: {.callout}\n```\n",
    '```md\n:::callout{#callout-1 kind="warning" title="Read this"}\n```\n',
  ]) {
    assert(
      proof.serializeMarkdown(proof.parseMarkdown(markdown)) === markdown,
      `fenced directive-like code did not round-trip: ${JSON.stringify(markdown)}`
    );
  }
});
await test("headless Proof accepts directive-like content in indented code blocks", async () => {
  const proof = await createHeadlessProof({ blockSchema });
  const doc = proof.parseMarkdown("    ::: {.callout}\n");
  assert(doc.child(0).type.name === "code_block", `parsed node type = ${doc.child(0).type.name}`);
});
await test("headless Proof rejects Pandoc fenced div syntax outside code blocks", async () => {
  const proof = await createHeadlessProof({ blockSchema });
  let thrown: unknown;
  try {
    proof.parseMarkdown("::: {.callout}\nBody text.\n:::\n");
  } catch (error) {
    thrown = error;
  }
  assert(thrown instanceof Error, "Pandoc fenced div syntax did not fail");
  assert(
    thrown instanceof Error &&
      thrown.message ===
        "line 1: typed block directives use :::name{...}; Pandoc fenced divs and malformed directives are not supported",
    `Pandoc fenced div error = ${(thrown as Error).message}`
  );
});
await test("headless Proof reads directive-shaped prose inside a line back as literal text", async () => {
  const proof = await createHeadlessProof({ blockSchema });
  const cases = [
    ["held since 16:25Z\n", "held since 16:25Z"],
    ["see :note[value] here\n", "see :note[value] here"],
    [":note[value] opens the line\n", ":note[value] opens the line"],
    ["ratio a:b, lines :176-177\n", "ratio a:b, lines :176-177"],
  ] as const;
  for (const [markdown, text] of cases) {
    const doc = proof.parseMarkdown(markdown);
    assert(doc.childCount === 1, `${JSON.stringify(markdown)} parsed to ${doc.childCount} blocks`);
    assert(
      doc.child(0).type.name === "paragraph",
      `${JSON.stringify(markdown)} parsed to ${doc.child(0).type.name}`
    );
    assert(
      doc.textContent === text,
      `${JSON.stringify(markdown)} text = ${JSON.stringify(doc.textContent)}`
    );
  }
  const strong = proof.parseMarkdown("held since **16:25Z**\n").child(0).child(1);
  assert(strong.text === "16:25Z", `strong text = ${JSON.stringify(strong.text)}`);
  assert(
    strong.marks.some((mark) => mark.type.name === "strong"),
    "inline marks survive around the colon"
  );
});
await test("headless Proof rejects line-start leaf and text directives the way the document service does", async () => {
  const proof = await createHeadlessProof({ blockSchema });
  const cases = [
    ["::note{value}\n", "line 1: leaf directives (::name) are not supported"],
    ["text\n::note\nmore\n", "line 2: leaf directives (::name) are not supported"],
    [":callout{#block-1}\n", "line 1: text directives (:name{...}) are not supported"],
    ["- ::note\n", "line 1: leaf directives (::name) are not supported"],
  ] as const;
  for (const [markdown, message] of cases) {
    let thrown: unknown;
    try {
      proof.parseMarkdown(markdown);
    } catch (error) {
      thrown = error;
    }
    assert(
      thrown instanceof Error,
      `unsupported directive ${JSON.stringify(markdown)} did not fail`
    );
    assert(
      thrown instanceof Error && thrown.message === message,
      `unsupported directive ${JSON.stringify(markdown)} error = ${(thrown as Error).message}`
    );
  }
});

await test("headless Proof rejects a content rule naming an unknown node type", async () => {
  let thrown: unknown;
  try {
    await createHeadlessProof({
      blockSchema: {
        version: 1,
        types: [
          {
            name: "invalid",
            content: "unknown_block+",
            render: "host",
            attributes: {},
          },
        ],
      } as unknown as BlockSchema,
    });
  } catch (error) {
    thrown = error;
  }
  assert(thrown instanceof Error, "unknown content rule did not fail schema creation");
  assert(
    thrown instanceof Error && thrown.message.includes("No node type or group 'unknown_block'"),
    `unknown content rule error = ${(thrown as Error).message}`
  );
});

const decision: BlockTypeSchema = {
  name: "ask",
  content: "paragraph+",
  render: "host",
  attributes: {
    urgency: { kind: "enum", choices: ["low", "med", "high"], default: "med" },
    multiple: { kind: "bool", default: false },
    state: { kind: "enum", choices: ["open", "answered"], default: "open", server: true },
    selected: { kind: "string[]", default: [], server: true },
  },
};

function typedSchema(type: BlockTypeSchema, renderBlock?: Parameters<typeof typedBlockSpec>[1]) {
  return new Schema({
    nodes: {
      doc: { content: "block+" },
      paragraph: { content: "text*", group: "block", toDOM: () => ["p", 0] },
      text: {},
      [type.name]: typedBlockSpec(type, renderBlock),
    },
  });
}

function outerAttrs(spec: unknown): Record<string, unknown> {
  assert(Array.isArray(spec) && typeof spec[1] === "object", `toDOM = ${JSON.stringify(spec)}`);
  return (spec as [string, Record<string, unknown>])[1];
}

function section(attrs: Record<string, string>) {
  return { getAttribute: (name: string) => attrs[name] ?? null } as unknown as HTMLElement;
}

await test("a typed block carries its client-owned attributes through HTML, and never its server-owned ones", async () => {
  const host = (node: { type: { name: string } }) =>
    [
      "section",
      { "data-proof-block-type": node.type.name, class: "host" },
      ["header", {}, "chrome"],
      ["div", {}, 0],
    ] as never;
  for (const renderBlock of [undefined, host]) {
    const schema = typedSchema(decision, renderBlock);
    const node = schema.nodes.ask.create(
      { urgency: "high", multiple: true, state: "answered", selected: ["A"], blockId: "decision" },
      schema.nodes.paragraph.create(null, schema.text("Which one?"))
    );
    const attrs = outerAttrs(schema.nodes.ask.spec.toDOM!(node));
    const label = renderBlock ? "host renderer" : "default renderer";
    assert(
      attrs["data-proof-block-attr-urgency"] === "high",
      `${label}: urgency DOM attr = ${JSON.stringify(attrs)}`
    );
    assert(
      attrs["data-proof-block-attr-multiple"] === "true",
      `${label}: multiple DOM attr = ${JSON.stringify(attrs)}`
    );
    assert(
      !("data-proof-block-attr-state" in attrs) && !("data-proof-block-attr-selected" in attrs),
      `${label}: server-owned attrs reached the DOM: ${JSON.stringify(attrs)}`
    );
    assert(
      attrs["data-block-id"] === "decision",
      `${label}: block id DOM attr = ${JSON.stringify(attrs)}`
    );
  }

  const rule = typedSchema(decision).nodes.ask.spec.parseDOM![0] as {
    getAttrs: (dom: HTMLElement) => Record<string, unknown> | false | null;
  };
  const parsed = rule.getAttrs(
    section({
      "data-proof-block-attr-urgency": "high",
      "data-proof-block-attr-multiple": "true",
      "data-proof-block-attr-state": "answered",
      "data-proof-block-attr-selected": '["A"]',
    })
  );
  assert(parsed !== false && parsed !== null, "the typed block rule did not match its own section");
  assert(
    parsed!.urgency === "high" && parsed!.multiple === true,
    `parsed client attrs = ${JSON.stringify(parsed)}`
  );
  assert(
    !("state" in parsed!) && !("selected" in parsed!),
    `parsed server-owned attrs from HTML: ${JSON.stringify(parsed)}`
  );
  const bare = rule.getAttrs(section({}));
  assert(
    bare !== false && bare !== null && !("urgency" in bare),
    `a section with no attrs parsed as ${JSON.stringify(bare)}`
  );
  assert(
    rule.getAttrs(section({ "data-proof-block-attr-urgency": "urgent" })) === false,
    "a value the schema refuses was parsed as the typed block"
  );
});

await test("a pasted rendered typed block reads its content hole, not its header", async () => {
  const header = { textContent: "ask urgency med multiple false" } as unknown as HTMLElement;
  const content = { textContent: "Which one?" } as unknown as HTMLElement;
  const rendered = {
    children: [header, content],
    querySelector: (selector: string) =>
      selector === "[data-proof-block-content]" ? content : null,
  } as unknown as HTMLElement;
  const legacy = {
    querySelector: () => null,
  } as unknown as HTMLElement;
  const rule = typedSchema(decision).nodes.ask.spec.parseDOM![0] as {
    contentElement?: (dom: HTMLElement) => HTMLElement;
  };
  assert(
    typeof rule.contentElement === "function",
    "the typed block parse rule has no contentElement"
  );
  assert(
    rule.contentElement!(rendered) === content,
    "the pasted typed block read its header as content"
  );
  assert(
    rule.contentElement!(legacy) === legacy,
    "a typed block without a content hole did not read its section"
  );
});

const pointerSchema = {
  version: 1,
  types: [
    { name: "requirement", content: "paragraph+", render: "host", attributes: {} },
    {
      name: "claim",
      content: "paragraph+",
      render: "host",
      attributes: { serves: { kind: "block[]", targets: ["requirement"] } },
    },
    blockSchema.types[0],
  ],
} as const;

const planTaskSchema = {
  version: 1,
  types: [
    {
      name: "plan_task",
      content: "paragraph+",
      render: "host",
      attributes: {
        needs: { kind: "block[]", targets: ["plan_task"] },
        parent: { kind: "block[]" },
      },
    },
  ],
} as const;

function thrownBy(run: () => unknown): Error | undefined {
  try {
    run();
  } catch (error) {
    return error as Error;
  }
  return undefined;
}

await test("minutes attributes parse, edit and serialize whole minutes", async () => {
  const schemaWithDefault = (value?: string | boolean | number): BlockSchema => ({
    version: 1,
    types: [
      {
        name: "timed",
        content: "paragraph+",
        render: "host",
        attributes: {
          duration: value === undefined ? { kind: "minutes" } : { kind: "minutes", default: value },
        },
      },
    ],
  });
  const minutesSchema = schemaWithDefault();
  const proof = await createHeadlessProof({ blockSchema: minutesSchema });
  const markdown = (value: string) => `:::timed{#timed-1 duration="${value}"}\nBody.\n:::\n`;
  const { valid, invalid: invalidWritten } = minutesAttributeValues;
  for (const { written, minutes } of valid) {
    const doc = proof.parseMarkdown(markdown(written));
    assert(doc.child(0).attrs.duration === minutes, `${written} did not parse to ${minutes}`);
    const json = proof.schema.nodeFromJSON(JSON.parse(JSON.stringify(doc.toJSON())));
    const canonical = proof.serializeMarkdown(json);
    assert(canonical === markdown(String(minutes)), `${written} serialized as ${canonical}`);
    assert(
      proof.parseMarkdown(canonical).child(0).attrs.duration === minutes,
      `${written} did not read back as ${minutes}`
    );
  }
  for (const value of [1, 45, MINUTES_ATTRIBUTE_MAX]) {
    const schema = schemaWithDefault(value);
    const defaults = await createHeadlessProof({ blockSchema: schema });
    const doc = defaults.parseMarkdown(":::timed{#timed-1}\nBody.\n:::\n");
    assert(doc.child(0).attrs.duration === value, `numeric default ${value} was lost`);
    assert(
      defaults.serializeMarkdown(doc) === markdown(String(value)),
      `numeric default ${value} did not serialize as the plain integer`
    );
  }
  let state = EditorState.create({
    schema: proof.schema,
    doc: proof.parseMarkdown(markdown("45")),
  });
  const commands = createTypedBlockCommands({
    blockSchema: minutesSchema,
    getState: () => state,
    dispatch: (tr) => {
      state = state.apply(tr);
    },
  });
  for (const value of [120, 90, MINUTES_ATTRIBUTE_MAX, 1]) {
    assert(commands.setBlockAttributes("timed-1", { duration: value }), "minutes edit was refused");
    const serialized = proof.serializeMarkdown(state.doc);
    assert(
      serialized === markdown(String(value)) &&
        proof.parseMarkdown(serialized).child(0).attrs.duration === value,
      `edited duration ${value} did not round-trip`
    );
  }
  for (const value of invalidWritten) {
    const error = thrownBy(() => proof.parseMarkdown(markdown(value.replaceAll("\n", "&#xA;"))));
    assert(error?.message.includes('"duration"') === true, `accepted written minutes ${value}`);
  }
  for (const value of [
    0,
    -0,
    -1,
    1.5,
    NaN,
    Infinity,
    -Infinity,
    MINUTES_ATTRIBUTE_MAX + 1,
    "90",
    "45m",
    true,
  ]) {
    const before = state.doc;
    const commandError = thrownBy(() =>
      commands.setBlockAttributes("timed-1", { duration: value })
    );
    assert(
      commandError?.message.includes('"duration"') === true,
      `accepted minutes state ${value}`
    );
    assert(state.doc.eq(before), `refused minutes ${value} changed the document`);
    const schema = schemaWithDefault(value);
    const defaultError = thrownBy(() => validateBlockSchema(schema));
    assert(
      defaultError?.message.includes('"duration"') === true,
      `accepted minutes default ${value}`
    );
    const invalid = proof.schema.nodeFromJSON({
      ...before.toJSON(),
      content: [{ ...before.child(0).toJSON(), attrs: { blockId: "timed-1", duration: value } }],
    });
    const serializeError = thrownBy(() => proof.serializeMarkdown(invalid));
    const held = typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
    assert(
      held
        ? serializeError === undefined &&
            proof.serializeMarkdown(invalid) === markdown(String(value))
        : serializeError?.message.includes('"duration"') === true,
      `serialized minutes ${value}`
    );
  }

  await withMarksEditor(
    markdown("45"),
    ({ handle, view }) => {
      const container = document.createElement("div");
      for (const { written, minutes } of valid) {
        handle.setMarkdown(markdown(written));
        assert(view.state.doc.child(0).attrs.duration === minutes, `live parse of ${written}`);
        assert(handle.setBlockAttributes("timed-1", { duration: minutes }), "live minutes edit");
        const canonical = handle.getMarkdown();
        assert(canonical === markdown(String(minutes)), `live serialization of ${written}`);
        container.replaceChildren(
          DOMSerializer.fromSchema(view.state.schema).serializeFragment(view.state.doc.content, {
            document,
          })
        );
        const element = container.querySelector("section")!;
        assert(
          element.getAttribute("data-proof-block-attr-duration") === String(minutes),
          `DOM carried other minutes for ${written}`
        );
        const parsed = DOMParser.fromSchema(view.state.schema).parse(container);
        assert(parsed.child(0).attrs.duration === minutes, `DOM round trip of ${written}`);
        const html = container.innerHTML;
        handle.setMarkdown("");
        withHTMLElementGlobal(() => pasteHtml(view, html));
        assert(
          view.state.doc.child(0).type.name === "timed" &&
            view.state.doc.child(0).attrs.duration === minutes,
          `HTML clipboard changed minutes for ${written}`
        );
        handle.setMarkdown("");
        pastePlainText(view, markdown(written));
        assert(
          view.state.doc.child(0).type.name === "timed" &&
            view.state.doc.child(0).attrs.duration === minutes,
          `Markdown clipboard changed minutes for ${written}`
        );
      }
      const element = container.querySelector("section")!;
      for (const value of invalidWritten) {
        element.setAttribute("data-proof-block-attr-duration", value);
        const refused = DOMParser.fromSchema(view.state.schema).parse(container);
        assert(refused.child(0).type.name !== "timed", `DOM accepted minutes ${value}`);
      }
    },
    { blockSchema: minutesSchema, proofMarks: false }
  );

  const defaultSchema = schemaWithDefault(45);
  const withDefaults = await createHeadlessProof({ blockSchema: defaultSchema });
  await withMarksEditor(
    ":::timed{#timed-1}\nBody.\n:::\n",
    ({ handle, view, ydoc }) => {
      assert(view.state.doc.child(0).attrs.duration === 45, "initial numeric default was not 45");
      assert(handle.setBlockAttributes("timed-1", { duration: 1 }), "explicit 1 edit was refused");
      const fromJSON = withDefaults.schema.nodeFromJSON(
        JSON.parse(JSON.stringify(view.state.doc.toJSON()))
      );
      assert(fromJSON.child(0).attrs.duration === 1, "JSON replaced explicit 1 with default 45");
      const reloaded = new Y.Doc();
      try {
        Y.applyUpdate(reloaded, Y.encodeStateAsUpdate(ydoc));
        const fromYjs = yXmlFragmentToProseMirrorRootNode(
          reloaded.getXmlFragment("prosemirror"),
          withDefaults.schema
        );
        assert(fromYjs.child(0).attrs.duration === 1, "Yjs replaced explicit 1 with default 45");
        assert(
          withDefaults.serializeMarkdown(fromYjs) === markdown("1"),
          "Yjs 1 did not serialize as the plain integer"
        );
      } finally {
        reloaded.destroy();
      }
      const canonical = handle.getMarkdown();
      assert(canonical === markdown("1"), "live serialization replaced explicit 1 with default 45");
      assert(
        withDefaults.parseMarkdown(canonical).child(0).attrs.duration === 1,
        "Markdown replaced explicit 1 with default 45"
      );
      handle.setMarkdown(canonical);
      assert(
        view.state.doc.child(0).attrs.duration === 1,
        "live Markdown parse replaced explicit 1 with default 45"
      );
      const container = document.createElement("div");
      container.appendChild(
        DOMSerializer.fromSchema(view.state.schema).serializeFragment(view.state.doc.content, {
          document,
        })
      );
      assert(
        container.querySelector("section")!.getAttribute("data-proof-block-attr-duration") === "1",
        "DOM did not carry explicit 1 as the plain integer"
      );
      assert(
        DOMParser.fromSchema(view.state.schema).parse(container).child(0).attrs.duration === 1,
        "DOM replaced explicit 1 with default 45"
      );
    },
    { blockSchema: defaultSchema, proofMarks: false }
  );
});

await test("a block pointer attribute reads and writes exactly the values the shared table accepts", async () => {
  const claims = await createHeadlessProof({ blockSchema: pointerSchema });
  const tasks = await createHeadlessProof({ blockSchema: planTaskSchema });
  for (const { value, ok, why, problem, attribute } of DISPATCH_BLOCK_POINTER_VALUES) {
    const name = attribute ?? "serves";
    const proof = attribute === undefined ? claims : tasks;
    const markdown =
      attribute === undefined
        ? `:::claim{#c1 serves="${value}"}\nBody.\n:::\n`
        : `:::plan_task{#t2 ${name}="${value}"}\nBody.\n:::\n`;
    if (ok) {
      const block = proof.parseMarkdown(markdown).child(0);
      const want = value === "" ? [] : value.split(" ");
      assert(
        JSON.stringify(block.attrs[name]) === JSON.stringify(want),
        `${why}: ${name} = ${JSON.stringify(block.attrs[name])}`
      );
      const expected = value === "" ? markdown.replace(`${name}=""`, name) : markdown;
      const written = proof.serializeMarkdown(proof.parseMarkdown(markdown));
      assert(
        written === expected,
        `${why}: wrote ${JSON.stringify(written)}, want ${JSON.stringify(expected)}`
      );
      assert(
        proof.serializeMarkdown(proof.parseMarkdown(written)) === written,
        `${why}: ${JSON.stringify(written)} did not read back`
      );
    } else {
      const error = thrownBy(() => proof.parseMarkdown(markdown));
      assert(error !== undefined, `${why}: ${JSON.stringify(value)} was accepted`);
      assert(error!.message.includes(`"${name}"`), `${why}: refusal = ${error!.message}`);
      assert(
        problem === undefined || error!.message.includes(problem),
        `${why}: refusal = ${error!.message}, want it to say ${problem}`
      );
    }
  }
});

const roleNeedSchema = {
  version: 25,
  types: [
    {
      ...planTaskSchema.types[0],
      attributes: {
        ...planTaskSchema.types[0].attributes,
        role: { kind: "string", since: 24, creatable_since: 25 },
        steps: { kind: "string" },
        owner: { kind: "string" },
        attests: { kind: "block[]", targets: ["plan_task"] },
        needs: {
          kind: "block[]",
          targets: ["plan_task"],
          scope: "document",
          issue_tree_creatable_since: 26,
        },
      },
    },
  ],
} as const;

const qualifiedTaskNeeds = [
  "dispatch://CORE-1/artifact/plan-md#b-build@v2",
  "dispatch://OTHER-2",
  "dispatch://OTHER-3/tasks/default/change",
];
const roleTaskMarkdown = `:::plan_task{#t1 role="implementer" needs="${qualifiedTaskNeeds.join(" ")}"}\nDo it.\n:::\n`;

await test("a plan task's serves reads and writes the address of a requirement of a conversation tree, which a claim's serves refuses", async () => {
  const node = "dispatch://requirement/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10";
  const servingSchema = {
    ...planTaskSchema,
    types: [
      {
        ...planTaskSchema.types[0],
        attributes: {
          ...planTaskSchema.types[0].attributes,
          serves: { kind: "block[]", targets: ["requirement"] },
        },
      },
    ],
  } as const;
  const tasks = await createHeadlessProof({ blockSchema: servingSchema });
  const markdown = `:::plan_task{#t1 serves="dispatch://CORE-1/spec#b-r1 ${node}"}\nBody.\n:::\n`;
  const block = tasks.parseMarkdown(markdown).child(0);
  assert(
    JSON.stringify(block.attrs.serves) === JSON.stringify(["dispatch://CORE-1/spec#b-r1", node]),
    `serves = ${JSON.stringify(block.attrs.serves)}`
  );
  assert(
    tasks.serializeMarkdown(tasks.parseMarkdown(markdown)) === markdown,
    "the address did not write back"
  );
  const claims = await createHeadlessProof({ blockSchema: pointerSchema });
  const error = thrownBy(() =>
    claims.parseMarkdown(`:::claim{#c1 serves="${node}"}\nBody.\n:::\n`)
  );
  assert(
    error?.message.includes(node) === true,
    `a claim's serves took ${node}: ${error?.message}`
  );
});

await test("the staged reader round-trips all written forms of a role task's needs", async () => {
  for (const readOnly of [true, false]) {
    const proof = await createHeadlessProof({ blockSchema: roleNeedSchema, readOnly });
    const doc = proof.parseMarkdown(roleTaskMarkdown);
    const block = doc.child(0);
    assert(block.type.name === "plan_task", `read the directive as ${block.type.name}`);
    assert(
      JSON.stringify(block.attrs.needs) === JSON.stringify(qualifiedTaskNeeds),
      `read needs as ${JSON.stringify(block.attrs.needs)}`
    );
    const json = proof.schema.nodeFromJSON(doc.toJSON());
    const written = proof.serializeMarkdown(json);
    assert(
      written.includes(`needs="${qualifiedTaskNeeds.join(" ")}"`),
      `changed the written references: ${written}`
    );
    assert(
      proof.serializeMarkdown(proof.parseMarkdown(written)) === written,
      "the serialized references did not read back"
    );
  }
});

await test("the Markdown reader confines issue and default task needs to role-based plan tasks", async () => {
  const proof = await createHeadlessProof({ blockSchema: roleNeedSchema });
  for (const attrs of [
    'steps="implementer" needs="dispatch://OTHER-2"',
    'role="implementer" owner="architect" needs="dispatch://OTHER-2"',
    'role="implementer" steps="implementer" needs="dispatch://OTHER-2/tasks/default/change"',
    'role="implementer" attests="dispatch://OTHER-2"',
    'role="implementer" parent="dispatch://OTHER-2"',
    'role="implementer" needs="dispatch://OTHER-2/tasks/default/"',
    'role="implementer" needs="dispatch://OTHER-2/tasks/default/change/more"',
    'role="implementer" needs="dispatch://OTHER-2/tasks/default/Change"',
    'role="implementer" needs="dispatch://OTHER-2 dispatch://OTHER-2"',
    'role="implementer" needs="dispatch://OTHER-2  dispatch://OTHER-3"',
  ]) {
    assert(
      thrownBy(() => proof.parseMarkdown(`:::plan_task{#t1 ${attrs}}\nDo it.\n:::\n`)) !==
        undefined,
      `accepted ${attrs}`
    );
  }
});

await test("the staged reader does not introduce qualified issue needs by editable import or paste", async () => {
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      const error = thrownBy(() => handle.setMarkdown(roleTaskMarkdown));
      assert(error?.message.includes("cannot write") === true, `editable import: ${error}`);
      pastePlainText(view, roleTaskMarkdown);
      assert(
        view.state.doc.child(0).type.name !== "plan_task",
        "the staged clipboard created a task with qualified issue needs"
      );
    },
    { blockSchema: roleNeedSchema, proofMarks: false }
  );
});

await test("Markdown paste creates qualified role needs when the schema enables them", async () => {
  await withMarksEditor(
    "",
    ({ view }) => {
      pastePlainText(view, roleTaskMarkdown);
      const block = view.state.doc.child(0);
      assert(block.type.name === "plan_task", `the clipboard created ${block.type.name}`);
      assert(
        JSON.stringify(block.attrs.needs) === JSON.stringify(qualifiedTaskNeeds),
        `the clipboard changed the needs to ${JSON.stringify(block.attrs.needs)}`
      );
    },
    { blockSchema: { ...roleNeedSchema, version: 26 }, proofMarks: false }
  );
});

await test("typed-block commands refuse a block pointer to a block of their document whose type it does not allow", async () => {
  const documentRef = "dispatch://CORE-1/spec";
  const ref = (id: string) => `${documentRef}#b-${id}`;
  const proof = await createHeadlessProof({ blockSchema: pointerSchema });
  const { schema } = proof;
  const paragraph = (id: string | null, text: string) =>
    schema.nodes.paragraph.create({ blockId: id }, schema.text(text));
  const doc = schema.nodes.doc.create(null, [
    schema.nodes.requirement.create({ blockId: "r1" }, paragraph(null, "Need.")),
    schema.nodes.callout.create({ blockId: "k1" }, paragraph(null, "Note.")),
    paragraph("p1", "Prose."),
    schema.nodes.claim.create({ blockId: "c1" }, paragraph(null, "Claim.")),
  ]);
  const commandsFor = (contextRef: string | undefined) => {
    let state = EditorState.create({ schema, doc });
    const commands = createTypedBlockCommands({
      blockSchema: pointerSchema,
      documentRef: contextRef,
      getState: () => state,
      dispatch: (tr) => {
        state = state.apply(tr);
      },
    });
    return { commands, state: () => state };
  };

  const allowed = commandsFor(documentRef);
  assert(
    allowed.commands.setBlockAttributes("c1", { serves: [ref("r1")] }),
    "a pointer to a requirement was not set"
  );
  const set = JSON.stringify(allowed.state().doc.child(3).attrs.serves);
  assert(set === JSON.stringify([ref("r1")]), `serves = ${set}`);

  for (const [target, type] of [
    ["p1", "paragraph"],
    ["k1", "callout"],
  ]) {
    const { commands, state } = commandsFor(documentRef);
    const error = thrownBy(() => commands.setBlockAttributes("c1", { serves: [ref(target)] }));
    assert(error !== undefined, `a pointer to the ${type} ${target} was set`);
    for (const word of ['"serves"', `"${type}"`, "requirement"]) {
      assert(
        error!.message.includes(word),
        `refusal of ${target} = ${error!.message}, want it to name ${word}`
      );
    }
    assert(state().doc.eq(doc), `the refused pointer to ${target} changed the document`);
  }

  const elsewhere = commandsFor(documentRef);
  assert(
    elsewhere.commands.setBlockAttributes("c1", {
      serves: ["dispatch://CORE-1/artifact/notes-md#b-p1"],
    }),
    "a pointer to another document was not set"
  );

  const unknown = commandsFor(undefined);
  assert(
    unknown.commands.setBlockAttributes("c1", { serves: [ref("p1")] }),
    "without documentRef, a pointer to p1 was not left to the server"
  );

  const malformed = commandsFor(documentRef);
  const error = thrownBy(() =>
    malformed.commands.setBlockAttributes("c1", {
      serves: ["dispatch://CORE-1/artifact/spec#b-r1"],
    })
  );
  assert(
    error !== undefined && error.message.includes('"serves"'),
    `a non-canonical pointer: ${error?.message}`
  );
  assert(malformed.state().doc.eq(doc), "the refused non-canonical pointer changed the document");
});

await test("a retype into a type whose block pointer allows fewer targets refuses a pointer the old type held", async () => {
  const documentRef = "dispatch://CORE-1/spec";
  const callout = `${documentRef}#b-k1`;
  const retypeSchema = {
    version: 1,
    types: [
      pointerSchema.types[0],
      {
        name: "loose",
        content: "paragraph+",
        render: "host",
        attributes: { serves: { kind: "block[]" } },
      },
      {
        name: "claim",
        content: "block+",
        render: "host",
        attributes: { serves: { kind: "block[]", targets: ["requirement"] } },
      },
      blockSchema.types[0],
    ],
  } as const;
  const proof = await createHeadlessProof({ blockSchema: retypeSchema });
  const { schema } = proof;
  const doc = schema.nodes.doc.create(null, [
    schema.nodes.callout.create(
      { blockId: "k1" },
      schema.nodes.paragraph.create(null, schema.text("Note."))
    ),
    schema.nodes.loose.create(
      { blockId: "c1", serves: [callout] },
      schema.nodes.paragraph.create(null, schema.text("Claim."))
    ),
  ]);
  let state = EditorState.create({ schema, doc });
  const commands = createTypedBlockCommands({
    blockSchema: retypeSchema,
    documentRef,
    getState: () => state,
    dispatch: (tr) => {
      state = state.apply(tr);
    },
  });
  const error = thrownBy(() => commands.retypeBlock("c1", "claim", { serves: [callout] }));
  assert(error !== undefined, "a retype into a claim kept its pointer at the callout");
  for (const word of ['"serves"', '"callout"', "requirement"]) {
    assert(error!.message.includes(word), `refusal = ${error!.message}, want it to name ${word}`);
  }
  assert(state.doc.eq(doc), "the refused retype changed the document");
});

await test("a pasted typed block carrying a refused block pointer is not read as the typed block", async () => {
  const rule = typedSchema(pointerSchema.types[1]).nodes.claim.spec.parseDOM![0] as {
    getAttrs: (dom: HTMLElement) => Record<string, unknown> | false | null;
  };
  const value = "dispatch://CORE-1/spec#b-x dispatch://CORE/artifact/handbook-md#b-y";
  const parsed = rule.getAttrs(section({ "data-proof-block-attr-serves": value }));
  assert(
    parsed !== false &&
      parsed !== null &&
      JSON.stringify(parsed.serves) === JSON.stringify(value.split(" ")),
    `parsed = ${JSON.stringify(parsed)}`
  );
  assert(
    rule.getAttrs(
      section({ "data-proof-block-attr-serves": "dispatch://CORE-1/artifact/spec#b-x" })
    ) === false,
    "a refused pointer was parsed as the typed block"
  );
});

const readingSchema = {
  version: 15,
  types: [
    {
      name: "ask",
      content: "paragraph+ bullet_list?",
      render: "host",
      attributes: {
        state: {
          kind: "enum",
          choices: ["open", "answered", "resolved"],
          default: "open",
          server: true,
        },
        invalid: { kind: "string", server: true, markdown: false },
        shaped: { kind: "block[]" },
      },
    },
    { name: "callout", content: "block+", render: "host", attributes: {} },
    {
      name: "decision",
      content: "block+",
      render: "host",
      attributes: {
        shaped: { kind: "block[]" },
        from_ask: { kind: "ask" },
        decided_by: { kind: "actor", server: true, markdown: false },
      },
    },
    {
      name: "reading",
      content: "paragraph+",
      render: "host",
      attributes: {},
      parents: ["decision", "ask"],
    },
  ],
} as const;

const askAddress = "dispatch://CORE-1/ask/0b6f4c0e-3d1a-4f5e-9a7b-2c8d1e0f3a4b";

await test("an ask attribute names one ask of an issue, and never a part of one", async () => {
  const proof = await createHeadlessProof({ blockSchema: readingSchema });
  const decision = proof
    .parseMarkdown(`:::decision{#d1 from_ask="${askAddress}"}\nWe ship on Friday.\n:::\n`)
    .child(0);
  assert(decision.attrs.from_ask === askAddress, `from_ask = ${decision.attrs.from_ask}`);
  for (const [value, reason] of [
    [`${askAddress}#b-q1`, "is a part of an ask"],
    ["dispatch://CORE/artifact/handbook-md/ask/a1#b-q1", "is a part of an ask"],
    [`${askAddress}#b-q1 5% more`, "is a part of an ask"],
    [`${askAddress}#b-q1 dispatch://CORE-1`, "is not an ask of an issue"],
    [`${askAddress}#b-`, "is not an ask of an issue"],
    ["dispatch://CORE-1/spec#b-x", "is not an ask of an issue"],
    ["dispatch://CORE/artifact/handbook-md/ask/a1", "is not an ask of an issue"],
    [`${askAddress}.`, "is not an ask of an issue"],
  ] as const) {
    const error = thrownBy(() =>
      proof.parseMarkdown(`:::decision{#d1 from_ask="${value}"}\nWe ship.\n:::\n`)
    );
    assert(
      error !== undefined && error.message.includes('"from_ask"') && error.message.includes(reason),
      `${value}: ${error?.message}, want it refused as one that ${reason}`
    );
  }
});

await test("an attribute markdown never carries is neither written into markdown nor read from it", async () => {
  const proof = await createHeadlessProof({ blockSchema: readingSchema });
  const claimed = proof.parseMarkdown(
    ':::decision{#d1 decided_by="user:mallory"}\nWe ship.\n:::\n\n:::ask{#a1 invalid="forged"}\nWhich day?\n:::\n'
  );
  assert(
    claimed.child(0).attrs.decided_by === undefined,
    `decided_by = ${claimed.child(0).attrs.decided_by}`
  );
  assert(
    claimed.child(1).attrs.invalid === undefined,
    `invalid = ${claimed.child(1).attrs.invalid}`
  );
  const { schema } = proof;
  const doc = schema.nodes.doc.create(null, [
    schema.nodes.decision.create(
      { blockId: "d1", decided_by: "user:alice" },
      schema.nodes.paragraph.create(null, schema.text("We ship."))
    ),
    schema.nodes.ask.create(
      { blockId: "a1", invalid: "unreadable" },
      schema.nodes.paragraph.create(null, schema.text("Which day?"))
    ),
  ]);
  const markdown = proof.serializeMarkdown(doc);
  assert(
    !markdown.includes("decided_by") && !markdown.includes("invalid"),
    `markdown = ${markdown}`
  );
});

await test("a reading stands only after the content of a decision or an ask, and in no node group", async () => {
  const proof = await createHeadlessProof({ blockSchema: readingSchema });
  const { schema } = proof;
  assert(
    schema.nodes.reading.spec.group === undefined,
    `reading group = ${schema.nodes.reading.spec.group}`
  );
  const paragraph = (text: string) => schema.nodes.paragraph.create(null, schema.text(text));
  const reading = () =>
    schema.nodes.reading.create({ blockId: "r1" }, paragraph("The agent reads it so."));
  const list = () =>
    schema.nodes.bullet_list.create(null, schema.nodes.list_item.create(null, paragraph("Friday")));
  schema.nodes.decision.createChecked({ blockId: "d1" }, [paragraph("We ship."), reading()]);
  schema.nodes.ask.createChecked({ blockId: "a1" }, [paragraph("Which day?"), reading()]);
  schema.nodes.ask.contentMatch.matchFragment(
    schema.nodes.ask.create({ blockId: "a1" }, [paragraph("Which day?"), list(), reading()]).content
  )?.validEnd || assert(false, "an ask closing its options with a reading breaks its content rule");
  for (const [name, build] of [
    [
      "a callout",
      () =>
        schema.nodes.callout.createChecked({ blockId: "k1" }, [paragraph("A note."), reading()]),
    ],
    ["the document", () => schema.nodes.doc.createChecked(null, [reading()])],
  ] as const) {
    assert(thrownBy(build) !== undefined, `a reading in ${name} was built`);
  }
  const misordered = schema.nodes.decision.create({ blockId: "d1" }, [
    reading(),
    paragraph("We ship."),
  ]).content;
  assert(
    schema.nodes.decision.contentMatch.matchFragment(misordered)?.validEnd !== true,
    "a decision opening with its reading keeps its content rule"
  );
  const markdown =
    "::::decision{#d1}\nWe ship on Friday.\n\n:::reading{#r1}\nThe agent reads it so.\n:::\n::::\n";
  const parsed = proof.parseMarkdown(markdown);
  const decision = parsed.child(0);
  assert(
    decision.type.name === "decision" && decision.lastChild?.type.name === "reading",
    `parsed = ${parsed.toString()}`
  );
  assert(
    proof.serializeMarkdown(parsed) === markdown,
    `the decision did not round-trip: ${JSON.stringify(proof.serializeMarkdown(parsed))}`
  );
});

await test("an ask or a decision holding readings is built from a shared document whatever order they stand in", async () => {
  const proof = await createHeadlessProof({ blockSchema: readingSchema });
  const { schema } = proof;
  const paragraph = (text: string) => schema.nodes.paragraph.create(null, schema.text(text));
  const reading = schema.nodes.reading.create(
    { blockId: "r1" },
    paragraph("The agent reads it so.")
  );
  for (const name of ["ask", "decision"] as const) {
    const built = schema.nodes[name].createChecked({ blockId: "b1" }, [
      paragraph("Which day?"),
      reading,
      paragraph("An afterthought."),
    ]);
    assert(
      built.childCount === 3 && built.child(1).type.name === "reading",
      `${name} = ${built.toString()}`
    );
  }
  assert(
    thrownBy(() =>
      schema.nodes.decision.createChecked({ blockId: "d1" }, [schema.text("loose")])
    ) !== undefined,
    "a decision holding text was built"
  );
});

await test("a command and a paste refuse a shaped pointer or an ask of another issue than the document's", async () => {
  const documentRef = "dispatch://CORE-1/spec";
  const proof = await createHeadlessProof({ blockSchema: readingSchema });
  const { schema } = proof;
  const doc = schema.nodes.doc.create(null, [
    schema.nodes.decision.create(
      { blockId: "d1" },
      schema.nodes.paragraph.create({ blockId: "p1" }, schema.text("We ship."))
    ),
  ]);
  const commandsFor = () => {
    let state = EditorState.create({ schema, doc });
    const commands = createTypedBlockCommands({
      blockSchema: readingSchema,
      documentRef,
      getState: () => state,
      dispatch: (tr) => {
        state = state.apply(tr);
      },
    });
    return { commands, state: () => state };
  };
  const own = commandsFor();
  assert(
    own.commands.setBlockAttributes("d1", {
      shaped: ["dispatch://CORE-1/artifact/notes-md#b-x"],
      from_ask: askAddress,
    }),
    "a pointer and an ask of the document's issue were not set"
  );
  for (const [attrs, word] of [
    [{ shaped: ["dispatch://CORE-2/spec#b-x"] }, "CORE-2"],
    [{ from_ask: "dispatch://CORE-2/ask/a1" }, "CORE-2"],
  ] as const) {
    const { commands, state } = commandsFor();
    const error = thrownBy(() => commands.setBlockAttributes("d1", attrs));
    assert(
      error !== undefined && error.message.includes(word) && error.message.includes("CORE-1"),
      `${JSON.stringify(attrs)}: ${error?.message}`
    );
    assert(state().doc.eq(doc), `the refused ${JSON.stringify(attrs)} changed the document`);
  }
  const rule = typedBlockSpec(readingSchema.types[2], undefined, 5, { documentRef })
    .parseDOM![0] as { getAttrs: (dom: HTMLElement) => Record<string, unknown> | false | null };
  assert(
    rule.getAttrs(section({ "data-proof-block-attr-shaped": "dispatch://CORE-1/spec#b-x" })) !==
      false,
    "a pasted pointer of the document's issue was refused"
  );
  assert(
    rule.getAttrs(section({ "data-proof-block-attr-shaped": "dispatch://CORE-2/spec#b-x" })) ===
      false,
    "a pasted pointer of another issue was read as the typed block"
  );
  assert(
    rule.getAttrs(section({ "data-proof-block-attr-from_ask": "dispatch://CORE-2/ask/a1" })) ===
      false,
    "a pasted ask of another issue was read as the typed block"
  );
  assert(
    rule.getAttrs(section({ "data-proof-block-attr-from_ask": `${askAddress}#b-q1` })) === false,
    "a pasted part of an ask was read as the typed block"
  );
});

await test("a plan task command takes or refuses each attribute row of the shared table, and only a block[] attribute is a parent", async () => {
  const proof = await createHeadlessProof({ blockSchema: planTaskSchema });
  let state = EditorState.create({
    schema: proof.schema,
    doc: proof.parseMarkdown(":::plan_task{#t2}\nDo it.\n:::\n"),
  });
  const commands = createTypedBlockCommands({
    blockSchema: planTaskSchema,
    getState: () => state,
    dispatch: (tr) => {
      state = state.apply(tr);
    },
  });
  const rows = DISPATCH_BLOCK_POINTER_VALUES.filter((row) => row.attribute !== undefined);
  assert(rows.length > 0, "the shared table holds no row of an attribute's own rule");
  for (const { attribute, value, ok, why, problem } of rows) {
    const pointers = value === "" ? [] : value.split(" ");
    if (ok) {
      assert(
        commands.setBlockAttributes("t2", { [attribute!]: pointers }),
        `${why}: the command refused it`
      );
    } else {
      const error = thrownBy(() => commands.setBlockAttributes("t2", { [attribute!]: pointers }));
      assert(
        error !== undefined && (problem === undefined || error.message.includes(problem)),
        `${why}: the command answered ${error?.message}`
      );
    }
  }
  for (const kind of ["string", "string[]"] as const) {
    const refused = {
      version: 1,
      types: [
        {
          name: "plan_task",
          content: "paragraph+",
          render: "host",
          attributes: { parent: { kind } },
        },
      ],
    };
    const invalid = thrownBy(() => validateBlockSchema(refused as unknown as BlockSchema));
    assert(
      invalid?.message.includes("places a block in its tree, so it must be a block[] attribute") ===
        true,
      `a ${kind} parent: ${invalid?.message}`
    );
  }
});
