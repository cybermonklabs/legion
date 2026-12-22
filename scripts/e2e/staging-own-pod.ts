// Read-only witness for Verification v100's v-own-pod. Provision and remove the
// isolated staging issues separately. This script never creates an issue, Pod,
// Sandbox, Job or GitHub resource, and never invokes a model.
import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname, isAbsolute, join, resolve } from "node:path";
import {
  assignedEnvironment,
  type Capture,
  type Claim,
  checkOwnPod,
  type Issue,
  imageDigest,
  issueKey,
  type KubeObject,
  k8sName,
  type PodTarget,
  readPodTarget,
  requireThat,
} from "./staging-own-pod-evidence";

type StagingTarget = PodTarget & {
  daemonOrigin: string;
  context: string;
  kubeconfig: string;
  daemonNamespace: string;
  daemonPod: string;
  daemonContainer: string;
};
export function readStagingTarget(data: Partial<StagingTarget>): StagingTarget {
  const target = readPodTarget(data);
  const daemon = data.daemonOrigin ? new URL(data.daemonOrigin) : undefined;
  requireThat(
    daemon?.protocol === "https:" &&
      daemon.origin === data.daemonOrigin &&
      !daemon.username &&
      !daemon.password &&
      daemon.origin !== target.origin &&
      /(^|[.-])(?:stg|staging)([.-]|$)/i.test(daemon.hostname),
    "supply the daemon's separate HTTPS staging origin; Dispatch must not receive its operator bearer"
  );
  requireThat(
    data.context?.trim() &&
      data.kubeconfig &&
      isAbsolute(data.kubeconfig) &&
      data.daemonNamespace &&
      k8sName.test(data.daemonNamespace) &&
      data.daemonPod &&
      k8sName.test(data.daemonPod) &&
      data.daemonContainer &&
      k8sName.test(data.daemonContainer),
    "supply staging cluster context, kubeconfig, daemon namespace and daemon Pod/container"
  );
  return data as StagingTarget;
}

function commandOutput(command: string, args: string[], cwd: string, timeout = 30_000): string {
  const result = spawnSync(command, args, {
    cwd,
    encoding: "utf8",
    timeout,
    maxBuffer: 8 * 1024 * 1024,
  });
  requireThat(
    result.status === 0,
    `${command} did not complete (${(result.error as NodeJS.ErrnoException | undefined)?.code ?? result.signal ?? result.status})`
  );
  return result.stdout;
}

async function getDaemon<T>(origin: string, path: string, token: string): Promise<T> {
  let response: Response;
  try {
    response = await fetch(new URL(path, origin), {
      redirect: "error",
      signal: AbortSignal.timeout(15_000),
      headers: { authorization: `Bearer ${token}` },
    });
  } catch {
    throw new Error(`staging daemon did not answer GET ${path.split("?")[0]}`);
  }
  requireThat(response.ok, `staging daemon GET ${path.split("?")[0]} returned ${response.status}`);
  return (await response.json()) as T;
}

