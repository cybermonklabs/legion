import { beforeAll, expect, test } from "bun:test";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readFileSync,
  realpathSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { ownGroup } from "./own-group";
import { rowWaitMarginMs, rowWaits } from "./row-waits";
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptAssignments,
  scriptFunctions,
} from "./script-functions";

// The choices claude-backend-tmux.sh makes for the host it runs on. Its rig's Postgres and NATS are
// docker containers where docker is on PATH, and with none a private cluster of legion-testpg and a
// `go run` of the nats-server packages/envoy/go.mod pins, which its teardown stops; its Claude Code
// is the claude on PATH, and with none the release a pin directory's lockfile names, installed with
// `npm ci`; the real gh, jj, tmux and bun its daemon's PATH starts with are the ones mise names, and
// where mise names none, as in a Legion issue pod, the first of each on PATH that is the program
// itself (lib/rig.sh's real_bin_path); and its Oh My Pi panes run LEGION_OMP_PATH where it is set,
// with nothing installed, and the build mise installs for the pin otherwise. Each row runs the
// script's own functions, taken by name (start_postgres, start_nats, stop_rig_services,
// resolve_claude_code and resolve_omp, with write_legion_config and start_dispatch, which write the
// run's two DSNs), or lib/rig.sh's real_bin_path, under its `set -Eeuo pipefail` with lib/rig.sh
// sourced first, as the script sources it. The PATH holds the host's real programs and this file's
// stand-ins for docker, legion-testpg, psql, go, npm, claude and mise, each of which records how it
// was called; a row leaves a stand-in off PATH to take the script down the way a host without that
// program takes it.
const script = join(import.meta.dir, "..", "claude-backend-tmux.sh");
const rig = join(import.meta.dir, "rig.sh");
const root = join(import.meta.dir, "..", "..", "..");
const fn = scriptFunctions(script);
const assignment = scriptAssignments(script);
const functions = [
  "start_postgres",
  "start_nats",
  "stop_rig_services",
  "resolve_claude_code",
  "resolve_omp",
  "write_legion_config",
  "start_dispatch",
]
  .map(fn)
  .join("\n");
// The globals those functions read and set, as the script assigns them before any of them runs:
// repo among them, which a comment of legion.yaml names.
const globals = [
  "pg_container",
  "nats_container",
  "pg_url",
  "testpg_dir",
  "nats_pid",
  "nats_version",
  "rig_postgres",
  "rig_nats",
  "claude_code_pin",
  "repo",
]
  .map(assignment)
  .join("\n");

// What main's docker branch runs: the pgvector image, and the NATS image lib/nats-image.sh reads
// from testnats.HubImage.
const pgvectorImage =
  "mirror.gcr.io/pgvector/pgvector@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11";
function natsImage(): string {
  const go = readFileSync(
    join(root, "packages", "envoy", "internal", "testnats", "nats.go"),
    "utf8"
  );
  const image = /^const HubImage = "(.*)"$/m.exec(go)?.[1];
  if (image === undefined)
    throw new Error("packages/envoy/internal/testnats/nats.go has no HubImage");
  return image;
}
// The nats-server release the stand-in go reads from go.mod, and the Claude Code release the
// stand-in pin directory pins, with another that a binary of the wrong release prints.
const natsVersion = "v2.15.1";
const pinnedClaude = "1.2.3";
const otherClaude = "1.2.4";
// The ports the stand-in docker reports for the two containers and the stand-in nats-server logs.
// Nothing listens on them and nothing dials them: a row reads them back as the ports the script took
// from what docker and the server reported.
const reportedPgPort = "15432";
const reportedNatsPort = "14222";
// The Claude Code platform package the script installs on this host, by `uname -m`.
const platform = process.arch === "arm64" ? "linux-arm64" : "linux-x64";

