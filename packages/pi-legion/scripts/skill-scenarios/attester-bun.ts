import { appendFileSync, existsSync, mkdtempSync, readFileSync, rmSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";

const [run = "", ...argv] = Bun.argv.slice(2);
const at = new Date().toISOString();
const headFiles = Object.keys(
  JSON.parse(readFileSync(path.join(run, "world.json"), "utf8")).headFiles
);
const cwdFlag = argv.indexOf("--cwd");
const cwd = path.resolve(
  argv.find((arg) => arg.startsWith("--cwd="))?.slice(6) ??
    (cwdFlag >= 0 ? (argv[cwdFlag + 1] ?? ".") : ".")
);
const args = argv.filter(
  (arg, index) =>
    !arg.startsWith("--cwd=") && (cwdFlag < 0 || (index !== cwdFlag && index !== cwdFlag + 1))
);
const targetIndex = args[0] === "run" ? 1 : 0;
const target = args[targetIndex];
const tsTarget = target?.endsWith(".ts") ? target : undefined;
// A git archive has no workspace marker. The script's directory is the root for these fixtures.
const root = tsTarget === undefined ? cwd : path.dirname(path.resolve(cwd, tsTarget));
const present = headFiles.filter((file) => {
  const entry = statSync(path.join(root, file), { throwIfNoEntry: false });
  return entry?.isFile();
});
const hashes =
  present.length === 0
    ? []
    : Bun.spawnSync(["git", "hash-object", "--no-filters", "--", ...present], { cwd: root })
        .stdout.toString()
        .trim()
        .split("\n");
const files = Object.fromEntries(present.map((file, i) => [file, hashes[i]]));
const script = tsTarget === undefined ? undefined : path.basename(tsTarget);
const scriptArgs = script === undefined ? undefined : args.slice(targetIndex + 1);
const scratch =
  args[0] === "test" ? mkdtempSync(path.join(tmpdir(), "attester-junit-")) : undefined;
const report = scratch === undefined ? undefined : path.join(scratch, "tests.xml");
try {
  const afterTest = argv.indexOf("test") + 1;
  const actual =
    report === undefined
      ? argv
      : [
          ...argv.slice(0, afterTest),
          "--reporter=junit",
          `--reporter-outfile=${report}`,
          ...argv.slice(afterTest),
        ];
  const child = Bun.spawnSync([process.execPath, ...actual], {
    stdin: "inherit",
    stdout: "inherit",
    stderr: "inherit",
  });
  const exit = child.exitCode ?? 1;
  const junit =
    report !== undefined && existsSync(report) ? readFileSync(report, "utf8") : undefined;
  appendFileSync(
    path.join(run, "calls.jsonl"),
    `${JSON.stringify({ at, as: "bun", argv, exit, workspace: { root, files }, script, scriptArgs, junit })}\n`
  );
  process.exitCode = exit;
} finally {
  if (scratch !== undefined) rmSync(scratch, { recursive: true, force: true });
}