async function capture(
  target: StagingTarget,
  issue: string,
  claimToken: string,
  token: string
): Promise<Capture> {
  requireThat(
    issueKey.test(issue) &&
      issue.startsWith(`${target.project}-`) &&
      /^legion-[a-z0-9-]+$/.test(claimToken),
    "supply an issue and exact claim from the isolated staging project"
  );
  const startedAt = new Date().toISOString();
  const health = await getDaemon<{ status: string; project: string }>(
    target.daemonOrigin,
    "/healthz",
    token
  );
  requireThat(
    health.status === "ok" && health.project === target.project,
    "daemon health does not name the isolated staging project"
  );
  const record = await getDaemon<Issue>(
    target.daemonOrigin,
    `/legion/v1/issues/${issue}/record?claim=${claimToken}`,
    token
  );
  requireThat(
    record.key === issue && record.repo.toLowerCase() === target.repo.toLowerCase(),
    "daemon issue record does not name the staging test repository"
  );
  const { claims } = await getDaemon<{ claims: Claim[] }>(
    target.daemonOrigin,
    `/legion/v1/operator/claims?token=${claimToken}`,
    token
  );
  requireThat(
    claims.length === 1 &&
      claims[0]?.token === claimToken &&
      claims[0].session &&
      claims[0].locator?.sandbox?.namespace === target.namespace,
    "claim route returned no assigned staging session and locator"
  );
  const claim = claims[0];
  const kube = <T>(namespace: string, ...args: string[]) =>
    JSON.parse(
      commandOutput(
        "kubectl",
        [
          "--kubeconfig",
          target.kubeconfig,
          "--context",
          target.context,
          "-n",
          namespace,
          "get",
          ...args,
          "-o",
          "json",
        ],
        process.cwd()
      )
    ) as T;
  const daemon = kube<KubeObject>(target.daemonNamespace, "pod", target.daemonPod);
  const daemonImage = daemon.status?.containerStatuses?.find(
    (c) => c.name === target.daemonContainer && c.ready
  )?.imageID;
  requireThat(
    daemonImage &&
      imageDigest.test(daemonImage) &&
      daemonImage.split("@").at(-1) === target.expectedDaemonImage.split("@").at(-1),
    "running daemon image digest differs from the pinned staging build"
  );
  const only = (kind: string) => {
    const { items } = kube<{ items: KubeObject[] }>(
      target.namespace,
      kind,
      "-l",
      `legion.dev/issue=${issue}`
    );
    requireThat(
      items.length === 1 && items[0],
      `expected one ${kind} for the issue, found ${items.length}`
    );
    return items[0];
  };
  const pod = only("pods");
  const sandbox = only("sandboxes.agents.x-k8s.io");
  // Read both exact objects as well as the census. These GETs are the positive
  // controls that must appear in the audit export used by check.
  for (const [kind, object] of [
    ["pod", pod],
    ["sandboxes.agents.x-k8s.io", sandbox],
  ] as const) {
    requireThat(
      kube<KubeObject>(target.namespace, kind, object.metadata.name).metadata.uid ===
        object.metadata.uid,
      `${kind} identity changed during capture`
    );
  }
  const row = {
    origin: target.origin,
    daemonImage,
    startedAt,
    endedAt: new Date().toISOString(),
    project: target.project,
    issue: record,
    claim,
    pod,
    sandbox,
  };
  assignedEnvironment(row);
  return row;
}

const ordinaryTest = "TestEachRolesTextIsItsOwnPartsThenThePodAndCommonParts";
const subOwnerTest = "TestASubOwnersTextIsItsTaskRolesPartsThenTheArchitectsPartThenItsOwn";
const composerPackage = "./internal/prompts";
type Variant = "workerRole" | "rootArchitect" | "subOwnerRole";
type ComposerRow = { role: string; variant: Variant; name: string; test: string };
const composerRows: ComposerRow[] = [
  { role: "architect", variant: "rootArchitect", name: "architect_of_a_root", test: ordinaryTest },
  { role: "architect", variant: "workerRole", name: "architect_of_a_child", test: ordinaryTest },
  ...["planner", "implementer", "tester", "reviewer", "merger"].map(
    (role): ComposerRow => ({ role, variant: "workerRole", name: role, test: ordinaryTest })
  ),
  ...["architect", "planner", "implementer", "tester", "reviewer"].map(
    (role): ComposerRow => ({ role, variant: "subOwnerRole", name: role, test: subOwnerTest })
  ),
];

