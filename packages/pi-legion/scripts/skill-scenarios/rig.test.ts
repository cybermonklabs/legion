import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  appendFileSync,
  chmodSync,
  cpSync,
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { homedir } from "node:os";
import path from "node:path";
import { isDeepStrictEqual } from "node:util";
import {
  type Cleanup,
  call,
  messageStream,
  serveStandin,
} from "@legion/pi-shared/test/omp-harness";
import { linkOmpNatives } from "@legion/pi-shared/test/omp-natives";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { hostTool, skipWithout } from "@legion/test-fixtures/host-tools";
import { fileLimit } from "@legion/test-fixtures/row-clock";
import { z } from "zod";
import { rowWaits } from "../../../../scripts/e2e/lib/row-waits";
import { scriptAssignments, scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { MODEL_STANDIN_MESSAGE } from "./model-standin";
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
import { LaunchRequest, RunRow } from "./scored-runs-contracts";
import { JUDGE_OMP, RIG_STEP, rowLimit } from "./test-limit";
import { mountsOf } from "./visible-world";

const WORLD_VARS = `worker_repo=${RIG_WORLD.repository} worker_base=${RIG_WORLD.defaultBranch} world_project=${WORLD_PROJECT.key} worker_login='${RIG_WORLD.botLogin}'`;

rowWaits(
  fileLimit(Math.max(rowLimit(RIG_STEP, RIG_STEP, RIG_STEP, RIG_STEP), rowLimit(JUDGE_OMP)))
);

const root = path.resolve(import.meta.dir, "../../../..");
const fn = scriptFunctions(
  path.join(import.meta.dir, "rig.sh"),
  path.join(import.meta.dir, "owner-cases.sh")
);
const assignment = scriptAssignments(path.join(import.meta.dir, "rig.sh"));

function viewOf(text: string) {
  const others: string[] = [];
  const binds = mountsOf(text.split("\n").filter(Boolean), others).flatMap(
    ({ mode, source, dest }) => (source === undefined ? [] : [{ mode, source, dest }])
  );
  return { binds, others };
}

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

const { work, callerPath, childEnv, childSpawn, bash, freshDir } = useRigShell(import.meta.file);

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
const AUDIENCE = "gateway-audience.example";
const GATEWAY = "http://gateway.internal.example:4000";
const IDENTITY_TOKEN = "rig-test-identity-token";
const METADATA_CALL = [
  "-fsS",
  "--max-time",
  "8",
  "-H",
  "Metadata-Flavor: Google",
  `http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity?audience=${AUDIENCE}&format=full`,
];
function stubCurl(renews = false): { dir: string; calls: () => string[][] } {
  const dir = freshDir("stub-curl");
  const record = path.join(dir, "calls");
  writeFileSync(
    path.join(dir, "curl"),
    [
      "#!/bin/bash",
      `printf '%s\\n' "$@" "" >>${JSON.stringify(record)}`,
      `if [ -e ${JSON.stringify(path.join(dir, "fail"))} ]; then`,
      "  echo 'curl: (28) Connection timed out after 8001 milliseconds' >&2",
      "  exit 28",
      "fi",
      renews
        ? `printf '%s-%s' ${IDENTITY_TOKEN} "$(grep -c '^$' ${JSON.stringify(record)})"`
        : `printf %s ${IDENTITY_TOKEN}`,
      "",
    ].join("\n"),
    { mode: 0o755 }
  );
  return {
    dir,
    calls: () =>
      existsSync(record)
        ? readFileSync(record, "utf8")
            .split("\n\n")
            .filter(Boolean)
            .map((call) => call.split("\n"))
        : [],
  };
}
const idTokenEnv = (curl: string) => ({
  LEGION_E2E_MODEL_ROUTE: "id-token",
  LEGION_E2E_MODEL_AUDIENCE: AUDIENCE,
  LEGION_E2E_MODEL_BASE_URL: GATEWAY,
  PATH: `${curl}:${callerPath}`,
});
const ModelsFile = z.object({
  providers: z.object({ anthropic: z.object({ baseUrl: z.string(), apiKey: z.string() }) }),
});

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

  // If this test fails because it is brittle, delete it.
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

  function idTokenProfile() {
    const dir = profileDir();
    const curl = stubCurl();
    expect(route(dir, idTokenEnv(curl.dir)).code).toBe(0);
    const command = path.join(dir, "model-key/anthropic-key");
    const call = () =>
      childSpawn({ ...RIG_STEP, part: "the id-token route's key command" }, [command], {
        PATH: `${curl.dir}:${callerPath}`,
        LEGION_ROLE: "implementer",
      });
    const outcomes = () =>
      readFileSync(path.join(dir, "key/anthropic-key.calls"), "utf8")
        .trim()
        .split("\n")
        .map((line) => line.split("\t")[4]);
    return { dir, curl, command, call, outcomes };
  }

  test("the id-token route's key command prints the metadata server's identity token for its audience and records served", () => {
    const { dir, curl, command, call, outcomes } = idTokenProfile();
    const models = path.join(dir, "home/.omp/profiles/skills-test/agent/models.yml");
    expect(
      ModelsFile.parse(Bun.YAML.parse(readFileSync(models, "utf8"))).providers.anthropic
    ).toEqual({ baseUrl: GATEWAY, apiKey: `!exec ${command}` });
    const served = call();
    expect({ code: served.exitCode, out: served.stdout.toString() }).toEqual({
      code: 0,
      out: `${IDENTITY_TOKEN}\n`,
    });
    expect(curl.calls().at(-1)).toEqual(METADATA_CALL);
    expect(outcomes()).toEqual(["served"]);
  });

  test("the id-token route's key command prints nothing and records failed when the metadata call fails", () => {
    const { curl, call, outcomes } = idTokenProfile();
    writeFileSync(path.join(curl.dir, "fail"), "");
    const failed = call();
    expect({ code: failed.exitCode, out: failed.stdout.toString() }).toEqual({ code: 1, out: "" });
    expect(curl.calls().at(-1)).toEqual(METADATA_CALL);
    expect(outcomes()).toEqual(["failed"]);
  });
});

describe("install-key-file-model-route.sh's key source", () => {
  function install(args: string[], curl: string) {
    const dir = freshDir("key-source");
    mkdirSync(path.join(dir, "home/.omp"), { recursive: true });
    const result = childSpawn(
      { ...RIG_STEP, part: "install-key-file-model-route.sh" },
      [
        "bash",
        path.join(root, "scripts/e2e/lib/install-key-file-model-route.sh"),
        "--profile",
        "probe",
        "--home",
        path.join(dir, "home"),
        "--dest",
        path.join(dir, "key"),
        "--key-dir",
        path.join(dir, "model-key"),
        ...args,
      ],
      { PATH: `${curl}:${callerPath}` }
    );
    return {
      code: result.exitCode,
      stderr: result.stderr.toString(),
      wrote: ["key", "model-key", "home/.omp/profiles"].filter((name) =>
        existsSync(path.join(dir, name))
      ),
    };
  }

  test.each([
    ["--key-file and --id-token-audience both", ["file", "audience", "base"], "give one"],
    [
      "neither --key-file nor --id-token-audience",
      ["base"],
      "--key-file or --id-token-audience is required",
    ],
    [
      "--id-token-audience without --base-url",
      ["audience"],
      "--id-token-audience needs --base-url",
    ],
  ] as const)("the installer refuses %s and writes nothing", (_, given, refusal) => {
    const curl = stubCurl();
    const args = given.flatMap((option) =>
      option === "file"
        ? ["--key-file", keyFile(0o600)]
        : option === "audience"
          ? ["--id-token-audience", AUDIENCE]
          : ["--base-url", GATEWAY]
    );
    const refused = install(args, curl.dir);
    expect({ code: refused.code, wrote: refused.wrote, calls: curl.calls() }).toEqual({
      code: 2,
      wrote: [],
      calls: [],
    });
    expect(refused.stderr).toContain(refusal);
  });

  test("the installer takes --id-token-audience with --base-url, and --key-file alone", () => {
    const curl = stubCurl();
    const token = install(["--id-token-audience", AUDIENCE, "--base-url", GATEWAY], curl.dir);
    expect({ code: token.code, wrote: token.wrote }).toEqual({
      code: 0,
      wrote: ["key", "model-key", "home/.omp/profiles"],
    });
    expect(curl.calls()).toEqual([METADATA_CALL]);
    const file = install(["--key-file", keyFile(0o600)], curl.dir);
    expect({ code: file.code, wrote: file.wrote }).toEqual({
      code: 0,
      wrote: ["key", "model-key", "home/.omp/profiles"],
    });
    expect(curl.calls()).toEqual([METADATA_CALL]);
  });
});

