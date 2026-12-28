import { writeFileSync } from "node:fs";
import { parseScriptArgs } from "./args.ts";

const usage = "usage: bun leaf-marks-corpus.ts <out.jsonl>";
const { positionals } = parseScriptArgs(usage, { allowPositionals: true });
const [output] = positionals;
if (!output) {
  console.error(usage);
  process.exit(2);
}

const leafForms = [
  "<b>",
  "</b>",
  "<!-- c -->",
  '<a href="u">',
  "<br/>",
  "![x](i.png)",
  '![x](i.png "t")',
  "[^d]",
  "a\\\nb",
  "a  \nb",
  "<https://u.test>",
  "`c`",
] as const;
const declarationForms = [
  "<!a>",
  "<!a b>",
  '<!a "x">',
  "<!a>q",
  "<!a>*b*",
  "<!a\nb>",
  "<!A>",
  "<!DOCTYPE html>",
  "<!>",
  "<!1>",
  "<! a>",
  "<!a",
  "\\<!a>",
  "`<!a>`",
] as const;
const labelForms = [
  "[<https://u.test>](u)",
  "[<mailto:a@b.test>](u)",
  "[<a@b.test>](u)",
  "[a <https://u.test> b](u)",
  "[a <https://u.test> b <mailto:c@d.test> e](u)",
  "[foo [bar](/uri)](/uri2)",
  "[www.a.test](u)",
  "[https://u.test](u)",
  "![<https://u.test>](u)",
] as const;
const imageLabelHTML = [
  "<b>",
  "<!a>",
  "<!A>",
  "<!-- c -->",
  "<?x?>",
  "<![CDATA[x]]>",
  '<span data-proof="comment" data-id="c1" data-by="user:x">b</span>',
] as const;
const imageLabelForms = imageLabelHTML.flatMap((html) =>
  ["i.png", 'i.png "t"'].flatMap((destination) => [
    `![r ${html} s](${destination})`,
    `![${html}](${destination})`,
  ])
);

const linkContext = "[{}](u)";
const leafContexts = [
  "**{}**",
  "*{}*",
  "~~{}~~",
  linkContext,
  "***{}***",
  "**~~{}~~**",
  "**a {} b**",
  "**a**{}**b**",
  "__{}__",
  "_{}_",
  "{}",
] as const;
const declarationContexts = ["{}", "**{}**", "*{}*", linkContext] as const;
const labelContexts = ["{}", "**{}**", "~~{}~~"] as const;
const imageLabelContexts = ["{}"] as const;

const paragraph = "{}";
const callout = ':::callout{#c1 kind="note" title="T"}\n{}\n:::';
const containers = [
  paragraph,
  "# {}",
  "> {}",
  "- {}",
  "1. {}",
  "| a |\n| --- |\n| {} |",
  callout,
  "Text[^z].\n\n[^z]: {}",
  "> - {}",
] as const;
const lineEndingContainers = [paragraph, callout] as const;

const forms: { md: string; contexts: readonly string[] }[] = [
  ...leafForms.map((md) => ({ md, contexts: leafContexts as readonly string[] })),
  ...declarationForms.map((md) => ({ md, contexts: declarationContexts as readonly string[] })),
  ...labelForms.map((md) => ({
    md,
    contexts: md.startsWith("![") ? [...labelContexts, linkContext] : labelContexts,
  })),
  ...imageLabelForms.map((md) => ({ md, contexts: imageLabelContexts as readonly string[] })),
];

const seen = new Set<string>();
const lines: string[] = [];
for (const { md, contexts } of forms) {
  for (const context of contexts) {
    const text = context.replace("{}", () => md);
    for (const container of text.includes("\n") ? lineEndingContainers : containers) {
      const definition = text.includes("[^d]") ? "\n\n[^d]: note" : "";
      const markdown = `${container.replace("{}", () => text)}${definition}\n`;
      if (seen.has(markdown)) continue;
      seen.add(markdown);
      lines.push(JSON.stringify({ id: `leaf-${lines.length}`, md: markdown }));
    }
  }
}
writeFileSync(output, `${lines.join("\n")}\n`);
