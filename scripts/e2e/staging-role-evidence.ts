import { lstat, readFile, realpath, stat } from "node:fs/promises";
import { isAbsolute, join } from "node:path";
import { z } from "zod";
import { validateReceipts } from "./staging-controller-list-evidence";
import { checkOwnPod, readPodTarget } from "./staging-own-pod-evidence";
import { checkCapturedOwnWork } from "./staging-own-work-evidence";

const usage = `bun scripts/e2e/staging-role-evidence.ts --run-dir DIR --case CASE --fixture FILE

DIR is an immutable, private directory holding captured records. FILE is separately
supplied authorized fixture metadata. The command opens no connections, executes no
other commands and writes no files. It prints a receipt only if every assertion passes.

Cases and fixture metadata:
  own-work-neutral | own-work-behavior | own-work-independent | own-work-ineffective
    { target: {mode: "staging" | "single-node", dispatch, project, repo, github}, issue, task, pull }
    Bind the fixture to the captured Dispatch origin (loopback for single-node), project,
    test repository and GitHub API origin. The review cases also require reviewerLogin, the fixture reviewer's
    GitHub login. Read the shared runner's manifest and before/after snapshots. The
    tester transcript reader must export {session, entries} with the native Oh My Pi
    session header, shell tool calls and tool results with details.exitCode.
    The tester cases require implementationSession, the authorized session that supplied
    the fixture implementation. For the independent case its earlier pass must appear
    at the tested head in the native before results; a tester-only plan need not have
    an implementer step.
    Review cases also need unfiltered GitHub repository activity for the exact branch,
    newest first, as review/activity-before.json and review/activity-after.json. Both
    reads must cover the baseline activity that points to the captured starting head.
    For every new push in the neutral case keep the native GitHub comparison as
    review/compare-<before>-<after>.json and each full commit as review/commit-<sha>.json.
    Also supply review/independent.json, an authorized export of the completed helper
    reviews: [{session, parent, head, completedAt}]. Keep the source completion records
    with the capture; an approval does not supply its own independent review.
  own-pod
    { target: {origin, project, repo, namespace, expectedDaemonImage},
      subOwnersEnabled, runs }
    The runs have the staging-own-pod.ts check matrix format. before/after refer to
    native capture JSON; trace and audit refer to complete session and audit JSONL.
    All paths are relative to DIR. No daemon origin, kubeconfig or credential is needed.
  controller-list
    { target: {origin, repository, build} }
    Supply the authorized staging origin, test repository and daemon commit separately
    from controller-receipts.json, the complete seven-case operator export in DIR. Keep
    its original source records in private storage. A passed receipt is a consistency
    check; it does not attest authenticity or that a synthetic control ran in staging.`;

const roleCase = z.enum([
  "own-work-neutral",
  "own-work-behavior",
  "own-work-independent",
  "own-work-ineffective",
  "own-pod",
  "controller-list",
]);

function options(args: string[]) {
  const values: Record<string, string> = {};
  if (args.length !== 6) throw new Error(usage);
  for (let index = 0; index < args.length; index += 2) {
    const key = args[index];
    const value = args[index + 1];
    if (
      !key ||
      !["--run-dir", "--case", "--fixture"].includes(key) ||
      key in values ||
      !value ||
      value.startsWith("--")
    ) {
      throw new Error(usage);
    }
    values[key] = value;
  }
  const selected = roleCase.safeParse(values["--case"]);
  const dir = values["--run-dir"];
  const fixture = values["--fixture"];
  if (!selected.success || !dir || !fixture) throw new Error(usage);
  return { selected: selected.data, dir, fixture };
}

async function runReader(dir: string) {
  const root = await realpath(dir).catch(() => undefined);
  if (!root || !(await stat(root)).isDirectory()) {
    throw new Error("prerequisite:staging-capture: provide the private run directory");
  }
  return async (name: string): Promise<string> => {
    if (
      typeof name !== "string" ||
      isAbsolute(name) ||
      name.includes("\\") ||
      name.split("/").some((part) => !part || part === "." || part === "..") ||
      Array.prototype.some.call(name, (character: string) => {
        const code = character.charCodeAt(0);
        return code < 32 || code === 127;
      })
    ) {
      throw new Error(
        "prerequisite:staging-capture: evidence paths must stay inside the run directory"
      );
    }
    const file = join(root, name);
    const actual = await realpath(file).catch(() => undefined);
    const display = name.includes("/sessions/")
      ? name.replace(/\/sessions\/[^/]+$/, "/sessions/<id>.json")
      : name;
    if (actual !== file || !(await lstat(file)).isFile()) {
      throw new Error(`prerequisite:staging-capture: missing or non-regular evidence (${display})`);
    }
    return readFile(file, "utf8");
  };
}

async function main(args: string[]) {
  const { selected, dir, fixture } = options(args);
  const read = await runReader(dir);
  const readJson = async (name: string): Promise<unknown> => JSON.parse(await read(name));
  const fixtureStat = await stat(fixture).catch(() => undefined);
  if (!fixtureStat?.isFile())
    throw new Error("prerequisite:staging-fixture: provide authorized metadata");
  const metadata: unknown = JSON.parse(await readFile(fixture, "utf8"));
  switch (selected) {
    case "own-work-neutral":
      return checkCapturedOwnWork("neutral", metadata, readJson);
    case "own-work-behavior":
      return checkCapturedOwnWork("behavior", metadata, readJson);
    case "own-work-independent":
      return checkCapturedOwnWork("independent", metadata, readJson);
    case "own-work-ineffective":
      return checkCapturedOwnWork("ineffective", metadata, readJson);
    case "own-pod": {
      const pod = z
        .object({
          target: z.object({
            origin: z.string(),
            project: z.string(),
            repo: z.string(),
            namespace: z.string(),
            expectedDaemonImage: z.string(),
          }),
          subOwnersEnabled: z.boolean(),
          runs: z.array(z.unknown()),
        })
        .parse(metadata);
      return checkOwnPod(readPodTarget(pod.target), pod, read);
    }
    case "controller-list": {
      const { target } = z.object({ target: z.record(z.string(), z.unknown()) }).parse(metadata);
      return validateReceipts(target, await readJson("controller-receipts.json"));
    }
  }
}

if (import.meta.main) {
  try {
    const args = process.argv.slice(2);
    if (args.length === 1 && args[0] === "--help") console.log(usage);
    else console.log(JSON.stringify(await main(args), null, 2));
  } catch (error) {
    const detail =
      error instanceof z.ZodError
        ? `malformed fixture or capture (${error.issues.map((issue) => issue.path.join(".")).join(", ")})`
        : error instanceof Error &&
            !(error instanceof SyntaxError || error instanceof TypeError) &&
            !("code" in error)
          ? error.message
          : "could not read or decode the fixture or capture";
    console.error(`staging-role-evidence: ${detail}`);
    process.exitCode = 1;
  }
}
