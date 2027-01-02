import { dirname } from "node:path";
const [dir, label] = process.argv.slice(2);
const at = (name: string, from = dir) => Bun.resolveSync(name, from);
const gfmDir = dirname(at("remark-gfm"));
const parseDir = dirname(at("remark-parse"));
const { fromMarkdown } = await import(at("mdast-util-from-markdown", parseDir));
const { gfm } = await import(at("micromark-extension-gfm", gfmDir));
const { gfmFromMarkdown } = await import(at("mdast-util-gfm", gfmDir));
const mdastGfm = dirname(at("mdast-util-gfm", gfmDir));
const literal = at("mdast-util-gfm-autolink-literal/package.json", mdastGfm);
console.log(label, "autolink-literal", (await Bun.file(literal).json()).version);
for (const md of ["Ask dispatch://person/john.doe@example.com now.\n", "Ask dispatch://person/person-2@example.com now.\n"]) {
  const tree = fromMarkdown(md, { extensions: [gfm()], mdastExtensions: [gfmFromMarkdown()] });
  console.log("  ", JSON.stringify(tree.children[0].children.map((n: any) => n.url ? `<${n.url}>` : n.value)));
}
