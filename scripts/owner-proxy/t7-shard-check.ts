#!/usr/bin/env bun

export {};

type ExpectedFixture = [
  evidence: string,
  minimum: number,
  cases?: string[],
  exact?: boolean,
  excluded?: string[],
];

const [reportPath] = process.argv.slice(2);
const plan = process.env.OWNER_PROXY_T7_SHARD;
if (!plan || !reportPath) {
  throw new Error("The learning shard needs its expected cases and JUnit report");
}
const expected = JSON.parse(plan) as Record<string, ExpectedFixture>;
if (Object.keys(expected).length === 0) throw new Error("The learning shard has no fixtures");

const xml = await Bun.file(reportPath).text();
const passed = new Map<string, Map<string, number>>();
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
        if (entity.startsWith("#")) return String.fromCodePoint(Number.parseInt(entity.slice(1), 10));
        return entities[entity];
      })
    );
  }
  const file = attributes.get("file")?.replace(/^\.\//, "");
  const name = attributes.get("name");
  if (!file || !name || !Object.hasOwn(expected, file)) {
    throw new Error(
      `Unexpected learning case in ${file ?? "unknown file"}: ${name ?? "missing name"}`
    );
  }
  if (/<(?:skipped|error|failure)\b/.test(match[2] ?? "")) continue;
  const titles = passed.get(file) ?? new Map<string, number>();
  titles.set(name, (titles.get(name) ?? 0) + 1);
  passed.set(file, titles);
}

let count = 0;
for (const [file, [evidence, minimum, cases, exact, excluded]] of Object.entries(expected)) {
  const actual = passed.get(file) ?? new Map<string, number>();
  const size = [...actual.values()].reduce((total, occurrences) => total + occurrences, 0);
  if (size < minimum || (exact && size !== minimum)) {
    throw new Error(
      `${evidence}: ${file} passed ${size} cases; expected ${exact ? "exactly" : "at least"} ${minimum}`
    );
  }
  const required = new Map<string, number>();
  for (const name of cases ?? []) required.set(name, (required.get(name) ?? 0) + 1);
  for (const [name, occurrences] of required) {
    if (actual.get(name) !== occurrences) {
      throw new Error(
        `${file}: ${JSON.stringify(name)} passed ${actual.get(name) ?? 0} times; expected ${occurrences}`
      );
    }
  }
  for (const name of excluded ?? []) {
    if (actual.has(name)) throw new Error(`${file}: ${JSON.stringify(name)} belongs to another shard`);
  }
  count += size;
}
console.log(`Learning shard covered ${count} cases across ${Object.keys(expected).length} fixtures`);
