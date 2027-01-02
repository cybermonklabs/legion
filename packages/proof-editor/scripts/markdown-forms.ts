import { pick, random } from "./markdown-texts.js";

type Next = () => number;

const word = (next: Next): string => pick(next, ["a", "b", "x y", "word", "Done!", "é", "1"]);
const marked = (next: Next): string =>
  pick(next, ["**b**", "*b*", "`b`", "[b](/u)", "![b](/u)", "~~b~~"]);

export const markdownForms: Record<string, (next: Next) => string> = {
  "escape before a space and a mark": (next) =>
    `${pick(next, ["\\# a", "a \\`b\\`", "a \\<b>", "a \\[b](c)", "a \\~~b~~", "a \\&copy;", "\\- a", "1\\. a"])} ${marked(next)}${pick(next, ["", " c"])}`,
  "escape in a cell before a space and a mark": (next) =>
    `| ${word(next)} \\| ${marked(next)} |\n| - |`,
  "space at the end of a paragraph": (next) => `${word(next)}&#32;`,
  "definition that nothing uses": (next) =>
    `${pick(next, ["", "a\n\n", "- a\n\n  "])}[x]: ${word(next)[0]}`,
  "definition beside a list item": (next) => `[a]\n- ${word(next)}\n  - [a]: /u`,
  "carriage return": (next) => `${word(next)}${pick(next, ["\r", "&#13;", "\r\n"])}${word(next)}`,
  "carriage return in code": () => "```\na\rb\n```",
  "HTML over two lines": (next) => `a <!-- b\n${" ".repeat(1 + Math.floor(next() * 7))}c --> d`,
  "spaced item that opens with a block": (next) =>
    `- ${pick(next, ["> a", "| a |\n  | - |", "```\n  a\n  ```", ":::callout{}\n  a\n  :::", "[^1]: a"])}\n\n  ${word(next)}`,
  "empty typed block": (next) => `${pick(next, ["- ", "> ", "1. "])}:::callout{}`,
  "footnote with its body below": (next) => `- [^a]:\n      ${word(next)}`,
  "space at the edge of a mark": (next) =>
    pick(next, ["**a <b> b**", "[a <https://u.test> b](u)", "*a ![x](y) b*", "[<t> ](u)"]),
  "list on the line of a footnote": (next) =>
    `- ${word(next)}\n  [^a]: - ${pick(next, ["b", "```\n        b\n        ```", "> b"])}`,
  "list before a block in a quote": (next) =>
    pick(next, [">-\n>+", ">-\n>> ", ">:::callout{}\n>*\n>~~", "> ---\n> 3) a\n> - b"]),
  "backslash beside a mark": (next) =>
    `\\\\${pick(next, ["a", "b", "1"])}${pick(next, ["*_*", "_*_", "**_**"])}`,
  "colons in code in a typed block": (next) =>
    `::::callout{}\n\`\`\`\n:::\n\`\`\`\n${word(next)}\n::::`,
  "footnote name with a character written otherwise": (next) => {
    const [used, named] = pick(next, [
      ["a [^n&#32;o]", "n&#32;o"],
      ["a [^n&amp;c]", "n&amp;c"],
      ["| x [^n\\|o] |\n| - |", "n|o"],
    ]);
    return `${used}\n\n[^${named}]: ${word(next)}`;
  },
  "byte order mark": (next) =>
    `&#xFEFF;${pick(next, [word(next), "# a **b**", "- a **b**", "- [x] a **b**"])}`,
  "checkbox before a comment and a heading": (next) =>
    `1. a\n1) [${pick(next, ["x", " "])}] <!-- -->\n   # h`,
  "spaces alone in code in a footnote": () => "[^f]:\n       ```\n     ",
  "pipes above a table in an item": () => "- ] a   | b |\n--- | - |\n  | ------- | - |",
  "line break in inline code": (next) => `a \`b\n${pick(next, ["-", "#", "1.", ">", "+"])}-c\` d`,
  "checkbox below its bullet": (next) => pick(next, ["-\n\t[x] w", "*\n   [ ] a", "- [\n] a"]),
  "dash after a definition": (next) => `[x]: u\n-${pick(next, ["", " ", "\n"])}`,
  "nested empty bullets": (next) => `-\n  -\n${pick(next, ["    -", "    - a", "    *"])}`,
  "heading with a comment over two lines": () => "a <!-- b\nc -->\n===",
  "three backticks in a code span": () => '"`  para\nInternal ``a ` b"',
  "definition that a link uses": (next) => `see [a] ${word(next)}\n\n[a]: /u`,
  "bold on a space": (next) => `${word(next)}**&#32;**${word(next)}`,
  "tab in a checkbox": (next) =>
    `${pick(next, ["", "", "1. a\n   ", "1. a\n\n   ", "- a\n  ", "[^f]: "])}${pick(next, ["-", "1.", "1."])}${" ".repeat(1 + Math.floor(next() * 4))}[${pick(next, ["\t", "\t", "x\t", "\tx"])}] ${word(next)}`,
  "definition after an empty item": (next) =>
    `${pick(next, ["- ", "- a\n  - b\n  ", ""])}${pick(next, ["-", "*", "- "])}${pick(next, ["\n", "\n\n"])}${pick(next, ["", "  "])}[a]: /u\n\nsee [a]`,
  "backticks in code over two lines": (next) => {
    const run = () => "`".repeat(1 + Math.floor(next() * 4));
    const fence = run();
    const indent = pick(next, ["", "  ", "    "]);
    return `${pick(next, ["", '"', "x ", "- [x] "])}${fence}${pick(next, [`a ${run()}\n${indent}`, `a\n${indent}${run()}b`, `a ${run()} b\n${indent}${run()} c\n- `])}${fence}${pick(next, ["", " y"])}`;
  },
  "line break in code in a quote": (next) =>
    `> \`m\n>${" ".repeat(1 + Math.floor(next() * 6))}${pick(next, [":x{a}", "# {b}", ":::", "+", "- b"])}\``,
  "footnote in a footnote in an item": (next) =>
    `- a\n  - [^x]: [^y]: ${word(next)}\n\n        ${word(next)}`,
  "empty headings of a table in an item": (next) =>
    `- ${pick(next, ["", "a\n  "])}|  |  |\n  | - | - |\n  | ${word(next)} | ${word(next)} |`,
  "footnote name over two lines": (next) =>
    `${pick(next, ["", "| ", "- "])}a [^b\n${pick(next, ["|-", "- c", "c"])}] |\n\n[^b\n${pick(next, ["|-", "c"])}]: d`,
  "blank character in the brackets of a link": (next) =>
    `[${pick(next, ["\f", "\v", "\t", "\u00a0", "\n"])}][x]\n\n[x]: /u`,
  "definition over two lines": (next) =>
    `${pick(next, ["", "a\n\n"])}[x]:${pick(next, ["", " ", "  ", "\t"])}\n${pick(next, ["", " ", "  "])}/u`,
  "colon after a footnote that opens a line": (next) =>
    `${pick(next, ["", "- ", "> ", "a  \n"])}[^1]\\:${pick(next, ["", " "])}${word(next)}\n\n[^1]: k`,
  "list in a footnote before another block": (next) =>
    `* a\n  * [^f]: * ${word(next)}\n\n        ${pick(next, ["b", "# b", "---"])}`,
  "quote in an empty item in a footnote": (next) =>
    `- [^f]:\n      -\n        > ${word(next)}\n\n      - b`,
  "footnote in a list in a quote": (next) =>
    pick(next, [">   :::\n>   -  > - [^g]:\n> >", "> - - [^c]: c\n>\n>\n>   a"]),
  "escaped footnote beside a real one": (next) =>
    `${word(next)} \\[^b] ${marked(next)} [^b]\n\n[^b]: k`,
  "bold italic beside a letter": (next) => `${pick(next, ["🎉", "\\a", "C:\\a"])}***b***c`,
  "paragraph that holds nothing": (next) =>
    pick(next, [
      "- [x]: /u\n  [](/a)\n  # h",
      "1. [x]: /u\n   [](/a)\n   > q",
      "- [](/u)\n\n  [x]: /u",
      "- [\\\n  ](/u)\n\n  b\n\n[x]: /u",
      "* b\n  \n  [](/u)\n\n[z][x]\n\n[x]: /u",
      "- [ ] [](/u)\n  \n  a\n\n# z\n\n[y]: /u",
    ]),
  "empty paragraph between two lists": (next) => {
    const [first, second] = pick(next, [
      ["- ", "- "],
      ["1. ", "1. "],
      ["1. ", "2. "],
      ["- [ ] ", "- [x] "],
    ]);
    return `${first}${word(next)}\n\n[](/u)\n\n${second}${word(next)}`;
  },
  "empty paragraph between two blocks": (next) => {
    const sign = pick(next, ["> ", "    ", ""]);
    return `${sign}${word(next)}\n\n[](/u)\n\n${sign}${word(next)}`;
  },
  "empty link at the start of an item": (next) => `- [](/u)\n\n  ${word(next)}`,
  "line break before an empty link": (next) => `${word(next)}\\\n[](/u)`,
  "picture alone in a paragraph": (next) => `${word(next)}\n\n![](/u.png)\n\n${word(next)}`,
  "hard break in a definition": (next) =>
    pick(next, ["[x]:  \nu", "[x]: u  \n't'", "[x]: u 'a  \nb'"]),
  "HTML between lines beside a definition": (next) =>
    `- a\n  <!-- c -->\n  ${word(next)}\n\n[z][r]\n\n[r]: /u`,
  "definition twice in nested items": (next) => `- - [x]: /n\n  \n  [x]: /u\n\n[${word(next)}][x]`,
  "emoji beside a mark": (next) =>
    `${pick(next, ["🎉", "✅", "𠀀", ""])}**${pick(next, ["Done!", '"Launch"', "(a)"])}**${pick(next, ["🎉", "𠀀"])}`,
  "numbered list past nine digits": (next) => {
    const below = pick(next, ["", "\n   :::callout{}\n   b\n   :::", "\n   - b"]);
    const later = Array.from({ length: pick(next, [1, 2]) }, () => `1. ${word(next)}${below}`);
    const first = `${pick(next, ["999999998", "999999999"])}. ${word(next)}`;
    return [first, ...later].join(pick(next, ["\n", "\n\n"]));
  },
  "typed block alone in a footnote in an item": (next) =>
    `- [^1]: :::callout{}\n      ${pick(next, ["b", "- b", "> b"])}\n${pick(next, ["", "\n", "\n\n"])}      :::`,
  "quote that opens with a list below words": (next) => {
    const [marker, indent] = pick(next, [
      ["- ", "  "],
      ["1. ", "   "],
      ["- [x] ", "  "],
    ]);
    const quote = `${indent}${pick(next, [">", "> >"])}`;
    return `${marker}${word(next)}\n${quote}\n${quote} ${pick(next, ["2. b", "3) b", "-", "1. b", "- b"])}`;
  },
};