// The host's real programs a row's PATH holds: the harness's, lib/rig.sh's, the functions' and the
// stand-ins'. perl starts each row in a process group of its own (ownGroup). A host without one of
// them skips every row outside CI, naming it, and fails each under GITHUB_ACTIONS (hostGate).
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
// docker, claude, a gh that is a wrapper script, as a Legion issue pod's /opt/legion/bin/gh is, and
// a gh that is the program itself (a copy of sleep), each in a directory of its own so a row can
// leave it out.
const hostBin = join(dir, "host");
const standIns = join(dir, "stand-ins");
const dockerBin = join(dir, "docker-bin");
const claudeBin = join(dir, "claude-bin");
const wrapperBin = join(dir, "wrapper-bin");
const realBin = join(dir, "real-bin");
// Every long-lived stand-in process (legion-testpg's server, the nats-server go runs) runs this
// copy of sleep, so a row's cleanup knows them by the kernel's record of what they run.
const server = join(dir, "stand-in-server");
// The program the stand-in go runs for `go run`: a nats-server that logs the two lines the script
// waits for and then runs on.
const natsServer = join(dir, "nats-server");
// The gh the stand-in mise names as its own where a row has it pin one (STAND_IN_MISE_WHICH),
// another copy of sleep.
const miseGh = join(dir, "mise-gh");
// The Oh My Pi a row names as LEGION_OMP_PATH, whose --version prints two lines, and the pin the
// Oh My Pi rows name.
const omp = join(dir, "omp");
const ompPin = "github:stand-in/oh-my-pi@1.0.0";
// The pin directory a no-claude row names as claude_code_pin.
const pin = join(dir, "pin");
const pinFiles = {
  "package.json": `${JSON.stringify(
    {
      name: "stand-in-claude-code",
      private: true,
      dependencies: { "@anthropic-ai/claude-code": pinnedClaude },
    },
    null,
    2
  )}\n`,
  "package-lock.json": `${JSON.stringify({ name: "stand-in-claude-code", lockfileVersion: 3, packages: {} })}\n`,
};

const slow = 60_000;
const waits = rowWaits(slow);
// A stand-in that outlives its caller runs for no longer than a row's bound, so a run that Bun's
// timeout ends before its own cleanup leaves nothing running past the row.
const life = String(slow / 1000);

function standIn(path: string, body: string) {
  writeFileSync(path, `#!/bin/sh\n${body}\n`, { mode: 0o755 });
}

