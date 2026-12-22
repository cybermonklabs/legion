import { beforeAll, expect, test } from "bun:test";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { hostGate, hostTool, hostToolsBin } from "@legion/test-fixtures/host-tools";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { firstInstallationToken } from "./app-logins";
import { ownGroup } from "./own-group";
import { rowWaitMarginMs, rowWaits } from "./row-waits";
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptAssignments,
  scriptFunctions,
  shellQuote,
} from "./script-functions";

// Credential isolation, PostgreSQL image selection and the Bun the run starts in
// claude-backend-tmux.sh, using the script's functions and those of lib/tmux-deployment.sh and
// lib/rig-services.sh, under the script's shell settings and lib/rig.sh. Stand-ins record calls
// without reaching an outside service.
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
// The globals those functions read and set, as the script assigns them before any of them runs:
// role_issue is read from LEGION_ISSUE before drop_role_environment runs. The readiness wait
// comes from lib/rig-services.sh and the broker reason's proof_human_login comes from lib/workflow.sh.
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

// A fixture address for the service URLs; no service listens there.
const natsHost = "127.9.9.9";

// The host programs used by the script's functions, lib/rig.sh and the stand-ins.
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
// Separate PATH directories keep the driver's proof-human client apart from its services.
const hostBin = join(dir, "host");
const dockerBin = join(dir, "docker-bin");
const wrapperBin = join(dir, "wrapper-bin");
const agentSecretsBin = join(dir, "agent-secrets-bin");
const nativeGhBin = join(dir, "native-gh-bin");
const airlockBin = join(dir, "airlock-bin");
// The daemon's clock as the token command reads it, `date +%s`: the epoch second in CLOCK.
const clockBin = join(dir, "clock-bin");
// The proxy address the airlock's agent-secrets gives the command it runs. Nothing listens there.
const airlockProxy = "http://airlock.internal.example:3128";
/** The placeholder the airlock's agent-secrets puts in the variable of PROFILE. */
const placeholder = (profile: string) => `agent-secrets-placeholder-${profile}`;

const slow = 60_000;
const waits = rowWaits(slow);

function standIn(path: string, body: string) {
  writeFileSync(path, `#!/bin/sh\n${body}\n`, { mode: 0o755 });
}

// Nothing below is read by a run that will not happen, so a host that skips builds none of it; and
// it is built in a hook below the one the reservation registered, so a run that selects no row of
// this file builds none of it either.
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
  // The pod's wrapper hands each call to `legion gh`; this one records it.
  standIn(join(wrapperBin, "gh"), `printf '%s\\n' "$*" >>"$RECORDS/gh-wrapper"`);
  // agent-secrets records its arguments, one a line, puts a placeholder in the variable its first
  // argument names, as the real client does for a proxy profile, and runs the command after `--`.
  standIn(
    join(agentSecretsBin, "agent-secrets"),
    `printf '%s\\n' "$@" >>"$RECORDS/agent-secrets"
name=$1
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
shift
export "$name=placeholder:$name"
exec "$@"`
  );
  // The gh that says how it was called is a copy of env, a program itself as first_native requires,
  // so it runs its first argument, the stand-in api beside it, with the rest: api records those
  // arguments, GH_TOKEN and GH_CONFIG_DIR as it got them, and answers as the viewer.
  copyFileSync(tool("env"), join(nativeGhBin, "gh"));
  standIn(
    join(nativeGhBin, "api"),
    `printf '%s\\t%s\\t%s\\n' "$*" "\${GH_TOKEN-<unset>}" "\${GH_CONFIG_DIR-<unset>}" >>"$RECORDS/gh"
echo "the real gh's viewer"`
  );
  // The airlock's agent-secrets records, one JSON line a run, its arguments and what it gives the
  // command after `--`: the placeholder `agent-secrets-placeholder-<profile>` in the variable of the
  // profile its first argument names, the proxy's address in HTTPS_PROXY, and in GIT_SSL_CAINFO a
  // certificate bundle of the run's own, a file it writes in a directory named, as the real
  // client names it, for the run's grant and a hash (`<grant id>.<hash>`), the grant an id of the
  // run's pid that holds a dot, so only a cut at the name's last dot gives it whole; then it runs
  // that command, by exec, as the real client does. Its arguments reach jq NUL-delimited on stdin,
  // since jq reads an argument after `--args` that begins with `-` as an option of its own.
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
  // Each `fact NAME VALUE` the row printed.
  facts: Map<string, string>;
  // The run's own directory: its work directory is work/ and its stand-ins' records records/.
  run: string;
}

