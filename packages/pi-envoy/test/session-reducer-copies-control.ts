// External-only source control. Run on a PRIVATE assembled plugin tree, never the working copy:
// bun packages/pi-envoy/test/session-reducer-copies-control.ts <private-tree> <new-output-dir>
// Both paths must be under /legion/scratch/tmp. LEGION_TEST_OMP names the host binary and
// LEGION_TEST_OMP_SHA256 its checksum; LEGION_TEST_OMP_ROW, where set, goes into the result.
// This removes only the shared registration guard, runs the WHOLE new OMP file, restores the
// exact source bytes, then runs the same whole file again. No host or existing test is changed.
import { createHash } from "node:crypto";
import { writeFileSync } from "node:fs";
import { mkdir, readdir, readFile, realpath, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { RESUME_PROOF_ROOT } from "./resume-host-contract";

const binary = process.env.LEGION_TEST_OMP;
const expectedHostSha256 = process.env.LEGION_TEST_OMP_SHA256;
const [workspaceArg, outputArg] = process.argv.slice(2);
if (!workspaceArg || !outputArg) {
  throw new Error("Supply a private assembled plugin tree and a new evidence directory");
}
const workspace = await realpath(workspaceArg);
const output = path.resolve(outputArg);
if (![workspace, output].every((file) => file.startsWith(`${RESUME_PROOF_ROOT}/`))) {
  throw new Error(`The private tree and evidence directory must be under ${RESUME_PROOF_ROOT}`);
}
if (output.startsWith(`${workspace}/`) || workspace.startsWith(`${output}/`)) {
  throw new Error("Keep the evidence directory outside the private source tree");
}
if (binary === undefined || expectedHostSha256 === undefined) {
  throw new Error(
    "Name the actual host in LEGION_TEST_OMP and its SHA-256 in LEGION_TEST_OMP_SHA256"
  );
}
await mkdir(output);
await mkdir(path.join(output, "tmp"));
const target = "packages/pi-shared/src/session-reducers.ts";
const file = "packages/pi-envoy/extensions/session-reducer-copies-omp.test.ts";
const targetPath = path.join(workspace, target);
const original = await readFile(targetPath);
const source = original.toString("utf8");
const guard = [
  "    const shared = iface.sessionReducers.get(reducer.id);",
  "    if (shared !== undefined) {",
  "      try {",
  "        pi.registerSessionReducer(shared);",
  "      } catch (error) {",
  "        if (!isOwnershipRefusal(error, shared.id)) throw error;",
  "      }",
  "      continue;",
  "    }",
  "",
].join("\n");
if (source.split(guard).length !== 2) throw new Error("Expected exactly one ownership guard");
const mutated = source.replace(guard, "");

interface Input {
  readonly path: string;
  readonly bytes: number;
  readonly sha256: string;
}

/** Source inputs, including every existing test, guide, fixture and helper in all three plugins. */
async function inventory(): Promise<Input[]> {
  const files: string[] = [];
  async function visit(relative: string): Promise<void> {
    for (const entry of await readdir(path.join(workspace, relative), { withFileTypes: true })) {
      if (["node_modules", "dist", ".git", ".jj"].includes(entry.name)) continue;
      const name = path.join(relative, entry.name);
      if (entry.isDirectory()) await visit(name);
      else if (entry.isFile()) files.push(name);
    }
  }
  for (const name of ["pi-shared", "pi-envoy", "pi-legion"]) await visit(`packages/${name}`);
  files.push("bun.lock", "package.json", "biome.json");
  const inputs: Input[] = [];
  for (const name of files.sort()) {
    const bytes = await readFile(path.join(workspace, name));
    inputs.push({
      path: name,
      bytes: bytes.length,
      sha256: createHash("sha256").update(bytes).digest("hex"),
    });
  }
  return inputs;
}

const before = await inventory();
await writeFile(path.join(output, "inputs-before.json"), `${JSON.stringify(before, null, 2)}\n`);
// Stream the binary hash: the fixture's compiled host is hundreds of MiB.
const hostHash = new Bun.CryptoHasher("sha256");
for await (const chunk of Bun.file(binary).stream()) hostHash.update(chunk);
const actualHostSha256 = hostHash.digest("hex");
if (expectedHostSha256 !== actualHostSha256) {
  throw new Error("LEGION_TEST_OMP does not have the fixture's declared SHA-256");
}
const command = [
  process.execPath,
  "test",
  "--preload",
  "@legion/test-fixtures/row-deadline",
  "--timeout",
  "375000",
  file,
];
let active: Pick<Bun.Subprocess, "kill"> | undefined;
for (const [signal, code] of [
  ["SIGINT", 130],
  ["SIGTERM", 143],
] as const) {
  process.once(signal, () => {
    active?.kill("SIGKILL");
    writeFileSync(targetPath, original);
    process.exit(code);
  });
}

interface ArmResult {
  readonly exit: number;
  readonly log: string;
}

async function run(arm: string): Promise<ArmResult> {
  const directory = path.join(output, arm);
  await mkdir(directory);
  await writeFile(
    path.join(directory, "command.json"),
    `${JSON.stringify({ cwd: workspace, command }, null, 2)}\n`
  );
  await writeFile(
    path.join(directory, "inputs.json"),
    `${JSON.stringify(await inventory(), null, 2)}\n`
  );
  const env: Record<string, string | undefined> = {
    ...process.env,
    TMPDIR: path.join(output, "tmp"),
    LEGION_REDUCER_COPIES_OUTPUT: directory,
  };
  // The harness already starts the host with an isolated HOME and environment. Keep the test
  // runner itself away from any live session storage or inherited transcript directory too.
  for (const name of Object.keys(env)) {
    if (name.startsWith("OMP_SESSION_") || name === "PI_CODING_AGENT_SESSION_DIR") {
      delete env[name];
    }
  }
  const child = Bun.spawn(command, {
    cwd: workspace,
    env,
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  active = child;
  const [stdout, stderr, exit] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  active = undefined;
  await writeFile(path.join(directory, "stdout.log"), stdout);
  await writeFile(path.join(directory, "stderr.log"), stderr);
  await writeFile(path.join(directory, "exit.json"), `${JSON.stringify({ exit })}\n`);
  return { exit, log: `${stdout}\n${stderr}` };
}

let control: ArmResult;
try {
  await writeFile(targetPath, mutated);
  control = await run("control");
} finally {
  await writeFile(targetPath, original);
}
if (!(await readFile(targetPath)).equals(original)) {
  throw new Error("Exact source restoration failed");
}
const restored = await run("restored");
const after = await inventory();
await writeFile(path.join(output, "inputs-after.json"), `${JSON.stringify(after, null, 2)}\n`);
const unchanged = JSON.stringify(after) === JSON.stringify(before);
const scenarios = ["independent-bundles", "hard-linked-bundles"];
const refusals = [];
for (const scenario of scenarios) {
  const reports = (await readFile(path.join(output, "control", scenario, "reads.jsonl"), "utf8"))
    .trim()
    .split("\n")
    .map(
      (line) =>
        JSON.parse(line) as {
          loadErrors: unknown[];
          factories: string[];
          attempts: { copy: string; id: string }[];
          registrations: { copy: string; id: string }[];
        }
    );
  const first = reports[0];
  if (first === undefined) throw new Error(`The ${scenario} control wrote no report`);
  const errors = JSON.stringify(first.loadErrors);
  const refused =
    reports.length === 1 &&
    errors.includes("pi-envoy.role-record") &&
    errors.includes("belongs to") &&
    errors.includes("cannot register it") &&
    JSON.stringify(first.factories) === '["first"]' &&
    first.attempts.filter(({ id }) => id === "pi-envoy.role-record").length === 2 &&
    first.registrations.filter(({ id }) => id === "pi-envoy.role-record").length === 1;
  refusals.push({ scenario, refused });
}
const setupFailure =
  /Cannot find module|ModuleNotFound|SyntaxError|ReferenceError|Failed to resolve|TypeError:/i;
const accepted =
  unchanged &&
  control.exit === 1 &&
  /0 pass\b/.test(control.log) &&
  /3 fail\b/.test(control.log) &&
  control.log.includes("the actual host must load both plugin copies") &&
  !setupFailure.test(control.log) &&
  refusals.every(({ refused }) => refused) &&
  restored.exit === 0 &&
  /3 pass\b/.test(restored.log) &&
  /0 fail\b/.test(restored.log);
const result = {
  command,
  cwd: workspace,
  host: { path: binary, row: process.env.LEGION_TEST_OMP_ROW ?? null, sha256: actualHostSha256 },
  mutation: { file: target, removed: guard },
  control: { exit: control.exit, refusals },
  restored: { exit: restored.exit, sourceInventoryUnchanged: unchanged },
  accepted,
};
await writeFile(path.join(output, "result.json"), `${JSON.stringify(result, null, 2)}\n`);
console.log(JSON.stringify(result, null, 2));
if (!accepted) process.exitCode = 1;
