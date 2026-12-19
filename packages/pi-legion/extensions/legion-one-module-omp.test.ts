import { afterEach, expect, test } from "bun:test";
import { cp, readdir, readFile, realpath, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { fileURLToPath } from "node:url";
import {
  type Block,
  type Cleanup,
  deliveryFor,
  isSelfCheck,
  messageStream,
  newestMessage,
  ompRoot,
  type Request,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { observeAction } from "@legion/test-fixtures/action-observation";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { settled, until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import dashboardPages from "../../contracts/src/dashboard-pages.json" with { type: "json" };
import envoyPackage from "../../pi-envoy/package.json" with { type: "json" };
import roleSkillsTable from "../../pi-shared/src/role-skills.json" with { type: "json" };
import {
  buildOneModuleCopy,
  compareCopyImports,
  copiedPopulations,
  ENTRIES,
  EVAL_LOG,
  evaluationStatement,
  instrumentFile,
  isExecutableSourceFile,
  LEGION_ENTRY,
  type OneModuleCopy,
  staticImportChain,
  TRANSPORT,
  unobservedLinkedFiles,
} from "../test/one-module-copy";
import {
  buildCountReport,
  COUNT_REPORT,
  type ContextKeyFamily,
  EvaluationLine,
  parseEvaluationFrame,
  writeCountReport,
} from "../test/one-module-counter";

// One extension load evaluates each source file once, on the real Oh My Pi. Its legacy loader
// imports each entry with `?mtime=<tag>`, a tag of that load, and rewrites each graph file's
// imports as Bun loads it: on merge-base Oh My Pi, a workspace package imported by name from a
// file reached by name alone loses the tag, so `packages/envoy-client/src/transport.ts` evaluates
// twice in one Legion pane (once under the entry's tag and once with no query; dispatch://INFRA-8096).
// Context-owned source records under the fix use `?mtime=<rank>` or `?omp-context=<rank>`, sharing
// one numeric rank per extension load.
//
// The evidence comes from inside the pane's own process. A separate probe extension would get a
// load and a tag of its own, so the pane loads a copy of the two entries and of every workspace
// package they reach (test/one-module-copy.ts), where every copied executable source file carries
// one kind-neutral appended statement that writes its physical file, `process.pid`, and raw
// `Error().stack` to `LEGION_TEST_EVAL_LOG` on each evaluation.
// The second row holds the copy to the checkout: every copied executable file carries its
// statement, import specifiers and resolutions match the checkout, and each population is inventoried.
//
// LEGION_TEST_OMP names the binary, the fork pin in .omp-pin that CI's pi-legion job installs
// (.github/actions/install-omp). The pane is an ordinary session, with no LEGION_* variable, no
// ENVOY_URL and no NATS server: module evaluation depends on none of them, and with neither
// ENVOY_URL nor ENVOY_NATS_URL nor a profile envoy.json the session's Envoy is off
// (`envoySettings` in packages/envoy-client/src/envoy-settings.ts). A run without the binary skips
// the pane's row, except on GitHub Actions, where a skip would hide the only run of the check on
// the host that ships it.
const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";

// The two pane rows each start a cold Oh My Pi pane, which reads 5-6 s, more than Bun's 5000 ms
// default. In a builds Job (2 CPUs) on 2026-12-09, on the merge-base Oh My Pi, the count row took
// 10.2 s (its copy built first) and the asset row, with four scripted turns, 7.0 s. Each takes the
// guard of the cold role-pane rows
// (packages/pi-legion/package.json's "//" note), in every mode: `useRowGuard` for the shared wait's
// deadline, the same value as `test`'s third argument for Bun's row kill, and as the afterEach's own
// hook timeout, whose raw awaits (killing omp, stopping the stand-in) also outlast 5000 ms under load.
const COLD_PANE_GUARD_MS = 300_000;

// The copy's row builds the copy when it runs first, checks every copied executable file's
// appended statement, scans and resolves every import from both sides, and walks linked
// dependencies outside the copy: 8.4 s in an issue pod (gVisor, shared CPUs) when it builds the copy
// itself, more than Bun's 5000 ms default. Its guard is well above twice that, for dev-box load.
const COPY_GUARD_MS = 60_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

/** The copy's scratch root, which the file's hooks make and remove. */
const scratch = temporaryDirectory("legion-one-module-copy-");
/** Per-row scratch directories for the pane-free counter controls. */
const counterDirs = temporaryDirectories("legion-counter-control-");
let built: Promise<OneModuleCopy> | undefined;

/** The copy P1 and P2 share, built into `scratch` by whichever row runs first. */
function oneModuleCopy(): Promise<OneModuleCopy> {
  built ??= buildOneModuleCopy(scratch);
  return built;
}

/** The id of the RPC `get_state` request whose answer shows that the pane started. */
const STATE_REQUEST = "one-module-state";

/** Decodes a context record key (`?mtime=<n>` or `?omp-context=<n>`) from an evaluation line,
 *  failing with a message that prints the key when the frame or key is in neither family. */
function requireContextKey(
  line: EvaluationLine,
  context: string
): { readonly family: ContextKeyFamily; readonly rank: number; readonly raw: string } {
  const parsed = parseEvaluationFrame(line.frame);
  if (!parsed.ok) {
    throw new Error(
      `${line.file} recorded an unparseable evaluation frame (${parsed.reason}): ${JSON.stringify(parsed.raw)}\n${context}`
    );
  }
  if (parsed.key.kind !== "context") {
    const printedKey =
      parsed.key.kind === "plain"
        ? "(plain: no query)"
        : parsed.key.kind === "native-asset"
          ? parsed.key.raw
          : parsed.key.key;
    throw new Error(
      `${line.file} evaluated under key ${printedKey} (${parsed.location}), which is in neither ?mtime= nor ?omp-context=\n${context}`
    );
  }
  return { family: parsed.key.family, rank: parsed.key.rank, raw: parsed.key.raw };
}

/** This file as a timing driver names its rows, from the repository's root. Each pane row hands
 * `observeAction` its own title, the full name the driver selects it by, and asserts on what the
 * action returned once the action's time is recorded. */
const THIS_FILE = "packages/pi-legion/extensions/legion-one-module-omp.test.ts";

/** What the pane's own process evaluated, read once the pane had answered `get_state` and the
 * evaluation log held a line of each entry from its process: what the row asserts on, and all it
 * asserts on. */
interface PaneEvaluations {
  /** The pane's answer to `get_state`. */
  readonly answer: object | undefined;
  /** The pane's pid. */
  readonly pid: number;
  /** Every line of the evaluation log from the pane's process. */
  readonly own: readonly EvaluationLine[];
  /** Each entry's lines among them. */
  readonly entryLines: ReadonlyMap<string, readonly EvaluationLine[]>;
  /** transport.ts's lines among them. */
  readonly transports: readonly EvaluationLine[];
}

/**
 * The whole action of the row below, past its preconditions on the copy: starts a pane of the
 * copy's two entries against a stand-in that serves no model, asks it for `get_state`, waits for
 * the answer and for a line of each entry from its process in the evaluation log, reads that log,
 * and writes the count report when LEGION_TEST_COUNT_REPORT names a path. It asserts nothing.
 */
async function observeTransportEvaluations(
  binary: string,
  copy: OneModuleCopy
): Promise<PaneEvaluations> {
  const { root, home, workspace, sessions } = await ompRoot(
    binary,
    "legion-one-module-omp-",
    cleanup
  );
  // No turn runs; the profile still needs a model, and none may reach a real one.
  const { base } = serveStandin(cleanup, () => new Response("not served", { status: 404 }));
  await writeStandinProfile(home, base);
  const log = path.join(root, "evaluations.jsonl");
  const frames: object[] = [];
  let answer: object | undefined;
  const rpc = spawnRpc(
    binary,
    {
      extensions: ENTRIES.map((entry) => path.join(copy.root, entry)),
      home,
      workspace,
      sessions,
      env: { [EVAL_LOG]: log },
      onFrame: (frame) => {
        if ("type" in frame && frame.type === "response" && "id" in frame) {
          if (frame.id === STATE_REQUEST) answer = frame;
        } else {
          frames.push(frame);
        }
      },
    },
    cleanup
  );
  rpc.send({ id: STATE_REQUEST, type: "get_state" });

  // 1. Collect the pane's own pid and every log line from that pid, for both entries and for
  //    transport.ts, before decoding any record key.
  const readLog = async (): Promise<EvaluationLine[]> =>
    completeLines(await readFile(log, "utf8").catch(() => "")).map((line) =>
      EvaluationLine.parse(JSON.parse(line))
    );
  const evaluations = await Promise.race([
    until(
      "the pane's get_state answer, and a line of each entry from the pane's process in the evaluation log",
      async () => {
        if (answer === undefined) return undefined;
        const lines = await readLog();
        const own = lines.filter((line) => line.pid === rpc.pid);
        return ENTRIES.every((entry) => own.some((line) => line.file === entry))
          ? lines
          : undefined;
      }
    ),
    rpc.closed,
  ]).catch(async (error: unknown) => {
    const written = await readFile(log, "utf8").catch(() => "(no log)");
    const seen = frames.map((frame) => JSON.stringify(frame)).join("\n");
    throw new Error(
      `${error}\nthe evaluation log:\n${written}\nthe pane's frames other than responses:\n${seen}`
    );
  });
  const own = evaluations.filter((line) => line.pid === rpc.pid);
  const entryLines = new Map<string, readonly EvaluationLine[]>(
    ENTRIES.map((entry) => [entry, own.filter((line) => line.file === entry)])
  );
  const transports = own.filter((line) => line.file === TRANSPORT);

  // 2. Write the count report when LEGION_TEST_COUNT_REPORT names a path, before any assertion,
  //    so a failing run still leaves the report. The variable changes no assertion.
  const reportPath = process.env[COUNT_REPORT];
  if (reportPath !== undefined && reportPath.length > 0) {
    const unobservedLinked = await unobservedLinkedFiles(copy);
    const report = buildCountReport({
      copy,
      pid: rpc.pid,
      evaluations,
      unobservedLinked,
    });
    await writeCountReport(reportPath, report);
  }
  return { answer, pid: rpc.pid, own, entryLines, transports };
}

test.skipIf(omp === undefined && !onActions)(
  "a pane of the pinned Oh My Pi evaluates transport.ts once per extension load, under that load's tag",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const copy = await oneModuleCopy();

    // The entries whose graph evaluates transport.ts as the loader loads it, by static imports;
    // the Legion entry's is the graph the row is about.
    const chains = new Map<string, readonly string[]>();
    for (const entry of ENTRIES) {
      const chain = await staticImportChain(copy, entry, TRANSPORT);
      if (chain !== undefined) chains.set(entry, chain);
    }
    const reach = [...chains].map(([entry, chain]) => `${entry}: ${chain.join(" -> ")}`);
    expect(
      chains.has(LEGION_ENTRY),
      `${LEGION_ENTRY}'s static imports reach ${TRANSPORT}; the entries that do:\n${reach.join("\n")}`
    ).toBe(true);

    const { answer, pid, own, entryLines, transports } = await observeAction(
      {
        file: THIS_FILE,
        name: "a pane of the pinned Oh My Pi evaluates transport.ts once per extension load, under that load's tag",
      },
      () => observeTransportEvaluations(omp, copy)
    );

    expect(answer, "the pane's answer to get_state").toMatchObject({ success: true });

    const context = [
      `the pane's pid: ${pid}`,
      `the entries that reach ${TRANSPORT}:`,
      ...reach,
      `the evaluation log for entries and ${TRANSPORT}:`,
      ...own
        .filter((line) => ENTRIES.includes(line.file) || line.file === TRANSPORT)
        .map((line) => JSON.stringify(line)),
    ].join("\n");

    // 3. Assert each entry evaluated exactly once in the pane's process.
    for (const entry of ENTRIES) {
      expect(
        entryLines.get(entry) ?? [],
        `${entry}'s evaluations in the pane's process\n${context}`
      ).toHaveLength(1);
    }

    // 4. Assert transport.ts's total evaluations in the pane's process equal the number of entry
    //    contexts whose static graph reaches it. On M this fails first (duplicate evaluation).
    expect(
      transports,
      `${TRANSPORT}'s total evaluations in the pane's process (expected ${chains.size}, one per reaching entry context)\n${context}`
    ).toHaveLength(chains.size);

    // 5. Only now decode each record key (`?mtime=<n>` or `?omp-context=<n>`, sharing one numeric
    //    rank). A key in neither family fails with a message printing the key.
    const entryRanks = new Map<string, number>();
    for (const entry of ENTRIES) {
      const line = entryLines.get(entry)?.[0];
      if (line === undefined) {
        throw new Error(`missing evaluation line for ${entry}\n${context}`);
      }
      entryRanks.set(entry, requireContextKey(line, context).rank);
    }
    expect(
      new Set(entryRanks.values()).size,
      `each extension entry must evaluate under a distinct context rank: ${JSON.stringify([...entryRanks])}\n${context}`
    ).toBe(ENTRIES.length);

    const decodedTransports = transports.map((line) => ({
      line,
      key: requireContextKey(line, context),
    }));
    for (const entry of chains.keys()) {
      const rank = entryRanks.get(entry);
      expect(
        decodedTransports.filter((item) => item.key.rank === rank),
        `${TRANSPORT}'s evaluations under context rank ${rank} of ${entry}'s load\n${context}`
      ).toHaveLength(1);
    }
    const reachingRanks = new Set(
      [...chains.keys()].map((entry) => entryRanks.get(entry)).filter((rank) => rank !== undefined)
    );
    expect(
      decodedTransports.filter((item) => !reachingRanks.has(item.key.rank)),
      `${TRANSPORT}'s evaluations under a context rank of no reaching extension load\n${context}`
    ).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

test(
  "the copy keeps every import specifier of the original and resolves each to the same place",
  async () => {
    useRowGuard(COPY_GUARD_MS);
    const copy = await oneModuleCopy();
    const populations = await copiedPopulations(copy);

    // Every copied executable source file must carry its appended evaluation statement.
    const missingStatement: string[] = [];
    for (const file of populations.executable) {
      const text = await readFile(path.join(copy.root, file), "utf8");
      if (!text.endsWith(evaluationStatement(file))) missingStatement.push(file);
    }
    expect(
      missingStatement,
      `copied executable files missing their appended evaluation statement (of ${populations.executable.length} executable files)`
    ).toEqual([]);

    // Declaration files are never instrumented.
    const instrumentedDeclarations: string[] = [];
    for (const file of populations.declaration) {
      const text = await readFile(path.join(copy.root, file), "utf8");
      if (text.endsWith(evaluationStatement(file))) instrumentedDeclarations.push(file);
    }
    expect(
      instrumentedDeclarations,
      `declaration files must not be instrumented (of ${populations.declaration.length} declaration files)`
    ).toEqual([]);

    const comparison = await compareCopyImports(copy);
    expect(comparison.files, `the source files of ${copy.packages.join(", ")}`).toBeGreaterThan(0);
    expect(
      comparison.differences,
      `the imports of a copied file that differ from its original's, of ${comparison.files} files and ${comparison.resolved} specifiers resolved`
    ).toEqual([]);

    const unobserved = await unobservedLinkedFiles(copy);
    expect(
      populations.executable.length,
      "instrumented executable files population"
    ).toBeGreaterThan(0);
    expect(populations.declaration.length, "declaration files population").toBeGreaterThan(0);
    expect(populations.other.length, "data/other files population").toBeGreaterThan(0);
    expect(unobserved.count, "unobserved linked dependency files population").toBeGreaterThan(0);
    console.info(
      `one-module-copy populations: instrumented executable=${populations.executable.length}, declaration=${populations.declaration.length}, data/other=${populations.other.length}, unobserved linked=${unobserved.count}`
    );
  },
  COPY_GUARD_MS
);

const FIXTURE_DIR = path.resolve(import.meta.dir, "../test/fixtures/one-module-counter");
const EXTERNAL_LOG = "LEGION_TEST_EXTERNAL_LOG";
const ExternalLogLine = z.object({ file: z.string(), pid: z.number() });
const DriverOutput = z.object({
  pid: z.number(),
  order: z.enum(["esm-first", "cjs-first"]),
  esm: z.object({
    cjsDefault: z.object({
      tag: z.string(),
      sum: z.number(),
      leaf: z.object({ tag: z.string(), value: z.number() }),
    }),
    cjsNamespaceKeys: z.array(z.string()),
    cjsNamespaceTag: z.string(),
    cjsNamespaceSum: z.number(),
    cjsNamespaceDefaultTag: z.string(),
    cjsNamespaceDefaultSum: z.number(),
    kindOpenNamespaceKeys: z.array(z.string()),
    importMetaResolveCjs: z.string(),
    importMetaResolveKindOpen: z.string(),
    esmRequireResolveCjs: z.string(),
    esmRequireResolveKindOpen: z.string(),
  }),
  cjs: z.object({
    cjsEntry: z.object({
      tag: z.string(),
      sum: z.number(),
      leaf: z.object({ tag: z.string(), value: z.number() }),
    }),
    kindOpenKeys: z.array(z.string()),
    resolvedCjsEntry: z.string(),
    resolvedCjsLeaf: z.string(),
    resolvedKindOpen: z.string(),
    inRequireCache: z.object({
      cjsEntry: z.boolean(),
      cjsLeaf: z.boolean(),
      kindOpen: z.boolean(),
    }),
  }),
  kindOpenRuns: z.number(),
});
type DriverOutput = z.infer<typeof DriverOutput>;

/** Normalizes absolute paths and `file://` URLs inside a fixture run directory to relative paths
 *  so original and instrumented runs compare 1:1. */
function normalizeDriverOutput(output: DriverOutput, runDir: string) {
  const relPath = (absolute: string): string => path.relative(runDir, absolute);
  const relUrl = (url: string): string => path.relative(runDir, fileURLToPath(new URL(url)));
  return {
    order: output.order,
    kindOpenRuns: output.kindOpenRuns,
    esm: {
      ...output.esm,
      importMetaResolveCjs: relUrl(output.esm.importMetaResolveCjs),
      importMetaResolveKindOpen: relUrl(output.esm.importMetaResolveKindOpen),
      esmRequireResolveCjs: relPath(output.esm.esmRequireResolveCjs),
      esmRequireResolveKindOpen: relPath(output.esm.esmRequireResolveKindOpen),
    },
    cjs: {
      ...output.cjs,
      resolvedCjsEntry: relPath(output.cjs.resolvedCjsEntry),
      resolvedCjsLeaf: relPath(output.cjs.resolvedCjsLeaf),
      resolvedKindOpen: relPath(output.cjs.resolvedKindOpen),
    },
  };
}

function countByFile(lines: readonly { readonly file: string }[]): Record<string, number> {
  const counts: Record<string, number> = {};
  for (const line of lines) {
    counts[line.file] = (counts[line.file] ?? 0) + 1;
  }
  return counts;
}

async function runFixtureSubprocess(options: {
  readonly fixtureRoot: string;
  readonly order: "esm-first" | "cjs-first";
  readonly externalLog: string;
  readonly evalLog?: string;
}): Promise<{
  readonly output: DriverOutput;
  readonly externalLines: readonly z.infer<typeof ExternalLogLine>[];
  readonly evalLines: readonly EvaluationLine[];
}> {
  const env: Record<string, string | undefined> = {
    ...process.env,
    BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    [EXTERNAL_LOG]: options.externalLog,
  };
  if (options.evalLog !== undefined) {
    env[EVAL_LOG] = options.evalLog;
  } else {
    delete env[EVAL_LOG];
  }
  const proc = Bun.spawn(
    [process.execPath, path.join(options.fixtureRoot, "driver.mjs"), options.order],
    {
      cwd: options.fixtureRoot,
      env,
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const [stdout, stderr, exitCode] = await Promise.all([
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
    proc.exited,
  ]);
  expect(
    exitCode,
    `fixture subprocess exited ${exitCode}\nstderr:\n${stderr}\nstdout:\n${stdout}`
  ).toBe(0);
  const output = DriverOutput.parse(JSON.parse(stdout.trim()));
  const externalLines = completeLines(await readFile(options.externalLog, "utf8").catch(() => ""))
    .map((line) => ExternalLogLine.parse(JSON.parse(line)))
    .filter((line) => line.pid === output.pid);
  const evalLines =
    options.evalLog === undefined
      ? []
      : completeLines(await readFile(options.evalLog, "utf8").catch(() => ""))
          .map((line) => EvaluationLine.parse(JSON.parse(line)))
          .filter((line) => line.pid === output.pid);
  return { output, externalLines, evalLines };
}

test("the evaluation statement preserves CommonJS and kind-open module behaviour, kind, resolution, and counts", async () => {
  const workDir = await realpath(counterDirs());
  const originalDir = path.join(workDir, "original");
  const instrumentedDir = path.join(workDir, "instrumented");
  await cp(FIXTURE_DIR, originalDir, { recursive: true });
  await cp(FIXTURE_DIR, instrumentedDir, { recursive: true });

  // Apply the exact same instrumentFile helper the copy uses to every executable fixture file.
  const instrumentedFiles: string[] = [];
  for (const name of (await readdir(instrumentedDir)).sort()) {
    if (!isExecutableSourceFile(name)) continue;
    await instrumentFile(path.join(instrumentedDir, name), name);
    instrumentedFiles.push(name);
  }
  expect(instrumentedFiles).toEqual([
    "cjs-entry.cjs",
    "cjs-leaf.cjs",
    "cjs-requirer.cjs",
    "driver.mjs",
    "esm-importer.mjs",
    "kind-open.js",
  ]);

  for (const order of ["esm-first", "cjs-first"] as const) {
    const original = await runFixtureSubprocess({
      fixtureRoot: originalDir,
      order,
      externalLog: path.join(workDir, `original-${order}-external.jsonl`),
    });
    const instrumented = await runFixtureSubprocess({
      fixtureRoot: instrumentedDir,
      order,
      externalLog: path.join(workDir, `instrumented-${order}-external.jsonl`),
      evalLog: path.join(workDir, `instrumented-${order}-eval.jsonl`),
    });

    // Export behaviour, chosen kind (require.cache, ES namespace shape of CJS), and native
    // resolution (require.resolve and import.meta.resolve) must match identically.
    expect(
      normalizeDriverOutput(instrumented.output, instrumentedDir),
      `behaviour, kind, and resolution for load order ${order}`
    ).toEqual(normalizeDriverOutput(original.output, originalDir));

    // External evaluation counts must match between original and instrumented runs.
    const originalExternalCounts = countByFile(original.externalLines);
    const instrumentedExternalCounts = countByFile(instrumented.externalLines);
    expect(
      instrumentedExternalCounts,
      `external evaluation counts for load order ${order}`
    ).toEqual(originalExternalCounts);

    // In the instrumented run, the instrument's own line count for each file equals its external count.
    const instrumentCounts = countByFile(instrumented.evalLines);
    expect(
      instrumentCounts,
      `instrument line counts vs external counts for load order ${order}`
    ).toEqual(instrumentedExternalCounts);

    // Every recorded instrument line must parse cleanly and name the exact physical fixture file.
    for (const line of instrumented.evalLines) {
      const parsed = parseEvaluationFrame(line.frame);
      expect(parsed.ok, `parsed frame for ${line.file}: ${JSON.stringify(line.frame)}`).toBe(true);
      if (parsed.ok) {
        expect(parsed.filePath).toBe(path.join(instrumentedDir, line.file));
      }
    }
  }

  // With LEGION_TEST_EVAL_LOG unset, the instrumented fixtures do nothing extra and write no log.
  const unsetEvalLog = path.join(workDir, "unset-eval.jsonl");
  const withoutLog = await runFixtureSubprocess({
    fixtureRoot: instrumentedDir,
    order: "esm-first",
    externalLog: path.join(workDir, "instrumented-unset-external.jsonl"),
  });
  expect(await readFile(unsetEvalLog, "utf8").catch(() => undefined)).toBeUndefined();
  expect(withoutLog.output.esm.cjsDefault.sum).toBe(42);
  expect(withoutLog.output.cjs.cjsEntry.sum).toBe(42);
});

test("the frame parser classifies record keys and marks unknown or missing frames incomplete", () => {
  // file:// URL and plain path, with and without function-name wrapper, with async, with/without :line:col.
  expect(
    parseEvaluationFrame(
      "Error\n    at file:///copy/packages/envoy-client/src/transport.ts?mtime=1700000:42:15"
    )
  ).toEqual({
    ok: true,
    frameLine: "at file:///copy/packages/envoy-client/src/transport.ts?mtime=1700000:42:15",
    location: "file:///copy/packages/envoy-client/src/transport.ts?mtime=1700000",
    filePath: "/copy/packages/envoy-client/src/transport.ts",
    key: { kind: "context", family: "mtime", rank: 1700000, raw: "?mtime=1700000" },
  });

  expect(
    parseEvaluationFrame(
      "    at <anonymous> (/copy/packages/envoy-client/src/transport.ts?omp-context=1700000:42:15)"
    )
  ).toEqual({
    ok: true,
    frameLine:
      "at <anonymous> (/copy/packages/envoy-client/src/transport.ts?omp-context=1700000:42:15)",
    location: "/copy/packages/envoy-client/src/transport.ts?omp-context=1700000",
    filePath: "/copy/packages/envoy-client/src/transport.ts",
    key: { kind: "context", family: "omp-context", rank: 1700000, raw: "?omp-context=1700000" },
  });

  expect(
    parseEvaluationFrame(
      "    at async module code (file:///copy/packages/pi-legion/extensions/legion.ts?omp-context=7:9)"
    )
  ).toEqual({
    ok: true,
    frameLine:
      "at async module code (file:///copy/packages/pi-legion/extensions/legion.ts?omp-context=7:9)",
    location: "file:///copy/packages/pi-legion/extensions/legion.ts?omp-context=7",
    filePath: "/copy/packages/pi-legion/extensions/legion.ts",
    key: { kind: "context", family: "omp-context", rank: 7, raw: "?omp-context=7" },
  });

  expect(
    parseEvaluationFrame(
      "    at file:///copy/packages/pi-legion/assets/native.node?omp-native-import:1:1"
    )
  ).toEqual({
    ok: true,
    frameLine: "at file:///copy/packages/pi-legion/assets/native.node?omp-native-import:1:1",
    location: "file:///copy/packages/pi-legion/assets/native.node?omp-native-import",
    filePath: "/copy/packages/pi-legion/assets/native.node",
    key: { kind: "native-asset", raw: "?omp-native-import" },
  });

  expect(parseEvaluationFrame("    at /copy/packages/envoy-client/src/transport.ts:10:5")).toEqual({
    ok: true,
    frameLine: "at /copy/packages/envoy-client/src/transport.ts:10:5",
    location: "/copy/packages/envoy-client/src/transport.ts",
    filePath: "/copy/packages/envoy-client/src/transport.ts",
    key: { kind: "plain" },
  });

  expect(
    parseEvaluationFrame("file:///copy/packages/envoy-client/src/transport.ts?mtime=99")
  ).toEqual({
    ok: true,
    frameLine: "file:///copy/packages/envoy-client/src/transport.ts?mtime=99",
    location: "file:///copy/packages/envoy-client/src/transport.ts?mtime=99",
    filePath: "/copy/packages/envoy-client/src/transport.ts",
    key: { kind: "context", family: "mtime", rank: 99, raw: "?mtime=99" },
  });

  // Unrecognized keys stay classified as unrecognized (never plain, never context).
  for (const query of [
    "?",
    "?mtime=abc",
    "?mtime=",
    "?omp-context=-1",
    "?mtime=1&omp-context=1",
    "?other=1",
    "#frag",
  ]) {
    const parsed = parseEvaluationFrame(`    at file:///copy/a.ts${query}:1:1`);
    expect(parsed.ok, `query ${query}`).toBe(true);
    if (parsed.ok) {
      expect(parsed.key, `query ${query}`).toEqual({ kind: "unrecognized", key: query });
    }
  }

  // Missing or non-file frames fail parsing cleanly.
  for (const bad of [
    "",
    "Error",
    "    at native",
    "    at [eval]:1:1",
    "    at anonymous (unknown)",
  ]) {
    expect(parseEvaluationFrame(bad).ok, `bad frame ${JSON.stringify(bad)}`).toBe(false);
  }

  // Count report groups context ranks, separates plain/native/incomplete, and never collapses incomplete to zero.
  const syntheticCopy: OneModuleCopy = {
    checkout: "/checkout",
    root: "/copy",
    packages: ["packages/pi-legion"],
    rootFiles: ["package.json"],
    populations: {
      executable: [
        "packages/envoy-client/src/transport.ts",
        "packages/pi-legion/extensions/legion.ts",
      ],
      declaration: ["packages/pi-shared/src/omp-host.d.ts"],
      other: ["packages/pi-legion/package.json"],
    },
  };
  const report = buildCountReport({
    copy: syntheticCopy,
    pid: 100,
    evaluations: [
      {
        file: "packages/pi-legion/extensions/legion.ts",
        pid: 100,
        frame: "Error\n    at file:///copy/packages/pi-legion/extensions/legion.ts?mtime=5:1:1",
      },
      {
        file: "packages/envoy-client/src/transport.ts",
        pid: 100,
        frame:
          "Error\n    at file:///copy/packages/envoy-client/src/transport.ts?omp-context=5:1:1",
      },
      {
        file: "packages/envoy-client/src/transport.ts",
        pid: 100,
        frame: "Error\n    at /copy/packages/envoy-client/src/transport.ts:1:1",
      },
      {
        file: "packages/pi-legion/assets/native.ts",
        pid: 100,
        frame:
          "Error\n    at file:///copy/packages/pi-legion/assets/native.ts?omp-native-import=1:1:1",
      },
      {
        file: "packages/envoy-client/src/transport.ts",
        pid: 100,
        frame: "Error\n    at file:///copy/packages/envoy-client/src/transport.ts?unknown=9:1:1",
      },
      { file: "packages/envoy-client/src/transport.ts", pid: 100, frame: "    at native" },
      {
        file: "packages/envoy-client/src/transport.ts",
        pid: 999,
        frame: "Error\n    at /copy/packages/envoy-client/src/transport.ts:1:1",
      },
    ],
    unobservedLinked: { count: 1, files: ["node_modules/.bun/zod/index.js"] },
  });

  expect(report.pid).toBe(100);
  expect(report.totalLinesInProcess).toBe(6);
  expect(report.foreignPidLines).toBe(1);
  expect(report.complete).toBe(false);
  expect(report.plainRecords).toHaveLength(1);
  expect(report.nativeAssetRecords).toHaveLength(1);
  expect(report.incompleteRecords).toHaveLength(2);
  expect(report.observedFiles["packages/envoy-client/src/transport.ts"]?.total).toBe(4);
  expect(report.observedFiles["packages/envoy-client/src/transport.ts"]?.complete).toBe(false);
  expect(
    report.observedFiles["packages/envoy-client/src/transport.ts"]?.byContextRank["5"]
  ).toHaveLength(1);
  expect(report.observedFiles["packages/pi-legion/extensions/legion.ts"]?.complete).toBe(true);
  expect(report.observedPopulation.count).toBe(2);
  expect(report.otherPopulations.declaration.count).toBe(1);
  expect(report.otherPopulations.other.count).toBe(1);
  expect(report.unobservedLinkedPopulation).toEqual({
    count: 1,
    files: ["node_modules/.bun/zod/index.js"],
  });
});

// A Legion pane reads the JSON assets its graph owns as data (`with { type: "json" }`), inside its
// own process, on the real Oh My Pi. The pane's graph imports no text asset, so this row reads its
// JSON assets; text-asset parity is proven by the fork's loader rows. Each asset shows in what the
// pane sends its stand-in:
// - packages/pi-shared/src/role-skills.json: of the skills this plugin's rows name, the first model
//   request's system prompt lists the Legion skills every row names and no community skill, which
//   is what a session outside a Legion pane is given (`sessionSkills`, src/role-skills.ts);
// - packages/contracts/src/dashboard-pages.json: the turn-end stale-ask reminder prints an old
//   ask's dashboard page, under a document segment the pages file names, as that ask's
//   `dispatch://` reference, since the session's link base is no plain URL (`linkFor`,
//   packages/envoy-client/src/dispatch-commands/links.ts);
// - packages/pi-envoy/package.json: every Dispatch request the pane's Envoy extension makes on its
//   own names the release that file holds (`PI_ENVOY_USER_AGENT`, extensions/envoy.ts).
// The pane loads both source entries from the checkout, against a stand-in that is its model, its
// Envoy listener and its Dispatch. The assets are imported here only to read what each request
// must carry; nothing here copies them or reaches a private export.

/** The checkout this file is in, whose two entries the pane loads. */
const CHECKOUT_ROOT = path.resolve(import.meta.dir, "..", "..", "..");
const MESSAGES = "/anthropic/v1/messages";
const OPEN_ASKS = "/api/v1/asks/open";
/** The issue, document and id of the one old ask the stand-in's Dispatch holds for the session. */
const ISSUE = "DSP-1";
const DOCUMENT_SLUG = "brief-md";
const ASK_ID = "00000000-0000-4000-8000-0000000000b1";
/** The open-asks snapshot's moment, and when the ask was opened: 25 hours before it, past the
 *  stale-ask check's 24-hour threshold. */
const AS_OF = "2026-12-01T12:00:00.000Z";
const OPENED_AT = "2026-11-30T11:00:00.000Z";
/** The stale-ask reminder's first sentence (`headerText`, packages/envoy-client/src/stale-asks.ts). */
const REMINDER_HEAD = "Before you end this turn, check the old asks you have open in Dispatch.";
/** A Dispatch link base that is no plain http(s) URL, since it carries a query: each link the
 *  session prints is then a `dispatch://` reference. */
const UNCLEAN_PUBLIC_URL = "http://dispatch.invalid/?links=references";

/** Every row of the role skill table, its comment aside. */
const ROLE_SKILL_ROWS = Object.entries(roleSkillsTable).flatMap(([key, row]) =>
  key === "//" || typeof row !== "object" ? [] : [row as Record<string, readonly string[]>]
);
/** Every skill a row names, of every source. */
const ROW_SKILLS = new Set(ROLE_SKILL_ROWS.flatMap((row) => Object.values(row).flat()));
/** The Legion skills the rows name, each once, in order. */
const LEGION_ROW_SKILLS = [...new Set(ROLE_SKILL_ROWS.flatMap((row) => row.legion ?? []))].sort();

/** One request the stand-in took: `seq` is its place in the order the server took them. */
interface RecordedRequest extends Request {
  readonly seq: number;
  readonly method: string;
  /** The query as the URL carried it, `?` included, or "" for none. */
  readonly query: string;
  readonly userAgent: string | null;
}

/** A Messages stream of one scripted reply. */
function reply(blocks: readonly Block[], id: string): Response {
  return new Response(messageStream(blocks, id), {
    headers: { "content-type": "text/event-stream" },
  });
}

/** A turn of the conversation: a Messages request with a system prompt and tools that is no
 *  self-check. The host's auxiliary requests carry neither, and a self-check names `<btw>`. */
const isTurn = (request: Request): boolean =>
  request.path === MESSAGES &&
  request.body.system !== undefined &&
  Array.isArray(request.body.tools) &&
  !isSelfCheck(request);

/** The skills a request's system prompt lists, by name: the `- <name>: <description>` lines of
 *  its `<skills>` block, in order. */
function listedSkills(request: Request): string[] {
  const system = request.body.system;
  const text = Array.isArray(system)
    ? system
        .map((block: unknown) =>
          typeof block === "object" &&
          block !== null &&
          "text" in block &&
          typeof block.text === "string"
            ? block.text
            : ""
        )
        .join("\n")
    : String(system);
  const block = /<skills>\n([\s\S]*?)\n<\/skills>/.exec(text);
  if (block === null) return [];
  return (block[1] ?? "")
    .split("\n")
    .flatMap((line) => /^- ([^:\s]+):/.exec(line)?.[1] ?? [])
    .sort();
}

/** Dispatch's open asks of `session`: one question on DSP-1's document, opened 25 hours before
 *  the snapshot, whose page is `page`. */
function openAsks(session: string, page: string): Record<string, unknown> {
  return {
    session_id: session,
    as_of: AS_OF,
    opened_since: false,
    count: 1,
    waiting_on_human: 1,
    waiting_on_agent: 0,
    asks: [
      {
        id: ASK_ID,
        ref: page,
        question: "Should the release wait for a longer soak?",
        kind: "question",
        urgency: "med",
        created_at: OPENED_AT,
        age_seconds: (Date.parse(AS_OF) - Date.parse(OPENED_AT)) / 1000,
        priority: null,
        priority_from: null,
        resolved_priority: null,
        owner: { issue: { key: ISSUE, title: "The release", assignee: null } },
        human_replied: false,
        last_reply: null,
        waiting_on: "human",
        waiting_on_person: "person@example.org",
      },
    ],
  };
}

/** What the asset row's pane left, read once its omp had ended: what the row asserts on, and all
 * it asserts on. */
interface AssetPane {
  /** The dashboard page of the stand-in's one open ask, under the pages file's first document
   *  segment. */
  readonly askPage: string;
  /** Every request the stand-in took, in order, copied once omp had ended. */
  readonly requests: readonly RecordedRequest[];
  /** The open-asks reads the stand-in answered with the old ask, by their place in `requests`. */
  readonly snapshotReads: readonly number[];
  /** Those requests, one line each, for every failure message. */
  readonly seen: string;
}

/**
 * The whole action of the row below: makes the pane's scratch root and its Envoy configuration,
 * serves the stand-in, starts the pane of the checkout's two entries with skills on and a link
 * base that is no plain URL, sends the prompt, waits for its run to end, ends omp, and copies the
 * requests. The stand-in answers the turn-end open-asks read with the one old ask, and every other
 * open-asks read 503: the arming read before the first turn and the self-check's (`since`) start
 * no side turn then. It asserts nothing.
 */
async function observeAssetPane(binary: string): Promise<AssetPane> {
  const { root, home, workspace, sessions } = await ompRoot(binary, "legion-asset-pane-", cleanup);
  await writeFile(path.join(root, "envoy.json"), "{}\n");
  const [segment] = dashboardPages.document_segments;
  if (segment === undefined) throw new Error("dashboard-pages.json names no document segment");
  const askPage = `/issues/${ISSUE}/${segment}/${DOCUMENT_SLUG}?ask=${ASK_ID}`;

  const requests: RecordedRequest[] = [];
  const snapshotReads: number[] = [];
  const { base } = serveStandin(cleanup, (url, body, request) => {
    const recorded: RecordedRequest = {
      seq: requests.length,
      method: request.method,
      path: url.pathname,
      query: url.search,
      body,
      userAgent: request.headers.get("user-agent"),
    };
    requests.push(recorded);
    if (url.pathname === MESSAGES) {
      if (isSelfCheck(recorded)) return reply([{ type: "text", text: "Nothing is open." }], "btw");
      if (!isTurn(recorded)) return reply([{ type: "text", text: "Routing hint." }], "aux");
      return newestMessage(body).includes(REMINDER_HEAD)
        ? reply([{ type: "text", text: "The ask stays open; its facts hold." }], "reminded")
        : reply([{ type: "text", text: "Done." }], "done");
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === OPEN_ASKS) {
      if (url.searchParams.has("since") || !requests.some(isTurn))
        return new Response("unavailable", { status: 503 });
      snapshotReads.push(recorded.seq);
      return Response.json(openAsks(url.searchParams.get("session") ?? "", askPage));
    }
    // The Envoy listener: any request answers with an interest, and a registration with the
    // consumer the listener gave the session (`deliveryFor`).
    const id = typeof body.session_id === "string" ? body.session_id : "";
    return Response.json({
      session_id: id,
      machine_id: "asset-pane-machine",
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, id),
    });
  });
  await writeStandinProfile(home, base);

  const runEnded = Promise.withResolvers<void>();
  const rpc = spawnRpc(
    binary,
    {
      extensions: ENTRIES.map((entry) => path.join(CHECKOUT_ROOT, entry)),
      home,
      workspace,
      sessions,
      skills: true,
      env: {
        ENVOY_URL: base,
        DISPATCH_URL: base,
        DISPATCH_PUBLIC_URL: UNCLEAN_PUBLIC_URL,
        DISPATCH_TOKEN: fixtureSecret("dsp"),
        ENVOY_CONFIG_FILE: path.join(root, "envoy.json"),
      },
      onFrame: (frame) => {
        if (
          "type" in frame &&
          frame.type === "agent_end" &&
          !("isTerminal" in frame && frame.isTerminal === false) &&
          requests.some(isTurn)
        )
          runEnded.resolve();
      },
    },
    cleanup
  );
  // Each request in the order the stand-in took it, with what it was, for every failure below.
  const trace = () =>
    requests
      .map((request) => {
        const kind =
          request.path !== MESSAGES
            ? ""
            : isSelfCheck(request)
              ? " self-check"
              : isTurn(request)
                ? " turn"
                : " auxiliary";
        return `${request.seq} ${request.method} ${request.path}${request.query}${kind} (${request.userAgent})`;
      })
      .join("\n");
  rpc.send({ type: "prompt", message: "Say that you are done." });
  await settled("the prompt's run to end", Promise.race([runEnded.promise, rpc.closed])).catch(
    (error: unknown) => {
      throw new Error(`${error}\nthe stand-in's requests:\n${trace()}`);
    }
  );
  await rpc.end();
  return {
    askPage,
    requests: [...requests],
    snapshotReads: [...snapshotReads],
    seen: `the stand-in's requests:\n${trace()}`,
  };
}

test.skipIf(omp === undefined && !onActions)(
  "a Legion pane reads its graph-owned JSON assets as native data",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const { askPage, requests, snapshotReads, seen } = await observeAction(
      {
        file: THIS_FILE,
        name: "a Legion pane reads its graph-owned JSON assets as native data",
      },
      () => observeAssetPane(omp)
    );

    // Two turns: the prompt's, and the one the stale-ask reminder continued it with.
    const turns = requests.filter(isTurn);
    expect(turns.length, `the conversation's turns\n${seen}`).toBe(2);
    const [first, continued] = turns as [RecordedRequest, RecordedRequest];

    // 1. role-skills.json: of the rows' skills, the session lists the Legion skills every row
    //    names, and no community skill.
    expect(
      listedSkills(first).filter((name) => ROW_SKILLS.has(name)),
      `the rows' skills the first request lists\n${seen}`
    ).toEqual(LEGION_ROW_SKILLS);

    // 2. dashboard-pages.json: the turn-end read the stand-in answered with the old ask came
    //    between the two turns, and the reminder names the ask by its dispatch:// reference, read
    //    off its page under the pages file's document segment, never by the page itself.
    const [snapshotRead] = snapshotReads;
    if (snapshotRead === undefined) throw new Error(`no open-asks read got the ask\n${seen}`);
    expect(snapshotRead).toBeGreaterThan(first.seq);
    expect(snapshotRead).toBeLessThan(continued.seq);
    const reminder = newestMessage(continued.body);
    expect(reminder, `the continued turn's newest message\n${seen}`).toContain(REMINDER_HEAD);
    expect(reminder).toContain(`dispatch://${ISSUE}/ask/${ASK_ID}`);
    expect(reminder).not.toContain(askPage);

    // 3. pi-envoy's package.json: every open-asks read, each the pane's own extension's, names
    //    the release that file holds.
    const reads = requests.filter((request) => request.path === OPEN_ASKS);
    expect(
      reads.map((request) => request.userAgent),
      `the open-asks reads' User-Agents\n${seen}`
    ).toEqual(reads.map(() => `pi-envoy/${envoyPackage.version}`));
  },
  COLD_PANE_GUARD_MS
);
