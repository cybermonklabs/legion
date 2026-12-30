import { writeFileSync } from "node:fs";
import { parseScriptArgs } from "./args.ts";

const usage = "usage: bun delimiter-corpus.ts <out.jsonl> [count]";
const { positionals } = parseScriptArgs(usage, { allowPositionals: true });
const [output, countArgument] = positionals;
if (!output) {
  console.error(usage);
  process.exit(2);
}
const count = Number(countArgument ?? 20000);

let state = 20261027;
const pick = <T>(values: readonly T[]): T => {
  state = (Math.imul(state, 1103515245) + 12345) >>> 0;
  return values[(state >>> 16) % values.length] as T;
};

const pieces = [
  "a",
  "b",
  " ",
  ".",
  "<",
  "~",
  "~~",
  "\\~",
  "\\~~",
  "\\",
  "*",
  "**",
  "_",
  "[",
  "](u)",
  "&#126;",
  "`c`",
  "![",
  "www.a.com/~x",
  "[^a_b]",
];
const lengths = [1, 2, 3, 4, 5, 6, 7, 8];
const forms = [
  "{}",
  "Plain {} end.",
  "| h |\n| --- |\n| {} |",
  "# {}",
  "[{}](u)",
  "![{}](u)",
  "[{}][r]\n\n[r]: u",
  "**{}**",
  "> {}",
  "- {}",
  "Plain {} end.\n\n[^a_b]: n",
];

const seen = new Set<string>();
const lines: string[] = [];
for (let attempt = 0; lines.length < count && attempt < count * 10; attempt++) {
  let text = "";
  for (let length = pick(lengths); length > 0; length--) text += pick(pieces);
  const markdown = `${pick(forms).replace("{}", () => text)}\n`;
  if (seen.has(markdown)) continue;
  seen.add(markdown);
  lines.push(JSON.stringify({ id: `delimiter-${lines.length}`, md: markdown }));
}
writeFileSync(output, `${lines.join("\n")}\n`);
