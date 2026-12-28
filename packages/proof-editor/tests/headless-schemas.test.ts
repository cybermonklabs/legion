import { expect, test } from "bun:test";
import { editorViewCtx, marksCtx, nodesCtx, remarkStringifyOptionsCtx } from "@milkdown/core";
import { Clock, Container, Ctx, type MilkdownPlugin } from "@milkdown/ctx";
import {
  type Mark,
  MarkType,
  NodeType,
  type Node as ProseMirrorNode,
  Schema,
} from "@milkdown/kit/prose/model";
import {
  type MarkdownNode,
  type MarkSchema,
  type NodeSchema,
  ParserState,
  SerializerState,
} from "@milkdown/kit/transformer";
import { schema as commonmarkSchema, linkAttr } from "@milkdown/preset-commonmark";
import { schema as gfmSchema } from "@milkdown/preset-gfm";
import remarkGfm from "remark-gfm";
import remarkParse from "remark-parse";
import remarkStringify from "remark-stringify";
import { unified } from "unified";
import { dispatchHrefAttribute } from "../src/dispatch-links";
import {
  commonmarkMarks,
  commonmarkNodes,
  gfmMarks,
  gfmNodes,
} from "../src/editor/schema/headless-schemas";
import { withDomWindow } from "./dom-window";
import { withHTMLElementGlobal } from "./paste";

type Spec = NodeSchema | MarkSchema;
type Named<S extends Spec> = readonly (readonly [string, S])[];

interface PresetSpecs {
  readonly nodes: Named<NodeSchema>;
  readonly marks: Named<MarkSchema>;
}

async function presetSpecs(plugins: readonly MilkdownPlugin[]): Promise<PresetSpecs> {
  const ctx = new Ctx(new Container(), new Clock());
  ctx.inject(nodesCtx, []);
  ctx.inject(marksCtx, []);
  ctx.inject(remarkStringifyOptionsCtx, { handlers: {}, encode: [] } as never);
  ctx.inject(editorViewCtx, {} as never);
  for (const plugin of new Set(plugins)) {
    const runner = plugin(ctx);
    if (typeof runner === "function") await runner();
  }
  ctx.set(linkAttr.key, (mark) => dispatchHrefAttribute(mark.attrs.href));
  return {
    nodes: ctx.get(nodesCtx) as unknown as Named<NodeSchema>,
    marks: ctx.get(marksCtx) as unknown as Named<MarkSchema>,
  };
}

function composed<S extends Spec>(...lists: Named<S>[]): [string, S][] {
  const out: [string, S][] = [];
  for (const [name, spec] of lists.flat()) {
    const at = out.findIndex(([known]) => known === name);
    if (at === -1) out.push([name, spec]);
    else out[at] = [name, spec];
  }
  return out;
}

const names = (list: Named<Spec>) => list.map(([name]) => name);

function schemaOf(nodes: Named<NodeSchema>, marks: Named<MarkSchema>): Schema {
  return new Schema({
    nodes: Object.fromEntries(nodes) as never,
    marks: Object.fromEntries(marks) as never,
  });
}

const CORPUS = `# Heading one

Paragraph with *emphasis*, _underscored_, **strong**, __doubled__, \`code\`, ~~struck~~, a [link](https://example.com "Title"), a [dispatch link](dispatch://ACME-1), an ![image](https://example.com/a.png "Image title"), inline <b>html</b>, a footnote[^1] and a hard\\
break.

> Quoted *text*
> over two lines

\`\`\`ts
const x = 1;
\`\`\`

    indented code

---

- bullet one
- bullet two
  - nested

3. third
4. fourth

* [ ] open task
* [x] done task

1. spread item

2. spread item two

| Left | Center | Right | None |
| :--- | :----: | ----: | ---- |
| a | b | c | d |

## Heading two

[^1]: The note.
`;

