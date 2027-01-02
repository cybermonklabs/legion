import { Fragment, type Node as PmNode, type Schema } from "@milkdown/kit/prose/model";
import blockSchema from "../../envoy/internal/dispatch/pmdoc/schema/blocks.json";
import { stepsSchema } from "../src/engine-steps";

export const schema: Schema = await stepsSchema(blockSchema as never);

export type Rng = (() => number) & { int(n: number): number; pick<T>(a: readonly T[]): T };
export function rng(seed: number): Rng {
  let s = seed >>> 0;
  const f = () => {
    s = (s + 0x6d2b79f5) >>> 0;
    let t = s;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
  return Object.assign(f, {
    int: (n: number) => Math.floor(f() * n),
    pick: <T>(a: readonly T[]) => a[Math.floor(f() * a.length)] as T,
  });
}

const WORDS =
  "the a river stone garden window letter morning quiet walk table paper small green lamp music bread winter summer harbour boat cloud road bridge market orange yellow kettle basket corner story answer number question reason plan step list part side end start middle line place time day week month year hand voice light shade wood iron glass water salt sugar flour apple pear plum cherry to of in and with for from by on at as is was be".split(
    " "
  );

export class Writer {
  constructor(
    readonly r: Rng,
    private n = 0
  ) {}
  id(): string {
    const hex = () => this.r.int(0x10000).toString(16).padStart(4, "0");
    return `${hex()}${hex()}-${hex()}-4${hex().slice(1)}-a${hex().slice(1)}-${hex()}${hex()}${hex()}`;
  }
  typedId(): string {
    return `b-${(0x100000 + this.n++ * 7919).toString(36).padStart(6, "0").slice(-6)}`;
  }
  words(bytes: number): string {
    let out = "";
    while (out.length < bytes) out += (out ? " " : "") + this.r.pick(WORDS);
    return out;
  }
  inline(bytes: number): PmNode[] {
    const { strong, link, inlineCode } = schema.marks as Record<string, { create(a?: object): never }>;
    const first = this.words(bytes * 0.45);
    const second = this.words(bytes * 0.35);
    const kind = this.r.int(6);
    const marks =
      kind === 0
        ? [strong?.create()]
        : kind === 1
          ? [link?.create({ href: "https://example.com/a", title: null })]
          : kind === 2
            ? [inlineCode?.create()]
            : null;
    if (!marks) return [schema.text(`${first} ${kind === 3 ? "– " : ""}${second}.`)];
    return [
      schema.text(`${first} `),
      schema.text(this.words(8), marks as never),
      schema.text(` ${second}.`),
    ];
  }
  block(type: string, attrs: object, content: PmNode[] | null): PmNode {
    return schema.node(type, { ...attrs, blockId: this.id() }, content ?? undefined);
  }
  paragraph(bytes: number): PmNode {
    return this.block("paragraph", {}, this.inline(bytes));
  }
  item(bytes: number): PmNode {
    return this.block("list_item", { label: "•", listType: "bullet", spread: false }, [
      this.paragraph(bytes),
    ]);
  }
  unit(i: number): PmNode[] {
    const out: PmNode[] = [
      this.block("heading", { level: 2 + (i % 2), id: `h${i}` }, [schema.text(this.words(24))]),
      this.paragraph(160),
      this.paragraph(260),
      this.block("bullet_list", { spread: false }, [
        this.item(60),
        this.item(70),
        this.item(50),
        this.item(80),
      ]),
      this.paragraph(200),
      this.paragraph(120),
    ];
    if (i % 2) {
      const row = (type: string, cell: string) =>
        this.block(type, {}, [0, 1, 2].map(() => this.block(cell, { alignment: "left" }, [this.block("paragraph", {}, [schema.text(this.words(14))])])));
      out.push(
        this.block("table", {}, [
          row("table_header_row", "table_header"),
          row("table_row", "table_cell"),
          row("table_row", "table_cell"),
        ])
      );
    } else
      out.push(this.block("code_block", { language: "go" }, [schema.text("if err != nil {\n\treturn err\n}\nfmt.Println(answer)\n")]));
    out.push(
      schema.node("callout", { kind: "note", title: "", blockId: this.typedId() }, [this.paragraph(110)]),
      this.paragraph(220)
    );
    return out;
  }
}

export function rowsOf(doc: PmNode): number {
  let n = 0;
  doc.descendants((node) => {
    if (node.isInline) return false;
    if ("blockId" in node.attrs) n++;
    return node.type.name !== "table";
  });
  return n;
}

export function textOf(rows: number, seed: number): PmNode {
  const writer = new Writer(rng(seed));
  const blocks: PmNode[] = [];
  let n = 0;
  for (let i = 0; n < rows; i++)
    for (const block of writer.unit(i)) {
      if (n >= rows) break;
      blocks.push(block);
      n += rowsOf(schema.topNodeType.create(null, Fragment.from(block)));
    }
  const doc = schema.topNodeType.create(null, blocks);
  doc.check();
  return doc;
}
