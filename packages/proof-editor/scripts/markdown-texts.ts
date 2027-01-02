export function random(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state * 1664525 + 1013904223) >>> 0;
    return state / 4294967296;
  };
}

export const pick = <T>(next: () => number, from: readonly T[]): T =>
  from[Math.floor(next() * from.length)];

export const bodies = [
  "",
  "x",
  "lazy text",
  "a *b* `c` &amp; d",
  "- item",
  "* item",
  "+ item",
  "1. item",
  "3) item",
  "> quoted",
  ">",
  "two words",
  "    indented code",
  "\tx",
  "```",
  "```js",
  "~~~",
  "~~~ruby",
  "code line",
  "<div>",
  "</div>",
  "<!-- open",
  "-->",
  "[a]: /u",
  '[b]: /v "t"',
  "[^1]: note",
  "see [a] and [^1]",
  "see [b][a] and ![a]",
  "![a](u)",
  "[",
  "]",
  "![",
  "](",
  "[[[]]]",
  "[a](",
  ":::callout{}",
  ":::callout{#c}",
  ":::",
  ":::callout[",
  "]{#a}",
  "# heading",
  "---",
  "| a | b |",
  "| - | - |",
  "~~s~~ and www.a.co",
  "- [x] task",
] as const;

const prefixes = [
  "",
  "  ",
  "    ",
  "\t",
  "> ",
  ">",
  "> > ",
  "- ",
  "  - ",
  "- > ",
  "> - ",
  "1. ",
  "   ",
  "      ",
] as const;

export function mixedDocument(seed: number): string {
  const next = random(seed);
  const lines = 1 + Math.floor(next() * (next() < 0.12 ? 60 : 10));
  let prefix: string = pick(next, prefixes);
  const out: string[] = [];
  for (let line = 0; line < lines; line++) {
    if (next() < 0.3) prefix = pick(next, prefixes);
    out.push((next() < 0.25 ? "" : prefix) + pick(next, bodies));
  }
  return out.join("\n") + (next() < 0.7 ? "\n" : "");
}

const delimiters = ["**", "*", "_", "__", "~~", "***"] as const;

const marked = [
  "a",
  "a b",
  "Done!",
  '"Launch"',
  "(a)",
  "a.",
  "!a",
  "`c`",
  "[a](/u)",
  "*a*",
  "🎉",
  "✅",
  "𠀀",
] as const;

const beside = ["", "", " ", "x", ".", '"', "\\", "&amp;", "🎉", "✅", "𠀀"] as const;

export function emphasisDocument(seed: number): string {
  const next = random(seed);
  const lines = Array.from({ length: 1 + Math.floor(next() * 3) }, () => {
    let line: string = pick(next, ["", "", "", "# ", "- ", "> "]);
    for (let words = 1 + Math.floor(next() * 2); words > 0; words--) {
      const delimiter = pick(next, delimiters);
      line += pick(next, beside) + delimiter + pick(next, marked) + delimiter + pick(next, beside);
    }
    return line;
  });
  return `${lines.join(pick(next, ["\n", "\n\n"]))}\n`;
}

const constructs = [
  '[x]: /u "t"\n\n[x]',
  "[x]: u\n\na",
  "[a][x]\n\n[x]: <u>",
  "a[^1]\n\n[^1]: b",
  "**a** *b*",
  "~~a~~ __b__",
  "| a | b |\n| - | :-: |\n| c | d |",
  "- [x] a\n- [ ] b",
  "1. [x] a",
  "a ``b ` c`` d",
  "```js\na\n```",
  'a <b c="d"> e',
  '![a](u "t")',
  "[a](<u>)",
  "- a\n\n  b\n- c",
  "> a\n> # b",
  ":::callout{#c}\na\n:::",
  "a\\\nb  \nc",
  "&amp; &#32; \\* <https://u.test>",
] as const;

const characters = [
  ..."  \t\t\v\v\f\f\n\n\n\u00a0\u00a0",
  "  ",
  "  ",
  "\\",
  ..."[]():*_`|-<>#&~!^\"{}=+.1x",
] as const;

export function constructDocument(seed: number): string {
  const next = random(seed);
  const text: string[] = [...pick(next, constructs)];
  for (let steps = 1 + Math.floor(next() * 4); steps > 0; steps--) {
    const at = Math.floor(next() * (text.length + 1));
    const how = next();
    if (how < 0.6) text.splice(at, 0, pick(next, characters));
    else if (how < 0.8) text.splice(at, 1);
    else text.splice(at, 1, pick(next, characters));
  }
  const container = pick(next, ["", "", "", "", "- ", "> ", "1. "]);
  const other = container === "> " ? container : " ".repeat(container.length);
  const lines = text.join("").split("\n");
  return lines.map((line, index) => (index === 0 ? container : other) + line).join("\n");
}

const containers = ["> ", "- ", "  ", "> > ", "- > ", "1. ", "> - "] as const;

const closedBlocks = [
  "a",
  "# h",
  "```\nc\n```",
  "[d]: /u",
  "<div>\nx\n</div>",
  "    code",
  "---",
  "x\n---",
  "x\n===",
  "> inner",
  "- item",
  "~~~\nc\n~~~",
  "| a |\n| - |",
] as const;

const lazyLines = [
  "lazy",
  "more lazy",
  "---",
  "===",
  "[e]: /v",
  "<div>",
  "    code",
  "- item",
  "> q",
  "# h",
  "```",
  "~~~",
  "<!-- c",
  "]",
  "[",
] as const;

