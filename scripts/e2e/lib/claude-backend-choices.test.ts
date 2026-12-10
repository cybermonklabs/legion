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
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { firstInstallationToken } from "./app-logins";
import { ownGroup } from "./own-group";
import { rowWaitMarginMs } from "./row-waits";
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptAssignments,
  scriptFunctions,
} from "./script-functions";

// Credential and trust boundaries of claude-backend-tmux.sh: mise's untrusted-config refusal,
// removal of a Legion role's environment, separation of the driver's proof-human gh from every
// service, and the Postgres password's private env file rather than Docker arguments. The GitHub
// route's rows check the roles' credentials, repository scope and TLS trust on the proxy route,
// and their separation from the key route.
// Each row runs the script's own functions, taken by name, under its `set -Eeuo pipefail` with
// lib/rig.sh sourced first. A route's row sources lib/github-apps.sh, or lib/workflow.sh, which
// sources it, as the script does. PATH holds the host's real programs and this file's stand-ins
// for gh, mise, agent-secrets, bun, Docker and the daemon; each records how it was called.
const script = join(import.meta.dir, "..", "claude-backend-tmux.sh");
const rig = join(import.meta.dir, "rig.sh");
const workflow = join(import.meta.dir, "workflow.sh");
const root = join(import.meta.dir, "..", "..", "..");
const fn = scriptFunctions(script);
const assignment = scriptAssignments(script);
const functions = [
  "drop_role_environment",
  "single_quoted",
  "route_proof_human_gh",
  "write_legion_config",
  "start_listener",
  "start_dispatch",
  "start_daemon",
  "read_role_apps",
  "write_role_apps",
]
  .map(fn)
  .join("\n");
// The globals those functions read and set, as the script assigns them before any of them runs:
// repo among them, which a comment of legion.yaml names, and role_issue, read from LEGION_ISSUE
// before drop_role_environment runs; and lib/workflow.sh's proof_human_login, which the proof
// human's broker reason names.
const globals = [
  ...["repo", "role_issue", "rig_path", "proof_human_bin", "github_route", "airlock_bundle"].map(
    assignment
  ),
  scriptAssignments(workflow)("proof_human_login"),
].join("\n");

// The host's real programs a row's PATH holds: the harness's, lib/rig.sh's, the functions' and the
// stand-ins'. perl starts each row in a process group of its own (ownGroup). The GitHub route's rows
// add the programs lib/github-apps.sh's key mint and the proxy route's token command run. A host
// without one of them skips every row outside CI, naming it, and fails each under GITHUB_ACTIONS
// (hostGate).
const tools = [
  "bash",
  "sh",
  "perl",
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
];
const found = new Map(tools.map((name) => [name, hostTool(name)] as const));
const host = hostGate({ programs: tools });
function tool(name: string): string {
  const path = found.get(name) ?? null;
  if (path === null) throw new Error(`${name} is not on PATH`);
  return path;
}

const dir = temporaryDirectory("claude-backend-choices-test");
// Each PATH directory a row puts together: the host's programs, the stand-ins every row has, and
// a gh that is a wrapper script, as a Legion issue pod's /opt/legion/bin/gh is, and a gh that is the
// program itself (a copy of sleep), each in a directory of its own. The proof human's rows add
// agent-secrets and a gh that is the program itself and records how it was called (nativeGhBin),
// and a gh that is the program itself in a directory whose path
// holds a single quote. The GitHub route's rows add the airlock's agent-secrets (airlockBin) and a
// bun that stands in for lib/app-logins.ts (proofBunBin).
const hostBin = join(dir, "host");
const standIns = join(dir, "stand-ins");
const wrapperBin = join(dir, "wrapper-bin");
const realBin = join(dir, "real-bin");
const agentSecretsBin = join(dir, "agent-secrets-bin");
const nativeGhBin = join(dir, "native-gh-bin");
const quoteGhBin = join(dir, "quote'gh-bin");
const airlockBin = join(dir, "airlock-bin");
const proofBunBin = join(dir, "proof-bun-bin");
// The daemon a route's row starts in place of the run's legion, which records how it was started.
const standInDaemon = join(dir, "stand-in-daemon");
// The proxy address the airlock's agent-secrets gives the command it runs. Nothing listens there.
const airlockProxy = "http://airlock.internal.example:3128";
/** The placeholder the airlock's agent-secrets puts in the variable of PROFILE. */
const placeholder = (profile: string) => `agent-secrets-placeholder-${profile}`;

