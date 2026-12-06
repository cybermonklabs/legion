import { afterEach, expect, test } from "bun:test";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import {
  type Cleanup,
  ompRoot,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import {
  buildOneModuleCopy,
  compareCopyImports,
  ENTRIES,
  EVAL_LOG,
  evaluationStatement,
  INSTRUMENTED,
  LEGION_ENTRY,
  type OneModuleCopy,
  staticImportChain,
  TRANSPORT,
} from "../test/one-module-copy";

// One extension load evaluates each source file once, on the real Oh My Pi. Its legacy loader
// imports each entry with `?mtime=<tag>`, a tag of that load, and rewrites each graph file's
// imports as Bun loads it: a relative import takes the importer's tag, but a workspace package
// imported by name takes it only from an importer the loader marked for it, and a file reached
// by name is not so marked unless a marked file also reaches it by a relative path. So pi-shared's
// `phase-reminder.ts`, which the Legion entry's graph reaches by name alone, imports
// `@legion/envoy-client/transport` with no tag, while the entry imports the same file under its
// tag, and Bun makes two module records of one file: every module-scope value of `transport.ts`
// exists twice in the pane (dispatch://INFRA-8096).
//
// The evidence comes from inside the pane's own process. A separate probe extension would get a
// load and a tag of its own, so the pane loads a copy of the two entries and of every workspace
// package they reach (test/one-module-copy.ts), whose `transport.ts` and two entries append a
// line to the log `LEGION_TEST_EVAL_LOG` names each time Bun evaluates one of their records. Bun
// keeps the load's query in `import.meta.url`, so each line names the load that evaluated it.
// The second row holds the copy to the checkout: the same import specifiers, resolving to the
// same files, so the copy's graph is the checkout's.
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

// The pane's row starts a cold Oh My Pi pane, which reads 5-6 s, more than Bun's 5000 ms default.
// It takes the guard of the cold role-pane rows (packages/pi-legion/package.json's "//" note), in
// every mode: `useRowGuard` for the shared wait's deadline, the same value as `test`'s third
// argument for Bun's row kill, and as the afterEach's own hook timeout, whose raw awaits (killing
// omp, stopping the stand-in) also outlast 5000 ms under load.
const COLD_PANE_GUARD_MS = 300_000;

// The copy's row builds the copy when it runs first and then scans and resolves every import of
// about 1,500 files from both sides: 6.2 s to 6.7 s in an issue pod (gVisor, shared CPUs) on
// 2026-12-06, in three runs of the copy helper alone (build 2.6-3.2 s, comparison 3.4-3.5 s), more
// than Bun's 5000 ms default. Its guard is well above twice that, for dev-box load.
const COPY_GUARD_MS = 60_000;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

/** The copy's scratch root, which the file's hooks make and remove. */
const scratch = temporaryDirectory("legion-one-module-copy-");
let built: Promise<OneModuleCopy> | undefined;

/** The copy both rows read, built into `scratch` by whichever row runs first. */
function oneModuleCopy(): Promise<OneModuleCopy> {
  built ??= buildOneModuleCopy(scratch);
  return built;
}

/** One line an instrumented copy appends (`evaluationStatement`). */
const Evaluation = z.object({ file: z.string(), url: z.string(), pid: z.number() });
type Evaluation = z.infer<typeof Evaluation>;

/** The `?mtime=` tag of the load that evaluated a record, from its `import.meta.url`; null for a
 *  record imported with none. */
function loadTag(url: string): string | null {
  return new URL(url).searchParams.get("mtime");
}

/** The id of the RPC `get_state` request whose answer shows that the pane started. */
const STATE_REQUEST = "one-module-state";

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

    const { root, home, workspace, sessions } = await ompRoot(
      omp,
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
      omp,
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

    const readLog = async (): Promise<Evaluation[]> =>
      completeLines(await readFile(log, "utf8").catch(() => "")).map((line) =>
        Evaluation.parse(JSON.parse(line))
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
    expect(answer, "the pane's answer to get_state").toMatchObject({ success: true });

    const context = [
      `the pane's pid: ${rpc.pid}`,
      `the entries that reach ${TRANSPORT}:`,
      ...reach,
      "the evaluation log:",
      ...evaluations.map((line) => JSON.stringify(line)),
    ].join("\n");
    const own = evaluations.filter((line) => line.pid === rpc.pid);
    const tags = new Map<string, string>();
    for (const entry of ENTRIES) {
      const lines = own.filter((line) => line.file === entry);
      expect(lines, `${entry}'s evaluations in the pane's process\n${context}`).toHaveLength(1);
      const tag = lines[0] === undefined ? null : loadTag(lines[0].url);
      if (tag === null) {
        throw new Error(`${entry} was loaded with no ?mtime= tag, so no load is known\n${context}`);
      }
      tags.set(entry, tag);
    }
    const transports = own.filter((line) => line.file === TRANSPORT);
    for (const entry of chains.keys()) {
      const tag = tags.get(entry);
      expect(
        transports.filter((line) => loadTag(line.url) === tag),
        `${TRANSPORT}'s evaluations under the tag ${tag} of ${entry}'s load\n${context}`
      ).toHaveLength(1);
    }
    const loads = [...tags.values()];
    expect(
      transports.filter((line) => {
        const tag = loadTag(line.url);
        return tag === null || !loads.includes(tag);
      }),
      `${TRANSPORT}'s evaluations with no ?mtime= tag or with a tag of no extension load: each is a second module record of the file in the pane\n${context}`
    ).toEqual([]);
  },
  COLD_PANE_GUARD_MS
);

test(
  "the copy keeps every import specifier of the original and resolves each to the same place",
  async () => {
    useRowGuard(COPY_GUARD_MS);
    const copy = await oneModuleCopy();
    for (const file of INSTRUMENTED) {
      expect(await readFile(path.join(copy.root, file), "utf8")).toEndWith(
        evaluationStatement(file)
      );
    }

    const comparison = await compareCopyImports(copy);
    expect(comparison.files, `the source files of ${copy.packages.join(", ")}`).toBeGreaterThan(0);
    expect(
      comparison.differences,
      `the imports of a copied file that differ from its original's, of ${comparison.files} files and ${comparison.resolved} specifiers resolved`
    ).toEqual([]);
  },
  COPY_GUARD_MS
);
