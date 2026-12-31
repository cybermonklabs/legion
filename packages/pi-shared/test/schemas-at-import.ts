#!/usr/bin/env bun
import { readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { plugin } from "bun";

export const REPORT_MARKER = "schemas-at-import ";

export interface ImportReport {
  readonly definitions: readonly BuiltDefinition[];
  readonly lazy: readonly string[];
}

export interface BuiltDefinition {
  readonly file: string;
  readonly name: string;
  readonly schemas: number;
}

const REPOSITORY = join(import.meta.dir, "../../..");

const ZOD_CONSTRUCTOR = /[\\/]zod[\\/]v4[\\/]core[\\/]core\.js$/;

const MAKES_AN_INSTANCE = "const inst = params?.Parent ? new Definition() : this;";

const DECLARATION = /^(?:export )?(?:const|let|var|(?:async )?function|class) ([\w$]+)/;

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
