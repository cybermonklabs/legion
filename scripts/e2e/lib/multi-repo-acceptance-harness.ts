import { beforeAll } from "bun:test";
import {
  accessSync,
  existsSync,
  mkdirSync,
  readFileSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { Server } from "bun";
import { shellQuote } from "./script-functions";

const script = join(import.meta.dir, "..", "multi-repo-acceptance.sh");

export let dir = "";
let tokenFile = "";
export let daemonTokenFile = "";

export const daemonBearer = "daemon-bearer";

export function useScratchDirectory(): void {
  dir = temporaryDirectory("multi-repo-acceptance-test");
  tokenFile = join(dir, "dispatch-token");
  daemonTokenFile = join(dir, "daemon-token");
  beforeAll(() => {
    writeFileSync(tokenFile, "dispatch-bearer\n");
    writeFileSync(daemonTokenFile, `${daemonBearer}\n`);
  });
}

let runs = 0;

export function nextRun(): number {
  return ++runs;
}

const closers: Array<() => void> = [];
export const servers = {
  track<T extends { stop: (force?: boolean) => unknown }>(server: T): T {
    closers.push(() => server.stop(true));
    return server;
  },
  trackCloser(close: () => void): void {
    closers.push(close);
  },
};
export function closeServers(): void {
  for (const close of closers.splice(0)) close();
}

function fakeBin(binDir: string, name: string, body: string): void {
  writeFileSync(join(binDir, name), `#!/usr/bin/env bash\n${body}\n`, { mode: 0o755 });
}

const defaultFake = (name: string) => `echo "${name}: unexpected call: $*" >&2; exit 1`;

function realDir(name: string): string {
  for (const candidate of (process.env.PATH ?? "").split(":")) {
    try {
      accessSync(join(candidate, name));
      return candidate;
    } catch {}
  }
  throw new Error(`${name} not found on PATH`);
}

function isolatedPath(bin: string): string {
  return [bin, realDir("jq"), realDir("curl"), realDir("base64"), "/usr/bin", "/bin"].join(":");
}

const bashPath = `${realDir("bash")}/bash`;

export const realKubectl = `
if [ "$1" = exec ]; then
  shift
  if [ "$1" = -i ]; then shift; fi
  shift; shift; shift; shift
  if [ "$1" = sh ] && [ "$2" = -c ] && [ "$4" = role-enter ]; then
    shift 5
  fi
  exec "$@"
fi
echo "kubectl: unexpected call: $*" >&2
exit 1`;

export function newWork(): string {
  return join(dir, `run-${nextRun()}`);
}

function newFakeDir(fakes: { gh?: string; kubectl?: string } = {}) {
  const work = newWork();
  const bin = join(work, "bin");
  const evidence = join(work, "evidence");
  mkdirSync(bin, { recursive: true });
  mkdirSync(evidence, { recursive: true });
  fakeBin(bin, "gh", fakes.gh ?? defaultFake("gh"));
  fakeBin(bin, "kubectl", fakes.kubectl ?? defaultFake("kubectl"));
  return { bin, evidence, work };
}

async function spawnScript(
  args: string[],
  path: string,
  evidence: string,
  env: Record<string, string>
) {
  const proc = Bun.spawn([bashPath, script, ...args], {
    env: { PATH: path, MULTIREPO_EVIDENCE_DIR: evidence, ...env },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr] = await Promise.all([
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
  ]);
  const status = await proc.exited;
  return { status, stdout, stderr };
}

export async function run(
  args: string[],
  env: Record<string, string> = {},
  fakes: { gh?: string; kubectl?: string } = {}
) {
  const { bin, evidence } = newFakeDir(fakes);
  const result = await spawnScript(args, isolatedPath(bin), evidence, env);
  return { ...result, evidence };
}

export function newTrustedRoot(): string {
  const root = join(newWork(), "trusted-root");
  mkdirSync(join(root, "opt", "legion", "bin"), { recursive: true });
  mkdirSync(join(root, "usr", "bin"), { recursive: true });
  symlinkSync(bashPath, join(root, "usr", "bin", "bash"));
  symlinkSync(join(realDir("env"), "env"), join(root, "usr", "bin", "env"));
  return root;
}

export const imageBin = (root: string) => join(root, "opt", "legion", "bin");

const recordCall = (base: string) =>
  `{ env; echo --; } >>${shellQuote(`${base}.env`)}\nprintf '%s\\n' "$*" >>${shellQuote(`${base}.args`)}`;

export function fakeRoleGh(bin: string, repo: string, record: string): void {
  fakeBin(
    bin,
    "gh",
    `
${recordCall(record)}
case "$*" in
  "api repos/${repo} --jq .full_name") printf '${repo}' ;;
  *) echo "gh: unexpected call (role): $*" >&2; exit 1 ;;
esac`
  );
}

export function fakeRoleLegion(bin: string, record: string): void {
  fakeBin(
    bin,
    "legion",
    `
${recordCall(record)}
if [ "$1 $2" != "git-credential get" ]; then
  echo "legion: unexpected call (role): $*" >&2
  exit 1
fi
repo=
while IFS= read -r line; do
  case "$line" in path=*) repo=\${line#path=} ;; esac
done
printf 'username=x-access-token\\npassword=TOKEN-%s\\n' "\${repo//\\//_}"`
  );
}

export const OWNERS_DIR = "/var/run/legion/gh";

const IMAGE_PATH = [
  "/opt/legion/bin",
  "/opt/omp/bin",
  "/opt/codegraph/bin",
  "/usr/local/bin",
  "/usr/bin",
  "/bin",
];

export const imageEnv = (root: string): Record<string, string> => ({
  HOME: "/nonexistent",
  PATH: IMAGE_PATH.map((directory) => root + directory).join(":"),
  LEGION_GH_OWNERS_DIR: `${root}${OWNERS_DIR}`,
  LEGION_GH_PATH: `${root}/usr/local/bin/gh`,
  GH_CONFIG_DIR: `${root}${OWNERS_DIR}/zeta`,
});

export function recordedCalls(base: string): {
  envs: Array<Record<string, string>>;
  args: string[];
} {
  const read = (suffix: string) =>
    existsSync(base + suffix) ? readFileSync(base + suffix, "utf8") : "";
  const bashOwn = new Set(["PWD", "SHLVL", "_", "OLDPWD"]);
  const envs = read(".env")
    .split("--\n")
    .filter((block) => block !== "")
    .map((block) =>
      Object.fromEntries(
        block
          .split("\n")
          .filter((line) => line.includes("="))
          .map((line) => [line.slice(0, line.indexOf("=")), line.slice(line.indexOf("=") + 1)])
          .filter(([name]) => !bashOwn.has(name as string))
      )
    );
  return {
    envs,
    args: read(".args")
      .split("\n")
      .filter((line) => line !== ""),
  };
}

export const fullInputs = (daemonUrl: string, dispatchUrl: string): Record<string, string> => ({
  LEGION_E2E_REPO_T: "acme/widgets",
  LEGION_E2E_REPO_C: "acme/gadgets",
  LEGION_E2E_PIN_FILE: "toolchain-pin.txt",
  LEGION_E2E_REPO_X: "other/outside",
  LEGION_E2E_REPO_O: "zeta/tools",
  LEGION_E2E_DAEMON_URL: daemonUrl,
  LEGION_E2E_DAEMON_TOKEN_FILE: daemonTokenFile,
  DISPATCH_URL: dispatchUrl,
  DISPATCH_TOKEN_FILE: tokenFile,
});

export function makeStateBody(overrides: Record<string, unknown> = {}): string {
  return JSON.stringify({
    daemon: { project: "ACME" },
    admission: { cap: 1, active: [], waiting: [], trees: [] },
    issues: {
      "ACME-2": {
        key: "ACME-2",
        generation: 1,
        phase: "implementing",
        status: "todo",
        repo: "acme/widgets",
      },
      "ACME-3": {
        key: "ACME-3",
        generation: 1,
        phase: "implementing",
        status: "todo",
        repo: "acme/gadgets",
      },
    },
    pendingStatusWrites: [],
    strandedClaims: [],
    capabilities: [],
    repositories: { live: [], withoutWebhookApp: [], caches: [] },
    ...overrides,
  });
}
const stateBody = makeStateBody();

const healthBody = { project: "legion", status: "ok" };

function stateAnswer(req: Request, body: string): Response {
  if (req.headers.get("authorization") !== `Bearer ${daemonBearer}`) {
    return Response.json({ error: "Invalid state read credential" }, { status: 403 });
  }
  return new Response(body, { headers: { "content-type": "application/json" } });
}

export function daemonStub(body: string = stateBody): Server<undefined> {
  return servers.track(
    Bun.serve({
      port: 0,
      fetch(req) {
        const url = new URL(req.url);
        if (url.pathname === "/healthz") return Response.json(healthBody);
        if (url.pathname === "/legion/v1/state") return stateAnswer(req, body);
        return new Response("not found", { status: 404 });
      },
    })
  );
}

export function dispatchStub(issues: Record<string, string>): Server<undefined> {
  return servers.track(
    Bun.serve({
      port: 0,
      fetch(req) {
        const url = new URL(req.url);
        const issueMatch = url.pathname.match(/^\/api\/v1\/issues\/([^/]+)$/);
        if (issueMatch) {
          const key = issueMatch.at(1) ?? "";
          if (key in issues)
            return new Response(issues[key], { headers: { "content-type": "application/json" } });
          return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
        }
        return new Response("not found", { status: 404 });
      },
    })
  );
}

export function daemonActorEvent(
  project: string,
  seq: number,
  body: string,
  createdAt = "2026-01-01T00:00:00Z"
): {
  type: string;
  seq: number;
  actor: { kind: string; id: string };
  created_at: string;
  payload: { body: string };
} {
  return {
    type: "message.created",
    seq,
    actor: { kind: "session", id: `legion-daemon:${project}` },
    created_at: createdAt,
    payload: { body },
  };
}

export const noneNote =
  "Legion did not admit this issue: its repository resolves to none. Set its repository (the issue header's Repository picker, or dispatch issue-update --repo owner/name), or the default repository of project ACME, in Dispatch, and move it to todo again.";
