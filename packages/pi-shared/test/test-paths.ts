// What a test does with a temporary path whose name holds a character some tool cannot take: a
// space, a `'`, a `?` or a `\` in TMPDIR, as in a TMPDIR under a directory named `tmp with space`,
// `tmp-sq'x`, `tmp-q?x` or `tmp-back\slash`.
//
// A shell takes any path as one single-quoted word (`shellQuote`). Two kinds of path cannot be
// fixed that way, and are made under a base whose path holds none of the characters instead:
//
//   - a path Bun loads a module from. Bun, which Oh My Pi runs on, loads no module from a path that
//     holds a '?', in any form (`bun <dir>/tmp-q?x/m.js` answers "Module not found"), and reads a
//     `\` as a separator. So Oh My Pi's HOME, whose natives it loads, an extension file, a plugin's
//     dist and a fake whose shebang is bun hold none of MODULE_PATH_REFUSES: under `ompScratch`
//     here, or under @legion/test-fixtures' `bunModuleRoot`;
//   - a path a test keeps as one unquoted word, where quoting it would change what is tested: a
//     command line whose form a parser under test reads (AskGate's grammar, score.ts's skill
//     reads). Those hold none of UNQUOTED_WORD_REFUSES (`wordDirectory`), which refuses a `\` as
//     well: in an unquoted word the shell reads a `\` as an escape.
import { afterAll, beforeAll } from "bun:test";
import { randomBytes } from "node:crypto";
import { mkdirSync, mkdtempSync, rmdirSync, rmSync } from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import {
  cleanAncestor,
  MODULE_PATH_REFUSES,
  packageCache,
} from "@legion/test-fixtures/bun-module-root";

/** `value` as one single-quoted shell word: each `'` closed, escaped and opened again. */
export function shellQuote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

/** What a path kept as one unquoted word must not hold: a blank, which splits it, a `'`, which
 * opens a quote, a `?`, which globs, and a `\`, which the shell reads as an escape. The `?` and the
 * `\` are MODULE_PATH_REFUSES too, so Bun loads a module from such a path as well. */
export const UNQUOTED_WORD_REFUSES = /[ '?\\]/g;

/**
 * A fresh directory, made now with `prefix`, whose path holds no character `refuses` matches:
 * under the first of `bases` that holds none and takes a directory (each but os.tmpdir() is made
 * when it is missing). With none, it throws naming what each base answered; it never skips. The
 * caller removes the directory.
 */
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

/** The base `scratchWithout` would make its directory under, found by making one there and
 * removing it at once: the `root` a @legion/test-fixtures `temporaryDirectories` maker takes. */
export function baseWithout(refuses: RegExp, bases: readonly string[]): string {
  const probe = scratchWithout(refuses, bases, "probe-");
  rmdirSync(probe);
  return path.dirname(probe);
}

/**
 * `scratchWithout` in the shape of @legion/test-fixtures' `temporaryDirectory`, for one directory
 * a whole file or `describe` shares: call it where that fixture is called, never in a test body.
 * The base is chosen at the call (`baseWithout`); the path under it is reserved then, made in the
 * `beforeAll` this registers and removed in its `afterAll`.
 */
function directoryWithout(refuses: RegExp, bases: readonly string[], prefix: string): string {
  const base = baseWithout(refuses, bases);
  const directory = path.join(base, `${prefix}${randomBytes(4).toString("hex")}`);
  beforeAll(() => {
    mkdirSync(directory, { mode: 0o700 });
  });
  afterAll(() => {
    rmSync(directory, { recursive: true, force: true });
  });
  return directory;
}

/** `directoryWithout` for a directory whose paths a test keeps as unquoted words: its path holds
 * no character of UNQUOTED_WORD_REFUSES, a `\` among them, which the shell reads as an escape in an
 * unquoted word. Its bases are os.tmpdir(), then its closest ancestor that holds no such character,
 * then the caller's package's `.cache/test-tmp`, so a base outside the repository comes first
 * wherever one qualifies. `from` is the caller's `import.meta.dir`. */
export function wordDirectory(from: string, prefix: string): string {
  const bases = [
    os.tmpdir(),
    ...cleanAncestor(os.tmpdir(), UNQUOTED_WORD_REFUSES),
    packageCache(from, "test-tmp"),
  ];
  return directoryWithout(UNQUOTED_WORD_REFUSES, bases, prefix);
}

/**
 * `scratchWithout` for a root the real Oh My Pi is handed (its HOME, a plugin root, an extension
 * file): os.tmpdir() when it holds no '?' or '\', which Bun reads as a separator, else its closest
 * ancestor that holds neither, which is most often on its filesystem, else this package's
 * `.cache/test-omp`, else /tmp.
 */
export function ompScratch(prefix: string): string {
  const cache = packageCache(import.meta.dir, "test-omp");
  const first = [os.tmpdir(), ...cleanAncestor(os.tmpdir(), MODULE_PATH_REFUSES)];
  return scratchWithout(MODULE_PATH_REFUSES, [...first, cache, "/tmp"], prefix);
}
