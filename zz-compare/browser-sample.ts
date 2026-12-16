import { createReadStream, existsSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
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

export interface Skipped {
  textId: string;
  seed: string;
  refusal: string;
  cases: number;
}

/** Keeps the best case of each text-id family, of each class stratum in each key mode, and the
 *  best three of each class stratum, each of the three from another text: an unchanged seed before
 *  a placeholder seed, then the lowest case id. A case whose seed the server refuses is skipped,
 *  counted under its text (`skipped`), and each bucket that only skipped cases would fill is
 *  `uncovered`. */
export function newSampler() {
  const buckets = new Map<string, Candidate[]>();
  const skipped = new Map<string, Skipped>();
  const refusedBuckets = new Set<string>();
  const keep = (bucket: string, row: Candidate, limit: number) => {
    const kept = buckets.get(bucket) ?? [];
    const same = kept.findIndex((other) => other.textId === row.textId);
    if (same >= 0 && order(row, kept[same]) >= 0) return;
    buckets.set(bucket, [...kept.filter((_, index) => index !== same), row].sort(order).slice(0, limit));
  };
  const bucketsOf = (row: Candidate): [bucket: string, limit: number][] => [
    [`family:${familyOf(row)}`, 1],
    ...row.strata.flatMap((name): [string, number][] => [[`class:${name}:${modeOf(row)}`, 1], [`class:${name}`, 3]]),
  ];
  return {
    /** `refusal` is the server's refusal of the case's seed as a new issue's spec, if any. */
    add(row: Candidate, refusal = "") {
      if (refusal === "") {
        for (const [bucket, limit] of bucketsOf(row)) keep(bucket, row, limit);
        return;
      }
      const text = skipped.get(row.textId) ?? { textId: row.textId, seed: row.seed, refusal, cases: 0 };
      text.cases++;
      skipped.set(row.textId, text);
      for (const [bucket] of bucketsOf(row)) refusedBuckets.add(bucket);
    },
    chosen(): Candidate[] {
      const rows = new Map([...buckets.values()].flat().map((row) => [row.id, row]));
      return [...rows.values()].sort((a, b) => a.id - b.id);
    },
    skipped(): Skipped[] {
      return [...skipped.values()].sort((a, b) => a.textId.localeCompare(b.textId));
    },
    uncovered(): string[] {
      return [...refusedBuckets].filter((bucket) => !buckets.has(bucket)).sort();
    },
  };
}

// A program of the checkout's envoy module, which alone may import its internal packages: for each
// text of the JSON array on stdin, the refusal of the parse a new issue's spec takes (POST
// /api/v1/issues seeds the spec through docs' seedRendering, whose parse is ParseWritten over no
// live document), or "" where the parse takes it.
const SEED_CHECK = (pmdoc: string) => `package main

import (
	"encoding/json"
	"os"

	"${pmdoc}"
)

func main() {
	var texts []string
	if err := json.NewDecoder(os.Stdin).Decode(&texts); err != nil {
		panic(err)
	}
	refusals := make([]string, len(texts))
	for index, text := range texts {
		if _, _, err := pmdoc.ParseWritten(text, nil); err != nil {
			refusals[index] = err.Error()
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(refusals); err != nil {
		panic(err)
	}
}
`;

/** The server's refusal of each of `seeds` as a new issue's spec, by seed, from the parse of the
 *  checkout at `root` (`SEED_CHECK`), "" for a seed it takes. The program runs from a directory of
 *  its own inside the checkout's pmdoc, removed afterwards. */
function seedRefusals(root: string, seeds: readonly string[]): Map<string, string> {
  const envoy = join(root, "packages/envoy");
  const pmdoc = join(envoy, "internal/dispatch/pmdoc");
  if (!existsSync(pmdoc)) throw new Error(`${root} has no packages/envoy/internal/dispatch/pmdoc`);
  const module = /^module\s+(\S+)/m.exec(readFileSync(join(envoy, "go.mod"), "utf8"))?.[1];
  if (module === undefined) throw new Error(`${envoy}/go.mod names no module`);
  const program = mkdtempSync(join(pmdoc, "browsersampleseeds"));
  try {
    writeFileSync(join(program, "main.go"), SEED_CHECK(`${module}/internal/dispatch/pmdoc`));
    const run = Bun.spawnSync(["go", "run", "."], { cwd: program, stdin: Buffer.from(JSON.stringify(seeds)), stdout: "pipe", stderr: "pipe" });
    if (run.exitCode !== 0) throw new Error(`the seed check exited ${run.exitCode}: ${run.stderr.toString()}`);
    const refusals: unknown = JSON.parse(run.stdout.toString());
    if (!Array.isArray(refusals) || refusals.length !== seeds.length || !refusals.every((each) => typeof each === "string")) {
      throw new Error("the seed check answered no refusal or \"\" for each seed");
    }
    return new Map(seeds.map((seed, index) => [seed, refusals[index]]));
  } finally {
    rmSync(program, { force: true, recursive: true });
  }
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

async function generate(runId: string, run: string, root: string, out: string, groups?: string) {
  const texts = new Map<string, { seed: string; boxReadingSeed: boolean }>();
  const recordFiles = readdirSync(run).filter((name) => /^records-\d+-of-\d+\.jsonl$/.test(name)).sort();
  if (!recordFiles.length) throw new Error(`no records in ${run}`);
  for await (const row of jsonLines(join(run, recordFiles[0]))) {
    if (row.type === "text") texts.set(row.textId, { seed: row.seed, boxReadingSeed: row.boxReadingSeed });
  }
  // The browser check seeds each case by POST /api/v1/issues, which refuses a text outside the
  // Proof schema, so a case is chosen only where the server takes its seed.
  const refusals = seedRefusals(root, [...new Set([...texts.values()].map(({ seed }) => seed))]);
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
    }, refusals.get(seed.seed));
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
  const skipped = sampler.skipped();
  const uncovered = sampler.uncovered();
  const counts = {
    cases: cases.length,
    classes: tally(selected, (row) => row.classes),
    strata: tally(selected, (row) => row.strata),
    families: tally(selected, (row) => [familyOf(row)]),
    modes: tally(selected, (row) => [modeOf(row)]),
    seeded: selected.filter((row) => seedRank(row) !== 0).length,
    skipped: { texts: skipped.length, cases: skipped.reduce((sum, text) => sum + text.cases, 0) },
  };
  const head = {
    source: { run: runId, stage: "key" },
    policy: "One case per text-id first-two-part family, one per appearing class stratum (held-no-op by kind and read-back reason) in each key mode, and three cases from distinct texts per class stratum, deduplicated; unchanged seeds preferred, then lowest case id. A typed-stage class selects a case, but only its key stage is replayed. A case whose seed the server refuses as a new issue's spec (pmdoc.ParseWritten over no live document, the parse POST /api/v1/issues makes) is never chosen: `skipped` names each such text with its refusal and its cases, and `uncovered` each bucket that only such cases would fill.",
    counts,
    uncovered,
    control: { ...planted, title: `headless editor sample planted wrong word: ${planted.id} [${planted.class}]`,
      editor: { ...planted.editor, goMarkdown: planted.editor.goMarkdown.replace("Alpha", "Planted") } },
  };
  // One skipped text and one case a line, so a review of a changed sample reads as a diff of them.
  const lines = (rows: readonly unknown[]) => (rows.length === 0 ? "[]" : `[\n${rows.map((row) => `    ${JSON.stringify(row)}`).join(",\n")}\n  ]`);
  const top = JSON.stringify(head, null, 2).replace(/\n}$/, "");
  writeFileSync(out, `${top},\n  "skipped": ${lines(skipped)},\n  "cases": ${lines(cases)}\n}\n`);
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
  console.log("BROWSER_SAMPLE " + JSON.stringify({ ...counts, uncovered }));
}

if (import.meta.main) {
  const usage = "Usage: bun browser-sample.ts <run id> <extracted compare/head directory> <checkout root> <output JSON> [<browser-probe-groups.json>]";
  const args = process.argv.slice(2);
  if (args.length === 1 && args[0] === "--help") {
    console.log(usage);
  } else if (args.length !== 4 && args.length !== 5) {
    console.error(usage);
    process.exitCode = 2;
  } else {
    await generate(args[0], resolve(args[1]), resolve(args[2]), resolve(args[3]), args[4] === undefined ? undefined : resolve(args[4]));
  }
}
