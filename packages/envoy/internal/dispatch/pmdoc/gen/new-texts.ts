import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { formDocument, formOf } from "../../../../../proof-editor/scripts/markdown-forms.ts";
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
import type { DocumentNode } from "./judge.ts";
import { lines } from "./lines.ts";
import { pageDocument } from "./page-documents.ts";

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

export function* newTexts(
  seed: number,
  count: number,
  corpus: readonly Text[]
): Generator<Text & { doc?: DocumentNode }> {
  const changeable = corpus.filter(({ md }) => md !== "" && md.length < longestChanged);
  let forms = 0;
  for (let index = 0; index < count; index++) {
    const own = mixed(seed + index);
    const share = index % 16;
    if (share === 6) yield { id: `emphasis:${own}`, md: emphasisDocument(own) };
    else if (share === 8) yield { id: `deep:${own}`, md: deepDocument(own) };
    else if (share === 9) yield { id: `lazy:${own}`, md: lazyDocument(own) };
    else if (share === 10 || share === 11) {
      yield { id: `page:${own}`, md: "", doc: pageDocument(own) };
    } else if (share === 4 || share === 12 || share === 13) {
      const form = formOf(forms++);
      yield { id: `form, ${form}:${own}`, md: formDocument(form, own) };
    } else if (share > 13) yield { id: `construct:${own}`, md: constructDocument(own) };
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
