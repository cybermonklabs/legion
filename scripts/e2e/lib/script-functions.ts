import {
  accessSync,
  constants,
  mkdirSync,
  readFileSync,
  realpathSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, relative } from "node:path";
import {
  type TemporaryDirectoryMaker,
  temporaryDirectories,
} from "@legion/test-fixtures/temporary-directories";

/**
 * Reads the shell scripts at `paths` once and returns `fn`, which gives the definition of the
 * function `name` exactly as the first script among them that defines it writes it at the start
 * of a line: `name() { … }` when it is one line, else from `name() {` to the first line that is
 * `}` alone. `fn` throws, naming the scripts by their paths under scripts/e2e, when none defines
 * such a function.
 */
export function scriptFunctions(...paths: string[]): (name: string) => string {
  const scripts = paths.map((path) => readFileSync(path, "utf8"));
  const shown = paths.map((path) => relative(dirname(import.meta.dir), path)).join(" or ");
  return (name) => {
    const definition = new RegExp(`^${name}\\(\\) \\{(?:.*\\}$|[\\s\\S]*?\\n\\}$)`, "m");
    for (const script of scripts) {
      const found = definition.exec(script);
      if (found !== null) return found[0];
    }
    throw new Error(`${shown} defines no ${name}()`);
  };
}

export function scriptAssignments(path: string): (name: string) => string {
  const script = readFileSync(path, "utf8");
  const shown = relative(dirname(import.meta.dir), path);
  return (name) => {
    const found = new RegExp(`^${name}=(?:'[\\s\\S]*?'|\\(\\n[\\s\\S]*?\\n\\)|.*)$`, "m").exec(
      script
    );
    if (found === null) throw new Error(`${shown} assigns no ${name}`);
    return found[0];
  };
}

