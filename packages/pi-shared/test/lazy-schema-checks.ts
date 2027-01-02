import { basename, dirname } from "node:path";
import { watchLazySchemaUses } from "@legion/contracts/lazy-schema";
import { runReportingProcess } from "./report-process";
import { type ImportReport, REPORT_MARKER } from "./schemas-at-import-report";

export type StartDefinitions = Readonly<Record<string, readonly string[]>>;

export async function importFaults(
  entry: string,
  usedAtStart: StartDefinitions
): Promise<readonly string[]> {
  const what = `the import of ${basename(dirname(dirname(entry)))}/${basename(entry)}`;
  const { definitions, lazy } = (await runReportingProcess({
    script: Bun.resolveSync("./schemas-at-import.ts", import.meta.dir),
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
