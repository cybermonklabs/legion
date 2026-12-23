import { beforeAll, expect, test } from "bun:test";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readFileSync,
  realpathSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { firstInstallationToken } from "./app-logins";
import { ownGroup } from "./own-group";
import { rowWaitMarginMs, rowWaits } from "./row-waits";
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptAssignments,
  scriptFunctions,
} from "./script-functions";

const script = join(import.meta.dir, "..", "claude-backend-tmux.sh");
const rigServices = join(import.meta.dir, "rig-services.sh");
const rig = join(import.meta.dir, "rig.sh");
const workflow = join(import.meta.dir, "workflow.sh");
const root = join(import.meta.dir, "..", "..", "..");
const fn = scriptFunctions(script, join(import.meta.dir, "tmux-deployment.sh"), rigServices);
const assignment = scriptAssignments(script);
const functions = [
  "drop_role_environment",
  "single_quoted",
  "route_proof_human_gh",
  "scratch_legion_config",
  "scratch_pane_env",
  "write_legion_config",
  "start_listener",
  "start_scratch_dispatch",
  "start_dispatch",
  "start_daemon",
  "read_role_apps",
  "write_role_apps",
]
  .map(fn)
  .join("\n");
const globals = [
  ...[
    "repo",
    "role_issue",
    "deployment_tag",
    "deployment_label",
    "rig_path",
    "listener_host",
    "proof_human_bin",
    "github_route",
    "airlock_bundle",
  ].map(assignment),
  scriptAssignments(workflow)("proof_human_login"),
  scriptAssignments(rigServices)("rig_service_wait"),
].join("\n");

const natsHost = "127.9.9.9";

const tools = [
  "bash",
  "sh",
  "perl",
  "python3",
  "jq",
  "sed",
  "grep",
  "cat",
  "cp",
  "mkdir",
  "chmod",
  "ln",
  "sleep",
  "readlink",
  "realpath",
  "mktemp",
  "uname",
  "env",
  "timeout",
  "awk",
  "head",
  "tail",
  "tr",
  "wc",
  "mv",
  "rm",
  "dirname",
  "bun",
];
const found = new Map(tools.map((name) => [name, hostTool(name)] as const));
const host = hostGate({ programs: tools });
function tool(name: string): string {
  const path = found.get(name) ?? null;
  if (path === null) throw new Error(`${name} is not on PATH`);
  return path;
}

const dir = temporaryDirectory("claude-backend-choices-test");
const hostBin = join(dir, "host");
const dockerBin = join(dir, "docker-bin");
const wrapperBin = join(dir, "wrapper-bin");
const agentSecretsBin = join(dir, "agent-secrets-bin");
const nativeGhBin = join(dir, "native-gh-bin");
const airlockBin = join(dir, "airlock-bin");
const clockBin = join(dir, "clock-bin");
const airlockProxy = "http://airlock.internal.example:3128";
const placeholder = (profile: string) => `agent-secrets-placeholder-${profile}`;

const slow = 60_000;
const waits = rowWaits(slow);

function standIn(path: string, body: string) {
  writeFileSync(path, `#!/bin/sh\n${body}\n`, { mode: 0o755 });
}

