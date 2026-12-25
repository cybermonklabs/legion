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

const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";

const COLD_PANE_GUARD_MS = 300_000;

const COPY_GUARD_MS = 60_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

const scratch = temporaryDirectory("legion-one-module-copy-");
const counterDirs = temporaryDirectories("legion-counter-control-");
let built: Promise<OneModuleCopy> | undefined;

function oneModuleCopy(): Promise<OneModuleCopy> {
  built ??= buildOneModuleCopy(scratch);
  return built;
}

const STATE_REQUEST = "one-module-state";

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

const THIS_FILE = "packages/pi-legion/extensions/legion-one-module-omp.test.ts";

interface PaneEvaluations {
  readonly answer: object | undefined;
  readonly pid: number;
  readonly own: readonly EvaluationLine[];
  readonly entryLines: ReadonlyMap<string, readonly EvaluationLine[]>;
  readonly transports: readonly EvaluationLine[];
}

async function observeTransportEvaluations(
  binary: string,
  copy: OneModuleCopy
): Promise<PaneEvaluations> {
  const { root, home, workspace, sessions } = await ompRoot(
    binary,
    "legion-one-module-omp-",
    cleanup
  );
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

    for (const entry of ENTRIES) {
      expect(
        entryLines.get(entry) ?? [],
        `${entry}'s evaluations in the pane's process\n${context}`
      ).toHaveLength(1);
    }

    expect(
      transports,
      `${TRANSPORT}'s total evaluations in the pane's process (expected ${chains.size}, one per reaching entry context)\n${context}`
    ).toHaveLength(chains.size);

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

    const missingStatement: string[] = [];
    for (const file of populations.executable) {
      const text = await readFile(path.join(copy.root, file), "utf8");
      if (!text.endsWith(evaluationStatement(file))) missingStatement.push(file);
    }
    expect(
      missingStatement,
      `copied executable files missing their appended evaluation statement (of ${populations.executable.length} executable files)`
    ).toEqual([]);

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

    expect(
      normalizeDriverOutput(instrumented.output, instrumentedDir),
      `behaviour, kind, and resolution for load order ${order}`
    ).toEqual(normalizeDriverOutput(original.output, originalDir));

    const originalExternalCounts = countByFile(original.externalLines);
    const instrumentedExternalCounts = countByFile(instrumented.externalLines);
    expect(
      instrumentedExternalCounts,
      `external evaluation counts for load order ${order}`
    ).toEqual(originalExternalCounts);

    const instrumentCounts = countByFile(instrumented.evalLines);
    expect(
      instrumentCounts,
      `instrument line counts vs external counts for load order ${order}`
    ).toEqual(instrumentedExternalCounts);

    for (const line of instrumented.evalLines) {
      const parsed = parseEvaluationFrame(line.frame);
      expect(parsed.ok, `parsed frame for ${line.file}: ${JSON.stringify(line.frame)}`).toBe(true);
      if (parsed.ok) {
        expect(parsed.filePath).toBe(path.join(instrumentedDir, line.file));
      }
    }
  }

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

  for (const bad of [
    "",
    "Error",
    "    at native",
    "    at [eval]:1:1",
    "    at anonymous (unknown)",
  ]) {
    expect(parseEvaluationFrame(bad).ok, `bad frame ${JSON.stringify(bad)}`).toBe(false);
  }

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

const CHECKOUT_ROOT = path.resolve(import.meta.dir, "..", "..", "..");
const MESSAGES = "/anthropic/v1/messages";
const OPEN_ASKS = "/api/v1/asks/open";
const ISSUE = "DSP-1";
const DOCUMENT_SLUG = "brief-md";
const ASK_ID = "00000000-0000-4000-8000-0000000000b1";
const AS_OF = "2026-12-01T12:00:00.000Z";
const OPENED_AT = "2026-11-30T11:00:00.000Z";
const REMINDER_HEAD = "Before you end this turn, check the old asks you have open in Dispatch.";
const UNCLEAN_PUBLIC_URL = "http://dispatch.invalid/?links=references";

const ROLE_SKILL_ROWS = Object.entries(roleSkillsTable).flatMap(([key, row]) =>
  key === "//" || typeof row !== "object" ? [] : [row as Record<string, readonly string[]>]
);
const ROW_SKILLS = new Set(ROLE_SKILL_ROWS.flatMap((row) => Object.values(row).flat()));
const LEGION_ROW_SKILLS = [...new Set(ROLE_SKILL_ROWS.flatMap((row) => row.legion ?? []))].sort();

interface RecordedRequest extends Request {
  readonly seq: number;
  readonly method: string;
  readonly query: string;
  readonly userAgent: string | null;
}

function reply(blocks: readonly Block[], id: string): Response {
  return new Response(messageStream(blocks, id), {
    headers: { "content-type": "text/event-stream" },
  });
}

const isTurn = (request: Request): boolean =>
  request.path === MESSAGES &&
  request.body.system !== undefined &&
  Array.isArray(request.body.tools) &&
  !isSelfCheck(request);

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

interface AssetPane {
  readonly askPage: string;
  readonly requests: readonly RecordedRequest[];
  readonly snapshotReads: readonly number[];
  readonly seen: string;
}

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

    const turns = requests.filter(isTurn);
    expect(turns.length, `the conversation's turns\n${seen}`).toBe(2);
    const [first, continued] = turns as [RecordedRequest, RecordedRequest];

    expect(
      listedSkills(first).filter((name) => ROW_SKILLS.has(name)),
      `the rows' skills the first request lists\n${seen}`
    ).toEqual(LEGION_ROW_SKILLS);

    const [snapshotRead] = snapshotReads;
    if (snapshotRead === undefined) throw new Error(`no open-asks read got the ask\n${seen}`);
    expect(snapshotRead).toBeGreaterThan(first.seq);
    expect(snapshotRead).toBeLessThan(continued.seq);
    const reminder = newestMessage(continued.body);
    expect(reminder, `the continued turn's newest message\n${seen}`).toContain(REMINDER_HEAD);
    expect(reminder).toContain(`dispatch://${ISSUE}/ask/${ASK_ID}`);
    expect(reminder).not.toContain(askPage);

    const reads = requests.filter((request) => request.path === OPEN_ASKS);
    expect(
      reads.map((request) => request.userAgent),
      `the open-asks reads' User-Agents\n${seen}`
    ).toEqual(reads.map(() => `pi-envoy/${envoyPackage.version}`));
  },
  COLD_PANE_GUARD_MS
);