// Run BODY after lib/rig.sh and the script's globals and functions, with a work directory and
// credential-client records of its own. `fact NAME VALUE` prints what the row reads back.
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
  // Keep the script's shell and its children in a process group of their own.
  const result = Bun.spawnSync(ownGroup([tool("bash"), "-c", `${prelude}\n${body}`]), {
    env: {
      PATH: path.join(":"),
      SCRATCH: dir,
      ...vars,
    },
    stdout: "pipe",
    stderr: "pipe",
    // A wait the row's deadline does not bound (await_start's own limit) ends with the row.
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

// records(r, name) is each call the stand-in NAME recorded in the run, one a line; none when it was
// never called.
function records(r: Run, name: string): string[] {
  const file = join(r.run, "records", name);
  return existsSync(file) ? readFileSync(file, "utf8").trimEnd().split("\n") : [];
}

// One run of the airlock's agent-secrets: its arguments, the grant its bundle's directory names,
// and what it gave the command it ran.
interface AirlockRun {
  argv: string[];
  grant: string;
  env: Record<string, string>;
}
// airlockRuns(file) is each run the airlock's agent-secrets recorded in FILE, in order; none when it
// never ran.
function airlockRuns(file: string): AirlockRun[] {
  if (!existsSync(file)) return [];
  return readFileSync(file, "utf8")
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line) as AirlockRun);
}
// ttlSeconds(ttl) is a --ttl of agent-secrets in seconds: whole hours, minutes and seconds, as Go
// writes a duration.
function ttlSeconds(ttl: string): number {
  const parts = /^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?$/.exec(ttl);
  expect(parts !== null && ttl !== "").toBe(true);
  const [, h = "0", m = "0", s = "0"] = parts ?? [];
  return Number(h) * 3600 + Number(m) * 60 + Number(s);
}

// The parts of the legion.yaml a row's write_legion_config wrote that the route's rows read.
interface LegionYaml {
  github_apps?: Record<string, unknown>;
}
function legionYaml(r: Run): LegionYaml {
  return Bun.YAML.parse(readFileSync(join(r.run, "work", "legion.yaml"), "utf8")) as LegionYaml;
}
// roleApp(r, role) is github_apps' entry of ROLE in the run's legion.yaml.
function roleApp(r: Run, role: string): Record<string, unknown> {
  return (legionYaml(r).github_apps?.[role] ?? {}) as Record<string, unknown>;
}