beforeAll(() => {
  if (host.missing) return;
  for (const made of [
    hostBin,
    dockerBin,
    wrapperBin,
    agentSecretsBin,
    nativeGhBin,
    airlockBin,
    clockBin,
  ]) {
    mkdirSync(made);
  }
  for (const [name, path] of found) {
    if (path !== null) symlinkSync(path, join(hostBin, name));
  }
  standIn(
    join(dockerBin, "docker"),
    `printf '%s\\n' "$*" >>"$RECORDS/docker"
case $1 in port) printf '127.0.0.1:15432\\n' ;; run) printf 'stand-in-container-id\\n' ;; esac`
  );
  standIn(join(wrapperBin, "gh"), `printf '%s\\n' "$*" >>"$RECORDS/gh-wrapper"`);
  standIn(
    join(agentSecretsBin, "agent-secrets"),
    `printf '%s\\n' "$@" >>"$RECORDS/agent-secrets"
name=$1
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
shift
export "$name=placeholder:$name"
exec "$@"`
  );
  copyFileSync(tool("env"), join(nativeGhBin, "gh"));
  standIn(
    join(nativeGhBin, "api"),
    `printf '%s\\t%s\\t%s\\n' "$*" "\${GH_TOKEN-<unset>}" "\${GH_CONFIG_DIR-<unset>}" >>"$RECORDS/gh"
echo "the real gh's viewer"`
  );
  standIn(
    join(airlockBin, "agent-secrets"),
    `name=$1
grant=$(printf 'stand-in.grant-%d' "$$")
bundle=$RECORDS/airlock-grants/$grant.0123456789abcdef/ca-bundle.pem
mkdir -p "\${bundle%/*}"
printf 'the stand-in airlock bundle of run %s of %s\\n' "$$" "$name" >"$bundle"
printf '%s\\0' "$@" | jq -cRs --arg name "$name" --arg placeholder "agent-secrets-placeholder-$name" --arg proxy ${airlockProxy} --arg bundle "$bundle" --arg grant "$grant" \\
  '{argv: split("\\u0000")[:-1], grant: $grant, env: {($name): $placeholder, HTTPS_PROXY: $proxy, GIT_SSL_CAINFO: $bundle}}' >>"$RECORDS/airlock"
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
shift
export "$name=agent-secrets-placeholder-$name" HTTPS_PROXY=${airlockProxy} GIT_SSL_CAINFO="$bundle"
exec "$@"`
  );
  standIn(
    join(clockBin, "date"),
    `[ "$*" = +%s ] || { echo "the clock stand-in reads only +%s, not $*" >&2; exit 2; }
printf '%s\\n' "$CLOCK"`
  );
});

interface Run {
  code: number | null;
  out: string;
  err: string;
  facts: Map<string, string>;
  run: string;
}

function run(body: string, path: string[], vars: Record<string, string> = {}): Run {
  const prelude = `set -Eeuo pipefail
${nameMissingHelpers(script)}
trap 'printf "FAIL line %s exited %s: %s\\n" "$LINENO" "$?" "$BASH_COMMAND" >&2' ERR
root=${JSON.stringify(root)} timeout_hook=
note() { printf 'note: %s\\n' "$*"; }
fail() { printf 'fail: %s\\n' "$*" >&2; exit 1; }
fact() { printf '%s=%s\\n' "$1" "$2"; }
. ${JSON.stringify(rig)}
until_true_deadline=$((SECONDS + ${waits.secondsLeft()}))
run=$(realpath -e -- "$(mktemp -d "$SCRATCH/run.XXXXXX")")
work=$run/work evidence=$run/evidence
export RECORDS=$run/records
mkdir -p "$work" "$evidence/logs" "$RECORDS"
fact run "$run"
${globals}
${functions}
`;
  const result = Bun.spawnSync(ownGroup([tool("bash"), "-c", `${prelude}\n${body}`]), {
    env: {
      PATH: path.join(":"),
      SCRATCH: dir,
      ...vars,
    },
    stdout: "pipe",
    stderr: "pipe",
    timeout: slow - rowWaitMarginMs / 2,
  });
  const out = result.stdout.toString();
  const err = result.stderr.toString();
  expectNoMissingHelpers(out, err);
  const facts = new Map<string, string>();
  for (const [, name = "", value = ""] of out.matchAll(/^([a-z_]+)=(.*)$/gm))
    facts.set(name, value);
  return { code: result.exitCode, out, err, facts, run: facts.get("run") ?? "" };
}

function records(r: Run, name: string): string[] {
  const file = join(r.run, "records", name);
  return existsSync(file) ? readFileSync(file, "utf8").trimEnd().split("\n") : [];
}

interface AirlockRun {
  argv: string[];
  grant: string;
  env: Record<string, string>;
}
function airlockRuns(file: string): AirlockRun[] {
  if (!existsSync(file)) return [];
  return readFileSync(file, "utf8")
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line) as AirlockRun);
}
function ttlSeconds(ttl: string): number {
  const parts = /^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?$/.exec(ttl);
  expect(parts !== null && ttl !== "").toBe(true);
  const [, h = "0", m = "0", s = "0"] = parts ?? [];
  return Number(h) * 3600 + Number(m) * 60 + Number(s);
}

