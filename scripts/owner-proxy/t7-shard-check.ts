#!/usr/bin/env bun

export {};

const [reportPath] = process.argv.slice(2);
const plan = process.env.OWNER_PROXY_T7_SHARD;
if (!plan || !reportPath) {
  throw new Error("The learning shard needs its expected cases and JUnit report");
}
type ExpectedCase = { count: number; selected: boolean };
const expected = JSON.parse(plan) as Record<string, Record<string, ExpectedCase>>;
if (Object.keys(expected).length === 0) throw new Error("The learning shard has no fixtures");

const xml = await Bun.file(reportPath).text();
const seen = new Map(Object.keys(expected).map((file) => [file, new Map<string, number>()]));
let passed = 0;
let filtered = 0;
const entities: Record<string, string> = {
  amp: "&",
  apos: "'",
  gt: ">",
  lt: "<",
  quot: '"',
};

for (const match of xml.matchAll(/<testcase\b([^>]*?)(?:\/>|>([\s\S]*?)<\/testcase>)/g)) {
  const attributes = new Map<string, string>();
  for (const [, key, value] of match[1].matchAll(/([a-z]+)="([^"]*)"/g)) {
    attributes.set(
      key,
      value.replace(/&(#x[\da-fA-F]+|#\d+|amp|apos|gt|lt|quot);/g, (_, entity: string) => {
        if (entity.startsWith("#x")) {
          return String.fromCodePoint(Number.parseInt(entity.slice(2), 16));
        }
        if (entity.startsWith("#"))
          return String.fromCodePoint(Number.parseInt(entity.slice(1), 10));
        return entities[entity];
      })
    );
  }
  const file = attributes.get("file")?.replace(/^\.\//, "");
  const name = attributes.get("name");
  const titles = file ? seen.get(file) : undefined;
  if (!file || !name || !titles || !Object.hasOwn(expected[file], name)) {
    throw new Error(
      `Unexpected learning case in ${file ?? "unknown file"}: ${name ?? "missing name"}`
    );
  }
  const { count, selected } = expected[file][name];
  const reported = (titles.get(name) ?? 0) + 1;
  if (reported > count) throw new Error(`${file}: duplicate case ${JSON.stringify(name)}`);
  titles.set(name, reported);

  const result = match[2] ?? "";
  if (/<(?:error|failure)\b/.test(result)) {
    throw new Error(`${file}: case failed ${JSON.stringify(name)}`);
  }
  const skipped = /<skipped\b/.test(result);
  if (selected) {
    if (skipped) throw new Error(`${file}: selected case did not run ${JSON.stringify(name)}`);
    passed++;
  } else {
    if (!skipped) throw new Error(`${file}: case ran in another shard ${JSON.stringify(name)}`);
    filtered++;
  }
}

for (const [file, titles] of seen) {
  for (const [name, { count }] of Object.entries(expected[file])) {
    if ((titles.get(name) ?? 0) !== count)
      throw new Error(`${file}: missing case ${JSON.stringify(name)}`);
  }
}
console.log(
  `Learning shard passed ${passed} cases and filtered ${filtered} across ${seen.size} fixtures`
);
