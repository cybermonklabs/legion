import { createReadStream, readFileSync, readdirSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { createInterface } from "node:readline";
import { CLASSES } from "./named.ts";

export interface Candidate {
  id: number;
  textId: string;
  text: string;
  key: "Enter" | "Tab" | "Shift-Tab";
  scope: "caret" | "mid-line" | "selection";
  place: string;
  class: string;
  classes: string[];
  strata: string[];
  seed: string;
  boxReadingSeed: boolean;
  selection: [number, number];
}

const familyOf = (row: Candidate) => row.textId.split("/").slice(0, 2).join("/");
const modeOf = (row: Candidate) => `${row.key}/${row.scope === "selection" ? "selection" : "caret"}`;
const seedRank = (row: Candidate) => Number(row.seed !== row.text || row.boxReadingSeed);
const order = (a: Candidate, b: Candidate) => seedRank(a) - seedRank(b) || a.id - b.id;

/** Keeps the best case of each text-id family, of each class stratum in each key mode, and the
 *  best three of each class stratum, each of the three from another text: an unchanged seed before
 *  a placeholder seed, then the lowest case id. */
export function newSampler() {
  const buckets = new Map<string, Candidate[]>();
  const keep = (bucket: string, row: Candidate, limit: number) => {
    const kept = buckets.get(bucket) ?? [];
    const same = kept.findIndex((other) => other.textId === row.textId);
    if (same >= 0 && order(row, kept[same]) >= 0) return;
    buckets.set(bucket, [...kept.filter((_, index) => index !== same), row].sort(order).slice(0, limit));
  };
  return {
    add(row: Candidate) {
      keep(`family:${familyOf(row)}`, row, 1);
      for (const name of row.strata) {
        keep(`class:${name}:${modeOf(row)}`, row, 1);
        keep(`class:${name}`, row, 3);
      }
    },
    chosen(): Candidate[] {
      const rows = new Map([...buckets.values()].flat().map((row) => [row.id, row]));
      return [...rows.values()].sort((a, b) => a.id - b.id);
    },
  };
}

async function* jsonLines(path: string): AsyncGenerator<Record<string, any>> {
  const lines = createInterface({ input: createReadStream(path), crlfDelay: Number.POSITIVE_INFINITY });
  for await (const line of lines) if (line.trim()) yield JSON.parse(line);
}

function tally(rows: Candidate[], keys: (row: Candidate) => string[]) {
  const counts: Record<string, number> = {};
  for (const row of rows) for (const key of keys(row)) counts[key] = (counts[key] ?? 0) + 1;
  return Object.fromEntries(Object.entries(counts).sort(([a], [b]) => a.localeCompare(b)));
}

async function generate(runId: string, run: string, out: string, groups?: string) {
  const texts = new Map<string, { seed: string; boxReadingSeed: boolean }>();
  const recordFiles = readdirSync(run).filter((name) => /^records-\d+-of-\d+\.jsonl$/.test(name)).sort();
  if (!recordFiles.length) throw new Error(`no records in ${run}`);
  for await (const row of jsonLines(join(run, recordFiles[0]))) {
    if (row.type === "text") texts.set(row.textId, { seed: row.seed, boxReadingSeed: row.boxReadingSeed });
  }
  const sampler = newSampler();
  for await (const row of jsonLines(join(run, "compare-go/results.jsonl"))) {
    if (!row.afterKey) throw new Error(`case ${row.id} has no key-stage comparison`);
    const seed = texts.get(row.textId);
    if (!seed) throw new Error(`no text record for ${row.textId}`);
    const classes = [...new Set<string>([row.afterKey.class, ...row.typed.map((typed: { class: string }) => typed.class)])].sort();
    for (const name of classes) if (!CLASSES.includes(name)) throw new Error(`unknown class ${name}`);
    const strata = classes.map((name) => name === "held-no-op"
      ? [name, row.noOp.kind, row.noOp.readBack?.reason].filter(Boolean).join("/")
      : name);
    sampler.add({
      id: row.id, textId: row.textId, text: row.text, key: row.key, scope: row.scope,
      place: row.place, class: row.afterKey.class, classes, strata, ...seed, selection: row.editor.selection,
    });
  }
  const selected = sampler.chosen();
  if (selected.length >= 500) throw new Error(`${selected.length} cases are needed for all families and class/key strata; sample not written`);
  const ids = new Set(selected.map((row) => row.id));
  const editor = new Map<number, { shard: string; before: number; doc: number }>();
  for (const file of recordFiles) {
    for await (const row of jsonLines(join(run, file))) {
      if (row.type === "case" && ids.has(row.id)) {
        if (editor.has(row.id)) throw new Error(`duplicate case ${row.id}`);
        editor.set(row.id, { shard: file.replace("records-", "").replace(".jsonl", ""), before: row.editor.before, doc: row.editor.doc });
      }
    }
  }
  const writings = new Map<number, { beforeDoc: unknown; beforeMarkdown: string; markdown: string; goMarkdown: string; changed: boolean }>();
  // Block ids are minted afresh for each document, so they say nothing about the case.
  const withoutBlockIds = (key: string, value: unknown) => (key === "blockId" ? undefined : value);
  for (const file of recordFiles) {
    const shard = file.replace("records-", "").replace(".jsonl", "");
    const states = JSON.parse(readFileSync(join(run, `states-${shard}.json`), "utf8"));
    const renderings = JSON.parse(readFileSync(join(run, `renderings-${shard}.json`), "utf8"));
    const documents = JSON.parse(readFileSync(join(run, `documents-${shard}.json`), "utf8"));
    for (const [id, at] of editor) {
      if (at.shard !== shard) continue;
      const rendered = renderings[at.doc];
      if (rendered?.error || typeof rendered?.markdown !== "string") throw new Error(`case ${id} has no Go rendering`);
      writings.set(id, {
        beforeDoc: JSON.parse(JSON.stringify(documents[at.before], withoutBlockIds)),
        beforeMarkdown: states[at.before].standIn,
        markdown: states[at.doc].standIn,
        goMarkdown: rendered.markdown,
        changed: at.before !== at.doc,
      });
    }
  }
  // Four browser rows, so the round-robin deal of the browser check's shards spreads the sample.
  const cases = selected.map((row, index) => {
    const { selection, ...rest } = row;
    const writing = writings.get(row.id);
    if (!writing) throw new Error(`no editor record for ${row.id}`);
    return {
      ...rest,
      family: familyOf(row),
      mode: modeOf(row),
      title: `headless editor sample ${(index % 4) + 1}/4: ${row.id} [${row.strata.join(", ")}]`,
      editor: { selection, ...editor.get(row.id), ...writing },
    };
  });
  const planted = cases.find((row) => row.seed === row.text && !row.boxReadingSeed && row.editor.changed && row.editor.goMarkdown.includes("Alpha"));
  if (!planted) throw new Error("no changed unseeded Alpha case for the wrong-word control");
  const counts = {
    cases: cases.length,
    classes: tally(selected, (row) => row.classes),
    strata: tally(selected, (row) => row.strata),
    families: tally(selected, (row) => [familyOf(row)]),
    modes: tally(selected, (row) => [modeOf(row)]),
    seeded: selected.filter((row) => seedRank(row) !== 0).length,
  };
  const head = {
    source: { run: runId, stage: "key" },
    policy: "One case per text-id first-two-part family, one per appearing class stratum (held-no-op by kind and read-back reason) in each key mode, and three cases from distinct texts per class stratum, deduplicated; unchanged seeds preferred, then lowest case id. A typed-stage class selects a case, but only its key stage is replayed.",
    counts,
    control: { ...planted, title: `headless editor sample planted wrong word: ${planted.id} [${planted.class}]`,
      editor: { ...planted.editor, goMarkdown: planted.editor.goMarkdown.replace("Alpha", "Planted") } },
  };
  // One case a line, so a review of a changed sample reads as a diff of cases.
  const top = JSON.stringify(head, null, 2).replace(/\n}$/, "");
  writeFileSync(out, `${top},\n  "cases": [\n${cases.map((row) => `    ${JSON.stringify(row)}`).join(",\n")}\n  ]\n}\n`);
  if (groups !== undefined) {
    // The browser check holds each row to titles frozen in its manifest, so the sample's titles
    // go there with it.
    type Row = { label: string; [field: string]: unknown };
    const rows = (JSON.parse(readFileSync(groups, "utf8")) as Row[]).filter((row) => !row.label.startsWith("editor-sample-"));
    for (let part = 1; part <= 4; part++) {
      const prefix = `headless editor sample ${part}/4: `;
      const titles = cases.filter((row) => row.title.startsWith(prefix)).map((row) => row.title);
      rows.push({ label: `editor-sample-${part}`, entry: `e2e/editor-sample.e2e.ts::${prefix}`, titles });
    }
    writeFileSync(groups, `${JSON.stringify(rows, null, 2)}\n`);
  }
  console.log("BROWSER_SAMPLE " + JSON.stringify(counts));
}

if (import.meta.main) {
  const usage = "Usage: bun browser-sample.ts <run id> <extracted compare/head directory> <output JSON> [<browser-probe-groups.json>]";
  const args = process.argv.slice(2);
  if (args.length === 1 && args[0] === "--help") {
    console.log(usage);
  } else if (args.length !== 3 && args.length !== 4) {
    console.error(usage);
    process.exitCode = 2;
  } else {
    await generate(args[0], resolve(args[1]), resolve(args[2]), args[3] === undefined ? undefined : resolve(args[3]));
  }
}