interface LegionYaml {
  github_apps?: Record<string, unknown>;
}
function legionYaml(r: Run): LegionYaml {
  return Bun.YAML.parse(readFileSync(join(r.run, "work", "legion.yaml"), "utf8")) as LegionYaml;
}
function roleApp(r: Run, role: string): Record<string, unknown> {
  return (legionYaml(r).github_apps?.[role] ?? {}) as Record<string, unknown>;
}

const services = `state=$work/state realbin=$work/realbin omp_home=$work/omp-home profile=stand-in claude_bin=$work/claude
pg_url=postgres://stand-in@127.0.0.1:1 port_daemon=1 nats_host=${natsHost} port_nats=2 port_listener=3 port_dispatch=4
daemon_pid= listener_pid= dispatch_pid= app_key_unsets=() dispatch_identity_listener_env=() dispatch_identity_dispatch_env=()
printf 'stand-in\\n' >"$work/envoy-token"
printf 'stand-in\\n' >"$work/dispatch-token"
keep_port() { :; }
write_legion_config() { :; }
await_start() { :; }
given_path() {
  local service=$1 arg path=$PATH
  for arg; do
    case $arg in
      PATH=*) path=\${arg#PATH=} ;;
      DISPATCH_PARENT_STATUS_RULE_PROJECTS=*) fact "\${service}_parent_status_projects" "\${arg#*=}" ;;
    esac
  done
  fact "\${service}_path" "$path"
}
start_held() { given_path "$@"; }
start_kept() { given_path "$@"; }
start_daemon
start_listener
start_dispatch DISPATCH_PARENT_STATUS_RULE_PROJECTS=fixture-project`;

host.describe("the rig's PostgreSQL image", () => {
  test("starts the pg_textsearch image and keeps its password out of Docker's arguments", () => {
    const digest = "sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6";
    const oldDigest = "sha256:32a3bcd5aa2eb8c25d0fbe2cf9d65a5a1ed43f38da0e50c09a476d5ba2422037";
    const start = [fn("start_postgres"), fn("start_docker_postgres")].join("\n");
    const oldStart = start.replace(digest, oldDigest);
    expect(oldStart).not.toBe(start);
    const launch = (definition: string) =>
      run(
        `${definition}
pg_container=postgres-test
printf 'fixture-secret' >"$work/postgres-password"
start_postgres`,
        [dockerBin, hostBin]
      );
    const control = launch(oldStart);
    expect(control.code).toBe(0);
    expect(records(control, "docker")[0]).toContain(oldDigest);
    expect(records(control, "docker")[0]).not.toContain(digest);

    const actual = launch(start);
    expect(actual.err).not.toMatch(/^(FAIL|fail:)/m);
    expect(actual.code).toBe(0);
    expect(records(actual, "docker")[0]).toContain(digest);
    expect(records(actual, "docker")[0]).toContain("--shm-size 1g");
    expect(records(actual, "docker")[0]).not.toContain("fixture-secret");
    const envFile = join(actual.run, "work", "postgres.env");
    expect(readFileSync(envFile, "utf8")).toContain(
      `${["POSTGRES_PASSWORD", "fixture-secret"].join("=")}\n`
    );
    expect(statSync(envFile).mode & 0o777).toBe(0o600);
  });
});