// The PATH the run's three long-lived services are given: start_daemon's daemon, start_listener's
// listener and start_dispatch's Dispatch, each started by a stand-in of lib/rig.sh's start_kept or
// start_held that reads the command it is handed and starts nothing. A
// service's PATH is the last PATH= its command sets, its env's, or with none the driver's own, which
// it would inherit; each prints as the fact <service>_path. state is the run's state directory,
// whose bin/ is the launcher directory that leads the daemon's PATH (lib/rig.sh's legion_path).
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
  // A role's own variables, as a Legion issue pod hands them to every process it starts: its Oh My
  // Pi session and profile, its Envoy, Dispatch and NATS, its GitHub routing and its Legion role.
  // Every value is a stand-in.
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
  // What stays: the run's own inputs, the secrets broker's client, the home, the temporary, mise and
  // cache directories, the proxy, and the GitHub and git names that route nothing.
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
  // A broker proxy profile's name of the rows' own, never a deployment's.
  const profileName = "PROOF_HUMAN_PROFILE";
  // The driver's viewer query, as require_proof_human asks it, under timeout, and its arguments.
  const viewer = `fact login "$(GH_REPO="$repo" timeout 10 gh api graphql -f query='{viewer{login}}' --jq .data.viewer.login)"`;
  const viewerArgs = [
    "api",
    "graphql",
    "-f",
    "query={viewer{login}}",
    "--jq",
    ".data.viewer.login",
  ];
  // A pod's PATH, the wrapper gh first, as /opt/legion/bin leads it, and the real gh after it.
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
      // The gh is a 0700 file in a 0700 directory under the work directory, first on the driver's
      // PATH, with its 0700 config directory beside it.
      expect(r.facts.get("proof_human_bin")).toBe(bin);
      expect(r.facts.get("path")).toBe(`${bin}:${before}`);
      expect(r.facts.get("rig_path")).toBe(before);
      for (const made of [join(work, "proof-human"), bin, config, join(bin, "gh")]) {
        expect(statSync(made).mode & 0o777).toBe(0o700);
      }
      // agent-secrets got the profile, narrowed to the smoke repository for two hours, with a reason
      // naming the issue the role ran for (read before LEGION_ISSUE was dropped), the Claude Code
      // test deployment, its proof human and the repository, and ran the driver's arguments.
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
      // The real gh, past the pod's wrapper, got them with GH_TOKEN the placeholder agent-secrets
      // set and the private config, and its answer reached the driver.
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
      // The daemon, the listener and Dispatch are given the PATH from before, the daemon's behind
      // its launcher directory and its real binaries, so none of them, and no pane of the daemon's,
      // finds that gh.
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
      // The longest name it takes is 64 characters.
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
  // Use the script's GitHub App defaults and route helpers.
  const route = `read_role_apps
write_role_apps
fact github_route "$github_route"
fact implement_default "$default_implement_app_id"
fact review_default "$default_review_app_id"`;
  const withApps = `. "$root/scripts/e2e/lib/github-apps.sh"\n${route}`;
  // Other inputs needed to write the credential-bearing configuration.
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
      // The review role is left out, and the daemon's setting gives it the implement App
      // (internal/config, readGitHubApps).
      expect(legionYaml(r).github_apps).toMatchObject({ one_app_for_both_roles: true });
      expect(Object.keys(legionYaml(r).github_apps ?? {}).sort()).toEqual([
        "implement",
        "one_app_for_both_roles",
      ]);
      let mints = 0;
      const role = "implement";
      const command = String(roleApp(r, role).token_command);
      const field = `github_apps.${role}.token_command`;
      // The daemon's run of a token command (internal/appauth, runTokenCommand): `sh -c`, stdin
      // closed, with LEGION_GITHUB_OWNER the owner it mints for (empty for every installation) and
      // LEGION_GITHUB_READ_ONLY 1 for a read-only token and empty otherwise, at the epoch second
      // CLOCK.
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
      // The broker hands a run back the session's live grant of the same profile, target and
      // lifetime, with that grant's own end. Five half hours in a row, at the first and last second
      // of each, the first of them a multiple of four.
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
            // One nested run of the profile, narrowed to the smoke repository.
            expect(minted.runs).toHaveLength(1);
            const argv = minted.runs[0]?.argv ?? [];
            expect(argv.slice(0, 4)).toEqual([profile, "--target", smoke, "--ttl"]);
            const lifetime = ttlSeconds(argv[4] ?? "");
            if (clock === half * 1800) lifetimes.push(lifetime);
            // The whole half hour asks one lifetime, so it is handed one grant.
            expect(lifetime).toBe(lifetimes[lifetimes.length - 1] ?? Number.NaN);
            // The release parses as the daemon reads one: its token is the run's placeholder.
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
            // A grant this run can be handed was made in this half hour with this lifetime, so the
            // lease ends a minute or more before the earliest such grant does...
            expect(expires).toBeLessThanOrEqual(half * 1800 + lifetime - 60);
            // ...and over 20 minutes after the clock, so the daemon keeps it (internal/appauth,
            // refreshWindow) rather than run the command at each use.
            expect(expires - clock).toBeGreaterThan(20 * 60);
          }
        }
        // Four half hours ask four lifetimes, none of them the hour the lib's other proxy runs ask,
        // and the fifth asks the first's again only once every grant of the first has ended.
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
      // start_kept runs the daemon's command as given, after its name, its keeper, its descriptor's
      // variable and `--`; the daemon is a stand-in that exits at once.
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
        // The first and the last second of the hour ask one lifetime.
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
          // The grant id is the bundle directory's name up to its last dot.
          expect(r.facts.get("grant")).toBe(runs[0]?.grant ?? "");
        }
        expect(asked[1]).toBe(asked[0] ?? Number.NaN);
        lifetimes.push(asked[0] ?? Number.NaN);
      }
      // Eight hours ask eight lifetimes under six hours, the ninth the first's again once every
      // grant of the first hour has ended, and none is one the lib's other proxy runs ask: the
      // token command's 3540 to 3543 s, the proof of the Apps' hour and the proof human's two.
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