const DOM_FIXTURE = [
  "<p>p</p>",
  "<h1>h</h1>",
  '<h2 id="h">h</h2>',
  "<h3>h</h3>",
  "<h4>h</h4>",
  "<h5>h</h5>",
  "<h6>h</h6>",
  "<br>",
  '<span data-type="hardbreak"> </span>',
  "<blockquote><p>q</p></blockquote>",
  '<pre data-language="ts"><code>c</code></pre>',
  "<pre><code>c</code></pre>",
  "<hr>",
  '<img src="a.png" alt="alt" title="t">',
  '<img src="b.png" alt="only alt">',
  '<ul data-spread="true"><li>a</li></ul>',
  "<ul><li>a</li></ul>",
  '<ol start="3" data-spread="false"><li>a</li></ol>',
  "<ol><li>a</li></ol>",
  '<li data-label="1." data-list-type="ordered" data-spread="true">a</li>',
  '<li data-item-type="task" data-checked="true" data-label="•" data-list-type="bullet">a</li>',
  '<li data-item-type="task" data-checked="false">a</li>',
  '<li data-item-type="task">a</li>',
  '<span data-type="html" data-value="&lt;b&gt;">x</span>',
  '<span data-type="html">x</span>',
  '<table><tr data-is-header=""><th data-proof-text-align="center" colspan="2" data-colwidth="10,20">a</th></tr><tr><td style="text-align: right" rowspan="2">b</td><td data-colwidth="5,6">c</td><td data-proof-text-align="justify">d</td></tr></table>',
  "<table><tr><th>x</th></tr><tr><td>y</td></tr></table>",
  '<dl data-type="footnote_definition" data-label="n"><dt>n</dt><dd><p>x</p></dd></dl>',
  '<sup data-type="footnote_reference" data-label="n">n</sup>',
  '<a href="https://example.com" title="t">a</a>',
  '<a href="dispatch://ACME-1">a</a>',
  "<em>e</em>",
  "<i>i</i>",
  '<b style="font-weight: normal">b</b>',
  "<b>b</b>",
  "<strong>s</strong>",
  "<code>c</code>",
  "<del>d</del>",
].join("");

const SVG_NAMESPACE = "http://www.w3.org/2000/svg";

function svgMirror(document: Document, node: Node): Node {
  if (node.nodeType !== node.ELEMENT_NODE) return node.cloneNode();
  const element = node as Element;
  const mirror = document.createElementNS(SVG_NAMESPACE, element.localName);
  for (const { name, value } of element.attributes) mirror.setAttribute(name, value);
  for (const child of element.childNodes) mirror.append(svgMirror(document, child));
  return mirror;
}

const STYLE_VALUES = ["italic", "bold", "line-through", "normal", "400", "700", "bolder", ""];

const VALIDATE_SAMPLES: unknown[] = [null, undefined, 1, "x", true, [1, 2], [1, "a"], {}];

function attempt(run: () => unknown): string {
  try {
    return JSON.stringify(run()) ?? "undefined";
  } catch (error) {
    return `throws ${error instanceof Error ? error.constructor.name : typeof error}`;
  }
}

function describeArgument(value: unknown): unknown {
  if (value instanceof NodeType || value instanceof MarkType) return `type:${value.name}`;
  if (value !== null && typeof value === "object" && "toJSON" in value) {
    return (value as { toJSON(): unknown }).toJSON();
  }
  return value;
}

function recorder(schema: Schema, methods: readonly string[]) {
  const calls: unknown[] = [];
  const state: Record<string, unknown> = { schema };
  for (const method of methods) {
    state[method] = (...args: unknown[]) => {
      calls.push([method, ...args.map(describeArgument)]);
      return state;
    };
  }
  return { state, calls };
}

const PARSER_METHODS = [
  "openNode",
  "closeNode",
  "addNode",
  "openMark",
  "closeMark",
  "addText",
  "next",
  "injectRoot",
];
const SERIALIZER_METHODS = ["openNode", "closeNode", "addNode", "withMark", "closeMark", "next"];

function mdastNodes(markdown: string): MarkdownNode[] {
  const processor = unified().use(remarkParse).use(remarkGfm);
  const out: MarkdownNode[] = [];
  const walk = (node: MarkdownNode) => {
    out.push(node);
    for (const child of node.children ?? []) walk(child);
  };
  walk(processor.runSync(processor.parse(markdown)) as unknown as MarkdownNode);
  const cell = (isHeader: boolean, align: string | null): MarkdownNode => ({
    type: "tableCell",
    isHeader,
    align,
    children: [{ type: "text", value: "x" } as MarkdownNode],
  });
  out.push(cell(true, "center"), cell(false, null), {
    type: "tableRow",
    isHeader: true,
    align: ["left", null],
    children: [cell(false, null), cell(false, null)],
  });
  return out;
}

interface Pair<T> {
  readonly copy: T;
  readonly preset: T;
}

