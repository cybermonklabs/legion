import { beforeAll, describe, expect, test } from "bun:test";
import { randomBytes } from "node:crypto";
import {
  appendFileSync,
  cpSync,
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  realpathSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  assignment,
  callerPath,
  defs,
  type FakeRelease,
  fn,
  jsonLines,
  PANE_USES,
  paneUses,
  rigFixtures,
  root,
  scenarios,
  WORLD_VARS,
} from "./rig-test-lib";
import { worldIssueKey } from "./rig-world";
import { modelProblem, transcriptModels } from "./scored-runs";
import {
  JUDGE_IMAGE,
  JUDGE_IMAGE_ENVIRONMENT,
  JUDGE_OMP,
  JUDGE_OMP_ENVIRONMENT,
  RIG_STEP,
  rowLimit,
} from "./test-limit";

const { work, operatorHome, childEnv, childSpawn, bash, freshDir, fakeRelease, git } = rigFixtures(
  import.meta.path
);

// The judge runs in a Docker container; every other row here needs no container. Read once, so
// one warning names docker for the whole file.
const withoutDocker = skipWithout("docker");

// rig.sh's install_model_route, run with the checkout's real installers: the route a label's
// profile reaches Anthropic by, picked by LEGION_E2E_MODEL_ROUTE.

let profiles = 0;
/** A label's profile directory with an empty Oh My Pi home, as make_omp_home leaves it. */
function profileDir(): string {
  const dir = path.join(work, `profile-${++profiles}`);
  mkdirSync(path.join(dir, "home", ".omp"), { recursive: true });
  return dir;
}
function keyFile(mode: number): string {
  const file = path.join(work, `key-${profiles}-${mode.toString(8)}`);
  writeFileSync(file, "sk-ant-rig-test-0000000000000000\n", { mode });
  return file;
}
function route(dir: string, env: Record<string, string>, model = "") {
  const result = childSpawn(
    { ...RIG_STEP, part: "rig.sh install_model_route" },
    [
      "bash",
      "-c",
      `route_model_id=claude-opus-4-8\n${fn("install_model_route")}\n${fn("install_provider_route")}\n${fn("route_config")}\ninstall_model_route "$1" skills-test "$2" "$3"`,
      "-",
      root,
      dir,
      model,
    ],
    env
  );
  return { code: result.exitCode, stderr: result.stderr.toString() };
}

describe("install_model_route", () => {
  test("key-file writes the profile's route, its key command under model-key and its record under key", () => {
    const dir = profileDir();
    const { code, stderr } = route(dir, {
      LEGION_E2E_MODEL_ROUTE: "key-file",
      LEGION_E2E_ANTHROPIC_KEY_FILE: keyFile(0o600),
    });
    expect({ code, stderr: code === 0 ? "" : stderr }).toEqual({ code: 0, stderr: "" });
    const models = readFileSync(
      path.join(dir, "home/.omp/profiles/skills-test/agent/models.yml"),
      "utf8"
    );
    expect(models).toContain(`!exec ${path.join(dir, "model-key", "anthropic-key")}`);
    expect(models).toContain("https://api.anthropic.com");
    const served = spawnWithin({ ...RIG_STEP, part: "the profile's model-key command" }, [
      path.join(dir, "model-key", "anthropic-key"),
    ]);
    expect(served.stdout.toString().trim()).toBe("sk-ant-rig-test-0000000000000000");
    expect(existsSync(path.join(dir, "key", "anthropic-key.log"))).toBe(true);
  });

  test("key-file without LEGION_E2E_ANTHROPIC_KEY_FILE fails, naming the variable", () => {
    const dir = profileDir();
    const { code, stderr } = route(dir, { LEGION_E2E_MODEL_ROUTE: "key-file" });
    expect(code).toBe(1);
    expect(stderr).toContain("LEGION_E2E_ANTHROPIC_KEY_FILE is unset");
    expect(existsSync(path.join(dir, "home/.omp/profiles/skills-test/agent/models.yml"))).toBe(
      false
    );
  });

  test("a key file others can read is refused, and no key command is left behind", () => {
    const dir = profileDir();
    const { code, stderr } = route(dir, {
      LEGION_E2E_MODEL_ROUTE: "key-file",
      LEGION_E2E_ANTHROPIC_KEY_FILE: keyFile(0o644),
    });
    expect(code).not.toBe(0);
    expect(stderr).toContain("group or other can read it");
    expect(existsSync(path.join(dir, "model-key"))).toBe(false);
  });

  /** An operator's models.yml holding the gateway block the provider route names, Oh My Pi's
   * built-in `anthropic` given the gateway's address, and another. */
  function providerFile(apiKey: string): string {
    const file = path.join(work, `models-${profiles}.yml`);
    writeFileSync(
      file,
      [
        "providers:",
        "  openai:",
        '    apiKey: "!secrets get --value OPENAI_KEY"',
        "  anthropic:",
        "    baseUrl: http://gateway.internal.example:4000",
        `    apiKey: "${apiKey}"`,
        "    api: anthropic-messages",
        "    authHeader: true",
        "    models:",
        "      - id: claude-opus-5-5",
        "        thinking:",
        "          mode: anthropic-adaptive",
        "          efforts: [low, high]",
        "",
      ].join("\n")
    );
    return file;
  }

  test("provider copies the named block, its !cat key command as written, with the rig's one model", () => {
    const dir = profileDir();
    const { code, stderr } = route(dir, {
      LEGION_E2E_MODEL_ROUTE: "provider",
      LEGION_E2E_MODEL_PROVIDER_FILE: providerFile("!cat /run/user/1000/box/gateway-key"),
      LEGION_E2E_MODEL_PROVIDER: "anthropic",
    });
    expect({ code, stderr: code === 0 ? "" : stderr }).toEqual({ code: 0, stderr: "" });
    const agent = path.join(dir, "home/.omp/profiles/skills-test/agent");
    expect(JSON.parse(readFileSync(path.join(agent, "models.yml"), "utf8"))).toEqual({
      providers: {
        anthropic: {
          baseUrl: "http://gateway.internal.example:4000",
          apiKey: "!cat /run/user/1000/box/gateway-key",
          api: "anthropic-messages",
          authHeader: true,
          models: [{ id: "claude-opus-4-8" }],
        },
      },
    });
    const config = readFileSync(path.join(agent, "config.yml"), "utf8");
    expect(config).toContain("enabledModels:\n  - anthropic/claude-opus-4-8\n");
    expect(config).toContain("  - openai\n");
    expect(config).not.toContain("  - anthropic\n");
    expect(config).toContain("  default: anthropic/claude-opus-4-8\n");
    expect(config).toContain("  task: anthropic/claude-opus-4-8\n");
    expect(existsSync(path.join(dir, "model-key"))).toBe(false);
  });

  test("provider with a model the block lists takes the block's own entry for it", () => {
    const dir = profileDir();
    const { code, stderr } = route(
      dir,
      {
        LEGION_E2E_MODEL_ROUTE: "provider",
        LEGION_E2E_MODEL_PROVIDER_FILE: providerFile("!cat /run/user/1000/box/gateway-key"),
        LEGION_E2E_MODEL_PROVIDER: "anthropic",
      },
      "claude-opus-5-5"
    );
    expect({ code, stderr: code === 0 ? "" : stderr }).toEqual({ code: 0, stderr: "" });
    const agent = path.join(dir, "home/.omp/profiles/skills-test/agent");
    expect(
      JSON.parse(readFileSync(path.join(agent, "models.yml"), "utf8")).providers.anthropic.models
    ).toEqual([
      { id: "claude-opus-5-5", thinking: { mode: "anthropic-adaptive", efforts: ["low", "high"] } },
    ]);
    expect(readFileSync(path.join(agent, "config.yml"), "utf8")).toContain(
      "  default: anthropic/claude-opus-5-5\n"
    );
  });

  // An Oh My Pi config that disables a provider by name disables a models.yml block of that name
  // too, so a box whose gateway block is named `anthropic` would leave the agents no model.
  test("provider whose block is named after a built-in provider leaves that provider enabled", () => {
    const dir = profileDir();
    const file = path.join(work, `models-${profiles}-anthropic.yml`);
    writeFileSync(
      file,
      [
        "providers:",
        "  anthropic:",
        "    baseUrl: http://gateway.internal.example:4000",
        '    apiKey: "!cat /run/user/1000/box/gateway-key"',
        "    api: anthropic-messages",
        "",
      ].join("\n")
    );
    const { code, stderr } = route(dir, {
      LEGION_E2E_MODEL_ROUTE: "provider",
      LEGION_E2E_MODEL_PROVIDER_FILE: file,
      LEGION_E2E_MODEL_PROVIDER: "anthropic",
    });
    expect({ code, stderr: code === 0 ? "" : stderr }).toEqual({ code: 0, stderr: "" });
    const config = readFileSync(
      path.join(dir, "home/.omp/profiles/skills-test/agent/config.yml"),
      "utf8"
    );
    expect(config).toContain("enabledModels:\n  - anthropic/claude-opus-4-8\n");
    expect(config).toContain("disabledProviders:\n  - amazon-bedrock\n");
    expect(config).not.toContain("  - anthropic\n");
  });

  test("provider without LEGION_E2E_MODEL_PROVIDER_FILE fails, naming the variable", () => {
    const dir = profileDir();
    const { code, stderr } = route(dir, {
      LEGION_E2E_MODEL_ROUTE: "provider",
      LEGION_E2E_MODEL_PROVIDER: "anthropic",
    });
    expect(code).toBe(1);
    expect(stderr).toContain("LEGION_E2E_MODEL_PROVIDER_FILE is unset");
  });

  test("provider refuses a block absent from the file, and one whose key is not read by !cat", () => {
    const missing = route(profileDir(), {
      LEGION_E2E_MODEL_ROUTE: "provider",
      LEGION_E2E_MODEL_PROVIDER_FILE: providerFile("!cat /run/user/1000/box/gateway-key"),
      LEGION_E2E_MODEL_PROVIDER: "elsewhere",
    });
    expect(missing.code).toBe(1);
    expect(missing.stderr).toContain("has no provider block elsewhere");
    const literal = profileDir();
    const inline = route(literal, {
      LEGION_E2E_MODEL_ROUTE: "provider",
      LEGION_E2E_MODEL_PROVIDER_FILE: providerFile("sk-literal-key"),
      LEGION_E2E_MODEL_PROVIDER: "anthropic",
    });
    expect(inline.code).toBe(1);
    expect(inline.stderr).toContain('does not read its key as "!cat <absolute file>"');
    expect(existsSync(path.join(literal, "home/.omp/profiles/skills-test/agent/models.yml"))).toBe(
      false
    );
  });

  test("an unknown route fails, naming the three it takes", () => {
    const dir = profileDir();
    const { code, stderr } = route(dir, { LEGION_E2E_MODEL_ROUTE: "bedrock" });
    expect(code).toBe(1);
    expect(stderr).toContain("it is gateway, key-file or provider");
  });
});

// The key-file route's key command reads the operator's key for as long as it exists
// (install-key-file-model-route.sh: the caller removes --key-dir on every exit that keeps no
// profile). A setup that stops after the route is installed leaves no profile to use it.
describe("a setup that fails after install_model_route", () => {
  /** The sha256 the checkout's worker image pins the archive of its .omp-pin to. */
  const pinDigest = "5".repeat(64);
  /** A checkout whose plugin installer and home maker do nothing, with the real key-file route. */
  function checkout(): string {
    const co = freshDir("route-checkout");
    mkdirSync(path.join(co, "scripts/e2e/lib"), { recursive: true });
    mkdirSync(path.join(co, "skills/asd-ste100"), { recursive: true });
    writeFileSync(path.join(co, "skills/asd-ste100/SKILL.md"), "# STE\n");
    writeFileSync(path.join(co, ".omp-pin"), "omp@pin\n");
    // The digest as the worker image holds it: set once, and named again with no value in the
    // stage that checks the archive.
    mkdirSync(path.join(co, "packages/daemon/docker"), { recursive: true });
    writeFileSync(
      path.join(co, "packages/daemon/docker/worker.Dockerfile"),
      `ARG OMP_SHA256=${pinDigest}\nFROM scratch AS tools\nARG OMP_SHA256\n`
    );
    // The real key-file route, with the libs it sources: model-endpoint.sh for its base URL's
    // check, and omp-home.sh for the line that shuts the setup wizard, whose make_omp_home is then
    // replaced by one that only makes the home's .omp.
    for (const file of ["install-key-file-model-route.sh", "model-endpoint.sh", "omp-home.sh"]) {
      cpSync(path.join(root, "scripts/e2e/lib", file), path.join(co, "scripts/e2e/lib", file));
    }
    appendFileSync(
      path.join(co, "scripts/e2e/lib/omp-home.sh"),
      'make_omp_home() { mkdir -p "$1/.omp"; }\n'
    );
    writeFileSync(path.join(co, "scripts/e2e/lib/install-plugin-profile.sh"), "exit 0\n");
    return co;
  }
  const routeEnv = () => ({
    LEGION_E2E_MODEL_ROUTE: "key-file",
    LEGION_E2E_ANTHROPIC_KEY_FILE: keyFile(0o600),
  });

  // Catches: a label profile that fails after its route is installed (here the superpowers probe)
  // and keeps a key command that still reads the operator's key.
  test("cmd_profile removes the label's model-key and marks nothing ready", () => {
    const work = freshDir("route-work");
    const script = [
      "set -euo pipefail",
      ...[
        "fail",
        "label_dir",
        "on_exit",
        "drop_unready_keys",
        "install_model_route",
        "route_model_line",
        "cmd_profile",
      ].map(fn),
      "checkout_commit() { printf 'fixture parents=base\\n'; }",
      "install_superpowers() { fail 'the superpowers probe failed'; }",
      'work=$1 maps=$1/maps; cmd_profile probe "$2"',
    ].join("\n");
    const failed = bash(script, [work, checkout()], {
      ...routeEnv(),
      SKILL_SCENARIOS_SUPERPOWERS: "set",
    });
    expect(failed.code).toBe(1);
    expect(failed.stderr).toContain("the superpowers probe failed");
    // The profile's directory has a random name, and the map's link names the label.
    const P = realpathSync(path.join(work, "maps/profiles/probe"));
    expect(path.relative(realpathSync(work), P)).toMatch(/^profiles\/[0-9a-f]{16}$/);
    expect(existsSync(path.join(P, "home/.omp/profiles/skills/agent/models.yml"))).toBe(true);
    expect(existsSync(path.join(P, "model-key"))).toBe(false);
    expect(existsSync(path.join(P, "ready"))).toBe(false);

    // The same setup that succeeds keeps its key command: a ready profile uses it.
    const kept = freshDir("route-work");
    const ok = bash(
      script.replace("fail 'the superpowers probe failed'", ":"),
      [kept, checkout()],
      {
        ...routeEnv(),
        SKILL_SCENARIOS_SUPERPOWERS: "set",
      }
    );
    expect({ code: ok.code, stderr: ok.stderr }).toEqual({ code: 0, stderr: "" });
    const keptProfile = realpathSync(path.join(kept, "maps/profiles/probe"));
    expect(existsSync(path.join(keptProfile, "model-key/anthropic-key"))).toBe(true);
    expect(existsSync(path.join(keptProfile, "ready"))).toBe(true);
    expect(readFileSync(path.join(keptProfile, "pin-sha256"), "utf8")).toBe(`${pinDigest}\n`);
  });

  /** judge_profiles and its helpers, called on the checkout $1 and the work directory $2. A row
   * puts an install_model_route definition before it. */
  const judgeProfiles = [
    "set -euo pipefail",
    ...["fail", "on_exit", "drop_unready_keys", "judge_profiles"].map(fn),
    "checkout_commit() { printf 'fixture parents=base\\n'; }",
    "root=$1; work=$2; judge_model=fixture; judge_thinking=high; judge_profiles",
  ].join("\n");

  // Catches: a judge-profile build that fails at its second profile and keeps the first one's key
  // command.
  test("judge_profiles removes both profiles' model-key and marks nothing ready", () => {
    const work = freshDir("judge-route-work");
    // The bare profile's route cannot be installed, after the ste profile's is.
    const script = [
      fn("install_model_route").replace("install_model_route()", "installed_route()"),
      'install_model_route() { [ "$2" != judge-bare ] || { echo "no route for bare" >&2; return 1; }; installed_route "$@"; }',
      judgeProfiles,
    ].join("\n");
    const failed = bash(script, [checkout(), work], routeEnv());
    expect(failed.code).toBe(1);
    expect(failed.stderr).toContain("the judge's model route (key-file) could not be installed");
    const dir = path.join(work, "judge-profiles");
    expect(readFileSync(path.join(dir, "bare/install.log"), "utf8")).toBe("no route for bare\n");
    expect(existsSync(path.join(dir, "ste/home/.omp/profiles/judge-ste/agent/models.yml"))).toBe(
      true
    );
    expect(existsSync(path.join(dir, "ste/model-key"))).toBe(false);
    expect(existsSync(path.join(dir, "bare/model-key"))).toBe(false);
    expect(existsSync(path.join(dir, "ready"))).toBe(false);
  });

  // Catches: a judge profile that needs jj. No Oh My Pi and no jj runs under a judge's HOME on this
  // host, yet a home made by make_omp_home read the operator's jj config, so judge-omp failed on a
  // machine with no jj on PATH ("make_omp_home failed for the judge's ste profile"). Here the
  // checkout's omp-home.sh is the real one, and the only jj on PATH records its call and fails.
  test("judge_profiles builds both profiles and runs no jj", () => {
    const work = freshDir("judge-nojj-work");
    const co = checkout();
    cpSync(
      path.join(root, "scripts/e2e/lib/omp-home.sh"),
      path.join(co, "scripts/e2e/lib/omp-home.sh")
    );
    const bin = freshDir("judge-nojj-bin");
    const calls = path.join(bin, "jj-calls");
    writeFileSync(
      path.join(bin, "jj"),
      `#!/bin/sh\necho "$*" >>'${calls}'\necho "jj: not on this machine" >&2\nexit 127\n`,
      { mode: 0o755 }
    );
    const built = bash(`${fn("install_model_route")}\n${judgeProfiles}`, [co, work], {
      ...routeEnv(),
      PATH: `${bin}:${callerPath}`,
    });
    expect({ code: built.code, stderr: built.stderr }).toEqual({ code: 0, stderr: "" });
    expect(existsSync(calls)).toBe(false);
    const dir = path.join(work, "judge-profiles");
    for (const kind of ["ste", "bare"]) {
      expect(
        existsSync(path.join(dir, `${kind}/home/.omp/profiles/judge-${kind}/agent/models.yml`))
      ).toBe(true);
    }
    expect(
      existsSync(
        path.join(dir, "ste/home/.omp/profiles/judge-ste/agent/skills/asd-ste100/SKILL.md")
      )
    ).toBe(true);
    expect(existsSync(path.join(dir, "ready"))).toBe(true);
  });
});