// Every function a script defines at the start of a line, one-line definitions included.
const definition = /^([A-Za-z_][A-Za-z0-9_]*)\(\) \{/gm;
// A library a script sources, as every stage script and library writes it: one of scripts/e2e/lib
// (`. "…/lib/<name>"`), or a package's own scripts library
// (`. "…/packages/<package>/scripts/lib/<name>"`, as packages/envoy/scripts/lib/nats-host.sh is).
const sourced =
  /^\s*\. ".*?\/(packages\/[A-Za-z0-9_.-]+\/scripts\/lib\/[A-Za-z0-9_.-]+\.sh|lib\/[A-Za-z0-9_.-]+\.sh)"\s*$/gm;
const repositoryRoot = join(import.meta.dir, "..", "..", "..");

/**
 * Every script among `paths`, and every library one of them sources, under scripts/e2e/lib
 * (`. "…/lib/<name>"`) or a package's scripts/lib (`. "…/packages/<package>/scripts/lib/<name>"`),
 * and the libraries those source in turn, each path once. A harness reads the functions a script
 * reaches through it, and a test the libraries a script runs with.
 */
export function sourcedLibraries(...paths: string[]): string[] {
  const read = new Set<string>();
  const pending = [...paths];
  for (let path = pending.pop(); path !== undefined; path = pending.pop()) {
    if (read.has(path)) continue;
    read.add(path);
    for (const found of readFileSync(path, "utf8").matchAll(sourced)) {
      const library = found[1];
      pending.push(
        library.startsWith("packages/")
          ? join(repositoryRoot, library)
          : join(import.meta.dir, library.slice("lib/".length))
      );
    }
  }
  return [...read];
}

/**
 * The shell a harness puts above the functions it extracts from `paths`, so that a helper one of
 * them calls that the harness neither extracts nor stubs is named rather than left as a bare
 * `exit 127` the caller must trace: bash's command_not_found_handle prints
 * `harness: no definition for <name>` for a name one of those scripts defines, and leaves every
 * other missing command (a binary the machine lacks) as it was, still exit 127. The line goes to
 * the harness's own stderr, saved in a file descriptor when the guard is set up, so a call the
 * extracted function silences (`helper >/dev/null 2>&1`) is named too. Every library a script
 * among `paths` sources, under scripts/e2e/lib or a package's scripts/lib, counts as one of them,
 * and the libraries it sources in turn (sourcedLibraries), so a harness passes only the scripts it
 * extracts from. `expectNoMissingHelpers` reads those lines out of a run's output for the
 * harness to fail on.
 */
export function nameMissingHelpers(...paths: string[]): string {
  const names = new Set<string>();
  for (const path of sourcedLibraries(...paths)) {
    for (const found of readFileSync(path, "utf8").matchAll(definition)) names.add(found[1]);
  }
  return `exec {harness_stderr}>&2
command_not_found_handle() {
  case " ${[...names].join(" ")} " in
    *" $1 "*) printf 'harness: no definition for %s\\n' "$1" >&"$harness_stderr" ;;
  esac
  return 127
}`;
}

export function expectNoMissingHelpers(...outputs: string[]): void {
  const named = outputs.flatMap((out) =>
    [...out.matchAll(/harness: no definition for (\S+)/g)].map((found) => found[1])
  );
  const missing = [...new Set(named)];
  if (missing.length > 0) {
    throw new Error(
      `the harness neither extracts nor stubs ${missing.join(", ")}, which the functions it ` +
        "extracts call: add each one beside them"
    );
  }
}

/** `text` as one single-quoted shell word: each `'` in it is closed, escaped and reopened. */
export function shellQuote(text: string): string {
  return `'${text.replaceAll("'", "'\\''")}'`;
}

export function writeTree(tree: string, files: Record<string, string>): void {
  for (const [path, text] of Object.entries(files)) {
    mkdirSync(join(tree, dirname(path)), { recursive: true });
    writeFileSync(join(tree, path), text);
  }
}

// The characters lib/github-apps.sh (app_token_dir_ok), lib/install-key-file-model-route.sh and
// lib/install-model-gateway.sh admit in a directory whose path they write into a credential
// command or an Oh My Pi `!command` word. They refuse any other character by design, so a test
// that hands them a directory under a TMPDIR named with a space, a `?` or a `'` would only ever
// meet that refusal.
const plainPath = /^[A-Za-z0-9_./-]+$/;

/**
 * temporaryDirectories(prefix) under the first base whose real path holds only the characters
 * those scripts admit and that takes a directory: os.tmpdir(), then scripts/e2e's own
 * .cache/test-paths (git-ignored through `.cache`), made only when it is reached. Each directory
 * the maker makes is removed when its test ends. Call it where temporaryDirectories is called, and
 * use it only for the directories those scripts write into a command or a config: every other path
 * stays under os.tmpdir(), so the quoting of the rest is still tested there. With no base that
 * qualifies it throws, naming what each base answered, and the file fails: it never skips.
 */
export function plainPathDirectories(prefix: string): TemporaryDirectoryMaker {
  const bases: [string, () => string][] = [
    ["os.tmpdir()", () => realpathSync(tmpdir())],
    [
      "scripts/e2e/.cache/test-paths",
      () => join(realpathSync(join(import.meta.dir, "..")), ".cache", "test-paths"),
    ],
  ];
  const answers: string[] = [];
  for (const [name, resolve] of bases) {
    try {
      const root = resolve();
      if (!plainPath.test(root)) {
        answers.push(`${name} is ${root}, which holds a character other than [A-Za-z0-9_./-]`);
        continue;
      }
      mkdirSync(root, { recursive: true });
      accessSync(root, constants.W_OK | constants.X_OK);
      return temporaryDirectories(prefix, { root });
    } catch (error) {
      answers.push(
        `${name} takes no directory: ${error instanceof Error ? error.message : String(error)}`
      );
    }
  }
  throw new Error(
    `no base for the ${prefix} directories holds only [A-Za-z0-9_./-] and takes a directory: ${answers.join("; ")}`
  );
}
