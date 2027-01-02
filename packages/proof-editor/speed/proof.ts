import { readdirSync, readFileSync } from "node:fs";

const dir = process.argv[2] as string;
const groups = new Map<string, { counts: Record<string, number>; kinds: Record<string, number[]>; files: number; ended: number }>();
const different: string[] = [];
for (const name of readdirSync(dir).filter((one) => one.endsWith(".txt"))) {
  const group = name.startsWith("fault") ? name.replace(".txt", "") : name.startsWith("live") ? name.split("-").slice(0, 3).join("-") : name.split("-")[0] as string;
  const into = groups.get(group) ?? { counts: {}, kinds: {}, files: 0, ended: 0 };
  groups.set(group, into);
  into.files++;
  for (const line of readFileSync(`${dir}/${name}`, "utf8").split("\n")) {
    if (line.startsWith("DIFFERENT")) different.push(`${group}: ${line}`);
    if (!line.startsWith("WINDOWS ")) continue;
    into.ended++;
    const { counts, kinds } = JSON.parse(line.slice(8)) as { counts: Record<string, number>; kinds: Record<string, number[]> };
    for (const [key, n] of Object.entries(counts)) into.counts[key] = (into.counts[key] ?? 0) + n;
    for (const [key, row] of Object.entries(kinds)) into.kinds[key] = (into.kinds[key] ?? [0, 0, 0]).map((n, i) => n + (row[i] as number));
  }
}
const all = { counts: {} as Record<string, number>, kinds: {} as Record<string, number[]> };
for (const [group, { counts, kinds, files, ended }] of [...groups].sort()) {
  console.log(`\n${group}: ${ended} of ${files} parts ended\n${JSON.stringify(counts)}`);
  if (group.startsWith("fault")) continue;
  for (const [key, n] of Object.entries(counts)) all.counts[key] = (all.counts[key] ?? 0) + n;
  for (const [key, row] of Object.entries(kinds)) all.kinds[key] = (all.kinds[key] ?? [0, 0, 0]).map((n, i) => n + (row[i] as number));
}
console.log(`\nall\n${JSON.stringify(all.counts, null, 1)}`);
console.log("\n| gesture | late batches with it | with a step of others in the same block | with a gap |\n|---|---|---|---|");
for (const [kind, row] of Object.entries(all.kinds).sort(([, a], [, b]) => (b[0] as number) - (a[0] as number))) console.log(`| ${kind} | ${row.join(" | ")} |`);
const real = different.filter((line) => !line.startsWith("fault"));
console.log(`\n${real.length} differences\n${real.slice(0, 200).join("\n")}`);
