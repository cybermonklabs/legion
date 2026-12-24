import { readFile, rename, rm, writeFile } from "node:fs/promises";
import { basename, dirname, join as joinPath } from "node:path";
import { parseArgs } from "node:util";
import { judge } from "./classes.ts";
import { type NamedText, renderPairs, renderReport } from "./render.ts";

interface Options {
  readonly comments: string;
  readonly receipts: string;
  readonly counts: string;
  readonly pairs: string;
  readonly findings: readonly string[];
  readonly traces: readonly string[];
}

function parseArguments(argv: readonly string[]): Options {
  const { values } = parseArgs({
    args: [...argv],
    options: {
      comments: { type: "string" },
      receipts: { type: "string" },
      counts: { type: "string" },
      pairs: { type: "string" },
      findings: { type: "string", multiple: true },
      trace: { type: "string", multiple: true },
    },
    strict: true,
  });
  const { comments, receipts, counts, pairs } = values;
  if (
    comments === undefined ||
    receipts === undefined ||
    counts === undefined ||
    pairs === undefined
  ) {
    throw new Error("--comments, --receipts, --counts and --pairs are required");
  }
  return {
    comments,
    receipts,
    counts,
    pairs,
    findings: values.findings ?? [],
    traces: values.trace ?? [],
  };
}

function readNamed(paths: readonly string[]): Promise<NamedText[]> {
  return Promise.all(
    paths.map(async (path) => ({ name: basename(path), text: await readFile(path, "utf8") }))
  );
}

async function writeWhole(path: string, text: string): Promise<void> {
  const temporary = joinPath(dirname(path), `.${basename(path)}.${process.pid}.tmp`);
  try {
    await writeFile(temporary, text);
    await rename(temporary, path);
  } catch (error) {
    await rm(temporary, { force: true });
    throw error;
  }
}

async function run(argv: readonly string[]): Promise<string> {
  const options = parseArguments(argv);
  const [[comments, receipts, counts], findings, traces] = await Promise.all([
    Promise.all(
      [options.comments, options.receipts, options.counts].map((path) => readFile(path, "utf8"))
    ),
    readNamed(options.findings),
    readNamed(options.traces),
  ]);
  const report = judge({
    comments: comments ?? "",
    receipts: receipts ?? "",
    counts: counts ?? "",
  });
  const pairs = renderPairs(report);
  const document = renderReport(report, findings, traces, {
    name: basename(options.pairs),
    rows: pairs.rows,
  });
  await writeWhole(options.pairs, pairs.text);
  return document;
}

if (import.meta.main) {
  try {
    process.stdout.write(await run(Bun.argv.slice(2)));
  } catch (error) {
    process.stderr.write(`${error instanceof Error ? error.message : String(error)}\n`);
    process.exit(1);
  }
}