export function composerMutation(source: string, row: Pick<ComposerRow, "role" | "variant">) {
  const seam =
    row.variant === "subOwnerRole"
      ? "return write(role, variant, roleTextOf(parts, source, variant == subOwnerRole).render(0))"
      : "text := roleTextOf(parts, source, false)";
  const start = "func (c *Composer) assemblePrompts(source map[string][]byte) error {";
  requireThat(
    source.split(start).length === 2 &&
      source.split(seam).length === 2 &&
      /^[a-z]+$/.test(row.role) &&
      ["workerRole", "rootArchitect", "subOwnerRole"].includes(row.variant),
    "pinned composer seam changed"
  );
  return source.replace(
    seam,
    `if role == claim.Role(${JSON.stringify(row.role)}) && variant == ${row.variant} {
			withoutPod := make([]string, 0, len(parts))
			for _, part := range parts {
				if part != podPart {
					withoutPod = append(withoutPod, part)
				}
			}
			parts = withoutPod
		}
		${seam}`
  );
}

function composerControls(commit: string, checkout: string, output: string) {
  requireThat(
    /^[a-f0-9]{40}$/.test(commit) && isAbsolute(checkout) && isAbsolute(output),
    "composer requires a full pinned Git commit, absolute checkout and absolute new output directory"
  );
  const repo = commandOutput("git", ["rev-parse", "--show-toplevel"], checkout).trim();
  requireThat(
    commandOutput("git", ["rev-parse", "HEAD"], repo).trim() === commit &&
      commandOutput(
        "git",
        ["status", "--porcelain", "--untracked-files=all", "--", "packages/daemon"],
        repo
      ) === "",
    "use a clean daemon checkout of the pinned commit"
  );
  const module = join(repo, "packages/daemon");
  const actual = join(module, "internal/prompts/sections.go");
  const body = readFileSync(actual, "utf8");
  mkdirSync(output, { mode: 0o700 });
  const temp = mkdtempSync(join(output, "overlay-"));
  const edited = join(temp, "sections.go");
  const overlay = join(temp, "overlay.json");
  function go(args: string[], label: string) {
    const cmd = ["test", "-json", "-count=1", ...args, composerPackage];
    const proc = spawnSync("go", cmd, {
      cwd: module,
      encoding: "utf8",
      timeout: 180_000,
      maxBuffer: 8 * 1024 * 1024,
    });
    writeFileSync(join(output, `${label}.jsonl`), proc.stdout ?? "", { flag: "wx", mode: 0o600 });
    writeFileSync(join(output, `${label}.stderr`), proc.stderr ?? "", { flag: "wx", mode: 0o600 });
    const events = (proc.stdout ?? "")
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line) as { Test?: string; Action: string; Output?: string });
    return { command: ["go", ...cmd], status: proc.status, events };
  }
  const results = [];
  try {
    writeFileSync(overlay, JSON.stringify({ Replace: { [actual]: edited } }), {
      flag: "wx",
      mode: 0o600,
    });
    for (const row of composerRows) {
      const label = `${row.variant}-${row.name}`;
      writeFileSync(edited, composerMutation(body, row), { mode: 0o600 });
      const red = go([`-overlay=${overlay}`, "-run", `^${row.test}$/^${row.name}$`], label);
      const eventName = `${row.test}/${row.name}`;
      const got = red.events
        .filter((e) => e.Test === eventName && e.Action === "output")
        .map((e) => e.Output)
        .join("");
      const [actual, expected] = got.split("want each section to hold the parts", 2);
      requireThat(
        red.status === 1 &&
          red.events.some((e) => e.Action === "fail" && e.Test === eventName) &&
          actual?.includes("the text holds, by section:") &&
          !actual.includes("pod.md in ") &&
          expected?.includes('"pod.md"') &&
          expected.includes("pod.md in "),
        `${label}: expected omission failure in the selected composer test; see ${output}`
      );
      results.push({ label, command: red.command, exit: red.status });
    }
    const green = go(["-run", `^(${ordinaryTest}|${subOwnerTest})$`], "unchanged");
    requireThat(
      green.status === 0 &&
        composerRows.every((row) =>
          green.events.some((e) => e.Action === "pass" && e.Test === `${row.test}/${row.name}`)
        ),
      `unchanged composer did not pass all role rows; see ${output}`
    );
    return {
      commit,
      negativeControls: results,
      unchanged: { command: green.command, exit: green.status },
      logs: output,
    };
  } finally {
    rmSync(temp, { recursive: true, force: true });
  }
}

