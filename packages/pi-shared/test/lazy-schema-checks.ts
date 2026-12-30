// The two checks on the zod schemas a plugin's start builds: that its import builds only those a
// start uses (`importFaults`), and that the start uses no lazy one (`usedBy`). pi-envoy's
// `extensions/lazy-schemas-at-start.test.ts` runs both, and pi-legion's
// `extensions/schemas-at-import.test.ts` and `extensions/legion.test.ts` run one each. They live
// apart from `schemas-at-import.ts`, the script whose process the import check measures: a module
// that script imports loads in that process beside the entry.
import { basename, dirname, join } from "node:path";
import { watchLazySchemaUses } from "@legion/contracts/lazy-schema";
import { runReportingProcess } from "./report-process";
import { type ImportReport, REPORT_MARKER } from "./schemas-at-import";

/** The module-level definitions an import may build zod schemas for, by file from the repository's
 *  root. */
export type StartDefinitions = Readonly<Record<string, readonly string[]>>;

/**
 * What is wrong with the zod schemas that importing the plugin entry at `entry` builds, one
 * sentence each, where `usedAtStart` names every definition that may build some. The import runs
 * in an OS process of its own (`schemas-at-import.ts`) that starts in the entry's directory.
 */
export async function importFaults(
  entry: string,
  usedAtStart: StartDefinitions
): Promise<readonly string[]> {
  const what = `the import of ${basename(dirname(dirname(entry)))}/${basename(entry)}`;
  const { definitions, lazy } = (await runReportingProcess({
    script: join(import.meta.dir, "schemas-at-import.ts"),
    args: [entry],
    marker: REPORT_MARKER,
    what,
    cwd: dirname(entry),
  })) as ImportReport;
  const unlisted = definitions.filter(({ file, name }) => !usedAtStart[file]?.includes(name));
  const unbuilt = Object.entries(usedAtStart).flatMap(([file, names]) =>
    names
      .filter((name) => !definitions.some((built) => built.file === file && built.name === name))
      .map((name) => `${file}: ${name}`)
  );
  return [
    ...unlisted.map(
      ({ file, name, schemas }) =>
        `${file}: ${name} builds ${schemas} zod schema(s) at ${what}. Build it at its first use, as /* @__PURE__ */ lazySchema("${name}", () => …) or lazyList (@legion/contracts/lazy-schema). Only where every session's start uses it does it stay plain, on this test's list.`
    ),
    ...lazy.map(
      (name) =>
        `The lazy schema ${name} is built at ${what}: define what uses it at module level lazily too.`
    ),
    ...unbuilt.map((definition) => `${definition} is on the list, and ${what} builds none for it.`),
  ];
}

/** What `step` answered, and every lazy schema it used, built or not (`watchLazySchemaUses`). */
export async function usedBy<T>(
  step: () => Promise<T>
): Promise<{ readonly value: T; readonly used: readonly string[] }> {
  const stop = watchLazySchemaUses();
  try {
    const value = await step();
    return { value, used: stop() };
  } catch (error) {
    stop();
    throw error;
  }
}