const slow = 60_000;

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
    standIns,
    wrapperBin,
    realBin,
    agentSecretsBin,
    nativeGhBin,
    quoteGhBin,
    airlockBin,
    proofBunBin,
  ]) {
    mkdirSync(made);
  }
  for (const [name, path] of found) {
    if (path !== null) symlinkSync(path, join(hostBin, name));
  }
  copyFileSync(tool("sleep"), join(realBin, "gh"));
  // The pod's wrapper hands each call to `legion gh`; this one records it.
  standIn(join(wrapperBin, "gh"), `printf '%s\\n' "$*" >>"$RECORDS/gh-wrapper"`);
  // mise which refuses the untrusted configuration in STAND_IN_MISE_FAILS.
  standIn(
    join(standIns, "mise"),
    `printf '%s\\n' "$*" >>"$RECORDS/mise"
case $1 in
which) echo "$STAND_IN_MISE_FAILS" >&2; exit 1 ;;
esac
exit 2`
  );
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
  copyFileSync(tool("sleep"), join(quoteGhBin, "gh"));
  // The airlock's agent-secrets records, one JSON line a run, its arguments and what it gives the
  // command after `--`: the placeholder `agent-secrets-placeholder-<profile>` in the variable of the
  // profile its first argument names, the proxy's address in HTTPS_PROXY, and in GIT_SSL_CAINFO a
  // certificate bundle of the run's own, a file it writes; then it runs that command, by exec, as
  // the real client does. Its arguments reach jq NUL-delimited on stdin, since jq reads an
  // argument after `--args` that begins with `-` as an option of its own.
  standIn(
    join(airlockBin, "agent-secrets"),
    `name=$1
bundle=$(mktemp "$RECORDS/airlock-bundle.XXXXXX")
printf 'the stand-in airlock bundle of run %s of %s\\n' "$$" "$name" >"$bundle"
printf '%s\\0' "$@" | jq -cRs --arg name "$name" --arg placeholder "agent-secrets-placeholder-$name" --arg proxy ${airlockProxy} --arg bundle "$bundle" \\
  '{argv: split("\\u0000")[:-1], env: {($name): $placeholder, HTTPS_PROXY: $proxy, GIT_SSL_CAINFO: $bundle}}' >>"$RECORDS/airlock"
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
shift
export "$name=agent-secrets-placeholder-$name" HTTPS_PROXY=${airlockProxy} GIT_SSL_CAINFO="$bundle"
exec "$@"`
  );
  // The bun lib/github-apps.sh's check_github_apps runs lib/app-logins.ts with: it records its
  // arguments and the placeholder and proxy it was given, and answers with STAND_IN_LOGINS.
  standIn(
    join(proofBunBin, "bun"),
    `printf '%s\\n' "$*" >>"$RECORDS/bun"
jq -cn '{GITHUB_WRITE: env.GITHUB_WRITE, HTTPS_PROXY: env.HTTPS_PROXY}' >>"$RECORDS/bun-env"
printf '%s\\n' "$STAND_IN_LOGINS"`
  );
  // The daemon records its arguments, the placeholder, proxy and bundle it was given, and what the
  // fixed path STAND_IN_AIRLOCK_COPY held when it started.
  standIn(
    standInDaemon,
    `printf '%s\\n' "$@" >"$RECORDS/legion-argv"
jq -cn '{GITHUB_WRITE: env.GITHUB_WRITE, HTTPS_PROXY: env.HTTPS_PROXY, GIT_SSL_CAINFO: env.GIT_SSL_CAINFO}' >"$RECORDS/legion-env"
[ ! -e "$STAND_IN_AIRLOCK_COPY" ] || cp -- "$STAND_IN_AIRLOCK_COPY" "$RECORDS/bundle-at-start"`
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

// run runs BODY after lib/rig.sh, the script's globals and its functions, in a shell whose PATH is
// the directories given, with a run directory of its own: the script's $work and $evidence are
// under it, and each stand-in appends to a file of its name under $RECORDS. `fact NAME VALUE`
// prints what a row reads back.
function run(body: string, path: string[], vars: Record<string, string> = {}): Run {
  const prelude = `set -Eeuo pipefail
${nameMissingHelpers(script)}
trap 'printf "FAIL line %s exited %s: %s\\n" "$LINENO" "$?" "$BASH_COMMAND" >&2' ERR
root=${JSON.stringify(root)} timeout_hook=
note() { printf 'note: %s\\n' "$*"; }
fail() { printf 'fail: %s\\n' "$*" >&2; exit 1; }
fact() { printf '%s=%s\\n' "$1" "$2"; }
. ${JSON.stringify(rig)}
run=$(realpath -e -- "$(mktemp -d "$SCRATCH/run.XXXXXX")")
work=$run/work evidence=$run/evidence
export RECORDS=$run/records
mkdir -p "$work" "$evidence/logs" "$RECORDS"
fact run "$run"
${globals}
${functions}
`;
  // The harness shell and every process it starts run in a process group of their own (ownGroup).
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

// records(r, name) is each call the stand-in NAME recorded in the run, one a line; none when it was
// never called.
function records(r: Run, name: string): string[] {
  const file = join(r.run, "records", name);
  return existsSync(file) ? readFileSync(file, "utf8").trimEnd().split("\n") : [];
}

// One run of the airlock's agent-secrets: its arguments, and what it gave the command it ran.
interface AirlockRun {
  argv: string[];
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

// The parts of the legion.yaml a row's write_legion_config wrote that the route's rows read.
interface LegionYaml {
  github_apps?: Record<string, unknown>;
  runtime?: { tmux?: { pane_env?: Record<string, string> } };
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
// start_held that reads the command it is handed and starts nothing. A service's PATH is the last
// PATH= its command sets, its env's, or with none the driver's own, which it would inherit; each
// prints as the fact <service>_path.
const services = `realbin=$work/realbin omp_home=$work/omp-home profile=stand-in claude_bin=$work/claude
pg_url=postgres://stand-in@127.0.0.1:1 port_daemon=1 port_nats=2 port_listener=3 port_dispatch=4
daemon_pid= listener_pid= dispatch_pid= app_key_unsets=() dispatch_identity_listener_env=() dispatch_identity_dispatch_env=()
printf 'stand-in\\n' >"$work/envoy-token"
printf 'stand-in\\n' >"$work/dispatch-token"
keep_port() { :; }
write_legion_config() { :; }
await_start() { :; }
given_path() {
  local service=$1 arg path=$PATH
  for arg; do
    case $arg in PATH=*) path=\${arg#PATH=} ;; esac
  done
  fact "\${service}_path" "$path"
}
start_held() { given_path "$@"; }
start_kept() { given_path "$@"; }
start_daemon
start_listener
start_dispatch`;

host.test("Postgres keeps its password in a private env file and out of Docker arguments", () => {
  const dockerBin = join(dir, "docker-bin");
  mkdirSync(dockerBin);
  // Record every argument separately. Only port needs an answer; nothing listens on that port.
  standIn(
    join(dockerBin, "docker"),
    `printf '%s\\0' "$@" | jq -cRs 'split("\\u0000")[:-1]' >>"$RECORDS/docker"
case $1 in
run|exec) exit 0 ;;
port) printf '127.0.0.1:15432\\n' ;;
*) exit 2 ;;
esac`
  );
  const password = crypto.randomUUID();
  const r = run(
    `${fn("start_postgres")}
${assignment("pg_container")}
printf '%s' "$TEST_POSTGRES_PASSWORD" >"$work/postgres-password"
start_postgres`,
    [dockerBin, hostBin],
    { TEST_POSTGRES_PASSWORD: password }
  );
  if (r.code !== 0) throw new Error(`start_postgres exited ${r.code}:\n${r.out}${r.err}`);
  const calls = records(r, "docker").map((line) => JSON.parse(line) as string[]);
  if (!calls.some((argv) => argv[0] === "run")) {
    throw new Error("start_postgres made no docker run; its password arguments were not exercised");
  }
  const envFile = join(r.run, "work", "postgres.env");
  expect(readFileSync(envFile, "utf8").split("\n")).toContain(`POSTGRES_PASSWORD=${password}`);
  expect(statSync(envFile).mode & 0o777).toBe(0o600);
  expect(calls.flat().some((arg) => arg.includes(password))).toBe(false);
});

host.describe("the real gh the daemon's PATH starts with (lib/rig.sh's real_bin_path)", () => {
  const link = `realbin=$(real_bin_path "$work/realbin" gh)
fact realbin "$realbin"
fact gh "$(readlink "$realbin/gh")"`;

  // A mise that does pin gh and cannot answer for it, under a config it does not trust or cannot
  // read: the run stops, naming mise's own words, and takes no gh of its own choosing, though a gh
  // that is the program itself is on PATH.
  test(
    "with a mise that fails for another reason, as under an untrusted config: refused, naming mise's message, with no link made",
    () => {
      const said = "mise ERROR Config files in /x/mise.toml are not trusted.";
      const r = run(link, [wrapperBin, realBin, standIns, hostBin], { STAND_IN_MISE_FAILS: said });
      expect(r.code).toBe(1);
      const refusal = r.err.split("\n").find((line) => line.startsWith("fail: ")) ?? "";
      expect(refusal).toContain("real_bin_path: mise which gh failed");
      expect(refusal).toContain(said);
      expect(records(r, "mise")).toEqual(["which gh"]);
      expect(readdirSync(join(r.run, "work", "realbin"))).toEqual([]);
      expect(r.facts.has("gh")).toBe(false);
    },
    slow
  );
});

host.describe("a Legion role's own environment (drop_role_environment)", () => {
  // A role's own variables, as a Legion issue pod hands them to every process it starts: its Oh My
  // Pi session and profile, its Envoy and Dispatch, its GitHub routing and its Legion role. Every
  // value is a stand-in.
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
      const r = run(scrub, [standIns, hostBin], { ...role, ...kept });
      expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
      expect(r.code).toBe(0);
      expect((r.facts.get("dropped") ?? "").split(" ").sort()).toEqual(Object.keys(role).sort());
      const left = (r.facts.get("left") ?? "").split(" ");
      for (const name of Object.keys(role)) expect(left).not.toContain(name);
      for (const name of [...Object.keys(kept), "PATH"]) expect(left).toContain(name);
      expect(r.facts.get("home")).toBe(kept.HOME);
      expect(r.facts.get("tmpdir")).toBe(dir);
      expect(r.facts.get("path")).toBe([standIns, hostBin].join(":"));
    },
    slow
  );

  test(
    "with LEGION_ROLE unset, as in an operator's own session on a devbox: nothing is dropped",
    () => {
      const unrolled = Object.fromEntries(
        Object.entries(role).filter(([name]) => name !== "LEGION_ROLE")
      );
      const r = run(scrub, [standIns, hostBin], { ...unrolled, ...kept });
      expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
      expect(r.code).toBe(0);
      expect(r.facts.get("dropped")).toBe("");
      const left = (r.facts.get("left") ?? "").split(" ");
      for (const name of [...Object.keys(unrolled), ...Object.keys(kept), "PATH"]) {
        expect(left).toContain(name);
      }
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
  const podPath = [wrapperBin, nativeGhBin, agentSecretsBin, standIns, hostBin];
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
      // its real binaries, so none of them, and no pane of the daemon's, finds that gh.
      expect(r.facts.get("daemon_path")).toBe(`${work}/realbin:${before}`);
      expect(r.facts.get("listener_path")).toBe(before);
      expect(r.facts.get("dispatch_path")).toBe(before);
      for (const service of ["daemon", "listener", "dispatch"]) {
        expect((r.facts.get(`${service}_path`) ?? "").split(":")).not.toContain(bin);
      }
    },
    slow
  );

  test(
    "with LEGION_E2E_PROOF_HUMAN_SECRET unset or empty, as on a devbox: no gh of the driver's own, its PATH as it was, and its gh the caller's",
    () => {
      const unsetOrEmpty: Record<string, string>[] = [{}, { LEGION_E2E_PROOF_HUMAN_SECRET: "" }];
      for (const vars of unsetOrEmpty) {
        const r = run(`${route}\n${viewer}\n${services}`, podPath, vars);
        expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
        expect(r.code).toBe(0);
        const work = join(r.run, "work");
        const before = r.facts.get("path_before") ?? "";
        expect(r.facts.get("proof_human_bin")).toBe("");
        expect(r.facts.get("path")).toBe(before);
        expect(r.facts.get("rig_path")).toBe(before);
        expect(existsSync(join(work, "proof-human"))).toBe(false);
        expect(records(r, "gh-wrapper")).toEqual([viewerArgs.join(" ")]);
        expect(records(r, "agent-secrets")).toEqual([]);
        expect(records(r, "gh")).toEqual([]);
        expect(r.out).not.toMatch(/^note: /m);
        expect(r.facts.get("daemon_path")).toBe(`${work}/realbin:${before}`);
        expect(r.facts.get("listener_path")).toBe(before);
        expect(r.facts.get("dispatch_path")).toBe(before);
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

  test(
    "with LEGION_E2E_PROOF_HUMAN_SECRET set: refused with no agent-secrets on PATH, with no real gh on PATH, and with a real gh whose path holds a single quote",
    () => {
      const cases: [string[], string][] = [
        [
          [wrapperBin, nativeGhBin, standIns, hostBin],
          "agent-secrets, the secrets broker's client the driver's gh runs under, is not on PATH",
        ],
        [
          [wrapperBin, agentSecretsBin, standIns, hostBin],
          `the driver's gh has no real gh to run: no gh on PATH is the program itself: ${join(wrapperBin, "gh")} is a script`,
        ],
        [
          [wrapperBin, quoteGhBin, nativeGhBin, agentSecretsBin, standIns, hostBin],
          `the real gh ${realpathSync(join(quoteGhBin, "gh"))} has a single quote in its path`,
        ],
      ];
      for (const [path, why] of cases) {
        const r = run(route, path, { LEGION_E2E_PROOF_HUMAN_SECRET: profileName });
        expect(r.code).toBe(1);
        expect(r.err.split("\n").find((line) => line.startsWith("fail: "))).toContain(why);
        expect(existsSync(join(r.run, "work", "proof-human"))).toBe(false);
        expect(records(r, "agent-secrets")).toEqual([]);
      }
    },
    slow
  );
});

host.describe(
  "the run's route to GitHub (read_role_apps, write_role_apps, start_daemon, read_app_logins)",
  () => {
    // The review App's key command a key route's row gives, which the run runs once on the driver:
    // `printf` is the shell's own builtin, so it answers under the row's PATH.
    const keyRoute = { LEGION_E2E_REVIEW_APP_KEY_COMMAND: "printf %s 'a stand-in review App key'" };
    // What the stand-in lib/app-logins.ts answers: the proxy route's one App, the key route's two.
    const oneApp = JSON.stringify({
      implement: "stand-in-implement[bot]",
      review: "stand-in-implement[bot]",
    });
    const twoApps = JSON.stringify({
      implement: "stand-in-implement[bot]",
      review: "stand-in-review[bot]",
    });
    const proxyPath = [airlockBin, standIns, hostBin];
    const proofPath = [proofBunBin, airlockBin, standIns, hostBin];
    // The route chosen and its block written, as prerequisites does, beside lib/github-apps.sh's
    // defaults for the two Apps. A row sources lib/github-apps.sh first, or lib/workflow.sh, which
    // sources it and holds read_app_logins, as the script sources it.
    const route = `read_role_apps
write_role_apps
fact github_route "$github_route"
fact implement_default "$default_implement_app_id"
fact review_default "$default_review_app_id"`;
    const withApps = `. "$root/scripts/e2e/lib/github-apps.sh"\n${route}`;
    const withWorkflow = `. "$root/scripts/e2e/lib/workflow.sh"\n${route}`;
    // write_legion_config's other inputs, with MODEL_BASE_URL the model base URL.
    const configInputs = `project=CC1 port_daemon=1 state=$work/state pin=0 port_listener=2 port_nats=3 port_dispatch=4
pg_url=postgres://stand-in@127.0.0.1:5 model_base_url=\${MODEL_BASE_URL-}`;
    const writeConfig = `${configInputs}\nwrite_legion_config`;
    // start_daemon with the keeper and the wait stubbed, as services stubs them, and start_kept
    // recording the command it is handed after its `--` and running it in the foreground, in place of
    // held-port.py's exec of it: the command ends at the stand-in daemon, the run's legion here.
    const startDaemon = `${configInputs}
realbin=$work/realbin omp_home=$work/omp-home profile=stand-in claude_bin=$work/claude daemon_pid=
route_proof_human_gh
cp -- "$STAND_IN_DAEMON" "$work/legion"
export STAND_IN_AIRLOCK_COPY=$airlock_bundle
keep_port() { :; }
await_start() { :; }
start_kept() {
  shift 4
  printf '%s\\0' "$@" | jq -cRs 'split("\\u0000")[:-1]' >"$RECORDS/daemon-start"
  "$@"
}
start_daemon
fact airlock_bundle "$airlock_bundle"`;
    const daemon = { STAND_IN_DAEMON: standInDaemon };
    // The command start_kept was handed, and what the stand-in daemon was given.
    const daemonStart = (r: Run) => JSON.parse(records(r, "daemon-start")[0] ?? "[]") as string[];
    const daemonEnv = (r: Run) => JSON.parse(records(r, "legion-env")[0] ?? "{}") as unknown;
    const smoke = "sjawhar/legion-smoke";

    test(
      "with no review App key command, the proxy route: legion.yaml's github_apps names the implement App for both roles, each with a token_command and no private_key_command, and sets one_app_for_both_roles",
      () => {
        const r = run(`${withApps}\n${writeConfig}`, proxyPath);
        expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
        expect(r.code).toBe(0);
        expect(r.facts.get("github_route")).toBe("proxy");
        const implementApp = r.facts.get("implement_default") ?? "";
        expect(implementApp).toMatch(/^[1-9]\d*$/);
        const apps = legionYaml(r).github_apps ?? {};
        expect(Object.keys(apps).sort()).toEqual(["implement", "one_app_for_both_roles", "review"]);
        expect(apps.one_app_for_both_roles).toBe(true);
        for (const role of ["implement", "review"]) {
          const app = roleApp(r, role);
          expect(String(app.app_id)).toBe(implementApp);
          expect(typeof app.token_command).toBe("string");
          expect(app.private_key_command).toBeUndefined();
        }
        // No key was resolved, since the route has none.
        expect(existsSync(join(r.run, "work", "app-key"))).toBe(false);
      },
      slow
    );

    test(
      "on the proxy route, each role's token_command, run as the daemon runs it, prints a release for the smoke repository's owner whose token is the placeholder of an agent-secrets run narrowed to that repository, of GITHUB_WRITE or, read-only, GITHUB_READ, and no installation for another account",
      () => {
        const r = run(`${withApps}\n${writeConfig}`, proxyPath);
        expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
        expect(r.code).toBe(0);
        let mints = 0;
        for (const role of ["implement", "review"]) {
          const command = String(roleApp(r, role).token_command);
          const field = `github_apps.${role}.token_command`;
          // The daemon's run of a token command (internal/appauth, runTokenCommand): `sh -c`, stdin
          // closed, with LEGION_GITHUB_OWNER the owner it mints for (empty for every installation) and
          // LEGION_GITHUB_READ_ONLY 1 for a read-only token and empty otherwise.
          const mint = (owner: string, readOnly: string) => {
            const kept = join(r.run, `mint-${++mints}`);
            mkdirSync(kept);
            const result = Bun.spawnSync([tool("sh"), "-c", command], {
              env: {
                PATH: [airlockBin, hostBin].join(":"),
                RECORDS: kept,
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
          const cases: [string, string, string][] = [
            ["sjawhar", "", "GITHUB_WRITE"],
            ["sjawhar", "1", "GITHUB_READ"],
            ["", "", "GITHUB_WRITE"],
          ];
          for (const [owner, readOnly, profile] of cases) {
            const before = Date.now();
            const minted = mint(owner, readOnly);
            expect(minted.err).toBe("");
            expect(minted.code).toBe(0);
            // One nested run of the profile, narrowed to the smoke repository, for an hour.
            expect(minted.runs).toHaveLength(1);
            expect(minted.runs[0]?.argv.slice(0, 5)).toEqual([
              profile,
              "--target",
              smoke,
              "--ttl",
              "1h",
            ]);
            // The release parses as the daemon reads one: its token is the run's placeholder.
            expect(firstInstallationToken(minted.out, field, new Date())).toBe(
              placeholder(profile)
            );
            const release = JSON.parse(minted.out) as {
              installations: Record<string, { installation_id: unknown; expires_at: string }>;
            };
            expect(Object.keys(release.installations)).toEqual(["sjawhar"]);
            const installation = release.installations.sjawhar;
            const id = installation?.installation_id;
            expect(typeof id === "number" && Number.isInteger(id) && id > 0).toBe(true);
            // It expires in the future, inside the nested run's hour.
            const expires = Date.parse(installation?.expires_at ?? "");
            expect(expires).toBeGreaterThan(Date.now());
            expect(expires).toBeLessThanOrEqual(before + 3_600_000);
          }
          const other = mint("another-owner", "");
          expect(other.code).toBe(0);
          expect(JSON.parse(other.out)).toEqual({ installations: {} });
          expect(other.runs).toEqual([]);
        }
      },
      slow
    );

    test(
      "on the proxy route, the daemon's start runs legion start inside one agent-secrets run of GITHUB_WRITE narrowed to the smoke repository",
      () => {
        const r = run(`${withApps}\n${startDaemon}`, proxyPath, daemon);
        expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
        expect(r.code).toBe(0);
        const work = join(r.run, "work");
        const start = daemonStart(r);
        expect(start[0]).toBe("env");
        const at = start.indexOf("agent-secrets");
        expect(at).toBeGreaterThan(0);
        expect(start.slice(at + 1, at + 6)).toEqual([
          "GITHUB_WRITE",
          "--target",
          smoke,
          "--ttl",
          "6h",
        ]);
        expect(start[at + 6]).toBe("--reason");
        expect(start[at + 8]).toBe("--");
        expect(start.slice(-4)).toEqual([
          join(work, "legion"),
          "start",
          "--config",
          join(work, "legion.yaml"),
        ]);
        // That run ran legion start, its placeholder, proxy and bundle in the daemon's environment.
        const runs = airlockRuns(join(r.run, "records", "airlock"));
        expect(runs).toHaveLength(1);
        expect(runs[0]?.argv.slice(0, 3)).toEqual(["GITHUB_WRITE", "--target", smoke]);
        expect(records(r, "legion-argv")).toEqual(["start", "--config", join(work, "legion.yaml")]);
        expect(daemonEnv(r)).toEqual({
          GITHUB_WRITE: placeholder("GITHUB_WRITE"),
          HTTPS_PROXY: airlockProxy,
          GIT_SSL_CAINFO: runs[0]?.env.GIT_SSL_CAINFO,
        });
      },
      slow
    );

    test(
      "on the proxy route, read_app_logins proves the App with lib/app-logins.ts inside an agent-secrets run of GITHUB_WRITE narrowed to the smoke repository",
      () => {
        const r = run(`${withWorkflow}\nread_app_logins`, proofPath, { STAND_IN_LOGINS: oneApp });
        expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
        expect(r.code).toBe(0);
        const proof = [
          join(realpathSync(import.meta.dir), "app-logins.ts"),
          "--roles",
          "implement,review",
          join(r.run, "work", "github-apps.yaml"),
        ];
        const runs = airlockRuns(join(r.run, "records", "airlock"));
        expect(runs).toHaveLength(1);
        expect(runs[0]?.argv.slice(0, 5)).toEqual([
          "GITHUB_WRITE",
          "--target",
          smoke,
          "--ttl",
          "1h",
        ]);
        expect(runs[0]?.argv[5]).toBe("--reason");
        expect(runs[0]?.argv.slice(7)).toEqual(["--", "bun", ...proof]);
        // lib/app-logins.ts ran there, with the run's placeholder and proxy, and its logins were read.
        expect(records(r, "bun")).toEqual([proof.join(" ")]);
        expect(JSON.parse(records(r, "bun-env")[0] ?? "{}")).toEqual({
          GITHUB_WRITE: placeholder("GITHUB_WRITE"),
          HTTPS_PROXY: airlockProxy,
        });
        expect(r.out).toContain(
          "note: the implement App acts on GitHub as stand-in-implement[bot] and the review App as stand-in-implement[bot]"
        );
      },
      slow
    );

    test(
      "on the proxy route, legion.yaml's pane_env names GIT_SSL_CAINFO at the fixed path, beside ANTHROPIC_BASE_URL where a model base URL is named, and the daemon's start copies the airlock run's bundle there before legion start",
      () => {
        for (const base of ["", "https://gateway.internal.example"]) {
          const r = run(`${withApps}\n${startDaemon}`, proxyPath, {
            ...daemon,
            MODEL_BASE_URL: base,
          });
          expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
          expect(r.code).toBe(0);
          const bundle = join(r.run, "work", "airlock-bundle.pem");
          expect(r.facts.get("airlock_bundle")).toBe(bundle);
          expect(legionYaml(r).runtime?.tmux?.pane_env).toEqual(
            base === ""
              ? { GIT_SSL_CAINFO: bundle }
              : { ANTHROPIC_BASE_URL: base, GIT_SSL_CAINFO: bundle }
          );
          // The run's own bundle is what legion start found at the fixed path, and what is there.
          const runs = airlockRuns(join(r.run, "records", "airlock"));
          const own = readFileSync(runs[0]?.env.GIT_SSL_CAINFO ?? "", "utf8");
          expect(own).toStartWith("the stand-in airlock bundle of run ");
          expect(readFileSync(join(r.run, "records", "bundle-at-start"), "utf8")).toBe(own);
          expect(readFileSync(bundle, "utf8")).toBe(own);
        }
      },
      slow
    );

    test(
      "with a review App key command, the key route: two Apps, the implement App's token_command and the review App's private_key_command, no one_app_for_both_roles, and no agent-secrets run around the daemon or the App proof",
      () => {
        const r = run(
          `${withWorkflow}
read_app_logins
fact implement_token_command "$(app_token_command "$implement_app_secret")"
${startDaemon}`,
          proofPath,
          { ...keyRoute, ...daemon, STAND_IN_LOGINS: twoApps }
        );
        expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
        expect(r.code).toBe(0);
        const work = join(r.run, "work");
        expect(r.facts.get("github_route")).toBe("key");
        const apps = legionYaml(r).github_apps ?? {};
        expect(Object.keys(apps).sort()).toEqual(["implement", "review"]);
        expect(roleApp(r, "implement")).toEqual({
          app_id: r.facts.get("implement_default"),
          token_command: r.facts.get("implement_token_command"),
        });
        expect(roleApp(r, "review")).toEqual({
          app_id: r.facts.get("review_default"),
          private_key_command: `cat -- '${join(work, "app-key", "review", "key.pem")}'`,
        });
        expect(legionYaml(r).runtime).toBeUndefined();
        // No agent-secrets run wrapped the App proof or the daemon.
        expect(airlockRuns(join(r.run, "records", "airlock"))).toEqual([]);
        expect(records(r, "bun")).toEqual([
          [
            join(realpathSync(import.meta.dir), "app-logins.ts"),
            "--roles",
            "implement,review",
            join(work, "github-apps.yaml"),
          ].join(" "),
        ]);
        expect(JSON.parse(records(r, "bun-env")[0] ?? "{}")).toEqual({
          GITHUB_WRITE: null,
          HTTPS_PROXY: null,
        });
        const start = daemonStart(r);
        expect(start).not.toContain("agent-secrets");
        expect(start.slice(-4)).toEqual([
          join(work, "legion"),
          "start",
          "--config",
          join(work, "legion.yaml"),
        ]);
        expect(daemonEnv(r)).toEqual({
          GITHUB_WRITE: null,
          HTTPS_PROXY: null,
          GIT_SSL_CAINFO: null,
        });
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
  }
);
