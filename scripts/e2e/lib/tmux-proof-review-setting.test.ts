import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "./script-functions";

const jq = hostTool("jq");
const scratch = temporaryDirectories("tmux-proof-review-setting");
const functions = scriptFunctions(join(import.meta.dir, "tmux-proof.sh"));
const reason =
  "the reviewer cannot yet send its verdict at its completion (INFRA-4192, task t-w-verdict), and at comment no review of the review App decides a round, so every round would stay undecided; write approve or remove the key";
const answers = {
  "refuses-comment": `legion config check: projects[0].review_on_github: comment is refused by this release: ${reason}`,
  quoted:
    "legion config check: instructions: /runs/review_on_github: comment is refused by this release: x/instructions.md: no such file or directory",
  other: "legion config check: nats_urls[0]: nats://127.0.0.1:3 names no server",
};
type Answer = keyof typeof answers | "ok";

const stubLegion = `#!/usr/bin/env bash
printf '%s\\n' "$*" >>"$STUB_CALLS"
[ "$1 $2 $3" = "config check --config" ] || { echo "stub legion: unexpected call: $*" >&2; exit 64; }
if [ "$STUB_ANSWER" = ok ] || { [ "$STUB_ANSWER" = refuses-comment ] && ! grep -q 'review_on_github: comment' "$4"; }; then
  echo "Config OK: project=MT1"
  exit 0
fi
printf '%s\\n' "$STUB_SAYS" >&2
exit 1
`;

let writerHelper = "";
try {
  writerHelper = functions("write_legion_yaml");
} catch {}

type Written = {
  config: {
    projects: Record<string, Record<string, string>>;
    linger_hours: number;
    runtime: { tmux: { pane_env: Record<string, string> } };
  };
  calls: string[];
  notes: string;
};

function writeConfig(route: "proxy" | "native", answer: Answer): Written {
  const work = scratch();
  if (jq === null) throw new Error("write_legion_config needs jq");
  mkdirSync(join(work, "bin"));
  symlinkSync(jq, join(work, "bin", "jq"));
  writeFileSync(join(work, "github-apps.yaml"), "github_apps: {}\n");
  writeFileSync(join(work, "legion"), stubLegion, { mode: 0o755 });
  const run = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -Eeuo pipefail
shopt -s inherit_errexit
trap 'printf "ERR trap: line %s exited %s: %s\\n" "$LINENO" "$?" "$BASH_COMMAND" >&2' ERR
work=$1 github_route=$2 state=$1/state project=MT1 port_daemon=1 pin=20261226 port_listener=2
nats_host=127.0.0.1 port_nats=3 port_dispatch=4 airlock_bundle=$1/airlock/ca-bundle.pem linger_hours=72
pg_dsn() { printf 'postgresql:///%s\\n' "$1"; }
note() { printf '%s\\n' "$*" >>"$work/notes"; }
${writerHelper}
${functions("write_legion_config")}
write_legion_config`,
      "tmux-proof-review-setting",
      work,
      route,
    ],
    {
      env: {
        PATH: `${join(work, "bin")}:${process.env.PATH}`,
        STUB_ANSWER: answer,
        STUB_CALLS: join(work, "calls"),
        STUB_SAYS: answer === "ok" ? "" : answers[answer],
      },
    }
  );
  expect(run.stderr.toString()).toBe("");
  expect(run.exitCode).toBe(0);
  const read = (name: string) =>
    existsSync(join(work, name)) ? readFileSync(join(work, name), "utf8") : "";
  return {
    config: Bun.YAML.parse(read("legion.yaml")) as Written["config"],
    calls: read("calls")
      .split("\n")
      .filter((line) => line !== ""),
    notes: read("notes"),
  };
}

test("a release that refuses review_on_github: comment runs its project without the key", () => {
  const written = writeConfig("proxy", "refuses-comment");
  expect(written.calls).toEqual([
    `config check --config ${written.config.runtime.tmux.pane_env.LEGION_E2E_RUN}/legion.yaml`,
  ]);
  expect(written.config.projects.MT1).toEqual({});
  expect(written.notes).toBe(
    `the release under test refuses review_on_github: comment (${reason}), so its project runs without the key; on the proxy route GitHub refuses the implement App's approval of its own pull request, so no review of this release's plans can pass here\n`
  );
  expect(written.config.runtime.tmux.pane_env.GIT_SSL_CAINFO).toEndWith("/airlock/ca-bundle.pem");
}, 60_000);

test("a release whose config check passes keeps review_on_github: comment on the proxy route", () => {
  const written = writeConfig("proxy", "ok");
  expect(written.calls).toHaveLength(1);
  expect(written.config.projects.MT1).toEqual({ review_on_github: "comment" });
  expect(written.config.linger_hours).toBe(72);
  expect(written.notes).toBe("");
}, 60_000);

for (const [answer, refusal] of [
  ["other", "another refusal"],
  ["quoted", "a refusal that quotes the key's refusal in a path"],
] as const) {
  test(`${refusal} of config check keeps review_on_github: comment`, () => {
    const written = writeConfig("proxy", answer);
    expect(written.calls).toHaveLength(1);
    expect(written.config.projects.MT1).toEqual({ review_on_github: "comment" });
    expect(written.notes).toBe("");
  }, 60_000);
}

test("the native route sets no review_on_github and asks the release nothing", () => {
  const written = writeConfig("native", "refuses-comment");
  expect(written.calls).toEqual([]);
  expect(written.config.projects.MT1).toEqual({});
  expect(written.config.runtime.tmux.pane_env.GIT_SSL_CAINFO).toBeUndefined();
}, 60_000);
