import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions, shellQuote } from "./lib/script-functions";

const lib = join(import.meta.dir, "lib");
const script = join(import.meta.dir, "single-node-acceptance.sh");
const functions = scriptFunctions(script, join(lib, "rig-services.sh"));
const jq = hostTool("jq");
const scratch = temporaryDirectories("single-node-github-route");
const repo = "example/widgets";
const project = "SNTEST1234";
const grant = "0f8c2a5e-1b2c-4d3e-8f9a-0123456789ab";

type Run = { work: string; status: number | null; stdout: string; stderr: string };

function bash(body: string, env: Record<string, string> = {}): Run {
  const work = scratch();
  if (jq === null) throw new Error("the GitHub route's functions need jq");
  mkdirSync(join(work, "bin"));
  symlinkSync(jq, join(work, "bin", "jq"));
  const airlock = join(lib, "airlock.sh");
  const run = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail
fail() { printf 'FAIL %s\\n' "$*" >&2; exit 1; }
note() { printf 'note: %s\\n' "$*"; }
work=$1 repo=${repo} project=${project}
. ${shellQuote(join(lib, "github-apps.sh"))}
. ${shellQuote(airlock)}
${functions("github_uses_airlock")}
${body}`,
      "github-route",
      work,
    ],
    { env: { PATH: `${join(work, "bin")}:${process.env.PATH}`, HOME: "/operator", ...env } }
  );
  return {
    work,
    status: run.exitCode,
    stdout: run.stdout.toString(),
    stderr: run.stderr.toString(),
  };
}

const chosen = `${functions("read_github_route")}
read_github_route
printf '%s|%s|%s|%s|%s|%s|%s\\n' "$github_route" "$implement_app_id" "$implement_app_secret" \\
  "$review_app_id" "$review_app_secret" "$verdict_app_id" "\${github_apps_read[*]-}"`;

test("with neither review input the run takes the proxy route, where the implement App is the verdict App", () => {
  const run = bash(chosen);
  expect(run.stderr).toBe("");
  expect(run.status).toBe(0);
  expect(run.stdout).toBe("proxy|5341240|LEGION_IMPLEMENT_APP|||5341240|implement\n");
});

test("with both review inputs the run takes the broker route, where the review App is the verdict App", () => {
  const run = bash(chosen, {
    SINGLE_NODE_REVIEW_APP_ID: "5341243",
    SINGLE_NODE_REVIEW_APP_SECRET: "LEGION_REVIEW_APP",
  });
  expect(run.stderr).toBe("");
  expect(run.status).toBe(0);
  expect(run.stdout).toBe(
    "broker|5341240|LEGION_IMPLEMENT_APP|5341243|LEGION_REVIEW_APP|5341243|\n"
  );
});

test("the release transport refuses to send direct credentials through a proxy", () => {
  const run = bash(chosen, {
    SINGLE_NODE_PROXY_TRANSPORT: "release",
    HTTPS_PROXY: "http://127.0.0.1:1234",
  });
  expect(run.status).toBe(1);
  expect(run.stderr).toContain("needs direct access to GitHub with no HTTPS proxy");
});

for (const [given, missing, value] of [
  ["SINGLE_NODE_REVIEW_APP_ID", "SINGLE_NODE_REVIEW_APP_SECRET", "918273645"],
  ["SINGLE_NODE_REVIEW_APP_SECRET", "SINGLE_NODE_REVIEW_APP_ID", "UNPRINTED_REVIEW_PROFILE"],
] as const) {
  test(`${given} without ${missing} is refused by name, without its value`, () => {
    const run = bash(chosen, { [given]: value });
    expect(run.status).toBe(1);
    expect(run.stdout).toBe("");
    expect(run.stderr).toStartWith(`FAIL ${given} is set and ${missing} is not`);
    expect(run.stderr).not.toContain(value);
  });
}

test("the proxy route refuses SINGLE_NODE_IMPLEMENT_APP_SECRET, which nothing there reads, without its value", () => {
  const run = bash(chosen, { SINGLE_NODE_IMPLEMENT_APP_SECRET: "UNPRINTED_IMPLEMENT_PROFILE" });
  expect(run.status).toBe(1);
  expect(run.stdout).toBe("");
  expect(run.stderr).toStartWith("FAIL SINGLE_NODE_IMPLEMENT_APP_SECRET is set");
  expect(run.stderr).not.toContain("UNPRINTED_IMPLEMENT_PROFILE");
});

test("each route's note names its Apps and broker profiles", () => {
  const body = `${functions("read_github_route")}
${functions("note_github_route")}
implement_app_login=legion-implementer review_app_login=legion-reviewer proof_human='sjawhar-agent[bot]' ci_delivery=1
read_github_route
[ "$github_route" = broker ] || review_app_login=$implement_app_login
note_github_route`;
  const proxy = bash(body);
  expect(proxy.stderr).toBe("");
  expect(proxy.stdout).toBe(
    "note: GitHub, on the proxy route: the implement and the review role both act as legion-implementer (app id 5341240) through the secrets broker's airlock proxy, a write with the placeholder of the profile GITHUB_WRITE and a read-only request with that of GITHUB_READ, each narrowed to example/widgets, and scratch Dispatch reads example/widgets through GITHUB_READ; the proof human sjawhar-agent[bot] acts through the driver's gh\n"
  );
  const broker = bash(body, {
    SINGLE_NODE_REVIEW_APP_ID: "5341243",
    SINGLE_NODE_REVIEW_APP_SECRET: "LEGION_REVIEW_APP",
  });
  expect(broker.stderr).toBe("");
  expect(broker.stdout).toBe(
    "note: GitHub, on the broker route: the implement role acts as legion-implementer (app id 5341240) through the broker's release of its github-app secret LEGION_IMPLEMENT_APP, the review role as legion-reviewer (app id 5341243) through LEGION_REVIEW_APP, each with _READ appended for a read-only request, and scratch Dispatch reads example/widgets through LEGION_IMPLEMENT_APP_READ; the proof human sjawhar-agent[bot] acts through the driver's gh\n"
  );
});

const commentReviews = (reviews: Record<string, unknown[]>, pulls: unknown) => {
  const files = Object.entries(reviews)
    .map(
      ([pull, rows]) =>
        `printf '%s\\n' ${rows.map((row) => shellQuote(JSON.stringify(row))).join(" ") || "''"} | sed '/^$/d' >"$work/reviews-${pull}"`
    )
    .join("\n");
  return `review_app_login=legion-implementer
printf '%s' ${shellQuote(JSON.stringify({ pulls }))} >"$work/inventory.json"
${files}
cat >"$work/bin/gh" <<'EOF'
#!/bin/sh
[ "$1 $2 $4 $5" = "api --paginate --jq .[]" ] || exit 2
pull=\${3#repos/example/widgets/pulls/}; pull=\${pull%%/*}
cat "$work/reviews-$pull"
EOF
sed -i "s|\\$work|$work|" "$work/bin/gh" && chmod +x "$work/bin/gh"
${functions("proxy_comment_reviews")}
proxy_comment_reviews "$work/inventory.json"`;
};
const commented = {
  user: { login: "legion-implementer" },
  state: "COMMENTED",
  body: "Passes.",
};

test("on the proxy route each merged pull request must show the review App's COMMENT on GitHub", () => {
  const run = bash(
    commentReviews({ 7: [commented], 8: [{ ...commented, state: "APPROVED" }, commented] }, [7, 8])
  );
  expect(run.stderr).toBe("");
  expect(run.status).toBe(0);
  expect(run.stdout).toBe(
    "GitHub shows a COMMENT review by legion-implementer on example/widgets#7 and #8\n"
  );
});

for (const [name, reviews, pulls, says] of [
  [
    "no review",
    { 7: [commented], 8: [] },
    [7, 8],
    "GitHub shows no COMMENT review by legion-implementer on example/widgets#8",
  ],
  [
    "another account's comment",
    { 7: [commented], 8: [{ ...commented, user: { login: "someone" } }] },
    [7, 8],
    "GitHub shows no COMMENT review by legion-implementer on example/widgets#8",
  ],
  [
    "one pull request",
    { 7: [commented] },
    [7],
    "the run's capture names 1 pull request(s), not the 2 merged ones",
  ],
  [
    "a thread reply's empty review",
    { 7: [commented], 8: [{ ...commented, body: "" }] },
    [7, 8],
    "GitHub shows no COMMENT review by legion-implementer on example/widgets#8",
  ],
  [
    "a review whose body is blank",
    { 7: [commented], 8: [{ ...commented, body: " \n\t" }] },
    [7, 8],
    "GitHub shows no COMMENT review by legion-implementer on example/widgets#8",
  ],
  [
    "an unreadable capture",
    {},
    null,
    "the run's capture names 0 pull request(s), not the 2 merged ones",
  ],
] as const) {
  test(`the proxy route's comment review check fails on ${name}`, () => {
    const run = bash(commentReviews(reviews as Record<string, unknown[]>, pulls));
    expect(run.status).toBe(1);
    expect(run.stdout).toBe(`${says}\n`);
  });
}

