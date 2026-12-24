import { writeFileSync } from "node:fs";
import { parseScriptArgs } from "./args.ts";

const usage = "usage: bun indented-code-corpus.ts <out.jsonl> [count]";
const { positionals } = parseScriptArgs(usage, { allowPositionals: true });
const [output, countArgument] = positionals;
if (!output) {
  console.error(usage);
  process.exit(2);
}
const count = Number(countArgument ?? 4000);

let state = 20261028;
const pick = <T>(values: readonly T[]): T => {
  state = (Math.imul(state, 1103515245) + 12345) >>> 0;
  return values[(state >>> 16) % values.length] as T;
};

type Container = {
  kind: string;
  leads: readonly (readonly string[])[];
  first: string;
  prefix: string;
  holds: readonly string[];
  close?: readonly string[];
  nexts: readonly string[];
};

const callout = ':::callout{kind="note" title="T"}';
const ask = ':::ask{#ask-1 urgency="high" multiple="false" state="open"}';
const containers: readonly Container[] = [
  {
    kind: "top",
    leads: [["p", ""], ["# h"], ["p", "", "q", ""]],
    first: "",
    prefix: "",
    holds: [""],
    nexts: [],
  },
  {
    kind: "quote",
    leads: [[], ["> a", ">"]],
    first: "> ",
    prefix: "> ",
    holds: [">", "> "],
    nexts: ["> z", ">"],
  },
  {
    kind: "item-text",
    leads: [["- a", ""], ["- a"]],
    first: "  ",
    prefix: "  ",
    holds: ["", "  "],
    nexts: ["- b", "  z"],
  },
  {
    kind: "item-empty",
    leads: [["-"], ["-", ""]],
    first: "  ",
    prefix: "  ",
    holds: ["", "  "],
    nexts: ["- b", "  z"],
  },
  {
    kind: "ordered",
    leads: [["1. a", ""], ["1. a"], ["1."]],
    first: "   ",
    prefix: "   ",
    holds: ["", "   "],
    nexts: ["2. b", "   z"],
  },
  {
    kind: "nested-item",
    leads: [
      ["- a", "  - b", ""],
      ["- a", "  - b"],
      ["- a", "", "  - b", ""],
    ],
    first: "    ",
    prefix: "    ",
    holds: ["", "  ", "    "],
    nexts: ["  - c", "- c", "    z"],
  },
  {
    kind: "quote-in-item",
    leads: [
      ["- a", ""],
      ["- a", "  > q", "  >"],
    ],
    first: "  > ",
    prefix: "  > ",
    holds: ["", "  >", "  > "],
    nexts: ["  > z", "- b", "  z"],
  },
  {
    kind: "item-in-quote",
    leads: [["> -"], ["> - a", ">"], ["> - a"]],
    first: ">   ",
    prefix: ">   ",
    holds: [">", "> ", ">   "],
    nexts: ["> - b", ">   z"],
  },
  {
    kind: "footnote",
    leads: [["x[^f]", "", "[^f]: a", ""]],
    first: "    ",
    prefix: "    ",
    holds: ["", "    "],
    nexts: ["    z", "[^g]: b"],
  },
  {
    kind: "quote-in-footnote",
    leads: [
      ["x[^f]", "", "[^f]: a", "", "    > q", "    >"],
      ["x[^f]", "", "[^f]: > q", "    >"],
    ],
    first: "    > ",
    prefix: "    > ",
    holds: ["", "    >", "    > "],
    nexts: ["    > z", "    z"],
  },
  {
    kind: "footnote-in-quote",
    leads: [["x[^f]", "", "> [^f]: a", ">"]],
    first: ">     ",
    prefix: ">     ",
    holds: [">", "> ", ">     "],
    nexts: [">     z", "> z"],
  },
  {
    kind: "typed",
    leads: [[callout], [callout, "x", ""]],
    first: "",
    prefix: "",
    holds: [""],
    close: [":::"],
    nexts: ["", "y", "- b", "> q"],
  },
  {
    kind: "typed-in-item",
    leads: [
      ["- a", `  ${callout}`],
      ["- a", `  ${callout}`, "  x", ""],
    ],
    first: "  ",
    prefix: "  ",
    holds: ["", "  "],
    close: ["  :::"],
    nexts: ["", "  y", "  - b"],
  },
  {
    kind: "typed-in-quote",
    leads: [[`> ${callout}`], [`> ${callout}`, "> x", ">"]],
    first: "> ",
    prefix: "> ",
    holds: [">", "> "],
    close: ["> :::"],
    nexts: ["", "> y", "> - b"],
  },
  {
    kind: "typed-quote-typed",
    leads: [[`:${callout}`, `> ${callout}`]],
    first: "> ",
    prefix: "> ",
    holds: [">", "> "],
    close: ["> :::", "::::"],
    nexts: ["", "> y"],
  },
  {
    kind: "quote-typed-quote",
    leads: [
      [`> ${callout}`, "> > q", "> >"],
      [`> ${callout}`, "> >"],
    ],
    first: "> > ",
    prefix: "> > ",
    holds: [">", "> >", "> > "],
    close: ["> :::"],
    nexts: ["", "> y", "> > z"],
  },
  {
    kind: "after-list",
    leads: [
      ["100. a", ""],
      ["-\ta", ""],
      ["10) a", ""],
    ],
    first: "",
    prefix: "",
    holds: [""],
    nexts: ["101. b", "11) b", "-\tb"],
  },
  {
    kind: "after-quote",
    leads: [["> # h"], ["> ***"], ["> ```", "> c", "> ```"]],
    first: "",
    prefix: "",
    holds: [""],
    nexts: [],
  },
  {
    kind: "marker-line",
    leads: [[]],
    first: "- ",
    prefix: "  ",
    holds: ["", "  "],
    nexts: ["- b", "  z"],
  },
  {
    kind: "quote-marker-line",
    leads: [[], ["> a", ">"]],
    first: "> - ",
    prefix: ">   ",
    holds: [">", "> ", ">   "],
    nexts: ["> - b", ">   z"],
  },
  {
    kind: "typed-indented-in-quote",
    leads: [[`>   ${callout}`], [`>   ${ask}`]],
    first: ">   ",
    prefix: ">   ",
    holds: [">", "> ", ">   "],
    nexts: ["", ">   y"],
  },
  {
    kind: "typed-indented-in-item",
    leads: [
      ["- a", "", `    ${callout}`],
      ["- a", "", `    ${ask}`],
    ],
    first: "    ",
    prefix: "    ",
    holds: ["", "  ", "    "],
    nexts: ["", "    y", "- b"],
  },
  {
    kind: "item-after-typed-blank",
    leads: [
      ["- a", `  ${callout}`, "  x", "", "  y", "  :::"],
      ["- a", `  ${callout}`, "  x", "", "  y", "  :::", ""],
    ],
    first: "  ",
    prefix: "  ",
    holds: ["", "  "],
    nexts: ["- b", "  z"],
  },
];

