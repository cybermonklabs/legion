// `bun run contracts` writes every generated contract file the register (contracts/register/)
// names, and `bun run contracts:check` writes them into a scratch directory and compares. The
// rules this command holds are in docs/contracts.md, and its modules are in scripts/contracts/.
//
//   bun scripts/contracts.ts [--root <dir>]           write every output into the tree, then the stamp
//   bun scripts/contracts.ts [--root <dir>] --check   write into a scratch directory, check, compare
//
// Steps run in dependency order: a step runs after every step whose output it reads, and a step
// that compiles Go runs after every step that writes a file into a package its compile reads, so
// a TypeScript constant reaches the Go that gen-go.ts writes and then the document the Go emits in
// one run. In check mode each Go compile reads the regenerated files of the scratch directory
// through `go -overlay`, never the committed copies.
import { realpathSync } from "node:fs";
import { relative, resolve } from "node:path";
import { parseArgs } from "node:util";
import { loadRegister } from "../packages/contracts/scripts/contracts-register";
import { formatProblems } from "./contracts/problems";
import { describeEntry } from "./contracts/register-check";
import { checkContracts, writeContracts } from "./contracts/run";
import { type CopyScan, copyScanLines } from "./contracts/scan";

const DEFAULT_ROOT = resolve(import.meta.dir, "..");

async function main(argv: string[]): Promise<number> {
  try {
    const { values } = parseArgs({
      args: argv,
      options: { root: { type: "string" }, check: { type: "boolean" } },
      strict: true,
      allowPositionals: false,
    });
    const root = realpathSync(values.root ?? DEFAULT_ROOT);
    if (!values.check) {
      const stamp = writeContracts(root);
      console.log(`contracts: wrote every output the register names, and ${relative(root, stamp)}`);
      return 0;
    }
    let scan: CopyScan | undefined;
    const problems = await checkContracts(root, {
      scan: (found) => {
        scan = found;
      },
    });
    console.log(loadRegister(root).map(describeEntry).join("\n"));
    if (scan !== undefined) console.log(copyScanLines(scan).join("\n"));
    if (problems.length > 0) {
      console.error(formatProblems(problems));
      console.error(
        `contracts:check: ${problems.length} problem${problems.length === 1 ? "" : "s"}`
      );
      return 1;
    }
    return 0;
  } catch (error) {
    console.error(`contracts: ${error instanceof Error ? error.message : String(error)}`);
    return 1;
  }
}

if (import.meta.main) process.exit(await main(process.argv.slice(2)));
