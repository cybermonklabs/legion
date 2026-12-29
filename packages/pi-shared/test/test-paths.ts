import { mkdirSync, mkdtempSync, rmdirSync } from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import {
  cleanAncestor,
  MODULE_PATH_REFUSES,
  packageCache,
} from "@legion/test-fixtures/bun-module-root";

export function shellQuote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

export const UNQUOTED_WORD_REFUSES = /[ '?\\]/g;

function scratchWithout(refuses: RegExp, bases: readonly string[], prefix: string): string {
  const answers: string[] = [];
  for (const base of new Set(bases)) {
    const held = [...new Set(base.match(refuses))];
    if (held.length > 0) {
      answers.push(`${base} holds ${held.map((char) => JSON.stringify(char)).join(" and ")}`);
      continue;
    }
    let directory: string;
    try {
      if (base !== os.tmpdir()) mkdirSync(base, { recursive: true, mode: 0o700 });
      directory = mkdtempSync(path.join(base, prefix));
    } catch (error) {
      answers.push(`${base} made no directory (${(error as Error).message})`);
      continue;
    }
    return directory;
  }
  throw new Error(
    `no base gives a directory whose path holds no character of ${refuses.source}: ${answers.join("; ")}`
  );
}

export function baseWithout(refuses: RegExp, bases: readonly string[]): string {
  const probe = scratchWithout(refuses, bases, "probe-");
  rmdirSync(probe);
  return path.dirname(probe);
}

export function ompScratch(prefix: string): string {
  const cache = packageCache(import.meta.dir, "test-omp");
  const first = [os.tmpdir(), ...cleanAncestor(os.tmpdir(), MODULE_PATH_REFUSES)];
  return scratchWithout(MODULE_PATH_REFUSES, [...first, cache, "/tmp"], prefix);
}