host.describe("the caller's own environment (drop_role_environment)", () => {
  const role: Record<string, string> = {
    LEGION_ROLE: "implementer",
    LEGION_ISSUE: "ACME-1",
    LEGION_GH_PATH: "/opt/legion/bin/gh",
    LEGION_STATE_DIR: "/legion/scratch/state",
    LEGION_TEST_PG_DSN: "postgres://role@127.0.0.1:5432/role",
    PI_PROFILE: "legion",
    PI_CODING_AGENT_DIR: "/home/role/.omp/profiles/legion/agent",
    PI_CONFIG_FILES: "/legion/role/overlay.yml",
    PI_SESSION_ID: "stand-in-session",
    OMP_PROFILE: "legion",
    OMP_SESSION_STORAGE: "sql",
    OMP_SESSION_SQL_DSN_FILE: "/legion/role/session-dsn",
    OMPCODE: "1",
    ENVOY_URL: "https://envoy.internal.example",
    ENVOY_TOKEN_FILE: "/legion/role/envoy-token",
    DISPATCH_URL: "https://dispatch.internal.example",
    DISPATCH_TOKEN_FILE: "/legion/role/dispatch-token",
    NATS_AUTH: "broker",
    GH_CONFIG_DIR: "/legion/role/gh",
    GH_TOKEN: "",
    GH_HOST: "",
    GIT_CONFIG_COUNT: "1",
    GIT_CONFIG_KEY_0: "credential.https://github.com.helper",
    GIT_CONFIG_VALUE_0: "!legion git-credential",
  };
  const kept: Record<string, string> = {
    LEGION_E2E_MODEL_ROUTE: "key-file",
    LEGION_E2E_PROOF_HUMAN_SECRET: "PROOF_HUMAN_PROFILE",
    LEGION_OMP_PATH: "/opt/omp/bin/omp",
    AGENT_SECRETS_URL: "https://secrets.internal.example",
    AGENT_SECRETS_KEY_DIR: "/legion/role/agent-secrets",
    HOME: "/home/role",
    TMPDIR: dir,
    XDG_CACHE_HOME: "/legion/scratch/cache",
    MISE_DATA_DIR: "/legion/scratch/mise",
    HTTPS_PROXY: "http://proxy.internal.example:3128",
    GOCACHE: "/legion/scratch/cache/go-build",
    BUN_INSTALL_CACHE_DIR: "/legion/scratch/cache/bun",
    GH_PROMPT_DISABLED: "1",
    GIT_AUTHOR_NAME: "stand-in",
  };
  const scrub = `drop_role_environment
fact dropped "\${role_environment_dropped[*]}"
left=$(compgen -e)
fact left "\${left//$'\\n'/ }"
fact home "$HOME"
fact tmpdir "$TMPDIR"
fact path "$PATH"`;

  test(
    "with LEGION_ROLE set, as in a Legion issue pod: the role's own variables are gone, named, and the run's inputs, the broker's client, HOME, PATH and TMPDIR stay",
    () => {
      const r = run(scrub, [hostBin], { ...role, ...kept });
      expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
      expect(r.code).toBe(0);
      expect((r.facts.get("dropped") ?? "").split(" ").sort()).toEqual(Object.keys(role).sort());
      const left = (r.facts.get("left") ?? "").split(" ");
      for (const name of Object.keys(role)) expect(left).not.toContain(name);
      for (const name of [...Object.keys(kept), "PATH"]) expect(left).toContain(name);
      expect(r.facts.get("home")).toBe(kept.HOME);
      expect(r.facts.get("tmpdir")).toBe(dir);
      expect(r.facts.get("path")).toBe(hostBin);
    },
    slow
  );

  test(
    "with LEGION_ROLE unset, as in an operator's own session: the session's Oh My Pi and NATS variables are gone, named, and its Envoy, Dispatch, Legion and GitHub variables stay",
    () => {
      const session = Object.fromEntries(
        Object.entries(role).filter(([name]) => /^(PI_|OMP_|OMPCODE$|NATS_)/.test(name))
      );
      const own = Object.fromEntries(
        Object.entries(role).filter(
          ([name]) => !/^(PI_|OMP_|OMPCODE$|NATS_|LEGION_ROLE$)/.test(name)
        )
      );
      const r = run(scrub, [hostBin], { ...own, ...session, ...kept });
      expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
      expect(r.code).toBe(0);
      expect((r.facts.get("dropped") ?? "").split(" ").sort()).toEqual(Object.keys(session).sort());
      const left = (r.facts.get("left") ?? "").split(" ");
      for (const name of Object.keys(session)) expect(left).not.toContain(name);
      for (const name of [...Object.keys(own), ...Object.keys(kept), "PATH"])
        expect(left).toContain(name);
    },
    slow
  );
});

