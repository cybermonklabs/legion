// The two checks that a plugin's start uses no lazy schema (`@legion/contracts/lazy-schema`), the
// import check (`builtByImporting`) and the start check (`usedBy`): both pi-envoy's
// `extensions/lazy-schemas-at-start.test.ts` and pi-legion's `extensions/legion.test.ts` run them.
// They live apart from `lazy-schemas-at-import.ts`, the script whose process the import check
// measures: a module that script imports loads in that process beside the entry.
import { basename, dirname, join } from "node:path";
import { watchLazySchemaUses } from "@legion/contracts/lazy-schema";
import { REPORT_MARKER } from "./lazy-schemas-at-import";
import { runReportingProcess } from "./report-process";

/**
 * The name of each lazy schema importing the plugin entry at `entry` builds, read in an OS process
 * of its own (`lazy-schemas-at-import.ts`) that starts in the entry's directory.
 */
export function builtByImporting(entry: string): Promise<unknown> {
  return runReportingProcess({
    script: join(import.meta.dir, "lazy-schemas-at-import.ts"),
    args: [entry],
    marker: REPORT_MARKER,
    what: `the import of ${basename(dirname(entry))}/${basename(entry)}`,
    cwd: dirname(entry),
  });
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