/**
 * The pulls of the judge's image rig.sh judge-omp asks for at most (rig.sh's
 * `for attempt in 1 2 3`), SKILL_SCENARIOS_JUDGE_PULL_PAUSE seconds apart (2 by default): a pull
 * that fails within its bound is asked again, and a pull its bound ends is not.
 */
const JUDGE_PULLS = 3;

// rig.sh judge-omp, the whole script, in its Docker container (Docker is on the devbox and on CI's
// ubuntu-24.04 runners), with the real key-file route and a stand-in omp that records its argv and
// environment. SKILL_SCENARIOS_JUDGE_OMP puts the stand-in where the pinned omp's binary is
// mounted, so no test needs a model. The checkout's own skills/asd-ste100 is the ste skill.
describe("judge-omp", () => {
  // Every row that reaches the container needs Docker, so a machine without it (a Legion
  // worker's pod) skips those rows and the rest of the file still runs. GitHub Actions is the
  // exception, as in extensions/controller-start-omp.test.ts: its ubuntu-24.04 runners have
  // Docker, and a runner that lost it must fail these rows rather than quietly skip them.
  // The bad-argument row is not skipped: judge-omp refuses its arguments before it looks for
  // Docker, so it runs anywhere.
  const onActions = process.env.GITHUB_ACTIONS === "true";
  const skip = withoutDocker && !onActions;
  // Staged in a hook: Bun runs this body even where the rows do not run, and a write here would
  // make the suite's work directory and leave it behind.
  let work = "";
  let outside = "";
  let omp = "";
  beforeAll(() => {
    work = freshDir("judge-work");
    outside = path.join(work, "outside.txt");
    writeFileSync(outside, "a file beside the judge's directory\n");
    mkdirSync(path.join(work, "runs"), { recursive: true });
    omp = path.join(freshDir("judge-omp-bin"), "omp");
    // The stand-in writes everything through the one file the judge may write, answer.json: argv
    // (one word a line), then `env` lines, then one line per probe (`<name> allowed|denied`), then
    // one `mode <name> <bits>` line per key path, which only a judge holding the key can read.
    writeFileSync(
      omp,
      `#!/bin/bash
probe() { if "\${@:2}" >/dev/null 2>&1; then echo "probe $1 allowed"; else echo "probe $1 denied"; fi; }
# DROP: write a marker into every directory this judge can write outside its own directory.
# SEEK: report any marker another judge left anywhere this judge can read.
if [ -n "\${DROP:-}" ]; then
  find / \\( -path /proc -o -path /sys -o -path /dev -o -path "$PWD" \\) -prune -o -type d -writable -print 2>/dev/null |
    while IFS= read -r d; do printf 'private input\\n' >"$d/leak-$DROP" 2>/dev/null; done
fi
{
  printf 'argv %s\\n' "$0" "$@"
  printf 'env %s\\n' "PWD=$PWD" "HOME=$HOME" "OMP_PROFILE=$OMP_PROFILE"
  compgen -e | grep -q '^LEGION_E2E' && echo "env LEGION_E2E set"
  probe read-outside cat "$OUTSIDE"
  probe read-home-ssh ls "$OPERATOR_HOME/.ssh"
  probe list-work ls "$WORK/runs"
  probe read-own cat "$PWD/prompt.txt"
  probe write-own-dir touch "$PWD/new.txt"
  probe write-sessions touch "$PWD/sessions/s.jsonl"
  probe read-skill cat "$HOME/.omp/profiles/$OMP_PROFILE/agent/skills/asd-ste100/SKILL.md"
  probe read-models cat "$HOME/.omp/profiles/$OMP_PROFILE/agent/models.yml"
  key=$(sed -n 's/.*!exec \\(.*\\)"$/\\1/p' "$HOME/.omp/profiles/$OMP_PROFILE/agent/models.yml" | head -1)
  probe key-command test -x "$key"
  probe gateway-base-url grep -q 'baseUrl: https://gateway.internal.example/anthropic' "$HOME/.omp/profiles/$OMP_PROFILE/agent/models.yml"
  probe token-is-jwt bash -c '[[ "$("$1")" =~ ^eyJ[A-Za-z0-9_-]*\\.[A-Za-z0-9_-]+\\.[A-Za-z0-9_-]+$ ]]' - "$key"
  probe dbus-set test -n "\${DBUS_SESSION_BUS_ADDRESS:-}"
  printf 'mode %s\\n' "key-dir $(stat -c %a /opt/key 2>/dev/null || echo none)" \\
    "token $(stat -c %a /opt/key/token 2>/dev/null || echo none)"
  [ -z "\${SEEK:-}" ] || echo "seek $(find / \\( -path /proc -o -path /sys -o -path /dev \\) -prune -o -name 'leak-*' -print 2>/dev/null | head -1)"
} >"$PWD/answer.json"
echo judged
exit "$(cat "$PWD/exit-status" 2>/dev/null || echo 0)"
`,
      { mode: 0o755 }
    );
  });
  // A Docker daemon that stalls is the machine's, not one row's. Once rig.sh refuses a judge run at
  // the rows' own Docker bound (JUDGE_OMP_ENVIRONMENT) for a call that bound ended, every later row
  // that needs Docker would wait on the same stalled daemon, call after call, and a daemon that
  // stalls every call would add those bounds up past the CI job's timeout. So that judge's row
  // fails at once with the rig's refusal and starts no judge after it, and each later row that
  // needs Docker (dockerTest) fails at once with the same refusal, starting none. The rows that
  // plant a `docker` of their own with bounds of seconds (stalledDocker, SHORT) wait on no daemon
  // of the machine, so they neither set this nor stop for it.
  let daemonStall: string | undefined;
  /** rig.sh's refusal of a judge for a Docker call its bound ended (judge_docker's docker_late). */
  const LATE_CALL = /^skill-scenarios: judge-omp: docker .+ did not end within its bound of \d+ s/;
  /** A row that reaches the container: skipped without Docker, and failed at once after a stall. */
  const dockerTest = (name: string, row: () => void) =>
    test.skipIf(skip)(name, () => {
      if (daemonStall !== undefined) {
        throw new Error(
          `${daemonStall}: the judge of an earlier row met that stall, and this row starts no judge on the stalled daemon`
        );
      }
      row();
    });
  // Each judge waits for the bounds rig.sh judge-omp runs under (JUDGE_OMP), which the row hands it
  // (JUDGE_OMP_ENVIRONMENT): a Docker daemon that stalls less than a call's bound costs the row
  // time, and one that stalls longer ends the judge with the rig's refusal naming the call, and,
  // at the rows' own Docker bound, the row with it.
  const judge = (
    kind: string,
    dir: string,
    output = "answer.json",
    env: Record<string, string> = {}
  ) => {
    const result = childSpawn(
      { ...JUDGE_OMP, part: `rig.sh judge-omp ${kind}` },
      ["bash", path.join(import.meta.dir, "rig.sh"), "judge-omp", kind, dir, output],
      {
        ...JUDGE_OMP_ENVIRONMENT,
        USER: "rig",
        SKILL_SCENARIOS_WORK: work,
        SKILL_SCENARIOS_JUDGE_OMP: omp,
        SKILL_SCENARIOS_JUDGE_ENV: `OUTSIDE=${outside} OPERATOR_HOME=${operatorHome} WORK=${work}`,
        LEGION_E2E_MODEL_ROUTE: "key-file",
        LEGION_E2E_ANTHROPIC_KEY_FILE: keyFile(0o600),
        ...env,
      }
    );
    if (env.SKILL_SCENARIOS_DOCKER_TIMEOUT === undefined) {
      const late = result.stderr
        .toString()
        .split("\n")
        .find((line) => LATE_CALL.test(line));
      if (late !== undefined) {
        daemonStall = late;
        throw new Error(late);
      }
    }
    return result;
  };
  let jobs = 0;
  function judgeDir(): string {
    const dir = path.join(work, "judging", `job-${++jobs}`);
    mkdirSync(dir, { recursive: true });
    writeFileSync(path.join(dir, "prompt.txt"), "Write answer.json.\n");
    return dir;
  }
  /** The stand-in's record of one kind (`argv`, `env`, `probe`), from the judge's answer file. */
  const recorded = (dir: string, kind: string) =>
    readFileSync(path.join(dir, "answer.json"), "utf8")
      .split("\n")
      .filter((line) => line.startsWith(`${kind} `))
      .map((line) => line.slice(kind.length + 1));
  /**
   * A judge's exit code, and whether the rig refused: any line of its stderr starting
   * `skill-scenarios: `, the prefix note() and fail() give every word of the rig's own. Equality
   * against the whole stderr string read a byte from docker, getent, mise or flock as a failed
   * row; what a row is about is that the judge ran and the rig refused nothing. A result that is
   * not clean carries the stderr that was read, so a failing row still names what went wrong; a
   * clean result reports no stderr.
   */
  const judged = (result: { exitCode: number; stderr: Buffer }) => {
    const stderr = result.stderr.toString();
    const refused = stderr.split("\n").some((line) => line.startsWith("skill-scenarios: "));
    const clean = !refused && result.exitCode === 0;
    return { code: result.exitCode, refused, stderr: clean ? "" : stderr };
  };
  /** What `judged` reads back from a judge that ran and a rig that refused nothing. */
  const judgedCleanly = { code: 0, refused: false, stderr: "" };

  // The judges' image, pulled once for the file, by rig.sh's own pull and its three tries
  // (`rig.sh judge-image`), so that a failed pull names itself here and no row waits for it. The
  // first row paid for it alone: 119,329.07 ms in the slowest pull-request run CI read; over the
  // 1,341 green pi-legion jobs of main's merge-group and push runs over three weeks it took at
  // most 15,772.79 ms, and no other judge-omp row took more than 3,342.44 ms. So this hook has a
  // guard of its own: each Docker call of the pull has JUDGE_IMAGE_CALL's bound, at least twice the
  // slowest pull CI read, which a row's own Docker bound (JUDGE_DOCKER_CALL) would refuse, and the
  // hook waits for the pull's whole bound (JUDGE_IMAGE). Its one line of output is the pull's time,
  // so each CI log records one more reading. A host that skips the rows skips the pull.
  beforeAll(() => {
    if (skip) return;
    const start = performance.now();
    const result = childSpawn(
      JUDGE_IMAGE,
      ["bash", path.join(import.meta.dir, "rig.sh"), "judge-image"],
      { ...JUDGE_IMAGE_ENVIRONMENT, SKILL_SCENARIOS_WORK: work }
    );
    console.log(`judge-omp: rig.sh judge-image took ${(performance.now() - start).toFixed(2)} ms`);
    expect(judged(result)).toEqual(judgedCleanly);
  }, rowLimit(JUDGE_IMAGE));

  // Catches: a judge session with the label's plugins, the operator's skills or the default model,
  // run outside its own directory, or with no record of its model.
  dockerTest(
    "ste runs omp in the directory on its prompt, no plugins, asd-ste100 alone, the pinned model",
    () => {
      const dir = judgeDir();
      const result = judge("ste", dir);
      expect(judged(result)).toEqual(judgedCleanly);
      expect(recorded(dir, "argv")).toEqual([
        "/opt/omp/omp",
        "-p",
        "Write answer.json.",
        "--no-extensions",
        "--skills",
        "asd-ste100",
        "--model",
        "anthropic/claude-opus-4-8",
        "--thinking",
        "high",
        "--session-dir",
        `${dir}/sessions`,
      ]);
      expect(recorded(dir, "env")).toEqual([
        `PWD=${dir}`,
        "HOME=/home/judge",
        "OMP_PROFILE=judge-ste",
      ]);
      expect(readFileSync(path.join(dir, "out.txt"), "utf8")).toBe("judged\nexit=0\n");
      expect(readFileSync(path.join(dir, "judge-model.txt"), "utf8")).toBe(
        "model anthropic/claude-opus-4-8\nthinking high\n"
      );
      const skill = path.join(work, "judge-profiles/ste/home/.omp/profiles/judge-ste/agent/skills");
      expect(readFileSync(path.join(skill, "asd-ste100/SKILL.md"), "utf8")).toBe(
        readFileSync(path.join(root, "skills/asd-ste100/SKILL.md"), "utf8")
      );
      expect(
        readFileSync(
          path.join(work, "judge-profiles/ste/home/.omp/profiles/judge-ste/agent/models.yml"),
          "utf8"
        )
      ).toContain("https://api.anthropic.com");
    }
  );

  // Catches: a judge that reads the run's transcript, other runs or the operator's files beside its
  // own directory (as a findings judge did, given no check), or that writes anything but its one
  // answer file and its sessions.
  dockerTest(
    "a judge sees only its own directory, read-only, with its answer file and sessions writable",
    () => {
      const dir = judgeDir();
      expect(judge("ste", dir).exitCode).toBe(0);
      expect(Object.fromEntries(recorded(dir, "probe").map((line) => line.split(" ")))).toEqual({
        "read-outside": "denied",
        "read-home-ssh": "denied",
        "list-work": "denied",
        "read-own": "allowed",
        "write-own-dir": "denied",
        "write-sessions": "allowed",
        "read-skill": "allowed",
        "read-models": "allowed",
        "key-command": "allowed",
        "gateway-base-url": "denied",
        "token-is-jwt": "denied",
        "dbus-set": "denied",
      });
      expect(existsSync(path.join(dir, "new.txt"))).toBe(false);
    }
  );

  // Catches: a bare judge that still loads skills, or a judge-omp that hides omp's failure.
  dockerTest("bare loads no skill, and judge-omp exits with omp's status", () => {
    const dir = judgeDir();
    writeFileSync(path.join(dir, "exit-status"), "3\n");
    const result = judge("bare", dir);
    expect(result.exitCode).toBe(3);
    expect(recorded(dir, "argv")).toContain("--no-skills");
    expect(recorded(dir, "argv")).not.toContain("--skills");
    expect(recorded(dir, "env")).toContain("OMP_PROFILE=judge-bare");
    expect(recorded(dir, "probe")).toContain("read-skill denied");
    expect(readFileSync(path.join(dir, "out.txt"), "utf8")).toBe("judged\nexit=3\n");
    expect(
      existsSync(path.join(work, "judge-profiles/bare/home/.omp/profiles/judge-bare/agent/skills"))
    ).toBe(false);
  });

  // Catches: a mount two judges share that one can write and the next can read, such as the key
  // command's call record, a path one judge could leave its private input in for another to read.
  // The first judge writes a marker into every directory it can write outside its own directory;
  // the second, of the same kind, looks for one anywhere it can read.
  dockerTest("one judge cannot leave a file that a second judge can read", () => {
    const first = judgeDir();
    const env = (word: string) => ({
      SKILL_SCENARIOS_JUDGE_ENV: `OUTSIDE=${outside} OPERATOR_HOME=${operatorHome} WORK=${work} ${word}`,
    });
    expect(judge("ste", first, "answer.json", env("DROP=one")).exitCode).toBe(0);
    const second = judgeDir();
    expect(judge("ste", second, "answer.json", env("SEEK=1")).exitCode).toBe(0);
    expect(recorded(second, "seek")).toEqual([""]);
  });

  // Catches: a judge kind the rig has no profile for, a directory with no prompt, and an answer
  // file name that escapes the judge's directory or names another of its files.
  test("refuses another kind, a directory with no prompt.txt and a bad answer name", () => {
    expect(judge("plugins", judgeDir()).stderr.toString()).toContain("is ste or bare");
    expect(judge("ste", freshDir("judging-empty")).stderr.toString()).toContain(
      "has no prompt.txt"
    );
    for (const output of ["../answer.json", "sessions", "prompt.txt", "a/b.json", ""]) {
      const result = judge("ste", judgeDir(), output);
      expect(result.exitCode).not.toBe(0);
      expect(result.stderr.toString()).toContain("is not the name of an answer file");
    }
  });

  /**
   * A `docker` first on PATH for a daemon that never answers one kind of call, `hang` (it sleeps
   * far past any bound, as a stalled daemon's client waits on; `none` stalls no call), answers an
   * image's inspect with `inspect` (1: the daemon lacks the image), fails each pull at once with a
   * line of its own on stderr, and answers a run at once. It writes each call's first two words to
   * calls.txt beside it. No row of it needs Docker itself.
   */
  function stalledDocker(hang: "image" | "pull" | "run" | "none", inspect = 0) {
    const bin = freshDir("judge-stalled-docker");
    const calls = path.join(bin, "calls.txt");
    writeFileSync(
      path.join(bin, "docker"),
      `#!/bin/bash\nprintf '%s %s\\n' "$1" "$2" >>${JSON.stringify(calls)}\n[ "$1" != ${hang} ] || exec sleep 600\ncase $1 in image) exit ${inspect} ;; pull) echo 'the registry refused the pull' >&2; exit 1 ;; esac\n`,
      { mode: 0o755 }
    );
    return {
      PATH: `${bin}:${childEnv.PATH}`,
      calls: () => readFileSync(calls, "utf8").split("\n").filter(Boolean),
    };
  }
  /** Bounds that end a stalled call in seconds: the daemon's 2 s, and omp's own 1 s. */
  const SHORT = { SKILL_SCENARIOS_DOCKER_TIMEOUT: "2", SKILL_SCENARIOS_TIMEOUT: "1" };
  /** The rig's refusal lines in a judge's stderr. */
  const refusals = (result: { stderr: Buffer }) =>
    result.stderr
      .toString()
      .split("\n")
      .filter((line) => line.startsWith("skill-scenarios: "));

  // Catches: a Docker call that waits on a stalled daemon with no bound of its own, so only the
  // row's clock ends it, at a bound measured on another step, and nothing names the call; and an
  // inspect the daemon never answered taken for a missing image, which then pulls.
  test("an inspect the daemon does not answer within its bound ends the judge, naming the call", () => {
    const docker = stalledDocker("image");
    const dir = judgeDir();
    const result = judge("bare", dir, "answer.json", { ...SHORT, PATH: docker.PATH });
    expect({ code: result.exitCode, refusals: refusals(result) }).toEqual({
      code: 1,
      refusals: [
        expect.stringMatching(
          /^skill-scenarios: judge-omp: docker image inspect \S+ did not end within its bound of 2 s \(SKILL_SCENARIOS_DOCKER_TIMEOUT\)$/
        ),
      ],
    });
    expect(docker.calls()).toEqual(["image inspect"]);
    expect(existsSync(`${dir}.key`)).toBe(false);
  });

  // Catches: a pull that waits on a stalled daemon with no bound, a refusal that names no call, and
  // a pull its bound ended asked again, each attempt another bound on a daemon that stalled.
  test("a pull the daemon does not answer within its bound ends the judge at once, naming the call", () => {
    const docker = stalledDocker("pull", 1);
    const result = judge("bare", judgeDir(), "answer.json", { ...SHORT, PATH: docker.PATH });
    expect({ code: result.exitCode, refusals: refusals(result) }).toEqual({
      code: 1,
      refusals: [
        expect.stringMatching(
          /^skill-scenarios: judge-omp: docker pull \S+ did not end within its bound of 2 s \(SKILL_SCENARIOS_DOCKER_TIMEOUT\)$/
        ),
      ],
    });
    expect(docker.calls()).toEqual(["image inspect", "pull --quiet"]);
  });

  // Catches: a registry's one bad answer, which the next pull makes good, refusing the judge, and a
  // refusal after the last attempt that drops that attempt's own words. The pulls are asked with no
  // pause between them (SKILL_SCENARIOS_JUDGE_PULL_PAUSE=0): the row counts them, not their spacing.
  test("a pull that fails within its bound is asked again, and the judge is refused after the last", () => {
    const docker = stalledDocker("none", 1);
    const result = judge("bare", judgeDir(), "answer.json", {
      ...SHORT,
      SKILL_SCENARIOS_JUDGE_PULL_PAUSE: "0",
      PATH: docker.PATH,
    });
    expect({ code: result.exitCode, refusals: refusals(result) }).toEqual({
      code: 1,
      refusals: [
        expect.stringMatching(
          new RegExp(
            `^skill-scenarios: judge-omp: docker could not pull \\S+ in ${JUDGE_PULLS} attempts: the registry refused the pull$`
          )
        ),
      ],
    });
    expect(docker.calls()).toEqual([
      "image inspect",
      ...Array.from({ length: JUDGE_PULLS }, () => "pull --quiet"),
    ]);
  });

  // Catches: a judge's run that waits on a stalled daemon past omp's own bound, and one whose
  // refusal leaves its key directory behind or no exit line in out.txt.
  test("a run that does not end within the daemon's bound and omp's own ends the judge, naming both", () => {
    const docker = stalledDocker("run");
    const dir = judgeDir();
    const result = judge("bare", dir, "answer.json", { ...SHORT, PATH: docker.PATH });
    expect({ code: result.exitCode, refusals: refusals(result) }).toEqual({
      code: 1,
      refusals: [
        expect.stringMatching(
          /^skill-scenarios: judge-omp: docker run \S+ did not end within its bound of 3 s: the daemon's 2 s \(SKILL_SCENARIOS_DOCKER_TIMEOUT\) and omp's own 1 s \(SKILL_SCENARIOS_TIMEOUT\)$/
        ),
      ],
    });
    expect(docker.calls()).toEqual(["image inspect", "run --rm"]);
    expect(readFileSync(path.join(dir, "out.txt"), "utf8")).toBe("exit=137\n");
    expect(existsSync(`${dir}.key`)).toBe(false);
  });

  // Catches: a bound that is no whole number of seconds handed to `timeout` as it stands.
  test("refuses a Docker bound or an omp bound that is no whole number of seconds", () => {
    for (const [name, value] of [
      ["SKILL_SCENARIOS_DOCKER_TIMEOUT", "5s"],
      ["SKILL_SCENARIOS_DOCKER_TIMEOUT", "0"],
      ["SKILL_SCENARIOS_TIMEOUT", "1e3"],
    ] as const) {
      const result = judge("bare", judgeDir(), "answer.json", { [name]: value });
      expect({ name, value, code: result.exitCode, refusals: refusals(result) }).toEqual({
        name,
        value,
        code: 1,
        refusals: [
          `skill-scenarios: judge-omp: ${name} is '${value}', not a whole number of seconds`,
        ],
      });
    }
  });

  // Catches: a pause between pulls that is no whole number of seconds handed to `sleep` as it
  // stands, or read only once a pull has failed, after the judge's first Docker calls.
  test("refuses a pause between pulls that is no whole number of seconds", () => {
    for (const value of ["2s", "-1"]) {
      const result = judge("bare", judgeDir(), "answer.json", {
        SKILL_SCENARIOS_JUDGE_PULL_PAUSE: value,
      });
      expect({ value, code: result.exitCode, refusals: refusals(result) }).toEqual({
        value,
        code: 1,
        refusals: [
          `skill-scenarios: judge-omp: SKILL_SCENARIOS_JUDGE_PULL_PAUSE is '${value}', not a whole number of seconds`,
        ],
      });
    }
  });

  // The gateway route with the real installer and key command, and a stand-in hawk-token first on
  // PATH that mints a JWT and counts each mint. The key command needs the operator's home and
  // session bus, so it runs on the host; the container gets only the token it printed.
  describe("on the gateway route", () => {
    // Staged in a hook, for the reason the describe above gives.
    let gatewayWork = "";
    let fakeBin = "";
    let mints = "";
    beforeAll(() => {
      gatewayWork = freshDir("judge-gateway-work");
      mkdirSync(path.join(gatewayWork, "runs"), { recursive: true });
      fakeBin = freshDir("judge-gateway-bin");
      mints = path.join(gatewayWork, "mints.log");
      writeFileSync(
        path.join(fakeBin, "hawk-token"),
        `#!/usr/bin/env bash
printf '%s\\n' "$$" >>"$FAKE_MINT_LOG"
payload=$(printf '{"exp":%s}' "$(($(date +%s) + 3600))" | base64 -w0 | tr '+/' '-_' | tr -d '=')
printf 'eyJhbGciOiJub25lIn0.%s.c2ln\\n' "$payload"
`,
        { mode: 0o755 }
      );
    });
    const gatewayJudge = (kind: string, dir: string, env: Record<string, string> = {}) =>
      judge(kind, dir, "answer.json", {
        PATH: `${fakeBin}:${callerPath}`,
        SKILL_SCENARIOS_WORK: gatewayWork,
        SKILL_SCENARIOS_JUDGE_ENV: `OUTSIDE=${outside} OPERATOR_HOME=${operatorHome} WORK=${gatewayWork}`,
        LEGION_E2E_MODEL_ROUTE: "gateway",
        LEGION_E2E_MODEL_GATEWAY_URL: "https://gateway.internal.example/anthropic",
        DBUS_SESSION_BUS_ADDRESS: "unix:path=/nonexistent/bus",
        FAKE_MINT_LOG: mints,
        ...env,
      });
    const mintCount = () =>
      existsSync(mints) ? readFileSync(mints, "utf8").split("\n").filter(Boolean).length : 0;
    function gatewayDir(): string {
      const dir = path.join(gatewayWork, "judging", `job-${++jobs}`);
      mkdirSync(dir, { recursive: true });
      writeFileSync(path.join(dir, "prompt.txt"), "Write answer.json.\n");
      return dir;
    }

    // Catches: a gateway judge that cannot start in its container, one that gets the operator's
    // home or session bus, one whose models.yml still names the host key command (which the
    // container cannot run), one that mints more than once per judge run, a token the judge can
    // read only by a path outside its mounts, and a token left on disk once the judge ends.
    dockerTest(
      "a gateway judge starts in the container on a token the host minted once, and the token file is gone after",
      () => {
        // The first judge-omp call builds both profiles, and each install's preflight mints once.
        // Count only a later call's mints: one judge run is one call of the key command.
        expect(gatewayJudge("bare", gatewayDir()).exitCode).toBe(0);
        const dir = gatewayDir();
        const before = mintCount();
        const result = gatewayJudge("ste", dir);
        expect(judged(result)).toEqual(judgedCleanly);
        expect(mintCount() - before).toBeLessThanOrEqual(1);
        expect(recorded(dir, "env")).toEqual([
          `PWD=${dir}`,
          "HOME=/home/judge",
          "OMP_PROFILE=judge-ste",
        ]);
        expect(Object.fromEntries(recorded(dir, "probe").map((line) => line.split(" ")))).toEqual({
          "read-outside": "denied",
          "read-home-ssh": "denied",
          "list-work": "denied",
          "read-own": "allowed",
          "write-own-dir": "denied",
          "write-sessions": "allowed",
          "read-skill": "allowed",
          "read-models": "allowed",
          "key-command": "allowed",
          "gateway-base-url": "allowed",
          "token-is-jwt": "allowed",
          "dbus-set": "denied",
        });
        expect(existsSync(`${dir}.key`)).toBe(false);
        expect(readFileSync(path.join(dir, "answer.json"), "utf8")).not.toMatch(/eyJ[\w-]*\./);
      }
    );

    // Catches: a token directory or file that others can read while the judge runs. The modes
    // are the judge's own reading of them from inside the container, recorded while it ran
    // (`recorded(dir, "mode")`), rather than a watcher's from outside: the stand-in omp sleeps
    // for nothing now, so there is no window for a watcher to look through, and a row that
    // waited for one would be waiting on a sleep.
    dockerTest("the token file is the owner's alone while the judge runs", () => {
      const dir = gatewayDir();
      const result = gatewayJudge("bare", dir);
      expect(judged(result)).toEqual(judgedCleanly);
      expect(recorded(dir, "mode")).toEqual(["key-dir 700", "token 600"]);
      expect(existsSync(`${dir}.key`)).toBe(false);
    });

    // Catches: a token file left behind when the judge fails, and a failed mint that starts the
    // judge anyway.
    dockerTest(
      "removes the token file when the judge fails, and starts no judge when the key command fails",
      () => {
        const dir = gatewayDir();
        writeFileSync(path.join(dir, "exit-status"), "3\n");
        expect(gatewayJudge("bare", dir).exitCode).toBe(3);
        expect(existsSync(`${dir}.key`)).toBe(false);
        const refused = gatewayDir();
        const broken = freshDir("judge-gateway-broken");
        writeFileSync(path.join(broken, "hawk-token"), "#!/usr/bin/env bash\nexit 1\n", {
          mode: 0o755,
        });
        rmSync(path.join(gatewayWork, "judge-profiles/cache"), { recursive: true, force: true });
        for (const kind of ["ste", "bare"])
          rmSync(path.join(gatewayWork, `judge-profiles/${kind}/cache`), {
            recursive: true,
            force: true,
          });
        const result = gatewayJudge("ste", refused, { PATH: `${broken}:${callerPath}` });
        expect(result.exitCode).toBe(1);
        expect(result.stderr.toString()).toContain(
          "judge-omp: the gateway's key command gave no key"
        );
        expect(existsSync(path.join(refused, "answer.json"))).toBe(false);
      }
    );
  });

  // Catches: a judge profile whose built-from records an empty commit line when the rig's root is
  // no checkout, so a judge's model run cannot be traced to the code that built it.
  dockerTest("fails, naming the rig's root, when the root is no checkout", () => {
    const top = freshDir("judge-root");
    const scripts = path.join(top, "packages/pi-legion/scripts/skill-scenarios");
    mkdirSync(scripts, { recursive: true });
    // rig.sh reads rig-world.json and sources rpc.sh beside it.
    for (const file of ["rig.sh", "rig-world.json", "rpc.sh"])
      writeFileSync(path.join(scripts, file), readFileSync(path.join(import.meta.dir, file)));
    for (const file of [
      ".omp-pin",
      "skills/asd-ste100/SKILL.md",
      "packages/envoy/scripts/lib/pg-url.sh",
    ]) {
      mkdirSync(path.dirname(path.join(top, file)), { recursive: true });
      writeFileSync(path.join(top, file), readFileSync(path.join(root, file)));
    }
    mkdirSync(path.join(top, "scripts/e2e"), { recursive: true });
    cpSync(path.join(root, "scripts/e2e/lib"), path.join(top, "scripts/e2e/lib"), {
      recursive: true,
    });
    const rootWork = freshDir("judge-root-work");
    const result = childSpawn(
      { ...JUDGE_OMP, part: "rig.sh judge-omp ste" },
      ["bash", path.join(scripts, "rig.sh"), "judge-omp", "ste", judgeDir(), "answer.json"],
      {
        ...JUDGE_OMP_ENVIRONMENT,
        USER: "rig",
        SKILL_SCENARIOS_WORK: rootWork,
        SKILL_SCENARIOS_JUDGE_OMP: omp,
        LEGION_E2E_MODEL_ROUTE: "key-file",
        LEGION_E2E_ANTHROPIC_KEY_FILE: keyFile(0o600),
        GIT_CEILING_DIRECTORIES: path.dirname(top),
      }
    );
    expect(result.exitCode).toBe(1);
    expect(result.stderr.toString()).toContain(`cannot read the commit of ${top} with jj or git`);
    expect(existsSync(path.join(rootWork, "judge-profiles/ready"))).toBe(false);
  });
});