// Nothing below is read by a run that will not happen, so a host that skips builds none of it; and
// it is built in a hook below the one the reservation registered, so a run that selects no row of
// this file builds none of it either.
beforeAll(() => {
  if (host.missing) return;
  for (const made of [hostBin, standIns, dockerBin, claudeBin, wrapperBin, realBin, pin]) {
    mkdirSync(made);
  }
  for (const [name, path] of found) {
    if (path !== null) symlinkSync(path, join(hostBin, name));
  }
  copyFileSync(tool("sleep"), server);
  copyFileSync(tool("sleep"), join(realBin, "gh"));
  copyFileSync(tool("sleep"), miseGh);
  for (const [name, text] of Object.entries(pinFiles)) writeFileSync(join(pin, name), text);
  // Its pid is its first record, as docs/testing.md asks of a stand-in the code under test starts.
  standIn(
    natsServer,
    `echo "nats $$" >>"$RECORDS/started"
echo "[$$] [INF] Listening for client connections on 127.0.0.1:$STAND_IN_NATS_PORT"
echo "[$$] [INF] Server is ready"
exec "$STAND_IN_SERVER" "$STAND_IN_LIFE"`
  );
  // ensure starts a server that runs on after it returns and keeps its pid in the data directory
  // it was named, as a cluster's postmaster.pid is there, and stop stops the server of the
  // directory it is named, only while that pid still runs the stand-in server.
  standIn(
    join(standIns, "legion-testpg"),
    `printf '%s dir=%s dsn=%s\\n' "$1" "\${LEGION_TESTPG_DIR-<unset>}" "\${LEGION_TEST_PG_DSN-<unset>}" >>"$RECORDS/legion-testpg"
case $1 in
ensure)
  mkdir -p "$LEGION_TESTPG_DIR"
  "$STAND_IN_SERVER" "$STAND_IN_LIFE" </dev/null >/dev/null 2>&1 &
  echo "$!" >"$LEGION_TESTPG_DIR/server.pid"
  echo "postgres $!" >>"$RECORDS/started"
  ;;
stop)
  pid=$(cat "$LEGION_TESTPG_DIR/server.pid") || exit 1
  [ "$(readlink "/proc/$pid/exe")" = "$STAND_IN_SERVER" ] && kill "$pid"
  ;;
*) exit 2 ;;
esac`
  );
  standIn(join(standIns, "psql"), `printf '%s\\n' "$*" >>"$RECORDS/psql"`);
  // go list answers the stand-in release, and go run runs the stand-in nats-server as its child and
  // waits on it, as go run waits on the program it built.
  standIn(
    join(standIns, "go"),
    `printf '%s\\n' "$*" >>"$RECORDS/go"
if [ "$1" = run ]; then
  shift 2
  "$STAND_IN_NATS" "$@"
  exit
fi
case " $* " in *" list -m "*) echo ${natsVersion}; exit 0 ;; esac
exit 2`
  );
  // npm ci leaves what the real install leaves with its scripts skipped: the platform package's
  // claude, here printing STAND_IN_CLAUDE_VERSION and recording each run, and the placeholder
  // node_modules/.bin/claude that only the skipped postinstall would replace.
  standIn(
    join(standIns, "npm"),
    `printf '%s\\t%s\\n' "$(pwd -P)" "$*" >>"$RECORDS/npm"
[ "$1" = ci ] || exit 2
package=node_modules/@anthropic-ai/claude-code-$STAND_IN_PLATFORM
mkdir -p "$package" node_modules/.bin
printf '#!/bin/sh\\nprintf "%%s\\\\n" "$*" >>"$RECORDS/claude"\\necho "%s (Claude Code)"\\n' "$STAND_IN_CLAUDE_VERSION" >"$package/claude"
printf '#!/bin/sh\\necho "the placeholder claude: its postinstall never ran" >&2\\nexit 1\\n' >node_modules/.bin/claude
chmod 0755 "$package/claude" node_modules/.bin/claude`
  );
  // docker answers as far as the script asks: a container id for each run, the host port of each
  // container, a ready NATS log, and success for the rest.
  standIn(
    join(dockerBin, "docker"),
    `printf '%s\\n' "$*" >>"$RECORDS/docker"
case $1 in
run) echo 0123456789abcdef ;;
port)
  case $3 in
  5432/tcp) echo "0.0.0.0:$STAND_IN_PG_PORT" ;;
  4222/tcp) echo "0.0.0.0:$STAND_IN_NATS_PORT" ;;
  esac
  ;;
logs) echo "[1] [INF] Server is ready" ;;
esac
exit 0`
  );
  standIn(join(claudeBin, "claude"), 'echo "the claude on PATH"');
  // The pod's wrapper hands each call to `legion gh`; this one records it.
  standIn(join(wrapperBin, "gh"), `printf '%s\\n' "$*" >>"$RECORDS/gh-wrapper"`);
  // mise which names STAND_IN_MISE_WHICH where a row sets it, and otherwise fails as a mise with no
  // pin for the tool does; mise where finds no build installed, and mise install succeeds.
  standIn(
    join(standIns, "mise"),
    `printf '%s\\n' "$*" >>"$RECORDS/mise"
case $1 in
which)
  if [ -n "\${STAND_IN_MISE_WHICH-}" ]; then echo "$STAND_IN_MISE_WHICH"; exit 0; fi
  echo "mise ERROR $2 is not a mise bin. Perhaps you need to install it first." >&2
  exit 1
  ;;
where) echo "not installed" >&2; exit 1 ;;
install) exit 0 ;;
esac
exit 2`
  );
  standIn(
    omp,
    `printf '%s\\n' "$*" >>"$RECORDS/omp"
echo "omp/9.9.9"
echo "a second line"`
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
// prints what a row reads back, and `await_gone PID WHAT` says whether PID has ended. Each wait
// ends at until_true_deadline, the end of the row's waits (lib/row-waits.ts), and every process the
// row started goes when BODY ends: the go run by stop_tree (lib/process-tree.sh), which signals it
// only while its parent is this shell, and each stand-in server by its recorded pid, only while
// that pid runs the stand-in server.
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
cleanup_row() {
  local what pid
  stop_tree "$nats_pid" || :
  [ -f "$RECORDS/started" ] || return 0
  while read -r what pid; do
    if [ "$(readlink "/proc/$pid/exe" || :)" = "$STAND_IN_SERVER" ]; then kill -KILL "$pid" || :; fi
  done <"$RECORDS/started"
}
# The shell's own notice of each job the trap stops goes nowhere: it is no output of a row.
trap '{ cleanup_row; } 2>/dev/null' EXIT
# await_gone PID WHAT prints \`stopped: WHAT\` once PID has ended, a zombie included (proc_start
# prints nothing for one), and \`still running: WHAT\` if it has not by the end of the row's waits.
await_gone() {
  while [ -n "$(proc_start "$1")" ]; do
    if [ "$SECONDS" -ge "$until_true_deadline" ]; then
      printf 'still running: %s\\n' "$2"
      return 0
    fi
    sleep 0.05
  done
  printf 'stopped: %s\\n' "$2"
}
`;
  // The harness shell, and so every process it starts, runs in a process group of its own
  // (ownGroup): stop_tree stops what it ends with SIGSTOP first, and a stopped member of the test
  // runner's own group hangs the runner up where that group is orphaned, as in a Legion pod.
  const result = Bun.spawnSync(ownGroup([tool("bash"), "-c", `${prelude}\n${body}`]), {
    env: {
      PATH: path.join(":"),
      SCRATCH: dir,
      STAND_IN_SERVER: realpathSync(server),
      STAND_IN_NATS: natsServer,
      STAND_IN_LIFE: life,
      STAND_IN_PG_PORT: reportedPgPort,
      STAND_IN_NATS_PORT: reportedNatsPort,
      STAND_IN_PLATFORM: platform,
      STAND_IN_CLAUDE_VERSION: pinnedClaude,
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

// The DSNs the run would write: legion.yaml's postgres_dsn (write_legion_config) and Dispatch's
// DATABASE_URL (start_dispatch, whose start_held stands in to print it and whose wait has nothing
// to wait for).
const dsns = `project=CC1 port_daemon=1 state=$work/state pin=0 port_listener=2 port_dispatch=3 model_base_url= dispatch_pid=
app_key_unsets=() dispatch_identity_dispatch_env=()
: >"$work/github-apps.yaml"
printf 'stand-in\\n' >"$work/dispatch-token"
printf 'stand-in\\n' >"$work/envoy-token"
write_legion_config
fact legion_dsn "$(sed -n 's/^postgres_dsn: //p' "$work/legion.yaml")"
fact dispatch_dsn "$(start_held() { printf '%s' "$DATABASE_URL"; }; await_start() { :; }; start_dispatch)"`;

host.describe("the rig's Postgres and NATS", () => {
  test(
    "with no docker: legion-testpg's own cluster and a go run of the pinned nats-server, both stopped by the teardown",
    () => {
      const r = run(
        `start_postgres
start_nats
fact port_pg "$port_pg"
fact port_nats "$port_nats"
fact testpg_dir "$testpg_dir"
fact rig "Postgres: $rig_postgres; NATS: $rig_nats"
${dsns}
pg_server=$(sed -n 's/^postgres //p' "$RECORDS/started")
nats_server=$(sed -n 's/^nats //p' "$RECORDS/started")
for p in "$pg_server" "$nats_pid" "$nats_server"; do
  [ -n "$(proc_start "$p")" ] || fail "pid $p had ended before stop_rig_services"
done
stop_rig_services
await_gone "$pg_server" "the Postgres server legion-testpg ensure started"
await_gone "$nats_pid" "the go run of nats-server"
await_gone "$nats_server" "the nats-server go run ran"`,
        [standIns, hostBin]
      );
      expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
      expect(r.code).toBe(0);
      const work = join(r.run, "work");
      const port = r.facts.get("port_pg") ?? "";
      expect(port).toMatch(/^[1-9]\d*$/);
      // Postgres: a cluster in a data directory under the run's work directory, on the loopback
      // port the DSN names, for legion_e2ecc with no password, and its dispatch database made
      // through that DSN.
      const testpgDir = r.facts.get("testpg_dir") ?? "";
      expect(testpgDir.startsWith(`${work}/`)).toBe(true);
      const dsn = `postgres://legion_e2ecc@127.0.0.1:${port}`;
      expect(records(r, "legion-testpg")[0]).toBe(
        `ensure dir=${testpgDir} dsn=${dsn}/legion?sslmode=disable`
      );
      expect(records(r, "psql")).toEqual([
        `-X -w -tAq ${dsn}/legion?sslmode=disable -c create database dispatch`,
      ]);
      // NATS: the version go.mod pins, read with go list in packages/envoy, run with go run, on
      // the port the server logged.
      expect(records(r, "go")).toEqual([
        `-C ${root}/packages/envoy list -m -f {{.Version}} github.com/nats-io/nats-server/v2`,
        `run github.com/nats-io/nats-server/v2@${natsVersion} -js -a 127.0.0.1 -p -1 -sd ${work}/nats-store`,
      ]);
      expect(r.facts.get("port_nats")).toBe(reportedNatsPort);
      expect(r.facts.get("rig")).toBe(
        `Postgres: legion-testpg's cluster in ${testpgDir} as legion_e2ecc; NATS: go run of nats-server ${natsVersion}`
      );
      // Both DSNs the run writes name that cluster.
      expect(r.facts.get("legion_dsn")).toBe(`${dsn}/legion?sslmode=disable`);
      expect(r.facts.get("dispatch_dsn")).toBe(`${dsn}/dispatch?sslmode=disable`);
      // The teardown stopped both: the server legion-testpg started, by legion-testpg stop on the
      // run's own data directory, and the go run with the nats-server it ran.
      expect(r.out.split("\n").filter((line) => /^(stopped|still running): /.test(line))).toEqual([
        "stopped: the Postgres server legion-testpg ensure started",
        "stopped: the go run of nats-server",
        "stopped: the nats-server go run ran",
      ]);
      expect(records(r, "legion-testpg")).toEqual([
        `ensure dir=${testpgDir} dsn=${dsn}/legion?sslmode=disable`,
        `stop dir=${testpgDir} dsn=<unset>`,
      ]);
    },
    slow
  );

  test(
    "with docker: the containers main runs, and no legion-testpg or go run",
    () => {
      const r = run(
        `printf 'stand-in-%s' "$$" >"$work/postgres-password"
fact pg_secret "$(cat "$work/postgres-password")"
start_postgres
start_nats
fact pg_container "$pg_container"
fact nats_container "$nats_container"
fact port_pg "$port_pg"
fact port_nats "$port_nats"
${dsns}
stop_rig_services`,
        [dockerBin, standIns, hostBin]
      );
      expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
      expect(r.code).toBe(0);
      const pg = r.facts.get("pg_container") ?? "";
      // The secret the row wrote as the run's, which main's container and DSNs carry.
      const secret = r.facts.get("pg_secret") ?? "";
      expect(secret).toMatch(/^stand-in-\d+$/);
      const nats = r.facts.get("nats_container") ?? "";
      expect(pg).toMatch(/^legion-e2ecc-pg-\d+$/);
      expect(nats).toMatch(/^legion-e2ecc-nats-\d+$/);
      expect(records(r, "docker")).toEqual([
        `run -d --name ${pg} --cpus 2 --memory 2g --mount type=tmpfs,destination=/var/lib/postgresql ` +
          `-e POSTGRES_USER=legion -e POSTGRES_PASSWORD=${secret} -e POSTGRES_DB=dispatch ` +
          `-p 127.0.0.1::5432 ${pgvectorImage}`,
        `port ${pg} 5432/tcp`,
        `exec ${pg} pg_isready -h 127.0.0.1 -p 5432 -U legion -d dispatch`,
        `exec ${pg} createdb -U legion legion`,
        `run -d --name ${nats} --cpus 1 --memory 512m -p 127.0.0.1::4222 ${natsImage()} -js`,
        `port ${nats} 4222/tcp`,
        `logs ${nats}`,
        `rm -f -v ${pg} ${nats}`,
      ]);
      expect(r.facts.get("port_pg")).toBe(reportedPgPort);
      expect(r.facts.get("port_nats")).toBe(reportedNatsPort);
      // main's user and the run's secret, on the port docker reported.
      const dsn = `postgres://legion:${secret}@127.0.0.1:${reportedPgPort}`;
      expect(r.facts.get("legion_dsn")).toBe(`${dsn}/legion?sslmode=disable`);
      expect(r.facts.get("dispatch_dsn")).toBe(`${dsn}/dispatch?sslmode=disable`);
      expect(records(r, "legion-testpg")).toEqual([]);
      expect(records(r, "psql")).toEqual([]);
      expect(records(r, "go")).toEqual([]);
    },
    slow
  );
});

