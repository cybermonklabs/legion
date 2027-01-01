import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { shellQuote } from "./script-functions";

const lib = import.meta.dir;
const jq = hostTool("jq");
const scratch = temporaryDirectories("airlock");
const repo = "example/widgets";
const grant = "0f8c2a5e-1b2c-4d3e-8f9a-0123456789ab";

type Run = { work: string; status: number | null; stdout: string; stderr: string };

function bash(body: string): Run {
  const work = scratch();
  if (jq === null) throw new Error("the airlock functions need jq");
  mkdirSync(join(work, "bin"));
  symlinkSync(jq, join(work, "bin", "jq"));
  const run = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail
fail() { printf 'FAIL %s\\n' "$*" >&2; exit 1; }
note() { printf 'note: %s\\n' "$*"; }
work=$1 repo=${repo}
. ${shellQuote(join(lib, "github-apps.sh"))}
. ${shellQuote(join(lib, "airlock.sh"))}
${body}`,
      "airlock",
      work,
    ],
    { env: { PATH: `${join(work, "bin")}:${process.env.PATH}`, HOME: "/operator" } }
  );
  return {
    work,
    status: run.exitCode,
    stdout: run.stdout.toString(),
    stderr: run.stderr.toString(),
  };
}

test("airlock_ttl asks one of eight lifetimes just under six hours", () => {
  const run = bash("airlock_ttl");
  expect(run.stderr).toBe("");
  expect(run.stdout).toMatch(/^2159[2-9]s\n$/);
});

test("the daemon runs inside an agent-secrets GITHUB_WRITE run narrowed to the repository", () => {
  const run = bash(`airlock_bundle=$work/airlock-bundle.pem
airlock_daemon_run "a proof runs its Legion daemon as the implement App on $repo through the airlock proxy"
printf '%s\\0' "\${airlock_run[@]}"`);
  expect(run.stderr).toBe("");
  expect(run.status).toBe(0);
  const args = run.stdout.split("\0").slice(0, -1);
  expect(args.slice(0, 4)).toEqual(["agent-secrets", "GITHUB_WRITE", "--target", repo]);
  expect(args[4]).toBe("--ttl");
  expect(args[5]).toMatch(/^2159[2-9]s$/);
  expect(args[6]).toBe("--reason");
  expect(args[7]).toContain(repo);
  expect(args[8]).toBe("--");
  expect(args.slice(9, 11)).toEqual(["sh", "-c"]);
  expect(args.slice(12)).toEqual([
    "sh",
    join(run.work, "airlock-bundle.pem"),
    join(run.work, "airlock-grant"),
  ]);

  const dir = join(run.work, `${grant}.d41d8cd9`);
  mkdirSync(dir);
  writeFileSync(join(dir, "bundle.pem"), "fixture bundle\n");
  const wrapped = Bun.spawnSync([...args.slice(9), "true"], {
    env: { PATH: process.env.PATH, GIT_SSL_CAINFO: join(dir, "bundle.pem") },
  });
  expect(wrapped.stderr.toString()).toBe("");
  expect(wrapped.exitCode).toBe(0);
  expect(readFileSync(join(run.work, "airlock-grant"), "utf8")).toBe(`${grant}\n`);
  expect(readFileSync(join(run.work, "airlock-bundle.pem"), "utf8")).toBe("fixture bundle\n");
  const bare = Bun.spawnSync([...args.slice(9), "true"], { env: { PATH: process.env.PATH } });
  expect(bare.exitCode).toBe(1);
  expect(bare.stderr.toString()).toContain("no GIT_SSL_CAINFO");
});

test("each daemon gets a guard on its grant's end, and the next guard retires the one before", () => {
  const run = bash(`daemon_pid=$$ guard_pid=
printf '%s\\n' ${grant} >"$work/airlock-grant"
cat >"$work/bin/agent-secrets" <<'EOF'
#!/bin/sh
[ "$*" = "self --json" ] || exit 2
echo '{"grants":[{"grant_id":"${grant}","expires_at":"2030-01-02T03:04:05Z"}]}'
EOF
chmod +x "$work/bin/agent-secrets"
airlock_guard() { printf '%s\\n' "$1" >>"$work/guard-ends"; exec sleep 30; }
guard_ends() {
  local i
  for ((i = 0; i < 60; i++)); do
    [ ! -f "$work/guard-ends" ] || [ "$(wc -l <"$work/guard-ends")" -lt "$1" ] || return 0
    sleep 0.05
  done
  echo "guard $1 wrote no end" >&2
  return 1
}
guard_airlock_grant
guard_ends 1
first=$guard_pid
guard_airlock_grant
guard_ends 2
for ((i = 0; i < 60; i++)); do kill -0 "$first" 2>/dev/null || break; sleep 0.05; done
if kill -0 "$first" 2>/dev/null; then echo "first guard alive"; else echo "first guard gone"; fi
if kill -0 "$guard_pid" 2>/dev/null; then echo "second guard alive"; else echo "second guard gone"; fi
retire_airlock_guard
echo "guard_pid=[$guard_pid]"`);
  expect(run.stderr).toBe("");
  expect(run.status).toBe(0);
  expect(existsSync(join(run.work, "guard-ends"))).toBe(true);
  expect(readFileSync(join(run.work, "guard-ends"), "utf8")).toBe("1893553445\n1893553445\n");
  expect(run.stdout).toContain(`the daemon's airlock grant ${grant} ends at 2030-01-02T03:04:05Z`);
  expect(run.stdout).toContain("first guard gone");
  expect(run.stdout).toContain("second guard alive");
  expect(run.stdout).toContain("guard_pid=[]");
}, 60_000);