const nexts = [
  "",
  "after",
  "lazy",
  "  y",
  "    z",
  "- next",
  "> quoted",
  ">   b",
  "> - b",
  "```\nf\n```",
];
const gaps = [0, 1, 2];
const firstIndents = [4, 5, 6, 7, 8];
const innerIndents = [4, 5, 6, 8];
const innerCounts = [0, 1, 2, 3];
const trailingCounts = [1, 2, 3, 4];

const spaces = Array.from({ length: 11 }, (_, width) => " ".repeat(width));
const tabbed = ["\t", " \t", "  \t", "   \t", "\t ", "\t  ", "\t\t", "\t \t"].flatMap((lead) =>
  ["", " ", "  ", "   "].map((pad) => lead + pad)
);
const whitespaceSets = [spaces, spaces, tabbed];
const whitespaceLine = (container: Container): string =>
  pick(container.holds) + pick(pick(whitespaceSets));

const markdownIn = (container: Container): string => {
  const lines = [...pick(container.leads)];
  lines.push(`${container.first}${" ".repeat(pick(firstIndents))}code`);
  for (let inner = pick(innerCounts); inner > 0; inner--) {
    lines.push(
      pick([true, false])
        ? `${container.prefix}${" ".repeat(pick(innerIndents))}more`
        : whitespaceLine(container)
    );
  }
  for (let trailing = pick(trailingCounts); trailing > 0; trailing--) {
    lines.push(whitespaceLine(container));
  }
  for (let gap = pick(gaps); gap > 0; gap--) lines.push("");
  const next = pick(container.close ? container.nexts : [...nexts, ...container.nexts]);
  if (next) lines.push(next);
  if (container.close) lines.push(...container.close);
  const ending = container.close || next ? "\n" : pick(["\n", "\n", ""]);
  return `${lines.join("\n")}${ending}`;
};

const seen = new Set<string>();
const lines: string[] = [];
for (let attempt = 0; lines.length < count && attempt < count * 10; attempt++) {
  const container = pick(containers);
  const markdown = markdownIn(container);
  if (seen.has(markdown)) continue;
  seen.add(markdown);
  lines.push(JSON.stringify({ id: `${container.kind}-${lines.length}`, md: markdown }));
}
writeFileSync(output, `${lines.join("\n")}\n`);