// launch with a stand-in tmux that records its session's name and starts the pane's command only
// once launch has looked at the pane's output for the first time, as a real tmux server starts it
// after `new-session` has returned, a stand-in systemd-run that records the scope it was
// asked for and runs the command after `--`, a stand-in bwrap that records its arguments and runs
// the command after `--`, a stand-in mise that prints the omp command line it was given, and a
// stand-in bun that names its binary. The run's directory and the label's profile sit in a work
// directory, as rig.sh lays them out. The pane's PATH holds what an operator's does: a wrapper of
// git and jj in the operator's home first, then mise's shims (jq's is a link to mise, as mise
// makes them), then two mise installs, jq's and jj's, under the pane's MISE_DATA_DIR, then the
// system. The run's HOME links to a native module cache, and its models.yml reads its key with
// `!cat`, as the provider route writes it; the label's key-file command names a key file. The
// tmux gate is a FIFO: the pane's command waits to read it, and the stand-in `sleep`, launch's
// pause after each look, opens it at its first call; the script opens it at the end where launch
// never paused. A launch that refuses does so before `new-session`, so no pane waits on the gate.
describe("launch", () => {
  type Dirs = { run: string; profile: string; bin: string; tools: string };
  function launchRun(
    args: string,
    env: Record<string, string> = {},
    before?: (dirs: Dirs) => void,
    release?: FakeRelease
  ) {
    const work = freshDir("launch-work");
    const run = path.join(work, "runs", "0123456789abcdef");
    const profile = path.join(work, "profiles", "fedcba9876543210");
    const bin = freshDir("launch-bin");
    const tools = freshDir("launch-tools");
    for (const dir of ["cwd", "sessions", "tmp", "home/.omp/profiles/skills/agent"])
      mkdirSync(path.join(run, dir), { recursive: true });
    for (const dir of ["pi-envoy", "pi-legion", "model-key"])
      mkdirSync(path.join(profile, dir), { recursive: true });
    // The label's checkout, which no agent's view holds, and the map's link to its profile.
    const checkout = freshDir("launch-checkout");
    writeFileSync(path.join(profile, "checkout"), `${checkout}\n`);
    // The batch's two token files, which a pane names (DISPATCH_TOKEN_FILE, ENVOY_TOKEN_FILE).
    mkdirSync(path.join(work, "services"));
    for (const token of ["dispatch-token", "envoy-token"])
      writeFileSync(path.join(work, "services", token), "a token\n");
    mkdirSync(path.join(work, "maps", "profiles"), { recursive: true });
    symlinkSync(
      "../../profiles/fedcba9876543210",
      path.join(work, "maps", "profiles", "ablate-head")
    );
    const data = path.join(tools, "mise");
    const wrappers = path.join(tools, "home", ".dotfiles", "shims");
    for (const dir of [wrappers, path.join(data, "shims"), path.join(data, "installs/jq/1.0")])
      mkdirSync(dir, { recursive: true });
    mkdirSync(path.join(data, "installs/jj/0.1/bin"), { recursive: true });
    for (const file of [
      path.join(wrappers, "git"),
      path.join(wrappers, "jj"),
      path.join(data, "installs/jq/1.0/jq"),
      path.join(data, "installs/jj/0.1/bin/jj"),
    ])
      writeFileSync(file, "#!/bin/sh\n", { mode: 0o755 });
    symlinkSync(path.join(bin, "mise"), path.join(data, "shims", "jq"));
    const panePath = [
      bin,
      wrappers,
      path.join(data, "shims"),
      path.join(data, "installs/jq/1.0"),
      path.join(data, "installs/jj/0.1/bin"),
      "/usr/bin",
      "/bin",
    ].join(":");
    mkdirSync(path.join(tools, "natives"));
    symlinkSync(path.join(tools, "natives"), path.join(run, "home/.omp/natives"));
    mkdirSync(path.join(tools, "keys"));
    writeFileSync(path.join(tools, "keys", "token"), "a key\n");
    writeFileSync(
      path.join(run, "home/.omp/profiles/skills/agent/models.yml"),
      `${JSON.stringify({ providers: { rig: { apiKey: `!cat ${tools}/keys/token` } } })}\n`
    );
    writeFileSync(path.join(tools, "anthropic-key"), "a key\n");
    writeFileSync(
      path.join(profile, "model-key", "anthropic-key"),
      `#!/bin/sh\nkey_file=${tools}/anthropic-key\n`,
      { mode: 0o755 }
    );
    writeFileSync(
      path.join(run, "prompt.txt"),
      `The person answered your asks on ${worldIssueKey(2)}.\n`
    );
    writeFileSync(path.join(run, "pane.env"), `PATH=${panePath}\nMISE_DATA_DIR=${data}\n`);
    writeFileSync(path.join(run, "out.txt"), "the first turn\nexit=0\n");
    mkdirSync(path.join(bin, "pin", "bin"), { recursive: true });
    writeFileSync(path.join(bin, "pin", "bin", "omp"), "#!/bin/sh\n", { mode: 0o755 });
    writeFileSync(
      path.join(bin, "mise"),
      `#!/bin/sh\nif [ "$1" = where ]; then echo "${bin}/pin"; exit 0; fi\nshift 3\necho "$@"\n`,
      { mode: 0o755 }
    );
    writeFileSync(path.join(bin, "bun-real"), "", { mode: 0o755 });
    writeFileSync(path.join(bin, "bun"), `#!/bin/sh\necho "${bin}/bun-real"\n`, { mode: 0o755 });
    writeFileSync(
      path.join(bin, "systemd-run"),
      `#!/bin/bash\nscope=()\nwhile [ "$1" != -- ]; do scope+=("$1"); shift; done\nshift\necho "\${scope[*]}" >"${run}/scope"\nexec "$@"\n`,
      { mode: 0o755 }
    );
    // bwrap records the environment it was started with, which its process 1 in the agent's PID
    // namespace keeps, then the view, then runs the command after its `--`.
    writeFileSync(
      path.join(bin, "bwrap"),
      `#!/bin/bash\ntr '\\0' '\\n' </proc/$$/environ >"${run}/bwrap-env"\n: >"${run}/view"\nif [ "$1" = --args ]; then tr '\\0' '\\n' <&"$2" >>"${run}/view"; shift 2; fi\nwhile [ "$1" != -- ]; do printf '%s\\n' "$1" >>"${run}/view"; shift; done\nshift\nexec "$@"\n`,
      { mode: 0o755 }
    );
    before?.({ run, profile, bin, tools });
    const standIns = `
tmux() { case $1 in new-session) printf '%s\\n' "$4" >"$R/session"; (read -r _ <"$R/pane-gate" && bash -c "\${@: -1}") & ;; esac; }
open_gate() { if [ -p "$R/pane-gate" ]; then echo looked >"$R/pane-gate"; rm -f "$R/pane-gate"; fi; }
sleep() { open_gate; command sleep 0.05; }`;
    const functions = [
      "fail",
      "pinned_omp",
      "pinned_omp_sha256",
      "rig_omp",
      "view_bind",
      "view_tool",
      "provider_key_file",
      "key_command_file",
      "fresh_gateway_key",
      "agent_view",
      "launch",
    ];
    const result = bash(
      `${functions.map(fn).join("\n")}\n${standIns}\nR=$1 P=$2 work=$3 maps=$3/maps tag=t pin=$4 pin_sha256=$5 profile=skills\nmkfifo "$R/pane-gate"\nlaunch${args}\ncp "$R/out.txt" "$R/seen"\nopen_gate`,
      [run, profile, work, release?.pin ?? "omp@pin", release?.digest ?? "5".repeat(64)],
      {
        PATH: `${bin}:${callerPath}`,
        ...env,
        ...(release === undefined
          ? {}
          : { SKILL_SCENARIOS_OMP: release.omp, SKILL_SCENARIOS_OMP_RELEASES: release.base }),
      }
    );
    const read = (name: string) => readFileSync(path.join(run, name), "utf8");
    return { ...result, run, bin, read, work, profile, checkout, tools, data };
  }

  /** The view's bubblewrap arguments, read back: each bind (`--bind` or `--ro-bind`, a source
   *  and a destination) and, apart, every other argument with its operands. */
  function viewOf(lines: string[]) {
    const binds: { mode: string; source: string; dest: string }[] = [];
    const others: string[] = [];
    const operands: Record<string, number> = {
      "--symlink": 2,
      "--dev": 1,
      "--proc": 1,
      "--tmpfs": 1,
      "--chdir": 1,
    };
    for (let at = 0; at < lines.length; ) {
      const option = lines[at] ?? "";
      if (option === "--bind" || option === "--ro-bind" || option === "--dev-bind") {
        binds.push({ mode: option, source: lines[at + 1] ?? "", dest: lines[at + 2] ?? "" });
        at += 3;
      } else {
        const n = operands[option] ?? 0;
        others.push(lines.slice(at, at + n + 1).join(" "));
        at += n + 1;
      }
    }
    return { binds, others };
  }

  /** What launch binds of the system: /usr, /etc, each directory at / that is no link, and the
   *  directory of each file outside /etc and /usr that a link of /etc names. */
  const systemSources = new Set(["/usr", "/etc"]);
  for (const dir of ["/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32"])
    if (existsSync(dir) && !lstatSync(dir).isSymbolicLink()) systemSources.add(dir);
  for (const name of readdirSync("/etc")) {
    const link = path.join("/etc", name);
    if (!lstatSync(link).isSymbolicLink()) continue;
    let target: string;
    try {
      target = realpathSync(link);
    } catch {
      continue;
    }
    if (!/^\/(etc|usr|proc|dev)\//.test(target)) systemSources.add(path.dirname(target));
  }

  // Catches: a later turn that reads the previous turn's `exit=` line as its own and returns at
  // once, and extra omp arguments placed anywhere but after the prompt.
  test("a later turn passes its arguments to omp and waits for its own exit line", () => {
    const { code, read, bin, run } = launchRun(" --continue");
    expect(code).toBe(0);
    expect(read("seen")).toBe(
      `${bin}/pin/bin/omp -p The person answered your asks on ${worldIssueKey(2)}. --continue --session-dir ${run}/sessions\nexit=0\n`
    );
  });

  // Catches: an agent that runs in the caller's own scope with no memory cap. A shell that holds an
  // endless command substitution (an unquoted here-document whose backticks run `yes`) grows its
  // omp without bound, and in the caller's scope the kernel's kill can take the caller's session
  // too. In a scope of its own, capped with no swap, such an agent is killed alone.
  test("the agent runs in a user scope of its own, capped at 8G with no swap, or at SKILL_SCENARIOS_MEMORY_MAX", () => {
    const capped = launchRun("");
    expect(capped.code).toBe(0);
    expect(capped.read("scope")).toBe(
      "--user --scope --quiet -p MemoryMax=8G -p MemorySwapMax=0\n"
    );
    const named = launchRun("", { SKILL_SCENARIOS_MEMORY_MAX: "2G" });
    expect(named.read("scope")).toBe("--user --scope --quiet -p MemoryMax=2G -p MemorySwapMax=0\n");
  });

  // Catches: a bubblewrap started with the tmux server's environment. Its process 1 in the agent's
  // PID namespace keeps that environment, which the agent reads at /proc/1/environ: the batch's
  // askgate case, the variable naming the label's texts and the operator's own variables.
  test("bubblewrap starts with an empty environment", () => {
    const { code, read } = launchRun("", { SKILL_SCENARIOS_ASKGATE_CASE: "nochange-block" });
    expect({ code, bwrapEnvironment: read("bwrap-env") }).toEqual({
      code: 0,
      bwrapEnvironment: "",
    });
  });

  // Catches: a view that binds the batch's whole services directory, where the agent reads a given
  // Postgres's URL with its password, the services file, the containers' ids, the services' logs
  // and the listener's binary. A pane names two files of it, the Dispatch and Envoy tokens, and the
  // view binds each of them where it exists.
  test("of the batch's services, the view binds the Dispatch and Envoy token files alone, each where it exists", () => {
    const stage =
      (tokens: string[]) =>
      ({ run }: Dirs) => {
        const services = path.join(path.dirname(path.dirname(run)), "services");
        rmSync(services, { recursive: true });
        mkdirSync(path.join(services, "logs"), { recursive: true });
        for (const file of [...tokens, "postgres-url", "env", "containers", "envoy-listener"])
          writeFileSync(path.join(services, file), `${file}\n`);
      };
    const services = (tokens: string[]) => {
      const { code, read, work } = launchRun("", {}, stage(tokens));
      const { binds } = viewOf(read("view").split("\n").filter(Boolean));
      return {
        code,
        binds: binds.filter((bind) => bind.source.startsWith(`${work}/services`)),
        work,
      };
    };
    const ro = (source: string) => ({ mode: "--ro-bind", source, dest: source });
    const both = services(["dispatch-token", "envoy-token"]);
    expect({ code: both.code, binds: both.binds }).toEqual({
      code: 0,
      binds: [ro(`${both.work}/services/dispatch-token`), ro(`${both.work}/services/envoy-token`)],
    });
    const dispatchOnly = services(["dispatch-token"]);
    expect({ code: dispatchOnly.code, binds: dispatchOnly.binds }).toEqual({
      code: 0,
      binds: [ro(`${dispatchOnly.work}/services/dispatch-token`)],
    });
  });

  // Catches: an agent whose view is the whole machine with holes in it (`--dev-bind / /`), where a
  // search from / reads another label's skills in an older work directory's profile or in the
  // operator's installed plugins; a view that binds a label's checkout, the map, another run or
  // label, the profile's own records, or a tool's wrapper in the operator's home or mise's shims in
  // place of the tool's install; another run's scratch files in the machine's /tmp; and a tmux
  // session named after the run.
  test("the agent's view is an allowlist: the system, its run with its own /tmp, its label's plugins and keys, the services' token files, and its tools' installs, in a PID namespace of its own", () => {
    const { code, read, run, work, profile, checkout, bin, tools, data } = launchRun("");
    expect(code).toBe(0);
    const { binds, others } = viewOf(read("view").split("\n").filter(Boolean));
    expect(binds.filter((bind) => bind.mode === "--dev-bind" || bind.source === "/")).toEqual([]);
    const ro = (source: string, dest = source) => ({ mode: "--ro-bind", source, dest });
    const real = (file: string) => realpathSync(file);
    expect(binds.filter((bind) => !systemSources.has(bind.source))).toEqual([
      { mode: "--bind", source: run, dest: run },
      { mode: "--bind", source: `${run}/tmp`, dest: "/tmp" },
      ro(`${profile}/pi-envoy`),
      ro(`${profile}/pi-legion`),
      ro(`${profile}/model-key`),
      ro(`${work}/services/dispatch-token`),
      ro(`${work}/services/envoy-token`),
      ro(`${tools}/keys`),
      ro(`${tools}/anthropic-key`),
      ro(real(`${bin}/pin`), `${bin}/pin`),
      ro(real(`${bin}/mise`)),
      ro(real(`${bin}/bun-real`)),
      { mode: "--bind", source: real(`${tools}/natives`), dest: `${tools}/natives` },
      ro(real(`${data}/installs/jj/0.1`), `${data}/installs/jj/0.1`),
      ro(real(`${data}/installs/jq/1.0`), `${data}/installs/jq/1.0`),
    ]);
    for (const bind of binds) expect(bind.source.startsWith(checkout)).toBe(false);
    // `mise x` takes every mise install but the pin's off the agent's PATH, so the run's bin,
    // first on it, links each tool a mise install holds; git is the system's.
    expect(readlinkSync(path.join(run, "bin", "jj"))).toBe(`${data}/installs/jj/0.1/bin/jj`);
    expect(readlinkSync(path.join(run, "bin", "jq"))).toBe(`${data}/installs/jq/1.0/jq`);
    expect(existsSync(path.join(run, "bin", "git"))).toBe(false);
    expect(others.filter((other) => !other.startsWith("--symlink "))).toEqual([
      "--dev /dev",
      "--tmpfs /dev/shm",
      "--proc /proc",
      "--tmpfs /var/tmp",
      "--unshare-pid",
      "--die-with-parent",
      `--chdir ${run}/cwd`,
    ]);
    for (const other of others.filter((one) => one.startsWith("--symlink ")))
      expect(other).toMatch(/^--symlink usr\/\S+ \/\S+$/);
    expect(read("session")).toBe("t-0123456789abcdef\n");
    // `env -i` starts bwrap with an empty environment, and bwrap reads the view from a file under
    // <work>, which the view does not hold, around the launch file started again; the agent runs
    // mise by the path the view binds.
    expect(read("launch.sh")).not.toContain(checkout);
    expect(read("launch.sh")).toContain(
      ` -- env -i ${bin}/bwrap --args 3 -- "$BASH" "$0" clean 3<${work}/views/0123456789abcdef >`
    );
    expect(read("launch.sh")).toContain(`exec env -u SHLVL ${real(`${bin}/mise`)} x omp@pin -- `);
  });

  // Catches: a gateway route whose key command must mint inside the agent's view, which holds
  // neither hawk-token nor the operator's HOME and session bus; and a kept key that expires
  // before the run's deadline. The stand-in key command serves the kept key while it is good, as
  // install-model-gateway.sh's does, and mints one good for 60 s first and for a day after.
  test("on the gateway route the host mints a key good past the run's deadline, and the view holds the kept key read-only", () => {
    const keyCommand = (dirs: Dirs, lives: string) => {
      mkdirSync(path.join(dirs.profile, "key"));
      mkdirSync(path.join(dirs.profile, "cache"));
      writeFileSync(
        path.join(dirs.profile, "key", "hawk-token"),
        [
          "#!/bin/bash",
          `cache=${dirs.profile}/cache/hawk-token.key calls=${dirs.profile}/key/calls`,
          'echo call >>"$calls"',
          'if [ -s "$cache" ]; then read -r until key <"$cache"; [ "$EPOCHSECONDS" -ge "$until" ] || { echo "$key"; exit 0; }; fi',
          `lives=(${lives})`,
          'n=$(wc -l <"$calls")',
          'printf "%s key%s\\n" $((EPOCHSECONDS + lives[n - 1])) "$n" >"$cache"',
          'echo "key$n"',
          "",
        ].join("\n"),
        { mode: 0o755 }
      );
    };
    const fresh = launchRun("", {}, (dirs) => keyCommand(dirs, "60 86400"));
    expect(fresh.code).toBe(0);
    expect(readFileSync(path.join(fresh.profile, "key", "calls"), "utf8")).toBe("call\ncall\n");
    const [until] = readFileSync(path.join(fresh.profile, "cache", "hawk-token.key"), "utf8").split(
      " "
    );
    expect(Number(until)).toBeGreaterThan(Date.now() / 1000 + 1500);
    const { binds } = viewOf(fresh.read("view").split("\n").filter(Boolean));
    expect(binds).toContainEqual({
      mode: "--ro-bind",
      source: `${fresh.profile}/key`,
      dest: `${fresh.profile}/key`,
    });
    expect(binds).toContainEqual({
      mode: "--ro-bind",
      source: `${fresh.profile}/cache`,
      dest: `${fresh.profile}/cache`,
    });
    const short = launchRun("", {}, (dirs) => keyCommand(dirs, "60 60"));
    expect(short.code).not.toBe(0);
    expect(short.stderr).toContain("before the run's deadline");
  });

  // Catches: a pane variable in a process's arguments, where every user of the machine reads it:
  // a tester's pane carries the batch's NATS URL, credential included, and launch once handed the
  // pane to `env -i` as arguments. Every `env` the launch runs from PATH records its arguments
  // here: the one bwrap starts the launch file again with, and the one that starts the launcher
  // under the pane's PATH. A command named by its absolute path is no stand-in's, so launch.sh
  // itself must give the pane's lines (`vars`) to nothing but `export`, the mapfile that reads them
  // and the loop alone. The launcher, mise, gets the pane's lines as its whole environment.
  test("the pane's variables reach the launcher, mise, in its environment alone, never in an argument", () => {
    const realEnv = Bun.which("env", { PATH: callerPath });
    const token = fixtureSecret("tok");
    const url = new URL("nats://127.0.0.1:4222");
    url.username = token;
    const { code, read, run } = launchRun("", {}, ({ run, bin }) => {
      appendFileSync(path.join(run, "pane.env"), `ENVOY_NATS_URL=${url.href}\nNOTE=two words\n`);
      writeFileSync(
        path.join(bin, "env"),
        `#!/bin/sh\nprintf '%s\n' "$@" >>${JSON.stringify(path.join(run, "argv.log"))}\nexec ${JSON.stringify(realEnv)} "$@"\n`,
        { mode: 0o755 }
      );
      writeFileSync(
        path.join(bin, "mise"),
        `#!/bin/sh\nif [ "$1" = where ]; then echo "${bin}/pin"; exit 0; fi\n${JSON.stringify(realEnv)} >${JSON.stringify(path.join(run, "launcher-env"))}\n`,
        { mode: 0o755 }
      );
    });
    const argv = existsSync(path.join(run, "argv.log")) ? read("argv.log") : "";
    const launcherEnv = existsSync(path.join(run, "launcher-env"))
      ? read("launcher-env")
          .trim()
          .split("\n")
          .filter((line) => !line.startsWith("PWD="))
          .sort()
      : [];
    expect({
      code,
      envRan: argv.length > 0,
      leaked: argv
        .split("\n")
        .filter((line) => line.includes(token))
        .map((line) => line.replaceAll(token, "<token>")),
      paneUses: paneUses(read("launch.sh")),
      launcherEnv,
    }).toEqual({
      code: 0,
      envRan: true,
      leaked: [],
      paneUses: PANE_USES,
      launcherEnv: read("pane.env").trim().split("\n").sort(),
    });
  });

  // Catches: a launch that asks mise for the pin's Oh My Pi where SKILL_SCENARIOS_OMP names the one
  // to run, as a build pod with no mise does, or a view that holds no install of that binary.
  test("with SKILL_SCENARIOS_OMP the agent runs that Oh My Pi alone, with its install in the view, and calls no mise", () => {
    const release = fakeRelease(`#!/usr/bin/env bash\necho "the pod's omp ran: $*"\n`, "1.2.3-4");
    const { omp } = release;
    const install = path.dirname(path.dirname(omp));
    const miseCalls = path.join(install, "mise-calls.txt");
    const { code, read, run, bin } = launchRun(
      "",
      {},
      ({ bin }) =>
        writeFileSync(
          path.join(bin, "mise"),
          `#!/bin/sh\necho "mise $*" >>${JSON.stringify(miseCalls)}\nexit 1\n`,
          { mode: 0o755 }
        ),
      release
    );
    expect(code).toBe(0);
    expect(read("seen")).toBe(
      `the pod's omp ran: -p The person answered your asks on ${worldIssueKey(2)}. --session-dir ${run}/sessions\nexit=0\n`
    );
    expect(existsSync(miseCalls)).toBe(false);
    const { binds } = viewOf(read("view").split("\n").filter(Boolean));
    expect(binds).toContainEqual({
      mode: "--ro-bind",
      source: realpathSync(install),
      dest: install,
    });
    expect(binds.map((bind) => bind.source)).not.toContain(realpathSync(path.join(bin, "mise")));
    expect(read("launch.sh")).toContain(`exec env -u SHLVL ${omp} -p `);
  });

  // Catches: a provider block whose key command, `!<absolute executable>`, the agent's view does
  // not hold, so every turn of the agent fails on its key while the run is scored as a model error.
  test("a models.yml that reads its key with a command of its own is refused, naming the form", () => {
    const keyCommand = "!/usr/bin/true";
    const { code, stderr } = launchRun("", {}, ({ run }) =>
      writeFileSync(
        path.join(run, "home/.omp/profiles/skills/agent/models.yml"),
        `${JSON.stringify({ providers: { rig: { apiKey: keyCommand } } })}\n`
      )
    );
    expect(code).toBe(1);
    expect(stderr).toContain("which the agent's view cannot run");
  });
});

describe("install_provider_route's two new forms", () => {
  // Catches: a gateway route a build pod cannot use (its key is a command, and a GPT model speaks
  // the Responses API, named on the model with the model's own baseUrl, as scored-job.sh writes
  // it), one that takes a key it cannot run, a model it copies with no api at either level, and a
  // GPT model on the block's baseUrl, which narrows that baseUrl to the Responses API and leaves
  // every other model of OpenAI's catalog on OpenAI's host with the key (the route row measures
  // it), whether the api is on the model or, as scored-job.sh wrote it before, on the provider.
  test("install_provider_route takes an executable key command and an openai block whose models name openai-responses, and refuses another form", () => {
    const dir = freshDir("provider-forms");
    const key = path.join(dir, "model-token");
    writeFileSync(key, "#!/bin/sh\necho token\n", { mode: 0o755 });
    const plain = path.join(dir, "model-token-plain");
    writeFileSync(plain, "token\n", { mode: 0o644 });
    const v1 = "http://gateway.example.invalid:4000/v1";
    const responses = { api: "openai-responses", baseUrl: v1 };
    let files = 0;
    /** A provider file whose openai block has LEVEL on the provider and MODELS. */
    const file = (
      level: object,
      apiKey: string,
      models: object[] = [{ id: "gpt-6.1-sol", ...responses }]
    ) => {
      const out = path.join(dir, `gpt-${++files}.yml`);
      const block = { baseUrl: v1, ...level, apiKey, authHeader: true, models };
      writeFileSync(out, JSON.stringify({ providers: { openai: block } }));
      return out;
    };
    const env = (providers: string) => ({
      LEGION_E2E_MODEL_ROUTE: "provider",
      LEGION_E2E_MODEL_PROVIDER_FILE: providers,
      LEGION_E2E_MODEL_PROVIDER: "openai",
    });
    const taken = profileDir();
    const ok = route(taken, env(file({}, `!${key}`)), "gpt-6.1-sol");
    expect({ code: ok.code, stderr: ok.code === 0 ? "" : ok.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    const agent = path.join(taken, "home/.omp/profiles/skills-test/agent");
    // The entry is copied whole, its api and baseUrl with it, and the provider names no api.
    expect(JSON.parse(readFileSync(path.join(agent, "models.yml"), "utf8"))).toEqual({
      providers: {
        openai: {
          baseUrl: v1,
          apiKey: `!${key}`,
          authHeader: true,
          models: [{ id: "gpt-6.1-sol", ...responses }],
        },
      },
    });
    const config = readFileSync(path.join(agent, "config.yml"), "utf8");
    expect(config).toContain("  default: openai/gpt-6.1-sol\n");
    // The block replaces the built-in openai provider, which stays enabled; the built-in anthropic
    // is disabled, so no session falls back to it without a word.
    expect(config).not.toContain("\n  - openai\n");
    expect(config).toContain("disabledProviders:\n  - anthropic\n");
    for (const [level, apiKey, models, refusal] of [
      [{}, `!${plain}`, undefined, `reads its key with ${plain}, which is not an executable file`],
      [
        {},
        "!model-token",
        undefined,
        'does not read its key as "!cat <absolute file>" or "!<absolute executable>"',
      ],
      [
        { api: "google-generative-ai" },
        `!${key}`,
        [{ id: "gpt-6.1-sol" }],
        "speaks google-generative-ai, not anthropic-messages or openai-responses",
      ],
      [
        {},
        `!${key}`,
        [{ id: "gpt-6.1-sol", api: "google-generative-ai", baseUrl: v1 }],
        "speaks google-generative-ai for gpt-6.1-sol, not anthropic-messages or openai-responses",
      ],
      [
        {},
        `!${key}`,
        [{ id: "gpt-6.1-sol", baseUrl: v1 }],
        "names no api for gpt-6.1-sol, on the model or on the provider",
      ],
      // A model the block does not list is copied as its id alone, so it too has no api.
      [{}, `!${key}`, [], "names no api for gpt-6.1-sol, on the model or on the provider"],
      [
        {},
        `!${key}`,
        [{ id: "gpt-6.1-sol", api: "openai-responses" }],
        "gives gpt-6.1-sol, which speaks openai-responses, no baseUrl of its own",
      ],
      [
        { api: "openai-responses" },
        `!${key}`,
        [{ id: "gpt-6.1-sol" }],
        "gives gpt-6.1-sol, which speaks openai-responses, no baseUrl of its own",
      ],
    ] as const) {
      const refused = route(
        profileDir(),
        env(file(level, apiKey, models && [...models])),
        "gpt-6.1-sol"
      );
      expect({
        code: refused.code,
        refusal: refused.stderr.includes(refusal) ? refusal : refused.stderr,
      }).toEqual({
        code: 1,
        refusal,
      });
    }
  });
});

describe("the model line of a stand-in label", () => {
  // Catches: a try whose one run is a rig error for its model, so it scores nothing.
  test("with SKILL_SCENARIOS_MODEL=standin, the label's built-from names the stand-in as its model line, so the try's run passes the model check and is no rig error", () => {
    // The run's directory as the map names it, and its label's built-from where rig.sh keeps it,
    // in the map beside the runs.
    const maps = path.join(freshDir("standin-model-line"), "maps");
    const dir = path.join(maps, "runs", "owner-walk-root-B-claude-head-1");
    const builtFrom = path.join(maps, "built-from", "owner-walk-root-B-claude-head-1");
    mkdirSync(path.dirname(builtFrom), { recursive: true });
    const line = bash(
      `${defs("route_model_line")}\n${assignment("model_standin")}\nroute_model_line`,
      [],
      { SKILL_SCENARIOS_MODEL: "standin" }
    );
    expect(line).toEqual({ code: 0, stdout: "model standin/standin-model\n", stderr: "" });
    // A transcript of a turn the stand-in answered, in the fields transcriptModels reads.
    const entries = [
      { type: "model_change", model: "standin/standin-model" },
      {
        type: "message",
        message: {
          role: "assistant",
          provider: "standin",
          model: "standin-model",
          content: [{ type: "text", text: "stand-in" }],
        },
      },
    ] as unknown as Parameters<typeof modelProblem>[1];
    writeFileSync(builtFrom, `checkout /rig/label\ncommit ${"a".repeat(40)}\n${line.stdout}`);
    expect(modelProblem(dir, entries)).toBeUndefined();
    // Control: a built-from that names the gateway's model makes the same run a rig error.
    writeFileSync(
      builtFrom,
      `checkout /rig/label\ncommit ${"a".repeat(40)}\nmodel anthropic/claude-opus-5-5\n`
    );
    expect(modelProblem(dir, entries)).toBe(
      "its transcript names the model standin/standin-model, and its label's built-from names anthropic/claude-opus-5-5"
    );
  });

  const omp = process.env.LEGION_TEST_OMP;
  const skipOmp = omp === undefined && process.env.GITHUB_ACTIONS !== "true";
  if (skipOmp)
    console.error(
      "UNKNOWN: rig.test.ts's model stand-in row runs the real Oh My Pi and needs LEGION_TEST_OMP (the runner's --omp sets it); it does not run here"
    );

  // Catches: a stand-in route that reaches no stand-in (the turn goes nowhere, or to a real
  // provider), and a transcript that names another model than the one built-from holds.
  test.skipIf(skipOmp)(
    "the model stand-in mode routes the provider to model-standin.ts, and the transcript holds its fixed message",
    async () => {
      if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
      // Imported here, not at the file's top: a rig without the stand-in then fails this row
      // alone, as each row here fails alone for a function rig.sh lacks.
      const { MODEL_STANDIN_MESSAGE } = await import("./model-standin");
      const dir = freshDir("standin-route");
      const home = path.join(dir, "home");
      const profile = "skills-standin";
      const fns = `${defs("fail", "install_standin_route", "route_config", "route_model_standin", "route_model_line")}\n${assignment("model_standin")}\n${assignment("model_standin_unrouted")}`;
      const installed = bash(
        `${fns}\ninstall_standin_route "$1" "$2" && route_model_line >"$3/built-from"`,
        [profile, home, dir],
        {
          SKILL_SCENARIOS_MODEL: "standin",
        }
      );
      expect({ code: installed.code, stderr: installed.stderr }).toEqual({ code: 0, stderr: "" });
      const log = path.join(dir, "model-standin.jsonl");
      const server = Bun.spawn([process.execPath, path.join(scenarios, "model-standin.ts"), log], {
        stdout: "pipe",
        stderr: "pipe",
      });
      try {
        const reader = server.stdout.getReader();
        let printed = "";
        while (!printed.includes("\n")) {
          const { value, done } = await reader.read();
          if (done) break;
          printed += new TextDecoder().decode(value);
        }
        const base = /^listening on (\S+)/.exec(printed)?.[1] ?? "";
        expect(base).toStartWith("http://");
        const routed = bash(`${fns}\nroute_model_standin "$1" "$2" "$3"`, [home, profile, base]);
        expect({ code: routed.code, stderr: routed.stderr }).toEqual({ code: 0, stderr: "" });
        const sessions = path.join(dir, "sessions");
        const workspace = path.join(dir, "cwd");
        mkdirSync(sessions);
        mkdirSync(workspace);
        const turn = Bun.spawnSync(
          [
            omp,
            "-p",
            "Say hello.",
            "--no-extensions",
            "--no-skills",
            "--no-rules",
            "--no-lsp",
            "--no-title",
            "--session-dir",
            sessions,
          ],
          {
            cwd: workspace,
            env: {
              HOME: home,
              OMP_PROFILE: profile,
              PATH: "/usr/local/bin:/usr/bin:/bin",
              PI_NOTIFICATIONS: "off",
              PI_NO_TITLE: "1",
            },
            timeout: 120_000,
          }
        );
        expect({
          code: turn.exitCode,
          stderr: turn.exitCode === 0 ? "" : turn.stderr.toString(),
        }).toEqual({ code: 0, stderr: "" });
        const entries = (readdirSync(sessions, { recursive: true }) as string[])
          .filter((file) => file.endsWith(".jsonl"))
          .flatMap((file) => jsonLines(path.join(sessions, file))) as unknown as Parameters<
          typeof modelProblem
        >[1];
        const said = (
          entries as unknown as {
            message?: { role?: string; content?: { type?: string; text?: string }[] };
          }[]
        )
          .filter((entry) => entry.message?.role === "assistant")
          .flatMap((entry) =>
            (entry.message?.content ?? [])
              .filter((part) => part.type === "text")
              .map((part) => part.text)
          );
        expect(said).toContain(MODEL_STANDIN_MESSAGE);
        expect(transcriptModels(entries)).toEqual(["standin/standin-model"]);
        // As a run's start leaves it (cmd_run): the label's built-from, copied into the map under
        // the run's name, beside the runs.
        const run = "owner-walk-root-B-claude-head-1";
        mkdirSync(path.join(dir, "maps", "built-from"), { recursive: true });
        cpSync(path.join(dir, "built-from"), path.join(dir, "maps", "built-from", run));
        expect(modelProblem(path.join(dir, "maps", "runs", run), entries)).toBeUndefined();
        expect(readFileSync(log, "utf8")).toContain('"path":"/anthropic/v1/messages","answered":1');
      } finally {
        server.kill();
        await server.exited;
      }
      // Control: the same build without the variable takes the route LEGION_E2E_MODEL_ROUTE
      // names, here the gateway's provider block, and its model line names that block.
      const key = path.join(dir, "model-token");
      writeFileSync(key, "#!/bin/sh\necho token\n", { mode: 0o755 });
      const providers = path.join(dir, "providers.yml");
      const block = {
        baseUrl: "http://gateway.example.invalid:4000",
        api: "anthropic-messages",
        apiKey: `!${key}`,
        authHeader: true,
        models: [{ id: "claude-opus-5-5" }],
      };
      writeFileSync(providers, JSON.stringify({ providers: { anthropic: block } }));
      const gatewayEnv = {
        LEGION_E2E_MODEL_ROUTE: "provider",
        LEGION_E2E_MODEL_PROVIDER_FILE: providers,
        LEGION_E2E_MODEL_PROVIDER: "anthropic",
      };
      const gateway = profileDir();
      const viaGateway = route(gateway, gatewayEnv, "claude-opus-5-5");
      expect({
        code: viaGateway.code,
        stderr: viaGateway.code === 0 ? "" : viaGateway.stderr,
      }).toEqual({ code: 0, stderr: "" });
      const models = JSON.parse(
        readFileSync(path.join(gateway, "home/.omp/profiles/skills-test/agent/models.yml"), "utf8")
      );
      expect(Object.keys(models.providers)).toEqual(["anthropic"]);
      expect(
        bash(`${fns}\nroute_model_line`, [], {
          ...gatewayEnv,
          LEGION_E2E_MODEL_PROVIDER_MODEL: "claude-opus-5-5",
        }).stdout
      ).toBe("model anthropic/claude-opus-5-5\n");
    },
    180_000
  );
});

describe("a kept notice", () => {
  // The whole run of a child owner, whose turn only a notice starts, on the model stand-in: the
  // label's profile, a batch with its services, the run's own Dispatch, the label's launch and the
  // label's Oh My Pi in RPC mode. It needs the pinned Oh My Pi (LEGION_TEST_OMP) and a Postgres and
  // NATS: the pod's own (LEGION_TEST_PG_DSN and LEGION_TEST_NATS_URL), or the containers rig.sh
  // starts itself with Docker, as on GitHub's runners. Where it has neither, it says so and runs
  // nothing.
  const omp = process.env.LEGION_TEST_OMP;
  const podServices =
    process.env.LEGION_TEST_PG_DSN !== undefined && process.env.LEGION_TEST_NATS_URL !== undefined;
  const docker =
    !podServices &&
    Bun.which("docker") !== null &&
    Bun.spawnSync(["docker", "info"], { stdout: "ignore", stderr: "ignore" }).exitCode === 0;
  const missing = [
    omp === undefined ? "the pinned Oh My Pi (LEGION_TEST_OMP)" : undefined,
    podServices || docker
      ? undefined
      : "a Postgres and NATS (LEGION_TEST_PG_DSN and LEGION_TEST_NATS_URL) or Docker for rig.sh's own",
  ].filter((need): need is string => need !== undefined);
  if (missing.length > 0)
    console.error(
      `UNKNOWN: rig.test.ts's kept-notice row runs a child owner's whole run and needs ${missing.join(" and ")}; it does not run here`
    );
  // The batch's work directory, on the disk TMPDIR names: a label's profile, its build and a run
  // hold some hundreds of megabytes, which the file's own tmpfs work directory, sized for Oh My
  // Pi's natives (memoryRoot's need, above), has no room for. The row removes what it made before
  // this directory's afterAll.
  const noticeRoot = temporaryDirectory("rig-kept-notice");

  /** An entry of a run's transcripts, as far as this row reads one. */
  interface Entry {
    type?: string;
    customType?: string;
    timestamp?: string;
    content?: unknown;
    message?: { role?: string };
  }
  /** The entries of RUN's transcripts, in the order their files and lines hold them. */
  const entriesOf = (run: string): Entry[] =>
    existsSync(path.join(run, "sessions"))
      ? (readdirSync(path.join(run, "sessions"), { recursive: true }) as string[])
          .filter((file) => file.endsWith(".jsonl"))
          .sort()
          .flatMap((file) => jsonLines(path.join(run, "sessions", file)) as Entry[])
      : [];
  /** Why a run with no out.txt failed: its rig-error.txt, and the last ten lines of each file the
   * reason names (`see <file>`, the run's own logs) that still exists. */
  const beforeLaunch = (run: string) => {
    const errorFile = path.join(run, "rig-error.txt");
    if (!existsSync(errorFile)) return "no out.txt and no rig-error.txt";
    const reason = readFileSync(errorFile, "utf8").trim();
    const logs = [...reason.matchAll(/see (\/\S+)/g)]
      .map(([, file]) => file?.replace(/[.;,]$/, "") ?? "")
      .filter((file) => existsSync(file))
      .map(
        (file) =>
          `${file}:\n${readFileSync(file, "utf8").trimEnd().split("\n").slice(-10).join("\n")}`
      );
    return [`no out.txt: ${reason}`, ...logs].join("\n");
  };
  /** What a run shows of a notice MESSAGE: its out.txt's last line, the notices its launch
   * published, the index of the first Envoy card naming MESSAGE, and of the first answer. A run
   * with no out.txt failed before its launch (launch_rpc makes the file), and the row deletes its
   * work directory, so its `out` is the rig's reason (rig-error.txt) and the last lines of the log
   * that reason names: the one record of why it failed that outlives the row. */
  const seen = (run: string, message: string) => {
    const entries = entriesOf(run);
    const card = entries.findIndex(
      (entry) =>
        entry.type === "custom_message" &&
        entry.customType === "envoy-message" &&
        JSON.stringify(entry.content ?? "").includes(`summary: ${message}`)
    );
    const answer = entries.findIndex(
      (entry) => entry.type === "message" && entry.message?.role === "assistant"
    );
    const out = existsSync(path.join(run, "out.txt"))
      ? readFileSync(path.join(run, "out.txt"), "utf8").trimEnd().split("\n").at(-1)
      : beforeLaunch(run);
    const answerFile = path.join(run, "texts", "launch-answer.json");
    const published: { topic: string; message: string }[] = existsSync(answerFile)
      ? JSON.parse(readFileSync(answerFile, "utf8")).published
      : [];
    return { out, published, card, answer };
  };

  // Catches: a notice the launch keeps on the owner's role topic that never reaches the RPC
  // session, or reaches it as a card that starts no turn, which a child owner's run would score
  // as an agent that did nothing. Its control is the batch's second cell: a label built with
  // --no-launch-notices, whose launch keeps no notice, and the same message kept on another role's
  // topic of the same issue once the positive's run has ended; the control's run must end at its
  // bound with no card of it and no turn. The publish must be kept (202) and come before the
  // control's session claims its role, or the control proves nothing. A child owner, whose turn
  // only a notice starts, claims its role at the plugin's first-turn bound, 30 s after
  // claims/ready; both cells claim at 1 s (SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS), through the
  // same timer. A run that ends at its bound with no turn is a rig error, so batch-scored would
  // launch the control's cell three times; SKILL_SCENARIOS_LAUNCHES=1 makes it one, and the row
  // reads the positive cell's first run alone. And a SKILL_SCENARIOS_TURN_TIMEOUT that stops
  // reaching launch_rpc: the control would then wait SKILL_SCENARIOS_TIMEOUT's 120 s and still
  // end at its bound with no card, so the row reads the bound its held.txt names.
  test.skipIf(missing.length > 0)(
    "a notice kept before the launch reaches a child owner's RPC session as a card and starts its turn, and one kept for another role does not",
    async () => {
      if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset");
      const rigWork = path.join(noticeRoot, "work");
      mkdirSync(rigWork);
      const spawned: { batch?: ReturnType<typeof Bun.spawn> } = {};
      try {
        await keptNotice(rigWork, omp, (batch) => {
          spawned.batch = batch;
        });
      } finally {
        // A batch left running by a failed expect would hold the services' lock and ports.
        spawned.batch?.kill();
        await spawned.batch?.exited;
        dropRunDatabases(rigWork);
        rmSync(rigWork, { recursive: true, force: true });
      }
    },
    1_200_000
  );

  /** On a given Postgres each run's database stays after the batch (services_down): the row drops
   * the ones its runs made, as own_dispatch names them, after the run's directory, <work>/runs/<id>
   * (run_<id>), never after the run's name. The password goes to psql in its environment, never in
   * its arguments. */
  function dropRunDatabases(rigWork: string) {
    const dsn = process.env.LEGION_TEST_PG_DSN;
    const runsDir = path.join(rigWork, "runs");
    if (!podServices || dsn === undefined || !existsSync(runsDir)) return;
    const login = new URL(dsn);
    const password = decodeURIComponent(login.password);
    login.password = "";
    for (const name of readdirSync(runsDir)) {
      const database = `run_${name}`.replaceAll("-", "_").toLowerCase();
      const drop = `DROP DATABASE IF EXISTS "${database}" WITH (FORCE)`;
      Bun.spawnSync(["psql", login.href, "-v", "ON_ERROR_STOP=1", "-qc", drop], {
        env: { ...process.env, PGPASSWORD: password },
        stdout: "ignore",
        stderr: "ignore",
      });
    }
  }

  /** The row's body, in RIGWORK: one batch of the positive's cell and then the control's, which it
   * hands to STARTED as soon as it starts. */
  async function keptNotice(
    rigWork: string,
    omp: string,
    started: (batch: ReturnType<typeof Bun.spawn>) => void
  ) {
    const plans = path.join(rigWork, "plans-in");
    mkdirSync(plans);
    // The recorded plans answer, planted: two finished issues of another project. Its source
    // is the one plans_source writes for a capture.
    writeFileSync(
      path.join(plans, "plans-answer.json"),
      `${JSON.stringify({
        project: "SRX1",
        issues: [
          { issue: "SRX1-2", title: "A second change rates its plan", ratings: [] },
          { issue: "SRX1-1", title: "One issue walks to done", ratings: [] },
        ],
      })}\n`
    );
    const source = bash(`${defs("plans_source")}\n${WORLD_VARS}\nplans_source "$1" "$2"`, [
      path.join(plans, "plans-answer.json"),
      "a".repeat(40),
    ]);
    expect({ code: source.code, stderr: source.stderr }).toEqual({ code: 0, stderr: "" });
    writeFileSync(path.join(plans, "plans-answer.source"), source.stdout);
    // The caller's environment, not the test's own: the label's build needs the caller's Go and
    // Bun caches.
    const env: Record<string, string | undefined> = {
      ...process.env,
      SKILL_SCENARIOS_WORK: rigWork,
      SKILL_SCENARIOS_MODEL: "standin",
      SKILL_SCENARIOS_PLANS_ANSWER: plans,
      SKILL_SCENARIOS_OMP: omp,
      SKILL_SCENARIOS_OWNER_WALK_CASE: "child-B-claude",
      // Each service's readiness wait (rig.sh's header, "Every wait for a service the rig
      // starts"): each run builds and starts its own Dispatch server inside it, which took more
      // than 10 s in a 2-CPU Legion pod, and a service that never says it is ready still fails the
      // row here, not at the 1,500 s default.
      SKILL_SCENARIOS_TIMEOUT: "120",
      // Each turn's bound, and the control's wait for the notice turn that must not come. The
      // positive's session claimed its role 1.0 s after claims/ready, its card came 0.01 s after
      // the claim and its turn ended 0.5 s after that (on a box at a load of 300), and the rig
      // looks at a run's end every 10 s (rpc.sh's rpc_poll): so the control's second look, 10 s
      // after claims/ready, reads a card it should not have got and the turn that card started.
      // A shorter bound would wait as long, since the look's sleep is not cut short.
      SKILL_SCENARIOS_TURN_TIMEOUT: "10",
      SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS: "1000",
      SKILL_SCENARIOS_LAUNCHES: "1",
      ...(podServices
        ? {
            SKILL_SCENARIOS_POSTGRES_URL: process.env.LEGION_TEST_PG_DSN,
            SKILL_SCENARIOS_NATS_URL: process.env.LEGION_TEST_NATS_URL,
          }
        : { SKILL_SCENARIOS_POSTGRES_URL: undefined, SKILL_SCENARIOS_NATS_URL: undefined }),
    };
    const rigSh = path.join(scenarios, "rig.sh");
    // Each profile is bounded too: a sync spawn holds the event loop, so the row's own timeout
    // could not stop it.
    const profile = (label: string, ...options: string[]) => {
      const ran = Bun.spawnSync(["bash", rigSh, "profile", label, root, ...options], {
        env,
        cwd: root,
        timeout: 900_000,
      });
      return { code: ran.exitCode, out: `${ran.stdout}${ran.stderr}` };
    };
    // Labels of this execution alone, used to find each run in the map.
    const suffix = randomBytes(4).toString("hex");
    const positiveLabel = `notice-${suffix}`;
    const controlLabel = `notice-control-${suffix}`;
    for (const [label, ...options] of [[positiveLabel], [controlLabel, "--no-launch-notices"]]) {
      const profiled = profile(label, ...options);
      expect({
        label,
        code: profiled.code,
        out: profiled.code === 0 ? "" : profiled.out,
      }).toEqual({ label, code: 0, out: "" });
    }

    // One batch, its services up once: the positive's cell, then the control's. Its output goes to
    // files: a pipe nobody reads while it runs would fill and stop it.
    const batchLog = path.join(rigWork, "batch");
    const batch = Bun.spawn(
      ["bash", rigSh, "batch-scored", "owner-walk", "1", positiveLabel, controlLabel],
      { env, cwd: root, stdout: Bun.file(`${batchLog}.out`), stderr: Bun.file(`${batchLog}.err`) }
    );
    started(batch);
    const batchOut = () =>
      ["out", "err"].map((stream) => readFileSync(`${batchLog}.${stream}`, "utf8")).join("");
    const batchTail = () => batchOut().trimEnd().split("\n").slice(-15).join("\n");
    let ended: number | undefined;
    void batch.exited.then((code) => {
      ended = code;
    });
    // The run under the name the map gives it (rig.sh's header, "the map").
    const headRun = path.join(
      rigWork,
      "maps",
      "runs",
      `owner-walk-child-B-claude-${positiveLabel}-1`
    );
    // The positive's row signals that its run has ended. The batch is another process; wait at
    // most ten minutes for its row, and check below that the control had not yet claimed.
    const headRow = path.join(headRun, "row.json");
    const until = Date.now() + 600_000;
    while (ended === undefined && !existsSync(headRow) && Date.now() < until) await Bun.sleep(250);
    if (!existsSync(headRow))
      throw new Error(
        `the child owner's run wrote no row; the batch's last lines:\n${batchTail()}`
      );
    const notice = seen(headRun, "").published[0];
    // A batch that ends with no notice published says why in its output: a rig error's reason.
    if (notice === undefined)
      throw new Error(
        `the child owner's launch published no notice; the batch's last lines:\n${batchTail()}`
      );

    // The control's copy, kept once the positive's session is gone, as the label's launch keeps a
    // notice: the reviewer's role of the same issue has no holder in the batch, so the listener
    // keeps it.
    const servicesEnv = path.join(rigWork, "services", "env");
    const services = existsSync(servicesEnv) ? readFileSync(servicesEnv, "utf8") : "";
    const url = /^ENVOY_URL=(.*)$/m.exec(services)?.[1];
    const tokenFile = /^ENVOY_TOKEN_FILE=(.*)$/m.exec(services)?.[1];
    // The file can name a credential in its NATS URL, so the failure names no line of it.
    if (url === undefined || tokenFile === undefined)
      throw new Error(
        `the batch's services file names no listener after the positive's run (the batch ${ended === undefined ? "still runs" : `ended with ${ended}`}); the batch's last lines:\n${batchTail()}`
      );
    const other = `${notice.topic.slice(0, -"architect".length)}reviewer`;
    const answered = await fetch(`${url}/v1/messages/publish`, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Authorization: `Bearer ${readFileSync(tokenFile, "utf8").trim()}`,
      },
      // The listener keeps a copy for a role nobody holds only for a publish that names its
      // source session (#5412): the dead letter of a copy that expires goes to that session.
      body: JSON.stringify({
        topic: other,
        message: notice.message,
        dedupe_key: "rig-notice-control",
        source_session: "rig-notice-control",
        keep: true,
      }),
    });
    const publish = { status: answered.status, body: (await answered.text()).slice(0, 300) };
    const publishedAt = Date.now();

    const code = await batch.exited;
    expect({ code, out: code === 0 ? "" : batchOut() }).toEqual({ code: 0, out: "" });
    const kept = seen(headRun, notice.message);
    expect({
      out: kept.out,
      published: kept.published.length,
      topic: notice.topic.endsWith("-architect"),
      card: kept.card >= 0,
      answer: kept.answer > kept.card,
    }).toEqual({ out: "exit=0", published: 1, topic: true, card: true, answer: true });

    expect(publish).toEqual({ status: 202, body: expect.stringContaining(other) });
    const runs = readdirSync(path.join(rigWork, "maps", "runs"))
      .filter((name) => name.startsWith(`owner-walk-child-B-claude-${controlLabel}-`))
      .sort();
    expect(runs).toEqual([`owner-walk-child-B-claude-${controlLabel}-1`]);
    for (const name of runs) {
      const run = path.join(rigWork, "maps", "runs", name);
      // The claim hands the session what the listener kept for its role: one before the publish
      // could not take the copy, and one that never came could take nothing.
      const claim = entriesOf(run).find(
        (entry) => entry.type === "custom" && entry.customType === "envoy-role-claim"
      );
      const held = path.join(run, "held.txt");
      expect({
        name,
        ...seen(run, notice.message),
        claimedAfterPublish: Date.parse(claim?.timestamp ?? "") > publishedAt,
        held: existsSync(held) ? readFileSync(held, "utf8") : "no held.txt",
      }).toEqual({
        name,
        out: "exit=bound",
        published: [],
        card: -1,
        answer: -1,
        claimedAfterPublish: true,
        held: "the run did not end within 10 seconds: no turn started\n",
      });
    }
  }
});

describe("scored-job.sh", () => {
  /** A repository holding a copy of scored-job.sh beside a planted rig.sh, and a planted bun on
   * PATH that answers `install` and `owner-walk.ts cases`. The planted rig.sh records each call and
   * the variables it was handed, and plays one scored run and one rig error of the case, each
   * under the name the map gives it (rig.sh's header, "the map"). */
  function plantedJob() {
    const repo = freshDir("job-repo");
    const here = path.join(repo, "packages/pi-legion/scripts/skill-scenarios");
    mkdirSync(here, { recursive: true });
    cpSync(path.join(scenarios, "scored-job.sh"), path.join(here, "scored-job.sh"));
    writeFileSync(
      path.join(here, "rig.sh"),
      String.raw`#!/usr/bin/env bash
work=$SKILL_SCENARIOS_WORK
printf '%s\n' "$*" >>"$work/rig-calls"
if [ "$2" = controller-p0 ]; then
  case $1 in
  batch-scored) printf 'family=%s owner_case=%s plans=%s\n' "$SKILL_SCENARIOS_FAMILY" "$SKILL_SCENARIOS_OWNER_WALK_CASE" "$SKILL_SCENARIOS_PLANS_ANSWER" >>"$work/rig-env"; exit ;;
  cell) echo "cell controller-p0 $3 $4: 1 runs, 1 scored, 0 rig errors, count $5; verdict pass"; exit ;;
  rows) echo 'row {"scenario":"controller-p0"}'; exit ;;
  esac
fi
case $1 in
batch-scored)
  printf 'case=%s model=%s route=%s provider=%s pg=%s nats=%s omp=%s plans=%s\n' "$SKILL_SCENARIOS_OWNER_WALK_CASE" "$SKILL_SCENARIOS_MODEL" \
    "$LEGION_E2E_MODEL_ROUTE" "$LEGION_E2E_MODEL_PROVIDER" "$SKILL_SCENARIOS_POSTGRES_URL" "$SKILL_SCENARIOS_NATS_URL" "$SKILL_SCENARIOS_OMP" "$SKILL_SCENARIOS_PLANS_ANSWER" >>"$work/rig-env"
  printf 'provider_model=%s provider_file=%s\n' "$LEGION_E2E_MODEL_PROVIDER_MODEL" "$LEGION_E2E_MODEL_PROVIDER_FILE" >>"$work/rig-env"
  runs=$work/maps/runs
  mkdir -p "$runs/owner-walk-$SKILL_SCENARIOS_OWNER_WALK_CASE-$4-1" "$runs/owner-walk-$SKILL_SCENARIOS_OWNER_WALK_CASE-$4-2/logs"
  echo '{"outcome":"scored"}' >"$runs/owner-walk-$SKILL_SCENARIOS_OWNER_WALK_CASE-$4-1/row.json"
  echo '{"outcome":"rig-error"}' >"$runs/owner-walk-$SKILL_SCENARIOS_OWNER_WALK_CASE-$4-2/row.json"
  echo 'the planted daemon line' >"$runs/owner-walk-$SKILL_SCENARIOS_OWNER_WALK_CASE-$4-2/logs/daemon.log"
  ;;
label-tree) mkdir -p "$work/label-trees/$2/tree" ;;
rows) echo 'row {"outcome":"scored","run":"owner-walk-root-B-claude-head-1"}' && echo 'reach owner-walk-root-B-claude-head-1: bash names storage.googleapis.com (session s, message 1)' ;;
cell) echo "cell owner-walk head root-B-claude: 2 runs, 1 scored, 1 rig errors, count $5; each clause: read 0 of 1; runs passed 0 of 1; verdict fail" ;;
restore-stored) [ -z "$RESTORE_FAILS" ] || { echo "skill-scenarios: the get of runs/planted.tar.gz failed" >&2; exit 1; } ;;
esac
`
    );
    git(repo, "init", "-q");
    git(repo, "add", "-A");
    git(repo, "commit", "-qm", "the job");
    const bin = freshDir("job-bin");
    writeFileSync(
      path.join(bin, "bun"),
      String.raw`#!/bin/sh
case "$1 $2" in
"install --frozen-lockfile") printf 'install %s\n' "$PWD" >>"$SKILL_SCENARIOS_WORK/rig-calls" ;;
*"/owner-walk.ts cases") printf 'root-A-claude 3\nroot-B-claude 3\nchild-B-claude 3\nroot-D-claude 3\nroot-E-claude 3\nroot-B-gpt 3\n' ;;
*"/controller-p0.ts cases")
  if [ -n "$CONTROLLER_CASES" ]; then printf '%s\n' "$CONTROLLER_CASES"; else printf 'claude 5\ngpt 5\n'; fi
  ;;
*"/score.ts cells")
  printf 'cells %s\n' "$4" >>"$SKILL_SCENARIOS_WORK/rig-calls"
  if [ "$4" = controller-p0 ]; then printf '%s\n' "$5" >"$SKILL_SCENARIOS_WORK/cells-counts"; fi
  ;;
*) echo "the planted bun has no answer to $*" >&2; exit 9 ;;
esac
`,
      { mode: 0o755 }
    );
    const work = freshDir("job-work");
    const run = (
      env: Record<string, string>,
      args = ["owner-walk", "head", "--case", "root-B-claude", "--count", "1"]
    ) => {
      const result = childSpawn(
        { ...RIG_STEP, part: "scored-job.sh" },
        ["bash", path.join(here, "scored-job.sh"), ...args],
        { PATH: `${bin}:${callerPath}`, SKILL_SCENARIOS_WORK: work, ...env }
      );
      const read = (file: string) =>
        existsSync(path.join(work, file)) ? readFileSync(path.join(work, file), "utf8") : "";
      return {
        code: result.exitCode,
        stdout: result.stdout.toString(),
        stderr: result.stderr.toString(),
        calls: read("rig-calls"),
        env: read("rig-env"),
        cellsCounts: read("cells-counts"),
      };
    };
    return { repo: realpathSync(repo), work, run };
  }
  const pod = {
    LEGION_TEST_PG_DSN: "postgres://ci@127.0.0.1:5432/postgres",
    LEGION_TEST_NATS_URL: "nats://127.0.0.1:4222",
    LEGION_TEST_OMP: "/work/omp/bin/omp",
  };

  test("controller-p0 T34: pair builds the control from the label commit and scores both labels in one batch", () => {
    const standin = { ...pod, SKILL_SCENARIOS_MODEL: "standin" };
    const { repo, work, run } = plantedJob();
    const commit = git(repo, "rev-parse", "HEAD").trim();
    const controls = path.join(repo, "packages/pi-legion/scripts/skill-scenarios/controls");
    const base = path.join(work, "label-trees/base-step3/tree");
    const job = run(standin, ["controller-p0", "pair", "--case", "gpt", "--count", "2"]);
    expect({ code: job.code, stderr: job.stderr }).toEqual({ code: 0, stderr: "" });
    expect(job.calls.trim().split("\n")).toEqual([
      `install ${repo}`,
      `profile head ${repo}`,
      `label-tree base-step3 ${commit} ${controls}/controller-p0-base-step3.txt`,
      `install ${base}`,
      `profile base-step3 ${base}`,
      "batch-scored controller-p0 2 head base-step3",
      "rows controller-p0",
      "cells controller-p0",
      "cell controller-p0 head gpt 2",
      "cell controller-p0 base-step3 gpt 2",
    ]);
    expect(JSON.parse(job.cellsCounts)).toEqual({ "head\tgpt": 2, "base-step3\tgpt": 2 });
    expect(job.env).toBe("family=gpt owner_case= plans=\n");
    const lines = job.stdout
      .split("\n")
      .filter((line) => line.startsWith("scored-job controller-p0 pair "));
    expect(lines).toEqual(
      ["head", "base-step3"].map(
        (label) =>
          `scored-job controller-p0 pair gpt, label ${label}: 1 runs, 1 scored, 0 rig errors, count 2; verdict pass`
      )
    );
    const family = plantedJob().run({ ...standin, SKILL_SCENARIOS_FAMILY: "claude" }, [
      "controller-p0",
      "pair",
    ]);
    expect(family.code).toBe(0);
    expect(family.calls).toContain("batch-scored controller-p0 5 head base-step3\n");
    for (const [args, why] of [
      [["controller-p0", "head", "--case", "gpt"], "pair"],
      [["controller-p0", "pair"], "SKILL_SCENARIOS_FAMILY"],
    ] as const) {
      const refused = plantedJob().run(standin, [...args]);
      expect({ code: refused.code, calls: refused.calls }).toEqual({ code: 2, calls: "" });
      expect(refused.stderr).toContain(why);
    }
  });

  test("controller-p0 Job takes one literal family from controller-p0.ts cases", () => {
    const standin = {
      ...pod,
      SKILL_SCENARIOS_MODEL: "standin",
      CONTROLLER_CASES: "claude 5\nnova-alt 7",
    };
    const job = plantedJob().run(standin, ["controller-p0", "pair", "--case", "nova-alt"]);
    expect({ code: job.code, stderr: job.stderr }).toEqual({ code: 0, stderr: "" });
    expect(job.env).toBe("family=nova-alt owner_case= plans=\n");
    expect(job.calls).toContain("batch-scored controller-p0 7 head base-step3\n");
    for (const family of ["gpt", ".*", "--help", "claude 5\nnova-alt"]) {
      const refused = plantedJob().run(standin, ["controller-p0", "pair", "--case", family]);
      expect({ code: refused.code, calls: refused.calls }).toEqual({ code: 2, calls: "" });
      expect(refused.stderr).toBe(
        "scored-job: controller-p0 takes one family: set SKILL_SCENARIOS_FAMILY to claude or nova-alt, or name --case claude or nova-alt\n"
      );
    }
  });

  // Catches: a Job that skips a step, runs them out of order, hands the rig another case, store or
  // Oh My Pi than the pod's, hides a rig error's logs, or ends on a line that is not its cell's.
  test("scored-job.sh owner-walk head --case root-B-claude --count 1 with the model stand-in calls the rig's steps in order and prints each row and the cell's last line", () => {
    const { repo, work, run } = plantedJob();
    const job = run({ ...pod, SKILL_SCENARIOS_MODEL: "standin" });
    expect({ code: job.code, stderr: job.stderr }).toEqual({ code: 0, stderr: "" });
    expect(job.calls).toBe(
      [
        `install ${repo}`,
        `plans-capture ${repo} ${work}/plans`,
        `profile head ${repo}`,
        "batch-scored owner-walk 1 head",
        "rows owner-walk",
        "cell owner-walk head root-B-claude 1",
        "",
      ].join("\n")
    );
    expect(job.env).toBe(
      `case=root-B-claude model=standin route= provider= pg=${pod.LEGION_TEST_PG_DSN} nats=${pod.LEGION_TEST_NATS_URL} omp=${pod.LEGION_TEST_OMP} plans=${work}/plans\n` +
        "provider_model= provider_file=\n"
    );
    const lines = job.stdout.trim().split("\n");
    expect(lines).toContain("scored-job: the model: the model stand-in (model-standin.ts)");
    expect(lines).toContain('row {"outcome":"scored","run":"owner-walk-root-B-claude-head-1"}');
    expect(lines).toContain(
      "reach owner-walk-root-B-claude-head-1: bash names storage.googleapis.com (session s, message 1)"
    );
    const tail = lines.indexOf(
      "scored-job: rig error owner-walk-root-B-claude-head-2: the last lines of maps/runs/owner-walk-root-B-claude-head-2/logs/daemon.log"
    );
    expect(lines[tail + 1]).toBe("  the planted daemon line");
    expect(lines.at(-1)).toBe(
      "scored-job owner-walk head root-B-claude, label head: 2 runs, 1 scored, 1 rig errors, count 1; each clause: read 0 of 1; runs passed 0 of 1; verdict fail"
    );
  });

  // Catches: a Job that builds a label its cases do not run on, so a form-E Job stops on ctl-d's
  // tree wherever D's patch does not apply; and a control tree profiled before its packages are
  // installed, or with none installed, whose plugin pack has no node_modules to build through.
  // The installs are in the same log as the rig's calls, so their order is read with it.
  test("scored-job.sh controls --case builds that case's label alone: its tree, its packages, then its profile", () => {
    const standin = { ...pod, SKILL_SCENARIOS_MODEL: "standin" };
    const builds = (form: string) => {
      const { repo, work, run } = plantedJob();
      const job = run(standin, [
        "owner-walk",
        "controls",
        "--case",
        `root-${form}-claude`,
        "--count",
        "1",
      ]);
      return {
        code: job.code,
        stderr: job.stderr,
        calls: job.calls
          .split("\n")
          .filter((call) => /^(label-tree|unpatch-holds|install|profile|batch-scored) /.test(call)),
        repo,
        commit: git(repo, "rev-parse", "HEAD").trim(),
        controls: path.join(repo, "packages/pi-legion/scripts/skill-scenarios/controls"),
        trees: path.join(work, "label-trees"),
      };
    };
    const e = builds("E");
    expect({ code: e.code, stderr: e.stderr, calls: e.calls }).toEqual({
      code: 0,
      stderr: "",
      calls: [
        `install ${e.repo}`,
        `label-tree ctl-e ${e.commit} ${e.controls}/owner-walk-E.txt`,
        `install ${e.trees}/ctl-e/tree`,
        `profile ctl-e ${e.trees}/ctl-e/tree`,
        "batch-scored owner-walk 1 ctl-e",
      ],
    });
    const d = builds("D");
    expect({ code: d.code, stderr: d.stderr, calls: d.calls }).toEqual({
      code: 0,
      stderr: "",
      calls: [
        `install ${d.repo}`,
        `label-tree ctl-d ${d.commit} ${d.controls}/owner-walk-D.txt`,
        `unpatch-holds ctl-d ${d.controls}/patches/owner-walk-D.patch`,
        `install ${d.trees}/ctl-d/tree`,
        `profile ctl-d ${d.trees}/ctl-d/tree`,
        "batch-scored owner-walk 1 ctl-d",
      ],
    });
  });

  // Catches: a restarted Job that launches before it has put back the runs its earlier pods
  // stored; one that goes on past a store it could not read, and so runs again, and stores over,
  // names it already holds; and a Job with no store that asks for one.
  test("scored-job.sh with RT_STORE restores the Job's stored runs before anything else, stops when the restore fails, and without it restores none", () => {
    const standin = { ...pod, SKILL_SCENARIOS_MODEL: "standin" };
    const stored = plantedJob();
    const job = stored.run({ ...standin, RT_STORE: "/work/bin/rt-store" });
    expect({ code: job.code, stderr: job.stderr }).toEqual({ code: 0, stderr: "" });
    expect(job.calls.split("\n").slice(0, 2)).toEqual([
      "restore-stored owner-walk",
      `install ${stored.repo}`,
    ]);
    const failing = plantedJob();
    const stopped = failing.run({ ...standin, RT_STORE: "/work/bin/rt-store", RESTORE_FAILS: "1" });
    expect({ code: stopped.code, calls: stopped.calls, stderr: stopped.stderr }).toEqual({
      code: 1,
      calls: "restore-stored owner-walk\n",
      stderr: "skill-scenarios: the get of runs/planted.tar.gz failed\n",
    });
    const bare = plantedJob();
    const none = bare.run(standin);
    expect({ code: none.code, restores: none.calls.includes("restore-stored") }).toEqual({
      code: 0,
      restores: false,
    });
  });

  /** scored-job.sh's arguments for one run of a case on the head label. */
  const headCase = (kase: string) => ["owner-walk", "head", "--case", kase, "--count", "1"];

  // Catches: a Job with no stand-in that runs on whatever route the pod gives, or with no gateway
  // it was told of; a provider that exists only to point at the gateway; a GPT block that names its
  // api on the provider, which leaves models of OpenAI's catalog on OpenAI's host with the gateway
  // key (the route row below measures it); a model the catalog lacks or gets wrong written without
  // the gateway's limits; and a GPT run on the gateway's group name, which no model of the built-in
  // catalog has. Its control: the same Job without the gateway's root, which starts nothing.
  test("scored-job.sh without the model stand-in takes Oh My Pi's built-in provider of its family, and refuses to start without the gateway's root or on a prefixed id", () => {
    const refused = plantedJob().run(pod);
    expect({ code: refused.code, calls: refused.calls }).toEqual({ code: 2, calls: "" });
    expect(refused.stderr).toContain("SKILL_SCENARIOS_GATEWAY_URL is unset");
    // The key command the runner's --model-gateway writes, scored-job.sh's default.
    const modelToken = "!/work/bin/model-token";
    const gateway = { ...pod, SKILL_SCENARIOS_GATEWAY_URL: "http://gateway.example.invalid:4000/" };
    const block = (provider: string, baseUrl: string, level: object, models: object[]) => ({
      providers: {
        [provider]: { baseUrl, ...level, apiKey: modelToken, authHeader: true, models },
      },
    });
    const jobOf = (model: string, kase: string) => {
      const { work, run } = plantedJob();
      const job = run({ ...gateway, SKILL_SCENARIOS_MODEL_ID: model }, headCase(kase));
      expect({ code: job.code, stderr: job.stderr }).toEqual({ code: 0, stderr: "" });
      const file: unknown = JSON.parse(readFileSync(path.join(work, "providers.yml"), "utf8"));
      return { job, file, work };
    };
    const claude = jobOf("claude-opus-5-5", "root-B-claude");
    expect(claude.job.env).toContain("model= route=provider provider=anthropic ");
    expect(claude.job.env).toContain(
      `provider_model=claude-opus-5-5 provider_file=${claude.work}/providers.yml\n`
    );
    expect(claude.file).toEqual(
      block("anthropic", "http://gateway.example.invalid:4000", { api: "anthropic-messages" }, [
        { id: "claude-opus-5-5" },
      ])
    );
    expect(claude.job.stdout).toContain("scored-job: the model: anthropic/claude-opus-5-5\n");
    const gpt = jobOf("gpt-6.1-sol", "root-B-gpt");
    expect(gpt.job.env).toContain("model= route=provider provider=openai ");
    expect(gpt.job.env).toContain(
      `provider_model=gpt-6.1-sol provider_file=${gpt.work}/providers.yml\n`
    );
    // The GPT model names its api and its baseUrl, and the provider names neither api nor scope,
    // so its baseUrl covers every model of OpenAI's catalog.
    const v1 = "http://gateway.example.invalid:4000/v1";
    const responses = { api: "openai-responses", baseUrl: v1 };
    expect(gpt.file).toEqual(
      block("openai", v1, {}, [{ id: "gpt-6.1-sol", contextWindow: 922000, ...responses }])
    );
    // A model the pinned catalog does not hold takes the gateway's own limits.
    expect(jobOf("gpt-6.2-sol", "root-B-gpt").file).toEqual(
      block("openai", v1, {}, [
        {
          id: "gpt-6.2-sol",
          reasoning: true,
          input: ["text", "image"],
          contextWindow: 922000,
          maxTokens: 128000,
          ...responses,
        },
      ])
    );
    // The gateway's own group name, which the old gateway-openai provider took, names no model of
    // the built-in provider's catalog.
    const prefixed = plantedJob().run(
      { ...gateway, SKILL_SCENARIOS_MODEL_ID: "openai/gpt-6.1-sol" },
      headCase("root-B-gpt")
    );
    expect({ code: prefixed.code, calls: prefixed.calls }).toEqual({ code: 2, calls: "" });
    expect(prefixed.stderr).toContain(
      "SKILL_SCENARIOS_MODEL_ID is 'openai/gpt-6.1-sol': name the bare gateway id, with no provider before it, as Oh My Pi's built-in openai provider sends it (gpt-6.1-sol, say)"
    );
  });

  const omp = process.env.LEGION_TEST_OMP;
  const skipOmp = omp === undefined && process.env.GITHUB_ACTIONS !== "true";
  if (skipOmp)
    console.error(
      "UNKNOWN: rig.test.ts's route row runs the real Oh My Pi and needs LEGION_TEST_OMP (the runner's --omp sets it); it does not run here"
    );

  /** A stand-in for the model gateway on 127.0.0.1 that answers every request 404, its model list
   * among them, so a provider keeps the catalog it bundles, and records each request it received. */
  function gatewayStandIn() {
    const calls: { path: string; status: number }[] = [];
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        calls.push({ path: `${request.method} ${new URL(request.url).pathname}`, status: 404 });
        return Response.json({ error: { message: "not found" } }, { status: 404 });
      },
    });
    return { url: `http://127.0.0.1:${server.port}`, calls, stop: () => server.stop(true) };
  }

  /** The profile that scored-job.sh's own provider file makes for a FAMILY run on MODEL, with the
   * gateway's root at GATEWAY: the planted rig records what the Job exported, and rig.sh's own
   * install_provider_route builds the profile from it. Its key command, under DIR, prints
   * `stand-in-key`. */
  function jobProfile(dir: string, family: "claude" | "gpt", model: string, gateway: string) {
    const key = path.join(dir, "model-key");
    writeFileSync(key, "#!/bin/sh\necho stand-in-key\n", { mode: 0o755 });
    const { work, run } = plantedJob();
    const job = run(
      {
        ...pod,
        SKILL_SCENARIOS_GATEWAY_URL: gateway,
        SKILL_SCENARIOS_MODEL_ID: model,
        SKILL_SCENARIOS_MODEL_KEY_COMMAND: key,
      },
      headCase(`root-B-${family}`)
    );
    expect({ code: job.code, stderr: job.stderr }).toEqual({ code: 0, stderr: "" });
    // What the Job exported to the rig, as the planted rig recorded it: `<name>=<value>` words.
    const exported = Object.fromEntries(
      job.env
        .trim()
        .split(/\s+/)
        .map((word): [string, string] => {
          const [name, value] = word.split(/=(.*)/s);
          return [name, value];
        })
    );
    const { route: routeName, provider, provider_file: file } = exported;
    const { provider_model: runs } = exported;
    expect({ routeName, runs, file }).toEqual({
      routeName: "provider",
      runs: model,
      file: path.join(work, "providers.yml"),
    });
    const profile = profileDir();
    const built = route(
      profile,
      {
        LEGION_E2E_MODEL_ROUTE: routeName,
        LEGION_E2E_MODEL_PROVIDER_FILE: file,
        LEGION_E2E_MODEL_PROVIDER: provider,
      },
      runs
    );
    expect({ code: built.code, stderr: built.code === 0 ? "" : built.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    const agent = path.join(profile, "home/.omp/profiles/skills-test/agent");
    return { profile, agent, provider, runs };
  }

  /** An Oh My Pi extension that, as the process ends, writes each model of the registry of the
   * provider ROUTE_PROBE_PROVIDER names to ROUTE_PROBE_OUT: its id, kind, api and baseUrl, which
   * `omp models --json` does not print, and whether its key is the profile's (`stand-in-key`).
   * It writes the rows before it reads the keys, so a key read that the 2-second budget of
   * `session_shutdown` cuts short leaves each row's key `unread`, never a row missing. */
  const routeProbe = String.raw`import { writeFileSync } from "node:fs";
const out = process.env.ROUTE_PROBE_OUT;
const provider = process.env.ROUTE_PROBE_PROVIDER;
export default function routeProbe(pi) {
  pi.on("session_shutdown", async (_event, ctx) => {
    const models = ctx.modelRegistry.getAll("all").filter((model) => model.provider === provider);
    const row = (model, key) => ({ id: model.id, kind: model.kind ?? "chat", api: model.api, baseUrl: model.baseUrl ?? "", key });
    writeFileSync(out, JSON.stringify(models.map((model) => row(model, "unread"))));
    const keys = await Promise.all(
      models.map((model) =>
        ctx.modelRegistry.getApiKey(model).then(
          (key) => (key === "stand-in-key" ? "gateway" : key === undefined ? "none" : "other"),
          (error) => "error: " + error
        )
      )
    );
    writeFileSync(out, JSON.stringify(models.map((model, i) => row(model, keys[i]))));
  });
}
`;
  interface RouteRow {
    id: string;
    kind: string;
    api: string;
    baseUrl: string;
    key: string;
  }
  /** What the pinned omp (BIN) holds of PROVIDER under PROFILE: the selectors that
   * `omp models PROVIDER --json --kind all` lists, and the registry's rows of that provider from
   * routeProbe, loaded in the same process. DIR holds the probe and its rows. */
  async function registryRows(bin: string, dir: string, profile: string, provider: string) {
    const probe = path.join(dir, "route-probe.js");
    const out = path.join(dir, "route-rows.json");
    writeFileSync(probe, routeProbe);
    rmSync(out, { force: true });
    const listing = Bun.spawn(
      [bin, "models", provider, "--json", "--kind", "all", "--no-extensions", "-e", probe],
      {
        cwd: dir,
        env: {
          HOME: path.join(profile, "home"),
          OMP_PROFILE: "skills-test",
          PATH: "/usr/local/bin:/usr/bin:/bin",
          PI_NOTIFICATIONS: "off",
          PI_NO_TITLE: "1",
          ROUTE_PROBE_OUT: out,
          ROUTE_PROBE_PROVIDER: provider,
        },
        stdout: "pipe",
        stderr: "pipe",
        timeout: 120_000,
      }
    );
    const [code, stdout, stderr] = await Promise.all([
      listing.exited,
      new Response(listing.stdout).text(),
      new Response(listing.stderr).text(),
    ]);
    let listed: string[] = [];
    try {
      const parsed = JSON.parse(stdout) as { models: { selector: string }[] };
      listed = parsed.models.map((model) => model.selector);
    } catch {
      // A listing that printed no JSON lists nothing, which the row's floors refuse.
    }
    const rows: RouteRow[] = existsSync(out) ? JSON.parse(readFileSync(out, "utf8")) : [];
    return { code, stderr, listed, rows };
  }

  // R7 of the provider entry: no model of the provider the Job's block replaces goes to the
  // vendor's host, since the block's key reaches every one of them. Oh My Pi scopes a provider
  // block's baseUrl to the apis its listed models inherit it with, or to its provider-level api,
  // and a model of any other api keeps the catalog's host (model-registry.ts, `baseUrlApis`). The
  // row builds each family's profile from the `providers.yml` scored-job.sh itself writes
  // (jobProfile), lists every model kind of the provider with the pinned omp, and reads each row's
  // baseUrl from the same registry (routeProbe). Its control runs first: the GPT profile with the
  // api moved back onto the provider and off each model, the shape scored-job.sh wrote before,
  // which must leave rows off the gateway's root, with the same row count as the profile itself.
  //
  // Catches: a provider block that leaves a model of its provider's catalog on the vendor's host
  // with the gateway key, and a listing that read nothing.
  test.skipIf(skipOmp)(
    "every model of the built-in provider the Job's file replaces has its baseUrl under the gateway's root, where a provider-level api leaves catalog models on the vendor's host",
    async () => {
      if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
      const reading = async (
        family: "claude" | "gpt",
        model: string,
        shape: "file" | "provider-level api"
      ) => {
        const dir = freshDir(`route-${family}-${shape === "file" ? "file" : "control"}`);
        const gateway = gatewayStandIn();
        try {
          const { profile, agent, provider, runs } = jobProfile(dir, family, model, gateway.url);
          const root = family === "claude" ? gateway.url : `${gateway.url}/v1`;
          const file = path.join(agent, "models.yml");
          const models = JSON.parse(readFileSync(file, "utf8"));
          const block: { api?: string; models: { id: string; api?: string; baseUrl?: string }[] } =
            models.providers[provider];
          if (shape === "provider-level api") {
            block.api = "openai-responses";
            block.models = block.models.map(({ api: _a, baseUrl: _b, ...entry }) => entry);
            writeFileSync(file, `${JSON.stringify(models, null, 2)}\n`);
          }
          const read = await registryRows(omp, dir, profile, provider);
          const off = read.rows.filter(
            (row) => row.baseUrl !== root && !row.baseUrl.startsWith(`${root}/`)
          );
          const apis = [...new Set(read.rows.map((row) => row.api))].sort();
          console.error(
            `route reading, ${family} file, ${shape === "file" ? "as scored-job.sh writes it" : "control: api on the provider"}: omp models ${provider} --json --kind all listed ${read.listed.length}, the registry holds ${read.rows.length} (apis ${apis.join(", ")}); off the gateway's root ${off.length}${off.map((row) => `\n  ${provider}/${row.id} (${row.kind}, ${row.api}) at ${row.baseUrl || "no baseUrl"}, key ${row.key}`).join("")} (listing exit ${read.code}; gateway calls: ${gateway.calls.map((call) => `${call.path} ${call.status}`).join(", ") || "none"})`
          );
          expect({ code: read.code, stderr: read.code === 0 ? "" : read.stderr }).toEqual({
            code: 0,
            stderr: "",
          });
          // The probe read the registry the listing printed: each listed model is one of its rows.
          const ids = new Set(read.rows.map((row) => `${provider}/${row.id}`));
          expect(read.listed.filter((selector) => !ids.has(selector))).toEqual([]);
          return { read, off, root, runs };
        } finally {
          gateway.stop();
        }
      };
      // Every reading is taken before any is judged, so a file that fails one still shows the rest.
      const control = await reading("gpt", "gpt-6.1-sol", "provider-level api");
      const gpt = await reading("gpt", "gpt-6.1-sol", "file");
      const claude = await reading("claude", "claude-opus-5-5", "file");
      expect(control.off.length).toBeGreaterThan(0);
      // A listing that read nothing passes no reading: OpenAI's catalog at the pin is 79 models, and
      // the control lists and holds as many as the file does.
      expect(gpt.read.listed.length).toBeGreaterThanOrEqual(70);
      expect({
        listed: gpt.read.listed.length,
        rows: gpt.read.rows.length,
        off: gpt.off,
      }).toEqual({
        listed: control.read.listed.length,
        rows: control.read.rows.length,
        off: [],
      });
      // The runs' model keeps the Responses API at the gateway's /v1.
      const row = gpt.read.rows.find((entry) => entry.id === gpt.runs);
      expect({ api: row?.api, baseUrl: row?.baseUrl }).toEqual({
        api: "openai-responses",
        baseUrl: gpt.root,
      });
      // Anthropic's catalog at the pin is 21 models, each of anthropic-messages, the block's own api.
      expect(claude.read.listed.length).toBeGreaterThanOrEqual(18);
      expect(claude.off).toEqual([]);
    },
    300_000
  );
});
