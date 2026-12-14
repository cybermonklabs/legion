import { createHash } from "node:crypto";
import { lstatSync, readFileSync, readdirSync, writeFileSync } from "node:fs";
import { dirname, extname, join, relative, resolve } from "node:path";
import { type CensusSource, type CensusText, crCount, type FrozenCensus, lfText, type Normalized, readCountShapes, sha256, textHash } from "./key-census-corpus.ts";

const CARET = "\u2038";
const DATA: Record<string, true> = { ".json": true, ".jsonl": true, ".ndjson": true };
const INPUT_FIELDS: Record<string, true> = { before: true, beforeKey: true, input: true, raw: true, seed: true, text: true, witness: true };
const SKIPPED_DIRECTORIES = [".cache", ".git", ".jj", "deps", "node_modules"];
const REVIEWERS = ["DeepRa2e-probes.8gYt0v", "Quality8311r143-probes", "Deep8311re8f-probes", "Deep8311r3b3-probes", "Deep8311r807-probes"];
const POSTED = ["pr-issue-comments.jsonl", "pr-review-comments.jsonl", "pr-reviews.jsonl", "dispatch-reviewer-tester-comments.jsonl"];
const USAGE = "usage: bun build-key-census.ts --scratch <directory> --table <v21.md> --posted <directory> [--supplement <file>]... --out <set1.json>";
/** The extracted supplements the plans place in set 1, by the SHA-256 of their bytes; any other file is refused before it is parsed.
 *  `field` is the supplement's own `role` value where its schema carries one. The tester's v2 and v3 files are read as receipts beside
 *  v1 and each delta, so that each text keeps every provenance; v3 alone drops four of v1's texts, which v1 and v2 still hold. */
const SUPPLEMENTS: Readonly<Record<string, { readonly role: string; readonly schema: string; readonly field?: string }>> = {
  f9f15169deebb3f895ccbebccbb88ef9983b7a032b57274b34230319fea09ec9: { field: "tester-posted", role: "tester-posted-v1", schema: "newline-key-census-supplement-v192" },
  "4cc246066a0eed5c05a7e3eaba71d0d4148d7becab72593f1c33296c47ae2c22": { role: "tester-posted-v1-to-v2-delta", schema: "newline-key-census-supplement-delta" },
  "73f6e5d4e147adc5d3903185d5b6c66e8aeb6fde9bd5f85dc1b4dfdd5efd1615": { field: "tester-posted", role: "tester-posted-v2", schema: "newline-key-census-supplement-v192" },
  "81137add679942d540f6a418d64842cb5f826701ed3beac32898815cf1365723": { role: "tester-posted-v2-to-v3-delta", schema: "newline-key-census-supplement-delta" },
  be2e76e946ae06993399a4b92d16f88a53732b1b6b44327af5c2a3d5c4cbff4d: { field: "tester-posted", role: "tester-posted-v3", schema: "newline-key-census-supplement-v192" },
  "6c476ae9d641e50d87a612db7de432504e69115a3c60b0e210ecd434bfe10f13": { field: "tester-logged", role: "tester-logged-v3", schema: "newline-key-census-supplement-v192" },
  "52fe95da5972128d0dc4ba9fc2dd7ea8af23b29884abb49c3fe91ec28c70ff9c": { field: "audit-probe-programs", role: "audit-probe-programs", schema: "newline-key-census-supplement-v192" },
  e8ca1a7a7aff73a693e11097c3453177713caac3006fed95907ef396e7062311: { role: "reviewer-posted-tier-a", schema: "reviewer-posted-probe-texts/1" },
};
const MARKER = /^[ \t>]*(?:[-+*]|[0-9]+[.)])(?:[ \t]|$)/m;

/** A source label as this public repository may hold it: a storage bucket's or a private network host's name is written as a
 *  placeholder, and the rest of the label stays, so each label still names its artifact. Texts are never rewritten. */
