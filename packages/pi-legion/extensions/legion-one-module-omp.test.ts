import { afterEach, expect, test } from "bun:test";
import { cp, readdir, readFile, realpath, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { fileURLToPath } from "node:url";
import {
  type Block,
  type Cleanup,
  call,
  isSelfCheck,
  messageStream,
  ompRoot,
  type Request,
  serveStandin,
  spawnRpc,
  toolResultsIn,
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
import askgateRequest from "../../pi-envoy/extensions/askgate/askgate-request.md" with {
  type: "text",
};
import askgateSystem from "../../pi-envoy/extensions/askgate/askgate-system.md" with {
  type: "text",
};
import askgateUpload from "../../pi-envoy/extensions/askgate/askgate-upload.md" with {
  type: "text",
};
import ruleCheck from "../../pi-envoy/extensions/askgate/rule-check.md" with { type: "text" };
import ruleCheckRequest from "../../pi-envoy/extensions/askgate/rule-check-request.md" with {
  type: "text",
};
import ruleCheckSystem from "../../pi-envoy/extensions/askgate/rule-check-system.md" with {
  type: "text",
};
import askgateRules from "../../pi-envoy/extensions/askgate/rules.md" with { type: "text" };
import {
  BRIEF,
  BRIEF_MARKDOWN,
  CHECKOUT_ROOT,
  ISSUE,
  RETYPED_BLOCK,
  RETYPED_TEXT,
  type RecordedRequest,
  serveAssetPane,
  writeDispatchShim,
} from "../test/asset-pane-standin";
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
import { transcriptEntries } from "../test/transcript-entries";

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

// A Legion pane reads the text and JSON assets its graph owns as data, on the real Oh My Pi:
// AskGate's seven Markdown frames and rules (`with { type: "text" }`, packages/pi-envoy/extensions/
// askgate) reach the model requests it sends, and the dashboard's pages file
// (packages/contracts/src/dashboard-pages.json, `with { type: "json" }`) is what AskGate, inside
// the pane's own process, reads a dashboard URL by before it reads the document a retype names.
// The pane loads both source entries from the checkout and runs the real `dispatch` CLI from
// source, against a stand-in that is its model, its Envoy listener and a Dispatch holding DSP-1
// (test/asset-pane-standin.ts). One session makes four public calls: a gated `dispatch ask`, a
// gated upload of a Markdown brief by `--content-file`, a `dispatch read --ref` of the reference
// that upload printed, and a gated `dispatch doc-edit` that retypes the brief's second block into
// an ask, named by its dashboard URL. The assets are imported here only to read the lines each
// request must carry; nothing here copies them or reaches a private export. The model is a
// stand-in that allows every call and matches no rule, so nothing here is evidence about a real
// model's judgement.

/** The question of the scripted `dispatch ask`. */
const SOAK_QUESTION = "Should the release wait for a longer soak?";
/** The retype the scripted `dispatch doc-edit` sends. */
const RETYPE = [{ op: "retype", block: RETYPED_BLOCK, type: "ask" }];
/** The reference `dispatch artifact` prints for the brief it stored on DSP-1, and its slug. */
const UPLOADED_REFERENCE = new RegExp(`dispatch://${ISSUE}/artifact/([^\\s;)]+)`);
const MESSAGES = "/anthropic/v1/messages";

/** `text` as a request's JSON body writes it inside a string. */
function inJson(text: string): string {
  return JSON.stringify(text).slice(1, -1);
}

/** A charter request: its system prompt opens with askgate-system.md's own first line. */
const isGateRequest = (request: Request): boolean =>
  JSON.stringify(request.body.system ?? "").includes(inJson(firstLine(askgateSystem)));
/** A rules request: its system prompt opens with rule-check-system.md's own first line. */
const isRuleRequest = (request: Request): boolean =>
  JSON.stringify(request.body.system ?? "").includes(inJson(firstLine(ruleCheckSystem)));

function firstLine(asset: string): string {
  const line = asset.trimStart().split("\n")[0] ?? "";
  if (line === "") throw new Error("an asset opens with no line");
  return line;
}

/** The lines of `asset` that reach a request as written: every line holding text and no template
 *  placeholder (`{{name}}`). An asset with none throws, so no check of it passes empty. */
function writtenAssetLines(asset: string): string[] {
  const lines = asset
    .trim()
    .split("\n")
    .filter((line) => line.trim() !== "" && !line.includes("{{"));
  if (lines.length === 0) throw new Error(`an asset holds no line written as-is: ${asset}`);
  return lines;
}

/** The written lines of `asset` that `request`'s body does not carry: none, for a request built
 *  from it. */
function assetLinesMissing(request: Request, asset: string): string[] {
  const body = JSON.stringify(request.body);
  return writtenAssetLines(asset).filter((line) => !body.includes(inJson(line)));
}

/** A Messages stream of one scripted reply. */
function reply(blocks: readonly Block[], id: string): Response {
  return new Response(messageStream(blocks, id), {
    headers: { "content-type": "text/event-stream" },
  });
}

/** What the asset row's pane left, read once its omp had ended: what the row asserts on, and all
 * it asserts on. */
interface AssetPane {
  /** The stand-in's base URL. */
  readonly base: string;
  /** The segment the dashboard opens an issue's document under, read from the pages file. */
  readonly segment: string;
  /** What turn 2's upload printed, as turn 3's script read it. */
  readonly uploadPrinted: string | undefined;
  /** The reference turns 3 and 4 named the brief by, as turn 3's script took it from that. */
  readonly reference: string | undefined;
  /** The dashboard URL turn 4 named the brief by. */
  readonly dashboardUrl: string | undefined;
  /** Every request the stand-in took, in order, copied once omp had ended. */
  readonly requests: readonly RecordedRequest[];
  /** Those requests, one line each, for every failure message. */
  readonly seen: string;
  /** The data of the transcript's advisor-gate entries, read right after, or the error that read
   * threw. */
  readonly gate: { readonly value: readonly unknown[] } | { readonly error: unknown };
}

/**
 * The whole action of the row below: makes the pane's scratch root, its `dispatch` shim, the
 * brief and its Envoy configuration, serves the stand-in whose scripted turns make the four calls,
 * starts the pane of the checkout's two entries, sends the prompt, waits for its run to end, ends
 * omp, and reads the requests and the transcript's advisor-gate entries. It asserts nothing.
 */
async function observeAssetPane(binary: string): Promise<AssetPane> {
  const { root, home, workspace, sessions } = await ompRoot(binary, "legion-asset-pane-", cleanup);
  const dispatch = await writeDispatchShim(root);
  const briefFile = path.join(root, BRIEF.name);
  await writeFile(briefFile, BRIEF_MARKDOWN);
  await writeFile(path.join(root, "envoy.json"), "{}\n");
  // The segment the dashboard opens an issue's document under, read from the pages file.
  const [segment] = dashboardPages.document_segments;
  if (segment === undefined) throw new Error("dashboard-pages.json names no document segment");

  // The scripted turns, each chosen by how many calls the conversation already holds, so a
  // request the host sends again gets the same answer. Turns 3 and 4 name the document by the
  // reference turn 2's upload printed, never by a slug written here.
  let uploadPrinted: string | undefined;
  let reference: string | undefined;
  let dashboardUrl: string | undefined;
  const { base, requests } = serveAssetPane(cleanup, {
    workspace,
    model: (request) => {
      if (isRuleRequest(request))
        return reply([{ type: "text", text: '{"matches": [], "reason": ""}' }], "rules");
      if (isGateRequest(request))
        return reply([{ type: "text", text: '{"decision":"allow"}' }], "gate");
      if (isSelfCheck(request)) return reply([{ type: "text", text: "Nothing is open." }], "btw");
      const done = toolResultsIn(request);
      const id = `turn_${done.length + 1}`;
      const bash = (command: string) => reply([call("bash", { command })], id);
      switch (done.length) {
        case 0:
          return bash(`${dispatch} ask --issue ${ISSUE} --question '${SOAK_QUESTION}'`);
        case 1:
          return bash(
            `${dispatch} artifact --issue ${ISSUE} --name ${BRIEF.name} --content-file '${briefFile}' --force`
          );
        case 2: {
          uploadPrinted = done.at(-1)?.text ?? "";
          reference = UPLOADED_REFERENCE.exec(uploadPrinted)?.[0];
          if (reference === undefined)
            return reply([{ type: "text", text: "The upload printed no reference." }], id);
          return bash(`${dispatch} read --ref ${reference}`);
        }
        case 3: {
          const slug = UPLOADED_REFERENCE.exec(reference ?? "")?.[1];
          if (slug === undefined)
            return reply([{ type: "text", text: "There is no document to edit." }], id);
          dashboardUrl = `${base}/issues/${ISSUE}/${segment}/${slug}`;
          return bash(
            `${dispatch} doc-edit --ref ${dashboardUrl} --ops-json '${JSON.stringify(RETYPE)}'`
          );
        }
        default:
          return reply([{ type: "text", text: "Retyped the brief's block into an ask." }], id);
      }
    },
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
      env: {
        ENVOY_URL: base,
        DISPATCH_URL: base,
        DISPATCH_TOKEN: fixtureSecret("dsp"),
        ENVOY_CONFIG_FILE: path.join(root, "envoy.json"),
      },
      onFrame: (frame) => {
        if (
          "type" in frame &&
          frame.type === "agent_end" &&
          !("isTerminal" in frame && frame.isTerminal === false)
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
        const role =
          request.path !== MESSAGES
            ? ""
            : isGateRequest(request)
              ? " charter"
              : isRuleRequest(request)
                ? " rules"
                : isSelfCheck(request)
                  ? " self-check"
                  : ` turn ${toolResultsIn(request).length + 1}`;
        return `${request.seq} ${request.method} ${request.path}${request.query}${role} (${request.userAgent})`;
      })
      .join("\n");
  rpc.send({
    type: "prompt",
    message: "Ask about the soak, upload the brief, read it back and make its block an ask.",
  });
  await settled("the prompt's run to end", Promise.race([runEnded.promise, rpc.closed])).catch(
    (error: unknown) => {
      throw new Error(`${error}\nthe stand-in's requests:\n${trace()}`);
    }
  );
  await rpc.end();
  const seen = `the stand-in's requests:\n${trace()}`;
  // The advisor-gate entries of the session's transcript, which omp, having ended, no longer
  // writes to: a defect a read finds there is named where the row asserts on these entries.
  const gate = await transcriptEntries(sessions, "advisor-gate", "gone").then(
    (entries) => ({ value: entries.map((entry) => entry.data) }),
    (error: unknown) => ({ error })
  );
  return {
    base,
    segment,
    uploadPrinted,
    reference,
    dashboardUrl,
    requests: [...requests],
    seen,
    gate,
  };
}

test.skipIf(omp === undefined && !onActions)(
  "a Legion pane reads its graph-owned text and JSON assets as native data",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const {
      base,
      segment,
      uploadPrinted,
      reference,
      dashboardUrl,
      requests,
      seen,
      gate: gateRead,
    } = await observeAction(
      {
        file: THIS_FILE,
        name: "a Legion pane reads its graph-owned text and JSON assets as native data",
      },
      () => observeAssetPane(omp)
    );
    // The reference turns 3 and 4 named the brief by: the one turn 2's upload printed, which is
    // the dispatch:// reference of the document the stand-in's Dispatch stored.
    const storedReference = `dispatch://${ISSUE}/artifact/${BRIEF.slug}`;
    expect(reference, `the reference the upload printed:\n${uploadPrinted}\n${seen}`).toBe(
      storedReference
    );

    // 1. Five turns, each opened by the first Messages request that holds the results of the
    //    calls before it. Every other request belongs to the turn whose window it fell in.
    const turns = requests.filter(
      (request) =>
        request.path === MESSAGES &&
        !isGateRequest(request) &&
        !isRuleRequest(request) &&
        !isSelfCheck(request)
    );
    const starts = [0, 1, 2, 3, 4].map((calls) => {
      const start = turns.find((request) => toolResultsIn(request).length === calls);
      if (start === undefined) throw new Error(`no turn held ${calls} call results\n${seen}`);
      return start;
    });
    const turnOf = (request: RecordedRequest) =>
      starts.filter((start) => start.seq < request.seq).length;
    const results = toolResultsIn(starts[4] as RecordedRequest);
    expect(
      results.map((result) => result.is_error),
      `each call's result is no error:\n${results.map((result) => result.text).join("\n---\n")}`
    ).toEqual([false, false, false, false]);
    const [askResult, uploadResult, readResult, editResult] = results.map((result) => result.text);

    // 2. The Markdown assets, rendered into the model requests the pane's AskGate sent: a charter
    //    request for each gated write, and a rules request for each write that opens an ask.
    const messages = requests.filter((request) => request.path === MESSAGES);
    const charters = messages.filter(isGateRequest);
    const ruleChecks = messages.filter(isRuleRequest);
    expect(charters.map(turnOf), `the charter requests' turns\n${seen}`).toEqual([1, 2, 4]);
    expect(ruleChecks.map(turnOf), `the rules requests' turns\n${seen}`).toEqual([1, 4]);
    const [askCharter, uploadCharter, editCharter] = charters as [
      RecordedRequest,
      RecordedRequest,
      RecordedRequest,
    ];
    const [askRules, editRules] = ruleChecks as [RecordedRequest, RecordedRequest];
    for (const charter of charters) {
      for (const [name, asset] of [
        ["askgate-system.md", askgateSystem],
        ["rules.md", askgateRules],
        ["askgate-request.md", askgateRequest],
      ] as const)
        expect(
          assetLinesMissing(charter, asset),
          `${name}'s lines the charter request ${charter.seq} does not carry`
        ).toEqual([]);
    }
    // askgate-upload.md is the upload's alone: the Markdown upload's charter request carries it,
    // and the ask's and the retype's carry none of it.
    expect(
      assetLinesMissing(uploadCharter, askgateUpload),
      "askgate-upload.md's lines the upload's charter request does not carry"
    ).toEqual([]);
    for (const charter of [askCharter, editCharter])
      expect(
        assetLinesMissing(charter, askgateUpload),
        `askgate-upload.md's lines the charter request ${charter.seq} does not carry`
      ).toEqual(writtenAssetLines(askgateUpload));
    for (const rules of ruleChecks) {
      for (const [name, asset] of [
        ["rule-check-system.md", ruleCheckSystem],
        ["rule-check.md", ruleCheck],
        ["rule-check-request.md", ruleCheckRequest],
      ] as const)
        expect(
          assetLinesMissing(rules, asset),
          `${name}'s lines the rules request ${rules.seq} does not carry`
        ).toEqual([]);
    }
    expect(JSON.stringify(askCharter.body.messages)).toContain(SOAK_QUESTION);
    expect(JSON.stringify(askRules.body.messages)).toContain(
      inJson(`<ask n="1" kind="ask">\n${SOAK_QUESTION}\n</ask>`)
    );

    // 3. The ask, and the upload's public output: the CLI posted each write once, after its
    //    review, and the upload printed the brief's dispatch:// reference, not a dashboard URL.
    const written = (method: string, route: string) =>
      requests.filter((request) => request.method === method && request.path === route);
    const asks = written("POST", `/api/v1/issues/${ISSUE}/asks`);
    expect(asks.map(turnOf), `the ask's posts\n${seen}`).toEqual([1]);
    expect(asks[0]?.body.question).toBe(SOAK_QUESTION);
    expect(asks[0]?.seq).toBeGreaterThan(Math.max(askCharter.seq, askRules.seq));
    expect(askResult).toContain(`Asked ask-1 on ${ISSUE}`);
    const uploads = written("POST", `/api/v1/issues/${ISSUE}/artifacts`);
    expect(uploads.map(turnOf), `the brief's uploads\n${seen}`).toEqual([2]);
    const [upload] = uploads as [RecordedRequest];
    expect(upload.body).toMatchObject({ name: BRIEF.name, content: BRIEF_MARKDOWN });
    expect(upload.seq).toBeGreaterThan(uploadCharter.seq);
    const uploadLine = uploadResult?.split("\n").find((line) => line.includes(storedReference));
    expect(uploadLine, `the upload's result:\n${uploadResult}`).toContain(
      `Uploaded ${BRIEF.name} as version 1`
    );
    expect(uploadLine).not.toContain(base);
    // Every write and read the CLI sends names it by one User-Agent, the upload's.
    const cliAgent = upload.userAgent;
    expect(cliAgent, "the CLI's User-Agent").not.toBeNull();

    // 4. `dispatch read --ref` of that reference read the brief from the issue that holds it, and
    //    the graph around it, and printed the document.
    const readTurn = requests.filter((request) => turnOf(request) === 3);
    const readIssues = readTurn.filter(
      (request) => request.method === "GET" && request.path === `/api/v1/issues/${ISSUE}`
    );
    expect(
      readIssues.map((request) => request.userAgent),
      `the read's issue reads\n${seen}`
    ).toEqual([cliAgent]);
    const graphReads = readTurn
      .filter((request) => request.method === "GET" && request.path === "/api/v1/references")
      .map((request) => {
        const query = new URLSearchParams(request.query);
        return query.has("to") ? `to ${query.get("to")}` : `from ${query.get("from")}`;
      })
      .sort();
    expect(graphReads, `the read's graph reads\n${seen}`).toEqual([
      `from ${storedReference}`,
      `to ${storedReference}`,
    ]);
    expect(readResult).toContain(`Document: ${ISSUE} / ${BRIEF.name}`);
    expect(readResult).toContain(`Reference: ${storedReference}`);

    // 5. The pages file, read inside the pane: AskGate reviewed the retype with the dashboard URL
    //    as the agent wrote it, read the issue and then the document's blocks from it, under
    //    another client than the CLI's, all before its rules request went out, and that request
    //    lists the retyped block with the stored document's own words.
    const segmentUrl = `${base}/issues/${ISSUE}/${segment}/${BRIEF.slug}`;
    expect(dashboardUrl, `the dashboard URL of turn 4\n${seen}`).toBe(segmentUrl);
    expect(JSON.stringify(editCharter.body.messages)).toContain(segmentUrl);
    const editStart = starts[3] as RecordedRequest;
    const paneReads = requests.filter(
      (request) =>
        request.method === "GET" && request.seq > editStart.seq && request.seq < editRules.seq
    );
    const paneIssueReads = paneReads.filter(
      (request) => request.path === `/api/v1/issues/${ISSUE}`
    );
    const paneBlockReads = paneReads.filter(
      (request) =>
        request.path === `/api/v1/artifacts/${BRIEF.id}/text` &&
        new URLSearchParams(request.query).get("blocks") === "true"
    );
    expect(
      paneIssueReads,
      `the pane's reads of ${ISSUE} before its rules request\n${seen}`
    ).toHaveLength(1);
    expect(
      paneBlockReads,
      `the pane's reads of the brief's blocks before its rules request\n${seen}`
    ).toHaveLength(1);
    const [paneIssueRead] = paneIssueReads as [RecordedRequest];
    const [paneBlockRead] = paneBlockReads as [RecordedRequest];
    expect(paneIssueRead.seq).toBeLessThan(paneBlockRead.seq);
    for (const read of [paneIssueRead, paneBlockRead]) {
      expect(read.userAgent, `the User-Agent of the pane's read ${read.seq}`).not.toBeNull();
      expect(read.userAgent, `the User-Agent of the pane's read ${read.seq}`).not.toBe(cliAgent);
    }
    expect(JSON.stringify(editRules.body.messages)).toContain(
      inJson(`<ask n="1" kind="retype" id="${RETYPED_BLOCK}">\n${RETYPED_TEXT}\n</ask>`)
    );

    // 6. The CLI's write of the retype reached Dispatch once, after both of its checks.
    const edits = written("POST", `/api/v1/artifacts/${BRIEF.id}/edits`);
    expect(edits.map(turnOf), `the retype's writes\n${seen}`).toEqual([4]);
    const [edit] = edits as [RecordedRequest];
    expect(edit.body.ops).toEqual(RETYPE);
    expect(edit.seq).toBeGreaterThan(Math.max(editCharter.seq, editRules.seq));
    expect(edit.userAgent).toBe(cliAgent);
    expect(editResult).toContain("Applied 1 ops; retyped 1 block (version 2)");

    // 7. One allowed advisor-gate entry for each gated write, on a verdict of both checks where
    //    the write opens an ask; the retype judged with its block's text.
    if ("error" in gateRead) throw gateRead.error;
    const gate = gateRead.value;
    expect(gate).toMatchObject([
      { tool: "dispatch_ask", outcome: "verdict", decision: "allow", ruleOutcome: "none" },
      { tool: "dispatch_artifact", outcome: "verdict", decision: "allow" },
      { tool: "dispatch_doc_edit", outcome: "verdict", decision: "allow", ruleOutcome: "none" },
    ]);
    expect(gate[1]).not.toHaveProperty("ruleOutcome");
    expect(gate[2]).not.toHaveProperty("ruleTextMissing");
  },
  COLD_PANE_GUARD_MS
);