interface Fixtures {
  readonly copySchema: Schema;
  readonly presetSchema: Schema;
  readonly nodes: Pair<ProseMirrorNode>[];
  readonly marks: Pair<{ mark: Mark; node: ProseMirrorNode }>[];
  readonly mdast: MarkdownNode[];
  readonly elements: HTMLElement[];
}

function same(differences: string[], where: string, copy: string, preset: string): void {
  if (copy !== preset) differences.push(`${where}: copy ${copy}, preset ${preset}`);
}

function compareSpec(
  differences: string[],
  where: string,
  copy: Spec,
  preset: Spec,
  fixtures: Fixtures,
  kind: "node" | "mark"
): void {
  const functional = new Set(["attrs", "parseDOM", "toDOM", "parseMarkdown", "toMarkdown"]);
  const keys = [...new Set([...Object.keys(copy), ...Object.keys(preset)])].filter(
    (key) => !functional.has(key)
  );
  const copyFields = copy as unknown as Record<string, unknown>;
  const presetFields = preset as unknown as Record<string, unknown>;
  for (const key of keys) {
    const left = copyFields[key];
    const right = presetFields[key];
    if (typeof left === "function" || typeof right === "function") {
      same(
        differences,
        `${where}.${key}`,
        attempt(() => (left as (...args: unknown[]) => unknown)?.()),
        attempt(() => (right as (...args: unknown[]) => unknown)?.())
      );
    } else {
      same(differences, `${where}.${key}`, JSON.stringify(left), JSON.stringify(right));
    }
  }

  const copyAttrs = copy.attrs ?? {};
  const presetAttrs = preset.attrs ?? {};
  same(
    differences,
    `${where}.attrs keys`,
    JSON.stringify(Object.keys(copyAttrs)),
    JSON.stringify(Object.keys(presetAttrs))
  );
  for (const name of Object.keys(presetAttrs)) {
    const left = copyAttrs[name];
    const right = presetAttrs[name];
    if (left === undefined || right === undefined) continue;
    same(
      differences,
      `${where}.attrs.${name}.default`,
      JSON.stringify(left.default),
      JSON.stringify(right.default)
    );
    same(
      differences,
      `${where}.attrs.${name}.hasDefault`,
      String("default" in left),
      String("default" in right)
    );
    if (typeof left.validate === "function" || typeof right.validate === "function") {
      for (const sample of VALIDATE_SAMPLES) {
        same(
          differences,
          `${where}.attrs.${name}.validate(${JSON.stringify(sample)})`,
          attempt(() => (left.validate as (value: unknown) => void)(sample)),
          attempt(() => (right.validate as (value: unknown) => void)(sample))
        );
      }
    } else {
      same(
        differences,
        `${where}.attrs.${name}.validate`,
        JSON.stringify(left.validate),
        JSON.stringify(right.validate)
      );
    }
  }

  const copyRules = (copy.parseDOM ?? []) as unknown as readonly Record<string, unknown>[];
  const presetRules = (preset.parseDOM ?? []) as unknown as readonly Record<string, unknown>[];
  same(
    differences,
    `${where}.parseDOM.length`,
    String(copyRules.length),
    String(presetRules.length)
  );
  presetRules.forEach((right, index) => {
    const left = copyRules[index];
    if (left === undefined) return;
    const fields = [...new Set([...Object.keys(left), ...Object.keys(right)])];
    for (const field of fields) {
      if (field === "getAttrs" || field === "clearMark") continue;
      if (typeof left[field] === "function" || typeof right[field] === "function") {
        for (const element of fixtures.elements) {
          same(
            differences,
            `${where}.parseDOM[${index}].${field}(${element.outerHTML})`,
            attempt(() => (left[field] as (dom: HTMLElement) => unknown)(element)),
            attempt(() => (right[field] as (dom: HTMLElement) => unknown)(element))
          );
        }
      } else {
        same(
          differences,
          `${where}.parseDOM[${index}].${field}`,
          JSON.stringify(left[field]),
          JSON.stringify(right[field])
        );
      }
    }
    const leftGet = left.getAttrs as ((input: unknown) => unknown) | undefined;
    const rightGet = right.getAttrs as ((input: unknown) => unknown) | undefined;
    same(differences, `${where}.parseDOM[${index}].getAttrs`, typeof leftGet, typeof rightGet);
    if (leftGet !== undefined && rightGet !== undefined) {
      if (typeof right.tag === "string") {
        const matching = fixtures.elements.filter((element) =>
          element.matches(right.tag as string)
        );
        if (matching.length === 0) {
          differences.push(`${where}.parseDOM[${index}]: no fixture element matches ${right.tag}`);
        }
        for (const element of matching) {
          same(
            differences,
            `${where}.parseDOM[${index}].getAttrs(${element.outerHTML})`,
            attempt(() => leftGet(element)),
            attempt(() => rightGet(element))
          );
        }
      } else {
        for (const value of STYLE_VALUES) {
          same(
            differences,
            `${where}.parseDOM[${index}].getAttrs(${JSON.stringify(value)})`,
            attempt(() => leftGet(value)),
            attempt(() => rightGet(value))
          );
        }
      }
    }
    const leftClear = left.clearMark as ((mark: unknown) => unknown) | undefined;
    const rightClear = right.clearMark as ((mark: unknown) => unknown) | undefined;
    same(differences, `${where}.parseDOM[${index}].clearMark`, typeof leftClear, typeof rightClear);
    if (leftClear !== undefined && rightClear !== undefined) {
      for (const markName of ["strong", "emphasis", "link"]) {
        const mark = { type: { name: markName } };
        same(
          differences,
          `${where}.parseDOM[${index}].clearMark(${markName})`,
          attempt(() => leftClear(mark)),
          attempt(() => rightClear(mark))
        );
      }
    }
  });

  const name = where.split(" ").at(-1) ?? where;
  if (kind === "node") {
    const nodes = fixtures.nodes.filter(({ preset: node }) => node.type.name === name);
    if (nodes.length === 0) differences.push(`${where}: no fixture node of this type`);
    for (const { copy: copyNode, preset: presetNode } of nodes) {
      const at = JSON.stringify(presetNode.toJSON());
      const leftDOM = (copy as NodeSchema).toDOM;
      const rightDOM = (preset as NodeSchema).toDOM;
      same(differences, `${where}.toDOM`, typeof leftDOM, typeof rightDOM);
      if (leftDOM && rightDOM) {
        same(
          differences,
          `${where}.toDOM(${at})`,
          attempt(() => leftDOM(copyNode)),
          attempt(() => rightDOM(presetNode))
        );
      }
      const leftText = (copy as NodeSchema).leafText;
      const rightText = (preset as NodeSchema).leafText;
      same(differences, `${where}.leafText`, typeof leftText, typeof rightText);
      if (leftText && rightText) {
        same(
          differences,
          `${where}.leafText(${at})`,
          attempt(() => leftText(copyNode)),
          attempt(() => rightText(presetNode))
        );
      }
      same(
        differences,
        `${where}.toMarkdown.match(${at})`,
        attempt(() => (copy as NodeSchema).toMarkdown.match(copyNode)),
        attempt(() => (preset as NodeSchema).toMarkdown.match(presetNode))
      );
      const left = recorder(fixtures.copySchema, SERIALIZER_METHODS);
      const right = recorder(fixtures.presetSchema, SERIALIZER_METHODS);
      (copy as NodeSchema).toMarkdown.runner(left.state as never, copyNode);
      (preset as NodeSchema).toMarkdown.runner(right.state as never, presetNode);
      same(
        differences,
        `${where}.toMarkdown.runner(${at})`,
        JSON.stringify(left.calls),
        JSON.stringify(right.calls)
      );
    }
  } else {
    const marks = fixtures.marks.filter(({ preset: { mark } }) => mark.type.name === name);
    if (marks.length === 0) differences.push(`${where}: no fixture mark of this type`);
    for (const { copy: copyMark, preset: presetMark } of marks) {
      const at = JSON.stringify(presetMark.mark.toJSON());
      const leftDOM = (copy as MarkSchema).toDOM;
      const rightDOM = (preset as MarkSchema).toDOM;
      same(differences, `${where}.toDOM`, typeof leftDOM, typeof rightDOM);
      if (leftDOM && rightDOM) {
        same(
          differences,
          `${where}.toDOM(${at})`,
          attempt(() => leftDOM(copyMark.mark, true)),
          attempt(() => rightDOM(presetMark.mark, true))
        );
      }
      same(
        differences,
        `${where}.toMarkdown.match(${at})`,
        attempt(() => (copy as MarkSchema).toMarkdown.match(copyMark.mark)),
        attempt(() => (preset as MarkSchema).toMarkdown.match(presetMark.mark))
      );
      const left = recorder(fixtures.copySchema, SERIALIZER_METHODS);
      const right = recorder(fixtures.presetSchema, SERIALIZER_METHODS);
      const leftReturn = attempt(() =>
        (copy as MarkSchema).toMarkdown.runner(left.state as never, copyMark.mark, copyMark.node)
      );
      const rightReturn = attempt(() =>
        (preset as MarkSchema).toMarkdown.runner(
          right.state as never,
          presetMark.mark,
          presetMark.node
        )
      );
      same(differences, `${where}.toMarkdown.runner returns (${at})`, leftReturn, rightReturn);
      same(
        differences,
        `${where}.toMarkdown.runner(${at})`,
        JSON.stringify(left.calls),
        JSON.stringify(right.calls)
      );
    }
  }

  const copyParse = copy.parseMarkdown;
  const presetParse = preset.parseMarkdown;
  let matched = 0;
  for (const node of fixtures.mdast) {
    const at = JSON.stringify({ ...node, children: undefined, position: undefined });
    const leftMatch = attempt(() => copyParse.match(node));
    same(
      differences,
      `${where}.parseMarkdown.match(${at})`,
      leftMatch,
      attempt(() => presetParse.match(node))
    );
    if (leftMatch !== "true") continue;
    matched++;
    const typeFrom = (schema: Schema) =>
      kind === "node" ? schema.nodes[name] : schema.marks[name];
    const left = recorder(fixtures.copySchema, PARSER_METHODS);
    const right = recorder(fixtures.presetSchema, PARSER_METHODS);
    const leftReturn = attempt(() =>
      copyParse.runner(left.state as never, node, typeFrom(fixtures.copySchema) as never)
    );
    const rightReturn = attempt(() =>
      presetParse.runner(right.state as never, node, typeFrom(fixtures.presetSchema) as never)
    );
    same(differences, `${where}.parseMarkdown.runner returns (${at})`, leftReturn, rightReturn);
    same(
      differences,
      `${where}.parseMarkdown.runner(${at})`,
      JSON.stringify(left.calls),
      JSON.stringify(right.calls)
    );
  }
  if (matched === 0 && name !== "doc") {
    differences.push(`${where}: no fixture Markdown node matches its parser`);
  }
}