function publicLabel(label: string): string {
  return label.replace(/gs:\/\/[^/\s]+\//g, "gs://<build-bucket>/").replace(/\b[a-z0-9-]+(?:\.[a-z0-9-]+)*\.ts\.net\b/gi, "<tailnet-host>");
}
type Found = { text: string; label: string };

function inlineTexts(document: string, label: string): Found[] {
  const found: Found[] = [];
  const lines = document.split(/\r?\n/);
  for (const [line, source] of lines.entries()) {
    for (const match of source.matchAll(/"(?:[^"\\]|\\.)*"/g)) {
      // An attribute value such as `run="…"` is prose; skipping it keeps later quotes paired.
      if (/(?:^|\s)[\w-]+\s*=\s*$/.test(source.slice(0, match.index))) continue;
      let text: unknown;
      try { text = JSON.parse(match[0]); } catch {
        // A Markdown table cell writes a literal pipe as `\|`, which JSON does not accept as an escape.
        try { text = JSON.parse(match[0].replaceAll("\\|", "|")); } catch { continue; }
      }
      if (typeof text === "string" && (text.includes(CARET) || MARKER.test(text))) {
        found.push({ label: `${label}:L${line + 1}:C${match.index! + 1}`, text });
      }
    }
    for (const match of source.matchAll(/(`+)(.+?)\1(?!`)/g)) {
      const code = match[2];
      // A quoted span is read above; a JSON object is a probe's printed record and a ` *  ` span a source comment line, never list input.
      if (/^\s*".*"\s*$/.test(code) || /^(?:\/\*\*| \*  )/.test(code)) continue;
      if (/^\s*[[{]/.test(code)) {
        try {
          if (typeof JSON.parse(code) === "object") continue;
        } catch {
          // Not JSON: the span is read as Markdown below.
        }
      }
      const text = code.replace(/\\(?:([nrt])|u([0-9a-fA-F]{4}))/g, (_, letter: string | undefined, hex: string | undefined) =>
        letter === undefined ? String.fromCharCode(Number.parseInt(hex!, 16)) : letter === "n" ? "\n" : letter === "r" ? "\r" : "\t");
      if (text.includes(CARET) || MARKER.test(text)) found.push({ label: `${label}:L${line + 1}:C${match.index! + 1}:code`, text });
    }
  }
  for (let line = 0; line < lines.length; line++) {
    const open = /^( {0,3})(`{3,}|~{3,})[ \t]*([^`\s]*)[^`]*$/.exec(lines[line]);
    if (open === null) continue;
    const [, indent, fence, info] = open;
    let end = line + 1;
    while (end < lines.length && !new RegExp(`^ {0,3}${fence[0] === "`" ? "`" : "~"}{${fence.length},}[ \\t]*$`).test(lines[end])) end++;
    const body = lines.slice(line + 1, end).map((each) => each.replace(new RegExp(`^ {0,${indent.length}}`), "")).join("\n");
    if (["", "text", "txt", "markdown", "md", "gfm"].includes(info.toLowerCase()) && (body.includes(CARET) || MARKER.test(body))) {
      found.push({ label: `${label}:L${line + 1}:fence`, text: body });
    }
    line = end;
  }
  return found;
}

function postedTexts(value: unknown, label: string): Found[] {
  if (typeof value === "string") return inlineTexts(value, label);
  if (Array.isArray(value)) return value.flatMap((child, index) => postedTexts(child, `${label}[${index}]`));
  if (value === null || typeof value !== "object") return [];
  return Object.entries(value).flatMap(([key, child]) => postedTexts(child, `${label}.${key}`));
}

function inputTexts(value: unknown, label = "$"): Found[] {
  if (Array.isArray(value)) {
    if (value.length === 2 && value.every((child) => typeof child === "string") && value[1].includes(CARET)) {
      return [{ label: `${label}[1] (${value[0]})`, text: value[1] }];
    }
    return value.flatMap((child, index) => typeof child === "string"
      ? child.includes(CARET) ? [{ label: `${label}[${index}]`, text: child }] : []
      : inputTexts(child, `${label}[${index}]`));
  }
  if (value === null || typeof value !== "object") return [];
  const object = value as Record<string, unknown>;
  const found: Found[] = [];
  if (typeof object.markdown === "string" && object.markdown.startsWith("# Intent table for the newline key")) {
    found.push(...inlineTexts(object.markdown, `${label}.markdown`));
  }
  for (const [key, child] of Object.entries(object)) {
    if (Object.hasOwn(INPUT_FIELDS, key) && typeof child === "string") {
      if (object.type !== "text" && !("start" in object && "end" in object && "text" in object)) {
        found.push({ label: `${label}.${key}`, text: child });
      }
    } else if (typeof child === "object" && child !== null) {
      found.push(...inputTexts(child, `${label}.${key}`));
    }
  }
  return found;
}

function rejected(path: string, scratch: string): string | undefined {
  const parts = relative(scratch, path).split("/");
  if (lstatSync(path).isSymbolicLink()) return "symlink; target contents not read";
  if (parts.some((part) => SKIPPED_DIRECTORIES.includes(part))) return "dependency or version-control state; contents not read";
  if (/transcript/i.test(path)) return "transcript material; contents not read";
  if (path.endsWith(".md")) return undefined;
  if (parts[0] === "l2760-audit" && !REVIEWERS.includes(parts[1])) return "outside the five named reviewer probe directories, where only Markdown reports are read; contents not read";
  if (parts[0].startsWith("tester-")) {
    if (parts.slice(1).some((part) => part.startsWith("impl-") || part === "tools")) return "copied tools or generated comparison run, not a separately posted probe input; contents not read";
    if (parts.slice(1).some((part) => part === "records" || part === "records-control")) return "production document captures, not synthetic probe data; contents not read";
  }
  if (path.endsWith(".log") || path.endsWith(".attempts")) return "run log, not posted probe data; contents not read";
  if (/\.(?:tar\.gz|tgz|gz|bin)$/.test(path) || /\/part-[0-9]+$/.test(path)) return "archive; members not extracted or read";
  if (/\.(?:[cm]?[jt]s|py|sh)$/.test(path)) return "program, not data; contents not read";
  if (/\.(?:txt|diff|tsv)$/.test(path)) return "plain-text export or diff, neither a data file nor a Markdown report; contents not read";
  if (!Object.hasOwn(DATA, extname(path))) return "not a JSON, JSONL or Markdown file; contents not read";
  return undefined;
}

function main(): void {
  const values = new Map<string, string>();
  const supplements: string[] = [];
  const argv = process.argv.slice(2);
  for (let i = 0; i < argv.length; i += 2) {
    if (argv[i] === "--supplement" && argv[i + 1] !== undefined) {
      supplements.push(resolve(argv[i + 1]));
      continue;
    }
    if (!["--scratch", "--table", "--posted", "--out"].includes(argv[i]) || argv[i + 1] === undefined || values.has(argv[i])) throw new Error(USAGE);
    values.set(argv[i], resolve(argv[i + 1]));
  }
  const required = (flag: string) => { const value = values.get(flag); if (value === undefined) throw new Error(`missing ${flag}`); return value; };
  const scratch = required("--scratch");
  const records: CensusSource[] = [];
  const inputs = new Map<string, Map<string, Set<string>>>();
  const crTexts = new Map<string, string>();
  const add = (written: string, path: string, label: string) => {
    const original = written.replaceAll(CARET, "");
    const text = lfText(original);
    if (text !== original) crTexts.set(original, text);
    let sources = inputs.get(text);
    if (sources === undefined) inputs.set(text, sources = new Map());
    let labels = sources.get(path);
    if (labels === undefined) sources.set(path, labels = new Set());
    labels.add(publicLabel(label));
  };
  const addFile = (path: string, role?: string) => {
    const source = role === "canonical" ? "zz-compare/reviewer-contracts-v44.json" : relative(scratch, path);
    const reason = role === undefined ? rejected(path, scratch) : undefined;
    if (reason !== undefined) { records.push({ path: source, reason, status: "rejected" }); return; }
    const raw = readFileSync(path, "utf8");
    let found: Found[];
    try {
      if (role === "canonical") {
        const rows = JSON.parse(raw) as { id: string; text: string }[];
        if (rows.length !== 240) throw new Error(`expected 240 canonical contracts, got ${rows.length}`);
        found = rows.map(({ id, text }, index) => ({ label: `$[${index}] (${id})`, text }));
      } else if (role === "posted") {
        found = raw.split(/\r?\n/).flatMap((line, index) => {
          if (line.trim() === "") return [];
          const record: unknown = JSON.parse(line);
          const id = typeof record === "object" && record !== null && "source" in record && typeof record.source === "string" ? record.source : `L${index + 1}`;
          return postedTexts(record, `L${index + 1} (${id})`);
        });
      } else if (role !== undefined || extname(path) === ".md") {
        found = inlineTexts(raw, "$");
      } else if (extname(path) === ".json") {
        found = inputTexts(JSON.parse(raw));
      } else {
        found = raw.split(/\r?\n/).flatMap((line, index) => line.trim() === "" ? [] : inputTexts(JSON.parse(line), `L${index + 1}`));
      }
    } catch (error) {
      if (role !== undefined) throw error;
      records.push({ path: source, reason: `invalid JSON: ${(error as Error).message}`, sha256: sha256(raw), status: "rejected" });
      return;
    }
    for (const { text, label } of found) add(text, source, label);
    records.push({ occurrences: found.length, path: source, role, sha256: sha256(raw), status: found.length === 0 ? "rejected" : "included",
      texts: new Set(found.map(({ text }) => text.replaceAll(CARET, ""))).size,
      ...(found.length === 0 ? { reason: "no synthetic input fields, marked row strings or JSON-quoted list Markdown" } : {}),
    });
  };
  addFile(join(import.meta.dir, "reviewer-contracts-v44.json"), "canonical");
  addFile(required("--table"), "intent-table-v21");
  const posted = required("--posted");
  for (const name of POSTED) addFile(join(posted, name), "posted");
  records.push({ path: relative(scratch, join(posted, "dispatch-comments.json")), reason: "every Dispatch comment of the issue, whatever its author; its reviewer and tester comments are read from dispatch-reviewer-tester-comments.jsonl", status: "rejected" });
  const roots = [join(scratch, "l2760-audit")];
  roots.push(...readdirSync(scratch, { withFileTypes: true }).filter((entry) => entry.isDirectory() && entry.name.startsWith("tester-")).map((entry) => join(scratch, entry.name)).sort());
  const walk = (directory: string) => {
    for (const entry of readdirSync(directory, { withFileTypes: true }).sort((a, b) => a.name < b.name ? -1 : a.name > b.name ? 1 : 0)) {
      const path = join(directory, entry.name);
      if (entry.isDirectory()) {
        if (SKIPPED_DIRECTORIES.includes(entry.name)) records.push({ path: relative(scratch, path) + "/", reason: "dependency or version-control directory; not traversed", status: "rejected" });
        else if (supplements.some((supplement) => dirname(supplement) === path)) {
          records.push({ path: relative(scratch, path) + "/", reason: "the supplements' extraction directory; only the --supplement files in it are read, after their SHA-256 is checked", status: "rejected" });
        } else walk(path);
      } else addFile(path);
    }
  };
  for (const directory of roots) walk(directory);
  for (const path of supplements) {
    const bytes = readFileSync(path);
    const digest = createHash("sha256").update(bytes).digest("hex");
    const known = SUPPLEMENTS[digest];
    if (known === undefined) throw new Error(`${path} has SHA-256 ${digest}, which is no supplement a plan names`);
    const { field, role, schema } = known;
    const supplement: unknown = JSON.parse(bytes.toString("utf8"));
    if (typeof supplement !== "object" || supplement === null || !("schema" in supplement) || supplement.schema !== schema ||
        (field !== undefined && (!("role" in supplement) || supplement.role !== field)) || !("texts" in supplement) || !Array.isArray(supplement.texts)) {
      throw new Error(`${path} is not the ${role} supplement`);
    }
    const source = relative(scratch, path);
    const distinct = new Set<string>();
    for (const [index, entry] of supplement.texts.entries()) {
      if (typeof entry !== "object" || entry === null || !("text" in entry) || typeof entry.text !== "string" ||
          !("sources" in entry) || !Array.isArray(entry.sources) || !entry.sources.every((each: unknown) => typeof each === "string")) {
        throw new Error(`${path}: text ${index} has no text and source labels`);
      }
      const id = "id" in entry && typeof entry.id === "string" ? entry.id : `$.texts[${index}]`;
      for (const label of entry.sources) add(entry.text, source, `${id} from ${label}`);
      distinct.add(entry.text);
    }
    records.push({ occurrences: supplement.texts.length, path: source, role, sha256: digest, status: "included", texts: distinct.size });
    const artifacts = "sources" in supplement && Array.isArray(supplement.sources) ? supplement.sources : [];
    for (const [index, artifact] of artifacts.entries()) {
      if (typeof artifact !== "object" || artifact === null || !("label" in artifact) || typeof artifact.label !== "string") {
        throw new Error(`${path}: source ${index} has no label`);
      }
      // The audit supplement names local program files by path alone; the tester supplement also gives each artifact's hash.
      const hash = "sha256" in artifact && typeof artifact.sha256 === "string" ? { sha256: artifact.sha256 } : {};
      records.push({ path: publicLabel(artifact.label), role: `${role}-artifact`, status: "included", ...hash });
    }
  }
  for (const { label, text } of readCountShapes()) {
    const path = `read-count-shapes/${label}`;
    add(text, path, "count.ts; textarea-list-source-reading.test.ts; deterministic word salt x");
    records.push({ occurrences: 1, path, role: "read-count-shape", status: "included", texts: 1 });
  }
  const idOf = (text: string) => `set1/${sha256(text).slice(0, 20)}`;
  const texts: CensusText[] = [...inputs].map(([text, sources]) => ({
    id: idOf(text), text,
    sources: [...sources].sort(([a], [b]) => a < b ? -1 : a > b ? 1 : 0).map(([path, labels]) => ({ labels: [...labels].sort(), path })),
  })).sort((a, b) => a.id < b.id ? -1 : a.id > b.id ? 1 : 0);
  if (new Set(texts.map(({ id }) => id)).size !== texts.length) throw new Error("text identifier collision");
  const normalized: Normalized[] = [...crTexts].map(([original, text]) => ({ crs: crCount(original), from: idOf(original), to: idOf(text) }))
    .sort((a, b) => a.from < b.from ? -1 : a.from > b.from ? 1 : 0);
  const corpus: FrozenCensus = {
    definition: "Every UTF-16 caret offset 0 through text.length inclusive (a superset of list item lines) of each text's LF form, CRLF and then each lone CR written as LF as a textarea's value holds them; exact-text deduplication after that; U+2038 removed.",
    normalized, schema: "newline-key-census-set1-v192", sizes: { carets: texts.reduce((n, { text }) => n + text.length + 1, 0), texts: texts.length },
    sources: records, texts, textsSha256: textHash(texts),
  };
  const out = required("--out");
  if (!out.endsWith(".json.gz")) throw new Error(`--out ${out} must name the compact gzip file, <name>.json.gz`);
  // gzip -9 -n stores no name or time, so the same corpus always gives the same committed bytes.
  const zipped = Bun.spawnSync(["gzip", "-9", "-n", "-c"], { stdin: new TextEncoder().encode(JSON.stringify(corpus)) });
  if (zipped.exitCode !== 0) throw new Error(`gzip -9 -n failed: ${zipped.stderr.toString()}`);
  writeFileSync(out, zipped.stdout);
  console.log(JSON.stringify({ includedSources: records.filter(({ status }) => status === "included").length, out,
    rejectedSources: records.filter(({ status }) => status === "rejected").length, sizes: corpus.sizes, textsSha256: corpus.textsSha256 }));
}

main();