host.describe("the Claude Code the run runs", () => {
  const resolve = `claude_code_pin=$PIN claude_bin=
resolve_claude_code
fact claude_bin "$claude_bin"`;

  test(
    "with no claude: the pinned release, installed by npm ci from the pin's lockfile into the work directory, and its binary run",
    () => {
      const r = run(resolve, [standIns, hostBin], { PIN: pin });
      expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
      expect(r.code).toBe(0);
      const install = join(r.run, "work", "claude-code");
      expect(records(r, "npm")).toEqual([
        `${install}\tci --ignore-scripts --omit=dev --no-audit --no-fund --cache ${join(r.run, "work", "npm-cache")}`,
      ]);
      for (const [name, text] of Object.entries(pinFiles)) {
        expect(readFileSync(join(install, name), "utf8")).toBe(text);
      }
      const binary = join(
        install,
        "node_modules",
        "@anthropic-ai",
        `claude-code-${platform}`,
        "claude"
      );
      expect(r.facts.get("claude_bin")).toBe(binary);
      // The script ran that binary, to read its version.
      expect(records(r, "claude")).toEqual(["--version"]);
    },
    slow
  );

  test(
    "with no claude: an installed binary of another release than the pin is refused, naming both",
    () => {
      const r = run(resolve, [standIns, hostBin], {
        PIN: pin,
        STAND_IN_CLAUDE_VERSION: otherClaude,
      });
      expect(r.code).toBe(1);
      const refusal = r.err.split("\n").find((line) => line.startsWith("fail: ")) ?? "";
      expect(refusal).toContain(`printed '${otherClaude} (Claude Code)'`);
      expect(refusal).toContain(`${pin}/package.json pins ${pinnedClaude}`);
      expect(r.facts.has("claude_bin")).toBe(false);
    },
    slow
  );

  test(
    "with claude on PATH: that claude, as main runs it, and no install",
    () => {
      const r = run(resolve, [claudeBin, standIns, hostBin], { PIN: pin });
      expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
      expect(r.code).toBe(0);
      expect(r.facts.get("claude_bin")).toBe(join(claudeBin, "claude"));
      expect(records(r, "npm")).toEqual([]);
      expect(existsSync(join(r.run, "work", "claude-code"))).toBe(false);
    },
    slow
  );
});

