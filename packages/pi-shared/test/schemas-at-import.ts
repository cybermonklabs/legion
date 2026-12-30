#!/usr/bin/env bun
/**
 * schemas-at-import.ts — imports one plugin entry in an OS process of its own and prints which
 * module-level definitions built zod schemas as it loaded, plain ones and lazy ones
 * (`@legion/contracts/lazy-schema`) alike. A `bun test` process has imported every module long
 * before a row runs, and Bun evaluates a module once per process, so only a process of its own
 * shows what a plugin's load builds.
 *
 * Run it as `bun --preload <dir>/host-stub.ts schemas-at-import.ts <entry>`, through
 * `importFaults` (`test/lazy-schema-checks.ts`), which starts it with `runReportingProcess`
 * (`test/report-process.ts`): the preload (`test/host-stub.ts`, beside this script) supplies the
 * host modules both entries import. It prints `REPORT_MARKER` and an `ImportReport` as one JSON
 * line.
 *
 * zod makes every schema through a class that its `$constructor` returns, so a call put into that
 * function as its module loads sees each one. The script therefore imports the entry, and the one
 * module of its own that loads zod, only once `watchZod` has run.
 */
import { readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { plugin } from "bun";

/** What the process prints before its report, which is one JSON line. */
export const REPORT_MARKER = "schemas-at-import ";

export interface ImportReport {
  readonly definitions: readonly BuiltDefinition[];
  /** The name of each lazy schema the import built. */
  readonly lazy: readonly string[];
}

/** One module-level definition the import built schemas for. */
export interface BuiltDefinition {
  /** The file, from the repository's root. */
  readonly file: string;
  /** The constant it declares, or the statement's first line where it declares none. */
  readonly name: string;
  readonly schemas: number;
}

const REPOSITORY = join(import.meta.dir, "../../..");

const ZOD_CONSTRUCTOR = /[\\/]zod[\\/]v4[\\/]core[\\/]core\.js$/;

const MAKES_AN_INSTANCE = "const inst = params?.Parent ? new Definition() : this;";

const DECLARATION = /^(?:export )?(?:const|let|var|(?:async )?function|class) ([\w$]+)/;

/** Calls `built` with the stack of each zod schema this process makes from now on. */
function watchZod(built: (stack: string) => void): void {
  const hook = "__schemasAtImport";
  Object.assign(globalThis, {
    [hook]: () => {
      const limit = Error.stackTraceLimit;
      Error.stackTraceLimit = Number.POSITIVE_INFINITY;
      built(new Error().stack ?? "");
      Error.stackTraceLimit = limit;
    },
  });
  plugin({
    name: "zod-constructor-watch",
    setup(build) {
      build.onLoad({ filter: ZOD_CONSTRUCTOR }, ({ path }) => {
        const source = readFileSync(path, "utf8");
        const contents = source.replace(MAKES_AN_INSTANCE, `${hook}(); ${MAKES_AN_INSTANCE}`);
        if (contents === source) {
          throw new Error(`${path} makes its schemas in a line that schemas-at-import.ts lacks`);
        }
        return { contents, loader: "js" };
      });
    },
  });
}

/** The module-level statement that a build ran for: the outermost frame of its stack. */
function definitionOf(stack: string): Pick<BuiltDefinition, "file" | "name"> {
  const [, path, line] = [...stack.matchAll(/(\/[^\s():]+):(\d+):\d+/g)].at(-1) ?? [];
  if (path === undefined) throw new Error(`a zod schema was built at no known place: ${stack}`);
  const statement = readFileSync(path, "utf8")
    .split("\n")
    .slice(0, Number(line))
    .findLast((text) => /^[^\s})\]/*]/.test(text));
  return {
    file: relative(REPOSITORY, path),
    name: DECLARATION.exec(statement ?? "")?.[1] ?? statement ?? `line ${line}`,
  };
}

if (import.meta.main) {
  const [entry] = process.argv.slice(2);
  if (entry === undefined) throw new Error("schemas-at-import.ts needs the entry it imports");
  const stacks: string[] = [];
  watchZod((stack) => stacks.push(stack));
  // The entry is the caller's, named at run time.
  await import(entry);
  const { lazySchemasBuilt } = await import("@legion/contracts/lazy-schema");
  const definitions = new Map<string, BuiltDefinition>();
  for (const stack of stacks) {
    const { file, name } = definitionOf(stack);
    const key = `${file}: ${name}`;
    definitions.set(key, { file, name, schemas: (definitions.get(key)?.schemas ?? 0) + 1 });
  }
  const report: ImportReport = { definitions: [...definitions.values()], lazy: lazySchemasBuilt() };
  process.stdout.write(`${REPORT_MARKER}${JSON.stringify(report)}\n`);
}
