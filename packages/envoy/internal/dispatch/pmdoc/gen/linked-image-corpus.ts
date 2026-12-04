// linked-image-corpus.ts - a corpus of links around images, for the pmdoc differential
// (differential.sh): every shape of a link and an image that INFRA-7437's plan names (decision 7),
// in every mark context and container.
//
//   bun linked-image-corpus.ts <out.jsonl>
// Use `./-name` for output paths starting with `-`. Bun consumes `--` right after the script path.
//
// Writes a fixed, enumerated set of documents as {"id", "md"} lines, deduplicated by their
// markdown and numbered linked-0 upwards in output order. It takes no count and no seed and picks
// nothing, so two runs write byte-identical files. Every document is one form put in one mark
// context put in one container, and ends in a single line ending.
//
// A form written as a template takes an image for each `I` and a link's destination for each
// `D`, each with no title and with one, so it is written with no title, the image's title, the
// link's title and both. The forms come in two families:
//
//   - A whole-image form holds a link around one whole image, a README badge. Both readers read
//     that image as holding the link's destination and title as its own `link` and `linkTitle`,
//     with no link mark, and the head writes it back as a link around the image; the base reads
//     the image alone. Besides the templates (alone, in text, after text ending in `!`, beside
//     another linked image, beside a text link to the same address), these write an image with
//     no alt, an angle destination, the two other title delimiters, titles holding a quote, a
//     backslash, an ampersand, a line feed or a carriage return (as `&#10;` and `&#13;`), an
//     escaped destination, a relative one, a `dispatch://` one and a `javascript:` one.
//   - A kept-as-base form is every other shape a link and an image make, which both readers read
//     as the base reads it, the image with no link: a label holding text or white space beside
//     the image, a mark on the image inside the label, two images in one label, an image and an
//     autolink in one label, an empty destination, and a link around one whole image inside
//     another image's description.
//
// The mark contexts put a mark around the form. Neither reader holds a mark on an image, as the
// browser editor's store holds none, so a mark around a linked image is dropped and the image
// keeps its link, while a kept-as-base form keeps the mark on its text. The link context puts the
// form inside another link's label, which a link inside it leaves as text, since no link holds
// another.
//
// The containers are leaf-marks-corpus.ts's: a paragraph, a heading, a quote, a bullet item, an
// ordered item, a table cell, a callout, a footnote definition and a quoted bullet item. No form
// holds a `|` or a line ending, so each goes in every container as it is written.
//
// testdata/corpus/linked-images.md and TestParseKeepsALinkedImagesLink (parse_test.go) hold one
// document of most of these forms; this corpus writes each form in every context and container,
// more documents than a committed fixture holds.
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