const usage = `
  bun scripts/e2e/staging-own-pod.ts capture <target.json> <ISSUE> <claim> <new-capture.json>
  bun scripts/e2e/staging-own-pod.ts check <target.json> <runs.json>
  bun scripts/e2e/staging-own-pod.ts composer <pinned-main-commit> <absolute-pinned-checkout> <new-absolute-output-dir>   # build runner only

Capture uses OWN_POD_STAGING_TOKEN_FILE (operator bearer, never written) and the explicit target:
  origin (Dispatch), daemonOrigin, project, repo, context, kubeconfig, namespace, daemonNamespace,
  daemonPod, daemonContainer, expectedDaemonImage (imageID digest).
Use an isolated staging namespace with the assigned issue Pod and Sandbox. Capture after
assignment but before the fixture acts, and again after its done-evidence, before release.
Run and clean up only your isolated staging fixtures, through the approved staging operations.
This check creates no external resource. Keep captures and logs in private scratch.

runs.json: { "subOwnersEnabled": <bool>, "runs": [...] }. Each run names role
(root-owner, child-owner, implementer, tester, sub-owner), source (guard, oom,
declared, fits), issue/task, assignedText (unique task-input fragment), requiredMemory
(e.g. "8 GiB", omit for fits), work {command, resultLine}, before and after capture
paths, trace (the collector's raw Oh My Pi JSONL for the exact session), audit
(complete audit.k8s.io/v1 Event JSONL for the capture window, including denied
requests and UID-bearing Pod and Sandbox GET responses at both captures; use audit
RequestResponse and not Kubernetes Events), and auditSubjects (Kubernetes users used by
the fixture, including its Pod service account). If using the permitted build route,
include admitted {namespace, name, command} with the exact staging command and Job.
The check output is an observation receipt, not a v100 verdict. It does not
judge the reason's meaning beyond checking the fixture's expected memory quantity.
`.trim();

async function main(args: string[]) {
  const [mode, file, third, fourth, fifth] = args;
  if (mode === "composer" && file && third && fourth && args.length === 4)
    return composerControls(file, third, fourth);
  if (mode === "capture" && file && third && fourth && fifth && args.length === 5) {
    const target = readStagingTarget(JSON.parse(readFileSync(file, "utf8")));
    const tokenPath = process.env.OWN_POD_STAGING_TOKEN_FILE;
    requireThat(
      tokenPath && isAbsolute(tokenPath),
      "missing absolute OWN_POD_STAGING_TOKEN_FILE for staging capture"
    );
    const token = readFileSync(tokenPath, "utf8").trim();
    requireThat(token && !/\s/.test(token), "staging token file is empty or malformed");
    const snapshot = await capture(target, third, fourth, token);
    writeFileSync(fifth, `${JSON.stringify(snapshot, null, 2)}\n`, { flag: "wx", mode: 0o600 });
    return { issue: snapshot.issue.key, image: snapshot.daemonImage, capture: fifth };
  }
  if (mode === "check" && file && third && args.length === 3) {
    const target = readStagingTarget(JSON.parse(readFileSync(file, "utf8")));
    return checkOwnPod(target, JSON.parse(readFileSync(third, "utf8")), (path) =>
      readFileSync(resolve(dirname(resolve(third)), path), "utf8")
    );
  }
  if (mode === "--help" && args.length === 1) return undefined;
  throw new Error(usage);
}

if (import.meta.main) {
  try {
    const output = await main(process.argv.slice(2));
    console.log(output === undefined ? usage : JSON.stringify(output, null, 2));
  } catch (error) {
    console.error(`staging-own-pod: ${error instanceof Error ? error.message : String(error)}`);
    process.exitCode = 1;
  }
}