const rig = `port_daemon=4100 state=$work/state pin=omp-pin listener_host=127.0.0.2 port_listener=4101
nats_host=127.0.0.2 port_nats=4102 port_dispatch=4103 model_base_url= tree_stop_cap=3
airlock_bundle=$work/airlock-bundle.pem dispatch_broker_client_preamble='unset AGENT_SECRETS_URL; '
pg_dsn() { printf 'postgres://fixture/%s\\n' "$1"; }
${functions("role_app_entry")}
${functions("write_role_apps")}
${functions("scratch_legion_config")}
${functions("scratch_pane_env")}
${functions("write_legion_config")}
write_role_apps
write_legion_config
cat "$work/legion.yaml"`;

type Config = {
  admission_cap: number;
  projects: Record<string, unknown>;
  github_apps: Record<string, unknown>;
  runtime: { tmux: { pane_env: Record<string, string> } };
};

test("on the proxy route legion.yaml gives both roles the implement App through the airlock, review_on_github: comment and the panes the airlock's bundle", () => {
  const run =
    bash(`github_route=proxy implement_app_id=5341240 implement_app_secret=LEGION_IMPLEMENT_APP
review_app_id= review_app_secret= github_apps_read=(implement) scenario=tree-stop
${rig}`);
  expect(run.stderr).toBe("");
  expect(run.status).toBe(0);
  const config = Bun.YAML.parse(run.stdout) as Config;
  expect(config.admission_cap).toBe(3);
  expect(config.projects[project]).toEqual({ review_on_github: "comment" });
  expect(config.runtime.tmux.pane_env.GIT_SSL_CAINFO).toBe(join(run.work, "airlock-bundle.pem"));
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

test("the release transport uses one App with direct tokens and no Airlock bundle", () => {
  const run = bash(
    `github_route=proxy implement_app_id=5341240 implement_app_secret=LEGION_IMPLEMENT_APP
review_app_id= review_app_secret= github_apps_read=(implement) scenario=two-merges
${rig}`,
    { SINGLE_NODE_PROXY_TRANSPORT: "release" }
  );
  expect(run.stderr).toBe("");
  expect(run.status).toBe(0);
  const config = Bun.YAML.parse(run.stdout) as Config;
  expect(config.projects[project]).toEqual({ review_on_github: "comment" });
  expect(config.runtime.tmux.pane_env.GIT_SSL_CAINFO).toBeUndefined();
  expect(Object.keys(config.github_apps).sort()).toEqual(["implement", "one_app_for_both_roles"]);
  expect(config.github_apps.one_app_for_both_roles).toBe(true);
  const implement = config.github_apps.implement as { app_id: string; token_command: string };
  expect(implement.app_id).toBe("5341240");
  expect(implement.token_command).toContain(
    `LEGION_IMPLEMENT_APP\${LEGION_GITHUB_READ_ONLY:+_READ}`
  );
  expect(implement.token_command).toContain(`--target '${repo}'`);
  expect(implement.token_command).not.toContain("GITHUB_WRITE");
});

for (const [scenario, verdict, reviewSetting] of [
  ["two-merges", "refused", {}],
  ["two-merges", "two-merges", { review_on_github: "comment" }],
  ["counter-control", "", { review_on_github: "comment" }],
  ["relay-control", "", { review_on_github: "comment" }],
  ["tree-stop", "", { review_on_github: "comment" }],
] as const) {
  test(`the proxy route writes the review setting for ${scenario}${verdict ? ` --expect ${verdict}` : ""}`, () => {
    const run = bash(
      `github_route=proxy implement_app_id=5341240 implement_app_secret=LEGION_IMPLEMENT_APP
review_app_id= review_app_secret= github_apps_read=(implement) scenario=${scenario} expect='${verdict}'
${rig}`,
      { SINGLE_NODE_PROXY_TRANSPORT: "release" }
    );
    expect(run.stderr).toBe("");
    expect(run.status).toBe(0);
    const config = Bun.YAML.parse(run.stdout) as Config;
    expect(config.projects[project]).toEqual(reviewSetting);
    expect(config.github_apps.one_app_for_both_roles).toBe(true);
  });
}

test("on the broker route legion.yaml keeps two Apps through their broker secrets and no airlock setting", () => {
  const run =
    bash(`github_route=broker implement_app_id=5341240 implement_app_secret=LEGION_IMPLEMENT_APP
review_app_id=5341243 review_app_secret=LEGION_REVIEW_APP scenario=two-merges
${rig}`);
  expect(run.stderr).toBe("");
  expect(run.status).toBe(0);
  const config = Bun.YAML.parse(run.stdout) as Config;
  expect(config.admission_cap).toBe(1);
  expect(config.projects[project]).toEqual({});
  expect(config.runtime.tmux.pane_env.GIT_SSL_CAINFO).toBeUndefined();
  expect(Object.keys(config.github_apps).sort()).toEqual(["implement", "review"]);
  const review = config.github_apps.review as { app_id: string; token_command: string };
  expect(review.app_id).toBe("5341243");
  expect(review.token_command).toContain(`P=LEGION_REVIEW_APP\${LEGION_GITHUB_READ_ONLY:+_READ}`);
});

const daemon = `kit=/kit omp_home=/omp profile=fixture state=/state realbin=/realbin rig_path=/usr/bin
airlock_bundle=$work/airlock-bundle.pem app_key_unsets=() session_unsets=(-u PI_SESSION_FILE)
dispatch_broker_daemon_env=(AGENT_SECRETS_URL=http://127.0.0.1:9/fake-broker AGENT_SECRETS_MACHINE_IDENTITY=kubernetes)
legion_path() { printf '%s/bin:%s' "$1" "$2"; }
start_kept() { printf '%s\\0' "$@"; }
${functions("launch_daemon")}
launch_daemon`;

function argv(run: Run): string[] {
  expect(run.stderr).toBe("");
  expect(run.status).toBe(0);
  return run.stdout.split("\0").slice(0, -1);
}

test("on the proxy route the daemon runs inside an agent-secrets GITHUB_WRITE run narrowed to the repository, with the run's broker trade inside it", () => {
  const run = bash(`github_route=proxy\n${daemon}`);
  const args = argv(run);
  const at = args.indexOf("agent-secrets");
  expect(at).toBeGreaterThan(-1);
  expect(args.slice(at + 1, at + 4)).toEqual(["GITHUB_WRITE", "--target", repo]);
  expect(args[at + 4]).toBe("--ttl");
  expect(args[at + 5]).toMatch(/^2159[2-9]s$/);
  expect(args[at + 6]).toBe("--reason");
  expect(args[at + 7]).toContain(repo);
  const end = args.indexOf("--", at);
  expect(args.slice(end + 1, end + 3)).toEqual(["sh", "-c"]);
  expect(args.slice(end + 4, end + 7)).toEqual([
    "sh",
    join(run.work, "airlock-bundle.pem"),
    join(run.work, "airlock-grant"),
  ]);
  expect(args.slice(end + 7)).toEqual([
    "env",
    "AGENT_SECRETS_URL=http://127.0.0.1:9/fake-broker",
    "AGENT_SECRETS_MACHINE_IDENTITY=kubernetes",
    "/kit/legion",
    "start",
    "--config",
    join(run.work, "legion.yaml"),
  ]);
  expect(args.slice(0, at)).not.toContain("AGENT_SECRETS_URL=http://127.0.0.1:9/fake-broker");

  const dir = join(run.work, `${grant}.d41d8cd9`);
  mkdirSync(dir);
  writeFileSync(join(dir, "bundle.pem"), "fixture bundle\n");
  const wrapped = Bun.spawnSync([...args.slice(end + 1, end + 7), "true"], {
    env: { PATH: process.env.PATH, GIT_SSL_CAINFO: join(dir, "bundle.pem") },
  });
  expect(wrapped.stderr.toString()).toBe("");
  expect(wrapped.exitCode).toBe(0);
  expect(readFileSync(join(run.work, "airlock-grant"), "utf8")).toBe(`${grant}\n`);
  expect(readFileSync(join(run.work, "airlock-bundle.pem"), "utf8")).toBe("fixture bundle\n");
  const bare = Bun.spawnSync([...args.slice(end + 1, end + 7), "true"], {
    env: { PATH: process.env.PATH },
  });
  expect(bare.exitCode).toBe(1);
  expect(bare.stderr.toString()).toContain("no GIT_SSL_CAINFO");
});

test("on the broker route the daemon starts with no airlock run", () => {
  const args = argv(bash(`github_route=broker\n${daemon}`));
  expect(args).not.toContain("agent-secrets");
  expect(args).toContain("AGENT_SECRETS_URL=http://127.0.0.1:9/fake-broker");
  expect(args.slice(-4)).toEqual(["/kit/legion", "start", "--config", expect.any(String)]);
});

test("the release transport starts the daemon without an Airlock grant", () => {
  const args = argv(
    bash(`github_route=proxy\n${daemon}`, { SINGLE_NODE_PROXY_TRANSPORT: "release" })
  );
  expect(args).not.toContain("agent-secrets");
  expect(args).toContain("AGENT_SECRETS_URL=http://127.0.0.1:9/fake-broker");
  expect(args.slice(-4)).toEqual(["/kit/legion", "start", "--config", expect.any(String)]);
});

test("the pinned role fixtures launch without the inherited Oh My Pi wrapper", () => {
  for (const scenario of ["v-own-work", "v-forward-judge"]) {
    const args = argv(
      bash(`github_route=proxy scenario=${scenario}\n${daemon}`, {
        LEGION_OMP_PATH: "/host/omp-wrapper",
      })
    );
    const override = args.indexOf("LEGION_OMP_PATH");
    expect(override).toBeGreaterThan(0);
    expect(args[override - 1]).toBe("-u");
    expect(override).toBeLessThan(args.indexOf("agent-secrets"));
  }
  expect(argv(bash(`github_route=proxy scenario=two-merges\n${daemon}`))).not.toContain(
    "LEGION_OMP_PATH"
  );
});

test("the pinned role fixture keeps the Git wrappers ahead of the native review Git", () => {
  for (const scenario of ["v-own-work", "v-forward-judge"]) {
    const args = argv(
      bash(`github_route=proxy scenario=${scenario} review_git_dir=/usr/lib/git-core\n${daemon}`)
    );
    expect(args).toContain("PATH=/state/bin:/realbin:/usr/bin:/usr/lib/git-core");
    expect(args).not.toContain("LEGION_GIT_PATH=/usr/lib/git-core/git");
  }
  expect(argv(bash(`github_route=proxy scenario=two-merges\n${daemon}`))).toContain(
    "PATH=/state/bin:/realbin:/usr/bin"
  );
});

test("on the proxy route each daemon that serves gets an airlock guard on its grant's end", () => {
  const run = bash(`github_route=proxy daemon_pid=$$ port_daemon=4100 guard_pid=
printf '%s\\n' ${grant} >"$work/airlock-grant"
cat >"$work/bin/agent-secrets" <<'EOF'
#!/bin/sh
[ "$*" = "self --json" ] || exit 2
echo '{"grants":[{"grant_id":"${grant}","expires_at":"2030-01-02T03:04:05Z"}]}'
EOF
chmod +x "$work/bin/agent-secrets"
await_start() { :; }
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
${functions("await_daemon_health")}
await_daemon_health
guard_ends 1
first=$guard_pid
await_daemon_health
guard_ends 2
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
});

test("a guard that already ended the daemon stops the next runner call before it starts", () => {
  const run = bash(
    `evidence=$work/evidence relay_pid= runner_active= runner_active_dir= root=/root dispatch_base=http://127.0.0.1:9
mkdir -p "$evidence" && printf token >"$work/dispatch-token"
printf '#!/bin/sh\\n: >"%s/runner-started"\\n' "$work" >"$work/bin/bun" && chmod +x "$work/bin/bun"
printf 'the daemon grant ends soon\\n' >"$evidence/pane-endpoint-violation.txt"
true &
guard_pid=$!
wait "$guard_pid"
${functions("runner_in")}
runner_in "$work/run" capture
echo "the runner returned"`
  );
  expect(run.stdout).not.toContain("the runner returned");
  expect(run.status).toBe(1);
  expect(run.stderr).toContain("ABORT");
  expect(run.stderr).toContain("the daemon grant ends soon");
  expect(existsSync(join(run.work, "runner-started"))).toBe(false);
});

test("a guard that ends the daemon ends the runner's wait at once, naming why", () => {
  const run = bash(
    `evidence=$work/evidence relay_pid= runner_active= runner_active_dir= root=/root dispatch_base=http://127.0.0.1:9
mkdir -p "$evidence" && printf token >"$work/dispatch-token"
printf '#!/bin/sh\\nexec sleep 3\\n' >"$work/bin/bun" && chmod +x "$work/bin/bun"
trap '[ -z "$runner_active" ] || kill "$runner_active" 2>/dev/null || :' EXIT
(sleep 0.2; printf 'the airlock refused a GitHub call of the daemon\\n' >"$evidence/pane-endpoint-violation.txt") &
guard_pid=$!
${functions("runner_in")}
runner_in "$work/run" watch
echo "the runner returned"`
  );
  expect(run.stdout).not.toContain("the runner returned");
  expect(run.status).toBe(1);
  expect(run.stderr).toContain("the airlock refused a GitHub call of the daemon");
});

test("a runner call that ends after the guard wrote why fails, while the guard still runs", () => {
  const run = bash(
    `evidence=$work/evidence relay_pid= runner_active= runner_active_dir= root=/root dispatch_base=http://127.0.0.1:9
mkdir -p "$evidence" && printf token >"$work/dispatch-token"
printf '#!/bin/sh\\nsleep 0.6\\n' >"$work/bin/bun" && chmod +x "$work/bin/bun"
(sleep 0.2; printf 'the airlock refused a GitHub call of the daemon\\n' >"$evidence/pane-endpoint-violation.txt"; exec sleep 5) >/dev/null 2>&1 &
guard=$!
guard_pid=$guard
trap 'echo "the teardown sees guard \${guard_pid:-none}"; kill "$guard" 2>/dev/null || :' EXIT
${functions("runner_in")}
runner_in "$work/run" capture
echo "the runner returned"`
  );
  expect(run.stdout).not.toContain("the runner returned");
  expect(run.stdout).toMatch(/^the teardown sees guard [0-9]+\n$/);
  expect(run.status).toBe(1);
  expect(run.stderr).toContain("ABORT");
  expect(run.stderr).toContain("the airlock refused a GitHub call of the daemon");
});

test("a run whose guard wrote why ends with ABORT, not PASS", () => {
  const fired = bash(`evidence=$work/evidence
mkdir -p "$evidence" && printf 'the airlock refused a GitHub call of the daemon\\n' >"$evidence/pane-endpoint-violation.txt"
${functions("abort_if_guard_ended")}
abort_if_guard_ended
echo "no abort"`);
  expect(fired.status).toBe(1);
  expect(fired.stdout).toBe("");
  expect(fired.stderr).toBe("FAIL ABORT: the airlock refused a GitHub call of the daemon\n");
  const quiet = bash(`evidence=$work/evidence
mkdir -p "$evidence" && : >"$evidence/pane-endpoint-violation.txt"
${functions("abort_if_guard_ended")}
abort_if_guard_ended
echo "no abort"`);
  expect(quiet.stderr).toBe("");
  expect(quiet.stdout).toBe("no abort\n");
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

for (const [given, allowed] of [
  ["sjawhar/legion-smoke", true],
  ["sjawhar/legion", false],
  ["example/widgets", false],
] as const) {
  test(`SINGLE_NODE_REPOSITORY ${given} is ${allowed ? "taken" : "refused"}`, () => {
    const run = bash(`repo=${given}
${functions("check_repository")}
check_repository
echo taken`);
    if (allowed) {
      expect(run.stderr).toBe("");
      expect(run.stdout).toBe("taken\n");
    } else {
      expect(run.status).toBe(1);
      expect(run.stdout).toBe("");
      expect(run.stderr).toBe(
        `FAIL SINGLE_NODE_REPOSITORY is ${given}: this rehearsal opens, merges and deletes GitHub objects only on sjawhar/legion-smoke\n`
      );
    }
  });
}

const fixtureDispatch = `scenario=\${scenario:-two-merges} ci_delivery=1 bun_bin=/bun root=/root kit=/kit broker_state_home=/broker-state
evidence=$work/evidence implement_app_secret=LEGION_IMPLEMENT_APP
openssl() {
  case $1 in
    genpkey) printf 'fixture key' ;;
    pkey) cat >/dev/null && : >"$work/dispatch-app-public.pem" ;;
  esac
}
start_process() { local name=$1; shift; printf '%s\\0' "$@" >"$work/$name.argv"; printf '%s' "$XDG_STATE_HOME" >"$work/$name.state"; printf -v "\${name}_pid" %s 1; }
await_start() { :; }
report_port() { printf '4242\\n'; }
start_scratch_dispatch() { printf '%s' "$DISPATCH_GITHUB_API_BASE" >"$work/api-base"; printf '%s\\n' "$@" >"$work/dispatch.args"; }
${functions("start_fixture_dispatch")}
start_fixture_dispatch`;

function adapter(run: Run): string[] {
  expect(run.stderr).toBe("");
  expect(run.status).toBe(0);
  expect(readFileSync(join(run.work, "api-base"), "utf8")).toBe("http://127.0.0.1:4242");
  expect(readFileSync(join(run.work, "dispatch_github.state"), "utf8")).toBe("/broker-state");
  return readFileSync(join(run.work, "dispatch_github.argv"), "utf8").split("\0").slice(0, -1);
}

test("on the proxy route scratch Dispatch reads GitHub through the adapter inside an agent-secrets GITHUB_READ run", () => {
  const run = bash(`github_route=proxy\n${fixtureDispatch}`);
  const args = adapter(run);
  expect(args.slice(0, 5)).toEqual(["agent-secrets", "GITHUB_READ", "--target", repo, "--ttl"]);
  expect(args[5]).toMatch(/^2159[2-9]s$/);
  expect(args[6]).toBe("--reason");
  expect(args.slice(8)).toEqual([
    "--",
    "/bun",
    "/root/scripts/e2e/lib/single-node-dispatch-github.ts",
    "--airlock",
    repo,
    "GITHUB_READ",
    join(run.work, "dispatch-app-public.pem"),
  ]);
});

test("scratch Dispatch writes held plan fields only in the role fixtures", () => {
  for (const scenario of ["two-merges", "v-forward-judge", "v-own-work"]) {
    const run = bash(`github_route=proxy scenario=${scenario}\n${fixtureDispatch}`);
    adapter(run);
    const expected = ["/kit/envoy-dispatch"];
    if (scenario !== "two-merges") expected.push("DISPATCH_CREATE_HELD_PLAN_FIELDS=on");
    expect(readFileSync(join(run.work, "dispatch.args"), "utf8").trimEnd().split("\n")).toEqual(
      expected
    );
  }
});

test("on the broker route scratch Dispatch reads GitHub through the implement App's direct read profile", () => {
  const run = bash(`github_route=broker\n${fixtureDispatch}`);
  expect(adapter(run)).toEqual([
    "/bun",
    "/root/scripts/e2e/lib/single-node-dispatch-github.ts",
    repo,
    "LEGION_IMPLEMENT_APP_READ",
    join(run.work, "dispatch-app-public.pem"),
  ]);
});

test("the release transport starts the Dispatch adapter in renewable release mode", () => {
  const run = bash(`github_route=proxy\n${fixtureDispatch}`, {
    SINGLE_NODE_PROXY_TRANSPORT: "release",
  });
  expect(adapter(run)).toEqual([
    "/bun",
    "/root/scripts/e2e/lib/single-node-dispatch-github.ts",
    repo,
    "LEGION_IMPLEMENT_APP_READ",
    join(run.work, "dispatch-app-public.pem"),
  ]);
});