host.describe("the driver's gh as the proof human (route_proof_human_gh)", () => {
  const profileName = "PROOF_HUMAN_PROFILE";
  const viewer = `fact login "$(GH_REPO="$repo" timeout 10 gh api graphql -f query='{viewer{login}}' --jq .data.viewer.login)"`;
  const viewerArgs = [
    "api",
    "graphql",
    "-f",
    "query={viewer{login}}",
    "--jq",
    ".data.viewer.login",
  ];
  const podPath = [wrapperBin, nativeGhBin, agentSecretsBin, hostBin];
  const route = `fact path_before "$PATH"
route_proof_human_gh
fact proof_human_bin "$proof_human_bin"
fact path "$PATH"
fact rig_path "$rig_path"`;

  test(
    "with LEGION_E2E_PROOF_HUMAN_SECRET set, in a role's process: the driver's gh runs the real gh under agent-secrets with the profile's placeholder and a private config, and no service is given its directory",
    () => {
      const r = run(`drop_role_environment\n${route}\n${viewer}\n${services}`, podPath, {
        LEGION_E2E_PROOF_HUMAN_SECRET: profileName,
        LEGION_ROLE: "implementer",
        LEGION_ISSUE: "ACME-1",
      });
      expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
      expect(r.code).toBe(0);
      const work = join(r.run, "work");
      const bin = join(work, "proof-human", "bin");
      const config = join(work, "proof-human", "gh-config");
      const before = r.facts.get("path_before") ?? "";
      expect(before).toBe(podPath.join(":"));
      expect(r.facts.get("proof_human_bin")).toBe(bin);
      expect(r.facts.get("path")).toBe(`${bin}:${before}`);
      expect(r.facts.get("rig_path")).toBe(before);
      for (const made of [join(work, "proof-human"), bin, config, join(bin, "gh")]) {
        expect(statSync(made).mode & 0o777).toBe(0o700);
      }
      const argv = records(r, "agent-secrets");
      expect(argv.slice(0, 5)).toEqual([
        profileName,
        "--target",
        "sjawhar/legion-smoke",
        "--ttl",
        "2h",
      ]);
      expect(argv[5]).toBe("--reason");
      const reason = argv[6] ?? "";
      expect(reason).toStartWith("ACME-1: ");
      for (const named of [
        "Claude Code test deployment",
        "sjawhar-agent[bot]",
        "sjawhar/legion-smoke",
      ]) {
        expect(reason).toContain(named);
      }
      expect(argv[7]).toBe("--");
      expect(argv.slice(-viewerArgs.length)).toEqual(viewerArgs);
      expect(records(r, "gh-wrapper")).toEqual([]);
      expect(records(r, "gh")).toEqual([
        `${viewerArgs.slice(1).join(" ")}\tplaceholder:${profileName}\t${config}`,
      ]);
      expect(r.facts.get("login")).toBe("the real gh's viewer");
      const said = r.out.split("\n").filter((line) => line.startsWith("note: "));
      expect(said).toHaveLength(1);
      for (const named of [
        `broker proxy profile ${profileName}`,
        "narrowed to sjawhar/legion-smoke",
        `the real gh ${realpathSync(join(nativeGhBin, "gh"))}`,
      ]) {
        expect(said[0]).toContain(named);
      }
      expect(r.facts.get("daemon_path")).toBe(`${work}/state/bin:${work}/realbin:${before}`);
      expect(r.facts.get("listener_path")).toBe(before);
      expect(r.facts.get("dispatch_path")).toBe(before);
      expect(r.facts.get("dispatch_parent_status_projects")).toBe("fixture-project");
      expect(r.facts.has("daemon_parent_status_projects")).toBe(false);
      expect(r.facts.has("listener_parent_status_projects")).toBe(false);
      for (const service of ["daemon", "listener", "dispatch"]) {
        expect((r.facts.get(`${service}_path`) ?? "").split(":")).not.toContain(bin);
      }
    },
    slow
  );

  test(
    "a LEGION_E2E_PROOF_HUMAN_SECRET that is no profile name is refused, its value never printed, before anything is written",
    () => {
      const refused = [
        "has-dash",
        "two words",
        "quote'd",
        "dollar$sign",
        "9LEADING",
        `A${"_".repeat(64)}`,
        "LINE\nBREAK",
      ];
      for (const name of refused) {
        const r = run(route, podPath, { LEGION_E2E_PROOF_HUMAN_SECRET: name });
        expect(r.code).toBe(1);
        expect(r.err.split("\n").find((line) => line.startsWith("fail: "))).toContain(
          "LEGION_E2E_PROOF_HUMAN_SECRET is no broker proxy profile name (its value is not printed)"
        );
        expect(`${r.out}${r.err}`).not.toContain(name);
        expect(existsSync(join(r.run, "work", "proof-human"))).toBe(false);
        expect(records(r, "agent-secrets")).toEqual([]);
      }
      const r = run(route, podPath, { LEGION_E2E_PROOF_HUMAN_SECRET: `A${"_".repeat(63)}` });
      expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
      expect(r.code).toBe(0);
      expect(r.facts.get("proof_human_bin")).toBe(join(r.run, "work", "proof-human", "bin"));
    },
    slow
  );
});