export function lazyDocument(seed: number): string {
  const next = random(seed);
  const container = pick(next, containers);
  const blank = container.trimEnd();
  const out: string[] = [];
  const rounds = 1 + Math.floor(next() * 4);
  for (let round = 0; round < rounds; round++) {
    for (const line of pick(next, closedBlocks).split("\n")) out.push(container + line);
    if (next() < 0.7) out.push(blank);
    out.push(`${container}open`);
    const lines = 1 + Math.floor(next() * 4);
    for (let line = 0; line < lines; line++) out.push(pick(next, lazyLines));
    if (next() < 0.4) out.push(blank);
  }
  return out.join("\n") + (next() < 0.7 ? "\n" : "");
}

export const chains = [
  { open: "> ", blocks: 1 },
  { open: ">", blocks: 1 },
  { open: "- ", blocks: 2 },
  { open: "* ", blocks: 2 },
  { open: "1. ", blocks: 2 },
  { open: "> - ", blocks: 3 },
  { open: "- > ", blocks: 3 },
] as const;

export const tails = [
  "x\n",
  "x\n\ntail\n",
  "x\nlazy\n",
  "x\n\n\n\ntail\n",
  "x\n- next\n",
  "x\n```\ncode\n",
  "",
] as const;

export const nestedByIndentation = (levels: number): string =>
  Array.from({ length: levels }, (_, level) => `${"  ".repeat(level)}- a\n`).join("");

export function deepDocument(seed: number): string {
  const next = random(seed);
  const chain = pick(next, chains);
  const levels =
    next() < 0.65
      ? Math.max(1, Math.round((86 + next() * 28) / chain.blocks))
      : 1 + Math.floor(next() * Math.ceil(120 / chain.blocks));
  if (next() < 0.25) {
    const lines: string[] = [];
    for (let level = 0; level < levels; level++) {
      lines.push("  ".repeat(level) + pick(next, ["- a", "* a", "1. a", "- "]));
    }
    return `${lines.join("\n")}\n${pick(next, tails)}`;
  }
  return chain.open.repeat(levels) + pick(next, tails);
}

export function heavyShapes(): [string, string][] {
  const definitions = "[a]: /u\n[^1]: note\n\n";
  const shapes: [string, string][] = [
    ["lazy-quote", `> x\n${"x\n".repeat(1000)}`],
    ["lazy-item", `- x\n${"x\n".repeat(1000)}`],
    ["lazy-quote-blank", `> x\n${"x\n\n".repeat(400)}`],
    ["brackets", "[".repeat(1000) + "]".repeat(1000)],
    ["brackets-images", "![".repeat(700) + "](".repeat(300) + "]".repeat(700)],
    ["brackets-calls", "[a]".repeat(400) + "[^1]".repeat(400)],
    ["typed-brackets", `:::callout[${"[".repeat(1000)}${"]".repeat(989)}`],
    ["plain-list", "- x\n".repeat(1000)],
    ["plain-list-ordered", "1. x\n".repeat(1000)],
    ["nested-blank", `${nestedByIndentation(49)}${"\n".repeat(600)}`],
    ["nested-lazy", `${nestedByIndentation(49)}${"x\n".repeat(600)}`],
    ["nested-100-blank", `${nestedByIndentation(100)}${"\n".repeat(600)}`],
    ["chain-dashes", `${"- ".repeat(1000)}x`],
    ["chain-quotes", `${"> ".repeat(1000)}x`],
    ["fence-open-in-items", `${nestedByIndentation(20)}\n${"  ".repeat(20)}\`\`\`\ncode\n`],
    ["html-open-in-quote", `> <!-- open\n${"x\n".repeat(400)}`],
    ["indented-code-after-item", `- x\n\n${"    code\n".repeat(400)}`],
  ];
  return shapes.flatMap(([name, body]): [string, string][] => [
    [name, body],
    [`${name}-defined`, definitions + body],
  ]);
}

export interface Text {
  id: string;
  md: string;
}

const marks = [
  "*",
  "_",
  "`",
  "[",
  "]",
  "(",
  ")",
  "<",
  ">",
  "|",
  "\\",
  "~",
  ":",
  "#",
  "-",
  "+",
  "!",
  "&",
  " ",
  "\t",
  "\n",
  "\n\n",
  "**",
  "~~",
  "1. ",
  "{",
  "}",
  '"',
  "🎉",
  "✅",
  "𠀀",
] as const;

const openings = ["  ", "    ", "> ", "- ", "\t", "1. "] as const;

export function mutate(seed: number, texts: readonly Text[]): Text {
  const next = random(seed);
  for (let skipped = 0; skipped < 5; skipped++) next();
  const from = pick(next, texts);
  let lines = from.md.split("\n");
  const place = (length: number) => Math.floor(next() * length);
  for (let steps = 1 + place(3); steps > 0; steps--) {
    const at = place(lines.length);
    switch (place(8)) {
      case 0:
        if (lines.length > 1) lines.splice(at, 1);
        break;
      case 1:
        lines.splice(at, 0, lines[place(lines.length)]);
        break;
      case 2:
        lines.splice(at, 0, pick(next, bodies));
        break;
      case 3:
        lines[at] = pick(next, openings) + lines[at];
        break;
      case 4:
        lines[at] = lines[at].trimStart();
        break;
      case 5: {
        const other = pick(next, texts).md.split("\n");
        lines = [...lines.slice(0, at + 1), ...other.slice(place(other.length))];
        break;
      }
      default: {
        const letters = [...lines[at]];
        letters.splice(place(letters.length + 1), 0, pick(next, marks));
        lines[at] = letters.join("");
        lines = lines.join("\n").split("\n");
      }
    }
  }
  return { id: `${from.id}#${seed}`, md: lines.join("\n") };
}
