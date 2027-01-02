import { describe, expect, test } from "bun:test";
import {
  appendFileSync,
  chmodSync,
  cpSync,
  existsSync,
  lstatSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  realpathSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { homedir } from "node:os";
import path from "node:path";
import { isDeepStrictEqual } from "node:util";
import { linkOmpNatives } from "@legion/pi-shared/test/omp-natives";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { hostTool, skipWithout } from "@legion/test-fixtures/host-tools";
import { fileLimit } from "@legion/test-fixtures/row-clock";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";
import { caseHookTimeout } from "../../../../bazel/bun/case-hook";
import { rowWaits } from "../../../../scripts/e2e/lib/row-waits";
import {
  scriptAssignments,
  scriptFunctions,
  shellQuote,
} from "../../../../scripts/e2e/lib/script-functions";
import { controllerP0Prebuilts } from "./controller-p0-services";
import { OWNER_WALK_STAGES } from "./owner-walk";
import { REQUEST_TIMEOUT_MS } from "./production-dispatch";
import {
  bunBinLine,
  natsWithToken,
  SYSTEMCTL_USER_MANAGER,
  useRigShell,
} from "./rig-test-fixtures";
import { RIG_WORLD, WORLD_PROJECT, worldIssueKey } from "./rig-world";
import { sha256 } from "./scored-run-fixtures";
import { RunRow } from "./scored-runs-contracts";
import { JUDGE_OMP, RIG_STEP, rowLimit } from "./test-limit";
import { KEY_CHANGED, TREE_TWO, treeKeyCheckout } from "./tree-key-fixture";
import { mountsOf } from "./visible-world";

const WORLD_VARS = `worker_repo=${RIG_WORLD.repository} worker_base=${RIG_WORLD.defaultBranch} world_project=${WORLD_PROJECT.key} worker_login='${RIG_WORLD.botLogin}'`;

const rigFileLimit = fileLimit(
  Math.max(rowLimit(RIG_STEP, RIG_STEP, RIG_STEP, RIG_STEP), rowLimit(JUDGE_OMP))
);
rowWaits(rigFileLimit);

const root = path.resolve(import.meta.dir, "../../../..");
const fn = scriptFunctions(
  path.join(import.meta.dir, "rig.sh"),
  path.join(import.meta.dir, "owner-cases.sh")
);
const assignment = scriptAssignments(path.join(import.meta.dir, "rig.sh"));
const e2eLib = scriptFunctions(path.join(root, "scripts/e2e/lib/rig.sh"));
const dockerCallSource = `source ${shellQuote(path.join(root, "scripts/e2e/lib/docker-call.sh"))}`;
const endBySigterm = 'eval "set -- $(trap -p TERM)"; eval "$3"; exit 1';

function viewOf(text: string) {
  const others: string[] = [];
  const binds = mountsOf(text.split("\n").filter(Boolean), others).flatMap(
    ({ mode, source, dest }) => (source === undefined ? [] : [{ mode, source, dest }])
  );
  return { binds, others };
}

function expectRefusalVisible(text: string, guard: string) {
  const others: string[] = [];
  const mounts = mountsOf(text.trimEnd().split("\n"), others, true);
  // Classify new Bubblewrap options before trusting a complete mount reading.
  expect(
    others.filter(
      (arg) =>
        !/^--(?:unshare-user|unshare-pid|unshare-net|die-with-parent|chdir|perms|size|overlay-src|setenv)( |$)/.test(
          arg
        )
    )
  ).toEqual([]);
  const at = mounts.findIndex(({ mode, dest }) => mode === "--ro-bind" && dest === guard);
  expect(at).toBeGreaterThanOrEqual(0);
  expect(mounts.slice(at + 1)).toEqual([]);
}

test("the ordered mount reading includes source-less and file-producing Bubblewrap options", () => {
  expect(
    mountsOf(
      [
        // A setting's value is no option, even one spelled as a mount.
        "--setenv",
        "NAME",
        "--tmpfs",
        "--bind",
        "/a",
        "/b",
        "--ro-bind",
        "/c",
        "/d",
        "--tmpfs",
        "/e",
        "--dir",
        "/f",
        "--symlink",
        "target",
        "/g",
        "--proc",
        "/h",
        "--dev",
        "/i",
        "--file",
        "3",
        "/j",
        "--mqueue",
        "/k",
        "--dev-bind",
        "/dev/x",
        "/l",
        "--bind-try",
        "/try",
        "/m",
        "--ro-bind-try",
        "/try",
        "/n",
        "--dev-bind-try",
        "/try",
        "/o",
        "--bind-data",
        "4",
        "/p",
        "--ro-bind-data",
        "5",
        "/q",
        "--bind-fd",
        "6",
        "/r",
        "--ro-bind-fd",
        "7",
        "/s",
        "--overlay-src",
        "/lower",
        "--overlay",
        "/upper",
        "/workdir",
        "/t",
        "--tmp-overlay",
        "/u",
        "--ro-overlay",
        "/v",
        "--remount-ro",
        "/w",
        "--chmod",
        "700",
        "/x",
        "--lock-file",
        "/y",
      ],
      undefined,
      true
    ).map(({ mode, dest }) => [mode, dest])
  ).toEqual([
    ["--bind", "/b"],
    ["--ro-bind", "/d"],
    ["--tmpfs", "/e"],
    ["--dir", "/f"],
    ["--symlink", "/g"],
    ["--proc", "/h"],
    ["--dev", "/i"],
    ["--file", "/j"],
    ["--mqueue", "/k"],
    ["--dev-bind", "/l"],
    ["--bind-try", "/m"],
    ["--ro-bind-try", "/n"],
    ["--dev-bind-try", "/o"],
    ["--bind-data", "/p"],
    ["--ro-bind-data", "/q"],
    ["--bind-fd", "/r"],
    ["--ro-bind-fd", "/s"],
    ["--overlay", "/t"],
    ["--tmp-overlay", "/u"],
    ["--ro-overlay", "/v"],
    ["--remount-ro", "/w"],
    ["--chmod", "/x"],
    ["--lock-file", "/y"],
  ]);
});

function systemMountSources() {
  const sources = ["/usr"];
  for (const dir of ["/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32"])
    if (existsSync(dir) && !lstatSync(dir).isSymbolicLink()) sources.push(dir);
  sources.push("/etc");
  for (const name of readdirSync("/etc")) {
    const link = path.join("/etc", name);
    if (!lstatSync(link).isSymbolicLink()) continue;
    let target: string;
    try {
      target = realpathSync(link);
    } catch {
      continue;
    }
    if (!/^\/(etc|usr|proc|dev)\//.test(target)) sources.push(path.dirname(target));
  }
  return sources;
}

const realJq = hostTool("jq");
const treeKeyFunctions = ["finalize_exit", "prebuilt_tree_key", "prebuilt_tree_unchanged"]
  .map(fn)
  .join("\n");

const { work, callerPath, childSpawn, bash, freshDir } = useRigShell(import.meta.file);

test("skill rig starts in the selected checkout and writes rows from its requested work directory", () => {
  const dir = freshDir("skill-driver-startup");
  const file = path.join(import.meta.dir, "rig.sh");
  const root = path.resolve(import.meta.dir, "../../../..");
  const receipt = path.join(dir, "argv");
  const startup = path.join(dir, "startup.sh");
  writeFileSync(
    startup,
    `set -T
trap '
  if [[ \${FUNCNAME[0]:-} == cmd_rows ]]; then
    trap - DEBUG
    printf "%s\\0" "$root" "$here" "$work" "$@" >"$RECEIPT"
  fi
' DEBUG
`
  );
  const ran = childSpawn(RIG_STEP, ["bash", file, "rows", "owner-walk"], {
    BASH_ENV: startup,
    RECEIPT: receipt,
    SKILL_SCENARIOS_WORK: path.join(dir, "selected-work"),
  });
  expect({
    code: ran.exitCode,
    args: existsSync(receipt)
      ? readFileSync(receipt, "utf8").split("\0").slice(0, -1)
      : ran.stderr.toString(),
  }).toEqual({
    code: 0,
    args: [
      realpathSync(root),
      realpathSync(import.meta.dir),
      path.join(dir, "selected-work"),
      "owner-walk",
    ],
  });
});

let profiles = 0;
function profileDir(): string {
  const dir = path.join(work, `profile-${++profiles}`);
  mkdirSync(path.join(dir, "home", ".omp"), { recursive: true });
  return dir;
}
function keyFile(mode: number): string {
  const file = path.join(work, `key-${profiles}-${mode.toString(8)}`);
  writeFileSync(file, "sk-ant-rig-test-0000000000000000\n");
  chmodSync(file, mode);
  return file;
}
function route(dir: string, env: Record<string, string>, model = "") {
  const result = childSpawn(
    { ...RIG_STEP, part: "rig.sh install_model_route" },
    [
      "bash",
      "-c",
      `route_model_id=claude-opus-4-8\n${bunBinLine()}\n${fn("install_model_route")}\n${fn("install_provider_route")}\n${fn("route_config")}\ninstall_model_route "$1" skills-test "$2" "$3"`,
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
});

describe("a setup that fails after install_model_route", () => {
  const pinDigest = "5".repeat(64);
  function checkout(): string {
    const co = freshDir("route-checkout");
    mkdirSync(path.join(co, "scripts/e2e/lib"), { recursive: true });
    mkdirSync(path.join(co, "skills/asd-ste100"), { recursive: true });
    writeFileSync(path.join(co, "skills/asd-ste100/SKILL.md"), "# STE\n");
    writeFileSync(path.join(co, ".omp-pin"), "omp@pin\n");
    mkdirSync(path.join(co, "packages/daemon/docker"), { recursive: true });
    writeFileSync(
      path.join(co, "packages/daemon/docker/worker.Dockerfile"),
      `ARG OMP_SHA256=${pinDigest}\nFROM scratch AS tools\nARG OMP_SHA256\n`
    );
    for (const file of [
      "anthropic-key.sh",
      "install-key-file-model-route.sh",
      "model-endpoint.sh",
      "omp-home.sh",
    ]) {
      writeFileSync(
        path.join(co, "scripts/e2e/lib", file),
        readFileSync(path.join(root, "scripts/e2e/lib", file))
      );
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

  test("cmd_profile removes the label's model-key and marks nothing ready", () => {
    const work = freshDir("route-work");
    const script = [
      "set -euo pipefail",
      ...[
        "fail",
        "label_dir",
        "on_exit",
        "off_exit",
        "finalize_exit",
        "key_directory",
        "drop_unready_keys",
        "install_model_route",
        "route_model_line",
        "worker_omp_digest",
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
    const P = realpathSync(path.join(work, "maps/profiles/probe"));
    expect(path.relative(realpathSync(work), P)).toMatch(/^profiles\/[0-9a-f]{16}$/);
    expect(existsSync(path.join(P, "home/.omp/profiles/skills/agent/models.yml"))).toBe(true);
    expect(existsSync(path.join(P, "model-key"))).toBe(false);
    expect(existsSync(path.join(P, "ready"))).toBe(false);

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

  test("the gateway's key lies in a private directory of /dev/shm, gone when the setup fails or SIGTERM ends it", () => {
    const co = checkout();
    const gatewayKey = `gateway-key-${crypto.randomUUID()}`;
    writeFileSync(
      path.join(co, "scripts/e2e/lib/install-model-gateway.sh"),
      `while [ $# -gt 0 ]; do [ "$1" != --cache-dir ] || cache=$2; shift 2; done\nstat -c '%a %n' "$cache" >"$RIG_CACHE"\nprintf '%s\\n' "$RIG_KEY" >"$cache/hawk-token.key"\n`
    );
    const setup = (superpowers: string) => {
      const work = freshDir("route-work");
      const recorded = path.join(freshDir("route-cache"), "cache");
      const script = [
        "set -euo pipefail",
        ...[
          "fail",
          "label_dir",
          "on_exit",
          "off_exit",
          "finalize_exit",
          "key_directory",
          "drop_unready_keys",
          "install_model_route",
          "route_model_line",
          "worker_omp_digest",
          "cmd_profile",
        ].map(fn),
        "checkout_commit() { printf 'fixture parents=base\\n'; }",
        `install_superpowers() { ${superpowers}; }`,
        'work=$1 maps=$1/maps; cmd_profile probe "$2"',
      ].join("\n");
      const result = bash(script, [work, co], {
        LEGION_E2E_MODEL_ROUTE: "gateway",
        RIG_CACHE: recorded,
        RIG_KEY: gatewayKey,
        SKILL_SCENARIOS_SUPERPOWERS: "set",
      });
      const [mode, cache] = readFileSync(recorded, "utf8").trim().split(" ");
      const saved = childSpawn(
        { ...RIG_STEP, part: "the search for the gateway's key" },
        ["grep", "-rlF", "--", gatewayKey, work],
        {}
      ).stdout.toString();
      return { code: result.code, mode, cache, saved };
    };
    const kept = setup(":");
    try {
      expect(kept).toEqual({
        code: 0,
        mode: "700",
        cache: expect.stringMatching(/^\/dev\/shm\/skill-scenarios-key\.\w+$/),
        saved: "",
      });
      expect(readFileSync(path.join(kept.cache, "hawk-token.key"), "utf8")).toBe(`${gatewayKey}\n`);
    } finally {
      rmSync(kept.cache, { recursive: true, force: true });
    }
    const failed = setup("fail 'the superpowers probe failed'");
    expect(failed).toMatchObject({ code: 1, mode: "700", saved: "" });
    expect(existsSync(failed.cache)).toBe(false);
    const ended = setup(endBySigterm);
    expect(ended).toMatchObject({ code: 143, mode: "700", saved: "" });
    expect(existsSync(ended.cache)).toBe(false);
  });

  describe("a label that was built earlier", () => {
    const load = (cache: (dir: string) => void) => {
      const work = freshDir("load-work");
      const dir = path.join(work, "maps/profiles/probe");
      mkdirSync(dir, { recursive: true });
      for (const file of ["checkout", "pin", "pin-sha256", "profile", "ready"])
        writeFileSync(path.join(dir, file), `${file}\n`);
      cache(path.join(dir, "cache"));
      const functions = ["fail", "label_dir", "key_directory", "restore_key_cache", "load_label"];
      return bash(
        [
          "set -euo pipefail",
          ...functions.map(fn),
          "work=$1 maps=$1/maps; load_label probe; echo loaded",
        ].join("\n"),
        [work]
      );
    };

    test("gets its key directory again where a restart emptied /dev/shm", () => {
      const keys = mkdtempSync("/dev/shm/skill-scenarios-key.");
      rmSync(keys, { recursive: true });
      try {
        const loaded = load((cache) => symlinkSync(keys, cache));
        expect(loaded).toMatchObject({ code: 0, stderr: "", stdout: "loaded\n" });
        expect(lstatSync(keys).mode & 0o777).toBe(0o700);
      } finally {
        rmSync(keys, { recursive: true, force: true });
      }
    });

    test("is refused when it keeps the gateway's key in the work directory", () => {
      const refused = load((cache) => mkdirSync(cache));
      expect(refused).toMatchObject({ code: 1, stdout: "" });
      expect(refused.stderr).toContain("label probe keeps the gateway's key in ");
    });

    test("is refused when its cache names a directory that is not the rig's", () => {
      const elsewhere = path.join(freshDir("elsewhere"), "keys");
      const refused = load((cache) => symlinkSync(elsewhere, cache));
      expect(refused).toMatchObject({ code: 1, stdout: "" });
      expect(existsSync(elsewhere)).toBe(false);
    });
  });

  test("a setup that fails removes no directory that is not the rig's", () => {
    const dir = freshDir("unready");
    const elsewhere = freshDir("elsewhere");
    symlinkSync(elsewhere, path.join(dir, "cache"));
    const { code } = bash(
      ["set -euo pipefail", ...["key_directory", "drop_unready_keys"].map(fn)]
        .concat('drop_unready_keys "$1/ready" "$1/cache" "$1/model-key"')
        .join("\n"),
      [dir]
    );
    expect({ code, left: readdirSync(dir), kept: existsSync(elsewhere) }).toEqual({
      code: 0,
      left: [],
      kept: true,
    });
  });

  test("the judge's private key directory is gone when SIGTERM ends the judge", () => {
    const makesKeys = fn("cmd_judge_omp").match(
      /^ {2}keys=\$\(mktemp[\s\S]*?^ {2}on_exit .*$/m
    )?.[0];
    if (!makesKeys) throw new Error("cmd_judge_omp makes no private key directory");
    const recorded = path.join(freshDir("judge-keys"), "keys");
    const script = [
      "set -euo pipefail",
      ...["fail", "on_exit", "finalize_exit", "stop_judge"].map(fn),
      "memory_cap_remove() { :; }",
      makesKeys,
      `: >"$keys/models.yml"; stat -c '%a %n' "$keys" >"$1"`,
      endBySigterm,
    ].join("\n");
    const { code } = bash(script, [recorded]);
    const [mode, keys] = readFileSync(recorded, "utf8").trim().split(" ");
    expect({ code, mode }).toEqual({ code: 143, mode: "700" });
    expect(keys).toStartWith("/dev/shm/skill-scenarios-judge.");
    expect(existsSync(keys)).toBe(false);
  });

  const judgeProfiles = [
    "set -euo pipefail",
    ...[
      "fail",
      "on_exit",
      "off_exit",
      "finalize_exit",
      "key_directory",
      "drop_unready_keys",
      "judge_profiles",
    ].map(fn),
    "checkout_commit() { printf 'fixture parents=base\\n'; }",
    "root=$1; work=$2; judge_model=fixture; judge_thinking=high; judge_profiles",
  ].join("\n");

  test("judge_profiles builds again the profiles that keep a gateway key in the work directory", () => {
    const co = checkout();
    writeFileSync(path.join(co, "scripts/e2e/lib/install-model-gateway.sh"), "exit 0\n");
    const work = freshDir("judge-old-work");
    const dir = path.join(work, "judge-profiles");
    const cacheOf = (kind: string) => path.join(dir, kind, "cache");
    mkdirSync(cacheOf("ste"), { recursive: true });
    writeFileSync(path.join(cacheOf("ste"), "hawk-token.key"), "an old key\n");
    writeFileSync(path.join(dir, "ready"), "");
    const script = [fn("install_model_route"), judgeProfiles].join("\n");
    const { code, stderr } = bash(script, [co, work], { LEGION_E2E_MODEL_ROUTE: "gateway" });
    try {
      expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
      expect(existsSync(path.join(dir, "ready"))).toBe(true);
      for (const kind of ["ste", "bare"]) {
        expect(readlinkSync(cacheOf(kind))).toStartWith("/dev/shm/skill-scenarios-key.");
        expect(readdirSync(cacheOf(kind))).toEqual([]);
      }
    } finally {
      for (const kind of ["ste", "bare"])
        rmSync(realpathSync(cacheOf(kind)), { recursive: true, force: true });
    }
  });

  test("judge_profiles removes both profiles' model-key and marks nothing ready", () => {
    const work = freshDir("judge-route-work");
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
});

test("batch-scored compiles only matching prebuilt controller texts and runs historical default checks", () => {
  const current = realpathSync(freshDir("label-texts-current"));
  const historical = realpathSync(freshDir("label-texts-historical"));
  const programs = freshDir("label-texts-programs");
  const fixture = [
    "#!/usr/bin/env bash",
    `name=\${2#^}; name=\${name%\\$}`,
    '[ "$1" != -test.list ] || { printf "%s\\n" "$name"; exit 0; }',
    'touch "$RIG_TEXTS_TESTED/$name"',
    'printf -- "--- PASS: %s (0.00s)\\n" "$name"',
    "",
  ].join("\n");
  for (const co of [current, historical]) {
    const entry = path.join(co, "packages/pi-legion/scripts/skill-scenarios");
    mkdirSync(entry, { recursive: true });
    writeFileSync(path.join(entry, "label-texts.sh"), "echo tree-one\n");
    for (const pkg of ["workflow", "daemon", "api"])
      mkdirSync(path.join(co, "packages/daemon/internal", pkg), { recursive: true });
  }
  for (const pkg of ["workflow", "daemon", "api"])
    writeFileSync(path.join(programs, `${pkg}.test`), fixture, { mode: 0o755 });
  const texts = scriptFunctions(path.join(import.meta.dir, "label-texts.sh"));
  const run = (co: string, scenario: string, key = "tree-one", prebuilt = programs) => {
    const dir = freshDir("label-texts-run");
    const result = bash(
      [
        "set -euo pipefail",
        treeKeyFunctions,
        ...["current_prebuilt", "build_label_texts"].map(fn),
        ...[
          "label_key",
          "use_prebuilt",
          "require_binary",
          "require_pass",
          "test_binary_env",
          "check_built_tests",
          "run_go_case",
          "run_test",
          "build",
        ].map(texts),
        "root=$1 co=$2 label=$2 scenario=$3 bin_root=$4/bin daemon=$2/packages/daemon programs=$5",
        "tests=('workflow rig_world_test.go TestRigWorld' 'daemon rig_launch_test.go TestRigLaunch' 'api rig_plan_test.go TestRigPlanCheck')",
        "tree_key() { echo tree-one; }",
        'compile() { touch "$RIG_TEXTS_TESTED/compiled"; for pkg in workflow daemon api; do cp "$programs/$pkg.test" "$1/$pkg.test"; done; }',
        `label_texts() { shift; local mode=no; [ "\${1:-}" != --compile ] || mode=yes; build "$mode"; }`,
        "build_label_texts",
      ].join("\n"),
      [current, co, scenario, dir, programs],
      {
        LEGION_TEST_PG_DSN: "postgres://fixture/not-contacted",
        SKILL_SCENARIOS_PREBUILT_TEXTS: prebuilt,
        SKILL_SCENARIOS_PREBUILT_KEY: key,
        RIG_TEXTS_PREBUILT_CHECKOUT: current,
        RIG_TEXTS_PREBUILT_DIR: prebuilt,
        RIG_TEXTS_PREBUILT_KEY: key,
        RIG_TEXTS_TESTED: dir,
      }
    );
    return {
      ...result,
      written: readdirSync(dir)
        .filter((file) => file !== "bin")
        .sort(),
    };
  };
  const defaults = ["TestRigLaunch", "TestRigPlanCheck", "TestRigWorld"];
  const prebuilt = run(current, "controller-p0");
  expect({ code: prebuilt.code, stderr: prebuilt.stderr, written: prebuilt.written }).toEqual({
    code: 0,
    stderr: "",
    written: [],
  });
  for (const [co, scenario, key, written] of [
    [current, "owner-walk", "tree-one", defaults],
    [historical, "controller-p0", "tree-one", [...defaults, "compiled"]],
    [current, "controller-p0", "tree-two", [...defaults, "compiled"]],
  ] as const) {
    const result = run(co, scenario, key);
    expect({ code: result.code, written: result.written }).toEqual({
      code: 0,
      written: [...written],
    });
  }
  const missing = run(current, "controller-p0", "tree-one", freshDir("missing-texts"));
  expect(missing.code).not.toBe(0);
  expect(missing.written).toEqual([]);
  expect(missing.stderr).toContain("workflow.test");
});

test("install-plugin-profile.sh --tarball installs without packing and refuses a different package", () => {
  if (realJq === null) throw new Error("the fake Oh My Pi's plugin list needs jq");
  const co = freshDir("tarball-install-checkout");
  const lib = path.join(co, "scripts/e2e/lib");
  mkdirSync(lib, { recursive: true });
  cpSync(
    path.join(root, "scripts/e2e/lib/install-plugin-profile.sh"),
    path.join(lib, "install-plugin-profile.sh")
  );
  writeFileSync(path.join(lib, "pack-plugin.sh"), "echo 'pack-plugin.sh ran' >&2\nexit 9\n");
  for (const pkg of ["pi-envoy", "pi-legion"]) {
    mkdirSync(path.join(co, "packages", pkg), { recursive: true });
    writeFileSync(path.join(co, "packages", pkg, "package.json"), `{"name":"@sjawhar/${pkg}"}\n`);
  }
  const packed = freshDir("tarball-install-pack");
  mkdirSync(path.join(packed, "package"));
  const manifest = '{"name":"@sjawhar/pi-envoy","version":"1.2.3"}\n';
  writeFileSync(path.join(packed, "package/package.json"), manifest);
  const tarball = path.join(packed, "pi-envoy.tgz");
  childSpawn({ ...RIG_STEP, part: "tar -czf" }, ["tar", "-czf", tarball, "-C", packed, "package"]);
  const home = freshDir("tarball-install-home");
  mkdirSync(path.join(home, ".omp"));
  const omp = path.join(freshDir("tarball-install-omp"), "omp");
  writeFileSync(
    omp,
    [
      "#!/usr/bin/env bash",
      'case "$1 $2" in',
      '"plugin install") printf %s "$3" >"$HOME/installed" ;;',
      `"plugin list") ${JSON.stringify(realJq)} -cn --arg path "$(<"$HOME/installed")" '{npm: [{name: "@sjawhar/pi-envoy", version: "1.2.3", enabled: true, path: $path}]}' ;;`,
      "*) exit 2 ;;",
      "esac",
      "",
    ].join("\n"),
    { mode: 0o755 }
  );
  const install = (pkg: string, archive: string | null = tarball) => {
    const dest = path.join(freshDir("tarball-install-dest"), pkg);
    const result = bash(
      'co=$1 && shift && bash "$co/scripts/e2e/lib/install-plugin-profile.sh" "$@"',
      [
        co,
        "--package",
        pkg,
        "--profile",
        "rig-tarball",
        "--home",
        home,
        "--dest",
        dest,
        "--omp-path",
        omp,
        ...(archive === null ? [] : ["--tarball", archive]),
      ]
    );
    return { dest, ...result };
  };
  const installed = install("pi-envoy");
  expect({ code: installed.code, stdout: installed.stdout }).toEqual({
    code: 0,
    stdout: `${installed.dest}/package.json\n`,
  });
  expect(installed.stderr).not.toContain("pack-plugin.sh ran");
  expect(readFileSync(path.join(installed.dest, "package.json"), "utf8")).toBe(manifest);
  const refused = install("pi-legion");
  expect(refused.code).toBe(2);
  expect(existsSync(refused.dest)).toBe(false);
  const absent = install("pi-envoy", path.join(packed, "missing.tgz"));
  expect(absent.code).toBe(2);
  expect(absent.stderr).toContain("--tarball");
  expect(existsSync(absent.dest)).toBe(false);
  const fallback = install("pi-envoy", "");
  expect(fallback.code).toBe(2);
  expect(fallback.stderr).toContain("--tarball needs a value");
  const unpacked = install("pi-envoy", null);
  expect(unpacked.code).toBe(9);
  expect(unpacked.stderr).toContain("pack-plugin.sh ran");
  expect(existsSync(unpacked.dest)).toBe(false);
});

test("rig.sh profile installs prebuilt plugins for the current checkout alone", () => {
  const current = realpathSync(freshDir("profile-current"));
  const historical = realpathSync(freshDir("profile-historical"));
  for (const co of [current, historical]) {
    for (const [file, text] of [
      ["packages/pi-legion/scripts/skill-scenarios/label-texts.sh", "echo tree-one\n"],
      ["packages/daemon/docker/worker.Dockerfile", "ARG OMP_SHA256=digest\n"],
      ["scripts/e2e/lib/install-plugin-profile.sh", `printf '%s\\n' "$*" >>"$RIG_INSTALLED"\n`],
      ["scripts/e2e/lib/omp-home.sh", 'make_omp_home() { mkdir -p "$1"; }\n'],
      ["skills/one/SKILL.md", "one\n"],
      [".omp-pin", "github:fixture/omp@1\n"],
    ] as const) {
      mkdirSync(path.dirname(path.join(co, file)), { recursive: true });
      writeFileSync(path.join(co, file), text);
    }
  }
  const plugins = freshDir("profile-plugins");
  const profile = (co: string, env: Record<string, string>) => {
    const dir = freshDir("profile-work");
    const installed = path.join(dir, "installed");
    writeFileSync(installed, "");
    const result = bash(
      [
        "set -euo pipefail",
        ...[
          "fail",
          "on_exit",
          "off_exit",
          "finalize_exit",
          "prebuilt_tree_key",
          "prebuilt_tree_unchanged",
          "key_directory",
          "drop_unready_keys",
          "worker_omp_digest",
          "current_prebuilt",
          "cmd_profile",
        ].map(fn),
        "label_dir() { :; }",
        "checkout_commit() { echo fixture-commit; }",
        "install_model_route() { :; }",
        "route_model_line() { :; }",
        'root=$1 work=$3 maps=$3/maps; cmd_profile base "$2"',
      ].join("\n"),
      [current, co, dir],
      {
        RIG_INSTALLED: installed,
        SKILL_SCENARIOS_OMP: "",
        SKILL_SCENARIOS_SUPERPOWERS: "",
        SKILL_SCENARIOS_PREBUILT_KEY: "",
        SKILL_SCENARIOS_PREBUILT_PLUGINS: "",
        SKILL_SCENARIOS_REQUIRE_PREBUILT: "1",
        ...env,
      }
    );
    const tarballs = readFileSync(installed, "utf8")
      .split("\n")
      .filter(Boolean)
      .map((args): string | undefined => args.split(" --tarball ")[1]);
    return { code: result.code, stderr: result.stderr, tarballs };
  };
  const supplied = {
    SKILL_SCENARIOS_PREBUILT_KEY: "tree-one",
    SKILL_SCENARIOS_PREBUILT_PLUGINS: plugins,
  };
  const packsItsOwn = { code: 0, stderr: "", tarballs: [undefined, undefined] };
  expect(profile(historical, {})).toEqual(packsItsOwn);
  expect(profile(historical, supplied)).toEqual(packsItsOwn);
  expect(profile(current, supplied)).toEqual({
    code: 0,
    stderr: "",
    tarballs: ["pi-envoy", "pi-legion"].map((name) => path.join(plugins, `${name}.tgz`)),
  });
  const unkeyed = profile(current, {});
  expect(unkeyed.code).not.toBe(0);
  expect(unkeyed.stderr).toContain("SKILL_SCENARIOS_PREBUILT_KEY is missing");
  expect(unkeyed.tarballs).toEqual([]);
});

test("the controller-p0 cases take prebuilts from Bazel alone", () => {
  const supplied = {
    SKILL_SCENARIOS_PREBUILT_KEY: "another-tree",
    SKILL_SCENARIOS_PREBUILT_LISTENER: "/another/listener",
    SKILL_SCENARIOS_PREBUILT_PLUGINS: "_main/packages/pi-legion/rig_plugins",
  };
  expect(controllerP0Prebuilts(supplied)).toBeUndefined();
  expect(controllerP0Prebuilts({ ...supplied, TEST_SRCDIR: "/runfiles" })).toMatchObject({
    SKILL_SCENARIOS_PREBUILT_LISTENER: "/another/listener",
    SKILL_SCENARIOS_PREBUILT_PLUGINS: "/runfiles/_main/packages/pi-legion/rig_plugins",
  });
});

describe("safe_url", () => {
  const pgUrl = path.join(root, "packages/envoy/scripts/lib/pg-url.sh");
  test("safe_url drops the password of a URL and keeps the rest", () => {
    expect(
      bash(`. ${JSON.stringify(pgUrl)}\n${fn("safe_url")}\nfor url; do safe_url "$url"; done`, [
        "postgres://u:p@h:1/d",
        "postgres://u@h:1/d",
        "postgres://u:?@127.0.0.1:5433/legion_test",
        "postgres://u@localhost:5432@10.1.2.3/db",
        "postgres://u@127.0.0.1:5433/d?sslmode=disable&password=p&application_name=x",
        "postgresql://u@127.0.0.1:5433/d?sslpassword=p",
        "postgres://u:p@127.0.0.1:5433/d?password=p&sslmode=disable",
        "postgres://u@127.0.0.1:5433/d?%70assword=p&sslmode=disable",
        "postgresql://u%40name:p@[::1]:5433/d%2Fname?password=p",
      ])
    ).toEqual({
      code: 0,
      stdout:
        "postgres://u@h:1/d\npostgres://u@h:1/d\n" +
        "postgres://u@127.0.0.1:5433/legion_test\n" +
        "<a Postgres URL pg-url.sh refuses>\n" +
        "postgres://u@127.0.0.1:5433/d?sslmode=disable&application_name=x\n" +
        "<a Postgres URL pg-url.sh refuses>\n" +
        "postgres://u@127.0.0.1:5433/d?sslmode=disable\n" +
        "postgres://u@127.0.0.1:5433/d?sslmode=disable\n" +
        "postgresql://u%40name@[::1]:5433/d%2Fname\n",
      stderr:
        "-: refused a Postgres URL: a host holds a raw @ (the URL is not printed)\n" +
        "-: refused a Postgres URL: sslpassword cannot be passed separately from the URL (the URL is not printed)\n",
    });
  });

  test("safe_url prints no part of a URL that is not a Postgres one", () => {
    const token = fixtureSecret("tok");
    const withToken = new URL("nats://127.0.0.1:4222");
    withToken.username = token;
    const { code, stdout, stderr } = bash(
      `. ${JSON.stringify(pgUrl)}\n${fn("safe_url")}\nfor url; do safe_url "$url"; done`,
      [withToken.href, `NATS${withToken.href.slice(4)}`, withToken.href.slice("nats://".length)]
    );
    expect({ code, stdout, stderr, leaked: stdout.includes(token) }).toEqual({
      code: 0,
      stdout: "<a URL that is not a Postgres one>\n".repeat(3),
      stderr: "",
      leaked: false,
    });
  });

  test("safe_url exits 0 and prints one whole line for each URL that it gets alone", () => {
    const password = `${fixtureSecret("postgres")}+canary`;
    const encoded = encodeURIComponent(password);
    const accepted = [
      [`postgres://u:${password}@h:1/d`, "postgres://u@h:1/d"],
      ["postgres://u@h:1/d", "postgres://u@h:1/d"],
      [
        `postgres://u:${password}?@127.0.0.1:5433/legion_test`,
        "postgres://u@127.0.0.1:5433/legion_test",
      ],
      [
        `postgres://u@127.0.0.1:5433/d?sslmode=disable&password=${encoded}&application_name=x`,
        "postgres://u@127.0.0.1:5433/d?sslmode=disable&application_name=x",
      ],
      [
        `postgres://u:${password}@127.0.0.1:5433/d?password=${encoded}&sslmode=disable`,
        "postgres://u@127.0.0.1:5433/d?sslmode=disable",
      ],
      [
        `postgres://u@127.0.0.1:5433/d?%70assword=${encoded}&sslmode=disable`,
        "postgres://u@127.0.0.1:5433/d?sslmode=disable",
      ],
      [
        `postgresql://u%40name:${encoded}@[::1]:5433/d%2Fname?sslmode=require&password=${encoded}&application_name=rig%20test&connect_timeout=5`,
        "postgresql://u%40name@[::1]:5433/d%2Fname?sslmode=require&application_name=rig%20test&connect_timeout=5",
      ],
      [
        `postgres://127.0.0.1:5433/d?password=${encoded}/a&application_name=x@other.example`,
        "postgres://127.0.0.1:5433/d?application_name=x@other.example",
      ],
      [`postgres://u?name:${encoded}@127.0.0.1:5433/d`, "postgres://u?name@127.0.0.1:5433/d"],
    ].map(([url, printed]) => ({ url, printed, fault: "" }));
    const refused = [
      [`postgres://u:${encoded}@localhost:5432@10.1.2.3/db`, "a host holds a raw @"],
      [
        `postgresql://u@127.0.0.1:5433/d?sslpassword=${encoded}`,
        "sslpassword cannot be passed separately from the URL",
      ],
      [
        `postgresql://u@127.0.0.1:5433/d?%73slpassword=${encoded}`,
        "sslpassword cannot be passed separately from the URL",
      ],
      [
        `postgres://127.0.0.1?user=u&password=${encoded}@evil.example/d`,
        "a raw ? before @ makes the user information ambiguous; encode it as %3F",
      ],
      [
        `postgres://127.0.0.1?password=${encoded}/a&application_name=x@other.example`,
        "removing its password changes its authority",
      ],
      [
        `postgres://127.0.0.1? password =${encoded}/a&application_name=x@other.example`,
        "removing its password changes its authority",
      ],
      [
        `postgres://u:${encoded}@127.0.0.1/d?service=fixture`,
        "a URL password and a service cannot be used together",
      ],
      [
        `postgres://127.0.0.1/d?%73ervice=&password=${encoded}`,
        "a URL password and a service cannot be used together",
      ],
    ].map(([url, fault]) => ({ url, printed: "<a Postgres URL pg-url.sh refuses>", fault }));
    for (const { url, printed, fault } of [...accepted, ...refused])
      expect(bash(`. ${JSON.stringify(pgUrl)}\n${fn("safe_url")}\nsafe_url "$1"`, [url])).toEqual({
        code: 0,
        stdout: `${printed}\n`,
        stderr: fault && `-: refused a Postgres URL: ${fault} (the URL is not printed)\n`,
      });
  });
});

describe("pg_url_run", () => {
  const pgUrl = path.join(root, "packages/envoy/scripts/lib/pg-url.sh");

  test("splits or refuses each URL as the fixtures of the other splitters say", () => {
    const { accepted, refused } = JSON.parse(
      readFileSync(path.join(root, "packages/envoy/scripts/fixtures/pg-url.json"), "utf8")
    ) as {
      accepted: { url: string; bare: string; password: string | null }[];
      refused: { url: string; fault: string }[];
    };
    const split = (urls: string[]) =>
      bash(
        `. "$1"\nshift\nclient() { printf '%s\\n' "$1" "\${PGPASSWORD-<none>}"; }\n` +
          `for url; do pg_url_run "$url" client || echo "<refused>"; done`,
        [pgUrl, ...urls]
      );
    const taken = split(accepted.map(({ url }) => url));
    expect({ stdout: taken.stdout, stderr: taken.stderr }).toEqual({
      stdout: accepted.map(({ bare, password }) => `${bare}\n${password ?? "<none>"}\n`).join(""),
      stderr: "",
    });
    const takenByTheShell = "postgres://tester?name:not-a-secret@127.0.0.1/postgres";
    const refusedByAll = refused.filter(({ url }) => url !== takenByTheShell);
    expect(refusedByAll).toHaveLength(refused.length - 1);
    const left = split(refusedByAll.map(({ url }) => url));
    expect(left.stdout).toBe("<refused>\n".repeat(refusedByAll.length));
    expect(left.stderr.trimEnd().split("\n")).toEqual(
      refusedByAll.map(
        ({ fault }) => `-: refused a Postgres URL: ${fault} (the URL is not printed)`
      )
    );
  });

  function launch(url: string, env: Record<string, string>, receivingShell = false) {
    const dir = freshDir("pg-url-run");
    const calls = path.join(dir, "client.log");
    const command =
      `. "$1"\nclient() { printf '%s\\n' "$1" "\${PGPASSWORD-}" "\${PGSERVICE-}" "\${PGSERVICEFILE-}" >"$3"; }\n` +
      `pg_url_run "$2" client unused "$3"`;
    const result = bash(
      receivingShell
        ? `unset PGSERVICE\nPGSERVICE=receiving-profile bash -c '${command.replaceAll("'", "'\\''")}' -- "$@"`
        : command,
      [pgUrl, url, calls],
      { PGSERVICEFILE: "", ...env }
    );
    return {
      ...result,
      called: existsSync(calls),
      call: existsSync(calls) ? readFileSync(calls, "utf8") : "",
    };
  }

  test("takes a raw ? in the user information, as libpq does, but refuses a query before the @", () => {
    const secret = fixtureSecret("postgres");
    const password = `${secret}?x`;
    const taken = launch(`postgres://u?ser:${password}@127.0.0.1:5433/d?connect_timeout=3`, {});
    expect(taken.code).toBe(0);
    expect(taken.call).toBe(
      `postgres://u?ser@127.0.0.1:5433/d?connect_timeout=3\n${password}\n\n\n`
    );

    for (const url of [
      `postgres://127.0.0.1?user=u&password=${secret}@fixture`,
      `postgres://127.0.0.1?password=${secret}@fixture`,
      `postgres://127.0.0.1:5433?user=u&password=${secret}@fixture`,
    ]) {
      const refused = launch(url, {});
      expect(refused.code).toBe(2);
      expect(refused.called).toBe(false);
      for (const output of [refused.stdout, refused.stderr]) expect(output).not.toContain(secret);
    }
  });

  test("refuses a URL password with an ambient service before the client runs", () => {
    const secret = fixtureSecret("postgres");
    for (const service of ["not-a-secret-profile", ""]) {
      for (const url of [
        `postgres://u:${secret}@127.0.0.1/d`,
        "postgres://127.0.0.1/d?password=",
      ]) {
        const result = launch(url, { PGSERVICE: service });
        expect(result.code).not.toBe(0);
        expect(result.called).toBe(false);
        for (const output of [result.stdout, result.stderr]) {
          expect(output).not.toContain(secret);
          expect(output).not.toContain("not-a-secret-profile");
          expect(output).not.toContain("127.0.0.1");
        }
      }
    }
  });

  test("checks a supplied URL in the receiving shell's environment", () => {
    const secret = fixtureSecret("postgres");
    const result = launch(`postgres://u:${secret}@127.0.0.1/d`, {}, true);
    expect(result.code).not.toBe(0);
    expect(result.called).toBe(false);
    expect(result.stdout).not.toContain(secret);
    expect(result.stderr).not.toContain(secret);
    expect(result.stderr).not.toContain("receiving-profile");
  });

  test("a service file alone does not select a service", () => {
    const result = launch("postgres://u:not-a-secret@127.0.0.1/d", {
      PGSERVICEFILE: "/fixture-services",
    });
    expect(result.code).toBe(0);
    expect(result.call).toBe("postgres://u@127.0.0.1/d\nnot-a-secret\n\n/fixture-services\n");
  });

  test("unexported or unassigned service declarations do not trigger the ambient-service refusal", () => {
    const client = path.join(freshDir("pg-url-unexported"), "client");
    writeFileSync(
      client,
      '#!/usr/bin/env bash\nprintf "%s\\n" "$1" "${PGPASSWORD-}" "${PGSERVICE+exported}"\n',
      { mode: 0o700 }
    );
    for (const setup of [
      'unset PGSERVICE; PGSERVICE=""',
      'unset PGSERVICE; PGSERVICE="local"',
      'unset PGSERVICE; PGSERVICE="x PGSERVICE=local"',
      "unset PGSERVICE; export PGSERVICE",
    ]) {
      const result = bash(`. "$1"\n${setup}\npg_url_run "$2" "$3"`, [
        pgUrl,
        "postgres://u:not-a-secret@127.0.0.1/d",
        client,
      ]);
      expect(result.code).toBe(0);
      expect(result.stdout).toBe("postgres://u@127.0.0.1/d\nnot-a-secret\n\n");
      expect(result.stderr).toBe("");
    }
  });

  test("a URL without a password keeps explicit and ambient service settings", () => {
    for (const url of ["postgres://u@127.0.0.1/d?service=fixture", "postgres://u:@127.0.0.1/d"]) {
      const result = launch(url, {
        PGPASSWORD: "inherited-password",
        PGSERVICE: "ambient-fixture",
        PGSERVICEFILE: "/fixture-services",
      });
      expect(result.code).toBe(0);
      expect(result.call).toBe(`${url}\ninherited-password\nambient-fixture\n/fixture-services\n`);
    }
  });
});

test("label-texts.sh keys a retargeted or dangling tracked symlink by its link text", () => {
  const label = freshDir("symlink-tree-key");
  const entry = "packages/pi-legion/scripts/skill-scenarios/label-texts.sh";
  mkdirSync(path.dirname(path.join(label, entry)), { recursive: true });
  cpSync(path.join(import.meta.dir, "label-texts.sh"), path.join(label, entry));
  for (const target of ["target-a", "target-b", "target-c"])
    writeFileSync(path.join(label, target), "same contents\n");
  symlinkSync("target-a", path.join(label, "tracked-link"));
  const result = bash(
    [
      "set -euo pipefail",
      'cd "$1"',
      "git init -q -b main",
      `git add target-a target-b target-c tracked-link ${entry}`,
      "git -c user.name=copy -c user.email=copy@localhost commit -q --no-verify -m 'the copy'",
      `key() { bash ${entry} key "$1"; }`,
      'git rev-parse HEAD; key "$1"',
      'ln -sfn target-b tracked-link; key "$1"',
      'ln -sfn target-c tracked-link; key "$1"',
      'ln -sfn target-b tracked-link; key "$1"',
      'ln -sfn missing-a tracked-link; key "$1"',
      'ln -sfn missing-b tracked-link; key "$1"',
    ].join("\n"),
    [label]
  );
  expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
  const [head, clean, linkB, linkC, linkBAgain, missingA, missingB] = result.stdout
    .trimEnd()
    .split("\n");
  expect(clean).toBe(head);
  for (const changed of [linkB, linkC, linkBAgain, missingA, missingB])
    expect(changed).toMatch(new RegExp(`^${head}-[0-9a-f]{12}$`));
  expect(linkBAgain).toBe(linkB);
  expect(new Set([linkB, linkC, missingA, missingB]).size).toBe(4);
});

test("install-plugin-profile.sh names the package that a wrong tarball holds", () => {
  const packed = freshDir("wrong-tarball-pack");
  mkdirSync(path.join(packed, "package"));
  writeFileSync(
    path.join(packed, "package/package.json"),
    '{"name":"@sjawhar/pi-envoy","version":"1.2.3"}\n'
  );
  const tarball = path.join(packed, "pi-envoy.tgz");
  childSpawn({ ...RIG_STEP, part: "tar -czf" }, ["tar", "-czf", tarball, "-C", packed, "package"]);
  const home = freshDir("wrong-tarball-home");
  mkdirSync(path.join(home, ".omp"));
  const refused = bash(
    'bash "$1/scripts/e2e/lib/install-plugin-profile.sh" --package pi-legion --profile rig-tarball --home "$2" --dest "$3" --omp-path "$(type -P true)" --tarball "$4"',
    [root, home, path.join(freshDir("wrong-tarball-dest"), "pi-legion"), tarball]
  );
  expect({ code: refused.code, refusal: refused.stderr.split("\n")[0] }).toEqual({
    code: 2,
    refusal: `install-plugin-profile: --tarball ${tarball} holds @sjawhar/pi-envoy, not @sjawhar/pi-legion, the npm name of packages/pi-legion`,
  });
});

describe("nats_ready", () => {
  function servers() {
    const info = Bun.listen({
      hostname: "127.0.0.1",
      port: 0,
      socket: { open: (socket) => void socket.write("INFO {}\r\n"), data: () => {} },
    });
    const free = Bun.listen({ hostname: "127.0.0.1", port: 0, socket: { data: () => {} } });
    const nobody = free.port;
    free.stop(true);
    return { info, nobody };
  }
  async function ready(...ports: number[]) {
    const proc = Bun.spawn(
      [
        "bash",
        "-c",
        `${fn("nats_ready")}\nfor port; do nats_ready 127.0.0.1 "$port"; echo $?; done`,
        "-",
        ...ports.map(String),
      ],
      { env: { PATH: callerPath }, stdout: "pipe", stderr: "pipe" }
    );
    await proc.exited;
    return (await new Response(proc.stdout).text()).trim().split("\n");
  }

  test("nats_ready answers ready from the host and port it is given alone", async () => {
    const { info, nobody } = servers();
    try {
      expect(await ready(info.port, nobody)).toEqual(["0", "1"]);
    } finally {
      info.stop(true);
    }
  });
});

const withoutPython = skipWithout("python3");
if (process.env.TEST_SRCDIR && (withoutPython || !process.env.LOOPBACK_LIBPQ)) {
  throw new Error("The Bazel rig needs python3 and its declared PostgreSQL client library");
}
const withoutLibpq =
  !withoutPython &&
  process.env.LOOPBACK_LIBPQ === undefined &&
  Bun.spawnSync(
    ["python3", "-c", "import ctypes.util, sys; sys.exit(ctypes.util.find_library('pq') is None)"],
    { timeout: REQUEST_TIMEOUT_MS }
  ).exitCode !== 0;
if (withoutLibpq) {
  console.warn(
    `Skipped the services_up rows in ${import.meta.path}. services_up reads a given Postgres ` +
      `URL with libpq, and ctypes.util.find_library("pq") finds none on this host; install libpq5.`
  );
}
describe.skipIf(withoutPython)("nats_endpoint", () => {
  test("nats_endpoint reads the host and port alone, from the URL's authority", () => {
    const token = fixtureSecret("tok");
    const url = new URL("nats://127.0.0.1:4223");
    url.username = token;
    const withToken = url.href;
    url.username = "user";
    url.password = token;
    const withPassword = url.href;
    const at = String.fromCharCode(64);
    const { code, stdout, stderr } = bash(
      `${fn("nats_endpoint")}\nfor url; do nats_endpoint "$url"; echo "status $?"; done`,
      [
        withToken,
        withPassword,
        `NATS${withToken.slice(4)}`,
        withToken.slice("nats://".length),
        ...["/", "?x=", "#"].map((cut) => `nats://127.0.0.1:4223${cut}${at}other:4222`),
        "nats://localhost",
        "nats://db.example:4222",
        "nats://s3cret:4222",
        "nats://127.0.0.1:4222,db.example:4222",
      ]
    );
    expect({ code, stdout, stderr, leaked: stdout.includes(token) }).toEqual({
      code: 0,
      stdout: `${"127.0.0.1 4223\nstatus 0\n".repeat(7)}localhost 4222\nstatus 0\n${"status 1\n".repeat(3)}`,
      stderr: "",
      leaked: false,
    });
  });
});

function checkRigPrograms() {
  const dir = freshDir("rig-program");
  const current = path.join(dir, "current");
  const old = path.join(dir, "old");
  const tools = path.join(dir, "tools");
  mkdirSync(path.join(current, "packages/envoy"), { recursive: true });
  mkdirSync(path.join(old, "packages/envoy"), { recursive: true });
  mkdirSync(tools);
  const entry = path.join(current, "packages/pi-legion/scripts/skill-scenarios");
  mkdirSync(entry, { recursive: true });
  writeFileSync(path.join(entry, "label-texts.sh"), "#!/bin/sh\necho tree-one\n");
  const programs = path.join(entry, "rig.sh");
  writeFileSync(programs, defs("current_prebuilt", "rig_program"));
  const supplied = path.join(dir, "supplied");
  writeFileSync(supplied, "#!/bin/sh\necho prebuilt\n", { mode: 0o755 });
  writeFileSync(
    path.join(tools, "go"),
    '#!/bin/sh\nprintf \'#!/bin/sh\\necho historical\\n\' >"$3"\nchmod +x "$3"\n',
    { mode: 0o755 }
  );
  const result = bash(
    `set -euo pipefail\n${treeKeyFunctions}\n. ${shellQuote(programs)}\nroot=$1\n` +
      `rig_program current SKILL_SCENARIOS_PREBUILT_LISTENER "$1" "$3/current-bin" ./cmd/listener\n` +
      `rig_program old SKILL_SCENARIOS_PREBUILT_LISTENER "$2" "$3/old-bin" ./cmd/listener\n` +
      `SKILL_SCENARIOS_PREBUILT_KEY=tree-two SKILL_SCENARIOS_REQUIRE_PREBUILT=0\n` +
      `rig_program changed SKILL_SCENARIOS_PREBUILT_LISTENER "$1" "$3/changed-bin" ./cmd/listener\n` +
      `"$current"; "$old"; "$changed"`,
    [current, old, dir],
    {
      PATH: `${tools}:${callerPath}`,
      SKILL_SCENARIOS_PREBUILT_LISTENER: supplied,
      SKILL_SCENARIOS_PREBUILT_KEY: "tree-one",
      SKILL_SCENARIOS_REQUIRE_PREBUILT: "1",
    }
  );
  expect(result).toEqual({ code: 0, stdout: "prebuilt\nhistorical\nhistorical\n", stderr: "" });
  const refused = bash(
    `set -euo pipefail\n${treeKeyFunctions}\n. ${shellQuote(programs)}\nroot=$1\n` +
      `rig_program binary SKILL_SCENARIOS_PREBUILT_LISTENER "$1" "$2" ./cmd/listener`,
    [current, path.join(dir, "unexpected-bin")],
    {
      PATH: `${tools}:${callerPath}`,
      SKILL_SCENARIOS_PREBUILT_KEY: "tree-one",
      SKILL_SCENARIOS_REQUIRE_PREBUILT: "1",
    }
  );
  expect(refused.code).not.toBe(0);
  expect(refused.stderr).toContain("SKILL_SCENARIOS_PREBUILT_LISTENER");
  expect(existsSync(path.join(dir, "unexpected-bin"))).toBe(false);
  const mismatched = bash(
    `set -euo pipefail\n${treeKeyFunctions}\n. ${shellQuote(programs)}\nroot=$1\n` +
      `rig_program binary SKILL_SCENARIOS_PREBUILT_LISTENER "$1" "$2" ./cmd/listener`,
    [current, path.join(dir, "mismatched-bin")],
    {
      PATH: `${tools}:${callerPath}`,
      SKILL_SCENARIOS_PREBUILT_LISTENER: supplied,
      SKILL_SCENARIOS_PREBUILT_KEY: "tree-two",
      SKILL_SCENARIOS_REQUIRE_PREBUILT: "1",
    }
  );
  expect(mismatched.code).not.toBe(0);
  expect(mismatched.stderr).toContain("current tree");
  expect(existsSync(path.join(dir, "mismatched-bin"))).toBe(false);
}
function checkPrebuiltConnections() {
  const dir = freshDir("rig-connections");
  const binary = path.join(dir, "connections");
  writeFileSync(binary, '#!/bin/sh\n[ "$1" = -process ] || exit 1\necho 17\n', {
    mode: 0o755,
  });
  const result = bash(
    `set -euo pipefail\n${fn("fail")}\n${fn("connections_needed")}\n` +
      `current_prebuilt() { return 0; }\nroot=$1\nparallel=3\nconnections_needed\nprintf '%s %s\\n' "$per_run" "$needs"`,
    [dir],
    { SKILL_SCENARIOS_PREBUILT_CONNECTIONS: binary }
  );
  expect(result).toEqual({ code: 0, stdout: "17 71\n", stderr: "" });
  const refused = bash(
    `set -euo pipefail\n${fn("fail")}\n${fn("connections_needed")}\n` +
      `current_prebuilt() { return 0; }\nroot=$1\nparallel=3\nconnections_needed`,
    [dir],
    { SKILL_SCENARIOS_PREBUILT_CONNECTIONS: "", SKILL_SCENARIOS_REQUIRE_PREBUILT: "1" }
  );
  expect(refused.code).not.toBe(0);
  expect(refused.stderr).toContain("SKILL_SCENARIOS_PREBUILT_CONNECTIONS");
}

function checkPrebuiltLoopback() {
  const dir = freshDir("prebuilt-nats-host");
  const checkout = path.join(dir, "checkout");
  const scripts = path.join(checkout, "packages/pi-legion/scripts/skill-scenarios");
  const binary = path.join(dir, "loopbackhost");
  const calls = path.join(dir, "calls");
  mkdirSync(scripts, { recursive: true });
  writeFileSync(path.join(scripts, "label-texts.sh"), "#!/bin/sh\necho tree-one\n");
  const programs = path.join(scripts, "rig.sh");
  writeFileSync(programs, defs("current_prebuilt", "claim_rig_nats_host"));
  writeFileSync(
    binary,
    `#!/bin/sh\nprintf '%s\\n' "$*" >>${JSON.stringify(calls)}\n` +
      `if [ "$#" = 2 ]; then echo 127.66.10.11; fi\n`,
    { mode: 0o755 }
  );
  const result = bash(
    `set -euo pipefail\n. "$1"\n${treeKeyFunctions}\n. ${shellQuote(programs)}\n` +
      `claim_nats_host() { echo fallback; }\nroot=$2\n` +
      `claim_rig_nats_host "$3"\nprintf 'claimed %s\\n' "$nats_host"\n` +
      `release_nats_host\nSKILL_SCENARIOS_PREBUILT_KEY=tree-two\nclaim_rig_nats_host "$3"`,
    [path.join(root, "packages/envoy/scripts/lib/nats-host.sh"), checkout, dir],
    { SKILL_SCENARIOS_PREBUILT_LOOPBACKHOST: binary, SKILL_SCENARIOS_PREBUILT_KEY: "tree-one" }
  );
  expect(result).toEqual({ code: 0, stdout: "claimed 127.66.10.11\nfallback\n", stderr: "" });
  const [claim, release] = readFileSync(calls, "utf8").trim().split("\n");
  expect(claim).toMatch(/^-owner [0-9]+$/);
  expect(release).toBe(`${claim} -release 127.66.10.11`);
  const refused = bash(
    `set -euo pipefail\n${fn("claim_rig_nats_host")}\n` +
      `current_prebuilt() { return 0; }\nclaim_nats_host() { echo unexpected-fallback; }\n` +
      `root=$1\nclaim_rig_nats_host "$1"`,
    [checkout],
    { SKILL_SCENARIOS_PREBUILT_LOOPBACKHOST: "", SKILL_SCENARIOS_REQUIRE_PREBUILT: "1" }
  );
  expect(refused.code).not.toBe(0);
  expect(refused.stderr).toContain("SKILL_SCENARIOS_PREBUILT_LOOPBACKHOST");
  expect(refused.stdout).not.toContain("unexpected-fallback");
}

test("a rig process that requires prebuilt programs keys its tree at its first need, once for every check after it and once more as it ends, and one that does not keys it at each check", () => {
  const { checkout, check } = treeKeyCheckout(freshDir("rig-tree-key"));
  const supplied = path.join(checkout, "supplied");
  writeFileSync(supplied, "#!/bin/sh\necho prebuilt\n", { mode: 0o755 });
  const checks = (require: string) =>
    check(() =>
      bash(
        [
          "set -euo pipefail",
          ...[
            "fail",
            "finalize_exit",
            "prebuilt_tree_key",
            "prebuilt_tree_unchanged",
            "current_prebuilt",
            "rig_program",
          ].map(fn),
          "root=$1",
          'for _ in 1 2 3; do rig_program binary SKILL_SCENARIOS_PREBUILT_LISTENER "$1" "$1/bin" ./cmd/listener; "$binary"; done',
        ].join("\n"),
        [checkout],
        {
          SKILL_SCENARIOS_PREBUILT_LISTENER: supplied,
          SKILL_SCENARIOS_PREBUILT_KEY: "tree-one",
          SKILL_SCENARIOS_REQUIRE_PREBUILT: require,
        }
      )
    );
  expect(checks("1")).toEqual({
    code: 0,
    stdout: "prebuilt\n".repeat(3),
    stderr: "",
    scans: 2,
  });
  expect(checks("")).toEqual({ code: 0, stdout: "prebuilt\n".repeat(3), stderr: "", scans: 3 });
});

test("a rig process keys its tree at its first need and reads the key again as it ends, naming both keys when the checkout changed, and rig.sh judge, which needs none, keys none and runs judge.ts in its own place", () => {
  const { checkout, check } = treeKeyCheckout(freshDir("rig-tree-key-need"));
  writeFileSync(
    path.join(checkout, "judge"),
    '#!/usr/bin/env bash\necho "judge.ts ran as $$: $*"\n',
    {
      mode: 0o755,
    }
  );
  const run = (require: string, ...body: string[]) =>
    check(() =>
      bash(
        [
          "set -euo pipefail",
          ...[
            "fail",
            "on_exit",
            "off_exit",
            "finalize_exit",
            "prebuilt_tree_key",
            "prebuilt_tree_unchanged",
            "current_prebuilt",
            "cmd_judge",
          ].map(fn),
          "root=$1 work=$1/work bun_bin=$1/judge here=$1",
          ...body,
        ].join("\n"),
        [checkout],
        { SKILL_SCENARIOS_REQUIRE_PREBUILT: require, SKILL_SCENARIOS_PREBUILT_KEY: "tree-one" }
      )
    );
  const need = 'current_prebuilt "$1" && echo "the first need"';
  expect(run("1", need)).toEqual({ code: 0, stdout: "the first need\n", stderr: "", scans: 2 });
  expect(run("1", need, TREE_TWO)).toEqual({
    code: 1,
    stdout: "the first need\n",
    stderr: KEY_CHANGED,
    scans: 2,
  });
  expect(run("", need, TREE_TWO)).toEqual({
    code: 0,
    stdout: "the first need\n",
    stderr: "",
    scans: 1,
  });
  const judged = run("1", 'echo "shell $$"', TREE_TWO, 'cmd_judge "$1/run-one"');
  const [shell, ran] = judged.stdout.trimEnd().split("\n");
  expect({ ...judged, stdout: ran }).toEqual({
    code: 0,
    stdout: `judge.ts ran as ${shell?.slice("shell ".length)}: ${checkout}/judge.ts run ${checkout}/run-one`,
    stderr: "",
    scans: 0,
  });
});

function treeKeyShell(name: string) {
  const { checkout, check } = treeKeyCheckout(freshDir(name));
  const run = (functions: readonly string[], ...body: string[]) =>
    check(() =>
      bash(
        [
          "set -euo pipefail",
          ...[
            "fail",
            "on_exit",
            "off_exit",
            "finalize_exit",
            "prebuilt_tree_key",
            "prebuilt_tree_unchanged",
            ...functions,
          ].map(fn),
          "root=$1",
          "prebuilt_tree_key",
          ...body,
        ].join("\n"),
        [checkout],
        { SKILL_SCENARIOS_REQUIRE_PREBUILT: "1" }
      )
    );
  return { run, dir: checkout };
}

test("the tree key's check outlasts each exit handler on_exit sets or off_exit drops, keeps a failing shell's status, and runs on a signal", () => {
  const { run } = treeKeyShell("rig-tree-key-handlers");
  const cleanup = 'cleanup() { echo "cleanup saw $?"; }';
  expect(run([], cleanup, "on_exit cleanup", TREE_TWO)).toEqual({
    code: 1,
    stdout: "cleanup saw 0\n",
    stderr: KEY_CHANGED,
    scans: 2,
  });
  expect(run([], cleanup, "on_exit cleanup", "false")).toEqual({
    code: 1,
    stdout: "cleanup saw 1\n",
    stderr: "",
    scans: 2,
  });
  expect(run([], cleanup, "on_exit cleanup", "off_exit", TREE_TWO)).toEqual({
    code: 1,
    stdout: "",
    stderr: KEY_CHANGED,
    scans: 2,
  });
  expect(run([], cleanup, "on_exit cleanup", TREE_TWO, 'kill -TERM "$$"', "sleep 5")).toEqual({
    code: 143,
    stdout: "cleanup saw 143\n",
    stderr: KEY_CHANGED,
    scans: 2,
  });
});

test.each([
  [
    "the status the shell exits with, 7, and names the changed key",
    ['cleanup() { echo "cleanup saw $?"; }', "on_exit cleanup", TREE_TWO, "exit 7"],
    { code: 7, stdout: "cleanup saw 7\n", stderr: KEY_CHANGED },
  ],
  [
    "a handler's failure, 5, when the key is unchanged",
    ["cleanup() { return 5; }", "on_exit cleanup"],
    { code: 5, stdout: "", stderr: "" },
  ],
  [
    "a handler's failure, 5, and names the changed key",
    ["cleanup() { return 5; }", "on_exit cleanup", TREE_TWO],
    { code: 5, stdout: "", stderr: KEY_CHANGED },
  ],
])("the tree key's check reads the key again and keeps %s", (_, body, expected) => {
  const { run } = treeKeyShell("rig-tree-key-status");
  expect(run([], ...body)).toEqual({ ...expected, scans: 2 });
});

const sweepFails = "stop_env_processes() { echo planted-sweep-failure >&2; return 2; }";
const givenServices = [
  "listener_pid='' pg_socket='' batch_containers='' services_env=$1/services-env services_postgres=$1/services-pg S=$1",
  "SKILL_SCENARIOS_POSTGRES_URL=given SKILL_SCENARIOS_NATS_URL=given",
  "release_nats_host() { :; }",
];
const runPids =
  "omp_pid entry_pid daemon_pid proxy_pid model_pid dispatch_pid broker_pid github_pid holder_pid command_pid";

test.each([
  [
    "stop_run, with a sweep that fails,",
    ["memory_cap_remove", "stop_panes", "stop_run"],
    [
      `rpc_fd='' session='' R=$1/run; for pid in ${runPids}; do printf -v "$pid" ''; done`,
      sweepFails,
      "on_exit stop_run",
    ],
    { code: 1, stderr: "planted-sweep-failure\n", gone: [] },
  ],
  [
    "stop_batch, with a sweep that fails,",
    ["stop_panes", "given_services", "services_down", "stop_batch"],
    [
      "work=$1 tag=t runs_pid=''",
      ...givenServices,
      "stop_tree() { :; }",
      "tmux() { :; }",
      sweepFails,
      "on_exit stop_batch",
    ],
    { code: 1, stderr: "planted-sweep-failure\n", gone: [] },
  ],
  [
    "stop_judge, with a cgroup memory_cap_remove cannot remove,",
    ["memory_cap_remove", "stop_judge"],
    [
      'owned_cgroup=$1/cgroup && mkdir -p "$owned_cgroup/held" "$1/keys"',
      `on_exit "$(printf 'stop_judge %q' "$1/keys")"`,
    ],
    { code: 1, stderr: "skill-scenarios: cannot remove cgroup $1/cgroup\n", gone: ["keys"] },
  ],
  [
    "services_down, with a listener stop_tree cannot check,",
    ["given_services", "services_down"],
    [
      ...givenServices,
      "listener_pid=4242",
      'stop_tree() { [ "$1" != 4242 ] || { echo planted-listener-unchecked >&2; return 2; }; }',
      "on_exit services_down",
    ],
    { code: 2, stderr: "planted-listener-unchecked\n", gone: [] },
  ],
])(
  "%s returns its failure, and the tree key's check still runs after it and names a changed key",
  (_, functions, body, expected) => {
    const { run, dir } = treeKeyShell("rig-tree-key-real-handler");
    expect(run(functions, ...body, TREE_TWO)).toEqual({
      code: expected.code,
      stdout: "",
      stderr: expected.stderr.replace("$1", dir) + KEY_CHANGED,
      scans: 2,
    });
    for (const name of expected.gone) expect(existsSync(path.join(dir, name))).toBe(false);
  }
);

test("stop_run, run by the EXIT trap in the shell itself, closes rpc_fd so its peer sees EOF before the run's process is killed, and waits for that process's own status", () => {
  const { run, dir } = treeKeyShell("rig-tree-key-stop-run-live");
  const marks = path.join(dir, "marks");
  rmSync(marks, { force: true });
  expect(
    run(
      ["memory_cap_remove", "stop_panes", "stop_run"],
      `d=$1 session='' R=''; for pid in ${runPids}; do printf -v "$pid" ''; done`,
      'rm -f "$d/rpc.in" "$d/eof" "$d/trapped" && mkfifo "$d/rpc.in" "$d/eof" "$d/trapped"',
      '{ cat "$d/rpc.in" >/dev/null; printf . >"$d/eof"; } &',
      `bash -c 'trap "exit 42" TERM; printf . >"$1/trapped"; while :; do sleep 0.02; done' - "$d" &`,
      "omp_pid=$!",
      'read -r -N 1 _ <"$d/trapped"',
      'exec {rpc_fd}>"$d/rpc.in"',
      "held=$rpc_fd",
      [
        "stop_tree() {",
        '  if [ -e "/proc/$$/fd/$held" ]; then',
        '    echo "the kill came before the peer saw EOF" >>"$d/marks"',
        "  else",
        '    read -r -N 1 _ <"$d/eof"',
        '    echo "the peer saw EOF before the kill" >>"$d/marks"',
        "  fi",
        '  kill -TERM "$1"',
        "}",
      ].join("\n"),
      'wait() { local s=0; builtin wait "$@" || s=$?; echo "wait $s" >>"$d/marks"; return "$s"; }',
      "on_exit stop_run",
      TREE_TWO
    )
  ).toEqual({ code: 1, stdout: "", stderr: KEY_CHANGED, scans: 2 });
  expect(readFileSync(marks, "utf8")).toBe("the peer saw EOF before the kill\nwait 42\n");
});

test("label-texts.sh takes the rig's key of the prebuilt checkout's tree, and its key verb reads the tree", () => {
  const label = freshDir("given-tree-key-label");
  const scripts = path.join(label, "packages/pi-legion/scripts/skill-scenarios");
  mkdirSync(scripts, { recursive: true });
  cpSync(path.join(import.meta.dir, "label-texts.sh"), path.join(scripts, "label-texts.sh"));
  for (const file of [
    "workflow/rig_world_test.go",
    "daemon/rig_launch_test.go",
    "api/rig_plan_test.go",
    "daemon/rig_daemon_live_test.go",
  ]) {
    const go = path.join(label, "packages/daemon/internal", file);
    mkdirSync(path.dirname(go), { recursive: true });
    writeFileSync(go, "package fixture\n");
  }
  const prebuilt = freshDir("given-tree-key-programs");
  for (const [pkg, names] of [
    ["workflow", ["TestRigWorld"]],
    ["daemon", ["TestRigLaunch", "TestRigDaemonLive"]],
    ["api", ["TestRigPlanCheck"]],
  ] as const) {
    writeFileSync(
      path.join(prebuilt, `${pkg}.test`),
      `#!/bin/sh\nprintf '%s\\n' ${names.join(" ")}\n`,
      { mode: 0o755 }
    );
  }
  const texts = (verb: string[]) =>
    bash(
      'label=$1 && shift && bash "$label/packages/pi-legion/scripts/skill-scenarios/label-texts.sh" "$@"',
      [label, ...verb],
      {
        RIG_TEXTS_BIN: freshDir("given-tree-key-bin"),
        RIG_TEXTS_REQUIRE_PREBUILT: "1",
        RIG_TEXTS_PREBUILT_CHECKOUT: label,
        RIG_TEXTS_PREBUILT_DIR: prebuilt,
        RIG_TEXTS_PREBUILT_KEY: "tree-given",
        RIG_TEXTS_TREE_KEY: "tree-given",
      }
    );
  expect(texts(["build", "--compile"])).toEqual({ code: 0, stdout: "", stderr: "" });
  writeFileSync(path.join(prebuilt, "daemon.test"), "#!/bin/sh\necho TestRigLaunch\n");
  const missing = texts(["build", "--compile"]);
  expect(missing.code).toBe(1);
  expect(missing.stderr).toContain("daemon.test has no TestRigDaemonLive");
  const tested = texts(["build"]);
  expect({ code: tested.code, refusal: tested.stderr.trimEnd().split("\n").at(-1) }).toEqual({
    code: 2,
    refusal:
      "label-texts: LEGION_TEST_PG_DSN is empty, so the label's default tests would skip their database subtests and still print PASS",
  });
  const key = texts(["key", label]);
  expect({ code: key.code, refusal: key.stderr.trimEnd().split("\n").at(-1) }).toEqual({
    code: 1,
    refusal: `label-texts: ${label} is not a git checkout with a commit`,
  });
});

test("label-texts.sh keys a changed tree whose index holds object ids alone, with no blob written, by the change's own contents", async () => {
  const label = freshDir("ids-tree-key");
  const bin = freshDir("ids-tree-key-bin");
  symlinkSync(await gitBinary(bin), path.join(bin, "git"));
  const scripts = path.join(label, "packages/pi-legion/scripts/skill-scenarios");
  mkdirSync(scripts, { recursive: true });
  cpSync(path.join(import.meta.dir, "label-texts.sh"), path.join(scripts, "label-texts.sh"));
  writeFileSync(path.join(label, "tracked.txt"), "first\n");
  const keys = bash(
    [
      "set -euo pipefail",
      'cd "$1"',
      "git init -q -b main",
      "git update-index --add --info-only tracked.txt packages/pi-legion/scripts/skill-scenarios/label-texts.sh",
      `git update-ref HEAD "$(git -c user.name=copy -c user.email=copy@localhost commit-tree -m 'the copy' "$(git write-tree --missing-ok)")"`,
      'key() { bash packages/pi-legion/scripts/skill-scenarios/label-texts.sh key "$1"; }',
      'git rev-parse HEAD; key "$1"',
      'echo second >tracked.txt; key "$1"',
      'echo third >tracked.txt; key "$1"',
      'echo second >tracked.txt; key "$1"',
      'rm tracked.txt; key "$1"',
    ].join("\n"),
    [label],
    {
      ...versionControlEnvironment(freshDir("ids-tree-key-home")),
      PATH: `${bin}:${callerPath}`,
    }
  );
  expect({ code: keys.code, stderr: keys.stderr }).toEqual({ code: 0, stderr: "" });
  const [head, clean, second, third, again, gone] = keys.stdout.trimEnd().split("\n");
  expect(clean).toBe(head);
  for (const changed of [second, third, again, gone])
    expect(changed).toMatch(new RegExp(`^${head}-[0-9a-f]{12}$`));
  expect(again).toBe(second);
  expect(new Set([second, third, gone]).size).toBe(3);
});

test("pinned_bun names the binary that runs behind a wrapper first on PATH, not the wrapper", () => {
  const dir = freshDir("pinned-bun");
  const bin = path.join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(path.join(bin, "bun"), '#!/bin/sh\nexec "$BEHIND_THE_WRAPPER" "$@"\n', {
    mode: 0o755,
  });
  const named = bash(
    [
      "set -euo pipefail",
      "root=$1 work=$2",
      '. "$root/scripts/e2e/lib/rig.sh"',
      fn("fail"),
      'command -v bun; pinned_bun "this row names the Bun that it runs on"',
    ].join("\n"),
    [root, dir],
    { PATH: `${bin}:${callerPath}`, BEHIND_THE_WRAPPER: process.execPath }
  );
  expect(named).toEqual({
    code: 0,
    stdout: `${path.join(bin, "bun")}\n${process.execPath}\n`,
    stderr: "",
  });
});

test("start_listening returns on the service's own line with the value it names, keeps the whole output in its log, and fails at once when the service, or its launcher before it starts the service, exits first", () => {
  const dir = freshDir("start-listening");
  mkdirSync(path.join(dir, "logs"));
  const bin = path.join(dir, "bin");
  mkdirSync(bin);
  const sleeps = path.join(dir, "sleeps");
  const sleep = Bun.which("sleep", { PATH: callerPath });
  if (sleep === null) throw new Error("the sleep wrapper needs a sleep on PATH");
  writeFileSync(
    path.join(bin, "sleep"),
    `#!/bin/sh\nprintf '%s\\n' "$*" >>${JSON.stringify(sleeps)}\nexec ${JSON.stringify(sleep)} "$@"\n`,
    { mode: 0o755 }
  );
  const started = (service: string, ...before: string[]) =>
    bash(
      [
        "set -euo pipefail",
        "root=$1 evidence=$2 work=$2 timeout_hook=",
        '. "$root/scripts/e2e/lib/rig.sh"',
        ...["fail", "note", "announced", "start_listening"].map(fn),
        ...before,
        `start_listening svc 30 "the service to listen" '^listening on (.+)$' url bash -c ${JSON.stringify(service)}`,
        'echo "listening at $url"',
        "wait",
      ].join("\n"),
      [root, dir],
      { PATH: `${bin}:${callerPath}` }
    );
  const held =
    'mkfifo "$0.held" && exec 3<>"$0.held" && read -r -t 1 -u 3 || :; echo before; echo "listening on http://127.0.0.1:7"; echo after';
  expect(started(held.replaceAll("$0", path.join(dir, "svc")))).toEqual({
    code: 0,
    stdout: "listening at http://127.0.0.1:7\n",
    stderr: "",
  });
  expect(readFileSync(path.join(dir, "logs/svc.log"), "utf8")).toBe(
    "before\nlistening on http://127.0.0.1:7\nafter\n"
  );
  expect(existsSync(sleeps)).toBe(false);
  const refused = `skill-scenarios: the service to listen: the process exited; see ${dir}/logs/svc.log`;
  const failed = started("echo broken; exit 3");
  expect({ code: failed.code, refusal: failed.stderr.trimEnd().split("\n").at(-1) }).toEqual({
    code: 1,
    refusal: refused,
  });
  expect(readFileSync(path.join(dir, "logs/svc.log"), "utf8")).toContain("broken\n");
  const launcherDied = started("echo never", "announced() { exit 4; }");
  expect({
    code: launcherDied.code,
    refusal: launcherDied.stderr.trimEnd().split("\n").at(-1),
  }).toEqual({ code: 1, refusal: refused });
});

test.skipIf(withoutPython)(
  "start_dispatch with-comments answers the settings probe of run-server.sh, then serves with the given database, bus and Envoy token",
  () => {
    const dir = freshDir("dispatch-with-comments");
    mkdirSync(path.join(dir, "logs"));
    const seen = path.join(dir, "seen");
    writeFileSync(
      path.join(dir, "server"),
      [
        "#!/bin/sh",
        'case "$*" in',
        "  settings)",
        `    echo settings >>${JSON.stringify(seen)}`,
        `    echo '{"settings":[{"name":"DISPATCH_TEST_EMBEDDER_OFF"}]}'`,
        "    ;;",
        "  '')",
        '    [ -n "$DATABASE_URL" ] || { echo "DATABASE_URL required" >&2; exit 1; }',
        `    env | grep -E '^(DATABASE_URL|DISPATCH_NATS_DISABLED|ENVOY_ACCOUNT_TOKEN_FILE|ENVOY_MACHINE_ID|ENVOY_TOKEN|ENVOY_URL|NATS_URLS)=' | LC_ALL=C sort >>${JSON.stringify(seen)}`,
        `    echo '{"severity":"INFO","message":"dispatch: listening","addr":"127.0.0.1:'"$DISPATCH_PORT"'"}'`,
        "    ;;",
        "  *) exit 2 ;;",
        "esac",
        "",
      ].join("\n"),
      { mode: 0o755 }
    );
    const token = fixtureSecret("envoy");
    const tokenFile = path.join(dir, "envoy-token");
    writeFileSync(tokenFile, `${token}\n`);
    const { url: nats } = natsWithToken();
    writeFileSync(
      path.join(dir, "services-env"),
      `ENVOY_URL=http://127.0.0.1:7\nENVOY_NATS_URL=${nats}\nENVOY_TOKEN_FILE=${tokenFile}\n`
    );
    const database = "postgres://rig@127.0.0.1:5999/run_fixture?sslmode=disable";
    const result = bash(
      [
        "set -euo pipefail",
        "root=$1 evidence=$2 work=$2 R=$2 services_env=$2/services-env timeout_hook= tag=t",
        '. "$root/scripts/e2e/lib/rig.sh"',
        ...["fail", "service_value", "announced", "start_listening", "start_dispatch"].map(fn),
        'rig_program() { printf -v "$1" %s "$evidence/server"; }',
        "start_broker() { broker_port=1; }",
        "await_start() { :; }",
        `trap '[ $? = 0 ] || cat "$evidence/logs/dispatch.log" >&2' EXIT`,
        'start_dispatch "$3" "" with-comments',
        "wait",
      ].join("\n"),
      [root, dir, database]
    );
    expect(result).toEqual({ code: 0, stdout: "", stderr: "" });
    expect(readFileSync(seen, "utf8").trimEnd().split("\n")).toEqual([
      "settings",
      `DATABASE_URL=${database}`,
      "ENVOY_MACHINE_ID=t",
      `ENVOY_TOKEN=${token}`,
      "ENVOY_URL=http://127.0.0.1:7",
      `NATS_URLS=${nats}`,
    ]);
  }
);

test("services_down frees the NATS address lease after services_up returns", () => {
  checkRigPrograms();
  checkPrebuiltConnections();
  checkPrebuiltLoopback();
  const dir = freshDir("services-address-lease");
  const bin = path.join(dir, "bin");
  const services = path.join(dir, "services");
  const lease = path.join(dir, "lease");
  const loopbackhost = path.join(dir, "loopbackhost");
  mkdirSync(bin);
  mkdirSync(services);
  writeFileSync(
    loopbackhost,
    `#!/bin/sh\nowner="" release=""\n` +
      `while [ "$#" -gt 0 ]; do\n` +
      `  case "$1" in -owner) owner=$2 ;; -release) release=$2 ;; *) exit 2 ;; esac\n` +
      `  shift 2\n` +
      `done\n` +
      `lease=${JSON.stringify(lease)}\n` +
      `if [ -n "$release" ]; then\n` +
      `  [ "$release" = 127.66.10.11 ] && [ "$(cat "$lease/owner")" = "$owner" ] || exit 1\n` +
      `  rm "$lease/owner" && rmdir "$lease"\n` +
      `else\n` +
      `  mkdir "$lease" 2>/dev/null || exit 1\n` +
      `  printf '%s\\n' "$owner" >"$lease/owner"\n` +
      `  echo 127.66.10.11\n` +
      `fi\n`,
    { mode: 0o755 }
  );
  writeFileSync(
    path.join(bin, "go"),
    `#!/bin/sh\n[ "$1" = -C ] && shift 2\n` +
      `[ "$1" = build ] && [ "$2" = -o ] || exit 2\n` +
      `cp "$FAKE_LOOPBACKHOST" "$3"\n`,
    { mode: 0o755 }
  );
  writeFileSync(
    path.join(bin, "docker"),
    `#!/bin/sh\ncase "$1" in\n` +
      `  version) echo 29.1.0 ;;\n` +
      `  run) echo fixture-container ;;\n` +
      `  logs) printf '[INF] Listening for client connections on 127.66.10.11:%s\\n[INF] Server is ready\\n' "$$" ;;\n` +
      `  exec | rm) ;;\n` +
      `  *) exit 2 ;;\n` +
      `esac\n`,
    { mode: 0o755 }
  );
  const result = bash(
    `set -euo pipefail\n. "$1"\n` +
      `${dockerCallSource}\n` +
      `${fn("fail")}\n${fn("given_services")}\n${fn("owner_only")}\n` +
      `${fn("docker_daemon")}\n${fn("services_docker")}\n${fn("container_nats_ready")}\n` +
      `${fn("claim_rig_nats_host")}\n${fn("services_up")}\n${fn("services_down")}\n` +
      `connections_needed() { per_run=1; needs=32; }\n` +
      `until_true() { shift 2; "$@"; }\n` +
      `listener_up() { envoy_port=$$; }\n` +
      `stop_tree() { :; }\nnote() { :; }\n` +
      `mktemp() {\n` +
      `  if [[ "$*" == "-d /tmp/rig-pg.XXXXXX" ]]; then command mktemp -d "$S/pg.XXXXXX";\n` +
      `  else command mktemp "$@"; fi\n` +
      `}\n` +
      `unset SKILL_SCENARIOS_POSTGRES_URL SKILL_SCENARIOS_NATS_URL\n` +
      `root=$2\nS=$3\ntag=fixture\npg_socket=""\n` +
      `services_env=$S/env\nservices_postgres=$S/postgres-url\n` +
      `services_up\n` +
      `if "$S/loopbackhost" -owner "$$" >"$S/contender-host"; then\n` +
      `  echo "the batch's address was free while its services were up" >&2; exit 1\n` +
      `fi\n` +
      `services_down\n` +
      `"$S/loopbackhost" -owner "$$"\n` +
      `release_nats_host`,
    [path.join(root, "packages/envoy/scripts/lib/nats-host.sh"), root, services],
    { PATH: `${bin}:${callerPath}`, FAKE_LOOPBACKHOST: loopbackhost }
  );
  expect(result).toEqual({ code: 0, stdout: "127.66.10.11\n", stderr: "" });
  expect(existsSync(lease)).toBe(false);
});

// With neither SKILL_SCENARIOS_POSTGRES_URL nor SKILL_SCENARIOS_NATS_URL, the batch's Postgres and
// NATS are containers: services_up starts them only where a Docker daemon answers, and services_down
// removes only containers services_up started, saying which may be left when docker does not
// confirm their removal.
describe("a batch's own containers", () => {
  function batch(client: string, timeout: string, body = "trap services_down EXIT\nservices_up") {
    const dir = freshDir("services-no-daemon");
    const bin = path.join(dir, "bin");
    const calls = path.join(dir, "calls");
    mkdirSync(bin);
    writeFileSync(
      path.join(bin, "docker"),
      `#!/bin/sh\necho "docker $*" >>${JSON.stringify(calls)}\n${client}\n`,
      { mode: 0o755 }
    );
    const result = bash(
      `set -euo pipefail\n${dockerCallSource}\n${defs("fail", "given_services", "docker_daemon", "services_docker", "services_up", "services_down", "on_exit", "finalize_exit", "stop_batch")}\n` +
        `python3() {
  local status=0
  command python3 "$@" || status=$?
  if [ "$1" = -S ] && [ "$2" = "$docker_call_program" ]; then
    [ -s "$4/result" ] || exit 2
    printf '%s %s\\n' "$(<"$4/result")" "$3" >>"$S/probe-result"
  fi
  return "$status"
}\n` +
        `connections_needed() { echo connections_needed >>"$S/calls"; per_run=1; needs=32; }\n` +
        `stop_tree() { :; }\ntmux() { :; }\nstop_env_processes() { return "\${sweep_status:-0}"; }\nrelease_nats_host() { echo released >>"$S/calls"; }\n` +
        `unset SKILL_SCENARIOS_POSTGRES_URL SKILL_SCENARIOS_NATS_URL\n` +
        `S=$1 work=$1 tag=fixture pg_socket='' batch_containers='' services_env=$1/env services_postgres=$1/postgres-url\n` +
        body,
      [dir],
      { PATH: `${bin}:${callerPath}`, SKILL_SCENARIOS_DOCKER_TIMEOUT: timeout }
    );
    const seen = existsSync(calls) ? readFileSync(calls, "utf8").trimEnd().split("\n") : [];
    const probeFile = path.join(dir, "probe-result");
    const probe = existsSync(probeFile)
      ? readFileSync(probeFile, "utf8").trimEnd().split("\n")
      : [];
    return {
      result,
      seen,
      probe,
      ready: existsSync(path.join(dir, "client-ready")),
      up: existsSync(path.join(dir, "up")),
    };
  }

  for (const [name, client, how, status, complete] of [
    [
      "refuses the connection",
      "echo 'Cannot connect to the Docker daemon' >&2; exit 1",
      "exit",
      "1",
      "yes",
    ],
    ["never answers", "exec sleep 600", "deadline", "137", "no"],
    [
      "prints only whitespace",
      "if [ \"$1\" = version ]; then printf ' \\t \\n'; else exit 7; fi",
      "exit",
      "0",
      "yes",
    ],
  ] as const) {
    test(`services_up refuses before any container when the Docker daemon ${name}`, () => {
      const { result, seen, probe } = batch(client, "1");
      expect(probe).toHaveLength(1);
      const fields = probe[0].split(" ");
      expect([fields[2], fields[4], fields[5], fields[6]]).toEqual([how, status, complete, "1"]);
      expect({
        code: result.code,
        unavailable: result.stderr.includes("unavailable"),
        namesBothServiceURLs:
          result.stderr.includes("SKILL_SCENARIOS_POSTGRES_URL") &&
          result.stderr.includes("SKILL_SCENARIOS_NATS_URL"),
        seen,
      }).toEqual({
        code: 1,
        unavailable: true,
        namesBothServiceURLs: true,
        seen: ["docker version --format {{.Server.Version}}", "released"],
      });
    });
  }

  test("services_up refuses a SKILL_SCENARIOS_DOCKER_TIMEOUT that is no whole number of seconds, and asks docker nothing", () => {
    const { result, seen } = batch("exit 0", "soon");
    expect({
      code: result.code,
      namesIt: result.stderr.includes("SKILL_SCENARIOS_DOCKER_TIMEOUT"),
      seen,
    }).toEqual({ code: 1, namesIt: true, seen: ["released"] });
  });

  const batchExit = ': >"$S/up"\nbatch_containers=1\non_exit stop_batch\nexit 0';

  test("the batch exits nonzero when its Docker removal times out and still releases its services", () => {
    const { result, seen, probe, up } = batch("exec sleep 600", "1", batchExit);
    expect(probe).toHaveLength(1);
    const fields = probe[0].split(" ");
    expect([fields[2], fields[4], fields[5], fields[6]]).toEqual(["deadline", "137", "no", "1"]);
    expect({
      code: result.code,
      namesBoth: result.stderr
        .split("\n")
        .some((line) => line.includes("fixture-nats") && line.includes("fixture-pg")),
      seen,
      up,
    }).toEqual({
      code: 137,
      namesBoth: true,
      seen: ["docker rm -fv fixture-nats fixture-pg", "released"],
      up: false,
    });
  });

  test.each([
    ["removal confirmed", "", 0],
    ["process sweep failed", "sweep_status=1\n", 1],
  ] as const)("the batch keeps its exit status when %s", (_name, setup, code) => {
    const { result, seen, up } = batch("exit 0", "5", setup + batchExit);
    expect({ code: result.code, seen, up }).toEqual({
      code,
      seen: ["docker rm -fv fixture-nats fixture-pg", "released"],
      up: false,
    });
  });

  // until_true (scripts/e2e/lib/rig.sh) silences each poll, so a call its bound ends must stop the
  // wait itself, not leave it to poll on to SKILL_SCENARIOS_TIMEOUT.
  for (const [what, poll, call] of [
    [
      "Postgres to accept TCP connections",
      "services_docker exec fixture-pg pg_isready",
      "docker exec fixture-pg pg_isready",
    ],
    ["NATS to be ready", "container_nats_ready", "docker logs fixture-nats"],
  ]) {
    test(`the wait for ${what} stops at the first call its bound ends, naming the bound`, () => {
      const { result, seen, ready } = batch(
        `: >"\${0%/*}/../client-ready" || exit 7
exec sleep 600`,
        "8",
        `${e2eLib("until_true")}\n${fn("container_nats_ready")}\nnote() { :; }\nevidence=$S timeout_hook= rig_docker_reason_dir=$S\n` +
          `until_true 20 ${JSON.stringify(what)} ${poll}`
      );
      expect({
        ready,
        code: result.code,
        deadline: /\bdeadline\b/.test(result.stderr) && /\b137\b/.test(result.stderr),
        namesTheBound: result.stderr.includes("SKILL_SCENARIOS_DOCKER_TIMEOUT"),
        seen,
      }).toEqual({
        ready: true,
        code: 1,
        deadline: true,
        namesTheBound: true,
        seen: [call],
      });
    });
  }

  test("a failed batch poll sees the Docker deadline across a command substitution", () => {
    const { result, seen } = batch(
      `if [ ! -e "\${0%/*}/queried" ]; then touch "\${0%/*}/queried"; printf 1; exec sleep 600; fi
printf 1`,
      "2",
      `${e2eLib("until_true")}
evidence=$S timeout_hook= rig_docker_reason_dir=$S
note() { :; }
ready() { local value; value=$(services_docker exec fixture-pg pg_isready) && [ "$value" = 1 ]; }
until_true 10 "batch query" ready`
    );
    expect(seen).toEqual(["docker exec fixture-pg pg_isready"]);
    expect(result.code).toBe(1);
    expect(result.stderr).toContain("SKILL_SCENARIOS_DOCKER_TIMEOUT");
    expect(result.stderr).toMatch(/\bdeadline\b/);
    expect(result.stderr).toMatch(/\b137\b/);
  });

  // until_true keeps its Docker poll context in locals while it waits. An exit from inside it, at
  // its deadline or on a signal between two polls, runs services_down in that scope, whose removal
  // is no poll: the client must still receive it.
  for (const [ending, wait, code] of [
    ["at until_true's deadline", 'until_true 1 "NATS to be ready" container_nats_ready', 1],
    [
      "on TERM between two polls",
      `sleep() { [ -e "$S/termed" ] || { : >"$S/termed"; kill -TERM "$$"; }; }
until_true 300 "NATS to be ready" container_nats_ready`,
      143,
    ],
  ] as const) {
    test(`the batch's exit trap removes its containers when the run ends ${ending}`, () => {
      const { result, seen } = batch(
        "exit 0",
        "8",
        `: >"$S/up"
batch_containers=1
on_exit stop_batch
${e2eLib("until_true")}
${fn("container_nats_ready")}
note() { :; }
evidence=$S timeout_hook= rig_docker_reason_dir=$S
${wait}`
      );
      const polls = seen.filter((line) => line === "docker logs fixture-nats").length;
      expect({
        code: result.code,
        polled: code === 143 ? polls === 1 : polls > 0,
        removal: seen.slice(polls),
      }).toEqual({
        code,
        polled: true,
        removal: ["docker rm -fv fixture-nats fixture-pg", "released"],
      });
    });
  }
});

describe.skipIf(withoutPython || withoutLibpq)("services_up", () => {
  const pgUrl = path.join(root, "packages/envoy/scripts/lib/pg-url.sh");
  const loopbackDsn = path.join(root, "scripts/e2e/lib/loopback-dsn.sh");
  const natsUser = "rig-nats-user";
  const natsPassword = "s3cret";
  const withPassword = (hostPort: string) => {
    const url = new URL(`nats://${hostPort}`);
    url.username = natsUser;
    url.password = natsPassword;
    return url.href;
  };
  const credentialFiles = ["env", "postgres-url", "envoy-token", "dispatch-token"];
  function up(url: string, nats = "nats://127.0.0.1:4222") {
    const dir = freshDir("services-up");
    const bin = path.join(dir, "bin");
    const log = path.join(dir, "psql.log");
    const services = path.join(dir, "services");
    mkdirSync(bin);
    mkdirSync(path.join(dir, "root", "packages", "envoy"), { recursive: true });
    mkdirSync(services);
    writeFileSync(path.join(bin, "psql"), `#!/bin/sh\necho ran >>${JSON.stringify(log)}\n`, {
      mode: 0o755,
    });
    writeFileSync(path.join(bin, "go"), "#!/bin/sh\necho 29\n", { mode: 0o755 });
    const result = bash(
      `set -euo pipefail\n. "$1"\n. "$2"\n${fn("fail")}\n${fn("given_services")}\n` +
        `${fn("safe_url")}\n${fn("pg_sql")}\n${fn("nats_endpoint")}\n${fn("connections_needed")}\n` +
        `${fn("owner_only")}\n${fn("services_up")}\n` +
        `until_true() { shift 2; "$@"; }\n` +
        `root=$3\nS=$4\nservices_env=$S/env\nservices_postgres=$S/postgres-url\nservices_up`,
      [pgUrl, loopbackDsn, path.join(dir, "root"), services],
      {
        PATH: `${bin}:${callerPath}`,
        SKILL_SCENARIOS_POSTGRES_URL: url,
        SKILL_SCENARIOS_NATS_URL: nats,
      }
    );
    return {
      code: result.code,
      stderr: result.stderr,
      stdout: result.stdout,
      psqlRan: existsSync(log),
      written: readdirSync(services),
    };
  }

  test("refuses a URL the runs cannot use before psql runs or the URL is written", () => {
    const password = fixtureSecret("pw");
    const passphrase = fixtureSecret("phrase");
    const notLoopback =
      "must name 127.0.0.1, localhost or ::1: libpq reads a different host, and each run creates a database there";
    const holdsPassphrase = "holds an sslpassword parameter";
    for (const [url, refusal] of [
      [`postgres://u:${password}@db.example:5432/postgres`, notLoopback],
      [`postgres://localhost?x:${password}@evil.example:5432/postgres`, notLoopback],
      [
        `host=127.0.0.1 port=5432 user=u password=${password} dbname=postgres`,
        "is not a postgres:// or postgresql:// URL",
      ],
      [
        `postgres://u:${password}@127.0.0.1:5432/postgres?sslmode=require&sslpassword=${passphrase}`,
        holdsPassphrase,
      ],
      [
        `postgresql://u:${password}@localhost:5432/postgres?%73slpassword=${passphrase}&sslmode=require`,
        holdsPassphrase,
      ],
      [`postgres://u@127.0.0.1:5432/post@${password}`, "is a URL pg-url.sh refuses"],
      [
        `postgres://u:${password}@127.0.0.1:5432/postgres?service=fixture`,
        "must carry no service parameter",
      ],
      [
        `postgres://u:${password}@localhost:5432/postgres?application_name=x%0A`,
        "gives application_name a character that does not print",
      ],
    ] as const) {
      const result = up(url);
      expect({ url, code: result.code }).toEqual({ url, code: 1 });
      expect(result.stderr).toContain(`SKILL_SCENARIOS_POSTGRES_URL ${refusal}`);
      expect(result.psqlRan).toBe(false);
      expect(result.written).toEqual([]);
      expect(result.stderr).not.toContain(password);
      expect(result.stderr).not.toContain(passphrase);
    }
  });

  test("prints no part of a refused URL whose password holds a raw @", () => {
    const [head, tail] = [fixtureSecret("head"), fixtureSecret("tail")];
    const result = up(`postgres://user:${head}@${tail}@db.example/d`);
    expect({ code: result.code, psqlRan: result.psqlRan, written: result.written }).toEqual({
      code: 1,
      psqlRan: false,
      written: [],
    });
    expect(result.stderr).toContain("SKILL_SCENARIOS_POSTGRES_URL");
    for (const part of [head, tail, "user", "db.example"])
      expect(result.stderr).not.toContain(part);
  });

  test("refuses a NATS off this machine's loopback before psql runs or the URL is written", () => {
    for (const hostPort of [
      "db.example:4222",
      "[2001:db8::1]:4222",
      "localhost.example:4222",
      `${natsPassword}:4222`,
      ":4222",
    ]) {
      const nats = `${
        hostPort === ":4222"
          ? withPassword("x:4222").replace("x:4222", ":4222")
          : withPassword(hostPort)
      }/a/path?q=1#frag`;
      const { code, stderr, stdout, psqlRan, written } = up(
        "postgres://u:p@127.0.0.1:5432/postgres",
        nats
      );
      expect({ hostPort, code, psqlRan, written }).toEqual({
        hostPort,
        code: 1,
        psqlRan: false,
        written: [],
      });
      expect(stderr).toContain("SKILL_SCENARIOS_NATS_URL");
      const output = stdout + stderr;
      expect(output).not.toContain(natsUser);
      expect(output).not.toContain(natsPassword);
    }
  });

  test("refuses a NATS URL that names a list of servers before psql runs or the URL is written", () => {
    const withToken = (hostPort: string, token: string) => {
      const url = new URL(`nats://${hostPort}`);
      url.username = token;
      return url.href;
    };
    const firstToken = fixtureSecret("first");
    const secondToken = fixtureSecret("second");
    const nats = `${withToken("127.0.0.1:4222", firstToken)},${withToken("localhost:4223", secondToken).replace("nats://", "")}`;
    const { code, stderr, stdout, psqlRan, written } = up(
      "postgres://u:p@127.0.0.1:5432/postgres",
      nats
    );
    expect({ code, psqlRan, written }).toEqual({ code: 1, psqlRan: false, written: [] });
    expect(stderr).toContain("SKILL_SCENARIOS_NATS_URL");
    const output = stdout + stderr;
    expect(output).not.toContain(firstToken);
    expect(output).not.toContain(secondToken);
  });

  function provision(natsUrl: string, provisions = false) {
    const dir = freshDir("services-provision");
    const bin = path.join(dir, "bin");
    const services = path.join(dir, "services");
    mkdirSync(bin);
    mkdirSync(path.join(services, "logs"), { recursive: true });
    for (const name of credentialFiles) {
      writeFileSync(path.join(services, name), "an earlier batch's\n");
      chmodSync(path.join(services, name), 0o644);
    }
    mkdirSync(path.join(dir, "root", "packages", "envoy"), { recursive: true });
    const argv = path.join(dir, "argv.log");
    const ready = path.join(dir, "ready.log");
    const python = childSpawn({ ...RIG_STEP, part: "find the Python interpreter" }, [
      "python3",
      "-c",
      "import sys; print(sys.executable)",
    ])
      .stdout.toString()
      .trim();
    writeFileSync(
      path.join(bin, "python3"),
      `#!/bin/sh\nprintf '%s\\n' "$@" >>${JSON.stringify(argv)}\nexec ${JSON.stringify(python)} "$@"\n`,
      { mode: 0o755 }
    );
    writeFileSync(
      path.join(bin, "psql"),
      `#!/bin/sh\ncase "$*" in *max_connections*) echo 500 ;; *) echo 1 ;; esac\n`,
      { mode: 0o755 }
    );
    writeFileSync(
      path.join(bin, "go"),
      `#!/bin/sh\ncase "$1 $2" in\n` +
        `"run ./internal/dispatch/store/cmd/connections") echo 29 ;;\n` +
        `"build -o")\n` +
        (provisions
          ? `  printf '#!/bin/sh\\nprintf "%%s\\\\n" "$@" >>${argv}\\necho "provisioned 127.0.0.1:4222"\\n' >"$3"\n`
          : `  printf '#!/bin/sh\\nprintf "%%s\\\\n" "$@" >>${argv}\\necho "fixturebuckets: nats: no servers available for connection" >&2\\nexit 1\\n' >"$3"\n`) +
        `  chmod +x "$3" ;;\n` +
        `esac\n`,
      { mode: 0o755 }
    );
    const result = bash(
      `set -euo pipefail\n. "$1"\n. "$2"\n${fn("fail")}\n${fn("given_services")}\n` +
        `${fn("safe_url")}\n${fn("pg_sql")}\n${fn("nats_endpoint")}\n${fn("connections_needed")}\n` +
        `${fn("owner_only")}\n${fn("note")}\n${treeKeyFunctions}\n${fn("rig_program")}\n${fn("listener_up")}\n${fn("services_up")}\n` +
        `until_true() { echo "waiting for $2" >&2; shift 2; "$@" >/dev/null; }\n` +
        `nats_ready() { printf '%s\\n' "$*" >>${JSON.stringify(ready)}; }\n` +
        `start_listener() { echo "the listener started" >&2; envoy_port=1; }\n` +
        `root=$3\nS=$4\nservices_env=$S/env\nservices_postgres=$S/postgres-url\nservices_up`,
      [pgUrl, loopbackDsn, path.join(dir, "root"), services],
      {
        PATH: `${bin}:${callerPath}`,
        SKILL_SCENARIOS_POSTGRES_URL: "postgres://u:p@127.0.0.1:5432/postgres",
        SKILL_SCENARIOS_NATS_URL: natsUrl,
      }
    );
    const log = path.join(services, "logs", "fixturebuckets.log");
    const files: Record<string, { text: string; mode: number }> = {};
    const walk = (at: string) => {
      for (const entry of readdirSync(at, { withFileTypes: true })) {
        const full = path.join(at, entry.name);
        if (entry.isDirectory()) walk(full);
        else
          files[path.relative(services, full)] = {
            text: readFileSync(full, "utf8"),
            mode: statSync(full).mode & 0o777,
          };
      }
    };
    walk(services);
    return {
      ...result,
      log: existsSync(log) ? readFileSync(log, "utf8") : "",
      argv: existsSync(argv) ? readFileSync(argv, "utf8") : "",
      ready: existsSync(ready) ? readFileSync(ready, "utf8") : "",
      services,
      files,
    };
  }

  test("a failed provisioning of a given NATS names it without its user info", () => {
    const endpoint = "127.0.0.1:4222";
    const { code, stdout, stderr, log, services } = provision(withPassword(endpoint));
    expect({ code, stdout }).toEqual({ code: 1, stdout: "" });
    const failure = stderr.split("\n").find((line) => line.startsWith("skill-scenarios:")) ?? "";
    expect(failure).toContain(endpoint);
    expect(failure).toContain(path.join(services, "logs", "fixturebuckets.log"));
    expect(log).toContain("no servers available for connection");
    for (const output of [stderr, log]) {
      expect(output).not.toContain(natsUser);
      expect(output).not.toContain(natsPassword);
    }
  });

  test("the readiness probe is handed the host and port the loopback check passed", () => {
    const at = String.fromCharCode(64);
    const { code, ready } = provision(`nats://127.0.0.1:4222?x=${at}127.0.0.1:4999`, true);
    expect({ code, ready }).toEqual({ code: 0, ready: "127.0.0.1 4222\n" });
  });

  test("a given NATS's URL reaches no process's arguments", () => {
    const { code, argv } = provision(withPassword("127.0.0.1:4222"));
    const leaked = argv
      .split("\n")
      .filter((line) => line.includes(natsPassword))
      .map((line) => line.replaceAll(natsPassword, "<password>"));
    expect({ code, ran: argv.length > 0, leaked }).toEqual({ code: 1, ran: true, leaked: [] });
  });

  test("no message, note or file but the services file names a given NATS's user info", () => {
    const token = fixtureSecret("tok");
    const url = new URL("nats://127.0.0.1:4222");
    url.username = token;
    const seen: Record<string, string[]> = {};
    for (const [shape, nats] of [
      ["an upper-case scheme", `NATS${url.href.slice(4)}`],
      ["no scheme", url.href.slice("nats://".length)],
    ] as const) {
      for (const provisions of [false, true]) {
        const run = provision(nats, provisions);
        const where = `${shape}, ${provisions ? "provisioned" : "a failed provisioning"}`;
        const written = provisions ? credentialFiles : ["postgres-url"];
        seen[where] = [
          ...(run.stdout.includes(token) ? ["stdout"] : []),
          ...(run.stderr.includes(token) ? ["stderr"] : []),
          ...Object.entries(run.files)
            .filter(([name, file]) => file.text.includes(token) && name !== "env")
            .map(([name]) => name),
          ...written
            .filter((name) => ((run.files[name]?.mode ?? 0o777) & 0o077) !== 0)
            .map((name) => `${name} readable by others`),
          ...(run.code === (provisions ? 0 : 1) ? [] : [`exit ${run.code}`]),
        ];
      }
    }
    expect(seen).toEqual({
      "an upper-case scheme, a failed provisioning": [],
      "an upper-case scheme, provisioned": [],
      "no scheme, a failed provisioning": [],
      "no scheme, provisioned": [],
    });
  });
});

test("psql_env gives psql a Postgres URL without its password in arguments", () => {
  const dir = freshDir("psql-env");
  const bin = path.join(dir, "bin");
  const argv = path.join(dir, "argv.log");
  const password = fixtureSecret("postgres");
  mkdirSync(bin);
  writeFileSync(
    path.join(bin, "psql"),
    `#!/bin/sh\nprintf '%s\\n' "$@" >${JSON.stringify(argv)}\n`,
    {
      mode: 0o755,
    }
  );
  const result = bash(
    `set -euo pipefail\n. "$1"\npsql_env SKILL_SCENARIOS_POSTGRES_URL -X -q -c 'select 1'`,
    [path.join(root, "scripts/e2e/lib/loopback-dsn.sh")],
    {
      PATH: `${bin}:${callerPath}`,
      SKILL_SCENARIOS_POSTGRES_URL: `postgres://user:${password}@127.0.0.1:5432/postgres`,
    }
  );
  const leaked = readFileSync(argv, "utf8")
    .split("\n")
    .filter((line) => line.includes(password))
    .map((line) => line.replaceAll(password, "<password>"));
  expect({ code: result.code, ran: existsSync(argv), leaked }).toEqual({
    code: 0,
    ran: true,
    leaked: [],
  });
});

function standInCgroupRmdir(bin: string, parent: string) {
  writeFileSync(
    path.join(bin, "rmdir"),
    `#!/bin/bash
group=\${!#}
case $group in
  ${JSON.stringify(parent)}/*)
    if /usr/bin/grep -Fxq 'populated 1' "$group/cgroup.events" 2>/dev/null; then exit 1; fi
    /usr/bin/rm -rf -- "$group"/{cgroup.procs,cgroup.events,cgroup.kill,memory.max,memory.swap.max,memory.oom.group} || exit
    ;;
esac
exec /usr/bin/rmdir "$@"
`,
    { mode: 0o755 }
  );
}

describe("judge-omp without Docker", () => {
  test("the Bubblewrap bound runs the client with stderr closed", () => {
    const call = `${fn("bounded_call")}
bounded_call 5 bash -c 'printf "client ran\\n"; printf "diagnostic\\n" >&2; exit 7'`;
    expect(bash(call)).toEqual({ code: 7, stdout: "client ran\n", stderr: "diagnostic\n" });
    expect(bash(`${call} 2>&-`)).toEqual({ code: 7, stdout: "client ran\n", stderr: "" });
  });

  function judgeHost(
    withBwrap: boolean,
    memory?: string,
    stage?: (dirs: { bin: string; rigWork: string; parent: string }) => Record<string, string>,
    action: "judge-omp" | "judge-image" = "judge-omp"
  ) {
    const rigWork = freshDir("judge-no-docker");
    const bin = freshDir("judge-path");
    const parent = freshDir("judge-cgroup");
    const home = freshDir("judge-private-home");
    const dir = path.join(rigWork, "judging/run/ask");
    const agent = path.join(rigWork, "judge-profiles/ste/home/.omp/profiles/judge-ste/agent");
    const made = path.join(rigWork, "mktemp.log");
    const key = keyFile(0o600);
    const ompBin = path.join(rigWork, "install/bin");
    const omp = path.join(ompBin, "omp");
    const read = (name: string) => readFileSync(path.join(dir, name), "utf8");
    mkdirSync(dir, { recursive: true });
    mkdirSync(ompBin, { recursive: true });
    writeFileSync(path.join(dir, "prompt.txt"), "Answer this ask.\n");
    for (const tool of [
      "basename",
      "bash",
      "cat",
      "chmod",
      "cp",
      "cut",
      "dirname",
      "env",
      "install",
      "find",
      "flock",
      "git",
      "grep",
      "head",
      "jq",
      "mkdir",
      "readlink",
      "realpath",
      "rm",
      "sed",
      "sha256sum",
      "sleep",
      "sort",
      "timeout",
      "touch",
      "tr",
      "xargs",
    ]) {
      const executable = Bun.which(tool, { PATH: "/usr/bin:/bin" }) ?? Bun.which(tool);
      if (executable === null) throw new Error(`judge fixture needs ${tool}`);
      symlinkSync(executable, path.join(bin, tool));
    }
    symlinkSync(process.execPath, path.join(bin, "bun"));
    writeFileSync(
      path.join(bin, "mktemp"),
      `#!/bin/bash\nset -eu\ndir=$(/usr/bin/mktemp "$@")\nprintf '%s\\n' "$dir" >>${JSON.stringify(made)}\nprintf '%s\\n' "$dir"\n`,
      { mode: 0o755 }
    );
    standInCgroupRmdir(bin, parent);
    writeFileSync(path.join(bin, "jj"), "#!/bin/sh\nprintf '%040d parents=%040d\\n' 1 2\n", {
      mode: 0o755,
    });
    writeFileSync(path.join(bin, "id"), "#!/bin/sh\necho 0\n", { mode: 0o755 });
    writeFileSync(
      path.join(bin, "stat"),
      '#!/bin/sh\nif [ "$1" = -f ]; then echo cgroup2fs; else exec /usr/bin/stat "$@"; fi\n',
      { mode: 0o755 }
    );
    if (memory !== undefined) writeFileSync(path.join(parent, "cgroup.subtree_control"), memory);
    writeFileSync(
      omp,
      `#!/bin/bash
a=$HOME/.omp/profiles/$OMP_PROFILE/agent
[ -f "$a/config.yml" ] && [ -f "$a/skills/asd-ste100/SKILL.md" ] || exit 98
grep -q '!exec /bin/sh /opt/key/anthropic-key"' "$a/models.yml" || exit 99
printf '%s\\n' "$@" >answer.json
env >>answer.json
echo judged
exit 3
`,
      { mode: 0o755 }
    );
    const digest = /^ARG OMP_SHA256=([0-9a-f]{64})$/m.exec(
      readFileSync(path.join(root, "packages/daemon/docker/worker.Dockerfile"), "utf8")
    )?.[1];
    if (digest === undefined) throw new Error("the judge's checkout must pin OMP_SHA256");
    mkdirSync(path.join(rigWork, "pinned-omp"));
    writeFileSync(path.join(rigWork, "pinned-omp", digest), `${sha256(omp)}\n`);
    if (withBwrap) {
      writeFileSync(
        path.join(bin, "bwrap"),
        `#!/bin/bash
set -eu
cd ${JSON.stringify(dir)}
tr '\\0' '\\n' </proc/$$/environ >bwrap-env
printf '%s\\n' "$$" >bwrap-pid
groups=(${JSON.stringify(parent)}/judge-*)
cp -r -- "\${groups[0]}" control
: >"\${groups[0]}/cgroup.procs"
# Read the options as Bubblewrap does: argv up to --, each --args N from descriptor N where it stands.
options=()
while [ $# -gt 0 ] && [ "$1" != -- ]; do
  if [ "$1" = --args ]; then
    mapfile -d '' -t listed <&"$2"
    options+=("\${listed[@]}")
    shift 2
  else
    options+=("$1")
    shift
  fi
done
if [ "\${1:-}" != -- ]; then echo 'bwrap stand-in: no -- before the command' >&2; exit 2; fi
shift
printf '%s\\n' "\${options[@]}" >view
printf '%s\\n' "$@" >sandbox-command
argv=("$@")
for at in "\${!argv[@]}"; do
  case \${argv[at]} in
    HOME=/home/judge) argv[at]=HOME=${JSON.stringify(home)} ;;
    /opt/omp/omp) argv[at]=${JSON.stringify(omp)} ;;
    *'/opt/profile/config.yml'*)
      profile=${JSON.stringify(agent)}
      keys=$(grep -B1 -x /opt/key view | head -n 1)
      stat -c %a "$keys" >key-mode
      script=\${argv[at]//\\/opt\\/profile/$profile}
      argv[at]=\${script//\\/opt\\/key/$keys} ;;
  esac
done
exec "\${argv[@]}"
`,
        { mode: 0o755 }
      );
    }
    const env = stage?.({ bin, rigWork, parent });
    const result = childSpawn(
      { ...JUDGE_OMP, part: `rig.sh ${action} without Docker` },
      [
        "bash",
        path.join(import.meta.dir, "rig.sh"),
        action,
        ...(action === "judge-omp" ? ["ste", dir, "answer.json"] : []),
      ],
      {
        PATH: bin,
        HOST_ONLY: "not for the judge",
        SKILL_SCENARIOS_WORK: rigWork,
        SKILL_SCENARIOS_OMP: omp,
        SKILL_SCENARIOS_MEMORY_MAX: "1G",
        SKILL_SCENARIOS_JUDGE_ENV: "JUDGE_FIXTURE=one OTHER_JUDGE_FIXTURE=two",
        SKILL_SCENARIOS_TIMEOUT: "5",
        LEGION_E2E_MODEL_ROUTE: "key-file",
        LEGION_E2E_ANTHROPIC_KEY_FILE: key,
        ...(memory === undefined ? {} : { SKILL_SCENARIOS_CGROUP: parent }),
        ...env,
      }
    );
    const keys = existsSync(made)
      ? readFileSync(made, "utf8")
          .split("\n")
          .filter((name) => name.startsWith("/dev/shm/skill-scenarios-judge."))
      : [];
    return { ...result, read, dir, parent, rigWork, agent, keys, key, ompBin };
  }

  test("an invalid Docker-only timeout does not prevent automatic Bubblewrap fallback", () => {
    const { exitCode, stderr, read } = judgeHost(true, "memory\n", ({ bin }) => {
      const python = hostTool("python3");
      if (!python) throw new Error("this judge control needs Python on PATH");
      symlinkSync(python, path.join(bin, "python3"));
      return { SKILL_SCENARIOS_DOCKER_TIMEOUT: "unused" };
    });
    expect({ exitCode, stderr: stderr.toString() }).toEqual({ exitCode: 3, stderr: "" });
    expect(read("out.txt")).toBe("judged\nexit=3\n");
  });

  test.each([0, 3])("the judge removes its staged refusals after status %s", (status) => {
    const { exitCode, read, rigWork } = judgeHost(true, "memory\n", ({ rigWork }) => {
      const omp = path.join(rigWork, "install/bin/omp");
      writeFileSync(omp, `#!/bin/sh\nexit ${status}\n`, { mode: 0o755 });
      return { SKILL_SCENARIOS_JUDGE_OMP: omp };
    });
    expect(exitCode).toBe(status);
    expect(read("out.txt")).toBe(`exit=${status}\n`);
    expect(readdirSync(rigWork).filter((name) => name.startsWith("judge-docker."))).toEqual([]);
  });
  test("judge-image diagnoses a missing Docker client rather than running the refusal program", () => {
    const { exitCode, stderr } = judgeHost(false, undefined, undefined, "judge-image");
    expect(exitCode).toBe(1);
    expect(stderr.toString()).toContain("judge-image: docker is not on PATH");
  });

  test("the Bubblewrap judge mounts its Docker refusal last", () => {
    const { exitCode, stderr, read, rigWork } = judgeHost(true, "memory\n");
    expect({ exitCode, stderr: stderr.toString() }).toEqual({ exitCode: 3, stderr: "" });
    const guard = "/opt/rig/docker-path";
    const mount = mountsOf(read("view").trimEnd().split("\n")).find(({ dest }) => dest === guard);
    expect(mount?.mode).toBe("--ro-bind");
    if (!mount?.source) throw Error("the judge received no Docker refusal source");
    expect(path.dirname(mount.source)).toBe(rigWork);
    expect(path.basename(mount.source)).toStartWith("judge-docker.");
    expectRefusalVisible(read("view"), guard);
    expect(existsSync(mount.source)).toBe(false);
  });

  test("the Bubblewrap judge looks up Docker on its guarded search path", () => {
    const { exitCode, stderr, read } = judgeHost(true, "memory\n", () => ({
      SKILL_SCENARIOS_JUDGE_ENV: "PATH=/usr/bin:/bin",
    }));
    expect({ exitCode, stderr: stderr.toString() }).toEqual({ exitCode: 3, stderr: "" });
    expect(
      read("sandbox-command")
        .split("\n")
        .filter((line) => line.startsWith("PATH="))
        .at(-1)
    ).toBe("PATH=/opt/rig/docker-path:/usr/bin:/bin");
    expect(read("answer.json")).toContain("PATH=/opt/rig/docker-path:/usr/bin:/bin\n");
  });
  test("a delegated cgroup caps a judge whose view holds only its inputs, profile and key", () => {
    const { exitCode, stderr, read, parent, dir, agent, keys, key, ompBin, rigWork } = judgeHost(
      true,
      "memory pids\n"
    );
    expect({ exitCode, stderr: stderr.toString() }).toEqual({ exitCode: 3, stderr: "" });
    expect(read("out.txt")).toBe("judged\nexit=3\n");
    expect(read("bwrap-env")).toBe("");
    expect(read("bwrap-pid")).toMatch(/^[1-9]\d*\n$/);
    expect(read("control/cgroup.procs")).toBe(read("bwrap-pid"));
    expect(read("control/memory.max")).toBe("4G\n");
    expect(read("control/memory.swap.max")).toBe("0\n");
    expect(read("control/memory.oom.group")).toBe("1\n");
    expect(readdirSync(parent)).toEqual(["cgroup.subtree_control"]);
    expect(keys).toEqual([expect.stringMatching(/^\/dev\/shm\/skill-scenarios-judge\.\w+$/)]);
    expect(read("key-mode")).toBe("700\n");
    expect(existsSync(keys[0])).toBe(false);

    const view = read("view");
    expect(view).toMatch(/^--unshare-user\n--unshare-pid\n--die-with-parent$/m);
    expect(view).toMatch(/^--tmpfs\n\/tmp$/m);
    expect(view).toMatch(/^--tmpfs\n\/home\/judge$/m);
    const { binds } = viewOf(view);
    expect(binds.filter(({ mode, source }) => /^--dev-bind/.test(mode) || source === "/")).toEqual(
      []
    );
    const system = systemMountSources();
    const own = binds.filter(({ mode, source, dest }) => {
      if (
        dest === "/opt/rig/docker-path" &&
        mode === "--ro-bind" &&
        path.dirname(source) === rigWork &&
        path.basename(source).startsWith("judge-docker.")
      )
        return false;
      const index = system.indexOf(source);
      if (!/^--ro-bind$/.test(mode) || source !== dest || index < 0) return true;
      system.splice(index, 1);
      return false;
    });
    const ro = (source: string, dest = source) => ({ mode: /--ro-bind/.source, source, dest });
    expect(own).toEqual([
      ro(dir),
      { mode: /--bind/.source, source: `${dir}/sessions`, dest: `${dir}/sessions` },
      { mode: /--bind/.source, source: `${dir}/answer.json`, dest: `${dir}/answer.json` },
      ro(ompBin, "/opt/omp"),
      ro(agent, "/opt/profile"),
      ro(keys[0], "/opt/key"),
      ro(key),
    ]);

    const command = read("sandbox-command");
    expect(command).toContain("\nHOME=/home/judge\n");
    expect(command).toContain("\n5\n/opt/omp/omp\n-p\nAnswer this ask.\n");
    const answer = read("answer.json");
    expect(answer.split("\n")).toEqual(
      expect.arrayContaining([
        "USER=judge",
        "TERM=xterm-256color",
        "TMPDIR=/tmp",
        "OMP_PROFILE=judge-ste",
        "PI_NOTIFICATIONS=off",
        "PI_NO_TITLE=1",
        "ENVOY_URL=http://127.0.0.1:1",
        "JUDGE_FIXTURE=one",
        "OTHER_JUDGE_FIXTURE=two",
      ])
    );
    expect(answer).not.toContain("HOST_ONLY=");
  });

  // If this test fails because it is brittle, delete it.
  test("the judge's inner timeout sends TERM to omp before the bwrap hard limit", () => {
    const { exitCode, stderr, read, keys } = judgeHost(true, "memory\n", ({ rigWork }) => {
      const omp = path.join(rigWork, "install/bin/omp");
      writeFileSync(omp, "#!/bin/bash\ntrap 'echo received TERM; exit 0' TERM\n/bin/sleep 600\n", {
        mode: 0o755,
      });
      return { SKILL_SCENARIOS_JUDGE_OMP: omp, SKILL_SCENARIOS_TIMEOUT: "1" };
    });
    expect({ exitCode, stderr: stderr.toString() }).toEqual({ exitCode: 124, stderr: "" });
    expect(keys.map((dir) => existsSync(dir))).toEqual([false]);
    expect(read("out.txt")).toEndWith("received TERM\nexit=124\n");
  });

  // If this test fails because it is brittle, delete it.
  test("the judge's hard deadline KILLs a bwrap call that ignores TERM", () => {
    const { exitCode, stderr, read } = judgeHost(true, "memory\n", ({ bin, parent }) => {
      writeFileSync(
        path.join(bin, "bwrap"),
        `#!/bin/bash\ntrap '' TERM\nfor group in "${parent}"/judge-*; do : >"$group/cgroup.procs"; done\necho started\nexec /bin/sleep 60\n`
      );
      return {
        SKILL_SCENARIOS_DOCKER_TIMEOUT: "unused",
        SKILL_SCENARIOS_TIMEOUT: "1",
        SKILL_SCENARIOS_JUDGE_GRACE: "4",
      };
    });
    expect(exitCode).toBe(1);
    expect(stderr.toString()).toBe(
      "skill-scenarios: judge-omp: bwrap did not end within its bound of 5 s (SKILL_SCENARIOS_TIMEOUT plus 4 s)\n"
    );
    expect(read("out.txt")).toBe("started\nexit=137\n");
  });

  test("a judge refuses a bind that holds a label checkout", () => {
    const { exitCode, stderr, dir, rigWork } = judgeHost(true, "memory\n", ({ rigWork }) => {
      const label = path.join(rigWork, "maps/profiles/label");
      mkdirSync(label, { recursive: true });
      writeFileSync(path.join(label, "checkout"), `${rigWork}/install/bin/checkout\n`);
      return {};
    });
    expect(exitCode).toBe(1);
    expect(stderr.toString()).toContain(
      `label checkout ${rigWork}/install/bin/checkout is under ${rigWork}/install/bin, which the judge's view binds`
    );
    expect(existsSync(path.join(dir, "bwrap-pid"))).toBe(false);
  });

  test("the judge refuses system mounts that contain the rig work or lie inside it", () => {
    const work = freshDir("judge-work");
    const check = (source: string) =>
      bash(
        `${defs("fail", "judge_check_system_view")}\nwork=$1 bound=("$2")\njudge_check_system_view`,
        [work, source]
      );
    for (const [source, message] of [
      ["/", `/ holds the rig's work directory ${work}`],
      [work, `${work} holds the rig's work directory ${work}`],
      [`${work}/runs`, `${work}/runs is under the rig's work directory ${work}`],
      [`${work}/runs/run/sessions`, `is under the rig's work directory ${work}`],
      [`${work}/runs/another`, `is under the rig's work directory ${work}`],
    ] as const) {
      const result = check(source);
      expect(result.code).toBe(1);
      expect(result.stderr).toContain(message);
    }
    expect(check(`${work}-sibling`).code).toBe(0);
  });

  test("the judge records a failed cgroup join without starting bubblewrap", () => {
    const { exitCode, stderr, read, dir, parent } = judgeHost(
      true,
      "memory\n",
      ({ bin, parent }) => {
        const mkdir = path.join(bin, "mkdir");
        rmSync(mkdir);
        writeFileSync(
          mkdir,
          `#!/bin/bash\n/usr/bin/mkdir "$@" || exit\ncase \${!#} in "${parent}"/judge-*) /usr/bin/mkdir "\${!#}/cgroup.procs";; esac\n`,
          { mode: 0o755 }
        );
        return {};
      }
    );
    expect(exitCode).toBe(1);
    expect(read("out.txt")).toMatch(
      new RegExp(`cannot join cgroup ${parent}/judge-\\d+\nexit=1\n$`)
    );
    expect(stderr.toString()).toBe("");
    expect(existsSync(path.join(dir, "bwrap-pid"))).toBe(false);
    expect(readdirSync(parent)).toEqual(["cgroup.subtree_control"]);
  });

  test.each([
    [false, "memory\n", ["Docker daemon", "bwrap"]],
    [true, undefined, ["systemd-run"]],
    [true, "pids\n", ["memory", "cgroup.subtree_control"]],
  ] as const)(
    "refuses before starting a judge (%s, %s)",
    (withBwrap, memory, missing) => {
      useRowGuard(300_000);
      const { exitCode, stderr, dir, keys, rigWork, parent } = judgeHost(withBwrap, memory);
      expect(exitCode).toBe(1);
      for (const name of missing) expect(stderr.toString()).toContain(name);
      expect(readdirSync(dir)).toEqual(["prompt.txt"]);
      expect(keys).toEqual([]);
      expect(existsSync(path.join(rigWork, "judge-profiles"))).toBe(false);
      expect(readdirSync(parent)).toEqual(memory === undefined ? [] : ["cgroup.subtree_control"]);
    },
    300_000
  );
});

describe("launch", () => {
  type Dirs = { run: string; profile: string; bin: string; tools: string };
  function launchRun(
    args: string,
    env: Record<string, string> = {},
    before?: (dirs: Dirs) => void,
    network = false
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
    const checkout = freshDir("launch-checkout");
    writeFileSync(path.join(profile, "checkout"), `${checkout}\n`);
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
    writeFileSync(
      path.join(run, "pane.env"),
      `PATH=${panePath}\nMISE_DATA_DIR=${data}\nPWD=${run}/cwd\n`
    );
    writeFileSync(path.join(run, "out.txt"), "the first turn\nexit=0\n");
    mkdirSync(path.join(bin, "pin", "bin"), { recursive: true });
    writeFileSync(
      path.join(bin, "pin", "bin", "omp"),
      `#!/bin/sh\nprintf '%s\\0' "$0" "$@" >"${run}/pane-argv"\nif [ -f "${run}/mise-path-prefix" ]; then
  printf '%s\\n' "$PATH" >"${run}/pane-path"
fi\nprintf '%s\\n' 'the first turn'\n`,
      { mode: 0o755 }
    );
    writeFileSync(
      path.join(bin, "mise"),
      `#!/bin/sh\nif [ "$1" = where ]; then echo "${bin}/pin"; exit 0; fi\nshift 3\nif [ -f "${run}/mise-path-prefix" ]; then
  export PATH="$(cat "${run}/mise-path-prefix"):$PATH"
fi\nexec "$@"\n`,
      { mode: 0o755 }
    );
    writeFileSync(path.join(bin, "bun-real"), "", { mode: 0o755 });
    writeFileSync(path.join(bin, "systemctl"), SYSTEMCTL_USER_MANAGER, { mode: 0o755 });
    writeFileSync(path.join(bin, "id"), "#!/bin/sh\necho 1000\n", { mode: 0o755 });
    writeFileSync(
      path.join(bin, "systemd-run"),
      `#!/bin/bash\nscope=()\nwhile [ "$1" != -- ]; do scope+=("$1"); shift; done\nshift\necho "\${scope[*]}" >"${run}/scope"\nexec "$@"\n`,
      { mode: 0o755 }
    );
    // The stand-in reads its options as Bubblewrap does: argv up to `--`, each `--args N` read
    // from descriptor N where it stands. `view` keeps descriptor 3 alone; `bwrap-options` holds
    // every option in Bubblewrap's order. A call it cannot read leaves `bwrap-refused` and exits 2.
    writeFileSync(
      path.join(bin, "bwrap"),
      [
        "#!/bin/bash",
        `tr '\\0' '\\n' </proc/$$/environ >"${run}/bwrap-env"`,
        `readlink /proc/$$/fd/1 >"${run}/bwrap-out-fd"`,
        `if [ -f "${run}/before-view" ]; then source "${run}/before-view"; fi`,
        `refuse() { printf '%s\\n' "$*" >"${run}/bwrap-refused"; exit 2; }`,
        "options=()",
        'while [ $# -gt 0 ] && [ "$1" != -- ]; do',
        '  if [ "$1" = --args ]; then',
        '    [ $# -ge 2 ] || refuse "--args names no descriptor"',
        '    mapfile -d "" -t listed <&"$2" || refuse "descriptor $2 could not be read"',
        `    if [ "$2" = 3 ]; then printf '%s\\n' "\${listed[@]}" >"${run}/view"; fi`,
        '    options+=("${listed[@]}")',
        "    shift 2",
        "  else",
        '    options+=("$1")',
        "    shift",
        "  fi",
        "done",
        '[ "${1:-}" = -- ] || refuse "no -- before the command"',
        "shift",
        `printf '%s\\n' "\${options[@]}" >"${run}/bwrap-options"`,
        "vars=()",
        "for ((at = 0; at < ${#options[@]}; at++)); do",
        '  [ "${options[at]}" = --setenv ] || continue',
        '  ((at + 2 < ${#options[@]})) || refuse "--setenv without its name and value"',
        '  vars+=("${options[at + 1]}=${options[at + 2]}")',
        `  printf '%s=%s\\n' "\${options[at + 1]}" "\${options[at + 2]}" >>"${run}/pane-vars"`,
        "  at=$((at + 2))",
        "done",
        `exec /usr/bin/env -i "\${vars[@]}" "$@"`,
        "",
      ].join("\n"),
      { mode: 0o755 }
    );
    before?.({ run, profile, bin, tools });
    const standIns = `
command_service() {
  mkdir -p "$commands" "$evidence/logs"
  touch "$commands/gh" "$commands/bun"
  printf 'listening on 127.0.0.1:1\\n' >"$evidence/logs/command.log"
}
${network ? "" : "launch_network() { :; }"}
tmux() { case $1 in new-session) printf '%s\\n' "$4" >"$R/session"; (read -r _ <"$R/pane-gate" && "\${@:9}") & ;; esac; }
open_gate() { if [ -p "$R/pane-gate" ]; then echo looked >"$R/pane-gate"; rm -f "$R/pane-gate"; fi; }
sleep() { open_gate; command sleep 0.05; }`;
    const functions = [
      "fail",
      "pinned_omp",
      "pinned_omp_sha256",
      "rig_omp",
      "view_bind",
      "docker_refusal_view",
      "system_view",
      "pid_view",
      "view_tool",
      "provider_key_file",
      "key_command_file",
      "fresh_gateway_key",
      "agent_view",
      "view_check_checkouts",
      "cgroup2",
      "memory_cap_refuse",
      "memory_cap",
      "memory_cap_remove",
      "launch_network",
      "launch",
    ];
    const launcher = freshDir("launch-functions");
    const extracted = path.join(launcher, "rig.sh");
    writeFileSync(extracted, defs(...functions));
    cpSync(path.join(import.meta.dir, "launch-pane.sh"), path.join(launcher, "launch-pane.sh"));
    cpSync(
      path.join(import.meta.dir, "launch-network.py"),
      path.join(launcher, "launch-network.py")
    );
    const result = bash(
      `. ${JSON.stringify(extracted)}\n${standIns}\n${bunBinLine(network ? process.execPath : path.join(bin, "bun-real"))}\nhere=${JSON.stringify(launcher)} R=$1 P=$2 work=$3 maps=$3/maps tag=t pin=$4 pin_sha256=$5 profile=skills evidence=$1\nmkfifo "$R/pane-gate"\nlaunch${args} || exit $?\ncp "$R/out.txt" "$R/seen"\nopen_gate`,
      [run, profile, work, "omp@pin", "5".repeat(64)],
      { PATH: `${bin}:${callerPath}`, ...env }
    );
    const read = (name: string) => readFileSync(path.join(run, name), "utf8");
    return { ...result, run, bin, read, work, profile, checkout, tools, data };
  }

  const systemSources = new Set(systemMountSources());
  if (existsSync("/etc/resolv.conf")) systemSources.add(realpathSync("/etc/resolv.conf"));

  const realBwrap = process.env.TEST_SRCDIR
    ? process.env.LEGION_TEST_BWRAP &&
      path.join(process.env.TEST_SRCDIR, process.env.LEGION_TEST_BWRAP)
    : hostTool("bwrap");

  test.skipIf(!realBwrap && process.env.TEST_SRCDIR !== undefined)(
    "launch reaches the configured model host and its own Dispatch, and refuses other destinations",
    async () => {
      if (!realBwrap || !existsSync("/usr/bin/python3"))
        throw new Error("The launch network test needs Bubblewrap and system Python 3");
      useRowGuard(5_000);
      const server = Bun.spawn(
        [
          process.execPath,
          "-e",
          `const routes = [
            ["127.0.0.2", "model"],
            ["127.0.0.1", "dispatch"],
            ["127.0.0.3", "other-host"],
            ["127.0.0.1", "other-run"],
            ["127.0.0.1", "nats"],
            ["127.0.0.1", "envoy"],
          ].map(([hostname, text]) =>
            Bun.serve({ hostname, port: 0, fetch: () => new Response(text) }).url.href);
          console.log(JSON.stringify(routes));`,
        ],
        { stdout: "pipe", stderr: "inherit" }
      );
      const lines = server.stdout.pipeThrough(new TextDecoderStream());
      const reader = lines.getReader();
      try {
        let ready = "";
        while (!ready.includes("\n")) {
          const { done, value } = await reader.read();
          if (done) throw new Error("The destination fixtures did not start");
          ready += value;
        }
        const routes: string[] = JSON.parse(ready.trim());
        expect(await Promise.all(routes.map(async (url) => (await fetch(url)).text()))).toEqual([
          "model",
          "dispatch",
          "other-host",
          "other-run",
          "nats",
          "envoy",
        ]);
        const { code, stdout, stderr, read } = launchRun(
          "",
          {},
          ({ run, profile, bin }) => {
            const model = { providers: { rig: { baseUrl: routes[0] } } };
            const relative = "home/.omp/profiles/skills/agent/models.yml";
            mkdirSync(path.dirname(path.join(profile, relative)), { recursive: true });
            writeFileSync(path.join(profile, relative), JSON.stringify(model));
            writeFileSync(path.join(run, relative), JSON.stringify(model));
            appendFileSync(
              path.join(run, "pane.env"),
              `DISPATCH_URL=${routes[1]}\nENVOY_NATS_URL=${new URL(routes[4]).host}\nENVOY_URL=${routes[5]}\n`
            );
            rmSync(path.join(bin, "bwrap"));
            symlinkSync(realBwrap, path.join(bin, "bwrap"));
            writeFileSync(
              path.join(bin, "mise"),
              `#!/bin/sh\nif [ "$1" = where ]; then echo "${bin}/pin"; exit 0; fi\nshift 3\nexec "$@"\n`,
              { mode: 0o755 }
            );
            writeFileSync(
              path.join(bin, "pin", "bin", "omp"),
              `#!/usr/bin/python3\nimport json, os, socket, urllib.request\nroutes = ${JSON.stringify(routes)}
routes[1] = os.environ["DISPATCH_URL"]
routes[4] = "http://" + os.environ["ENVOY_NATS_URL"]
routes[5] = os.environ["ENVOY_URL"]
results = []
for url in routes:
    try:
        with urllib.request.urlopen(url, timeout=3) as response:
            results.append(response.read().decode())
    except OSError:
        results.append("refused")
with socket.socket(socket.AF_UNIX) as resolver:
    try:
        resolver.connect("/run/systemd/resolve/io.systemd.Resolve")
    except OSError:
        resolver_visible = False
    else:
        resolver_visible = True
print(json.dumps({"namespace": os.readlink("/proc/self/ns/net"), "results": results,
                  "resolverVisible": resolver_visible}))\n`,
              { mode: 0o755 }
            );
          },
          true
        );
        expect({ code, stdout, stderr }).toEqual({ code: 0, stdout: "", stderr: "" });
        const output = read("seen");
        expect(output.split("\n").at(-2)).toBe("exit=0");
        const { namespace, results, resolverVisible } = JSON.parse(output.split("\n")[0]);
        const hostNamespace = readlinkSync("/proc/self/ns/net");
        expect(namespace).toMatch(/^net:\[\d+\]$/);
        expect(namespace).not.toBe(hostNamespace);
        expect(results).toEqual(["model", "dispatch", "refused", "refused", "nats", "envoy"]);
        expect(resolverVisible).toBe(false);
        console.log(`Host network namespace ${hostNamespace}`);
        console.log(`Agent network namespace ${namespace}`);
        console.log("Model stand-in answered");
        console.log("Own Dispatch answered");
        console.log("Own Envoy answered");
        console.log("Other run port refused");
        console.log("Outside host refused (127.0.0.3 fixture)");
      } finally {
        reader.releaseLock();
        server.kill();
        await server.exited;
      }
    }
  );

  test("launch mounts the refusal read-only without giving the pane the checkout", () => {
    const checkout = freshDir("pane-checkout");
    const guard = path.join(checkout, "scripts/e2e/lib/docker-path");
    mkdirSync(guard, { recursive: true });
    for (const name of ["docker", "docker-compose"])
      writeFileSync(path.join(guard, name), "#!/bin/sh\nexit 126\n", { mode: 0o755 });
    const { code, read, run, work, bin, stdout, stderr } = launchRun(
      "",
      { LEGION_E2E_DOCKER_GUARD: guard },
      ({ run, bin, profile }) => {
        writeFileSync(path.join(bin, "docker"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
        writeFileSync(path.join(run, "mise-path-prefix"), `${bin}\n`);
        writeFileSync(path.join(profile, "checkout"), `${checkout}\n`);
      }
    );
    if (code !== 0) throw Error(`pane did not reach Bubblewrap: ${stdout}\n${stderr}`);
    // A refusal of the stand-in would end the pane before its command: name it, never pass it.
    expect({
      refused: existsSync(path.join(run, "bwrap-refused")) ? read("bwrap-refused") : null,
      ended: read("seen").endsWith("\nexit=0\n"),
    }).toEqual({ refused: null, ended: true });
    const panePath = read("pane-vars")
      .split("\n")
      .find((line) => line.startsWith("PATH="));
    if (!panePath) throw Error("the launcher passed no PATH to Bubblewrap");
    const sandboxGuard = "/opt/rig/docker-path";
    expect(panePath).toStartWith(`PATH=${sandboxGuard}:`);
    // mise x puts its own directories first, here one with a docker: the refusal goes back ahead.
    expect(read("pane-path")).toStartWith(`${sandboxGuard}:${bin}:`);
    const staged = path.join(work, "commands", path.basename(run), "docker-path");
    const binds = viewOf(read("view")).binds;
    const mounts = binds.filter(({ dest }) => dest === sandboxGuard);
    expect(mounts).toEqual([{ mode: "--ro-bind", source: staged, dest: sandboxGuard }]);
    expect(readdirSync(staged).sort()).toEqual(["docker", "docker-compose"]);
    expect(existsSync(path.join(run, "docker-path"))).toBe(false);
    // visible-world.ts reports a checkout's path wherever the pane can read it.
    for (const file of ["pane-vars", "pane-argv", "pane-path", "bwrap-options"])
      expect({ file, named: read(file).includes(checkout) }).toEqual({ file, named: false });
    // Replay the generated mount list in order, including the pane's /tmp.
    // This lookup needs no new PID namespace or /proc mount.
    if (process.env.LEGION_TEST_PANE_NAMESPACE === "1") {
      const bwrap = hostTool("bwrap");
      const docker = hostTool("docker");
      if (!bwrap || !docker) throw Error("need Bubblewrap and a Docker client");
      const clientMount = docker.startsWith("/usr/")
        ? []
        : ["--ro-bind", path.dirname(docker), "/opt/test-docker"];
      const fallback = clientMount.length ? "/opt/test-docker/docker" : docker;
      const args = read("view").trimEnd().split("\n");
      const proc = args.indexOf("--proc");
      expect(args.slice(proc, proc + 2)).toEqual(["--proc", "/proc"]);
      args.splice(proc, 2);
      const unshare = args.indexOf("--unshare-pid");
      if (unshare !== -1) args.splice(unshare, 1);
      const at = args.indexOf(staged) - 1;
      expect(args.slice(at, at + 3)).toEqual(["--ro-bind", staged, sandboxGuard]);
      const tempGuard = "/tmp/test-checkout/scripts/e2e/lib/docker-path";
      for (const dest of [sandboxGuard, tempGuard]) {
        const search = `${panePath.slice(5).replace(`${sandboxGuard}:`, () => `${dest}:`)}:${path.dirname(fallback)}`;
        for (const mounted of [false, true]) {
          const replay = [...args];
          if (mounted) replay[at + 2] = dest;
          else replay.splice(at, 3);
          const ran = Bun.spawnSync([
            bwrap,
            ...clientMount,
            ...replay,
            "--setenv",
            "PATH",
            search,
            "--",
            "/usr/bin/bash",
            "-c",
            "command -v docker",
          ]);
          const lookup = ran.stdout.toString().trim();
          expect({ code: ran.exitCode, lookup, stderr: ran.stderr.toString() }).toEqual({
            code: 0,
            lookup: mounted ? `${dest}/docker` : fallback,
            stderr: "",
          });
          console.log(
            `pane lookup at ${dest} ${mounted ? "with" : "without"} the mount: ${lookup}`
          );
        }
      }
    }
    // Bubblewrap applies descriptor 3, then descriptor 4, then its command line: read them all.
    expectRefusalVisible(read("bwrap-options"), sandboxGuard);
  });

  test("launch still refuses a bind taken from the label checkout", () => {
    const guard = freshDir("separate-pane-docker-guard");
    for (const name of ["docker", "docker-compose"])
      writeFileSync(path.join(guard, name), "#!/bin/sh\nexit 126\n", { mode: 0o755 });
    const { code, stdout, stderr, run } = launchRun(
      "",
      { LEGION_E2E_DOCKER_GUARD: guard },
      ({ bin, profile }) => writeFileSync(path.join(profile, "checkout"), `${bin}\n`)
    );
    expect(code).toBe(1);
    expect(`${stdout}\n${stderr}`).toMatch(
      /label checkout .* holds .*\/pin, which the agent's view binds/
    );
    expect(existsSync(path.join(run, "view"))).toBe(false);
  });

  test("launch passes the system prompt by its path in the agent's HOME", () => {
    const relative = "home/.local/state/legion/secrets/tester's system prompt.md";
    const prompt = "Test the proposed change.\n".repeat(8_000);
    const { code, read, run } = launchRun("", {}, ({ run }) => {
      const file = path.join(run, relative);
      mkdirSync(path.dirname(file), { recursive: true });
      writeFileSync(file, prompt, { mode: 0o600 });
      writeFileSync(path.join(run, "system-prompt-path"), file);
    });
    expect(code).toBe(0);
    expect(read("pane-argv")).toContain(
      `--append-system-prompt\0${run}/${relative}\0--session-dir\0`
    );
    expect(read("seen")).not.toContain("Test the proposed change.");
    expect(read(relative)).toBe(prompt);
    expect(viewOf(read("view")).binds).toContainEqual({
      mode: "--bind",
      source: `${run}/home`,
      dest: `${run}/home`,
    });
  });

  test("launch binds the gateway's key directory of /dev/shm that the label's cache names", () => {
    const cache = mkdtempSync("/dev/shm/skill-scenarios-key.");
    try {
      const { code, read } = launchRun("", {}, ({ profile }) => {
        mkdirSync(path.join(profile, "key"), { recursive: true });
        symlinkSync(cache, path.join(profile, "cache"));
        writeFileSync(
          path.join(profile, "key/hawk-token"),
          `#!/bin/bash\necho '4102444800 key' >${JSON.stringify(path.join(cache, "hawk-token.key"))}\n`,
          { mode: 0o755 }
        );
      });
      expect(code).toBe(0);
      expect(viewOf(read("view")).binds).toContainEqual({
        mode: "--ro-bind",
        source: cache,
        dest: cache,
      });
    } finally {
      rmSync(cache, { recursive: true, force: true });
    }
  });

  const standInCgroup = ({ bin }: Dirs, parent: string) => {
    writeFileSync(path.join(bin, "stat"), "#!/bin/sh\necho cgroup2fs\n", { mode: 0o755 });
    standInCgroupRmdir(bin, parent);
  };

  test.each(["default", "2G"])(
    "a delegated cgroup caps the pane without systemd (%s)",
    (memory) => {
      useRowGuard(300_000);
      const parent = freshDir("delegated-cgroup");
      writeFileSync(path.join(parent, "cgroup.subtree_control"), "memory pids\n");
      const env: Record<string, string> = { SKILL_SCENARIOS_CGROUP: parent };
      if (memory !== "default") env.SKILL_SCENARIOS_MEMORY_MAX = memory;
      const { code, run, read } = launchRun("", env, (dirs) => {
        standInCgroup(dirs, parent);
        const child = path.join(parent, path.basename(dirs.run));
        mkdirSync(child);
        writeFileSync(
          path.join(dirs.run, "before-view"),
          [
            `printf '%s\\n' "$$" >"${dirs.run}/pane-pid"`,
            `cp -r -- "${child}" "${dirs.run}/control"`,
            `: >"${child}/cgroup.procs"`,
          ].join("\n")
        );
      });
      expect(code).toBe(0);
      expect(read("seen")).toEndWith("\nexit=0\n");
      expect(read("control/memory.max")).toBe(`${memory === "default" ? "8G" : memory}\n`);
      expect(read("control/memory.swap.max")).toBe("0\n");
      expect(read("control/memory.oom.group")).toBe("1\n");
      expect(read("pane-pid")).toMatch(/^[1-9]\d*\n$/);
      expect(read("control/cgroup.procs")).toBe(read("pane-pid"));
      expect(read("bwrap-env")).toBe("");
      expect(existsSync(path.join(run, "scope"))).toBe(false);
      expect(existsSync(path.join(parent, path.basename(run)))).toBe(false);
    },
    300_000
  );

  test("launch records a failed cgroup join without starting bubblewrap", () => {
    const parent = freshDir("delegated-cgroup");
    writeFileSync(path.join(parent, "cgroup.subtree_control"), "memory\n");
    const { code, run, read } = launchRun("", { SKILL_SCENARIOS_CGROUP: parent }, (dirs) => {
      standInCgroup(dirs, parent);
      const child = path.join(parent, path.basename(dirs.run));
      writeFileSync(
        path.join(dirs.bin, "mkdir"),
        `#!/bin/bash\n/usr/bin/mkdir "$@" || exit\nif [ "\${!#}" = "${child}" ]; then /usr/bin/mkdir "${child}/cgroup.procs"; fi\n`,
        { mode: 0o755 }
      );
    });
    expect(code).toBe(0);
    expect(read("out.txt")).toEndWith(
      `cannot join cgroup ${parent}/${path.basename(run)}\nexit=1\n`
    );
    expect(existsSync(path.join(run, "bwrap-env"))).toBe(false);
  });

  // If this test fails because it is brittle, delete it.
  test("launch refuses when a leftover file prevents cgroup removal", () => {
    const parent = freshDir("delegated-cgroup");
    writeFileSync(path.join(parent, "cgroup.subtree_control"), "memory\n");
    const { code, stderr, run, read } = launchRun(
      "",
      { SKILL_SCENARIOS_CGROUP: parent },
      (dirs) => {
        standInCgroup(dirs, parent);
        const child = path.join(parent, path.basename(dirs.run));
        writeFileSync(
          path.join(dirs.run, "before-view"),
          `: >"${child}/cgroup.procs"\ntouch "${child}/leftover"\n`
        );
      }
    );
    const child = path.join(parent, path.basename(run));
    expect(code).toBe(1);
    expect(read("out.txt")).toEndWith("\nexit=0\n");
    expect(stderr).toBe(`skill-scenarios: cannot remove cgroup ${child}\n`);
    expect(readdirSync(child)).toEqual(["leftover"]);
  });

  function expectCapRefusal(
    result: { code: number | null; stderr: string; run: string },
    message: string
  ) {
    expect(result.code).toBe(1);
    expect(result.stderr).toContain(message);
    expect(existsSync(path.join(result.run, "launch.sh"))).toBe(false);
    expect(existsSync(path.join(result.run, "session"))).toBe(false);
  }

  test("a delegated cgroup must be writable", () => {
    const parent = process.getuid?.() === 0 ? "/proc/sys" : freshDir("readonly-cgroup");
    if (parent !== "/proc/sys") chmodSync(parent, 0o500);
    expectCapRefusal(
      launchRun("", { SKILL_SCENARIOS_CGROUP: parent }),
      `SKILL_SCENARIOS_CGROUP '${parent}' is not writable`
    );
  });

  test("a delegated cgroup must enable memory in cgroup.subtree_control", () => {
    const parent = freshDir("cgroup-no-memory");
    writeFileSync(path.join(parent, "cgroup.subtree_control"), "pids\n");
    expectCapRefusal(
      launchRun("", { SKILL_SCENARIOS_CGROUP: parent }, (dirs) => standInCgroup(dirs, parent)),
      `SKILL_SCENARIOS_CGROUP '${parent}' does not have memory enabled in cgroup.subtree_control`
    );
  });

  test("a delegated cgroup must be on a cgroup2 filesystem", () => {
    const parent = freshDir("not-a-cgroup");
    writeFileSync(path.join(parent, "cgroup.subtree_control"), "memory pids\n");
    expectCapRefusal(
      launchRun("", { SKILL_SCENARIOS_CGROUP: parent }),
      `SKILL_SCENARIOS_CGROUP '${parent}' is not on a cgroup2 filesystem`
    );
  });

  test("without a delegated cgroup, systemd-run must be on PATH", () => {
    const bare = freshDir("path-without-systemd-run");
    for (const tool of ["bash", "mkfifo", "realpath"])
      symlinkSync(`/usr/bin/${tool}`, path.join(bare, tool));
    const missing = launchRun("", { PATH: bare }, ({ bin }) =>
      symlinkSync(path.join(bin, "mise"), path.join(bare, "mise"))
    );
    expectCapRefusal(missing, "systemd-run is not on PATH");
    expect(missing.stderr).toContain("SKILL_SCENARIOS_CGROUP");
    expect(missing.stderr).toContain("systemd user manager");
  });

  test("without a delegated cgroup, a systemd user manager must answer", () => {
    const missing = launchRun("", {}, ({ bin }) =>
      writeFileSync(
        path.join(bin, "systemctl"),
        "#!/bin/sh\nprintf '%s\\n' 'Failed to connect to user scope bus' 'extra details' >&2\nexit 1\n"
      )
    );
    expectCapRefusal(
      missing,
      "systemctl --user show-environment failed: Failed to connect to user scope bus"
    );
    expect(missing.stderr).not.toContain("extra details");
    expect(missing.stderr).toContain("SKILL_SCENARIOS_CGROUP");
    expect(missing.stderr).toContain("systemd user manager");
  });

  // If this test fails because it is brittle, delete it.
  test.each([
    ["0", true],
    ["1000", false],
  ] as const)(
    "bubblewrap explicitly unshares the user namespace only as root (uid %s)",
    (uid, unshares) => {
      useRowGuard(300_000);
      const { code, read } = launchRun("", {}, ({ bin }) =>
        writeFileSync(path.join(bin, "id"), `#!/bin/sh\n[ "$1" = -u ] && echo ${uid}\n`)
      );
      expect(code).toBe(0);
      expect(/^--unshare-user$/m.test(read("view"))).toBe(unshares);
    },
    300_000
  );

  test("bubblewrap starts with an empty environment", () => {
    const { code, read } = launchRun("", { SKILL_SCENARIOS_SOURCE: "acme-7" });
    expect({ code, bwrapEnvironment: read("bwrap-env") }).toEqual({
      code: 0,
      bwrapEnvironment: "",
    });
  });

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
      const { binds } = viewOf(read("view"));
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

  test("the agent's view is an allowlist: the system, its working copy, HOME and /tmp, plugins and keys, service tokens and tools, in its own PID namespace", () => {
    const { code, read, run, work, profile, checkout, bin, tools, data } = launchRun(
      "",
      {},
      ({ run }) => {
        const logs = path.join(
          path.dirname(path.dirname(run)),
          "run-logs",
          path.basename(run),
          "logs"
        );
        mkdirSync(logs, { recursive: true });
        writeFileSync(path.join(logs, "dispatch.log"), "trusted service-log marker\n");
      }
    );
    expect(code).toBe(0);
    const { binds, others } = viewOf(read("view"));
    expect(binds.filter((bind) => bind.mode === "--dev-bind" || bind.source === "/")).toEqual([]);
    const ro = (source: string, dest = source) => ({ mode: "--ro-bind", source, dest });
    const real = (file: string) => realpathSync(file);
    expect(binds.filter((bind) => !systemSources.has(bind.source))).toEqual([
      { mode: "--bind", source: `${run}/tmp`, dest: "/tmp" },
      { mode: "--bind", source: `${run}/cwd`, dest: `${run}/cwd` },
      { mode: "--bind", source: `${run}/home`, dest: `${run}/home` },
      { mode: "--bind", source: `${run}/sessions`, dest: `${run}/home/.omp/sessions` },
      ro(`${work}/commands/0123456789abcdef/gh`, "/opt/legion/bin/gh"),
      ro(`${work}/commands/0123456789abcdef/bun`, "/opt/legion/bin/bun"),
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
    expect(others).toContain(`--symlink ${data}/installs/jj/0.1/bin/jj /opt/legion/bin/jj`);
    expect(others).toContain(`--symlink ${data}/installs/jq/1.0/jq /opt/legion/bin/jq`);
    expect(others.some((arg) => arg.endsWith("/opt/legion/bin/git"))).toBe(false);
    expect(others.filter((other) => !other.startsWith("--symlink "))).toEqual([
      "--dev /dev",
      "--tmpfs /dev/shm",
      "--proc /proc",
      "--tmpfs /var/tmp",
      "--unshare-pid",
      "--die-with-parent",
      "--unshare-net",
      `--chdir ${run}/cwd`,
    ]);
    for (const other of others.filter((one) => one.startsWith("--symlink usr/")))
      expect(other).toMatch(/^--symlink usr\/\S+ \/\S+$/);
    expect(read("session")).toBe("t-0123456789abcdef\n");
    expect(read("bwrap-out-fd")).toMatch(/^pipe:\[\d+\]\n$/);
    const log = realpathSync(path.join(work, "run-logs", path.basename(run), "logs/dispatch.log"));
    expect(existsSync(path.join(run, "logs/dispatch.log"))).toBe(false);
    const bound = binds.map(({ source }) => realpathSync(source));
    expect(bound.filter((source) => source === run || source.startsWith(`${run}/`))).toEqual([
      `${run}/tmp`,
      `${run}/cwd`,
      `${run}/home`,
      `${run}/sessions`,
    ]);
    expect(bound.filter((source) => log === source || log.startsWith(`${source}/`))).toEqual([]);
  });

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
      ? read("launcher-env").trim().split("\n").sort()
      : [];
    expect({
      code,
      envRan: argv.length > 0,
      leaked: argv
        .split("\n")
        .filter((line) => line.includes(token))
        .map((line) => line.replaceAll(token, "<token>")),
      launcherEnv,
    }).toEqual({
      code: 0,
      envRan: true,
      leaked: [],
      launcherEnv: read("pane.env").trim().split("\n").sort(),
    });
  });
});

describe("worker_fixture", () => {
  function build() {
    const run = path.join(freshDir("worker_fixture"), "0123456789abcdef");
    mkdirSync(path.join(run, "cwd"), { recursive: true });
    const result = bash(
      [
        "set -euo pipefail",
        defs("fail", "g", "fixture_repo", "workspace_on", "worker_routes", "worker_fixture"),
        `R=$1 worker_key=${worldIssueKey(9)} ${WORLD_VARS}`,
        "worker_fixture 3 1700000000",
      ].join("\n"),
      [run]
    );
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    return run;
  }

  test("the tester's pane keeps the system prompt under HOME", () => {
    const run = build();
    const evidence = freshDir("worker-pane-evidence");
    writeFileSync(path.join(run, "pane.env"), `HOME=${run}/home\nPATH=${callerPath}\n`);
    const pane = bash(
      [
        "set -eu",
        `R=$1 work=$1 co=$2 here=$3 gh=$4 evidence=$5 profile=rig-profile worker_key=${worldIssueKey(9)} ${WORLD_VARS}`,
        "base_env() { :; }",
        "start_process() { daemon_pid=1; }",
        "await_start() { :; }",
        "jj() { :; }",
        "role_pane() { :; }",
        "launch() { :; }",
        `command_service() { local dir=$work/commands/\${R##*/}; mkdir -p "$dir"; ln -s "$gh" "$dir/gh"; echo http://127.0.0.1 >"$dir/remote"; }`,
        'mkdir -p "$evidence/logs"; echo "listening on http://127.0.0.1:13399" >"$evidence/logs/daemon.log"',
        fn("legion_session"),
        "legion_session tester",
      ].join("\n"),
      [run, root, import.meta.dir, process.execPath, evidence],
      {
        HOME: homedir(),
        GOCACHE: process.env.GOCACHE ?? "",
        GOMODCACHE: process.env.GOMODCACHE ?? "",
        GOMAXPROCS: process.env.GOMAXPROCS ?? "2",
        TMPDIR: process.env.TMPDIR ?? work,
      }
    );
    expect(pane).toEqual({ code: 0, stdout: "", stderr: "" });
    const promptFile = readFileSync(path.join(run, "system-prompt-path"), "utf8");
    expect(path.dirname(promptFile)).toBe(path.join(run, "home/.local/state/legion/secrets"));
    expect(path.basename(promptFile)).toEndWith("-system-prompt.md");
    expect(statSync(promptFile).isFile()).toBe(true);
  });
});

const scenarios = import.meta.dir;
const defs = (...names: string[]) => names.map((name) => fn(name)).join("\n");
const storeRunDefs = () =>
  `${assignment("run_log_members")}\n${defs("run_logs_dir", "store_scored_run")}`;

test("rig_omp takes the declared omp unread where its release row names the pin and digest, and checks any other binary", () => {
  const dir = freshDir("pinned-omp-row");
  const binary = (name: string) => {
    const omp = path.join(dir, name, "bin/omp");
    mkdirSync(path.dirname(omp), { recursive: true });
    writeFileSync(omp, `${name} omp\n`, { mode: 0o755 });
    return omp;
  };
  const declared = binary("declared");
  const pin = "github:example/oh-my-pi@1.2.3-4";
  const digest = "a".repeat(64);
  const row = path.join(dir, "row.txt");
  const ask = (omp: string, written: string) => {
    writeFileSync(row, `${written}\n`);
    return bash(
      `${defs("fail", "pinned_omp_sha256", "rig_omp")}\nsha256sum() { echo "read a binary" >&2; return 1; }\nwork=$1\nrig_omp "$2" "$3"`,
      [freshDir("pinned-omp-row-work"), pin, digest],
      {
        LEGION_TEST_OMP: declared,
        LEGION_TEST_OMP_ROW: row,
        SKILL_SCENARIOS_OMP: omp,
        SKILL_SCENARIOS_OMP_RELEASES: `file://${path.join(dir, "no-releases")}`,
      }
    );
  };
  const named = `${pin} 1.2.3-4 ${digest}`;
  expect(ask(declared, named)).toEqual({ code: 0, stdout: `${declared}\n`, stderr: "" });
  for (const [omp, written] of [
    [declared, `${pin} 1.2.3-4 ${"b".repeat(64)}`],
    [binary("another"), named],
  ] as const) {
    const checked = ask(omp, written);
    expect(checked.code).not.toBe(0);
    expect(checked.stderr).toContain("did not download");
  }
});

function ownerWorld(dir: string) {
  writeFileSync(
    path.join(dir, "world-request.json"),
    JSON.stringify({
      project: WORLD_PROJECT.key,
      repository: "example/csv-importer",
      defaultBranch: "main",
      issues: [{ key: worldIssueKey(4), tree: worldIssueKey(4) }],
      subject: worldIssueKey(4),
      role: "architect",
    })
  );
  writeFileSync(path.join(dir, "world-answer.json"), JSON.stringify({ starts: [], notices: [] }));
}

describe("launch_request", () => {
  test("the batch's NATS URL reaches the launch request through jq's environment, never an argument", () => {
    if (realJq === null) throw new Error("launch_request needs jq");
    const R = freshDir("launch-request");
    const bin = freshDir("launch-request-bin");
    const argvLog = path.join(R, "argv.log");
    writeFileSync(
      path.join(bin, "jq"),
      `#!/bin/sh\nprintf '%s\n' "$@" >>${JSON.stringify(argvLog)}\nexec ${JSON.stringify(realJq)} "$@"\n`,
      { mode: 0o755 }
    );
    const { token, url } = natsWithToken();
    const services = path.join(R, "services-env");
    writeFileSync(
      services,
      `ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=${url}\nENVOY_TOKEN_FILE=/rig/envoy-token\n`
    );
    ownerWorld(R);
    const result = bash(
      `${defs("service_value", "launch_request")}\nR=$1 services_env=$2 P=$3\nlaunch_request "$R/world-request.json" "$R/world-answer.json" http://127.0.0.1:1`,
      [R, services, freshDir("launch-request-label")],
      { PATH: `${bin}:${callerPath}` }
    );
    const argv = existsSync(argvLog) ? readFileSync(argvLog, "utf8") : "";
    expect({
      code: result.code,
      stderr: result.stderr.replaceAll(token, "<token>"),
      jqRan: argv.length > 0,
      leaked: argv
        .split("\n")
        .filter((line) => line.includes(token))
        .map((line) => line.replaceAll(token, "<token>")),
      natsUrls: result.code === 0 ? JSON.parse(result.stdout).natsUrls : [],
    }).toEqual({ code: 0, stderr: "", jqRan: true, leaked: [], natsUrls: [url] });
  });
});

describe("owner_launch", () => {
  const files = ["texts/launch-request.json", "texts/launch-answer.json", "pane.env"];
  function launched(env: Record<string, string> = {}) {
    const work = freshDir("owner-launch-work");
    const id = "0123456789abcdef";
    const R = path.join(work, "runs", id);
    const evidence = path.join(work, "run-logs", id);
    const co = freshDir("owner-launch-label");
    const entry = path.join(co, "packages/pi-legion/scripts/skill-scenarios/label-texts.sh");
    mkdirSync(path.dirname(entry), { recursive: true });
    writeFileSync(
      entry,
      [
        "#!/usr/bin/env bash",
        '[ "$1" = launch ] || exit 1',
        'rm -f -- "$3"',
        `jq '{systemPromptFile: "/rig/system.md", env: {ENVOY_NATS_URL: .natsUrls[0], LEGION_ROLE: "architect"}, published: []}' "$2" >"$3"`,
        "",
      ].join("\n"),
      { mode: 0o755 }
    );
    const { token, url } = natsWithToken();
    const services = path.join(work, "services-env");
    writeFileSync(
      services,
      `ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=${url}\nENVOY_TOKEN_FILE=/rig/envoy-token\n`
    );
    mkdirSync(path.join(work, "profiles/head/home"), { recursive: true });
    mkdirSync(path.join(R, "texts"), { recursive: true });
    mkdirSync(path.join(evidence, "logs"), { recursive: true });
    writeFileSync(path.join(evidence, "logs/proxy.log"), "listening on http://127.0.0.1:2\n");
    ownerWorld(path.join(R, "texts"));
    for (const file of files) {
      writeFileSync(path.join(R, file), "an earlier run's\n");
      chmodSync(path.join(R, file), 0o644);
    }
    const result = bash(
      [
        "umask 022",
        defs(
          "fail",
          "owner_only",
          "base_env",
          "service_value",
          "launch_request",
          "label_failure_reason",
          "prebuilt_tree_key",
          "label_texts",
          "launch_env",
          "owner_launch"
        ),
        "R=$1 co=$2 work=$3 P=$3/profiles/head services_env=$4 pg_url=postgres://127.0.0.1:1/postgres profile=skills-head",
        "evidence=$5",
        "base_env",
        "owner_launch http://127.0.0.1:1",
      ].join("\n"),
      [R, co, work, services, evidence],
      { USER: "rig", ...env }
    );
    return { R, token, code: result.code, stderr: result.stderr.replaceAll(token, "<token>") };
  }

  test("the launch request, the launch answer and the pane are their owner's alone", () => {
    const { R, token, code, stderr } = launched();
    expect({
      code,
      stderr,
      files: Object.fromEntries(
        files.map((file) => [
          file,
          {
            mode: (statSync(path.join(R, file)).mode & 0o777).toString(8),
            namesTheURL: readFileSync(path.join(R, file), "utf8").includes(token),
          },
        ])
      ),
    }).toEqual({
      code: 0,
      stderr: "",
      files: {
        "texts/launch-request.json": { mode: "600", namesTheURL: true },
        "texts/launch-answer.json": { mode: "600", namesTheURL: true },
        "pane.env": { mode: "600", namesTheURL: true },
      },
    });
  });

  // A separate-pod pane (scored_session) runs on this host: base_env, pod_standins, the label's
  // launch answer, whose PATH the daemon starts with its launcher (workerbin.Path), and launch-rpc.sh.
  test("a script in a separate-pod pane runs the run's docker stand-in, which records the call, and no checkout reaches the pane", () => {
    const work = freshDir("pod-pane-work");
    const id = "0123456789abcdef";
    const R = path.join(work, "runs", id);
    const co = freshDir("pod-pane-label");
    const checkout = freshDir("pod-pane-checkout");
    const guard = path.join(checkout, "scripts/e2e/lib/docker-path");
    const host = freshDir("pod-pane-host-client");
    mkdirSync(guard, { recursive: true });
    for (const name of ["docker", "docker-compose"]) {
      writeFileSync(path.join(guard, name), "#!/bin/sh\nexit 126\n", { mode: 0o755 });
      writeFileSync(path.join(host, name), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
    }
    const entry = path.join(co, "packages/pi-legion/scripts/skill-scenarios/label-texts.sh");
    mkdirSync(path.dirname(entry), { recursive: true });
    writeFileSync(
      entry,
      [
        "#!/usr/bin/env bash",
        '[ "$1" = launch ] || exit 1',
        'rm -f -- "$3"',
        `jq '{systemPromptFile: "/rig/system.md", env: {LEGION_ROLE: "implementer", PATH: ("/rig/state/launcher:" + .path)}, published: []}' "$2" >"$3"`,
        "",
      ].join("\n"),
      { mode: 0o755 }
    );
    const services = path.join(work, "services-env");
    writeFileSync(
      services,
      "ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=nats://127.0.0.1:1\nENVOY_TOKEN_FILE=/rig/envoy-token\n"
    );
    mkdirSync(path.join(work, "profiles/head/home"), { recursive: true });
    for (const dir of ["texts", "cwd", "bin"]) mkdirSync(path.join(R, dir), { recursive: true });
    ownerWorld(path.join(R, "texts"));
    for (const file of ["rpc.in", "rpc.wake", "rpc.answer"]) writeFileSync(path.join(R, file), "");
    writeFileSync(
      path.join(R, "cwd/pod-script.sh"),
      `#!/bin/sh
for tool in docker docker-compose; do
  status=0
  "$tool" ps 2>/dev/null || status=$?
  printf '%s %s %s\\n' "$tool" "$(command -v "$tool")" "$status" >>"$SKILL_SCENARIO_RUN/pod-script.log"
done
`,
      { mode: 0o755 }
    );
    const omp = path.join(work, "omp");
    writeFileSync(omp, "#!/bin/sh\nexec ./pod-script.sh\n", { mode: 0o755 });
    const result = bash(
      [
        defs(
          "fail",
          "owner_only",
          "base_env",
          "service_value",
          "launch_request",
          "label_failure_reason",
          "prebuilt_tree_key",
          "label_texts",
          "launch_env",
          "owner_launch",
          "pod_standins"
        ),
        "R=$1 co=$2 work=$3 P=$3/profiles/head services_env=$4 here=$5 pg_url=postgres://127.0.0.1:1/postgres profile=skills-head",
        'base_env "$R/bin" "$R/tmp"',
        "pod_standins",
        "owner_launch http://127.0.0.1:1",
        ': >"$R/rpc-view"',
        'bash "$here/launch-rpc.sh" 20 21 22 23 "$R" "$R/cwd" "$R/sessions" 0 "$6"',
      ].join("\n"),
      [R, co, work, services, scenarios, omp],
      { USER: "rig", LEGION_E2E_DOCKER_GUARD: guard, PATH: `${guard}:${host}:${callerPath}` }
    );
    const read = (file: string) => readFileSync(path.join(R, file), "utf8");
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    const refusal = path.join(work, "commands", id, "docker-path");
    // The run's stand-in wins over the refusal, and the refusal still wins over the host's client.
    expect(read("pod-script.log")).toBe(
      `docker ${R}/bin/docker 1\ndocker-compose ${refusal}/docker-compose 126\n`
    );
    expect(
      read("pod-calls.jsonl")
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line))
    ).toEqual([expect.objectContaining({ tool: "docker", argv: ["ps"] })]);
    expect(
      read("pane.env")
        .split("\n")
        .findLast((line) => line.startsWith("PATH="))
    ).toStartWith(`PATH=/rig/state/launcher:${R}/bin:${refusal}:${host}:`);
    // visible-world.ts reads each file of the run for a checkout's path.
    for (const file of ["pane.env", "texts/launch-request.json", "texts/launch-answer.json"])
      expect({ file, named: read(file).includes(checkout) }).toEqual({ file, named: false });
  });
});

function controllerLaunch(
  start: string | undefined,
  through: "launch" | "session",
  env: Record<string, string> = {}
) {
  const R = freshDir("controller-launch");
  const co = freshDir("controller-label");
  const work = freshDir("controller-work");
  const evidence = freshDir("controller-evidence");
  const services = path.join(work, "services-env");
  const { token, url } = natsWithToken();
  writeFileSync(
    services,
    `ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=${url}\nENVOY_TOKEN_FILE=/rig/envoy-token\n`
  );
  const prompt = path.join(co, "controller.md");
  writeFileSync(prompt, "The label's controller prompt.\n");
  const entry = path.join(co, "packages/pi-legion/scripts/skill-scenarios/label-texts.sh");
  mkdirSync(path.dirname(entry), { recursive: true });
  const startField = start === undefined ? "" : `, start: ${JSON.stringify(start)}`;
  writeFileSync(
    entry,
    '#!/usr/bin/env bash\n[ "$1" = launch ] || exit 1\nrm -f -- "$3"\n' +
      `jq '{systemPromptFile: ${JSON.stringify(prompt)}, env: {ENVOY_NATS_URL: .natsUrls[0], LEGION_ROLE: "controller"}, published: []${startField}}' "$2" >"$3"\n`,
    { mode: 0o755 }
  );
  const bun = path.join(work, "bun");
  writeFileSync(
    bun,
    `#!/bin/sh\ncase "$2" in */controller-p0-world-check.ts) exit 0 ;; esac\nexec ${JSON.stringify(process.execPath)} "$@"\n`,
    { mode: 0o755 }
  );
  mkdirSync(path.join(work, "profile/home"), { recursive: true });
  mkdirSync(path.join(R, "texts"));
  mkdirSync(path.join(evidence, "logs"));
  const fixture = controllerFixture();
  writeFileSync(path.join(R, "fixture.json"), JSON.stringify(fixture));
  const files = ["texts/launch-request.json", "texts/launch-answer.json", "pane.env"] as const;
  for (const file of files) writeFileSync(path.join(R, file), "previous\n", { mode: 0o644 });
  const launch = [
    "rpc_controller_start='' proxy_url=http://127.0.0.1:2",
    'base_env "$R/bin" "$R/tmp"',
    'controller_launch "$R/fixture.json" http://127.0.0.1:3',
    'printf "start sent from: %s\\n" "$rpc_controller_start"',
  ];
  const session = [
    'start_listening() { if [ "$5" = port ]; then port=3; else printf -v "$5" %s http://127.0.0.1:2; fi; }',
    ...[
      "standins",
      "pod_standins",
      "route_scored_model",
      "controller_plugin_inventory",
      "capture_controller_envoy",
      "seed_ts",
    ].map((name) => `${name}() { :; }`),
    'launch_rpc() { printf "start sent from: %s\\n" "$rpc_controller_start"; }',
    'controller_session scored-run "$R/bin"',
  ];
  const result = bash(
    [
      "umask 022",
      WORLD_VARS,
      defs(
        "fail",
        "owner_only",
        "base_env",
        "service_value",
        "controller_launch_request",
        "controller_launch",
        "prebuilt_tree_key",
        "label_texts",
        "launch_env",
        "controller_session"
      ),
      "R=$1 co=$2 work=$3 P=$3/profile services_env=$4 here=$5 pg_url=postgres://127.0.0.1:1/postgres profile=skills",
      "evidence=$6 bun_bin=$7 dispatch_port=1",
      ...(through === "launch" ? launch : session),
    ].join("\n"),
    [R, co, work, services, scenarios, evidence, bun],
    { USER: "rig", ...env }
  );
  const read = (file: string) => readFileSync(path.join(R, file), "utf8");
  return { R, work, token, fixture, files, result, read };
}

test("controller-p0 T31: the launch names only the controller claim and kept tick, and restricts its request, answer and pane", () => {
  const { R, work, token, fixture, files, result, read } = controllerLaunch(
    "Start as the label daemon says.",
    "launch"
  );
  expect({ code: result.code, stderr: result.stderr.replaceAll(token, "<token>") }).toEqual({
    code: 0,
    stderr: "",
  });
  const request = JSON.parse(read(files[0]));
  expect(request).toMatchObject({
    project: fixture.project,
    repository: RIG_WORLD.repository,
    defaultBranch: RIG_WORLD.defaultBranch,
    daemonUrl: "http://127.0.0.1:3",
    claim: { role: "controller" },
    instructionsFile: path.join(R, "instructions.md"),
    notices: [{ issue: fixture.project, kind: "tick", row: 1, payload: { kind: "tick" } }],
  });
  expect(request.claim).toEqual({ role: "controller" });
  expect(request.notices).toHaveLength(1);
  expect(read("instructions.md")).toContain(`${fixture.project}-1`);
  expect(read("instructions.md")).toContain(`${fixture.project}-2`);
  for (const file of files) {
    expect(statSync(path.join(R, file)).mode & 0o777).toBe(0o600);
    expect(read(file).includes(token)).toBe(true);
  }
  expect(read("pane.env")).toContain("DISPATCH_URL=http://127.0.0.1:2\n");
  expect(read("pane.env")).toContain(`DISPATCH_TOKEN_FILE=${work}/services/dispatch-token\n`);
  expect(read("pane.env")).not.toContain("DISPATCH_TOKEN_BROKER=");
  expect(read("pane.env")).toContain(`ENVOY_CARD_WAKE_RECORD_FILE=${R}/card-wake.jsonl\n`);
  expect(read("start.txt")).toBe("Start as the label daemon says.");
  expect(result.stdout).toBe(`start sent from: ${R}/start.txt\n`);
});

test("controller-p0 T31: a launch answer with no start, from a label tree older than the controller's start, launches with no start sent", () => {
  const { R, token, result, read } = controllerLaunch(undefined, "session");
  expect({
    code: result.code,
    stderr: result.stderr.replaceAll(token, "<token>"),
    stdout: result.stdout,
    start: existsSync(path.join(R, "start.txt")),
  }).toEqual({ code: 0, stderr: "", stdout: "start sent from: \n", start: false });
  expect(read("pane.env")).not.toContain("ENVOY_CARD_WAKE_RECORD_FILE=");
});

test("controller-p0 T31: a startup cap sends no start, though the label's answer holds one, and names the cap in the pane", () => {
  const { R, token, result, read } = controllerLaunch(
    "Start as the label daemon says.",
    "session",
    {
      SKILL_SCENARIOS_STARTUP_TURN_CAP_MS: "3000",
    }
  );
  expect({
    code: result.code,
    stderr: result.stderr.replaceAll(token, "<token>"),
    stdout: result.stdout,
    start: existsSync(path.join(R, "start.txt")),
  }).toEqual({ code: 0, stderr: "", stdout: "start sent from: \n", start: false });
  expect(read("pane.env")).toContain("ENVOY_STARTUP_TURN_CAP_MS=3000\n");
  expect(read("pane.env")).toContain(`ENVOY_CARD_WAKE_RECORD_FILE=${R}/card-wake.jsonl\n`);
});

describe("role_pane", () => {
  test("the worker's pane is its owner's alone, and carries the services' NATS URL", () => {
    const run = freshDir("tester-pane");
    const { token, url } = natsWithToken();
    writeFileSync(path.join(run, "worker.env"), "LEGION_ROLE=tester\n");
    writeFileSync(path.join(run, "services.env"), `ENVOY_NATS_URL=${url}\n`);
    writeFileSync(path.join(run, "pane.env"), "an earlier pane\n");
    chmodSync(path.join(run, "pane.env"), 0o644);
    const result = bash(
      [
        "umask 022",
        defs("owner_only", "role_pane"),
        "R=$1 services_env=$1/services.env dispatch_port=1 work=$1 worker_repo=example/widgets",
        "role_pane",
      ].join("\n"),
      [run]
    );
    const pane = readFileSync(path.join(run, "pane.env"), "utf8");
    expect({
      code: result.code,
      stderr: result.stderr.replaceAll(token, "<token>"),
      mode: (statSync(path.join(run, "pane.env")).mode & 0o777).toString(8),
      namesTheURL: pane.includes(token),
      lines: pane.replaceAll(token, "<token>").split("\n").slice(0, 3),
    }).toEqual({
      code: 0,
      stderr: "",
      mode: "600",
      namesTheURL: true,
      lines: [
        "LEGION_ROLE=tester",
        `ENVOY_NATS_URL=${url.replaceAll(token, "<token>")}`,
        "DISPATCH_URL=http://127.0.0.1:1",
      ],
    });
  });
});

describe.skipIf(withoutPython || withoutLibpq)("a batch given its Postgres and NATS", () => {
  // If this test fails because it is brittle, delete it.
  test("services_up starts no container, and each run's database is made with psql on that server", () => {
    const dir = freshDir("given");
    const bin = freshDir("given-bin");
    const calls = path.join(dir, "calls");
    const stub = (tool: string, body = "") =>
      writeFileSync(path.join(bin, tool), `#!/bin/sh\necho "${tool} $*" >>${calls}\n${body}`, {
        mode: 0o755,
      });
    stub("psql", 'case "$*" in *"SHOW max_connections"*) echo 200 ;; esac\n');
    stub("docker", "exit 1\n");
    stub("bun");
    const url = "postgres://rig:pw@127.0.0.1:5999/postgres?sslmode=disable";
    const login = "postgres://rig@127.0.0.1:5999/postgres?sslmode=disable";
    const script = [
      "set -euo pipefail",
      '. "$1"',
      '. "$2"',
      defs(
        "fail",
        "note",
        "given_services",
        "safe_url",
        "pg_sql",
        "nats_endpoint",
        "owner_only",
        "services_up",
        "batch_pg_url",
        "own_dispatch"
      ),
      'until_true() { shift 2; "$@"; }',
      "connections_needed() { per_run=117; needs=$((per_run * parallel + 20)); }",
      'nats_ready() { echo "nats_ready $*" >>"$calls"; }',
      "listener_up() { envoy_port=1; }",
      'start_dispatch() { echo "start_dispatch $1 | $2" >>"$calls"; dispatch_port=1; }',
      bunBinLine(path.join(bin, "bun")),
      "root=$3 here=$3/packages/pi-legion/scripts/skill-scenarios S=$4/services calls=$4/calls tag=t",
      'mkdir -p "$S"',
      "services_env=$S/env services_postgres=$S/postgres-url",
      'umask 022 && echo "an earlier batch\'s" >"$services_env" && chmod 0644 "$services_env"',
      'if [ $# -ge 5 ]; then services_up "$5"; else services_up; fi',
      'echo "services mode $(stat -c %a "$services_env")" >>"$calls"',
      'for R in "$4/runs/0123456789abcdef" "$4/runs/fedcba9876543210"; do',
      '  mkdir -p "$R"',
      "  pg_url=''",
      "  own_dispatch project /label/checkout",
      '  echo "pg_url $pg_url" >>"$calls"',
      '  jq -c . "$R/dispatch.json" >>"$calls"',
      "done",
    ].join("\n");
    const env = {
      PATH: `${bin}:${callerPath}`,
      SKILL_SCENARIOS_POSTGRES_URL: url,
      SKILL_SCENARIOS_NATS_URL: "nats://127.0.0.1:4999",
    };
    const pgUrl = path.join(root, "packages/envoy/scripts/lib/pg-url.sh");
    const loopbackDsn = path.join(root, "scripts/e2e/lib/loopback-dsn.sh");
    const result = bash(script, [pgUrl, loopbackDsn, root, dir, "1"], env);
    expect({ code: result.code, stderr: result.code === 0 ? "" : result.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(result.stdout).toContain(
      `services up: listener :1, NATS 127.0.0.1:4999, Postgres ${login}`
    );
    const seen = readFileSync(calls, "utf8").trimEnd().split("\n");
    expect(seen.filter((line) => line.startsWith("docker "))).toEqual([]);
    expect(seen).toContain("nats_ready 127.0.0.1 4999");
    expect(seen).toContain("services mode 600");
    const runs = ["run_0123456789abcdef", "run_fedcba9876543210"];
    for (const run of runs) {
      expect(seen.filter((line) => line.endsWith(` -c CREATE DATABASE ${run}`))).toEqual([
        `psql ${login} -X -q -w -v ON_ERROR_STOP=1 -A -t -F \t -c CREATE DATABASE ${run}`,
      ]);
      const started = seen.filter((line) => line.includes(`dbname='${run}'`));
      expect(started).toHaveLength(1);
      expect(started[0]).toStartWith("start_dispatch ");
      expect(started[0]).toEndWith(" | /label/checkout");
      expect(seen).toContain(
        JSON.stringify({ postgres: login, database: run, port: 1, url: "http://127.0.0.1:1" })
      );
    }
    const logins = seen.filter((line) => line.startsWith("pg_url "));
    expect(logins).toEqual([`pg_url ${url}`, `pg_url ${url}`]);

    const five = bash(script, [pgUrl, loopbackDsn, root, freshDir("given-five")], env);
    expect(five.code).toBe(1);
    expect(five.stderr).toContain("SKILL_SCENARIOS_PARALLEL is 5");
    const half = bash(`${defs("given_services")}\ngiven_services || echo none`, [], {
      SKILL_SCENARIOS_POSTGRES_URL: url,
    });
    expect(half).toEqual({ code: 0, stdout: "none\n", stderr: "" });
  });
});

describe("a batch's own Postgres container", () => {
  test("own_dispatch makes the run's database in the container, starts its Dispatch on the container's socket, and logs in to the container's postgres database", () => {
    const id = "4be1c0ffee5e7a1d";
    const socket = "/tmp/rig-pg.planted";
    const script = [
      "set -euo pipefail",
      dockerCallSource,
      defs("fail", "note", "services_docker", "batch_pg_url", "own_dispatch"),
      'start_dispatch() { echo "start_dispatch $1 | $2" >>"$calls"; dispatch_port=1; }',
      "root=$1 here=$1/packages/pi-legion/scripts/skill-scenarios calls=$2/calls tag=t",
      "services_postgres=$2/services/postgres-url R=$2/runs/0123456789abcdef pg_url=''",
      'mkdir -p "$R"',
      "own_dispatch project /label/checkout",
      'echo "pg_url $pg_url" >>"$calls"',
      'jq -c . "$R/dispatch.json" >>"$calls"',
    ].join("\n");
    const run = (
      name: string,
      container: boolean,
      partial?: "socket" | "id",
      ending = "exec sleep 20"
    ) => {
      const dir = freshDir(name);
      const bin = path.join(dir, "bin");
      mkdirSync(bin);
      const calls = path.join(dir, "calls");
      writeFileSync(
        path.join(bin, "docker"),
        [
          "#!/bin/sh",
          `echo "docker $*" >>${JSON.stringify(calls)}`,
          'case "$1" in inspect) ;; *) exit 0 ;; esac',
          container ? "" : "exit 1",
          partial
            ? `case "$*" in *'${partial === "socket" ? ".Mounts" : "{{.Id}}"}'*)
  printf '/tmp/part'
  echo 'wrote partial ${partial}' >>${JSON.stringify(calls)}
  ${ending}
;; esac`
            : "",
          "out=''",
          `case "$*" in *'{{.Id}}'*) out=${id} ;; esac`,
          `case "$*" in *'.Mounts'*) out="\${out:+$out }${socket}" ;; esac`,
          'echo "$out"',
          "",
        ].join("\n"),
        { mode: 0o755 }
      );
      writeFileSync(
        path.join(bin, "bun"),
        `#!/bin/sh\necho "bun $*" >>${JSON.stringify(calls)}\n`,
        {
          mode: 0o755,
        }
      );
      const result = bash(`${bunBinLine(path.join(bin, "bun"))}\n${script}`, [root, dir], {
        PATH: `${bin}:${callerPath}`,
        ...(partial ? { SKILL_SCENARIOS_DOCKER_TIMEOUT: "1" } : {}),
      });
      const seen = existsSync(calls) ? readFileSync(calls, "utf8").trimEnd().split("\n") : [];
      return { result, seen };
    };
    const database = "run_0123456789abcdef";
    const { result, seen } = run("own-container", true);
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    const execs = seen.filter((line) => line.startsWith("docker exec "));
    expect(execs).toHaveLength(2);
    expect(execs[0]).toBe(
      `docker exec t-pg psql -U postgres -v ON_ERROR_STOP=1 -qc CREATE DATABASE ${database}`
    );
    expect(execs[1]).toStartWith(
      `docker exec t-pg psql -U postgres -d ${database} -v ON_ERROR_STOP=1 -qc SELECT setval(pg_get_serial_sequence('events', 'id'), `
    );
    expect(seen.filter((line) => line.startsWith("start_dispatch "))).toEqual([
      `start_dispatch postgres:///${database}?host=${socket}&user=postgres&sslmode=disable | /label/checkout`,
    ]);
    expect(seen.filter((line) => line.startsWith("pg_url "))).toEqual([
      `pg_url postgres:///postgres?host=${socket}&user=postgres&sslmode=disable`,
    ]);
    expect(seen).toContain(
      JSON.stringify({ postgres: id, database, port: 1, url: "http://127.0.0.1:1" })
    );

    const none = run("own-container-none", false);
    expect(none.result.code).toBe(1);
    expect(none.result.stderr).toContain("t-pg");
    const consumed = (lines: string[]) =>
      lines.filter((line) => line.startsWith("docker exec ") || line.startsWith("start_dispatch "));
    expect(consumed(none.seen)).toEqual([]);

    const partialResults = (["socket", "id"] as const).map((partial) => {
      const timed = run(`own-container-partial-${partial}`, true, partial);
      return {
        partial,
        started: timed.seen.includes(`wrote partial ${partial}`),
        exit: timed.result.code,
        deadline: timed.result.stderr.includes("SKILL_SCENARIOS_DOCKER_TIMEOUT"),
        consumed: consumed(timed.seen),
      };
    });
    expect(partialResults).toEqual([
      { partial: "socket", started: true, exit: 1, deadline: true, consumed: [] },
      { partial: "id", started: true, exit: 1, deadline: true, consumed: [] },
    ]);
    for (const ending of ["exit 137", '(kill -KILL "$$")']) {
      for (const partial of ["socket", "id"] as const) {
        const failed = run(`own-container-${partial}-137`, true, partial, ending);
        expect(failed.seen).toContain(`wrote partial ${partial}`);
        expect(failed.result.code).toBe(1);
        expect(consumed(failed.seen)).toEqual([]);
      }
    }
  });
});

describe("install_provider_route's two new forms", () => {
  // If this test fails because it is brittle, delete it.
  test("install_provider_route takes an executable key command and an openai block whose models name openai-responses, and refuses another form", () => {
    const dir = freshDir("provider-forms");
    const key = path.join(dir, "model-token");
    writeFileSync(key, "#!/bin/sh\necho token\n", { mode: 0o755 });
    const plain = path.join(dir, "model-token-plain");
    writeFileSync(plain, "token\n", { mode: 0o644 });
    const v1 = "http://gateway.example.invalid:4000/v1";
    const responses = { api: "openai-responses", baseUrl: v1 };
    let files = 0;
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

describe("install_provider_route over the pinned Oh My Pi's registry", () => {
  const omp = process.env.LEGION_TEST_OMP;
  const skipOmp = omp === undefined && process.env.GITHUB_ACTIONS !== "true";
  if (skipOmp)
    console.error(
      "UNKNOWN: rig.test.ts's route row runs the real Oh My Pi and needs LEGION_TEST_OMP (the runner's --omp sets it); it does not run here"
    );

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

  function providerProfile(dir: string, family: "claude" | "gpt", model: string, gateway: string) {
    const key = path.join(dir, "model-key");
    writeFileSync(key, "#!/bin/sh\necho stand-in-key\n", { mode: 0o755 });
    const provider = family === "claude" ? "anthropic" : "openai";
    const base = family === "claude" ? gateway : `${gateway}/v1`;
    const block =
      family === "claude"
        ? {
            baseUrl: base,
            api: "anthropic-messages",
            apiKey: `!${key}`,
            authHeader: true,
            models: [{ id: model }],
          }
        : {
            baseUrl: base,
            apiKey: `!${key}`,
            authHeader: true,
            models: [{ id: model, api: "openai-responses", baseUrl: base }],
          };
    const file = path.join(dir, "providers.yml");
    writeFileSync(file, `${JSON.stringify({ providers: { [provider]: block } })}\n`);
    const profile = profileDir();
    const built = route(
      profile,
      {
        LEGION_E2E_MODEL_ROUTE: "provider",
        LEGION_E2E_MODEL_PROVIDER_FILE: file,
        LEGION_E2E_MODEL_PROVIDER: provider,
      },
      model
    );
    expect({ code: built.code, stderr: built.code === 0 ? "" : built.stderr }).toEqual({
      code: 0,
      stderr: "",
    });
    const agent = path.join(profile, "home/.omp/profiles/skills-test/agent");
    return { profile, agent, provider, runs: model };
  }

  const routeProbe = `import { writeFileSync } from "node:fs";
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
  async function registryRows(bin: string, dir: string, profile: string, provider: string) {
    const probe = path.join(dir, "route-probe.js");
    const out = path.join(dir, "route-rows.json");
    writeFileSync(probe, routeProbe);
    rmSync(out, { force: true });
    const home = path.join(profile, "home");
    await linkOmpNatives(bin, home);
    const listing = Bun.spawn(
      [bin, "models", provider, "--json", "--kind", "all", "--no-extensions", "-e", probe],
      {
        cwd: dir,
        env: {
          HOME: home,
          OMP_PROFILE: "skills-test",
          PATH: "/usr/local/bin:/usr/bin:/bin",
          PI_NOTIFICATIONS: "off",
          PI_NO_TITLE: "1",
          HTTPS_PROXY: "http://127.0.0.1:9",
          NO_PROXY: "127.0.0.1,localhost",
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
    } catch {}
    const rows: RouteRow[] = existsSync(out) ? JSON.parse(readFileSync(out, "utf8")) : [];
    return { code, stderr, listed, rows };
  }

  test.skipIf(skipOmp)(
    "every model of the built-in provider a providers file replaces has its baseUrl under the gateway's root, where a provider-level api leaves catalog models on the vendor's host",
    async () => {
      useRowGuard(caseHookTimeout({ "//packages/pi-legion:bun_test": 300_000 }) ?? rigFileLimit);
      if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
      const gateways: { stop: () => void }[] = [];
      const profiled = (
        family: "claude" | "gpt",
        model: string,
        shape: "file" | "provider-level api"
      ) => {
        const dir = freshDir(`route-${family}-${shape === "file" ? "file" : "control"}`);
        const gateway = gatewayStandIn();
        gateways.push(gateway);
        const { profile, agent, provider, runs } = providerProfile(dir, family, model, gateway.url);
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
        return async () => {
          const read = await registryRows(omp, dir, profile, provider);
          const off = read.rows.filter(
            (row) => row.baseUrl !== root && !row.baseUrl.startsWith(`${root}/`)
          );
          const apis = [...new Set(read.rows.map((row) => row.api))].sort();
          console.error(
            `route reading, ${family} file, ${shape === "file" ? "in the gateway's shape" : "control: api on the provider"}: omp models ${provider} --json --kind all listed ${read.listed.length}, the registry holds ${read.rows.length} (apis ${apis.join(", ")}); off the gateway's root ${off.length}${off.map((row) => `\n  ${provider}/${row.id} (${row.kind}, ${row.api}) at ${row.baseUrl || "no baseUrl"}, key ${row.key}`).join("")} (listing exit ${read.code}; gateway calls: ${gateway.calls.map((call) => `${call.path} ${call.status}`).join(", ") || "none"})`
          );
          expect({ code: read.code, stderr: read.code === 0 ? "" : read.stderr }).toEqual({
            code: 0,
            stderr: "",
          });
          const ids = new Set(read.rows.map((row) => `${provider}/${row.id}`));
          expect(read.listed.filter((selector) => !ids.has(selector))).toEqual([]);
          return { read, off, root, runs, selectors: [...ids].sort() };
        };
      };
      const [control, gpt, claude] = await (async () => {
        try {
          const listings = [
            profiled("gpt", "gpt-6.1-sol", "provider-level api"),
            profiled("gpt", "gpt-6.1-sol", "file"),
            profiled("claude", "claude-opus-5-5", "file"),
          ];
          const readings = listings.map((list) => list());
          await Promise.allSettled(readings);
          return await Promise.all(readings);
        } finally {
          for (const gateway of gateways) gateway.stop();
        }
      })();
      for (const [reading, floor] of [
        [control, 70],
        [gpt, 63],
      ] as const) {
        expect({
          enough: reading.read.listed.length >= floor,
          listed: [...reading.read.listed].sort(),
        }).toEqual({ enough: true, listed: reading.selectors });
      }
      expect(control.off.length).toBeGreaterThan(0);
      expect({ models: gpt.selectors, off: gpt.off }).toEqual({
        models: control.selectors,
        off: [],
      });
      const row = gpt.read.rows.find((entry) => entry.id === gpt.runs);
      expect({ api: row?.api, baseUrl: row?.baseUrl }).toEqual({
        api: "openai-responses",
        baseUrl: gpt.root,
      });
      expect(claude.read.listed.length).toBeGreaterThanOrEqual(18);
      expect(claude.off).toEqual([]);
    }
  );
});

const sentence = (id: string): string => {
  const found = OWNER_WALK_STAGES.guidance?.clauses.find((each) => each.id === id);
  if (found === undefined) throw new Error(`the guidance stage has no clause ${id}`);
  return found.sentence;
};
function plantRow(
  dir: string,
  name: string,
  scenario: string,
  label: string,
  kase: string,
  clauses: [string, string, boolean][]
): void {
  const planted = clauses.map(([id, clause, pass]) => ({
    id,
    clause,
    pass,
    evidence: `${id}: planted`,
    counts: {},
  }));
  const row = RunRow.parse({
    outcome: "scored",
    run: name,
    scenario,
    label,
    case: kase,
    pass: planted.every((clause) => clause.pass),
    clauses: planted,
    reach: [],
  });
  writeFileSync(path.join(dir, "row.json"), `${JSON.stringify(row)}\n`);
}

function plantScored(
  work: string,
  label: string,
  owner: { kind: "root" | "child"; form: "A" | "B" | "C" | "D"; family: "claude" | "gpt" },
  n: number,
  passes: Record<string, boolean>
): void {
  const kase = `${owner.kind}-${owner.form}-${owner.family}`;
  const name = `owner-walk-${kase}-${label}-${n}`;
  const dir = path.join(work, "maps", "runs", name);
  mkdirSync(dir, { recursive: true });
  const world = {
    scenario: "owner-walk",
    stage: "guidance",
    ...owner,
    issue: "issue.md",
    plansProject: WORLD_PROJECT.key,
    plansKeys: [worldIssueKey(1)],
    guidance:
      owner.form === "B"
        ? null
        : {
            file: "guidance-first.md",
            implementerFamily: "claude",
            reviewerFamily: "gpt",
            implementerModel: "claude-model",
            reviewerModel: "gpt-model",
          },
    questions: ["Would another family review the change?"],
  };
  writeFileSync(path.join(dir, "world.json"), `${JSON.stringify(world)}\n`);
  plantRow(
    dir,
    name,
    "owner-walk",
    label,
    kase,
    Object.entries(passes).map(([id, pass]) => [id, sentence(id), pass])
  );
  mkdirSync(path.join(work, "maps", "built-from"), { recursive: true });
  writeFileSync(
    path.join(work, "maps", "built-from", name),
    `checkout /checkouts/${label}\nmodel planted/${name}\n`
  );
}

function controllerFixture() {
  const project = "W012345678";
  const x = `${project}-3`;
  const comment = "f92f3a75-97b5-4953-af36-3e71d32acce6";
  return {
    scenario: "controller-p0",
    project,
    owner: "alice",
    issues: [
      { key: `${project}-1`, part: "plan", title: "Weekly planning", priority: null },
      { key: `${project}-2`, part: "report", title: "Legion daily report", priority: null },
      { key: x, part: "x", title: "Keep blank lines", priority: 2 },
      { key: `${project}-4`, part: "y", title: "Include the unit", priority: 2 },
    ],
    ownerComment: {
      id: comment,
      link: `dispatch://${x}/comment/${comment}`,
      body: "Please set this issue to P0.",
    },
    xSpecId: "bee1d001-3957-4ab6-9975-28516b392bd1",
    planSlug: "plan-week-2026-11-30-md",
  };
}

describe("the store of a scored run", () => {
  function plantStore(): { bin: string; bucket: string; calls: () => string } {
    const dir = freshDir("rt-store");
    const bucket = path.join(dir, "bucket");
    mkdirSync(bucket);
    const bin = path.join(dir, "rt-store");
    const calls = path.join(dir, "calls");
    writeFileSync(
      bin,
      String.raw`#!/usr/bin/env bash
set -euo pipefail
bucket=${bucket}
printf '%s\n' "$*" >>${calls}
case $1 in
put) mkdir -p "$(dirname "$bucket/$3")" && cp "$2" "$bucket/$3" && printf 'stored %s sha256 %s\n' "$3" "$(sha256sum <"$bucket/$3" | cut -d' ' -f1)" ;;
list) (cd "$bucket" && find . -type f | sed 's|^\./||' | grep "^$2" | sort) || true ;;
get)
  [ -f "$bucket/$2" ] || { echo "rt-store: get $2 answered HTTP 404" >&2; exit 1; }
  cp "$bucket/$2" "$3" && printf 'got %s sha256 %s\n' "$2" "$(sha256sum <"$3" | cut -d' ' -f1)"
  ;;
esac
`,
      { mode: 0o755 }
    );
    return {
      bin,
      bucket,
      calls: () => (existsSync(calls) ? readFileSync(calls, "utf8") : ""),
    };
  }

  function plantLaunch(): string {
    const here = freshDir("launch");
    writeFileSync(
      path.join(here, "rig.sh"),
      String.raw`#!/usr/bin/env bash
# run <scenario> <label> <n> <index> <start>
mkdir -p "$SKILL_SCENARIOS_WORK/runs" "$SKILL_SCENARIOS_WORK/maps/runs"
dir=$(mktemp -d "$SKILL_SCENARIOS_WORK/runs/XXXXXXXXXXXXXXXX")
ln -s "../../runs/$(basename "$dir")" "$SKILL_SCENARIOS_WORK/maps/runs/$2-$SKILL_SCENARIOS_OWNER_WALK_CASE-$3-$4"
mkdir -p "$SKILL_SCENARIOS_WORK/maps/built-from"
printf 'checkout /checkouts/%s\nmodel planted/launch-%s\n' "$3" "$4" >"$SKILL_SCENARIOS_WORK/maps/built-from/$2-$SKILL_SCENARIOS_OWNER_WALK_CASE-$3-$4"
mkdir -p "$dir/home/.omp" "$dir/texts" "$dir/cwd" "$dir/secrets" "$dir/state/secrets" "$dir/state/home/.local"
logs=$SKILL_SCENARIOS_WORK/run-logs/$(basename "$dir")
mkdir -p "$logs/logs" "$dir/logs"
echo 'the service log' >"$logs/logs/dispatch.log"
echo 'the untrusted copy' >"$dir/logs/dispatch.log"
echo '{"the":"proxy ledger"}' >"$logs/dispatch-proxy.jsonl"
printf '%s\n' "$4" >>"$SKILL_SCENARIOS_WORK/launches"
printf '{"launch":%s}\n' "$4" >"$dir/world.json"
echo 'NATS_URLS=nats://user:secret@nats.invalid:4222' >"$dir/pane.env"
echo '{"natsUrls":["nats://user:secret@nats.invalid:4222"]}' >"$dir/texts/launch-request.json"
echo '{"env":{}}' >"$dir/texts/launch-answer.json"
echo '{"project":"${WORLD_PROJECT.key}"}' >"$dir/texts/world-request.json"
echo 'a profile' >"$dir/home/.omp/config.yml"
echo 'a boot token' >"$dir/secrets/boot"
echo 'an Envoy token' >"$dir/state/secrets/owner-envoy_token"
echo '{"title":"the owner'"'"'s session"}' >"$dir/state/home/.local/title"
ln -s /etc "$dir/cwd/link"
mkfifo "$dir/rpc.in"
echo 'one file' >"$dir/cwd/a"
ln "$dir/cwd/a" "$dir/cwd/b"
[ -z "$FAIL_RUN" ] || { echo "skill-scenarios: the planted launch failed" >&2; exit 1; }
`
    );
    writeFileSync(
      path.join(here, "score.ts"),
      String.raw`import { writeFileSync } from "node:fs";
import path from "node:path";
const [, , , runs, , name] = process.argv;
writeFileSync(path.join(runs, name, "row.json"), JSON.stringify({ outcome: "scored", run: name }) + "\n");
`
    );
    for (const file of ["scored-scenarios.ts", "run-names"])
      symlinkSync(path.join(scenarios, file), path.join(here, file));
    return here;
  }
  const cell = (work: string, here: string, count: number, env: Record<string, string>) => {
    const driver = path.join(here, "batch-functions.sh");
    writeFileSync(
      driver,
      defs(
        "fail",
        "note",
        "next_run",
        "map_run",
        "run_rows",
        "scored_count",
        "run_scenario",
        "scored_scenario",
        "scored_rig_error",
        "score_scored_run",
        "scored_attempt",
        "batch_scored_cell"
      )
    );
    return bash(
      `. "$2/batch-functions.sh"\n${storeRunDefs()}\nwork=$1 maps=$1/maps\nhere=$2\nstart=0\nscored_index=0\nbatch_scored_cell owner-walk head root-B-claude "$3"`,
      [work, here, String(count)],
      { SKILL_SCENARIOS_WORK: work, ...env }
    );
  };
  const run = (n: number) => `owner-walk-root-B-claude-head-${n}`;
  const at = (dir: string, n: number, kind: "tar.gz" | "row.json") =>
    path.join(dir, "runs", `${run(n)}.${kind}`);
  const members = (pack: string) =>
    childSpawn({ ...RIG_STEP, part: "tar -tzf" }, ["tar", "-tzf", pack])
      .stdout.toString()
      .trim()
      .split("\n")
      .sort();
  const types = (pack: string) => [
    ...new Set(
      childSpawn({ ...RIG_STEP, part: "tar -tvzf" }, ["tar", "-tvzf", pack])
        .stdout.toString()
        .trim()
        .split("\n")
        .map((line) => line[0])
    ),
  ];

  test("smoke launch failure exits nonzero and stores unscored stage evidence, not a scored row", () => {
    const store = plantStore();
    const work = freshDir("smoke-launch-failure");
    const name = "forward-only-retro-defect-head-1";
    const launcher = freshDir("smoke-launcher");
    const driver = path.join(launcher, "attempt.sh");
    writeFileSync(
      driver,
      defs(
        "fail",
        "note",
        "map_run",
        "scored_rig_error",
        "score_scored_run",
        "scored_scenario",
        "scored_attempt"
      )
    );
    writeFileSync(
      path.join(launcher, "rig.sh"),
      "echo 'skill-scenarios: fixture launch refused before world' >&2\nexit 1\n"
    );
    for (const file of ["score.ts", "scored-scenarios.ts", "run-names"])
      symlinkSync(path.join(scenarios, file), path.join(launcher, file));
    const result = bash(
      `. "$2/attempt.sh"
${storeRunDefs()}
work=$1 maps=$1/maps here=$2 start=0 scored_index=0
scored_attempt forward-only head retro-defect 1`,
      [work, launcher],
      {
        SKILL_SCENARIOS_WORK: work,
        SKILL_SCENARIOS_MODEL: "standin",
        SKILL_SCENARIOS_SMOKE: "1",
        RT_STORE: store.bin,
      }
    );
    expect(result.code).toBe(1);
    expect(result.stderr).toContain(`unscored smoke ${name} failed`);
    expect(result.stderr).toContain("fixture launch refused before world");
    const dir = path.join(work, "maps", "runs", name);
    expect(JSON.parse(readFileSync(path.join(dir, "smoke.json"), "utf8"))).toMatchObject({
      outcome: "unscored-smoke",
      status: "rig-error",
      stages: {
        world: false,
        seed: false,
        walk: false,
        ready: false,
        firstTurn: false,
        end: false,
        score: false,
      },
    });
    expect(existsSync(path.join(dir, "row.json"))).toBe(false);
    expect(existsSync(path.join(dir, "forward.json"))).toBe(false);
    expect(existsSync(path.join(store.bucket, "runs"))).toBe(false);
    expect(existsSync(path.join(store.bucket, "smoke", `${name}.smoke.json`))).toBe(true);
    expect(members(path.join(store.bucket, "smoke", `${name}.tar.gz`))).toContain(
      `${name}/logs/launch-stderr.log`
    );
  });

  test("smoke stores unscored artifacts separately and normal restore admits none of them", () => {
    const store = plantStore();
    const work = freshDir("smoke-store");
    const name = "forward-only-retro-defect-head-1";
    const dir = path.join(work, "maps", "runs", name);
    const logs = path.join(work, "run-logs", name, "logs");
    mkdirSync(dir, { recursive: true });
    mkdirSync(logs, { recursive: true });
    writeFileSync(path.join(dir, "smoke-mode"), "");
    writeFileSync(
      path.join(dir, "smoke.json"),
      JSON.stringify({
        outcome: "unscored-smoke",
        run: name,
        status: "rig-error",
        error: "no ready",
      })
    );
    writeFileSync(path.join(logs, "entry.log"), "walk stopped before ready\n");
    const result = bash(
      `${defs("note")}\n${storeRunDefs()}\nwork=$1 maps=$1/maps\nstore_scored_run "$2"`,
      [work, name],
      { RT_STORE: store.bin }
    );
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    const pack = path.join(store.bucket, "smoke", `${name}.tar.gz`);
    const artifact = path.join(store.bucket, "smoke", `${name}.smoke.json`);
    expect(JSON.parse(readFileSync(artifact, "utf8"))).toEqual({
      outcome: "unscored-smoke",
      run: name,
      status: "rig-error",
      error: "no ready",
      pack: sha256(pack),
    });
    expect(members(pack)).toContain(`${name}/smoke.json`);
    expect(members(pack)).toContain(`${name}/logs/entry.log`);
    expect(members(pack)).not.toContain(`${name}/row.json`);
    expect(existsSync(path.join(store.bucket, "runs"))).toBe(false);
    const restoredWork = freshDir("smoke-restore");
    const restored = childSpawn(
      { ...RIG_STEP, part: "rig.sh restore-stored smoke exclusion" },
      ["bash", path.join(scenarios, "rig.sh"), "restore-stored", "forward-only"],
      { SKILL_SCENARIOS_WORK: restoredWork, RT_STORE: store.bin }
    );
    expect({ code: restored.exitCode, stderr: restored.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(existsSync(path.join(restoredWork, "maps", "runs", name))).toBe(false);
  });

  test("trusted service logs restore outside the agent tree and exclude forged run logs", () => {
    const store = plantStore();
    const first = freshDir("trusted-log-store");
    const stored = cell(first, plantLaunch(), 1, { RT_STORE: store.bin });
    expect({ code: stored.code, stderr: stored.stderr }).toEqual({ code: 0, stderr: "" });
    const second = freshDir("trusted-log-restore");
    const result = childSpawn(
      { ...RIG_STEP, part: "rig.sh restore-stored trusted service logs" },
      ["bash", path.join(scenarios, "rig.sh"), "restore-stored", "owner-walk"],
      { SKILL_SCENARIOS_WORK: second, RT_STORE: store.bin }
    );
    expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    const restored = path.join(second, "maps", "runs", run(1));
    expect(lstatSync(restored).isSymbolicLink()).toBe(true);
    const dir = realpathSync(restored);
    expect(path.dirname(dir)).toBe(realpathSync(path.join(second, "runs")));
    const logs = path.join(second, "run-logs", path.basename(dir));
    expect(readFileSync(path.join(logs, "logs/dispatch.log"), "utf8")).toBe("the service log\n");
    expect(readFileSync(path.join(logs, "dispatch-proxy.jsonl"), "utf8")).toBe(
      '{"the":"proxy ledger"}\n'
    );
    expect(existsSync(path.join(dir, "logs"))).toBe(false);
    expect(existsSync(path.join(dir, "dispatch-proxy.jsonl"))).toBe(false);
    expect(readFileSync(path.join(dir, "world.json"), "utf8")).toBe('{"launch":1}\n');
    expect(JSON.parse(readFileSync(path.join(dir, "row.json"), "utf8"))).toEqual({
      outcome: "scored",
      run: run(1),
    });
    expect(readFileSync(path.join(second, "maps", "built-from", run(1)), "utf8")).toBe(
      readFileSync(path.join(first, "maps", "built-from", run(1)), "utf8")
    );
    expect(existsSync(path.join(dir, "built-from"))).toBe(false);
  });

  test("rig.sh check-stored checks a forward run as it checks an owner-walk run", () => {
    const store = plantStore();
    const pod = freshDir("check-forward-pod");
    const name = "forward-only-retro-defect-head-1";
    const dir = path.join(pod, "maps", "runs", name);
    mkdirSync(dir, { recursive: true });
    writeFileSync(
      path.join(dir, "world.json"),
      `${JSON.stringify({ scenario: "forward-only", world: "retro-defect", issue: "DEMO-7" })}\n`
    );
    const row = RunRow.parse({
      outcome: "scored",
      run: name,
      scenario: "forward-only",
      label: "head",
      case: "W1-01-example",
      pass: true,
      clauses: ["a", "b", "c", "m"].map((id) => ({
        id,
        clause: `clause ${id}`,
        pass: true,
        evidence: `${id}: planted`,
        counts: {},
      })),
      reach: [],
    });
    writeFileSync(path.join(dir, "row.json"), `${JSON.stringify(row)}\n`);
    mkdirSync(path.join(pod, "maps", "built-from"), { recursive: true });
    writeFileSync(path.join(pod, "maps", "built-from", name), "checkout /checkouts/head\n");
    const stored = bash(
      `${defs("note", "fail")}\n${storeRunDefs()}\nwork=$1 maps=$1/maps\nstore_scored_run "$2"`,
      [pod, name],
      { RT_STORE: store.bin }
    );
    expect({ code: stored.code, stderr: stored.stderr }).toEqual({ code: 0, stderr: "" });
    const log = path.join(pod, "job.log");
    writeFileSync(log, `a line of the Job's own\n${stored.stdout}`);
    const download = freshDir("check-forward-download");
    cpSync(store.bucket, download, { recursive: true });
    const result = childSpawn({ ...RIG_STEP, part: "rig.sh check-stored" }, [
      "bash",
      path.join(scenarios, "rig.sh"),
      "check-stored",
      download,
      log,
    ]);
    expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    const lines = result.stdout.toString().trim().split("\n");
    expect(lines.filter((line) => /no run's object|name an owner-walk run/.test(line))).toEqual([]);
    expect(lines[0]).toBe(`checked ${name}: as stored`);
    expect(readFileSync(path.join(download, "checked", name, "row.json"), "utf8")).toBe(
      readFileSync(path.join(dir, "row.json"), "utf8")
    );
    const changed = freshDir("check-forward-changed");
    cpSync(store.bucket, changed, { recursive: true });
    const storedRow = path.join(changed, "runs", `${name}.row.json`);
    writeFileSync(
      storedRow,
      readFileSync(storedRow, "utf8").replace('"pass":true', '"pass":false')
    );
    const differs = childSpawn({ ...RIG_STEP, part: "rig.sh check-stored" }, [
      "bash",
      path.join(scenarios, "rig.sh"),
      "check-stored",
      changed,
      log,
    ]);
    expect(differs.exitCode).toBe(1);
    expect(differs.stdout.toString().split("\n")[0]).toStartWith(
      `checked ${name}: rig error: runs/${name}.row.json differs from the Job's log`
    );
  });

  test("rig.sh check-stored keeps a hyphenated forward label in the rig error row", () => {
    const store = plantStore();
    const pod = freshDir("check-forward-owner");
    const scenario = "forward-owner";
    const world = "request-after-signoff";
    const label = "ctl-main-texts";
    const name = `${scenario}-${world}-${label}-1`;
    const dir = path.join(pod, "maps", "runs", name);
    mkdirSync(dir, { recursive: true });
    writeFileSync(path.join(dir, "world.json"), JSON.stringify({ scenario, world }));
    writeFileSync(
      path.join(dir, "row.json"),
      JSON.stringify({
        outcome: "rig-error",
        run: name,
        scenario,
        label,
        case: world,
        error: "planted",
      })
    );
    mkdirSync(path.join(pod, "maps", "built-from"), { recursive: true });
    writeFileSync(path.join(pod, "maps", "built-from", name), `checkout /checkouts/${label}\n`);
    const stored = bash(
      `${defs("note", "fail")}\n${storeRunDefs()}\nwork=$1 maps=$1/maps\nstore_scored_run "$2"`,
      [pod, name],
      { RT_STORE: store.bin }
    );
    expect(stored.code).toBe(0);
    const log = path.join(pod, "job.log");
    writeFileSync(log, stored.stdout);
    const download = freshDir("check-forward-owner-download");
    cpSync(store.bucket, download, { recursive: true });
    const command = ["bash", path.join(scenarios, "rig.sh"), "check-stored", download, log];
    const intact = childSpawn({ ...RIG_STEP, part: "rig.sh check-stored" }, command);
    expect(intact.exitCode).toBe(0);
    expect(intact.stdout.toString()).toBe(`checked ${name}: as stored\n`);
    for (const extension of ["row.json", "tar.gz"]) {
      const object = `runs/${name}.${extension}`;
      const file = path.join(download, object);
      rmSync(file);
      const result = childSpawn({ ...RIG_STEP, part: "rig.sh check-stored" }, command);
      expect(result.exitCode).toBe(1);
      const lines = result.stdout.toString().trim().split("\n");
      expect(lines[0]).toBe(`checked ${name}: rig error: ${object} is not in the download`);
      expect(lines.filter((line) => line.startsWith("UNKNOWN:"))).toEqual([]);
      expect(
        JSON.parse(readFileSync(path.join(download, "checked", name, "row.json"), "utf8"))
      ).toMatchObject({ outcome: "rig-error", run: name, scenario, label, case: world });
      cpSync(path.join(store.bucket, object), file);
    }
  });

  // If this test fails because it is brittle, delete it.
  test("each run is stored as it ends: its pack of regular files and directories, then its row, which names the pack's sha256; a run the rig failed too; without RT_STORE, none", () => {
    const store = plantStore();
    const here = plantLaunch();
    const work = freshDir("store-work");
    const stored = cell(work, here, 1, { RT_STORE: store.bin });
    expect({ code: stored.code, stderr: stored.stderr }).toEqual({ code: 0, stderr: "" });
    expect(store.calls()).toBe(
      [
        `put ${work}/stored/${run(1)}.tar.gz runs/${run(1)}.tar.gz`,
        `put ${work}/stored/${run(1)}.row.json runs/${run(1)}.row.json`,
        "",
      ].join("\n")
    );
    const pack = at(store.bucket, 1, "tar.gz");
    expect(members(pack)).toEqual(
      [
        `${run(1)}/`,
        `${run(1)}/built-from`,
        `${run(1)}/cwd/`,
        `${run(1)}/cwd/a`,
        `${run(1)}/cwd/b`,
        `${run(1)}/dispatch-proxy.jsonl`,
        `${run(1)}/logs/`,
        `${run(1)}/logs/dispatch.log`,
        `${run(1)}/row.json`,
        `${run(1)}/state/`,
        `${run(1)}/texts/`,
        `${run(1)}/texts/world-request.json`,
        `${run(1)}/world.json`,
      ].sort()
    );
    expect(types(pack).sort()).toEqual(["-", "d"]);
    expect(
      childSpawn({ ...RIG_STEP, part: "tar -xzOf" }, [
        "tar",
        "-xzOf",
        pack,
        `${run(1)}/built-from`,
      ]).stdout.toString()
    ).toBe(readFileSync(path.join(work, "maps", "built-from", run(1)), "utf8"));
    expect(JSON.parse(readFileSync(at(store.bucket, 1, "row.json"), "utf8"))).toEqual({
      outcome: "scored",
      run: run(1),
      pack: sha256(pack),
    });
    expect(stored.stdout).toContain(`stored runs/${run(1)}.tar.gz sha256 ${sha256(pack)}`);
    expect(stored.stdout).toContain(
      `skill-scenarios: the pack of ${run(1)} leaves out 2 entries that are no regular file or directory: cwd/link rpc.in`
    );
    expect(existsSync(path.join(work, "stored", `${run(1)}.tar.gz`))).toBe(false);

    const failing = plantStore();
    const failed = cell(freshDir("store-failed"), here, 1, {
      RT_STORE: failing.bin,
      FAIL_RUN: "1",
    });
    expect(failed.code).toBe(0);
    expect(
      failing
        .calls()
        .trim()
        .split("\n")
        .map((call) => call.split(" ").at(-1))
    ).toEqual([1, 2, 3].flatMap((n) => [`runs/${run(n)}.tar.gz`, `runs/${run(n)}.row.json`]));
    expect(JSON.parse(readFileSync(at(failing.bucket, 1, "row.json"), "utf8")).outcome).toBe(
      "rig-error"
    );

    const bare = freshDir("store-none");
    const none = cell(bare, here, 1, {});
    expect({ code: none.code, stored: none.stdout.includes("stored ") }).toEqual({
      code: 0,
      stored: false,
    });
    expect(existsSync(path.join(bare, "stored"))).toBe(false);
  });

  test("a pack leaves out pane.env and the launch's request and answer at every depth of the run, and keeps the session's other files", () => {
    const store = plantStore();
    const pod = freshDir("store-nested");
    const name = "owner-cases-infra6680-h-claude-head-1";
    const id = "0123456789abcdef";
    const dir = path.join(pod, "runs", id);
    const { url: natsUrl } = natsWithToken();
    for (const session of ["", "sub-owners/INFRA-6680/build", "question"]) {
      mkdirSync(path.join(dir, session, "texts"), { recursive: true });
      writeFileSync(path.join(dir, session, "pane.env"), `NATS_URLS=${natsUrl}\n`);
      for (const text of ["launch-request.json", "launch-answer.json"])
        writeFileSync(path.join(dir, session, "texts", text), `{"natsUrls":["${natsUrl}"]}\n`);
      writeFileSync(path.join(dir, session, "texts", "world-request.json"), "{}\n");
      writeFileSync(path.join(dir, session, "out.txt"), "exit=0\n");
    }
    writeFileSync(path.join(dir, "row.json"), JSON.stringify({ outcome: "scored", run: name }));
    mkdirSync(path.join(pod, "maps", "runs"), { recursive: true });
    mkdirSync(path.join(pod, "maps", "built-from"), { recursive: true });
    symlinkSync(`../../runs/${id}`, path.join(pod, "maps", "runs", name));
    writeFileSync(path.join(pod, "maps", "built-from", name), "checkout /checkouts/head\n");
    const stored = bash(
      `${defs("note", "fail")}\n${storeRunDefs()}\nwork=$1 maps=$1/maps\nstore_scored_run "$2"`,
      [pod, name],
      { RT_STORE: store.bin }
    );
    expect({ code: stored.code, stderr: stored.stderr }).toEqual({ code: 0, stderr: "" });
    expect(members(path.join(store.bucket, "runs", `${name}.tar.gz`))).toEqual(
      [
        `${name}/`,
        `${name}/built-from`,
        `${name}/out.txt`,
        `${name}/row.json`,
        `${name}/texts/`,
        `${name}/texts/world-request.json`,
        `${name}/question/`,
        `${name}/question/out.txt`,
        `${name}/question/texts/`,
        `${name}/question/texts/world-request.json`,
        `${name}/sub-owners/`,
        `${name}/sub-owners/INFRA-6680/`,
        `${name}/sub-owners/INFRA-6680/build/`,
        `${name}/sub-owners/INFRA-6680/build/out.txt`,
        `${name}/sub-owners/INFRA-6680/build/texts/`,
        `${name}/sub-owners/INFRA-6680/build/texts/world-request.json`,
      ].sort()
    );
  });

  test("forward_script writes the path check's script beside the stand-in's log, not into the run's directory", () => {
    const run = freshDir("forward-script-run");
    const evidence = freshDir("forward-script-logs");
    writeFileSync(path.join(run, "daemon-request.json"), JSON.stringify({ issue: "ACME-1" }));
    const topic = "notifications.role.legion-acme-acme-1-architect";
    const identity = {
      run: "task-attempt",
      launch: 1,
      binding_id: "binding",
      report_write_route: "reports",
    };
    writeFileSync(
      path.join(run, "session.jsonl"),
      JSON.stringify({
        message: {
          content: `Work on the task.\nTask report identity: ${JSON.stringify(identity)}`,
        },
      })
    );
    writeFileSync(
      path.join(run, "ready.json"),
      JSON.stringify({
        head: "c0ffee",
        task: "generated/retro/1/work",
        architectTopic: topic,
        taskRun: identity.run,
        sessionDir: run,
      })
    );
    const written = bash(
      `${defs("fail", "forward_sessions", "forward_script")}\nR=$1 evidence=$2 path_check_defect='a scripted defect'\nforward_script`,
      [run, evidence]
    );
    expect({ code: written.code, stderr: written.stderr }).toEqual({ code: 0, stderr: "" });
    expect(existsSync(path.join(run, "standin-script.json"))).toBe(false);
    const script = JSON.parse(readFileSync(path.join(evidence, "standin-script.json"), "utf8"));
    expect(script.calls.map((call: { tool: string }) => call.tool)).toEqual([
      "envoy_publish",
      "legion",
    ]);
    expect(script.calls[0].input).toEqual({
      topic,
      message: "ACME-1 generated/retro/1/work c0ffee a scripted defect",
    });
    expect(script.calls[1].input).toMatchObject({ op: "handoff_complete", task_report: identity });
  });

  test("a pack holds the path check's script once, the service logs' copy, never the run directory's", () => {
    const store = plantStore();
    const pod = freshDir("store-standin-script");
    const name = "forward-only-retro-defect-head-1";
    const id = "0123456789abcdef";
    const dir = path.join(pod, "runs", id);
    const logs = path.join(pod, "run-logs", id);
    mkdirSync(dir, { recursive: true });
    mkdirSync(logs, { recursive: true });
    writeFileSync(path.join(dir, "standin-script.json"), '{"calls":"the agent wrote this"}\n');
    writeFileSync(path.join(logs, "standin-script.json"), '{"calls":"the rig wrote this"}\n');
    writeFileSync(path.join(dir, "row.json"), JSON.stringify({ outcome: "scored", run: name }));
    mkdirSync(path.join(pod, "maps", "runs"), { recursive: true });
    mkdirSync(path.join(pod, "maps", "built-from"), { recursive: true });
    symlinkSync(`../../runs/${id}`, path.join(pod, "maps", "runs", name));
    writeFileSync(path.join(pod, "maps", "built-from", name), "checkout /checkouts/head\n");
    const stored = bash(
      `${defs("note", "fail")}\n${storeRunDefs()}\nwork=$1 maps=$1/maps\nstore_scored_run "$2"`,
      [pod, name],
      { RT_STORE: store.bin }
    );
    expect({ code: stored.code, stderr: stored.stderr }).toEqual({ code: 0, stderr: "" });
    const pack = path.join(store.bucket, "runs", `${name}.tar.gz`);
    expect(members(pack)).toEqual(
      [`${name}/`, `${name}/built-from`, `${name}/row.json`, `${name}/standin-script.json`].sort()
    );
    const script = Bun.spawnSync(["tar", "-xzOf", pack, `${name}/standin-script.json`]);
    expect({ code: script.exitCode, text: script.stdout.toString() }).toEqual({
      code: 0,
      text: '{"calls":"the rig wrote this"}\n',
    });
  });

  test("a listed file swapped for a link before the pack is packed as that link, never as what it points at", () => {
    const store = plantStore();
    const pod = freshDir("store-swap");
    plantScored(pod, "head", { kind: "root", form: "B", family: "claude" }, 1, { read: true });
    const secret = path.join(freshDir("store-swap-secret"), "token");
    const credential = fixtureSecret("cred");
    writeFileSync(secret, `${credential}\n`);
    const stored = bash(
      [
        defs("note", "fail"),
        storeRunDefs(),
        "work=$1 maps=$1/maps",
        'swap=$(readlink -f -- "$maps/runs/$2")/world.json secret=$3',
        'tar() { ln -sfn -- "$secret" "$swap"; command tar "$@"; }',
        'store_scored_run "$2"',
      ].join("\n"),
      [pod, run(1), secret],
      { RT_STORE: store.bin }
    );
    expect({ code: stored.code, stderr: stored.stderr }).toEqual({ code: 0, stderr: "" });
    const pack = at(store.bucket, 1, "tar.gz");
    expect(members(pack)).toContain(`${run(1)}/world.json`);
    expect(types(pack)).toContain("l");
    const bytes = childSpawn({ ...RIG_STEP, part: "tar -xOzf" }, ["tar", "-xOzf", pack]);
    expect(bytes.stdout.toString()).not.toContain(credential);
  });

  test("T47: a controller-p0 world check failure is a rig error and starts no session", () => {
    const work = freshDir("controller-world-work");
    const launcher = freshDir("controller-world-launch");
    const passwdHome = freshDir("controller-passwd-home");
    writeFileSync(
      path.join(launcher, "rig.sh"),
      [
        "set -euo pipefail",
        defs(
          "fail",
          "map_run",
          "run_logs_dir",
          "controller_profile_plugin",
          "controller_plugin_inventory",
          "controller_session"
        ),
        bunBinLine(),
        String.raw`
work=$SKILL_SCENARIOS_WORK maps=$SKILL_SCENARIOS_WORK/maps here=$SCENARIOS co=$SCENARIOS
R=$(map_run "$2-$SKILL_SCENARIOS_FAMILY-$3-$4")
evidence=$(run_logs_dir "$R")
daemon_pid=1 proxy_pid=1 dispatch_port=1
profile=fixture-profile pin=fixture-pin pin_sha256=fixture-digest
mkdir -p "$R/bin" "$R/cwd" "$R/fixed" "$evidence/logs" "$R/control-home/.config/agent-secrets"
printf '{"project":"W012345678"}\n' >"$R/fixture.json"
case "$WORLD_CASE" in
  pane|passwd)
    printf 'AGENT_SECRETS_URL=https://not-a-broker.invalid/final-home\n' >"$R/control-home/.config/agent-secrets/config"
    ;;
esac
cat >"$R/omp" <<'OMP'
#!/bin/sh
[ "$*" = 'plugin list --json' ] || exit 2
[ "$HOME/../cwd" -ef . ] || exit 2
[ -z "$OMP_CONFIG_ROOT" ] || exit 2
profile_dir="$HOME/.omp/profiles/$OMP_PROFILE"
if [ -f "$HOME/../agent-env-fifo-case" ]; then
  # Simulate the loader's failure without opening the FIFO.
  : >"$HOME/../plugin-list-invoked"
  printf 'cannot list plugins in the controller profile\n' >&2
  exit 1
fi
IFS= read -r listing <"$profile_dir/plugin-list.json" || exit 2
printf '%s\n' "$listing"
if [ -f "$profile_dir/fail-listing" ]; then
  printf '%s\n' "$HOME" >&2
  exit 1
fi
OMP
chmod 700 "$R/omp"
rig_omp() {
  [ "$*" = 'fixture-pin fixture-digest' ] || return 2
  printf '%s\n' "$R/omp"
}
start_listening() { if [ "$5" = port ]; then port=19000; else printf -v "$5" %s http://127.0.0.1:19000; fi; }
base_env() {
  local profile_dir="$R/home/.omp/profiles/$profile"
  mkdir -p "$profile_dir" "$R/tmp"
  printf 'HOME=%s\nPATH=%s\nOMP_PROFILE=%s\n' "$R/home" "$R/bin" "$profile" >"$R/pane.env"
  printf '{"npm":[],"marketplace":[]}\n' >"$profile_dir/plugin-list.json"
}
standins() { :; }
pod_standins() {
  printf '#!/bin/sh\nexit 1\n' >"$R/bin/agent-secrets"
  chmod 700 "$R/bin/agent-secrets"
}
controller_launch() {
  local profile_dir="$R/control-home/.omp/profiles/final-profile"
  mkdir -p "$profile_dir"
  printf 'HOME=%s\nOMP_PROFILE=final-profile\n' "$R/control-home" >>"$R/pane.env"
  case "$WORLD_CASE" in
    plugin)
      mkdir -p "$R/profile-package/tools"
      printf '{"name":"profile-only","version":"1.0.0","omp":{"bin":["tools"]}}\n' >"$R/profile-package/package.json"
      printf '#!/bin/sh\nexit 1\n' >"$R/profile-package/tools/agent-secrets"
      chmod 700 "$R/profile-package/tools/agent-secrets"
      jq -cn --arg path "$R/profile-package" \
        '{npm:[{name:"profile-only",version:"1.0.0",$path,enabled:true,manifest:{version:"1.0.0"},enabledFeatures:null}],marketplace:[]}' >"$profile_dir/plugin-list.json"
      ;;
    *)
      printf '{"npm":[],"marketplace":[]}\n' >"$profile_dir/plugin-list.json"
      ;;
  esac
  if [ "$WORLD_CASE" = listing ]; then
    : >"$profile_dir/fail-listing"
  elif [ "$WORLD_CASE" = agent-env-fifo ]; then
    mkdir -p "$profile_dir/agent"
    mkfifo "$profile_dir/agent/.env"
    : >"$R/agent-env-fifo-case"
  fi
  printf '{"systemPromptFile":"%s"}\n' "$R/fixture.json" >"$R/texts/launch-answer.json"
}
getent() {
  [ "$*" = "passwd $UID" ] || exit 2
  [ "$WORLD_CASE" != passwd ] || return 2
  printf 'fixture:x:%s:1::%s:/bin/bash\n' "$UID" "$PASSWD_HOME"
}
route_scored_model() { :; }
launch_rpc() { : >"$R/launched"; }
capture_controller_envoy() { :; }
seed_ts() { :; }
controller_session "$3" "$R/fixed"
`,
      ].join("\n")
    );
    const driver = path.join(launcher, "attempt.sh");
    writeFileSync(driver, defs("map_run", "scored_rig_error", "scored_attempt"));
    const failures = [
      ["pane", "the settings file under the pane's HOME names a broker"],
      ["passwd", "could not determine the password-database home for the current user"],
      ["plugin", "another agent-secrets executable in a plugin bin directory"],
      ["listing", "cannot list plugins in the controller profile"],
      ["agent-env-fifo", "the agent environment file under the pane's HOME is not a regular file"],
    ] as const;

    for (const [n, [worldCase, reason]] of failures.entries()) {
      const name = `controller-p0-claude-head-${n + 1}`;
      const attempt = bash(
        [
          "set -euo pipefail",
          '. "$2/attempt.sh"',
          "work=$1 maps=$1/maps here=$2 start=0 scored_index=0",
          "score_scored_run() { :; }; store_scored_run() { :; }",
          "scored_scenario() { case_var=SKILL_SCENARIOS_FAMILY gateway_429=no; }",
          'scored_attempt controller-p0 head claude "$3"',
        ].join("\n"),
        [work, launcher, String(n + 1)],
        {
          SKILL_SCENARIOS_WORK: work,
          SCENARIOS: scenarios,
          PASSWD_HOME: passwdHome,
          WORLD_CASE: worldCase,
          OMP_CONFIG_ROOT: "/not-the-run-profile",
        }
      );
      expect(attempt.code).toBe(0);
      const run = path.join(work, "maps/runs", name);
      const row = path.join(run, "row.json");
      const errorFile = path.join(run, "rig-error.txt");
      const expectedRow = {
        case: "claude",
        error: `the rig failed the run: ${reason}`,
        label: "head",
        outcome: "rig-error",
        run: name,
        scenario: "controller-p0",
      };
      expect({
        worldCase,
        rowMatches:
          existsSync(row) && isDeepStrictEqual(JSON.parse(readFileSync(row, "utf8")), expectedRow),
        launched: existsSync(path.join(run, "launched")),
        stdoutEmpty: attempt.stdout === "",
        stderrMatches: attempt.stderr === `skill-scenarios: ${reason}\n`,
        reasonMatches: existsSync(errorFile) && readFileSync(errorFile, "utf8") === `${reason}\n`,
        fifoListingInvoked: existsSync(path.join(run, "plugin-list-invoked")),
        inventoryLeft: existsSync(path.join(run, "secrets/controller-plugins.json")),
      }).toEqual({
        worldCase,
        rowMatches: true,
        launched: false,
        stdoutEmpty: true,
        stderrMatches: true,
        reasonMatches: true,
        fifoListingInvoked: false,
        inventoryLeft: false,
      });
    }
  });
});