// lib/rig.sh's pinned_bun, which the run asks once, before the first Bun it starts, for the binary
// the first `bun` on PATH runs: it answers only for the release .bun-version pins, and refuses any
// other first `bun` by name. Each row's stand-in `bun` is alone in a directory first on its PATH.
host.describe("the Bun the run starts (pinned_bun)", () => {
  const pin = readFileSync(join(root, ".bun-version"), "utf8").trim();
  const reason = "the row runs on it";
  // An assignment, so the run ends where pinned_bun fails (set -e), as the script's own does.
  const call = `bun=$(pinned_bun ${shellQuote(reason)})\nfact bun "$bun"`;
  const standInDirectory = temporaryDirectories("claude-backend-choices-bun");
  /** A directory of a row's own holding only a `bun` that runs BODY, and that `bun`'s path. */
  function bunStandIn(body: string): { bin: string; bun: string } {
    const bin = standInDirectory();
    standIn(join(bin, "bun"), body);
    return { bin, bun: join(bin, "bun") };
  }
  /** Every host program of the run but bun. */
  const noBun = hostToolsBin(
    "claude-backend-choices-no-bun",
    Object.fromEntries([...found].filter(([name]) => name !== "bun"))
  );
  /** The scratch files for bun's stderr that pinned_bun left in the run's work directory. */
  const stderrLeft = (r: Run) =>
    readdirSync(join(r.run, "work")).filter((name) => name.startsWith("bun-stderr."));

  test(
    "prints the binary the pinned bun first on PATH runs, and keeps no scratch file",
    () => {
      const r = run(call, [hostBin]);
      expect({ code: r.code, err: r.err }).toEqual({ code: 0, err: "" });
      expect(r.facts.get("bun")).toBe(realpathSync(tool("bun")));
      expect(stderrLeft(r)).toEqual([]);
    },
    slow
  );

  test(
    "refuses another release, naming what the caller runs on the pinned one and the bun it found",
    () => {
      const { bin, bun } = bunStandIn(`printf '0.0.1\\n%s\\n' "$0"`);
      const r = run(call, [bin, hostBin]);
      expect(r.code).toBe(1);
      expect(r.facts.has("bun")).toBe(false);
      expect(r.err).toContain(
        `fail: refusing to run under Bun 0.0.1: ${root}/.bun-version pins ${pin}, and ${reason}. Put the pinned Bun first on PATH (${bun} is the one found)\n`
      );
    },
    slow
  );

  test(
    "refuses a bun that cannot run with that run's own stderr, and keeps no scratch file",
    () => {
      const { bin, bun } = bunStandIn("echo 'No version is set for shim: bun' >&2; exit 1");
      const r = run(call, [bin, hostBin]);
      expect(r.code).toBe(1);
      expect(r.err).toContain(
        `fail: the bun first on PATH (${bun}) could not run to name its release and the binary it runs: No version is set for shim: bun\n`
      );
      expect(stderrLeft(r)).toEqual([]);
    },
    slow
  );

  test(
    "refuses a binary that is no absolute executable",
    () => {
      for (const named of ["relative/bun", join(dir, "no-such-bun")]) {
        const { bin, bun } = bunStandIn(`printf '%s\\n%s\\n' ${pin} ${shellQuote(named)}`);
        const r = run(call, [bin, hostBin]);
        expect({ named, code: r.code }).toEqual({ named, code: 1 });
        expect(r.err).toContain(
          `fail: the bun first on PATH (${bun}) named ${named} as the binary it runs, which is no absolute executable\n`
        );
      }
    },
    slow
  );

  test(
    "refuses a PATH with no bun, naming the pinned release, and a checkout with no .bun-version",
    () => {
      const none = run(`pinned_bun ${shellQuote(reason)}`, [noBun]);
      expect(none.code).toBe(1);
      expect(none.err).toContain(
        `fail: no bun on PATH: put the Bun ${root}/.bun-version pins, ${pin}, first on PATH\n`
      );
      const unpinned = run(`root=$run/unpinned\nmkdir "$root"\npinned_bun ${shellQuote(reason)}`, [
        hostBin,
      ]);
      expect(unpinned.code).toBe(1);
      expect(unpinned.err).toContain(
        `fail: ${unpinned.run}/unpinned holds no .bun-version, which names the Bun release to run on\n`
      );
    },
    slow
  );
});
