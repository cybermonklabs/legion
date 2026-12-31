import { readFileSync } from "node:fs";
import { join } from "node:path";
import { createHeadlessProof, withBlockIds } from "@legion/proof-editor/headless";
import type {
  AttributeSpec,
  Attrs,
  MarkType,
  NodeType,
  Node as ProseMirrorNode,
} from "prosemirror-model";
import { yjsUpdateOf } from "./engine.ts";

const command =
  "cd packages/envoy/internal/dispatch/pmdoc/gen && bun browser-attributes.ts > ../testdata/browser-attributes.json";
const blockSchema = JSON.parse(
  readFileSync(join(import.meta.dir, "..", "schema", "blocks.json"), "utf8")
);
const { schema } = await createHeadlessProof({ blockSchema });
const node = (
  name: string,
  attrs: Record<string, unknown> | null,
  children?: ProseMirrorNode[]
) => {
  const type = schema.nodes[name];
  if (!type) throw new Error(`Browser attributes fixture: unknown node type ${name}`);
  return type.createChecked(attrs, children);
};
const suggestion = schema.marks.proofSuggestion;
if (!suggestion) throw new Error("Browser attributes fixture: missing proofSuggestion mark");
const paragraph = (...children: ProseMirrorNode[]) => node("paragraph", null, children);
const tasks = [true, false].map((checked) =>
  node("list_item", { label: "•", listType: "bullet", spread: false, checked }, [
    paragraph(schema.text(checked ? "checked" : "unchecked")),
  ])
);

const fixtures = [
  capture(
    "suggestion",
    paragraph(
      schema.text("suggested text", [
        suggestion.create({
          id: "suggestion-1",
          kind: "insert",
          by: "editor",
          content: "replacement text",
          status: "pending",
          createdAt: "2026-01-01T00:00:00Z",
        }),
      ])
    )
  ),
  capture("task-items", node("bullet_list", { spread: false }, tasks)),
  capture(
    "image-title",
    paragraph(
      node("image", {
        src: "https://example.com/image.png",
        alt: "An example image",
        title: "Image title",
      })
    )
  ),
  capture(
    "table-colwidth",
    node("table", null, [
      node("table_header_row", null, [
        node("table_header", { colwidth: [120] }, [paragraph(schema.text("Header"))]),
      ]),
      node("table_row", null, [
        node("table_cell", { colwidth: [120] }, [paragraph(schema.text("Cell"))]),
      ]),
    ])
  ),
];

function capture(name: string, block: ProseMirrorNode) {
  let blockNumber = 0;
  const mint = () => `b-${String(++blockNumber).padStart(6, "0")}`;
  const doc = withBlockIds(node("doc", null, [block]), mint);
  return { name, yjs_update_v1_b64: yjsUpdateOf(doc), pm_json: doc.toJSON() };
}

const values = ["other", true, false, 2, [120]];

function allows({ default: standard, validate }: AttributeSpec, value: unknown) {
  if (standard != null) return typeof value === typeof standard && value !== standard;
  if (typeof validate !== "function")
    return !validate || validate.split("|").includes(typeof value);
  try {
    validate(value);
    return true;
  } catch {
    return false;
  }
}

function documentOf(child: ProseMirrorNode) {
  const parents = Object.values(schema.nodes).filter((type) => !type.hasRequiredAttrs());
  const queue = [child];
  for (const inner of queue) {
    const doc = schema.topNodeType.createAndFill(null, inner);
    if (doc) return doc;
    for (const parent of parents) {
      const outer = parent.createAndFill(null, inner);
      if (outer && !queue.some(({ type }) => type === parent)) queue.push(outer);
    }
  }
  throw new Error(`Browser attributes fixture: no document holds a ${child.type.name}`);
}

// Go reads blockId outside its attribute codecs, for every node type alike.
const attributesOf = (type: NodeType | MarkType) =>
  Object.entries(type.spec.attrs ?? {}).filter(([name]) => name !== "blockId");

function documentsOf(type: NodeType | MarkType, make: (attrs: Attrs) => ProseMirrorNode) {
  const specs = attributesOf(type);
  const defaults = Object.fromEntries(
    specs.filter(([, spec]) => "default" in spec).map(([name, spec]) => [name, spec.default])
  );
  const others = (preferred: unknown) =>
    Object.fromEntries(
      specs.map(([name, spec]) => {
        const value = [preferred, ...values].find((value) => allows(spec, value));
        if (value === undefined) {
          throw new Error(`Browser attributes fixture: no other value for ${type.name} ${name}`);
        }
        return [name, value];
      })
    );
  // A spec with a null default and no `validate` does not say if it wants a text or a boolean.
  const documents = new Map(
    [{ ...others("other"), ...defaults }, others("other"), others(true)].map((attrs) => {
      const doc = documentOf(make(attrs));
      doc.check();
      return [JSON.stringify(attrs), { attrs, yjs_update_v1_b64: yjsUpdateOf(doc) }];
    })
  );
  return { type: type.name, defaults, documents: [...documents.values()] };
}

// testdata/typed-block-parity.json holds the attributes of the typed blocks.
const typedBlocks = new Set(blockSchema.types.map(({ name }: { name: string }) => name));
const core = <T extends NodeType | MarkType>(types: Record<string, T>) =>
  Object.values(types).filter(
    (type) => attributesOf(type).length > 0 && !typedBlocks.has(type.name)
  );
const nodes = core(schema.nodes).map((type) =>
  documentsOf(type, (attrs) => {
    const filled = type.createAndFill(attrs);
    if (!filled) throw new Error(`Browser attributes fixture: cannot fill a ${type.name}`);
    return filled;
  })
);
const marks = core(schema.marks).map((type) =>
  documentsOf(type, (attrs) => schema.text("text", [type.create(attrs)]))
);

export const browserAttributes = `${JSON.stringify({ command, fixtures, nodes, marks }, null, 2)}\n`;
if (import.meta.main) process.stdout.write(browserAttributes);