function pairedNodes(copy: ProseMirrorNode, preset: ProseMirrorNode): Pair<ProseMirrorNode>[] {
  const left: ProseMirrorNode[] = [copy];
  const right: ProseMirrorNode[] = [preset];
  copy.descendants((node) => {
    left.push(node);
  });
  preset.descendants((node) => {
    right.push(node);
  });
  return right.map((node, index) => ({ copy: left[index] as ProseMirrorNode, preset: node }));
}

const EXTRA_NODES = [
  { type: "heading", attrs: { id: "chosen", level: 3 }, content: [{ type: "text", text: "H" }] },
  { type: "hardbreak", attrs: { isInline: true } },
  { type: "image", attrs: { src: "a.png", alt: "", title: "" } },
  { type: "html", attrs: { value: "<i>" } },
  {
    type: "table_cell",
    attrs: { colspan: 2, rowspan: 3, colwidth: [10, 20], alignment: "center" },
    content: [{ type: "paragraph" }],
  },
  {
    type: "table_header",
    attrs: { colspan: 1, rowspan: 1, colwidth: null, alignment: "none" },
    content: [{ type: "paragraph" }],
  },
  {
    type: "list_item",
    attrs: { label: "2.", listType: "ordered", spread: false, checked: null },
    content: [{ type: "paragraph" }],
  },
  { type: "code_block", attrs: { language: "" } },
  {
    type: "paragraph",
    content: [
      { type: "text", text: "a" },
      { type: "hardbreak", attrs: { isInline: false } },
    ],
  },
];