host.describe("the real gh the daemon's PATH starts with (lib/rig.sh's real_bin_path)", () => {
  const link = `realbin=$(real_bin_path "$work/realbin" gh)
fact realbin "$realbin"
fact gh "$(readlink "$realbin/gh")"`;

  test(
    "with a mise that pins no gh, as in a Legion issue pod: the first gh on PATH that is the program itself, past a wrapper script",
    () => {
      const r = run(link, [wrapperBin, realBin, standIns, hostBin]);
      expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
      expect(r.code).toBe(0);
      expect(records(r, "mise")).toEqual(["which gh"]);
      expect(r.facts.get("realbin")).toBe(join(r.run, "work", "realbin"));
      expect(r.facts.get("gh")).toBe(realpathSync(join(realBin, "gh")));
      expect(records(r, "gh-wrapper")).toEqual([]);
    },
    slow
  );

  test(
    "with a mise that pins gh: the gh mise names, as before, ahead of every gh on PATH",
    () => {
      const r = run(link, [wrapperBin, realBin, standIns, hostBin], {
        STAND_IN_MISE_WHICH: miseGh,
      });
      expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
      expect(r.code).toBe(0);
      expect(records(r, "mise")).toEqual(["which gh"]);
      expect(r.facts.get("gh")).toBe(miseGh);
    },
    slow
  );

  test(
    "with a mise that pins no gh and no gh on PATH that is the program itself: refused, naming both",
    () => {
      const r = run(link, [wrapperBin, standIns, hostBin]);
      expect(r.code).toBe(1);
      const refusal = r.err.split("\n").find((line) => line.startsWith("fail: ")) ?? "";
      expect(refusal).toContain("real_bin_path: mise which gh failed");
      expect(refusal).toContain(
        `no gh on PATH is the program itself: ${join(wrapperBin, "gh")} is a script`
      );
      expect(r.facts.has("gh")).toBe(false);
    },
    slow
  );
});

