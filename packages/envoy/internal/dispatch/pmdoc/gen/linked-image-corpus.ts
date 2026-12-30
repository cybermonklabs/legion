import { writeFileSync } from "node:fs";
import { parseScriptArgs } from "./args.ts";

const usage = "usage: bun linked-image-corpus.ts <out.jsonl>";
const { positionals } = parseScriptArgs(usage, { allowPositionals: true });
const [output] = positionals;
if (!output) {
  console.error(usage);
  process.exit(2);
}

const images = ["![x](i.png)", '![x](i.png "t")'] as const;
const destinations = ["(https://u.com)", '(https://u.com "lt")'] as const;
const titled = (template: string) =>
  images.flatMap((image) =>
    destinations.map((destination) =>
      template.replaceAll("I", () => image).replaceAll("D", () => destination)
    )
  );

const wholeImageForms = [
  ...[
    "[I]D",
    "a [I]D b",
    "a\\![I]D",
    "[I]D[![y](j.png)](https://v.com)",
    "[I]D[t](https://u.com)",
  ].flatMap(titled),
  "[![](i.png)](https://u.com)",
  "[![x](i.png)](<https://u.com/a b>)",
  "[![x](i.png)](https://u.com 'lt')",
  "[![x](i.png)](https://u.com (lt))",
  '[![x](i.png "a \\"q\\" \\\\ & b")](https://u.com "c \\"q\\" \\\\ & d")',
  '[![x](i.png)](https://u.com "a&#10;b")',
  '[![x](i.png)](https://u.com "a&#10;&#10;b")',
  '[![x](i.png)](https://u.com "a&#13;b")',
  "[![x](i.png)](https://u.com/a\\_b?c=1&amp;d)",
  "[![x](i.png)](/a/b)",
  "[![x](i.png)](dispatch://INFRA-1)",
  "[![x](i.png)](javascript:alert(1))",
];
const keptAsBaseForms = [
  ...[
    "[a I b]D",
    "[a I]D",
    "[I b]D",
    "[ I ]D",
    "[**I**]D",
    "[*I*]D",
    "[~~I~~]D",
    "[I![y](j.png)]D",
    "[I<https://u.test>]D",
    "![a [I]D b](j.png)",
  ].flatMap(titled),
  ...images.flatMap((image) => [`[${image}]()`, `[${image}](<>)`]),
];

const contexts = [
  "{}",
  "**{}**",
  "*{}*",
  "~~{}~~",
  "***{}***",
  "**a {} b**",
  "_{}_",
  "[{}](v)",
] as const;
const containers = [
  "{}",
  "# {}",
  "> {}",
  "- {}",
  "1. {}",
  "| a |\n| --- |\n| {} |",
  ':::callout{#c1 kind="note" title="T"}\n{}\n:::',
  "Text[^z].\n\n[^z]: {}",
  "> - {}",
] as const;

const seen = new Set<string>();
const lines: string[] = [];
for (const form of [...wholeImageForms, ...keptAsBaseForms]) {
  for (const context of contexts) {
    const text = context.replace("{}", () => form);
    for (const container of containers) {
      const markdown = `${container.replace("{}", () => text)}\n`;
      if (seen.has(markdown)) continue;
      seen.add(markdown);
      lines.push(JSON.stringify({ id: `linked-${lines.length}`, md: markdown }));
    }
  }
}
writeFileSync(output, `${lines.join("\n")}\n`);