async function fixturesFor(presets: PresetSpecs, copies: PresetSpecs): Promise<Fixtures> {
  const presetSchema = schemaOf(presets.nodes, presets.marks);
  const copySchema = schemaOf(copies.nodes, copies.marks);
  const processor = unified().use(remarkParse).use(remarkGfm);
  const presetDoc = (
    ParserState.create(presetSchema, processor as never) as (md: string) => ProseMirrorNode
  )(CORPUS);
  const copyDoc = (
    ParserState.create(copySchema, processor as never) as (md: string) => ProseMirrorNode
  )(CORPUS);
  const nodes = pairedNodes(copyDoc, presetDoc);
  for (const json of EXTRA_NODES) {
    nodes.push({ copy: copySchema.nodeFromJSON(json), preset: presetSchema.nodeFromJSON(json) });
  }
  const marks: Pair<{ mark: Mark; node: ProseMirrorNode }>[] = [];
  for (const { copy, preset } of nodes) {
    preset.marks.forEach((mark, index) => {
      const copyMark = copy.marks[index];
      if (copyMark !== undefined)
        marks.push({ copy: { mark: copyMark, node: copy }, preset: { mark, node: preset } });
    });
  }
  return { copySchema, presetSchema, nodes, marks, mdast: mdastNodes(CORPUS), elements: [] };
}