host.describe("the Oh My Pi the run's panes run (resolve_omp)", () => {
  const resolve = `pin=${ompPin}
resolve_omp`;

  test(
    "with LEGION_OMP_PATH set, as in a Legion issue pod: no install of the pin, and a note naming that Oh My Pi and its version",
    () => {
      const r = run(resolve, [standIns, hostBin], { LEGION_OMP_PATH: omp });
      expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
      expect(r.code).toBe(0);
      expect(records(r, "mise")).toEqual([]);
      expect(records(r, "omp")).toEqual(["--version"]);
      expect(r.out.split("\n").filter((line) => line.startsWith("note: "))).toEqual([
        `note: Oh My Pi: LEGION_OMP_PATH=${omp} (omp/9.9.9), in place of ${ompPin}, which the run does not install`,
      ]);
    },
    slow
  );

  test(
    "with LEGION_OMP_PATH unset or empty: mise installs the pin it has no build of",
    () => {
      const unsetOrEmpty: Record<string, string>[] = [{}, { LEGION_OMP_PATH: "" }];
      for (const vars of unsetOrEmpty) {
        const r = run(resolve, [standIns, hostBin], vars);
        expect(r.err).not.toMatch(/^(FAIL|fail:)/m);
        expect(r.code).toBe(0);
        expect(records(r, "mise")).toEqual([`where ${ompPin}`, `install ${ompPin}`]);
        expect(records(r, "omp")).toEqual([]);
      }
    },
    slow
  );
});