host.describe("the run's GitHub credential restrictions (read_role_apps, write_role_apps)", () => {
  const proxyPath = [airlockBin, hostBin];
  const route = `read_role_apps
write_role_apps
fact github_route "$github_route"
fact implement_default "$default_implement_app_id"
fact review_default "$default_review_app_id"`;
  const withApps = `. "$root/scripts/e2e/lib/github-apps.sh"\n${route}`;
  const configInputs = `project=CC1 port_daemon=1 state=$work/state pin=0 port_listener=2 nats_host=${natsHost} port_nats=3 port_dispatch=4
pg_url=postgres://stand-in@127.0.0.1:5 model_base_url=\${MODEL_BASE_URL-}`;
  const writeConfig = `${configInputs}\nwrite_legion_config`;
  const smoke = "sjawhar/legion-smoke";

  test(
    "on the proxy route, the block names the implement App alone with one_app_for_both_roles, and its token_command, run as the daemon runs it, prints a release for the smoke repository's owner whose token is the placeholder of an agent-secrets run narrowed to that repository, of GITHUB_WRITE or, read-only, GITHUB_READ, that ends before any grant the broker can hand that run back, and no installation for another account",
    () => {
      const r = run(`${withApps}\n${writeConfig}`, proxyPath);
      expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
      expect(r.code).toBe(0);
      expect(legionYaml(r).github_apps).toMatchObject({ one_app_for_both_roles: true });
      expect(Object.keys(legionYaml(r).github_apps ?? {}).sort()).toEqual([
        "implement",
        "one_app_for_both_roles",
      ]);
      let mints = 0;
      const role = "implement";
      const command = String(roleApp(r, role).token_command);
      const field = `github_apps.${role}.token_command`;
      const mint = (owner: string, readOnly: string, clock: number) => {
        const kept = join(r.run, `mint-${++mints}`);
        mkdirSync(kept);
        const result = Bun.spawnSync([tool("sh"), "-c", command], {
          env: {
            PATH: [clockBin, airlockBin, hostBin].join(":"),
            RECORDS: kept,
            CLOCK: String(clock),
            LEGION_GITHUB_OWNER: owner,
            LEGION_GITHUB_READ_ONLY: readOnly,
          },
          stdin: "ignore",
          stdout: "pipe",
          stderr: "pipe",
        });
        return {
          code: result.exitCode,
          out: result.stdout.toString(),
          err: result.stderr.toString(),
          runs: airlockRuns(join(kept, "airlock")),
        };
      };
      const first = Math.floor(Date.now() / 1_800_000 / 4) * 4;
      const cases: [string, string, string][] = [
        ["sjawhar", "", "GITHUB_WRITE"],
        ["sjawhar", "1", "GITHUB_READ"],
        ["", "", "GITHUB_WRITE"],
      ];
      for (const [owner, readOnly, profile] of cases) {
        const lifetimes: number[] = [];
        for (let half = first; half <= first + 4; half++) {
          for (const clock of [half * 1800, half * 1800 + 1799]) {
            const minted = mint(owner, readOnly, clock);
            expect(minted.err).toBe("");
            expect(minted.code).toBe(0);
            expect(minted.runs).toHaveLength(1);
            const argv = minted.runs[0]?.argv ?? [];
            expect(argv.slice(0, 4)).toEqual([profile, "--target", smoke, "--ttl"]);
            const lifetime = ttlSeconds(argv[4] ?? "");
            if (clock === half * 1800) lifetimes.push(lifetime);
            expect(lifetime).toBe(lifetimes[lifetimes.length - 1] ?? Number.NaN);
            expect(firstInstallationToken(minted.out, field, new Date(clock * 1000))).toBe(
              placeholder(profile)
            );
            const release = JSON.parse(minted.out) as {
              installations: Record<string, { installation_id: unknown; expires_at: string }>;
            };
            expect(Object.keys(release.installations)).toEqual(["sjawhar"]);
            const installation = release.installations.sjawhar;
            const id = installation?.installation_id;
            expect(typeof id === "number" && Number.isInteger(id) && id > 0).toBe(true);
            const expires = Date.parse(installation?.expires_at ?? "") / 1000;
            expect(expires).toBeLessThanOrEqual(half * 1800 + lifetime - 60);
            expect(expires - clock).toBeGreaterThan(20 * 60);
          }
        }
        expect(new Set(lifetimes.slice(0, 4)).size).toBe(4);
        expect(lifetimes).not.toContain(3600);
        expect(lifetimes[4]).toBe(lifetimes[0] ?? Number.NaN);
        expect(first * 1800 + 1799 + (lifetimes[0] ?? Number.NaN)).toBeLessThan((first + 4) * 1800);
      }
      const other = mint("another-owner", "", first * 1800);
      expect(other.code).toBe(0);
      expect(JSON.parse(other.out)).toEqual({ installations: {} });
      expect(other.runs).toEqual([]);
    },
    slow
  );

  test(
    "on the proxy route, start_daemon runs the daemon inside an agent-secrets GITHUB_WRITE run narrowed to the smoke repository whose lifetime, one of eight just under six hours by the hour, is asked by no run of the seven hours before or after, and writes the grant its bundle's directory names",
    () => {
      const daemonRun = `${withApps}
${configInputs}
state=$work/state realbin=$work/realbin omp_home=$work/omp-home profile=stand-in daemon_pid= app_key_unsets=()
keep_port() { :; }
write_legion_config() { :; }
await_start() { :; }
start_kept() { shift 4; "$@"; }
printf '#!/bin/sh\\nexit 0\\n' >"$work/legion"
chmod +x "$work/legion"
start_daemon
fact grant "$(cat "$work/airlock-grant")"`;
      const first = Math.floor(Date.now() / 3_600_000 / 8) * 8;
      const lifetimes: number[] = [];
      for (let hour = first; hour <= first + 8; hour++) {
        const asked: number[] = [];
        for (const clock of [hour * 3600, hour * 3600 + 3599]) {
          const r = run(daemonRun, [clockBin, airlockBin, hostBin], { CLOCK: String(clock) });
          expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
          expect(r.code).toBe(0);
          const runs = airlockRuns(join(r.run, "records", "airlock")).filter((each) =>
            each.argv.includes("start")
          );
          expect(runs).toHaveLength(1);
          const argv = runs[0]?.argv ?? [];
          expect(argv.slice(0, 4)).toEqual(["GITHUB_WRITE", "--target", smoke, "--ttl"]);
          asked.push(ttlSeconds(argv[4] ?? ""));
          expect(r.facts.get("grant")).toBe(runs[0]?.grant ?? "");
        }
        expect(asked[1]).toBe(asked[0] ?? Number.NaN);
        lifetimes.push(asked[0] ?? Number.NaN);
      }
      expect(new Set(lifetimes.slice(0, 8)).size).toBe(8);
      expect(lifetimes[8]).toBe(lifetimes[0] ?? Number.NaN);
      for (const lifetime of lifetimes) {
        expect(lifetime).toBeLessThan(21_600);
        expect(lifetime).toBeGreaterThan(5 * 3600 + 3540);
        expect([3540, 3541, 3542, 3543, 3600, 7200]).not.toContain(lifetime);
      }
      expect(first * 3600 + 3599 + (lifetimes[0] ?? Number.NaN)).toBeLessThan((first + 8) * 3600);
    },
    slow
  );

  test(
    "with no review App key command, an input only the key route reads is refused by name, its value unprinted, before a block is written",
    () => {
      const inputs: [string, string][] = [
        ["LEGION_E2E_REVIEW_APP_ID", "918273645"],
        ["LEGION_E2E_IMPLEMENT_APP_SECRET", "STAND_IN_KEY_ROUTE_SECRET"],
        ["LEGION_E2E_REVIEW_APP_SECRET", "STAND_IN_RETIRED_SECRET"],
      ];
      for (const [name, value] of inputs) {
        const r = run(withApps, proxyPath, { [name]: value });
        expect(r.code).toBe(1);
        expect(r.err.split("\n").find((line) => line.startsWith("fail: "))).toContain(
          `${name} is set, and with no LEGION_E2E_REVIEW_APP_KEY_COMMAND the run takes the proxy route`
        );
        expect(`${r.out}${r.err}`).not.toContain(value);
        expect(existsSync(join(r.run, "work", "github-apps.yaml"))).toBe(false);
      }
    },
    slow
  );
});