test("a grant that is not among the session's live grants fails the guard's start, naming it", () => {
  const run = bash(`printf '%s\\n' ${grant} >"$work/airlock-grant"
printf '#!/bin/sh\\necho %s\\n' "'{\\"grants\\":[]}'" >"$work/bin/agent-secrets" && chmod +x "$work/bin/agent-secrets"
guard_airlock_grant
echo "the guard started"`);
  expect(run.stdout).not.toContain("the guard started");
  expect(run.status).toBe(1);
  expect(run.stderr).toContain(
    `the daemon's airlock grant ${grant} is not among this session's live grants`
  );
});

test("with no guard, retire_airlock_guard does nothing", () => {
  const run = bash(`guard_pid=
retire_airlock_guard
echo "guard_pid=[$guard_pid]"`);
  expect(run.stderr).toBe("");
  expect(run.status).toBe(0);
  expect(run.stdout).toBe("guard_pid=[]\n");
});

const guardOn = (line: string) => `evidence=$work/evidence daemon_pid=4242 ptoken=pt
mkdir -p "$evidence/logs" && printf '%s\\n' 'daemon: serving' ${shellQuote(line)} >"$evidence/logs/daemon.log"
stop_pid() { printf 'stopped %s\\n' "$1" >>"$work/stopped"; }
printf '#!/bin/sh\\nexit 0\\n' >"$work/bin/tmux" && chmod +x "$work/bin/tmux"
sleep() {
  [ "$1" = 10 ] || exit 2
  printf 'no violation\\n' >"$work/guard-read"
  exit 0
}
(airlock_guard 1893553445)
if [ -f "$evidence/pane-endpoint-violation.txt" ]; then
  cat "$evidence/pane-endpoint-violation.txt"
else
  cat "$work/guard-read"
fi
cat "$work/stopped" 2>/dev/null || :`;

for (const line of [
  "github: POST /repos/example/widgets/pulls/7/reviews: 403 airlock: this request still carries a placeholder after the swap - one no live grant of this session swaps on this host (answer 01JABC)",
  "github: GET /repos/example/widgets/pulls/7: 407 airlock: the grant of this request has ended; ask for a new grant (answer 01JDEF)",
  'Get "https://api.github.com/x": Proxy Authentication Required',
  "fatal: unable to access 'https://github.com/example/widgets.git/': CONNECT tunnel failed, response 407",
]) {
  test(`the guard ends the daemon at an airlock refusal: ${line.slice(0, 60)}`, () => {
    const run = bash(guardOn(line));
    expect(run.stdout).toBe(
      `the airlock refused a GitHub call of the daemon's, so the run ended its daemon and panes: ${line}\nstopped 4242\n`
    );
  });
}

for (const line of [
  "github: GET /repos/example/widgets: 503 airlock: the broker could not read this grant just now; make the call again",
  "daemon: the reviewer posted a COMMENT on example/widgets#7",
]) {
  test(`the guard lets the daemon run past an answer that is no refusal: ${line.slice(0, 60)}`, () => {
    expect(bash(guardOn(line)).stdout).toBe("no violation\n");
  });
}

test("the guard ends the daemon five minutes before its grant ends", () => {
  const run = bash(`evidence=$work/evidence daemon_pid=4242 ptoken=pt
mkdir -p "$evidence/logs" && : >"$evidence/logs/daemon.log"
stop_pid() { printf 'stopped %s\\n' "$1" >>"$work/stopped"; }
printf '#!/bin/sh\\nexit 0\\n' >"$work/bin/tmux" && chmod +x "$work/bin/tmux"
(airlock_guard "$(($(date +%s) + 299))")
cat "$evidence/pane-endpoint-violation.txt" "$work/stopped"`);
  expect(run.stderr).toBe("");
  expect(run.stdout).toContain("so the run ended its daemon and panes five minutes before it\n");
  expect(run.stdout).toEndWith("stopped 4242\n");
});

test("the proxy route's App block gives both roles the implement App through the airlock's two profiles", () => {
  const run =
    bash(`implement_app_id=5341240 implement_app_secret=LEGION_IMPLEMENT_APP github_apps_read=(implement)
github_apps_client_preamble='unset AGENT_SECRETS_URL; '
write_github_apps --proxy "$repo" implement review
cat "$work/github-apps.yaml"`);
  expect(run.stderr).toBe("");
  expect(run.status).toBe(0);
  const config = Bun.YAML.parse(run.stdout) as { github_apps: Record<string, unknown> };
  expect(Object.keys(config.github_apps).sort()).toEqual(["implement", "one_app_for_both_roles"]);
  expect(config.github_apps.one_app_for_both_roles).toBe(true);
  const implement = config.github_apps.implement as { app_id: string; token_command: string };
  expect(implement.app_id).toBe("5341240");
  expect(implement.token_command).toStartWith("unset AGENT_SECRETS_URL; ");
  expect(implement.token_command).toContain("P=GITHUB_WRITE;");
  expect(implement.token_command).toContain("P=GITHUB_READ;");
  expect(implement.token_command).toContain(`--target '${repo}'`);
  expect(implement.token_command).not.toContain("LEGION_IMPLEMENT_APP");
});