test("each headless copy of a Milkdown preset node and mark matches the preset", async () => {
  const commonmarkOnly = await presetSpecs(commonmarkSchema);
  const both = await presetSpecs([...commonmarkSchema, ...gfmSchema]);

  expect(names(commonmarkNodes), "the commonmark preset's nodes, in order").toEqual(
    names(commonmarkOnly.nodes)
  );
  expect(names(commonmarkMarks), "the commonmark preset's marks, in order").toEqual(
    names(commonmarkOnly.marks)
  );
  const copies: PresetSpecs = {
    nodes: composed<NodeSchema>(commonmarkNodes, gfmNodes),
    marks: composed<MarkSchema>(commonmarkMarks, gfmMarks),
  };
  expect(names(copies.nodes), "the two presets' nodes, in order").toEqual(names(both.nodes));
  expect(names(copies.marks), "the two presets' marks, in order").toEqual(names(both.marks));

  const differences: string[] = [];
  await withDomWindow(async (window) => {
    const document = window.document as unknown as Document;
    const container = document.createElement("div");
    container.innerHTML = DOM_FIXTURE;
    const svg = document.createElementNS(SVG_NAMESPACE, "svg");
    for (const child of container.children) svg.append(svgMirror(document, child));
    const foreign = [...svg.querySelectorAll("*")];
    expect(foreign.length, "the fixture holds non-HTML elements").toBeGreaterThan(0);
    expect(
      foreign.filter((element) => element instanceof window.HTMLElement).length,
      "none of the non-HTML fixture elements is an HTMLElement"
    ).toBe(0);
    const fixtures = {
      ...(await fixturesFor(both, copies)),
      elements: [...container.querySelectorAll("*"), ...foreign] as unknown as HTMLElement[],
    };
    const [root] = fixtures.nodes;
    if (root === undefined) throw new Error("UNKNOWN: the corpus parsed to no document");
    same(
      differences,
      "the corpus parsed by each schema",
      JSON.stringify(root.copy.toJSON()),
      JSON.stringify(root.preset.toJSON())
    );
    const writer = unified().use(remarkGfm).use(remarkStringify);
    const write = (schema: Schema, doc: ProseMirrorNode) =>
      (SerializerState.create(schema, writer as never) as (doc: ProseMirrorNode) => string)(doc);
    same(
      differences,
      "the corpus written by each schema",
      JSON.stringify(write(fixtures.copySchema, root.copy)),
      JSON.stringify(write(fixtures.presetSchema, root.preset))
    );
    withHTMLElementGlobal(() => {
      for (const [name, copy] of commonmarkNodes) {
        const preset = commonmarkOnly.nodes.find(([known]) => known === name)?.[1];
        if (preset === undefined) continue;
        compareSpec(differences, `commonmark node ${name}`, copy, preset, fixtures, "node");
      }
      for (const [name, copy] of commonmarkMarks) {
        const preset = commonmarkOnly.marks.find(([known]) => known === name)?.[1];
        if (preset === undefined) continue;
        compareSpec(differences, `commonmark mark ${name}`, copy, preset, fixtures, "mark");
      }
      for (const [name, copy] of gfmNodes) {
        const preset = both.nodes.find(([known]) => known === name)?.[1];
        if (preset === undefined) continue;
        compareSpec(differences, `gfm node ${name}`, copy, preset, fixtures, "node");
      }
      for (const [name, copy] of gfmMarks) {
        const preset = both.marks.find(([known]) => known === name)?.[1];
        if (preset === undefined) continue;
        compareSpec(differences, `gfm mark ${name}`, copy, preset, fixtures, "mark");
      }
    });
  });
  expect(differences, differences.slice(0, 40).join("\n")).toEqual([]);
});
