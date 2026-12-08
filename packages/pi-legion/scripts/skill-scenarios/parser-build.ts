/** A disposable build of the parser a replay would build, shared by staging and by the CLI's
 *  `rebuild.ts parser`. */
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { type Checkout, checkoutFrom } from "./case-patch";
import { buildDispatchBlocks, ParserBuildFailed } from "./dispatch-blocks";
import { NoGlueForm, type ParserBuildForms, selectParserBuild } from "./dispatch-blocks-glue";
import { commitId } from "./record-values";

/** The forms of the parser's glues a check chose (ParserBuildForms), each null where it chose none
 *  before a selector refused. */
type CheckedForms = { [K in keyof ParserBuildForms]: ParserBuildForms[K] | null };

/** A check's forms before it chose any. */
const NO_FORMS: CheckedForms = {
  glue: null,
  docsGlue: null,
  versionBlocksGlue: null,
  roleNameGlue: null,
  askGlue: null,
  writtenAskGlue: null,
  layoutGlue: null,
  readBackGlue: null,
  schemaGlue: null,
  inputGlue: null,
  jsonBodyGlue: null,
  blankUploadGlue: null,
};

/** Whether a check's build succeeded, with the first diagnostic of Dispatch's code's refusal
 *  where it did not. */
type CheckedBuild = { built: true; firstError: null } | { built: false; firstError: string };

/** A check of the parser's build at `commit`: the forms it chose, and whether the build
 *  succeeded (CheckedBuild). */
export type ParserBuildCheck = { commit: string } & CheckedForms & CheckedBuild;

/** A line of the Go compiler's output that names a file, a line and a column. */
const COMPILER_DIAGNOSTIC = /^\S+\.go:\d+:\d+: /;

/**
 * The first file-position diagnostic under a package heading in a build that exited with a code,
 * not a signal. Go captures the compiler's complete output and prefixes it with `# <package>`
 * (cmd/go/internal/work/exec.go Builder.build calls Shell.reportCmd; shell.go cmdError.Error).
 * This includes packages supplied by the overlay (gc.go gcToolchain.gc) and buffered diagnostics
 * around the compiler's "too many errors" limit (cmd/compile/internal/base/print.go ErrorfAt).
 * A module-download error at an import's position has no compiler heading, so it is no refusal.
 * Undefined for an error that is no ParserBuildFailed, a signal, a nonnumeric exit code, a
 * compiler's internal error, or output with no compiler diagnostic under a package heading.
 */
function compilerRefusal(error: unknown): string | undefined {
  if (
    !(error instanceof ParserBuildFailed) ||
    typeof error.ended.exitCode !== "number" ||
    error.ended.signal !== null
  )
    return undefined;
  let heading = false;
  let first: string | undefined;
  for (const output of error.stderr.split(/\r?\n/)) {
    const line = output.trim();
    if (line.includes(": internal compiler error:")) return undefined;
    if (line.startsWith("# ")) heading = true;
    else if (first === undefined && heading && COMPILER_DIAGNOSTIC.test(line)) first = line;
  }
  return first;
}

/**
 * Builds this program against `commit` in a fresh checkout, with the one selector of its glues'
 * forms and the builder a replay uses (dispatch-blocks-glue.ts selectParserBuild, which reads the
 * checkout's api, docs, pmdoc and model packages' code once each, and dispatch-blocks.ts
 * buildDispatchBlocks, handed the forms it chose), so the forms the check records are the forms its
 * build used. No binary is kept or handed to a run.
 *
 * It answers `built: false`, with the forms chosen before it and its first diagnostic, only where
 * Dispatch's code at `commit` refuses the program: a module that matches no one form of a glue
 * (NoGlueForm), or a build Go completed and its compiler refused (compilerRefusal). Any other
 * failure throws, naming the commit and what failed, and records nothing: a checkout or fetch that
 * fails, a build a signal killed, a module, network or toolchain failure of the go command, an
 * error reading the checkout. Such a failure is no evidence that the parser does not build at
 * `commit`, so it is a rig error, and a rerun builds the parser again.
 */
export async function checkParserBuild(
  commit: string,
  {
    checkout = checkoutFrom(),
    build = buildDispatchBlocks,
  }: { checkout?: Checkout; build?: typeof buildDispatchBlocks } = {}
): Promise<ParserBuildCheck> {
  commitId.parse(commit);
  const scratch = await mkdtemp(path.join(tmpdir(), "skill-parser-check-"));
  try {
    const directory = path.join(scratch, "checkout");
    await checkout(commit, directory);
    const module = path.join(directory, "packages", "envoy");
    const chosen: Partial<ParserBuildForms> = {};
    try {
      const selection = selectParserBuild(module, commit, chosen);
      build(module, commit, path.join(scratch, "dispatch-blocks"), selection);
      return { commit, built: true, ...selection.forms, firstError: null };
    } catch (error) {
      const refusal = error instanceof NoGlueForm ? error.message : compilerRefusal(error);
      if (refusal === undefined) {
        throw new Error(
          `the parser's build at ${commit} failed for a cause other than Dispatch's code refusing it, a rig error that a rerun builds again: ${error instanceof Error ? error.message : String(error)}`,
          { cause: error }
        );
      }
      return { commit, built: false, ...NO_FORMS, ...chosen, firstError: refusal };
    }
  } finally {
    await rm(scratch, { recursive: true, force: true });
  }
}