const names = Object.keys(markdownForms);

export function formOf(index: number): string {
  return names[index % names.length];
}

const containers = [
  ["> ", "> "],
  ["- ", "  "],
  ["1. ", "   "],
  ["- m\n  ", "  "],
  ["[^z]: ", "    "],
] as const;

function typedBlock(text: string): string {
  const inner = (text.match(/:{3,}/g) ?? []).map(({ length }) => length + 1);
  const fence = ":".repeat(Math.max(3, ...inner));
  return `${fence}callout{}\n${text}\n${fence}`;
}

function inContainer(next: Next, text: string): string {
  if (next() < 0.2) return typedBlock(text);
  const [first, other] = pick(next, containers);
  const blank = pick(next, [other, other.trimEnd()]);
  return text
    .split("\n")
    .map((line, index) => (index === 0 ? first : line === "" ? blank : other) + line)
    .join("\n");
}

export function formDocument(form: string, seed: number): string {
  const next = random(seed);
  const own = `${next() < 0.1 ? "---\n" : ""}${markdownForms[form](next)}`;
  const around = next();
  if (around < 0.4) return `${own}\n`;
  if (around < 0.5) return `${word(next)}\n\n${own}\n\n${word(next)}\n`;
  const inOne = inContainer(next, own);
  return `${around < 0.75 ? inOne : inContainer(next, inOne)}\n`;
}