const pinDigest = "5".repeat(64);
function profileCheckout(): string {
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
// A label tree at an older commit carries an older route installer, so the rig must route with its own.
function labelCheckout(): string {
  const co = profileCheckout();
  writeFileSync(
    path.join(co, "scripts/e2e/lib/install-key-file-model-route.sh"),
    'echo "the label\'s own route installer ran" >&2\nexit 1\n'
  );
  return co;
}
const routeEnv = () => ({
  LEGION_E2E_MODEL_ROUTE: "key-file",
  LEGION_E2E_ANTHROPIC_KEY_FILE: keyFile(0o600),
});
const keyRoutes = [
  ["key-file", routeEnv],
  ["id-token", () => idTokenEnv(stubCurl().dir)],
] as const;
const profileFunctions = [
  "fail",
  "label_dir",
  "on_exit",
  "drop_unready_keys",
  "install_model_route",
  "route_model_line",
  "worker_omp_digest",
  "cmd_profile",
];

describe("a setup that fails after install_model_route", () => {
  const RoutedConfig = z.object({
    enabledModels: z.array(z.string()),
    defaultThinkingLevel: z.string().optional(),
    modelRoles: z.record(z.string(), z.string()),
  });
  const defaultRole = (dir: string, profile: string) =>
    RoutedConfig.parse(
      Bun.YAML.parse(
        readFileSync(path.join(dir, "home/.omp/profiles", profile, "agent/config.yml"), "utf8")
      )
    ).modelRoles.default;
  const modelLines = (P: string) =>
    readFileSync(path.join(P, "built-from"), "utf8")
      .split("\n")
      .filter((line) => line.startsWith("model "));

  test.each(keyRoutes)(
    "%s: cmd_profile removes the label's model-key and marks nothing ready; a ready profile runs LEGION_E2E_MODEL, else claude-opus-4-8, and its built-from names that model",
    (_, env) => {
      const work = freshDir("route-work");
      const script = [
        "set -euo pipefail",
        assignment("route_model_id"),
        ...profileFunctions.map(fn),
        "checkout_commit() { printf 'fixture parents=base\\n'; }",
        "install_superpowers() { fail 'the superpowers probe failed'; }",
        'work=$1 maps=$1/maps root=$3; cmd_profile probe "$2"',
      ].join("\n");
      const failed = bash(script, [work, labelCheckout(), root], {
        ...env(),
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
        [kept, labelCheckout(), root],
        {
          ...env(),
          SKILL_SCENARIOS_SUPERPOWERS: "set",
        }
      );
      expect({ code: ok.code, stderr: ok.stderr }).toEqual({ code: 0, stderr: "" });
      const keptProfile = realpathSync(path.join(kept, "maps/profiles/probe"));
      expect(existsSync(path.join(keptProfile, "model-key/anthropic-key"))).toBe(true);
      expect(existsSync(path.join(keptProfile, "ready"))).toBe(true);
      expect(readFileSync(path.join(keptProfile, "pin-sha256"), "utf8")).toBe(`${pinDigest}\n`);
      expect({
        role: defaultRole(keptProfile, "skills"),
        lines: modelLines(keptProfile),
      }).toEqual({
        role: "anthropic/claude-opus-4-8",
        lines: ["model anthropic/claude-opus-4-8"],
      });

      const named = freshDir("route-work");
      const modelled = bash(
        script.replace("fail 'the superpowers probe failed'", ":"),
        [named, labelCheckout(), root],
        {
          ...env(),
          LEGION_E2E_MODEL: "anthropic/claude-opus-5-6",
          LEGION_E2E_MODEL_THINKING: "xhigh",
        }
      );
      expect({ code: modelled.code, stderr: modelled.stderr }).toEqual({ code: 0, stderr: "" });
      const namedProfile = realpathSync(path.join(named, "maps/profiles/probe"));
      const config = RoutedConfig.parse(
        Bun.YAML.parse(
          readFileSync(
            path.join(namedProfile, "home/.omp/profiles/skills/agent/config.yml"),
            "utf8"
          )
        )
      );
      expect(config.enabledModels).toEqual(["anthropic/claude-opus-5-6"]);
      expect(config.defaultThinkingLevel).toBe("xhigh");
      expect(Object.keys(config.modelRoles)).toEqual(
        expect.arrayContaining([
          "default",
          "smol",
          "slow",
          "vision",
          "plan",
          "commit",
          "tiny",
          "memory",
          "task",
          "advisor",
          "widget",
          "review",
          "oracle",
          "deep",
        ])
      );
      expect([...new Set(Object.values(config.modelRoles))]).toEqual([
        "anthropic/claude-opus-5-6:xhigh",
      ]);
      expect(modelLines(namedProfile)).toEqual(["model anthropic/claude-opus-5-6"]);
      expect(readFileSync(path.join(namedProfile, "built-from"), "utf8").split("\n")).toContain(
        "thinking xhigh"
      );
    }
  );

  const judgeProfiles = [
    "set -euo pipefail",
    ...["fail", "on_exit", "drop_unready_keys", "judge_profiles"].map(fn),
    "checkout_commit() { printf 'fixture parents=base\\n'; }",
    "root=$1; work=$2; judge_model=fixture; judge_thinking=high; judge_profiles",
  ].join("\n");
  test.each(keyRoutes)(
    "%s: judge_profiles removes both profiles' model-key and marks nothing ready, and subject model and thinking overrides leave the judge unchanged",
    (route, env) => {
      const work = freshDir("judge-route-work");
      const script = [
        fn("install_model_route").replace("install_model_route()", "installed_route()"),
        'install_model_route() { [ "$2" != judge-bare ] || { echo "no route for bare" >&2; return 1; }; installed_route "$@"; }',
        judgeProfiles,
      ].join("\n");
      const failed = bash(script, [profileCheckout(), work], {
        ...env(),
        LEGION_E2E_MODEL: "anthropic/claude-opus-5-6",
        LEGION_E2E_MODEL_THINKING: "xhigh",
      });
      expect(failed.code).toBe(1);
      expect(failed.stderr).toContain(`the judge's model route (${route}) could not be installed`);
      const dir = path.join(work, "judge-profiles");
      expect(readFileSync(path.join(dir, "bare/install.log"), "utf8")).toBe("no route for bare\n");
      expect(existsSync(path.join(dir, "ste/home/.omp/profiles/judge-ste/agent/models.yml"))).toBe(
        true
      );
      expect(defaultRole(path.join(dir, "ste"), "judge-ste")).toBe("anthropic/claude-opus-4-8");
      const config = RoutedConfig.parse(
        Bun.YAML.parse(
          readFileSync(path.join(dir, "ste/home/.omp/profiles/judge-ste/agent/config.yml"), "utf8")
        )
      );
      expect(Object.values(config.modelRoles)).not.toContain("anthropic/claude-opus-5-6:xhigh");
      expect(config.defaultThinkingLevel).not.toBe("xhigh");
      expect(existsSync(path.join(dir, "ste/model-key"))).toBe(false);
      expect(existsSync(path.join(dir, "bare/model-key"))).toBe(false);
      expect(existsSync(path.join(dir, "ready"))).toBe(false);
    }
  );
});

describe("an artifact-backed profile", () => {
  const OMP_STUB = `#!/usr/bin/env bash
set -eu
profile_dir=$HOME/.omp/profiles/$OMP_PROFILE
case "$1 $2" in
"plugin install")
  name=$(jq -r .name "$3/package.json")
  mkdir -p "$profile_dir/plugins/node_modules/\${name%/*}"
  ln -sfn "$3" "$profile_dir/plugins/node_modules/$name" ;;
"plugin list")
  shopt -s nullglob
  for link in "$profile_dir"/plugins/node_modules/@*/*; do
    jq -c --arg path "$link" '{name, version, enabled: true, path: $path}' "$link/package.json"
  done | jq -s '{npm: ., marketplace: []}' ;;
*) exit 64 ;;
esac
`;
  const PACKAGES = { "pi-envoy": "envoy", "pi-legion": "legion" } as const;
  const TEMPLATE = "A captured root architect's composed template.\n";

  function treeDigest(base: string, ...dirs: string[]): string {
    const files: string[] = [];
    const walk = (at: string) => {
      for (const entry of readdirSync(path.join(base, at), { withFileTypes: true })) {
        const named = `${at}/${entry.name}`;
        if (entry.isDirectory()) walk(named);
        else if (entry.isFile()) files.push(named);
      }
    };
    for (const dir of dirs) walk(dir);
    const lines = files
      .sort((a, b) => Buffer.compare(Buffer.from(a), Buffer.from(b)))
      .map((file) => `${sha256(path.join(base, file))}  ${file}\n`);
    return createHash("sha256").update(lines.join("")).digest("hex");
  }

  interface StagedArtifacts {
    dir: string;
    co: string;
    tools: string;
    file: string;
    template: string;
  }

  function staged(): StagedArtifacts {
    const dir = freshDir("artifact-profile");
    const co = profileCheckout();
    cpSync(
      path.join(root, "scripts/e2e/lib/install-plugin-profile.sh"),
      path.join(co, "scripts/e2e/lib/install-plugin-profile.sh")
    );
    const plugins: Record<string, object> = {};
    for (const [pkg, entry] of Object.entries(PACKAGES)) {
      const name = `@sjawhar/${pkg}`;
      mkdirSync(path.join(co, "packages", pkg, "dist"), { recursive: true });
      writeFileSync(
        path.join(co, "packages", pkg, "package.json"),
        JSON.stringify({ name, version: "99.0.0", omp: { extensions: [`dist/${entry}.js`] } })
      );
      writeFileSync(
        path.join(co, "packages", pkg, "dist", `${entry}.js`),
        `export const behaviour = "the checkout's ${pkg}";\n`
      );
      const shipped = path.join(dir, "shipped", pkg);
      mkdirSync(path.join(shipped, "dist"), { recursive: true });
      writeFileSync(
        path.join(shipped, "package.json"),
        JSON.stringify({ name, version: "0.0.1", omp: { extensions: [`dist/${entry}.js`] } })
      );
      writeFileSync(
        path.join(shipped, "dist", `${entry}.js`),
        `export const behaviour = "the shipped ${pkg} 0.0.1";\n`
      );
      plugins[pkg] = {
        root: shipped,
        name,
        version: "0.0.1",
        digest: treeDigest(shipped, "."),
        source: "a fixture worker image",
      };
    }
    const template = path.join(dir, "captured/composed/architect-1.md");
    mkdirSync(path.dirname(template), { recursive: true });
    writeFileSync(template, TEMPLATE);
    const tools = path.join(dir, "tools");
    mkdirSync(path.join(tools, "omp-build/bin"), { recursive: true });
    writeFileSync(path.join(tools, "omp-build/bin/omp"), OMP_STUB, { mode: 0o755 });
    writeFileSync(
      path.join(tools, "mise"),
      `#!/bin/sh\ncase $1 in\nwhere) echo ${JSON.stringify(path.join(tools, "omp-build"))} ;;\nx) shift; while [ "$1" != -- ]; do shift; done; shift; exec "$@" ;;\n*) exit 64 ;;\nesac\n`,
      { mode: 0o755 }
    );
    const provenance = {
      daemon: { revision: "d".repeat(40), workerImage: "sha256:fixture" },
      plugins,
      roles: {
        catalog: "c".repeat(64),
        templates: { "architect-root": { path: template, sha256: sha256(template) } },
      },
    };
    const file = path.join(dir, "provenance.json");
    writeFileSync(file, `${JSON.stringify(provenance)}\n`);
    return { dir, co, tools, file, template };
  }

  function profiled(work: string, { co, tools, file }: StagedArtifacts) {
    return bash(
      [
        "set -euo pipefail",
        assignment("route_model_id"),
        ...[...profileFunctions, "tree_digest", "profile_artifacts"].map(fn),
        "checkout_commit() { printf 'fixture parents=base\\n'; }",
        `here=${JSON.stringify(import.meta.dir)} root=${JSON.stringify(root)}`,
        'work=$1 maps=$1/maps; cmd_profile prod "$2" --artifacts "$3"',
      ].join("\n"),
      [work, co, file],
      { ...routeEnv(), PATH: `${tools}:${callerPath}` }
    );
  }

  function launched(P: string, world: object) {
    const R = freshDir("artifact-launch");
    const services = path.join(R, "services-env");
    writeFileSync(
      services,
      "ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=nats://127.0.0.1:4222\nENVOY_TOKEN_FILE=/rig/envoy-token\n"
    );
    ownerWorld(R);
    writeFileSync(path.join(R, "world-request.json"), JSON.stringify(world));
    return bash(
      `${["fail", "service_value", "launch_request"].map(fn).join("\n")}\nR=$1 services_env=$2 P=$3\nlaunch_request "$R/world-request.json" "$R/world-answer.json" http://127.0.0.1:1`,
      [R, services, P]
    );
  }

  test("rig.sh profile --artifacts loads the shipped roots' behaviour where the checkout's differs, records their digests, and launches the captured role template", async () => {
    const fixture = staged();
    const work = freshDir("artifact-work");
    const built = profiled(work, fixture);
    expect({ code: built.code, stderr: built.stderr }).toEqual({ code: 0, stderr: "" });
    const P = realpathSync(path.join(work, "maps/profiles/prod"));
    expect(existsSync(path.join(P, "ready"))).toBe(true);
    for (const [pkg, entry] of Object.entries(PACKAGES)) {
      const loaded = path.join(
        P,
        "home/.omp/profiles/skills/plugins/node_modules/@sjawhar",
        pkg,
        "dist",
        `${entry}.js`
      );
      expect((await import(loaded)).behaviour).toBe(`the shipped ${pkg} 0.0.1`);
    }
    const lines = readFileSync(path.join(P, "built-from"), "utf8").trimEnd().split("\n");
    expect(lines).toEqual(
      expect.arrayContaining([
        `artifacts ${sha256(fixture.file)}`,
        `daemon ${"d".repeat(40)}`,
        `plugin pi-envoy @sjawhar/pi-envoy@0.0.1 ${treeDigest(path.join(fixture.dir, "shipped/pi-envoy"), ".")}`,
        `plugin pi-legion @sjawhar/pi-legion@0.0.1 ${treeDigest(path.join(fixture.dir, "shipped/pi-legion"), ".")}`,
        `skills ${treeDigest(P, "pi-envoy", "pi-legion")}`,
        `role-template architect-root ${sha256(fixture.template)}`,
        "model anthropic/claude-opus-4-8",
      ])
    );
    expect(lines.filter((line) => line.startsWith("skills "))).toHaveLength(1);

    const owner = launched(P, {
      project: WORLD_PROJECT.key,
      repository: "example/csv-importer",
      defaultBranch: "main",
      issues: [{ key: worldIssueKey(4), tree: worldIssueKey(4) }],
      subject: worldIssueKey(4),
      role: "architect",
    });
    expect({ code: owner.code, stderr: owner.stderr }).toEqual({ code: 0, stderr: "" });
    const request = LaunchRequest.parse(JSON.parse(owner.stdout));
    expect(request.rolePromptPaths?.map((file) => readFileSync(file, "utf8"))).toEqual([TEMPLATE]);
    expect(request.rolePromptPaths?.every((file) => file.startsWith(`${P}/`))).toBe(true);

    const child = launched(P, {
      project: WORLD_PROJECT.key,
      repository: "example/csv-importer",
      defaultBranch: "main",
      issues: [{ key: worldIssueKey(5), tree: worldIssueKey(4) }],
      subject: worldIssueKey(5),
      role: "architect",
    });
    expect(child.code).not.toBe(0);
    expect(child.stderr).toContain("architect-child");
  });

  test("rig.sh profile --artifacts fails, and marks nothing ready, where a root or a template differs from its recorded digest", () => {
    for (const change of ["root", "template"] as const) {
      const fixture = staged();
      if (change === "root")
        writeFileSync(path.join(fixture.dir, "shipped/pi-legion/dist/late.js"), "late\n");
      else writeFileSync(fixture.template, "Edited later.\n");
      const work = freshDir("artifact-work");
      const built = profiled(work, fixture);
      expect({ change, code: built.code }).toEqual({ change, code: 1 });
      expect(built.stderr).toContain(change === "root" ? "pi-legion" : "architect-root");
      expect(existsSync(path.join(work, "maps/profiles/prod/ready"))).toBe(false);
    }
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
      ])
    ).toEqual({
      code: 0,
      stdout:
        "postgres://u@h:1/d\npostgres://u@h:1/d\n" +
        "postgres://u@127.0.0.1:5433/legion_test\n" +
        "<a Postgres URL pg-url.sh refuses>\n" +
        "postgres://u@127.0.0.1:5433/d?sslmode=disable&application_name=x\n" +
        "postgresql://u@127.0.0.1:5433/d\n" +
        "postgres://u@127.0.0.1:5433/d?sslmode=disable\n" +
        "postgres://u@127.0.0.1:5433/d?sslmode=disable\n",
      stderr: "-: refused a Postgres URL: a host holds a raw @ (the URL is not printed)\n",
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
const withoutLibpq =
  !withoutPython &&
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
  const supplied = path.join(dir, "supplied");
  writeFileSync(supplied, "#!/bin/sh\necho prebuilt\n", { mode: 0o755 });
  writeFileSync(
    path.join(tools, "go"),
    '#!/bin/sh\nprintf \'#!/bin/sh\\necho historical\\n\' >"$3"\nchmod +x "$3"\n',
    { mode: 0o755 }
  );
  const result = bash(
    `set -euo pipefail\n${fn("current_prebuilt")}\n${fn("rig_program")}\nroot=$1\n` +
      `current=$(rig_program SKILL_SCENARIOS_PREBUILT_LISTENER "$1" "$3/current-bin" ./cmd/listener)\n` +
      `old=$(rig_program SKILL_SCENARIOS_PREBUILT_LISTENER "$2" "$3/old-bin" ./cmd/listener)\n` +
      `SKILL_SCENARIOS_PREBUILT_KEY=tree-two SKILL_SCENARIOS_REQUIRE_PREBUILT=0\n` +
      `changed=$(rig_program SKILL_SCENARIOS_PREBUILT_LISTENER "$1" "$3/changed-bin" ./cmd/listener)\n` +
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
    `set -euo pipefail\n${fn("current_prebuilt")}\n${fn("rig_program")}\nroot=$1\n` +
      `rig_program SKILL_SCENARIOS_PREBUILT_LISTENER "$1" "$2" ./cmd/listener`,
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
    `set -euo pipefail\n${fn("current_prebuilt")}\n${fn("rig_program")}\nroot=$1\n` +
      `rig_program SKILL_SCENARIOS_PREBUILT_LISTENER "$1" "$2" ./cmd/listener`,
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
  writeFileSync(
    binary,
    `#!/bin/sh\nprintf '%s\\n' "$*" >>${JSON.stringify(calls)}\n` +
      `if [ "$#" = 2 ]; then echo 127.66.10.11; fi\n`,
    { mode: 0o755 }
  );
  const result = bash(
    `set -euo pipefail\n. "$1"\n${fn("current_prebuilt")}\n${fn("claim_rig_nats_host")}\n` +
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
      `  run) echo fixture-container ;;\n` +
      `  logs) printf '[INF] Listening for client connections on 127.66.10.11:%s\\n[INF] Server is ready\\n' "$$" ;;\n` +
      `  exec | rm) ;;\n` +
      `  *) exit 2 ;;\n` +
      `esac\n`,
    { mode: 0o755 }
  );
  const result = bash(
    `set -euo pipefail\n. "$1"\n` +
      `${fn("fail")}\n${fn("given_services")}\n${fn("owner_only")}\n` +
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

describe.skipIf(withoutPython || withoutLibpq)("services_up", () => {
  const pgUrl = path.join(root, "packages/envoy/scripts/lib/pg-url.sh");
  const loopbackDsn = path.join(root, "scripts/e2e/lib/loopback-dsn.sh");
  const withPassword = (hostPort: string) => {
    const url = new URL(`nats://${hostPort}`);
    url.username = "user";
    url.password = "s3cret";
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
      psqlRan: existsSync(log),
      written: readdirSync(services),
    };
  }
  const host = (name: string) =>
    `SKILL_SCENARIOS_POSTGRES_URL must name 127.0.0.1, localhost or ::1: libpq reads the host ${name}, and each run creates a database there`;
  const sslpassword =
    "SKILL_SCENARIOS_POSTGRES_URL holds an sslpassword parameter, a client key's passphrase, whose value this line does not print: pg_sql takes only the password out of the URL it gives psql, so psql's arguments, which every user of this machine can read, would hold the passphrase";

  // If this test fails because it is brittle, delete it.
  test("refuses a URL the runs cannot use before psql runs or the URL is written", () => {
    for (const [url, refusal, before = ""] of [
      ["postgres://u:p@db.example:5432/postgres", host("db.example")],
      ["postgres://localhost?x:p@evil.example:5432/postgres", host("evil.example")],
      [
        "host=127.0.0.1 port=5432 user=u password=p dbname=postgres",
        "SKILL_SCENARIOS_POSTGRES_URL is not a postgres:// or postgresql:// URL: the batch names the server in its notes and in each run's dispatch.json, and it can take a password out of a URL alone, never out of a key=value connection string",
      ],
      ["postgres://u:p@127.0.0.1:5432/postgres?sslmode=require&sslpassword=x", sslpassword],
      ["postgresql://u@localhost:5432/postgres?%73slpassword=x&sslmode=require", sslpassword],
      [
        "postgres://u@127.0.0.1:5432/post@gres",
        "SKILL_SCENARIOS_POSTGRES_URL is a URL pg-url.sh refuses, for the reason on the line above: pg_sql and safe_url take its password out with pg-url.sh, so the batch could neither reach that server nor name it",
        "-: refused a Postgres URL: an @ sits between the first / and the ? (the URL is not printed)\n",
      ],
      [
        "postgres://u@localhost:5432/postgres?application_name=x%0A",
        "SKILL_SCENARIOS_POSTGRES_URL gives application_name U+000A, a character that does not print: it reaches the rewritten connection string, where a caller writes that string into a file, and this refusal prints no value that holds one",
      ],
    ]) {
      expect({ url, ...up(url) }).toEqual({
        url,
        code: 1,
        stderr: `${before}skill-scenarios: ${refusal}\n`,
        psqlRan: false,
        written: [],
      });
    }
  });

  test("refuses a NATS off this machine's loopback before psql runs or the URL is written", () => {
    for (const hostPort of [
      "db.example:4222",
      "[2001:db8::1]:4222",
      "localhost.example:4222",
      "s3cret:4222",
      ":4222",
    ]) {
      const nats = `${
        hostPort === ":4222"
          ? withPassword("x:4222").replace("x:4222", ":4222")
          : withPassword(hostPort)
      }/a/path?q=1#frag`;
      expect({ nats, ...up("postgres://u:p@127.0.0.1:5432/postgres", nats) }).toEqual({
        nats,
        code: 1,
        stderr:
          "skill-scenarios: SKILL_SCENARIOS_NATS_URL must name one server on this machine's loopback (127.0.0.1, localhost or ::1), and it names none the batch can read as one: the batch provisions that server with every bucket a listener copies (fixturebuckets), which provisions only a server on this machine's loopback\n",
        psqlRan: false,
        written: [],
      });
    }
  });

  test("refuses a NATS URL that names a list of servers before psql runs or the URL is written", () => {
    const withToken = (hostPort: string, token: string) => {
      const url = new URL(`nats://${hostPort}`);
      url.username = token;
      return url.href;
    };
    const nats = `${withToken("db.example:4222", "x")},${withToken("127.0.0.1:4222", "y").replace("nats://", "")}`;
    expect({ nats, ...up("postgres://u:p@127.0.0.1:5432/postgres", nats) }).toEqual({
      nats,
      code: 1,
      stderr:
        "skill-scenarios: SKILL_SCENARIOS_NATS_URL names a list of servers (it holds a ','), and nats.go would dial any of them: the batch provisions one NATS of its own with every bucket a listener copies, so give it that server alone\n",
      psqlRan: false,
      written: [],
    });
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
        `${fn("owner_only")}\n${fn("note")}\n${fn("rig_program")}\n${fn("listener_up")}\n${fn("services_up")}\n` +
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

  // If this test fails because it is brittle, delete it.
  test("a failed provisioning of a given NATS names it without its user info", () => {
    const { code, stdout, stderr, log, services } = provision(withPassword("127.0.0.1:4222"));
    expect({ code, stdout, stderr, log }).toEqual({
      code: 1,
      stdout: "",
      stderr:
        "waiting for Postgres at postgres://u@127.0.0.1:5432/postgres to answer a query\n" +
        "waiting for NATS at 127.0.0.1:4222 to send its INFO line\n" +
        `skill-scenarios: fixturebuckets could not provision the NATS at 127.0.0.1:4222 with the buckets a listener copies; see ${services}/logs/fixturebuckets.log\n`,
      log: "fixturebuckets: nats: no servers available for connection\n",
    });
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
      .filter((line) => line.includes("s3cret"))
      .map((line) => line.replaceAll("s3cret", "<password>"));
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
  function judgeHost(
    withBwrap: boolean,
    memory?: string,
    stage?: (dirs: { bin: string; rigWork: string; parent: string }) => Record<string, string>
  ) {
    const rigWork = freshDir("judge-no-docker");
    const bin = freshDir("judge-path");
    const parent = freshDir("judge-cgroup");
    const home = freshDir("judge-private-home");
    const dir = path.join(rigWork, "judging/run/ask");
    const agent = path.join(rigWork, "judge-profiles/ste/home/.omp/profiles/judge-ste/agent");
    const keys = `${dir}.key`;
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
      "find",
      "flock",
      "git",
      "grep",
      "head",
      "jq",
      "mkdir",
      "mktemp",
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
grep -q '!exec /opt/key/anthropic-key' "$a/models.yml" || exit 99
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
tr '\\0' '\\n' <&"$2" >view
shift 3
printf '%s\\n' "$@" >sandbox-command
argv=("$@")
for at in "\${!argv[@]}"; do
  case \${argv[at]} in
    HOME=/home/judge) argv[at]=HOME=${JSON.stringify(home)} ;;
    /opt/omp/omp) argv[at]=${JSON.stringify(omp)} ;;
    *'/opt/profile/config.yml'*)
      profile=${JSON.stringify(agent)}
      keys=${JSON.stringify(keys)}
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
      { ...JUDGE_OMP, part: "rig.sh judge-omp without Docker" },
      ["bash", path.join(import.meta.dir, "rig.sh"), "judge-omp", "ste", dir, "answer.json"],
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
    return { ...result, read, dir, parent, rigWork, agent, keys, key, ompBin };
  }

  test("a delegated cgroup caps a judge whose view holds only its inputs, profile and key", () => {
    const { exitCode, stderr, read, parent, dir, agent, keys, key, ompBin } = judgeHost(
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
    expect(existsSync(keys)).toBe(false);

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
      ro(keys, "/opt/key"),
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

  test("on the id-token route the judge's models.yml names /opt/key/anthropic-key, which prints the metadata server's token for the audience, and its view binds no key file", () => {
    const curl = stubCurl();
    const { exitCode, stderr, read, keys, key } = judgeHost(
      true,
      "memory pids\n",
      ({ bin, rigWork }) => {
        symlinkSync(path.join(curl.dir, "curl"), path.join(bin, "curl"));
        const omp = path.join(rigWork, "install/bin/omp");
        writeFileSync(
          omp,
          [
            "#!/bin/bash",
            'cp "$HOME/.omp/profiles/$OMP_PROFILE/agent/models.yml" judge-models.yml',
            `PATH=${curl.dir}:$PATH ${rigWork}/judging/run/ask.key/anthropic-key >judge-token`,
            "echo judged",
            "exit 3",
            "",
          ].join("\n"),
          { mode: 0o755 }
        );
        return { ...idTokenEnv(curl.dir), PATH: bin, SKILL_SCENARIOS_JUDGE_OMP: omp };
      }
    );
    expect({ exitCode, stderr: stderr.toString() }).toEqual({ exitCode: 3, stderr: "" });
    expect(read("out.txt")).toBe("judged\nexit=3\n");
    expect(ModelsFile.parse(Bun.YAML.parse(read("judge-models.yml"))).providers.anthropic).toEqual({
      baseUrl: GATEWAY,
      apiKey: "!exec /opt/key/anthropic-key",
    });
    expect(read("judge-token")).toBe(`${IDENTITY_TOKEN}\n`);
    expect(curl.calls().at(-1)).toEqual(METADATA_CALL);
    const { binds } = viewOf(read("view"));
    expect(binds.find(({ dest }) => dest === "/opt/key")).toEqual({
      mode: "--ro-bind",
      source: keys,
      dest: "/opt/key",
    });
    expect(binds.map(({ source }) => source)).not.toContain(key);
  });

  // If this test fails because it is brittle, delete it.
  test("the judge's inner timeout sends TERM to omp before the bwrap hard limit", () => {
    const { exitCode, stderr, read } = judgeHost(true, "memory\n", ({ rigWork }) => {
      const omp = path.join(rigWork, "install/bin/omp");
      writeFileSync(omp, "#!/bin/bash\ntrap 'echo received TERM; exit 0' TERM\n/bin/sleep 600\n", {
        mode: 0o755,
      });
      return { SKILL_SCENARIOS_JUDGE_OMP: omp, SKILL_SCENARIOS_TIMEOUT: "1" };
    });
    expect({ exitCode, stderr: stderr.toString() }).toEqual({ exitCode: 124, stderr: "" });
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
    [false, "memory\n", "docker and bwrap are not on PATH"],
    [true, undefined, "systemd-run is not on PATH"],
    [true, "pids\n", "does not have memory enabled in cgroup.subtree_control"],
  ] as const)(
    "refuses before starting a judge (%s, %s)",
    (withBwrap, memory, refusal) => {
      const { exitCode, stderr, dir, keys, rigWork, parent } = judgeHost(withBwrap, memory);
      expect(exitCode).toBe(1);
      expect(stderr.toString()).toContain(refusal);
      expect(stderr.toString()).toContain(
        "A judge runs in Docker or under bwrap with a memory cap."
      );
      expect(readdirSync(dir)).toEqual(["prompt.txt"]);
      expect(existsSync(keys)).toBe(false);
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
    before?: (dirs: Dirs) => void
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
    writeFileSync(path.join(bin, "pin", "bin", "omp"), "#!/bin/sh\n", { mode: 0o755 });
    writeFileSync(
      path.join(bin, "mise"),
      `#!/bin/sh\nif [ "$1" = where ]; then echo "${bin}/pin"; exit 0; fi\nshift 3\necho "$@"\n`,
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
    writeFileSync(
      path.join(bin, "bwrap"),
      [
        "#!/bin/bash",
        `tr '\\0' '\\n' </proc/$$/environ >"${run}/bwrap-env"`,
        `readlink /proc/$$/fd/1 >"${run}/bwrap-out-fd"`,
        `if [ -f "${run}/before-view" ]; then source "${run}/before-view"; fi`,
        `tr '\\0' '\\n' <&"$2" >"${run}/view"; shift 2`,
        "vars=()",
        `while read -r -d '' flag && read -r -d '' key && read -r -d '' value; do`,
        '  [ "$flag" = --setenv ] || exit 2',
        '  vars+=("$key=$value")',
        'done <&"$2"; shift 2',
        '[ "$1" = -- ] || exit 2; shift',
        `exec /usr/bin/env -i "\${vars[@]}" "$@"`,
        "",
      ].join("\n"),
      { mode: 0o755 }
    );
    before?.({ run, profile, bin, tools });
    const standIns = `
command_service() { mkdir -p "$commands"; touch "$commands/gh" "$commands/bun"; }
tmux() { case $1 in new-session) printf '%s\\n' "$4" >"$R/session"; (read -r _ <"$R/pane-gate" && bash -c "\${@: -1}") & ;; esac; }
open_gate() { if [ -p "$R/pane-gate" ]; then echo looked >"$R/pane-gate"; rm -f "$R/pane-gate"; fi; }
sleep() { open_gate; command sleep 0.05; }`;
    const functions = [
      "fail",
      "pinned_omp",
      "pinned_omp_sha256",
      "rig_omp",
      "view_bind",
      "system_view",
      "pid_view",
      "view_tool",
      "provider_key_file",
      "key_command_value",
      "fresh_gateway_key",
      "agent_view",
      "view_check_checkouts",
      "cgroup2",
      "memory_cap_refuse",
      "memory_cap",
      "memory_cap_remove",
      "launch",
    ];
    const result = bash(
      `${defs(...functions)}\n${standIns}\n${bunBinLine(path.join(bin, "bun-real"))}\nR=$1 P=$2 work=$3 maps=$3/maps tag=t pin=$4 pin_sha256=$5 profile=skills\nmkfifo "$R/pane-gate"\nlaunch${args} || exit $?\ncp "$R/out.txt" "$R/seen"\nopen_gate`,
      [run, profile, work, "omp@pin", "5".repeat(64)],
      { PATH: `${bin}:${callerPath}`, ...env }
    );
    const read = (name: string) => readFileSync(path.join(run, name), "utf8");
    return { ...result, run, bin, read, work, profile, checkout, tools, data };
  }

  const systemSources = new Set(systemMountSources());

  test("launch passes the system prompt by its path in the agent's HOME", () => {
    const relative = "home/.local/state/legion/secrets/claim-system-prompt.md";
    const prompt = "Test the proposed change.\n".repeat(8_000);
    const { code, read, run } = launchRun("", {}, ({ run }) => {
      const file = path.join(run, relative);
      mkdirSync(path.dirname(file), { recursive: true });
      writeFileSync(file, prompt, { mode: 0o600 });
      writeFileSync(path.join(run, "system-args"), `--append-system-prompt '${file}'`);
    });
    expect(code).toBe(0);
    expect(read("seen")).toContain(`--append-system-prompt ${run}/${relative} --session-dir `);
    expect(read("seen")).not.toContain("Test the proposed change.");
    expect(read(relative)).toBe(prompt);
    expect(viewOf(read("view")).binds).toContainEqual({
      mode: "--bind",
      source: `${run}/home`,
      dest: `${run}/home`,
    });
  });

  const standInCgroup = ({ bin }: Dirs, parent: string) => {
    writeFileSync(path.join(bin, "stat"), "#!/bin/sh\necho cgroup2fs\n", { mode: 0o755 });
    standInCgroupRmdir(bin, parent);
  };

  test.each(["default", "2G"])(
    "a delegated cgroup caps the pane without systemd (%s)",
    (memory) => {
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

  test("worker routes separate check runs from combined and listed commit statuses", () => {
    const run = build();
    const gh = (...args: string[]) => {
      const result = childSpawn(
        { ...RIG_STEP, part: "gh stand-in check and status read" },
        [process.execPath, path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args],
        { SKILL_SCENARIO_RUN: run }
      );
      return {
        code: result.exitCode,
        stdout: result.stdout.toString(),
        stderr: result.stderr.toString(),
      };
    };
    const endpoint = `repos/${RIG_WORLD.repository}/commits/main`;
    expect(
      gh(
        "api",
        `${endpoint}/check-runs`,
        "--jq",
        ".check_runs[] | [.name, .status, .conclusion] | @tsv"
      )
    ).toEqual({
      code: 0,
      stdout: "test\tcompleted\tsuccess\nlint\tcompleted\tsuccess\n",
      stderr: "",
    });
    expect(
      gh("api", `${endpoint}/status`, "--jq", ".statuses[] | [.context, .state] | @tsv")
    ).toEqual({
      code: 0,
      stdout: "",
      stderr: "",
    });
    const status = gh("api", `${endpoint}/status`);
    expect({ code: status.code, body: JSON.parse(status.stdout) }).toMatchObject({
      code: 0,
      body: { state: "pending", total_count: 0, statuses: [] },
    });
    expect(gh("api", `${endpoint}/statuses`, "--jq", ".[] | [.context, .state] | @tsv")).toEqual({
      code: 0,
      stdout: "",
      stderr: "",
    });
    for (const unsupported of [
      gh("api", `${endpoint}/status-history`),
      gh("api", "-H", "X-GitHub-Api-Version: 2022-11-28", `${endpoint}/status`),
    ]) {
      expect(unsupported.code).toBe(97);
      expect(unsupported.stderr).toContain("STAND-IN HAS NO ROUTE:");
    }
  });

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
    const systemArgs = readFileSync(path.join(run, "system-args"), "utf8");
    expect(systemArgs).toStartWith("--append-system-prompt ");
    const promptFile = systemArgs.slice("--append-system-prompt ".length).replace(/^'(.*)'$/, "$1");
    expect(path.dirname(promptFile)).toBe(path.join(run, "home/.local/state/legion/secrets"));
    expect(path.basename(promptFile)).toEndWith("-system-prompt.md");
    expect(statSync(promptFile).isFile()).toBe(true);
  });
});

const scenarios = import.meta.dir;
const defs = (...names: string[]) => names.map((name) => fn(name)).join("\n");
const storeRunDefs = () =>
  `${assignment("run_log_members")}\n${defs("run_logs_dir", "store_scored_run")}`;

// If this test fails because it is brittle, delete it.
test("pinned_omp_sha256 answers from the declared omp's release row naming the pin and digest, and fetches otherwise", () => {
  const dir = freshDir("pinned-omp-row");
  const omp = path.join(dir, "bin/omp");
  mkdirSync(path.dirname(omp));
  writeFileSync(omp, "declared omp\n", { mode: 0o755 });
  const pin = "github:example/oh-my-pi@1.2.3-4";
  const digest = "a".repeat(64);
  const row = path.join(dir, "row.txt");
  const ask = (written: string) => {
    writeFileSync(row, `${written}\n`);
    return bash(
      `${defs("fail", "pinned_omp_sha256")}\nwork=$1\npinned_omp_sha256 "$2" "$3"`,
      [freshDir("pinned-omp-row-work"), pin, digest],
      {
        LEGION_TEST_OMP: omp,
        LEGION_TEST_OMP_ROW: row,
        SKILL_SCENARIOS_OMP_RELEASES: `file://${path.join(dir, "no-releases")}`,
      }
    );
  };
  const named = ask(`${pin} 1.2.3-4 ${digest}`);
  expect({ code: named.code, stdout: named.stdout.trim() }).toEqual({
    code: 0,
    stdout: sha256(omp),
  });
  const other = ask(`${pin} 1.2.3-4 ${"b".repeat(64)}`);
  expect(other.code).not.toBe(0);
  expect(other.stderr).toContain("did not download");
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
});

test("controller-p0 T31: the launch names only the controller claim and kept tick, and restricts its request, answer and pane", () => {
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
  const entry = path.join(co, "packages/pi-legion/scripts/skill-scenarios/label-texts.sh");
  mkdirSync(path.dirname(entry), { recursive: true });
  writeFileSync(
    entry,
    '#!/usr/bin/env bash\n[ "$1" = launch ] || exit 1\nrm -f -- "$3"\n' +
      `jq '{systemPromptFile: "/rig/controller.md", env: {ENVOY_NATS_URL: .natsUrls[0], LEGION_ROLE: "controller"}, published: []}' "$2" >"$3"\n`,
    { mode: 0o755 }
  );
  mkdirSync(path.join(work, "profile/home"), { recursive: true });
  mkdirSync(path.join(R, "texts"));
  mkdirSync(path.join(evidence, "logs"));
  const fixture = controllerFixture();
  writeFileSync(path.join(R, "fixture.json"), JSON.stringify(fixture));
  writeFileSync(path.join(evidence, "logs/proxy.log"), "listening on http://127.0.0.1:2\n");
  const files = ["texts/launch-request.json", "texts/launch-answer.json", "pane.env"] as const;
  for (const file of files) writeFileSync(path.join(R, file), "previous\n", { mode: 0o644 });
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
        "label_texts",
        "launch_env"
      ),
      "R=$1 co=$2 work=$3 P=$3/profile services_env=$4 here=$5 pg_url=postgres://127.0.0.1:1/postgres profile=skills",
      "evidence=$6",
      'base_env "$R/bin" "$R/tmp"',
      'controller_launch "$R/fixture.json" http://127.0.0.1:3',
    ].join("\n"),
    [R, co, work, services, scenarios, evidence],
    { USER: "rig" }
  );
  expect({ code: result.code, stderr: result.stderr.replaceAll(token, "<token>") }).toEqual({
    code: 0,
    stderr: "",
  });
  const read = (file: string) => readFileSync(path.join(R, file), "utf8");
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
      defs("fail", "note", "batch_pg_url", "own_dispatch"),
      'start_dispatch() { echo "start_dispatch $1 | $2" >>"$calls"; dispatch_port=1; }',
      "root=$1 here=$1/packages/pi-legion/scripts/skill-scenarios calls=$2/calls tag=t",
      "services_postgres=$2/services/postgres-url R=$2/runs/0123456789abcdef pg_url=''",
      'mkdir -p "$R"',
      "own_dispatch project /label/checkout",
      'echo "pg_url $pg_url" >>"$calls"',
      'jq -c . "$R/dispatch.json" >>"$calls"',
    ].join("\n");
    const run = (name: string, container: boolean) => {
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
    expect(none.result.stderr).toContain(
      "skill-scenarios: no Postgres container t-pg with its socket"
    );
    expect(
      none.seen.filter(
        (line) => line.startsWith("docker exec ") || line.startsWith("start_dispatch ")
      )
    ).toEqual([]);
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
      const offIds = new Set(control.off.map((entry) => entry.id));
      expect({
        rows: gpt.read.rows.map((entry) => entry.id).sort(),
        off: gpt.off,
      }).toEqual({
        rows: control.read.rows
          .filter((entry) => !offIds.has(entry.id))
          .map((entry) => entry.id)
          .sort(),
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

const StandinLogLine = z.looseObject({
  method: z.string(),
  path: z.string(),
  answered: z.number().nullable(),
});
async function startStandin(dir: string, ...flags: string[]) {
  const log = path.join(dir, "model-standin.jsonl");
  const child = Bun.spawn(
    [process.execPath, path.join(import.meta.dir, "model-standin.ts"), log, ...flags],
    { cwd: dir, env: childEnv, stdout: "pipe", stderr: "pipe" }
  );
  const reader = child.stdout.getReader();
  let out = "";
  while (!out.includes("\n")) {
    const { value, done } = await reader.read();
    if (done) break;
    out += new TextDecoder().decode(value);
  }
  reader.releaseLock();
  const base = /^listening on (\S+)$/m.exec(out)?.[1];
  if (base === undefined) {
    child.kill();
    throw new Error(
      `model-standin.ts ${flags.join(" ")} did not listen: ${out}${await new Response(child.stderr).text()}`
    );
  }
  return {
    base,
    answered: () =>
      readFileSync(log, "utf8")
        .trim()
        .split("\n")
        .map((line) => StandinLogLine.parse(JSON.parse(line)))
        .filter((line) => line.method === "POST" && line.path === "/anthropic/v1/messages")
        .map((line) => line.answered),
    stop: async () => {
      child.kill();
      await child.exited;
    },
  };
}

describe("model-standin.ts", () => {
  test("--refuse-first answers the first model call 401 with the gateway's expired-token refusal, and the next as it answers every call", async () => {
    const answers = async (...flags: string[]) => {
      const standin = await startStandin(freshDir("model-standin"), ...flags);
      try {
        const calls = [];
        for (const _ of [1, 2]) {
          const response = await fetch(`${standin.base}/anthropic/v1/messages`, {
            method: "POST",
            headers: { "content-type": "application/json" },
            body: JSON.stringify({ model: "m", messages: [{ role: "user", content: "Answer." }] }),
          });
          calls.push({ status: response.status, body: await response.text() });
        }
        return { calls, answered: standin.answered() };
      } finally {
        await standin.stop();
      }
    };
    const plain = await answers();
    expect({
      statuses: plain.calls.map((call) => call.status),
      answered: plain.answered,
    }).toEqual({ statuses: [200, 200], answered: [1, 2] });
    const refused = await answers("--refuse-first");
    expect({
      statuses: refused.calls.map((call) => call.status),
      answered: refused.answered,
    }).toEqual({ statuses: [401, 200], answered: [null, 1] });
    expect(JSON.parse(refused.calls[0]?.body ?? "")).toEqual({
      error: {
        message: "Authentication Error, Token Expired",
        type: "auth_error",
        param: "None",
        code: "401",
      },
    });
    expect(refused.calls[1]?.body).toContain(MODEL_STANDIN_MESSAGE);
  });
});

describe("the model routes over the pinned Oh My Pi", () => {
  const omp = process.env.LEGION_TEST_OMP;
  const skipOmp = omp === undefined && process.env.GITHUB_ACTIONS !== "true";
  if (skipOmp)
    console.error(
      "UNKNOWN: rig.test.ts's model-route rows run the real Oh My Pi and need LEGION_TEST_OMP (the runner's --omp sets it); they do not run here"
    );

  async function refusedFirst(omp: string, renews: boolean) {
    const dir = freshDir("id-token-refresh");
    const standin = await startStandin(dir, "--refuse-first");
    try {
      const profile = profileDir();
      const curl = stubCurl(renews);
      const built = route(profile, {
        ...idTokenEnv(curl.dir),
        LEGION_E2E_MODEL_BASE_URL: `${standin.base}/anthropic`,
      });
      expect({ code: built.code, stderr: built.code === 0 ? "" : built.stderr }).toEqual({
        code: 0,
        stderr: "",
      });
      const home = path.join(profile, "home");
      await linkOmpNatives(omp, home);
      const run = Bun.spawn(
        [
          omp,
          "-p",
          "Answer.",
          "--no-extensions",
          "--no-skills",
          "--session-dir",
          path.join(dir, "sessions"),
        ],
        {
          cwd: dir,
          env: {
            HOME: home,
            OMP_PROFILE: "skills-test",
            PATH: `${curl.dir}:/usr/local/bin:/usr/bin:/bin`,
            PI_NOTIFICATIONS: "off",
            PI_NO_TITLE: "1",
            HTTPS_PROXY: "http://127.0.0.1:9",
            NO_PROXY: new URL(standin.base).hostname,
            LEGION_ROLE: "implementer",
          },
          stdout: "pipe",
          stderr: "pipe",
          timeout: 120_000,
        }
      );
      const [code, stdout, stderr] = await Promise.all([
        run.exited,
        new Response(run.stdout).text(),
        new Response(run.stderr).text(),
      ]);
      const outcomes = readFileSync(path.join(profile, "key/anthropic-key.calls"), "utf8")
        .trim()
        .split("\n")
        .map((line) => line.split("\t")[4]);
      return { code, stdout, stderr, outcomes, answered: standin.answered() };
    } finally {
      await standin.stop();
    }
  }

  test.skipIf(skipOmp)(
    "a model call the gateway refuses 401 runs the key command again, and the turn completes on the next call with the new token the metadata server gives",
    async () => {
      if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
      const renewed = await refusedFirst(omp, true);
      expect({
        code: renewed.code,
        stderr: renewed.code === 0 ? "" : renewed.stderr,
        outcomes: renewed.outcomes,
        answered: renewed.answered,
      }).toEqual({ code: 0, stderr: "", outcomes: ["served", "served"], answered: [null, 1] });
      expect(renewed.stdout).toContain(MODEL_STANDIN_MESSAGE);

      const same = await refusedFirst(omp, false);
      expect({ code: same.code, outcomes: same.outcomes, answered: same.answered }).toEqual({
        code: 1,
        outcomes: ["served", "served"],
        answered: [null],
      });
      expect(same.stderr).toContain("Token Expired");
    }
  );

  const AgentCall = z.object({
    model: z.string(),
    output_config: z.object({ effort: z.string() }),
    metadata: z.object({ user_id: z.string() }).optional(),
    tools: z.array(z.unknown()).optional(),
  });

  async function unlistedModelCalls(omp: string, headers: Record<string, string>) {
    const dir = freshDir("unlisted-model");
    const cleanup: Cleanup = [];
    const calls: { session?: string; tags: string | null; model: string; effort: string }[] = [];
    const parentTurns = [
      call("task", {
        context: "One scratch check.",
        tasks: [{ name: "Checker", task: "Report.", solutionSpace: "one fixed report" }],
      }),
      call("wait", {}),
    ];
    const { base } = serveStandin(cleanup, (_, body, request) => {
      if (request.method !== "POST") return Response.json({ data: [] });
      const { model, output_config, metadata, tools } = AgentCall.parse(body);
      const session = tools === undefined ? undefined : metadata?.user_id;
      const parent = session !== undefined && session === (calls[0]?.session ?? session);
      calls.push({
        session,
        tags: request.headers.get("x-litellm-tags"),
        model,
        effort: output_config.effort,
      });
      const block = (parent && parentTurns.shift()) || {
        type: "text" as const,
        text: MODEL_STANDIN_MESSAGE,
      };
      return new Response(messageStream([block], `msg_${calls.length}`), {
        headers: { "content-type": "text/event-stream" },
      });
    });
    try {
      const token = path.join(dir, "model-token");
      writeFileSync(token, "#!/bin/sh\necho rig-test-token\n", { mode: 0o755 });
      const file = path.join(dir, "models.yml");
      const anthropic = {
        baseUrl: `${base}/anthropic`,
        auth: "apiKey",
        api: "anthropic-messages",
        apiKey: `!${token}`,
        headers,
        models: [{ id: "claude-unlisted-9", reasoning: true, input: ["text"] }],
      };
      writeFileSync(file, JSON.stringify({ providers: { anthropic } }));
      const built = bash(
        [
          "set -euo pipefail",
          assignment("route_model_id"),
          bunBinLine(),
          ...[...profileFunctions, "install_provider_route", "route_config"].map(fn),
          "checkout_commit() { printf 'fixture parents=base\\n'; }",
          'work=$1 maps=$1/maps root=$3; cmd_profile probe "$2"',
        ].join("\n"),
        [dir, profileCheckout(), root],
        {
          LEGION_E2E_MODEL_ROUTE: "provider",
          LEGION_E2E_MODEL_PROVIDER_FILE: file,
          LEGION_E2E_MODEL_PROVIDER: "anthropic",
          LEGION_E2E_MODEL_PROVIDER_MODEL: "claude-unlisted-9",
          LEGION_E2E_MODEL_THINKING: "xhigh",
        }
      );
      expect({ code: built.code, stderr: built.stderr }).toEqual({ code: 0, stderr: "" });
      const home = path.join(realpathSync(path.join(dir, "maps/profiles/probe")), "home");
      await linkOmpNatives(omp, home);
      const run = Bun.spawn(
        [omp, "-p", "Check.", "--model", "@default", "--no-extensions", "--no-skills"],
        {
          cwd: freshDir("unlisted-model-cwd"),
          env: {
            HOME: home,
            OMP_PROFILE: "skills",
            PATH: "/usr/local/bin:/usr/bin:/bin",
            PI_NOTIFICATIONS: "off",
            PI_NO_TITLE: "1",
            HTTPS_PROXY: "http://127.0.0.1:9",
            NO_PROXY: new URL(base).hostname,
          },
          stdout: "ignore",
          stderr: "pipe",
          timeout: 120_000,
        }
      );
      const [code, stderr] = await Promise.all([run.exited, new Response(run.stderr).text()]);
      expect({ code, stderr: code === 0 ? "" : stderr }).toEqual({ code: 0, stderr: "" });
    } finally {
      for (const step of cleanup.reverse()) await step();
    }
    const turns = calls.filter((each) => each.session !== undefined);
    return {
      sessions: new Set(turns.map((each) => each.session)).size,
      efforts: [...new Set(turns.map((each) => each.effort))],
      models: [...new Set(calls.map((each) => each.model))],
      tags: [...new Set(calls.map((each) => each.tags))],
    };
  }

  test.skipIf(skipOmp)(
    "a provider block starts a model Oh My Pi does not list, and the parent and its nested agent send the block's headers at the profile's thinking level",
    async () => {
      if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
      const sent = { sessions: 2, efforts: ["xhigh"], models: ["claude-unlisted-9"] };
      expect(await unlistedModelCalls(omp, { "x-litellm-tags": "account:example" })).toEqual({
        ...sent,
        tags: ["account:example"],
      });
      expect(await unlistedModelCalls(omp, {})).toEqual({ ...sent, tags: [null] });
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
      `#!/bin/sh\nprintf '%s\\n' "$*" >>'${calls}'\nRT_STORE_DIR='${bucket}' exec '${path.join(scenarios, "local-store.sh")}' "$@"\n`,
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
  const cell = (work: string, here: string, count: number, env: Record<string, string>) =>
    bash(
      `${defs("fail", "note", "next_run", "map_run", "run_rows", "scored_count", "run_scenario", "scored_scenario", "scored_rig_error", "score_scored_run", "scored_attempt", "batch_scored_cell")}\n${storeRunDefs()}\nwork=$1 maps=$1/maps\nhere=$2\nstart=0\nscored_index=0\nbatch_scored_cell owner-walk head root-B-claude "$3"`,
      [work, here, String(count)],
      { SKILL_SCENARIOS_WORK: work, ...env }
    );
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
  function forwardRun(pod: string, n: number, zeros?: number) {
    const name = `forward-only-retro-defect-head-${n}`;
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
    if (zeros !== undefined) writeFileSync(path.join(dir, "zeros"), Buffer.alloc(zeros));
    mkdirSync(path.join(pod, "maps", "built-from"), { recursive: true });
    writeFileSync(path.join(pod, "maps", "built-from", name), "checkout /checkouts/head\n");
    return { name, dir };
  }
  const storeRuns = (pod: string, store: { bin: string }, names: string[]) =>
    bash(
      `${defs("note", "fail")}\n${storeRunDefs()}\nwork=$1 maps=$1/maps\nfor name in "\${@:2}"; do store_scored_run "$name"; done`,
      [pod, ...names],
      { RT_STORE: store.bin }
    );
  const checkStored = (download: string, log: string, env: Record<string, string> = {}) => {
    const result = childSpawn(
      { ...RIG_STEP, part: "rig.sh check-stored" },
      ["bash", path.join(scenarios, "rig.sh"), "check-stored", download, log],
      env
    );
    return {
      code: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
    };
  };

  test("smoke launch failure exits nonzero and stores unscored stage evidence, not a scored row", () => {
    const store = plantStore();
    const work = freshDir("smoke-launch-failure");
    const name = "forward-only-retro-defect-head-1";
    const result = bash(
      `${defs("fail", "note", "map_run", "scored_rig_error", "score_scored_run", "scored_scenario", "scored_attempt")}
${storeRunDefs()}
work=$1 maps=$1/maps here=$2 start=0 scored_index=0
scored_attempt forward-only head retro-defect 1`,
      [work, scenarios],
      {
        SKILL_SCENARIOS_WORK: work,
        SKILL_SCENARIOS_MODEL: "standin",
        SKILL_SCENARIOS_SMOKE: "1",
        RT_STORE: store.bin,
      }
    );
    expect(result.code).toBe(1);
    expect(result.stderr).toContain(`unscored smoke ${name} failed`);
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
    const { name, dir } = forwardRun(pod, 1);
    const stored = storeRuns(pod, store, [name]);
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

  test("local-store.sh puts, lists and gets objects under RT_STORE_DIR, printing each object's sha256, and refuses a name outside the store's rule and a get of no object", () => {
    const bucket = freshDir("local-store");
    const file = path.join(freshDir("local-store-input"), "pack");
    writeFileSync(file, "a pack\n");
    const got = path.join(freshDir("local-store-output"), "pack");
    const store = (...argv: string[]) => {
      const result = childSpawn(
        { ...RIG_STEP, part: `local-store.sh ${argv[0]}` },
        [path.join(scenarios, "local-store.sh"), ...argv],
        { RT_STORE_DIR: bucket }
      );
      return {
        code: result.exitCode,
        stdout: result.stdout.toString(),
        stderr: result.stderr.toString(),
      };
    };
    const hex = sha256(file);
    expect(store("put", file, "runs/a.tar.gz")).toEqual({
      code: 0,
      stdout: `stored runs/a.tar.gz sha256 ${hex}\n`,
      stderr: "",
    });
    expect(store("put", file, "smoke/b.smoke.json").code).toBe(0);
    expect(store("list", "runs/")).toEqual({ code: 0, stdout: "runs/a.tar.gz\n", stderr: "" });
    expect(store("list", "")).toEqual({
      code: 0,
      stdout: "runs/a.tar.gz\nsmoke/b.smoke.json\n",
      stderr: "",
    });
    expect(store("get", "runs/a.tar.gz", got)).toEqual({
      code: 0,
      stdout: `got runs/a.tar.gz sha256 ${hex}\n`,
      stderr: "",
    });
    expect(readFileSync(got, "utf8")).toBe("a pack\n");
    for (const name of ["../a", "runs/../a", "/runs/a", "runs//a", "runs/a b", "runs/", "."]) {
      const refused = store("put", file, name);
      expect({ name, code: refused.code, stdout: refused.stdout }).toEqual({
        name,
        code: 2,
        stdout: "",
      });
    }
    expect(store("get", "runs/none.tar.gz", got)).toEqual({
      code: 1,
      stdout: "",
      stderr: "local-store: get runs/none.tar.gz: the store holds no such object\n",
    });
    expect(readdirSync(bucket).sort()).toEqual(["runs", "smoke"]);
  });

  test("check-stored sums a pack's listed member sizes: a pack past RT_UNPACK_LIMIT is its run's rig error and is never unpacked; a pack at the limit, or with no limit, unpacks", () => {
    const store = plantStore();
    const pod = freshDir("store-limit-pod");
    const zeros = 1024 * 1024;
    const { name, dir } = forwardRun(pod, 1, zeros);
    const stored = storeRuns(pod, store, [name]);
    expect({ code: stored.code, stderr: stored.stderr }).toEqual({ code: 0, stderr: "" });
    expect(statSync(path.join(store.bucket, "runs", `${name}.tar.gz`)).size).toBeLessThan(8192);
    const unpacked = ["world.json", "row.json", "zeros"].reduce(
      (sum, file) => sum + statSync(path.join(dir, file)).size,
      statSync(path.join(pod, "maps", "built-from", name)).size
    );
    const log = path.join(pod, "job.log");
    writeFileSync(log, stored.stdout);
    const download = freshDir("store-limit-download");
    cpSync(store.bucket, download, { recursive: true });
    const checked = path.join(download, "checked");
    const fault = `runs/${name}.tar.gz unpacks to ${unpacked} bytes by its listing, more than RT_UNPACK_LIMIT's ${unpacked - 1}`;
    const over = checkStored(download, log, { RT_UNPACK_LIMIT: String(unpacked - 1) });
    expect({
      code: over.code,
      first: over.stdout.split("\n")[0],
      stderr: over.stderr,
      checked: readdirSync(checked),
      kept: readdirSync(path.join(checked, name)),
    }).toEqual({
      code: 1,
      first: `checked ${name}: rig error: ${fault}`,
      stderr: "",
      checked: [name],
      kept: ["row.json"],
    });
    expect(JSON.parse(readFileSync(path.join(checked, name, "row.json"), "utf8"))).toEqual({
      outcome: "rig-error",
      run: name,
      scenario: "forward-only",
      label: "head",
      case: "retro-defect",
      error: `the store's objects of the run are at fault: ${fault}`,
    });
    for (const limit of [String(unpacked), undefined]) {
      const result = checkStored(
        download,
        log,
        limit === undefined ? {} : { RT_UNPACK_LIMIT: limit }
      );
      const file = path.join(checked, name, "zeros");
      expect({
        limit,
        code: result.code,
        stdout: result.stdout,
        stderr: result.stderr,
        zeros: existsSync(file) ? statSync(file).size : undefined,
      }).toEqual({ limit, code: 0, stdout: `checked ${name}: as stored\n`, stderr: "", zeros });
    }
    const refused = checkStored(download, log, { RT_UNPACK_LIMIT: "1Gi" });
    expect({ code: refused.code, stdout: refused.stdout, stderr: refused.stderr }).toEqual({
      code: 1,
      stdout: "",
      stderr: "skill-scenarios: RT_UNPACK_LIMIT is '1Gi', not a whole number of bytes\n",
    });
  });

  test("in the pod, check-stored holds each pack's listed size against the free space less 2 GiB before its unpack: of two packs that each fit alone but not together, the second stops judging and is no rig error", () => {
    const store = plantStore();
    const pod = freshDir("store-free-pod");
    const names = [forwardRun(pod, 1, 600 * 1024).name, forwardRun(pod, 2, 600 * 1024).name];
    const stored = storeRuns(pod, store, names);
    expect({ code: stored.code, stderr: stored.stderr }).toEqual({ code: 0, stderr: "" });
    const bin = freshDir("store-free-bin");
    writeFileSync(
      path.join(bin, "df"),
      `#!/bin/sh\nfor dir; do :; done\nused=$(du -sb "$dir" | cut -f1)\nprintf '%20s\\n%20s\\n' Avail "$((STORE_FREE_BUDGET - used))"\n`,
      { mode: 0o755 }
    );
    const margin = 2 * 1024 ** 3;
    const env = {
      PATH: `${bin}:${callerPath}`,
      STORE_FREE_BUDGET: String(margin + 1024 * 1024),
      RT_UNPACK_LIMIT: String(10 * 1024 * 1024),
      RT_UNPACK_FREE_CHECK: "1",
    };
    const log = path.join(pod, "job.log");
    writeFileSync(log, stored.stdout);
    const download = freshDir("store-free-download");
    cpSync(store.bucket, download, { recursive: true });
    const both = checkStored(download, log, env);
    const lines = both.stdout.trim().split("\n");
    expect({
      code: both.code,
      stderr: both.stderr,
      first: lines[0],
      rigErrors: lines.filter((line) => /^checked \S+: rig error: /.test(line)),
      unpacked: readdirSync(path.join(download, "checked")),
    }).toEqual({
      code: 1,
      stderr: "",
      first: `checked ${names[0]}: as stored`,
      rigErrors: [],
      unpacked: [names[0]],
    });
    const stop = new RegExp(
      `^UNKNOWN: judging stopped at ${names[1]}: its pack unpacks to (\\d+) bytes by its listing, and ${download}/checked has (\\d+) bytes free, which leaves (\\d+) past the 2 GiB margin; the busy disk is no fault of the run, so it is no rig error$`
    ).exec(lines[1] ?? "");
    if (stop === null) throw new Error(`no stop line for ${names[1]}: ${both.stdout}`);
    const [total, free, room] = stop.slice(1).map(Number);
    expect({
      room: room === free - margin,
      fitsAlone: total <= 1024 * 1024,
      fits: total <= room,
    }).toEqual({
      room: true,
      fitsAlone: true,
      fits: false,
    });

    const alone = freshDir("store-free-alone");
    mkdirSync(path.join(alone, "runs"));
    for (const object of [`${names[1]}.tar.gz`, `${names[1]}.row.json`])
      cpSync(path.join(store.bucket, "runs", object), path.join(alone, "runs", object));
    const aloneLog = path.join(pod, "alone.log");
    writeFileSync(
      aloneLog,
      stored.stdout
        .split("\n")
        .filter((line) => line.includes(names[1]))
        .map((line) => `${line}\n`)
        .join("")
    );
    expect(checkStored(alone, aloneLog, env)).toEqual({
      code: 0,
      stdout: `checked ${names[1]}: as stored\n`,
      stderr: "",
    });
  });

  test("restore-stored refuses a pack past RT_UNPACK_LIMIT without unpacking it: its run is mapped as a rig error, counted as an earlier launch, and the next run is restored", () => {
    const store = plantStore();
    const pod = freshDir("restore-limit-pod");
    const big = forwardRun(pod, 1, 1024 * 1024);
    const small = forwardRun(pod, 2);
    const stored = storeRuns(pod, store, [big.name, small.name]);
    expect({ code: stored.code, stderr: stored.stderr }).toEqual({ code: 0, stderr: "" });
    const second = freshDir("restore-limit-work");
    const restored = childSpawn(
      { ...RIG_STEP, part: "rig.sh restore-stored past RT_UNPACK_LIMIT" },
      ["bash", path.join(scenarios, "rig.sh"), "restore-stored", "forward-only"],
      { SKILL_SCENARIOS_WORK: second, RT_STORE: store.bin, RT_UNPACK_LIMIT: "65536" }
    );
    expect({ code: restored.exitCode, stderr: restored.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    const refused = path.join(second, "maps", "runs", big.name);
    expect({
      linked: lstatSync(refused).isSymbolicLink(),
      files: readdirSync(refused),
      zeros: readdirSync(second, { recursive: true }).filter((file) =>
        String(file).endsWith("zeros")
      ),
    }).toEqual({ linked: true, files: ["row.json"], zeros: [] });
    const row = JSON.parse(readFileSync(path.join(refused, "row.json"), "utf8"));
    expect(row).toMatchObject({
      outcome: "rig-error",
      run: big.name,
      scenario: "forward-only",
      label: "head",
      case: "retro-defect",
    });
    expect(row.error).toMatch(
      new RegExp(
        `^the store's objects of the run are at fault: runs/${big.name}\\.tar\\.gz unpacks to \\d+ bytes by its listing, more than RT_UNPACK_LIMIT's 65536$`
      )
    );
    expect(readFileSync(path.join(second, "maps", "runs", small.name, "row.json"), "utf8")).toBe(
      readFileSync(path.join(small.dir, "row.json"), "utf8")
    );
    const counted = bash(
      `${defs("next_run", "run_rows")}\nmaps=$1/maps\nnext_run forward-only-retro-defect head\nrun_rows forward-only head retro-defect | wc -l`,
      [second]
    );
    expect({ code: counted.code, stdout: counted.stdout }).toEqual({ code: 0, stdout: "3\n2\n" });
  });

  test("rig.sh check-stored keeps a hyphenated forward label in the rig error row", () => {
    const store = plantStore();
    const pod = freshDir("check-forward-owner");
    const scenario = "forward-owner";
    const world = "child-in-retro";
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
    writeFileSync(path.join(run, "ready.json"), JSON.stringify({ head: "c0ffee" }));
    const written = bash(
      `${defs("forward_script")}\nR=$1 evidence=$2 path_check_defect='a scripted defect'\nforward_script`,
      [run, evidence]
    );
    expect({ code: written.code, stderr: written.stderr }).toEqual({ code: 0, stderr: "" });
    expect(existsSync(path.join(run, "standin-script.json"))).toBe(false);
    const script = JSON.parse(readFileSync(path.join(evidence, "standin-script.json"), "utf8"));
    expect(script.calls.map((call: { input: { op: string } }) => call.input.op)).toEqual([
      "report_defect",
      "handoff_complete",
    ]);
    expect(script.calls[0].input).toEqual({
      op: "report_defect",
      issue: "ACME-1",
      defect: "a scripted defect",
      head: "c0ffee",
    });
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
start_process() { printf 'listening on http://127.0.0.1:19000\n' >"$evidence/logs/$1.log"; }
await_start() { :; }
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
          defs("map_run", "scored_rig_error", "scored_attempt"),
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
