import json,os
from testtexts import T
rows={r["id"]:r for r in map(json.loads,open("t.out.jsonl"))}
q=lambda s: json.dumps(s,ensure_ascii=False)
def merge(ns):
    out=[]
    for n in ns:
        if out and n["type"]=="text"==out[-1]["type"] and n.get("marks",[])==out[-1].get("marks",[]): out[-1]={**out[-1],"text":out[-1]["text"]+n["text"]}
        else: out.append(n)
    return out
def drawn(n):
    t=n["type"]; a=n.get("attrs") or {}
    if t=="text":
        l=[m["attrs"] for m in n.get("marks",[]) if m["type"]=="link"]
        return q(n["text"])+("("+" ".join([l[0]["href"]]+([q(l[0]["title"])] if l[0].get("title") else []))+")" if l else "")
    if t=="image": return "image("+" ".join([a["src"]]+([a["link"]] if a.get("link") else []))+")"
    if t=="html": return f"html({q(a['value'])})"
    return ("spaced " if t=="list_item" and a.get("spread") else "")+t+"["+" ".join(map(drawn,merge(n.get("content",[]))))+"]"
out=[]
ts=lambda s: json.dumps(s)
for i,(name,texts) in enumerate(T):
    out.append(f"  {ts(name)}: [")
    for j,t in enumerate(texts):
        g=rows[f"{i}.{j}"].get("g")
        if not g: print("refused",t); continue
        d=" ".join(map(drawn,g["content"]))
        d=("'"+d.replace("\\","\\\\").replace("'","\\'").replace("\u00a0","\\u00a0")+"'")
        out.append(f"    [{ts(t)}, {d}],")
    out.append("  ],")
head='''import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

const STORED: Readonly<Record<string, readonly (readonly [markdown: string, stored: string])[]>> = {
'''
tail='''};

function drawn(node: ProseMirrorNode): string {
  const { attrs, text } = node;
  const { name } = node.type;
  if (text !== undefined) {
    const link = node.marks.find((mark) => mark.type.name === "link")?.attrs;
    const title = link?.title ? ` ${JSON.stringify(link.title)}` : "";
    return `${JSON.stringify(text)}${link === undefined ? "" : `(${link.href}${title})`}`;
  }
  if (name === "image") return `image(${attrs.src}${attrs.link ? ` ${attrs.link}` : ""})`;
  if (name === "html") return `html(${JSON.stringify(attrs.value)})`;
  const spaced = name === "list_item" && attrs.spread ? "spaced " : "";
  return `${spaced}${name}[${node.children.map(drawn).join(" ")}]`;
}

for (const [rule, texts] of Object.entries(STORED)) {
  const stored = texts.map(([markdown, blocks]) => [markdown, `doc[${blocks}]`]);

  test(`the headless engine reads what the server stores: ${rule}`, async () => {
    for (const readOnly of [false, true]) {
      const engine = await createHeadlessProof({ blockSchema: serverBlockSchema, readOnly });
      expect(texts.map(([markdown]) => [markdown, drawn(engine.parseMarkdown(markdown))])).toEqual(
        stored
      );
    }
  });

  test(`the live editor loads what the server stores: ${rule}`, async () => {
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        const loaded = texts.map(([markdown]) => {
          handle.setMarkdown(markdown);
          return [markdown, drawn(view.state.doc)];
        });
        expect(loaded).toEqual(stored);
      },
      { blockSchema: serverBlockSchema }
    );
  });
}
'''
open(os.environ["C"]+"/packages/proof-editor/tests/reads-as-the-server.test.ts","w").write(head+"\n".join(out)+"\n"+tail)
