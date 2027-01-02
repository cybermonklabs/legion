import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import {
  constructDocument,
  deepDocument,
  emphasisDocument,
  lazyDocument,
  mixedDocument,
  mutate,
  type Text,
} from "../../../../../proof-editor/scripts/markdown-texts.ts";
import { parseScriptArgs } from "./args.ts";
import { lines } from "./lines.ts";

const longestChanged = 6000;

function mixed(seed: number): number {
  let bits = Math.imul(seed ^ (seed >>> 16), 0x85ebca6b);
  bits = Math.imul(bits ^ (bits >>> 13), 0xc2b2ae35);
  return (bits ^ (bits >>> 16)) >>> 0;
}

export function seedOf(files: readonly string[]): number {
  const digest = createHash("sha256");
  for (const file of files) {
    const content = readFileSync(file);
    digest.update(`${content.length}\n`).update(content);
  }
  return digest.digest().readUInt32BE(0);
}

export function* newTexts(seed: number, count: number, corpus: readonly Text[]): Generator<Text> {
  const changeable = corpus.filter(({ md }) => md.length < longestChanged);
  for (let index = 0; index < count; index++) {
    const own = mixed(seed + index);
    const share = index % 12;
    if (share === 6) yield { id: `emphasis:${own}`, md: emphasisDocument(own) };
    else if (share === 8) yield { id: `deep:${own}`, md: deepDocument(own) };
    else if (share === 9) yield { id: `lazy:${own}`, md: lazyDocument(own) };
    else if (share > 9) yield { id: `construct:${own}`, md: constructDocument(own) };
    else if (share % 2 === 0 || changeable.length === 0) {
      yield { id: `mixed:${own}`, md: mixedDocument(own) };
    } else yield mutate(own, changeable);
  }
}

if (import.meta.main) {
  const usage = "usage: bun new-texts.ts --count <count> [--seed-of <file>]... <corpus.jsonl>";
  const { positionals, values } = parseScriptArgs(usage, {
    options: {
      count: { type: "string" },
      "seed-of": { type: "string", multiple: true, default: [] },
    },
    allowPositionals: true,
  });
  const count = Number(values.count);
  const [corpus, ...more] = positionals;
  if (!corpus || more.length > 0 || !Number.isInteger(count) || count < 1) {
    console.error(usage);
    process.exit(2);
  }
  const texts = [...lines(corpus)].map((line) => JSON.parse(line) as Text);
  for (const text of newTexts(seedOf(values["seed-of"]), count, texts)) {
    console.log(JSON.stringify(text));
  }
}
