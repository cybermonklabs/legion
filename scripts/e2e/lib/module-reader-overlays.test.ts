import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  unlinkSync,
  writeFileSync,
} from "node:fs";
import { dirname, join, resolve } from "node:path";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { scriptAssignments, scriptFunctions, shellQuote } from "./script-functions";

const repository = join(import.meta.dir, "..", "..", "..");
const scratch = temporaryDirectories("module-reader-overlays");
const parserScratch = temporaryDirectory("module-reader-parser");
const oldDaemon = "github.com/sjawhar/legion/daemon";
const rootModule = "github.com/cybermonklabs/legion";
const contractID = "20261201000000";
const broker = join(repository, "scripts/e2e/broker-boot-recovery.sh");
const news = join(repository, "scripts/e2e/approved-version-news.sh");
const composed = join(repository, "scripts/e2e/composed-workflows.sh");
const twoTree = join(import.meta.dir, "two-tree-completion.sh");
const cluster = join(repository, "packages/envoy/loadtest/cluster/cluster.sh");
const stack = join(repository, "packages/envoy/loadtest/stack.sh");
const revocation = join(repository, "packages/envoy/scripts/revocation-check.sh");
const browserPod = join(repository, "packages/dispatch/e2e/tools/browser-cover/pod.sh");
const brokerAssignment = scriptAssignments(broker);
const newsAssignment = scriptAssignments(news);
const brokerFunctions = functionDefinitions(broker);
const newsFunctions = functionDefinitions(news);
const composedFunctions = functionDefinitions(composed);

type Layout = "old" | "root";
type Run = { code: number; stdout: string; stderr: string };

function functionDefinitions(path: string) {
  const paths = [path];
  const definition = scriptFunctions(...paths);
  const names = new Set(
    paths.flatMap((source) =>
      [...readFileSync(source, "utf8").matchAll(/^([A-Za-z_][A-Za-z0-9_]*)\(\) \{/gm)].map(
        (found) => found[1]
      )
    )
  );
  return `. ${shellQuote(join(import.meta.dir, "target-go.sh"))}\n${[...names].map(definition).join("\n")}`;
}

function write(root: string, path: string, body: string) {
  const target = join(root, path);
  mkdirSync(dirname(target), { recursive: true });
  writeFileSync(target, body);
}

function copy(root: string, path: string) {
  const target = join(root, path);
  mkdirSync(dirname(target), { recursive: true });
  copyFileSync(join(repository, path), target);
}

function run(argv: string[], cwd: string, extra: Record<string, string> = {}): Run {
  const result = Bun.spawnSync(argv, {
    cwd,
    env: {
      PATH: process.env.PATH ?? "",
      HOME: process.env.HOME ?? "",
      TMPDIR: process.env.TMPDIR ?? "/tmp",
      ...(process.env.GOCACHE ? { GOCACHE: process.env.GOCACHE } : {}),
      ...(process.env.GOCACHEPROG ? { GOCACHEPROG: process.env.GOCACHEPROG } : {}),
      ...(process.env.GOMODCACHE ? { GOMODCACHE: process.env.GOMODCACHE } : {}),
      GOWORK: "off",
      GOENV: "off",
      GOFLAGS: "",
      GOTOOLCHAIN: "local",
      GOPROXY: "off",
      GOSUMDB: "off",
      GOVCS: "*:off",
      target_go_dir: parserScratch,
      GIT_CONFIG_NOSYSTEM: "1",
      GIT_CONFIG_GLOBAL: "/dev/null",
      GIT_AUTHOR_NAME: "Module reader fixture",
      GIT_AUTHOR_EMAIL: "module-reader@example.invalid",
      GIT_COMMITTER_NAME: "Module reader fixture",
      GIT_COMMITTER_EMAIL: "module-reader@example.invalid",
      ...extra,
    },
  });
  return {
    code: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}

function success(result: Run) {
  expect(result, result.stdout + result.stderr).toMatchObject({ code: 0 });
  return result.stdout.trim();
}

function shell(body: string, extra: Record<string, string> = {}) {
  return run(["bash", "-euo", "pipefail", "-c", body], repository, extra);
}

function sha256(bytes: string | Buffer) {
  return createHash("sha256").update(bytes).digest("hex");
}

function git(root: string, ...args: string[]) {
  return success(run(["git", "-C", root, ...args], root));
}

function commitAll(root: string, message: string) {
  git(root, "add", "-A");
  git(
    root,
    "-c",
    "commit.gpgsign=false",
    "-c",
    "core.hooksPath=/dev/null",
    "commit",
    "-qm",
    message
  );
  return git(root, "rev-parse", "HEAD");
}

function commit(root: string) {
  git(root, "init", "-q", "-b", "main");
  const revision = commitAll(root, "fixture");
  git(root, "update-ref", "refs/remotes/origin/main", revision);
  return revision;
}

function daemonTree(layout: Layout, label: string) {
  const root = scratch(`${layout}-${label}`);
  const prefix = layout === "old" ? oldDaemon : `${rootModule}/packages/daemon`;
  const metadata = layout === "old" ? "packages/daemon/go.mod" : "go.mod";
  write(root, metadata, `module "${layout === "old" ? oldDaemon : rootModule}"\n\ngo 1.24.0\n`);
  write(root, metadata.replace(/mod$/, "sum"), "");
  write(
    root,
    "packages/daemon/internal/marker/marker.go",
    `package marker\nconst Tree = ${JSON.stringify(label)}\n`
  );
  write(root, "packages/daemon/internal/daemon/daemon.go", "package daemon\n");
  return { root, prefix, metadata };
}

function goTest(root: string, name: string, tags = "e2e") {
  success(
    run(
      [
        "go",
        "-C",
        join(root, "packages/daemon"),
        "test",
        `-tags=${tags}`,
        "./internal/daemon",
        `-run=^${name}$`,
        "-count=1",
      ],
      repository
    )
  );
}

test("the generic parser rewrite changes only import literals for arbitrary module prefixes", () => {
  const target = scratch("generic-import-parser");
  write(target, "go.mod", "module example.test/target\n\ngo 1.24.0\n");
  write(target, "internal/value/value.go", 'package value\nconst Name = "own-target"\n');
  const source = join(target, "source.go.txt");
  const destination = join(target, "main.go");
  const body = `//go:generate echo "example.test/source/internal/value"
package main
import (
  "fmt"; v "example.test/source/internal/value"
)
const diagnostic = "example.test/source/internal/value"
var raw = \`import "example.test/source/internal/value"\`
func main() { fmt.Println(v.Name, diagnostic, raw) }
`;
  writeFileSync(source, body);
  const rewrite = () =>
    shell(`
. ${shellQuote(join(import.meta.dir, "target-go.sh"))}
target_go_rewrite example.test/source example.test/target ${shellQuote(source)} ${shellQuote(destination)}
`);
  success(rewrite());
  expect(readFileSync(destination, "utf8")).toBe(
    body.replace('v "example.test/source/internal/value"', 'v "example.test/target/internal/value"')
  );
  const tool = join(parserScratch, "target-go");
  const before = readFileSync(tool);
  success(rewrite());
  expect(readFileSync(tool).equals(before)).toBe(true);
  expect(readFileSync(source, "utf8")).toBe(body);
  const binary = join(target, "program");
  success(run(["go", "-C", target, "build", "-o", binary, "."], repository));
  expect(success(run([binary], repository))).toContain(
    "own-target example.test/source/internal/value"
  );
  writeFileSync(source, "not valid Go source");
  const refused = rewrite();
  expect(refused.code).not.toBe(0);
});

test("selected module prefixes reject escaped control bytes without emitting them", () => {
  const tree = daemonTree("root", "module-path-controls");
  const command = `
. ${shellQuote(join(import.meta.dir, "target-go.sh"))}
target_go_prefix ${shellQuote(tree.root)} packages/daemon
`;
  expect(success(shell(command))).toBe(`${rootModule}/packages/daemon`);
  for (const control of ["\n", "\u0085"]) {
    write(
      tree.root,
      "go.mod",
      `module "example.test/unsafe${control === "\n" ? "\\n" : "\\u0085"}path"\n\ngo 1.24.0\n`
    );
    const refused = shell(command);
    expect(refused.code).not.toBe(0);
    expect(refused.stdout).toBe("");
    expect(refused.stderr).toContain("control bytes");
    expect(refused.stderr).not.toContain("unsafe" + control + "path");
  }
});

function brokerClientTree(layout: Layout, outside = false) {
  const target = daemonTree(layout, "broker-clients");
  const sourceRoot = outside ? scratch("outside-envoy-source") : target.root;
  const module = layout === "old" ? "github.com/sjawhar/envoy" : rootModule;
  const prefix = layout === "old" ? module : `${module}/packages/envoy`;
  if (layout === "old") {
    write(sourceRoot, "packages/envoy/go.mod", `module ${module}\n\ngo 1.24.0\n`);
    if (outside) write(target.root, "packages/envoy/go.mod", `module ${module}\n\ngo 1.24.0\n`);
    write(
      target.root,
      "packages/daemon/go.mod",
      `module ${oldDaemon}

go 1.24.0

require ${module} v0.0.0
replace ${module} => ${outside ? join(sourceRoot, "packages/envoy") : "../envoy"}
`
    );
  }
  write(
    sourceRoot,
    "packages/envoy/cipheraddr/addr.go",
    'package cipheraddr\nconst Address = "fixture-address"\n'
  );
  write(
    sourceRoot,
    "packages/envoy/internal/cipherclient/client.go",
    'package cipherclient\nconst Implementation = "selected-tree"\n'
  );
  write(
    sourceRoot,
    "packages/envoy/cipherclient/client.go",
    `package cipherclient
import (
  "${prefix}/cipheraddr"
  "${prefix}/internal/cipherclient"
)
const Client = cipheraddr.Address + cipherclient.Implementation
`
  );
  return { ...target, sourceRoot, prefix };
}

describe("broker client source binding", () => {
  for (const layout of ["old", "root"] as const) {
    test(`${layout}-layout broker clients bind their real transitive sources and detect a changed client`, () => {
      const target = brokerClientTree(layout);
      const evidence = scratch("broker-client-evidence");
      const work = scratch("broker-client-work");
      const setup = `
evidence=${shellQuote(evidence)}
work=${shellQuote(work)}
check=fixture
${brokerFunctions}
`;
      success(shell(`${setup}\nbind_clients ${shellQuote(target.root)} candidate`));
      const manifest = JSON.parse(
        readFileSync(join(evidence, "candidate-client-sources.json"), "utf8")
      );
      const files = manifest.packages.flatMap((entry: { files: Record<string, string> }) =>
        Object.values(entry.files)
      );
      for (const path of [
        "packages/envoy/cipheraddr/addr.go",
        "packages/envoy/cipherclient/client.go",
        "packages/envoy/internal/cipherclient/client.go",
      ]) {
        expect(files).toContain(sha256(readFileSync(join(target.root, path))));
      }
      expect(manifest.packages).toHaveLength(3);
      success(
        shell(`${setup}\nbind_clients ${shellQuote(target.root)} base\nrequire_common_clients base`)
      );
      write(
        target.root,
        "packages/envoy/cipheraddr/addr.go",
        'package cipheraddr\nconst Address = "changed-address"\n'
      );
      success(shell(`${setup}\nbind_clients ${shellQuote(target.root)} changed`));
      const different = shell(`${setup}\nrequire_common_clients changed`);
      expect(different.code).toBe(1);
    });
  }

  test("the broker client binding refuses a module replacement outside the selected tree", () => {
    const target = brokerClientTree("old", true);
    const evidence = scratch("outside-client-evidence");
    const work = scratch("outside-client-work");
    const refused = shell(`
evidence=${shellQuote(evidence)}
work=${shellQuote(work)}
check=fixture
${brokerFunctions}
bind_clients ${shellQuote(target.root)} candidate
`);
    expect(refused.code).not.toBe(0);
  });

  test("a layout-only import difference between two arms is not a different broker client source", () => {
    const candidate = brokerClientTree("root");
    const base = brokerClientTree("old");
    const evidence = scratch("cross-client-evidence");
    const work = scratch("cross-client-work");
    const setup = `
evidence=${shellQuote(evidence)}
work=${shellQuote(work)}
check=fixture
${brokerFunctions}
bind_clients ${shellQuote(candidate.root)} candidate
bind_clients ${shellQuote(base.root)} base
`;
    success(shell(`${setup}\nrequire_common_clients base`));
    const candidateRaw = JSON.parse(
      readFileSync(join(evidence, "candidate-client-sources.json"), "utf8")
    );
    const baseRaw = JSON.parse(readFileSync(join(evidence, "base-client-sources.json"), "utf8"));
    const clientSource = "packages/envoy/cipherclient/client.go";
    const candidateHash = sha256(readFileSync(join(candidate.root, clientSource)));
    const baseHash = sha256(readFileSync(join(base.root, clientSource)));
    expect(candidateHash).not.toBe(baseHash);
    expect(
      candidateRaw.packages.flatMap((entry: { files: Record<string, string> }) =>
        Object.values(entry.files)
      )
    ).toContain(candidateHash);
    expect(
      baseRaw.packages.flatMap((entry: { files: Record<string, string> }) =>
        Object.values(entry.files)
      )
    ).toContain(baseHash);
    expect(JSON.stringify(candidateRaw.packages)).toContain(candidate.prefix + "/cipherclient");
    expect(JSON.stringify(baseRaw.packages)).toContain(base.prefix + "/cipherclient");
    write(
      base.root,
      "packages/envoy/cipheraddr/addr.go",
      'package cipheraddr\nconst Address = "changed-address"\n'
    );
    const different = shell(`${setup}\nrequire_common_clients base`);
    expect(different.code).toBe(1);
  });
});

test("the broker client comparison keeps embedded Go-looking data byte-exact", () => {
  const candidate = brokerClientTree("root");
  const base = brokerClientTree("old");
  const data = "packages/envoy/cipherclient/data/source.go";
  for (const arm of [candidate, base]) {
    const client = "packages/envoy/cipherclient/client.go";
    write(
      arm.root,
      client,
      readFileSync(join(arm.root, client), "utf8").replace("import (", 'import (\n  _ "embed"') +
        "\n//go:embed data/source.go\nvar EmbeddedSource string\n"
    );
    write(arm.root, data, 'package data\nimport "example.test/unchanged"\n');
  }
  const evidence = scratch("embedded-client-evidence");
  const work = scratch("embedded-client-work");
  const setup = `
evidence=${shellQuote(evidence)}
work=${shellQuote(work)}
check=fixture
${brokerFunctions}
`;
  success(
    shell(`${setup}
bind_clients ${shellQuote(candidate.root)} candidate
bind_clients ${shellQuote(base.root)} base
require_common_clients base
`)
  );
  for (const arm of [candidate, base]) {
    write(arm.root, data, `package data\nimport "${arm.prefix}/cipheraddr"\n`);
  }
  const different = shell(`${setup}
tool=$(build_client_census)
"$tool" ${shellQuote(candidate.root)} "$work/candidate-client-packages.json" \
  "$evidence/candidate-client-sources.json" "$evidence/candidate-client-comparison.json" \
  ${shellQuote(candidate.prefix)} ${shellQuote(candidate.prefix + "/cipheraddr")} ${shellQuote(candidate.prefix + "/cipherclient")}
"$tool" ${shellQuote(base.root)} "$work/base-client-packages.json" \
  "$evidence/base-client-sources.json" "$evidence/base-client-comparison.json" \
  ${shellQuote(base.prefix)} ${shellQuote(base.prefix + "/cipheraddr")} ${shellQuote(base.prefix + "/cipherclient")}
require_common_clients base
`);
  expect(different.code).toBe(1);
});

describe("broker client comparison boundaries", () => {
  for (const difference of [
    "client expression",
    "dependency edge",
    "non-import path string",
    "path-looking directive",
  ] as const) {
    test(`layout equivalence still refuses a changed ${difference}`, () => {
      const candidate = brokerClientTree("root");
      const base = brokerClientTree("old");
      const evidence = scratch("comparison-boundary-evidence");
      const work = scratch("comparison-boundary-work");
      const client = "packages/envoy/cipherclient/client.go";
      if (difference === "client expression") {
        write(
          base.root,
          client,
          readFileSync(join(base.root, client), "utf8").replace(
            "cipheraddr.Address + cipherclient.Implementation",
            'cipheraddr.Address + ":" + cipherclient.Implementation'
          )
        );
      } else if (difference === "dependency edge") {
        write(
          base.root,
          client,
          readFileSync(join(base.root, client), "utf8").replace(
            "import (",
            'import (\n  _ "strings"'
          )
        );
      } else {
        const suffix =
          difference === "non-import path string"
            ? (prefix: string) => `\nconst DiagnosticPath = "${prefix}/cipheraddr"\n`
            : (prefix: string) => `\n//go:generate echo "${prefix}/cipheraddr"\n`;
        for (const arm of [candidate, base]) {
          write(
            arm.root,
            client,
            readFileSync(join(arm.root, client), "utf8") + suffix(arm.prefix)
          );
        }
      }
      const bound = shell(`
evidence=${shellQuote(evidence)}
work=${shellQuote(work)}
check=fixture
${brokerFunctions}
bind_clients ${shellQuote(candidate.root)} candidate
bind_clients ${shellQuote(base.root)} base
`);
      success(bound);
      const different = shell(`
evidence=${shellQuote(evidence)}
check=fixture
${brokerFunctions}
require_common_clients base
`);
      expect(different.code).toBe(1);
    });
  }

  test("the transitive client census includes selected repository packages outside Envoy", () => {
    const candidate = brokerClientTree("root");
    const base = brokerClientTree("old");
    const shared = "github.com/cybermonklabs/legion/packages/shared";
    const siblingSource = "packages/shared/identity/identity.go";
    for (const arm of [candidate, base]) {
      write(arm.root, siblingSource, 'package identity\nconst Name = "same-shared-source"\n');
      if (arm === base) {
        write(arm.root, "packages/shared/go.mod", `module ${shared}\n\ngo 1.24.0\n`);
        write(
          arm.root,
          "packages/daemon/go.mod",
          readFileSync(join(arm.root, "packages/daemon/go.mod"), "utf8") +
            `\nrequire ${shared} v0.0.0\nreplace ${shared} => ../shared\n`
        );
        write(
          arm.root,
          "packages/envoy/go.mod",
          readFileSync(join(arm.root, "packages/envoy/go.mod"), "utf8") +
            `\nrequire ${shared} v0.0.0\n`
        );
      }
      const client = "packages/envoy/cipherclient/client.go";
      write(
        arm.root,
        client,
        readFileSync(join(arm.root, client), "utf8")
          .replace("import (", `import (\n  "${shared}/identity"`)
          .replace("cipherclient.Implementation", "cipherclient.Implementation + identity.Name")
      );
    }
    const evidence = scratch("shared-client-evidence");
    const work = scratch("shared-client-work");
    const setup = `
evidence=${shellQuote(evidence)}
work=${shellQuote(work)}
check=fixture
${brokerFunctions}
`;
    success(
      shell(`${setup}
bind_clients ${shellQuote(candidate.root)} candidate
bind_clients ${shellQuote(base.root)} base
require_common_clients base
`)
    );
    for (const name of ["candidate", "base"]) {
      const raw = JSON.parse(readFileSync(join(evidence, `${name}-client-sources.json`), "utf8"));
      expect(raw.packages).toHaveLength(4);
      expect(
        raw.packages.flatMap((entry: { files: Record<string, string> }) =>
          Object.values(entry.files)
        )
      ).toContain(sha256(readFileSync(join(base.root, siblingSource))));
    }
    write(base.root, siblingSource, 'package identity\nconst Name = "different-shared-source"\n');
    success(shell(`${setup}\nbind_clients ${shellQuote(base.root)} base`));
    const different = shell(`${setup}\nrequire_common_clients base`);
    expect(different.code).toBe(1);
  });

  for (const changed of ["version", "versioned replacement"] as const) {
    test(`the client comparison refuses a changed external dependency ${changed}`, () => {
      const candidate = brokerClientTree("root");
      const base = brokerClientTree("root");
      const evidence = scratch("external-version-evidence");
      const work = scratch("external-version-work");
      const proxy = scratch("client-module-proxy");
      const cache = scratch("client-module-cache");
      success(
        shell(`
python3 - ${shellQuote(proxy)} <<'PY'
import json
import pathlib
import sys
import zipfile
proxy = pathlib.Path(sys.argv[1])
for module in ("example.test/clientdep", "example.test/clientfork"):
    for version in ("v1.0.0", "v1.1.0"):
        output = proxy / module / "@v"
        output.mkdir(parents=True, exist_ok=True)
        files = {
            "go.mod": "module " + module + "\\n\\ngo 1.24.0\\n",
            "dependency.go": 'package clientdep\\nconst Value = "same-dependency-bytes"\\n',
        }
        (output / (version + ".mod")).write_text(files["go.mod"])
        (output / (version + ".info")).write_text(json.dumps({"Version": version, "Time": "2026-01-01T00:00:00Z"}))
        with zipfile.ZipFile(output / (version + ".zip"), "w") as archive:
            for name, body in files.items():
                archive.writestr(module + "@" + version + "/" + name, body)
PY
`)
      );
      const environment = { GOPROXY: `file://${proxy}`, GOMODCACHE: cache };
      for (const arm of [candidate, base]) {
        const file = "packages/envoy/cipheraddr/addr.go";
        write(
          arm.root,
          file,
          `package cipheraddr
import "example.test/clientdep"
const Address = "fixture-address" + clientdep.Value
`
        );
        const version = arm === candidate ? "v1.0.0" : "v1.1.0";
        success(
          run(
            [
              "go",
              "-C",
              arm.root,
              "mod",
              "edit",
              `-require=example.test/clientdep@${changed === "version" ? version : "v1.0.0"}`,
            ],
            repository,
            environment
          )
        );
        if (changed === "versioned replacement") {
          success(
            run(
              [
                "go",
                "-C",
                arm.root,
                "mod",
                "edit",
                `-replace=example.test/clientdep=example.test/clientfork@${version}`,
              ],
              repository,
              environment
            )
          );
        }
        success(run(["go", "-C", arm.root, "mod", "tidy"], repository, environment));
      }
      const setup = `
evidence=${shellQuote(evidence)}
work=${shellQuote(work)}
check=fixture
${brokerFunctions}
`;
      success(
        shell(
          `${setup}
bind_clients ${shellQuote(candidate.root)} candidate
bind_clients ${shellQuote(base.root)} base
`,
          environment
        )
      );
      const different = shell(`${setup}\nrequire_common_clients base`, environment);
      expect(different.code).toBe(1);
    });
  }

  test("the broker client binding refuses an unversioned external replacement", () => {
    const target = brokerClientTree("root");
    const external = scratch("unversioned-client-dependency");
    write(external, "go.mod", "module example.test/clientdep\n\ngo 1.24.0\n");
    write(external, "dependency.go", 'package clientdep\nconst Value = "outside"\n');
    write(
      target.root,
      "packages/envoy/cipheraddr/addr.go",
      `package cipheraddr
import "example.test/clientdep"
const Address = clientdep.Value
`
    );
    success(
      run(
        [
          "go",
          "-C",
          target.root,
          "mod",
          "edit",
          "-require=example.test/clientdep@v0.0.0",
          `-replace=example.test/clientdep=${external}`,
        ],
        repository
      )
    );
    const evidence = scratch("unversioned-client-evidence");
    const work = scratch("unversioned-client-work");
    const refused = shell(`
evidence=${shellQuote(evidence)}
work=${shellQuote(work)}
check=fixture
${brokerFunctions}
bind_clients ${shellQuote(target.root)} candidate
`);
    expect(refused.code).not.toBe(0);
  });

  test("the broker binding refuses an unrecorded Go source overlay", () => {
    const target = brokerClientTree("old");
    const evidence = scratch("go-overlay-evidence");
    const work = scratch("go-overlay-work");
    const overlay = join(scratch("source-overlay"), "overlay.json");
    writeFileSync(overlay, '{"Replace":{}}\n');
    const refused = shell(
      `
evidence=${shellQuote(evidence)}
work=${shellQuote(work)}
check=fixture
${brokerFunctions}
bind_clients ${shellQuote(target.root)} candidate
`,
      { GOFLAGS: `-overlay=${overlay}` }
    );
    expect(refused.code).not.toBe(0);
  });
});

const seedCases = [
  { contract: 357, native: 324, engine: 279 },
  { contract: 358, native: 358, engine: 279 },
  { contract: 371, native: 358, engine: 371 },
];

function seedSource(contract: number) {
  const root = scratch(`seed-templates-${contract}`);
  write(
    root,
    "scripts/e2e/lib/two-tree-seed.go.txt",
    `package main
import (
  "fmt"
  "os"
  "${oldDaemon}/internal/marker"
)
func main() {
  if len(os.Args) != 1 { os.Exit(2) }
  fmt.Printf("%s %s %s\\n", marker.Tree, native(), engine())
}
`
  );
  for (const native of [279, 287, 295, 308, 318, 322, 324, 358]) {
    write(
      root,
      `scripts/e2e/lib/two-tree-seed-native-${native}.go.txt`,
      `package main
import "${oldDaemon}/internal/marker"
func native() string { return marker.Tree + ":native-${native}" }
`
    );
  }
  for (const engine of [279, 371]) {
    write(
      root,
      `scripts/e2e/lib/two-tree-seed-engine-${engine}.go.txt`,
      `package main
import "${oldDaemon}/internal/marker"
func engine() string { return marker.Tree + ":engine-${engine}" }
`
    );
  }
  copy(root, "scripts/daemon-contract.sh");
  write(
    root,
    "packages/daemon/internal/api/version.go",
    `package api\nconst DaemonAPIVersion = ${contract}\n`
  );
  return { root, revision: commit(root) };
}

for (const layout of ["old", "root"] as const) {
  describe(`${layout}-layout target-owned overlays`, () => {
    for (const selected of seedCases) {
      test(`an archived tree builds the seed its contract ${selected.contract} selects against its own packages`, () => {
        const templates = seedSource(selected.contract);
        const target = daemonTree(layout, `target-${selected.contract}`);
        const output = scratch("seed-evidence");
        const names = [
          "scripts/e2e/lib/two-tree-seed.go.txt",
          `scripts/e2e/lib/two-tree-seed-native-${selected.native}.go.txt`,
          `scripts/e2e/lib/two-tree-seed-engine-${selected.engine}.go.txt`,
        ];
        const raw = names.map((name) => readFileSync(join(templates.root, name)));
        const prepared = shell(`
. ${shellQuote(twoTree)}
two_tree_seed_prepare ${shellQuote(templates.root)} ${shellQuote(templates.revision)} ${shellQuote(target.root)} ${shellQuote(output)}
`);
        success(prepared);
        const binary = join(output, "seed");
        success(
          run(
            [
              "go",
              "-C",
              join(target.root, "packages/daemon"),
              "build",
              "-buildvcs=false",
              "-o",
              binary,
              "./cmd/two-tree-seed",
            ],
            repository
          )
        );
        expect(success(run([binary], repository))).toBe(
          `target-${selected.contract} target-${selected.contract}:native-${selected.native} target-${selected.contract}:engine-${selected.engine}`
        );
        expect(run([binary, "unexpected"], repository).code).toBe(2);
        const manifest = JSON.parse(readFileSync(join(output, "seed-sources.json"), "utf8"));
        expect(manifest.templates.map((entry: { path: string }) => entry.path)).toEqual(names);
        const compiled = manifest.templates.map((entry: { file: string; sha256: string }) => {
          const body = readFileSync(entry.file);
          expect(entry.sha256).toBe(sha256(body));
          return body;
        });
        expect(manifest.sourceSha256).toBe(sha256(Buffer.concat(compiled)));
        expect(prepared.stdout.trim()).toBe(manifest.sourceSha256);
        const rawDigest = sha256(Buffer.concat(raw));
        if (layout === "old") expect(manifest.sourceSha256).toBe(rawDigest);
        else expect(manifest.sourceSha256).not.toBe(rawDigest);
      });
    }

    for (const arm of ["candidate", "unpaced"] as const) {
      test(`the ${arm} broker preflight compiles a copy that matches its tree and records those bytes`, () => {
        const head = scratch("broker-head");
        const target = daemonTree(layout, "broker-own-tree");
        write(
          head,
          "scripts/e2e/lib/broker-boot-recovery-preflight.go.txt",
          `//go:build e2e
package daemon
import (
  "os"
  "strconv"
  "testing"
  "${oldDaemon}/internal/cipher"
  "${oldDaemon}/internal/marker"
)
func TestOverlayOwnTree(t *testing.T) {
  if marker.Tree != "broker-own-tree" { t.Fatal(marker.Tree) }
  want, err := strconv.Atoi(os.Getenv("FIXTURE_REGISTRATION"))
  if err != nil { t.Fatal(err) }
  if got := cipher.Registration(); got != want { t.Fatalf("registration=%d want=%d", got, want) }
}
`
        );
        write(
          target.root,
          "packages/daemon/internal/cipher/registration.go",
          `package cipher
type keeper struct{ client client }
type client struct{}
type limiter struct{}
func (client) registrationLimiter() limiter { return limiter{} }
func (limiter) Reserve(now int) int { return now + 20 }
func Registration() int {
  now := 5
  k := keeper{}
  _ = k
\tat := k.client.registrationLimiter().Reserve(now)
  return at
}
`
        );
        write(
          target.root,
          "packages/daemon/internal/daemon/broker_boot_recovery_adapter_live_test.go",
          "package daemon\n"
        );
        const evidence = scratch("broker-evidence");
        write(evidence, "candidate-client-sources.json", "{}\n");
        const binary = join(evidence, `${arm}.test`);
        success(
          shell(`
root=${shellQuote(head)}
evidence=${shellQuote(evidence)}
check=fixture
${brokerAssignment("daemon_dir")}
${brokerAssignment("adapter_file")}
${brokerAssignment("preflight_template")}
driver_files=()
${brokerFunctions}
record_sources candidate ${shellQuote(target.root)} candidate
build_driver ${shellQuote(target.root)} ${shellQuote(binary)} ${arm === "unpaced" ? 1 : 0}
`)
        );
        const registration = arm === "unpaced" ? "5" : "25";
        success(
          run([binary, "-test.run=^TestOverlayOwnTree$", "-test.count=1"], repository, {
            FIXTURE_REGISTRATION: registration,
          })
        );
        const wrong = run([binary, "-test.run=^TestOverlayOwnTree$", "-test.count=1"], repository, {
          FIXTURE_REGISTRATION: arm === "unpaced" ? "25" : "5",
        });
        expect(wrong.code).toBe(1);
        const overlay = JSON.parse(readFileSync(`${binary}.overlay.json`, "utf8"));
        const preflight = join(
          target.root,
          "packages/daemon/internal/daemon/broker_boot_recovery_preflight_live_test.go"
        );
        const manifest = JSON.parse(readFileSync(join(evidence, `${arm}-sources.json`), "utf8"));
        expect(manifest.driver.preflight).toBe(sha256(readFileSync(overlay.Replace[preflight])));
        const raw = sha256(
          readFileSync(join(head, "scripts/e2e/lib/broker-boot-recovery-preflight.go.txt"))
        );
        if (layout === "old") expect(manifest.driver.preflight).toBe(raw);
        else expect(manifest.driver.preflight).not.toBe(raw);
        if (arm === "unpaced") {
          const source = "packages/daemon/internal/cipher/registration.go";
          expect(manifest.production[source]).toBe(
            sha256(readFileSync(overlay.Replace[join(target.root, source)]))
          );
        }
      });
    }

    test("the broker source record binds the module metadata of the tree it describes", () => {
      const target = daemonTree(layout, "broker-metadata");
      write(
        target.root,
        "packages/daemon/internal/daemon/broker_boot_recovery_adapter_live_test.go",
        "package daemon\n"
      );
      const evidence = scratch("broker-metadata-evidence");
      success(
        shell(`
root=${shellQuote(repository)}
evidence=${shellQuote(evidence)}
check=fixture
${brokerAssignment("daemon_dir")}
${brokerAssignment("adapter_file")}
${brokerAssignment("preflight_template")}
driver_files=()
${brokerFunctions}
record_sources candidate ${shellQuote(target.root)} candidate
`)
      );
      const manifest = JSON.parse(readFileSync(join(evidence, "candidate-sources.json"), "utf8"));
      const sum = target.metadata.replace(/mod$/, "sum");
      expect(manifest.module_metadata[target.metadata]).toBe(
        sha256(readFileSync(join(target.root, target.metadata)))
      );
      expect(manifest.module_metadata[sum]).toBe(sha256(readFileSync(join(target.root, sum))));
    });

    test("approved-version base seams compile against the base's own packages", () => {
      const target = daemonTree(layout, "approved-version-base");
      write(
        target.root,
        "packages/daemon/internal/api/api.go",
        "package api\nconst DaemonAPIVersion = 371\ntype HandoffCompleteRequest struct {\n PlanRating *int\n}\n"
      );
      write(
        target.root,
        "packages/daemon/internal/phase/phase.go",
        "package phase\ntype Phase string\n"
      );
      write(
        target.root,
        "packages/daemon/internal/workflow/workflow.go",
        `package workflow
type Engine struct{}
func (e *Engine) PromotedScope() {}
func (e *Engine) OpenFact() {}
func (e *Engine) StartArchitect() {}
`
      );
      write(
        target.root,
        "packages/daemon/internal/daemon/seams_test.go",
        `package daemon
func seedTransact() {}
func recordTaskAt() {}
func seedIssueAt() {}
func seedLineRole() {}
type shim struct{}
func (s *shim) serve() {}
`
      );
      write(
        target.root,
        "packages/daemon/internal/daemon/approved_version_news_live_test.go",
        `//go:build e2e
package daemon
import "testing"
func TestApprovedVersionOwnSeams(t *testing.T) {
  if got := versionNewsPluginContract(); got != 371 { t.Fatal(got) }
  if got := versionNewsPhase(); got != "verifying" { t.Fatal(got) }
}
`
      );
      write(
        target.root,
        "packages/daemon/internal/daemon/approved_version_news_part_one_steps_live_test.go",
        `//go:build e2e
package daemon
import "${target.prefix}/internal/phase"
var _ phase.Phase
func versionNewsPhase() string { return string(phase.Verifying) }
`
      );
      write(
        target.root,
        "packages/daemon/internal/daemon/approved_version_news_seed_live_test.go",
        "//go:build e2e\npackage daemon\n"
      );
      success(
        shell(`
root=${shellQuote(repository)}
${newsAssignment("driver_file")}
${newsAssignment("steps_file")}
${newsAssignment("seed_file")}
${newsFunctions}
note() { :; }
fail() { printf '%s\\n' "$*" >&2; exit 1; }
control_compat ${shellQuote(target.root)}
`)
      );
      goTest(target.root, "TestApprovedVersionOwnSeams");
    });

    test("the live-daemon driver reports its selected-tree contract-order stamp", () => {
      const target = daemonTree(layout, "live-daemon-stamp");
      write(
        target.root,
        "packages/daemon/internal/api/order.go",
        `package api
var contractOrder = "unstamped"
func ContractOrder() string { return contractOrder }
`
      );
      write(
        target.root,
        "packages/daemon/internal/daemon/order_test.go",
        `//go:build e2e

package daemon
import (
  "os"
  "testing"
  "${target.prefix}/internal/api"
  "${target.prefix}/internal/marker"
)
func TestSelectedTreeContractOrder(t *testing.T) {
  if marker.Tree != "live-daemon-stamp" { t.Fatal(marker.Tree) }
  if got, want := api.ContractOrder(), os.Getenv("FIXTURE_CONTRACT_ORDER"); got != want {
    t.Fatalf("contract order=%q want=%q", got, want)
  }
}
`
      );
      const buildDriver = scriptFunctions(join(import.meta.dir, "live-daemon-proof.sh"))(
        "build_daemon_driver"
      );
      const binary = join(scratch("live-daemon-stamp-binary"), "driver.test");
      success(
        shell(`
root=${shellQuote(target.root)}
${buildDriver}
build_daemon_driver ${shellQuote(binary)} v1:20261201000000
`)
      );
      success(
        run([binary, "-test.run=^TestSelectedTreeContractOrder$", "-test.count=1"], repository, {
          FIXTURE_CONTRACT_ORDER: "v1:20261201000000",
        })
      );
      const wrong = run(
        [binary, "-test.run=^TestSelectedTreeContractOrder$", "-test.count=1"],
        repository,
        {
          FIXTURE_CONTRACT_ORDER: "v1:19990101000000",
        }
      );
      expect(wrong.code).toBe(1);
    });

    test("the composed-workflows driver reports the revision it was stamped with", () => {
      const target = daemonTree(layout, "composed-stamp");
      write(
        target.root,
        "packages/daemon/internal/daemon/stamp_test.go",
        `//go:build e2e
package daemon
import (
  "os"
  "testing"
)
var obsoleteHoldsLoadedRevision = "unstamped"
func TestLoadedRevision(t *testing.T) {
  if got, want := obsoleteHoldsLoadedRevision, os.Getenv("FIXTURE_REVISION"); got != want {
    t.Fatalf("revision=%q want=%q", got, want)
  }
}
`
      );
      const binary = join(scratch("composed-stamp-binary"), "driver.test");
      success(
        shell(
          `${composedFunctions}\nbuild_holds_driver ${shellQuote(target.root)} selected-commit ${shellQuote(binary)}`
        )
      );
      success(
        run([binary, "-test.run=^TestLoadedRevision$", "-test.count=1"], repository, {
          FIXTURE_REVISION: "selected-commit",
        })
      );
      const other = run([binary, "-test.run=^TestLoadedRevision$", "-test.count=1"], repository, {
        FIXTURE_REVISION: "another-commit",
      });
      expect(other.code).toBe(1);
    });

    test("the two-tree build stamps the command and the legacy daemon in the tree's own packages", () => {
      const target = daemonTree(layout, "two-tree-command");
      copy(target.root, "scripts/daemon-contract.sh");
      copy(target.root, "scripts/daemon-contract-order.sh");
      write(
        target.root,
        `packages/daemon/internal/api/contract_${contractID}_fixture.go`,
        "package api\n"
      );
      write(
        target.root,
        "packages/daemon/internal/api/version.go",
        `package api
const DaemonAPIVersion = 371
var contractOrder = "unstamped"
func Entries() string {
  if contractOrder != "v1:${contractID}" { return "contract 371\\norder missing\\n" }
  return "contract 371\\norder stamped\\n${contractID} 371 fixture\\n"
}
`
      );
      write(
        target.root,
        "packages/daemon/cmd/legion/main.go",
        `package main
import (
  "fmt"
  "os"
  "${target.prefix}/internal/api"
)
var revision = "unstamped"
func main() {
  if len(os.Args) == 3 && os.Args[1] == "version" && os.Args[2] == "--contracts" { fmt.Print(api.Entries()); return }
  if len(os.Args) == 2 && os.Args[1] == "version" { fmt.Println(revision); return }
  os.Exit(2)
}
`
      );
      write(
        target.root,
        "packages/daemon/internal/app/app.go",
        'package app\nvar revision = "unstamped"\nfunc Revision() string { return revision }\n'
      );
      write(
        target.root,
        "packages/daemon/cmd/legiond/main.go",
        `package main
import (
  "fmt"
  "${target.prefix}/internal/app"
)
func main() { fmt.Println(app.Revision()) }
`
      );
      const revision = commit(target.root);
      const output = scratch("two-tree-command-output");
      const identity = scratch("two-tree-command-identity");
      success(
        shell(`
. ${shellQuote(twoTree)}
two_tree_build ${shellQuote(target.root)} fixture ${shellQuote(revision)} ${shellQuote(output)} working ${shellQuote(identity)}
`)
      );
      expect(success(run([join(output, "legion"), "version"], repository))).toBe(revision);
      expect(success(run([join(output, "legiond")], repository))).toBe(revision);
      expect(run([join(output, "legion"), "wrong-command"], repository).code).toBe(2);
      expect(readFileSync(join(output, "entries.txt"), "utf8")).toBe(
        `contract 371\norder stamped\n${contractID} 371 fixture\n`
      );
      const source = JSON.parse(readFileSync(join(output, "source-contracts.json"), "utf8"));
      const build = JSON.parse(readFileSync(join(output, "build.json"), "utf8"));
      expect(source).toMatchObject({
        commit: revision,
        tree: git(target.root, "rev-parse", "HEAD^{tree}"),
        stamp: `v1:${contractID}`,
        contract: 371,
      });
      expect(build.digests.legion).toBe(sha256(readFileSync(join(output, "legion"))));
      expect(build.digests["source-contracts"]).toBe(
        sha256(readFileSync(join(output, "source-contracts.json")))
      );
    });
  });
}

describe("archived caller materialization", () => {
  for (const layout of ["old", "root"] as const) {
    test(`approved-version copies all three HEAD driver files into a ${layout}-layout selected archive`, () => {
      const head = daemonTree(layout === "old" ? "root" : "old", "head");
      const target = daemonTree(layout, "selected-archive");
      const paths = [
        "packages/daemon/internal/daemon/approved_version_news_live_test.go",
        "packages/daemon/internal/daemon/approved_version_news_part_one_steps_live_test.go",
        "packages/daemon/internal/daemon/approved_version_news_seed_live_test.go",
      ];
      const originals = paths.map((path, index) => {
        const body = `//go:build e2e
package daemon
import "${head.prefix}/internal/marker"
const literal${index} = "${head.prefix}/internal/marker"
// "${head.prefix}/internal/marker"
var copied${index} = marker.Tree
`;
        write(head.root, path, body);
        return body;
      });
      write(
        target.root,
        "packages/daemon/internal/daemon/verify_test.go",
        `package daemon
import "testing"
func TestCopiedNews(t *testing.T) {
  if copied0 != "selected-archive" || copied1 != copied0 || copied2 != copied0 { t.Fatal(copied0, copied1, copied2) }
}
`
      );
      success(
        shell(`
root=${shellQuote(head.root)}
${newsAssignment("driver_file")}
${newsAssignment("steps_file")}
${newsAssignment("seed_file")}
${newsFunctions}
note() { :; }
fail() { printf '%s\\n' "$*" >&2; exit 1; }
control_install_driver ${shellQuote(target.root)}
`)
      );
      paths.forEach((path, index) => {
        const expected = originals[index].replace(
          `import "${head.prefix}/internal/marker"`,
          `import "${target.prefix}/internal/marker"`
        );
        expect(readFileSync(join(target.root, path), "utf8")).toBe(expected);
        expect(readFileSync(join(head.root, path), "utf8")).toBe(originals[index]);
      });
      goTest(target.root, "TestCopiedNews");
    });

    test(`composed-workflows copies every historical harness form into a ${layout}-layout selected archive`, () => {
      const head = daemonTree(layout === "old" ? "root" : "old", "head");
      const target = daemonTree(layout, "selected-archive");
      const names = [
        "composed_workflows_obsolete_holds_writer_live_test.go",
        "composed_review_hold_b1_writer_live_test.go",
        "composed_workflows_capture_test.go",
        "composed_workflows_v87_plan_writer_live_test.go",
        "composed_workflows_v87_preplan_writer_live_test.go",
        "composed_workflows_v87_seal_writer_live_test.go",
        "composed_workflows_v87_chain_live_test.go",
      ];
      const paths = names.map((name) => `packages/daemon/internal/daemon/${name}`);
      const originals = paths.map((path, index) => {
        const body = `package daemon
import (
  m "${head.prefix}/internal/marker"
)
const originalPath${index} = "${head.prefix}/internal/marker"
var harness${index} = m.Tree
`;
        write(head.root, path, body);
        return body;
      });
      write(
        target.root,
        "packages/daemon/internal/daemon/verify_test.go",
        `package daemon
import "testing"
func TestCopiedHolds(t *testing.T) {
  for _, tree := range []string{${paths.map((_, index) => `harness${index}`).join(",")}} {
    if tree != "selected-archive" { t.Fatal(tree) }
  }
}
`
      );
      success(
        shell(`
root=${shellQuote(head.root)}
${composedFunctions}
install_holds_overlay ${shellQuote(target.root)} ${paths.map(shellQuote).join(" ")}
`)
      );
      paths.forEach((path, index) => {
        expect(readFileSync(join(target.root, path), "utf8")).toBe(
          originals[index].replace(
            `m "${head.prefix}/internal/marker"`,
            `m "${target.prefix}/internal/marker"`
          )
        );
        expect(readFileSync(join(head.root, path), "utf8")).toBe(originals[index]);
      });
      goTest(target.root, "TestCopiedHolds");
    });
  }
});

describe("historical capture call sites", () => {
  for (const holds of [false, true]) {
    test(`the ${holds ? "holds" : "ordinary"} capture call site compiles root-layout HEAD in a nested selected tree`, () => {
      const head = daemonTree("root", "head-not-selected");
      const target = daemonTree("old", "selected-capture");
      const captureFile = "packages/daemon/internal/daemon/composed_workflows_capture_test.go";
      const holdsFile =
        "packages/daemon/internal/daemon/composed_workflows_obsolete_holds_writer_live_test.go";
      write(
        head.root,
        captureFile,
        `package daemon
import (
  "os"
  "testing"
  m "${head.prefix}/internal/marker"
)
var obsoleteHoldsLoadedRevision = "unstamped"
const capturePath = "${head.prefix}/internal/marker"
func TestComposedWorkflowsCaptureWriter(t *testing.T) {
  if m.Tree != os.Getenv("FIXTURE_TREE") { t.Fatal(m.Tree) }
  if capturePath != "${head.prefix}/internal/marker" { t.Fatal(capturePath) }
}
`
      );
      write(
        head.root,
        holdsFile,
        `package daemon
import (
  "testing"
  m "${head.prefix}/internal/marker"
)
func TestComposedWorkflowsCaptureObsoleteHolds(t *testing.T) {
  TestComposedWorkflowsCaptureWriter(t)
  if m.Tree != "selected-capture" { t.Fatal(m.Tree) }
  if obsoleteHoldsLoadedRevision != "selected-commit" { t.Fatal(obsoleteHoldsLoadedRevision) }
}
`
      );
      write(
        head.root,
        "scripts/e2e/lib/live-daemon-proof.sh",
        `live_daemon_proof() {
  if [ "$#" -eq 6 ]; then
    "$6" -test.run "^$3$" -test.count=1
  else
    go -C "$root/packages/daemon" test -tags=e2e ./internal/daemon -run "^$3$" -count=1
  fi
}
`
      );
      const source = readFileSync(composed, "utf8");
      const start = source.indexOf("\ncapture_test=TestComposedWorkflowsCaptureWriter\n");
      const end = source.indexOf("\nrun_status=$?", start);
      if (start < 0 || end < 0) throw new Error("composed capture execution block is absent");
      const capture = source.slice(start, end);
      const invoke = (want: string) => {
        const work = scratch("capture-call-site");
        return shell(
          `
root=${shellQuote(head.root)}
scratch=${shellQuote(work)}
evidence=${shellQuote(scratch("capture-call-site-evidence"))}
archives=
writer=fixture
forms=fixture
cases=
holds_capture=${holds ? "1" : "''"}
pinned=selected-commit
harness_file=${shellQuote(captureFile)}
cp -R ${shellQuote(target.root)} "$scratch/previous"
${composedFunctions}
run_verdict() { return "$1"; }
${capture}
`,
          { FIXTURE_TREE: want }
        );
      };
      success(invoke("selected-capture"));
      expect(invoke("wrong-selected-tree").code).not.toBe(0);
    });
  }
});

describe("selected Envoy archive boundaries", () => {
  for (const layout of ["old", "root"] as const) {
    test(`stored-order overlays compile ${layout === "old" ? "root" : "old"}-layout source in a ${layout}-layout selected archive`, () => {
      const tree = scratch("stored-order-source");
      const metadata = layout === "old" ? "packages/envoy/go.mod" : "go.mod";
      const sourcePrefix =
        layout === "old" ? `${rootModule}/packages/envoy` : "github.com/sjawhar/envoy";
      write(
        tree,
        metadata,
        `module ${layout === "old" ? "github.com/sjawhar/envoy" : rootModule}\n\ngo 1.24.0\n`
      );
      write(
        tree,
        "packages/envoy/internal/identity/identity.go",
        'package identity\nconst Tree = "selected-stored-order"\n'
      );
      write(
        tree,
        "packages/envoy/cmd/dispatch/main.go",
        `package main
import "os"
func main() {
  if len(os.Args) != 2 { os.Exit(2) }
  for _, entry := range subcommands {
    if entry.name == os.Args[1] { entry.run(os.Args[2:]); return }
  }
  os.Exit(2)
}
`
      );
      const registry = "packages/envoy/cmd/dispatch/subcommands.go";
      const table = `package main
type subcommand struct { name string; run func([]string) }
var subcommands = []subcommand{
}
`;
      write(tree, registry, table);
      const selected = commit(tree);
      unlinkSync(join(tree, metadata));
      write(
        tree,
        layout === "old" ? "go.mod" : "packages/envoy/go.mod",
        `module ${layout === "old" ? rootModule : "github.com/sjawhar/envoy"}\n\ngo 1.24.0\n`
      );
      write(
        tree,
        "packages/envoy/internal/identity/identity.go",
        'package identity\nconst Tree = "source-not-selected"\n'
      );
      write(
        tree,
        "packages/envoy/internal/dispatch/docs/storedorder.go",
        `package docs
import m "${sourcePrefix}/internal/identity"
//go:generate echo "${sourcePrefix}/internal/identity"
const Literal = "${sourcePrefix}/internal/identity"
func Selected() string { return m.Tree }
`
      );
      write(
        tree,
        "packages/envoy/cmd/dispatch/storedorder.go",
        `package main
import (
  "fmt"
  d "${sourcePrefix}/internal/dispatch/docs"
)
func storedOrder(_ []string) { fmt.Println(d.Selected(), d.Literal) }
`
      );
      write(
        tree,
        registry,
        table.replace(
          "var subcommands = []subcommand{\n",
          'var subcommands = []subcommand{\n\t{"stored-order", func(args []string) {\n\t\tstoredOrder(args)\n\t}},\n'
        )
      );
      const overlay = commitAll(tree, "overlay-source");
      const assignment = scriptAssignments(cluster);
      const definitions = scriptFunctions(cluster);
      const output = join(scratch("stored-order-binary"), "dispatch");
      success(
        shell(`
REPO_DIR=${shellQuote(tree)}
ENVOY_DIR=${shellQuote(join(repository, "packages/envoy"))}
${assignment("STORED_ORDER_COMMAND")}
${assignment("STORED_ORDER_FILES")}
${assignment("STORED_ORDER_REGISTRY")}
${assignment("STORED_ORDER_ANCHOR")}
. ${shellQuote(join(import.meta.dir, "target-go.sh"))}
${["build_at_commit", "stored_order_entry", "stored_order_register", "stored_order_overlay"].map(definitions).join("\n")}
build_at_commit ${selected} ./cmd/dispatch ${shellQuote(output)} ${overlay}
`)
      );
      expect(success(run([output, "stored-order"], repository))).toBe(
        `selected-stored-order ${sourcePrefix}/internal/identity`
      );
      expect(run([output, "unknown-command"], repository).code).toBe(2);
      expect(existsSync(join(tree, "packages/daemon"))).toBe(false);
    });
  }

  for (const reader of ["cluster", "stack"] as const) {
    test(`${reader} refuses a module-less selected archive beneath an enclosing module`, () => {
      const tree = scratch("missing-envoy-module");
      write(
        tree,
        "packages/envoy/cmd/dispatch/main.go",
        'package main\nfunc main() { println("enclosing-module-leak") }\n'
      );
      write(tree, "packages/envoy/cmd/dispatch/pprof.go", "package main\n");
      write(tree, "packages/envoy/internal/dispatch/store/migrations/0001_first.up.sql", "");
      const selected = commit(tree);
      const outer = scratch("enclosing-module");
      write(outer, "go.mod", "module example.test/enclosing\n\ngo 1.24.0\n");
      mkdirSync(join(outer, "bin"));
      const output = join(outer, "bin/dispatch");
      const definition = scriptFunctions(reader === "cluster" ? cluster : stack);
      const helpers =
        reader === "cluster"
          ? definition("build_at_commit")
          : [
              "resolve_commit",
              "newest_migration",
              "migration_versions",
              "write_build_json",
              "build_dispatch_at",
            ]
              .map(definition)
              .join("\n");
      const refused = shell(`
REPO_DIR=${shellQuote(tree)}
SRC=${shellQuote(tree)}
ROOT=${shellQuote(join(outer, "stack"))}
note() { :; }
die() { printf '%s\\n' "$*" >&2; exit 1; }
sha256_of() { sha256sum -- "$1" | cut -d' ' -f1; }
${helpers}
${reader === "cluster" ? "build_at_commit" : "build_dispatch_at"} ${selected} ${reader === "cluster" ? "./cmd/dispatch " : ""}${shellQuote(output)}
`);
      expect(refused.code).not.toBe(0);
      expect(existsSync(output)).toBe(false);
      expect(refused.stderr).toContain("no in-tree Go module");
    });
  }
});

describe("revocation selected module inputs", () => {
  const definition = scriptFunctions(revocation);
  for (const layout of ["old", "root"] as const) {
    test(`the ${layout}-layout revocation checkout checks only its owning module pins`, () => {
      const target = brokerClientTree(layout);
      write(target.root, "go.sum", "");
      if (layout === "old")
        write(target.root, "go.mod", "module example.test/outer\n\ngo 1.24.0\n");
      commit(target.root);
      expect(
        success(
          shell(`
${definition("envoy_import_prefix")}
envoy_import_prefix ${shellQuote(join(target.root, "packages/envoy"))}
`)
        )
      ).toBe(target.prefix);
      const clean = () =>
        shell(`
REPO_ROOT=${shellQuote(target.root)}
ENVOY_DIR=${shellQuote(join(target.root, "packages/envoy"))}
${definition("candidate_sources_clean")}
candidate_sources_clean
`);
      success(clean());
      for (const pin of ["go.sum", "go.mod"]) {
        const original = readFileSync(join(target.root, pin), "utf8");
        write(target.root, pin, original + "\n");
        if (layout === "root") expect(clean().code).toBe(1);
        else success(clean());
        write(target.root, pin, original);
      }
      write(
        target.root,
        "packages/envoy/cipheraddr/addr.go",
        'package cipheraddr\nconst Address = "dirty"\n'
      );
      expect(clean().code).toBe(1);
    });
  }

  test("revocation rejects control bytes in decoded selected module paths", () => {
    const tree = scratch("revocation-module-path");
    mkdirSync(join(tree, "packages/envoy"), { recursive: true });
    const currentCommand = `
${definition("envoy_import_prefix")}
envoy_import_prefix ${shellQuote(join(tree, "packages/envoy"))}
`;
    const command = `
REPO_ROOT=${shellQuote(tree)}
${definition("commit_cipherd_path")}
`;
    write(tree, "go.mod", "module example.test/root\n\ngo 1.24.0\n");
    expect(success(shell(`${command}\ncommit_cipherd_path ${commit(tree)}`))).toBe(
      "example.test/root/packages/envoy/cmd/cipherd"
    );
    expect(success(shell(currentCommand))).toBe("example.test/root/packages/envoy");
    for (const control of ["\\n", "\\u0085"]) {
      write(tree, "go.mod", `module "example.test/unsafe${control}path"\n\ngo 1.24.0\n`);
      const refused = shell(`${command}\ncommit_cipherd_path ${commitAll(tree, "unsafe-module")}`);
      expect(refused.code).not.toBe(0);
      expect(refused.stdout).toBe("");
      const current = shell(currentCommand);
      expect(current.code).not.toBe(0);
      expect(current.stdout).toBe("");
    }
  });

  test("revocation quotes unsupported binary module paths in diagnostics", () => {
    const tree = scratch("revocation-identity");
    write(tree, "go.mod", "module example.test/unsupported\n\ngo 1.24.0\n");
    write(tree, "main.go", "package main\nfunc main() {}\n");
    const binary = join(tree, "broker");
    success(run(["go", "-C", tree, "build", "-o", binary, "."], repository));
    const bytes = readFileSync(binary);
    const module = Buffer.from("example.test/unsupported");
    const unsafe = Buffer.from("example.test/uns\u001bpported");
    let position = bytes.indexOf(module);
    expect(position).toBeGreaterThanOrEqual(0);
    while (position >= 0) {
      unsafe.copy(bytes, position);
      position = bytes.indexOf(module, position + module.length);
    }
    writeFileSync(binary, bytes);
    const refused = shell(`
${definition("identity_of")}
if identity_of ${shellQuote(binary)}; then exit 1; fi
printf '%s\\n' "$WHY"
`);
    const diagnostic = success(refused);
    expect(diagnostic).toContain("has unsupported Go build metadata");
    expect(diagnostic).toContain("$'");
    expect(diagnostic).not.toContain("\u001b");
  });
});

describe("browser-cover selected Go bootstrap", () => {
  const source = readFileSync(browserPod, "utf8");
  const start = source.indexOf("\ngo_metadata=$tree/go.work\n");
  const end = source.indexOf("\ndigest=$(curl", start);
  if (start < 0 || end < 0) throw new Error("browser-cover Go bootstrap block is absent");
  const bootstrap = source.slice(start, end);

  for (const layout of ["old", "root"] as const) {
    test(`the ${layout}-layout browser bootstrap reads selected default and commented metadata without Go`, () => {
      const selected = scratch("browser-selected");
      const caller = scratch("browser-caller");
      write(caller, "go.work", "go 1.99.1\n");
      write(
        selected,
        layout === "old" ? "go.work" : "go.mod",
        `${layout === "root" ? "module example.test/selected\n\n" : ""}go 1.24.7 // selected SDK\n\ntoolchain default // use the go line\n`
      );
      copy(selected, ".github/actions/setup-bazel/go-version.sh");
      const result = run(
        [
          "bash",
          "-euo",
          "pipefail",
          "-c",
          `
tree=${shellQuote(selected)}
fail_setup() { printf '%s\\n' "$*" >&2; exit 2; }
go() { printf 'unexpected Go execution\\n' >&2; exit 97; }
curl() { printf 'unexpected download\\n' >&2; exit 98; }
export -f go curl
${bootstrap}
printf '%s\\n' "$gover"
`,
        ],
        caller,
        { GITHUB_WORKSPACE: caller }
      );
      expect(success(result)).toBe("1.24.7");
    });
  }

  for (const helper of ["absent", "workspace-only"] as const) {
    test(`the browser bootstrap preserves a selected historical ${helper} reader without Go`, () => {
      const selected = scratch("browser-historical");
      const caller = scratch("browser-historical-caller");
      write(selected, "go.work", "go 1.24.6\n\ntoolchain default\n");
      write(caller, "go.work", "go 1.99.1\n");
      if (helper === "workspace-only") {
        write(
          selected,
          ".github/actions/setup-bazel/go-version.sh",
          `#!/usr/bin/env bash
set -euo pipefail
awk '$1 == "go" { print $2; exit }' "\${GITHUB_WORKSPACE:?}/go.work"
`
        );
      }
      const result = run(
        [
          "bash",
          "-euo",
          "pipefail",
          "-c",
          `
tree=${shellQuote(selected)}
fail_setup() { printf '%s\\n' "$*" >&2; exit 2; }
go() { printf 'unexpected Go execution\\n' >&2; exit 97; }
curl() { printf 'unexpected download\\n' >&2; exit 98; }
export -f go curl
${bootstrap}
printf '%s\\n' "$gover"
`,
        ],
        caller,
        { GITHUB_WORKSPACE: caller }
      );
      expect(success(result)).toBe("1.24.6");
    });
  }

  test("the browser bootstrap refuses invalid selected metadata before Go or download", () => {
    const selected = scratch("browser-invalid");
    write(selected, "go.mod", "module example.test/invalid\n\ngo invalid\n");
    copy(selected, ".github/actions/setup-bazel/go-version.sh");
    const refused = shell(`
tree=${shellQuote(selected)}
fail_setup() { printf 'BS-SETUP-FAILED %s\\n' "$*" >&2; exit 2; }
go() { printf 'unexpected Go execution\\n' >&2; exit 97; }
curl() { printf 'unexpected download\\n' >&2; exit 98; }
export -f go curl
${bootstrap}
printf 'accepted-invalid-version\\n'
`);
    expect(refused.code).toBe(2);
    expect(refused.stderr).toContain("BS-SETUP-FAILED");
    expect(refused.stdout).toBe("");
    expect(refused.stderr).not.toContain("unexpected");
  });
});

const adapterRows: { head: Layout; target: Layout; candidate: boolean }[] = [
  { head: "old", target: "old", candidate: false },
  { head: "old", target: "root", candidate: false },
  { head: "root", target: "old", candidate: true },
  { head: "root", target: "root", candidate: true },
];

describe("driver files copied between trees", () => {
  for (const row of adapterRows) {
    test(`a ${row.head}-layout checkout's ${row.candidate ? "candidate" : "historical"} adapter builds in a ${row.target}-layout tree`, () => {
      const head = daemonTree(row.head, "broker-head");
      const target = daemonTree(row.target, "broker-adapter-target");
      const adapter = brokerAssignment("adapter_file").split("=")[1];
      const source = (branch: string, prefix: string) => `//go:build e2e
package daemon
import "${prefix}/internal/marker"
func adapterTree() string { return marker.Tree + ":${branch}" }
`;
      write(
        head.root,
        `packages/daemon/internal/daemon/${adapter}`,
        source("candidate", head.prefix)
      );
      write(
        head.root,
        "scripts/e2e/lib/broker-boot-recovery-base.go.txt",
        source("base", oldDaemon)
      );
      write(
        head.root,
        "packages/daemon/internal/daemon/driver_test.go",
        `//go:build e2e
package daemon
import (
  "testing"
  "${head.prefix}/internal/marker"
)
func TestAdapterOwnTree(t *testing.T) {
  want := "broker-adapter-target:${row.candidate ? "candidate" : "base"}"
  if got := adapterTree(); got != want || marker.Tree != "broker-adapter-target" { t.Fatal(got) }
}
`
      );
      write(
        target.root,
        "packages/daemon/internal/supervise/supervise.go",
        `package supervise\n${row.candidate ? "func BindingWrite() {}" : ""}\n`
      );
      const installed = shell(`
root=${shellQuote(head.root)}
check=fixture
${brokerAssignment("daemon_dir")}
${brokerAssignment("adapter_file")}
${brokerAssignment("base_adapter")}
driver_files=(driver_test.go)
${brokerFunctions}
install_driver ${shellQuote(target.root)}
`);
      expect(success(installed)).toBe(row.candidate ? "candidate" : "base");
      goTest(target.root, "TestAdapterOwnTree");
    });
  }
});

describe("controls", () => {
  test("a stamp aimed at the other layout's package path links and stamps nothing", () => {
    const target = daemonTree("root", "wrong-stamp");
    write(
      target.root,
      "packages/daemon/internal/daemon/stamp_test.go",
      `package daemon
import "testing"
var obsoleteHoldsLoadedRevision = "unstamped"
func TestStampControl(t *testing.T) {
  if obsoleteHoldsLoadedRevision != "selected-commit" { t.Fatalf("revision=%q", obsoleteHoldsLoadedRevision) }
}
`
    );
    const binary = join(scratch("wrong-stamp-binary"), "driver.test");
    success(
      run(
        [
          "go",
          "-C",
          join(target.root, "packages/daemon"),
          "test",
          "-c",
          "-ldflags",
          `-X ${oldDaemon}/internal/daemon.obsoleteHoldsLoadedRevision=selected-commit`,
          "-o",
          binary,
          "./internal/daemon",
        ],
        repository
      )
    );
    const unstamped = run([binary, "-test.run=^TestStampControl$", "-test.count=1"], repository);
    expect(unstamped.code).toBe(1);
  });

  test("an overlay that imports the other layout's package path does not compile", () => {
    const target = daemonTree("root", "wrong-overlay");
    const source = join(scratch("wrong-overlay-source"), "preflight.go.txt");
    writeFileSync(
      source,
      `package daemon\nimport "${oldDaemon}/internal/marker"\nvar Tree = marker.Tree\n`
    );
    const overlay = join(scratch("wrong-overlay-map"), "overlay.json");
    writeFileSync(
      overlay,
      JSON.stringify({
        Replace: {
          [join(target.root, "packages/daemon/internal/daemon/preflight_test.go")]: source,
        },
      })
    );
    const refused = run(
      [
        "go",
        "-C",
        join(target.root, "packages/daemon"),
        "test",
        "-overlay",
        overlay,
        "./internal/daemon",
      ],
      repository
    );
    expect(refused.code).not.toBe(0);
  });
});

function grantsTemplate() {
  const names = readdirSync(import.meta.dir).filter((name) =>
    /^live-rig-grants\.go(\.txt)?$/.test(name)
  );
  expect(names).toHaveLength(1);
  return names[0];
}

const carryId = "20261201000000-overlay-fixture";

function foldGrantsTree() {
  const carry = process.env.LEGION_TEST_MODULE_READER_CARRY;
  if (!carry)
    throw new Error(
      "LEGION_TEST_MODULE_READER_CARRY must name the prebuilt legion-carry executable"
    );
  const current = scratch("live-rig-fold");
  const template = grantsTemplate();
  copy(current, `scripts/e2e/lib/${template}`);
  write(current, "packages/envoy/go.mod", "module github.com/sjawhar/envoy\n\ngo 1.24.0\n");
  write(current, "packages/envoy/envoy.go", "package envoy\n");
  write(
    current,
    "packages/envoy/infra/go.mod",
    "module github.com/sjawhar/envoy/infra\n\ngo 1.24.0\n"
  );
  write(current, "packages/envoy/infra/infra.go", "package infra\n");
  write(current, "packages/envoy/infra/core/core.go", grantsCore);
  git(current, "init", "-q", "-b", "main");
  commitAll(current, "base");
  write(
    current,
    `tools/moves/registry/${carryId}/manifest.json`,
    JSON.stringify({
      id: carryId,
      kind: "module_merge",
      sources: ["packages/envoy", "packages/envoy/infra"],
      module: rootModule,
      writes: ["packages/envoy", "scripts/e2e/lib", "go.mod", "go.sum", "go.work", "go.work.sum"],
    })
  );
  commitAll(current, "map");
  return {
    current,
    template,
    applied: run(
      [resolve(process.env.TEST_SRCDIR ?? ".", carry), "-C", current, "apply", carryId],
      current
    ),
  };
}

const grantsCore = `package core
type Rules struct{ Allow, Deny []string }
type Permissions struct{ Publish, Subscribe Rules }
func ListenerHostPermissions(machine string) Permissions { return Permissions{Publish: Rules{Allow: []string{"pinned-listener." + machine}}} }
func SessionPermissions() Permissions { return Permissions{Publish: Rules{Allow: []string{"pinned-session"}}} }
func DispatchPermissions(machine string) Permissions { return Permissions{Publish: Rules{Allow: []string{"pinned-dispatch." + machine}}} }
`;

describe("live-rig grants across a module fold", () => {
  test("the grants renderer the fold leaves still builds in the pinned old module", () => {
    const { current, template, applied } = foldGrantsTree();
    if (applied.code !== 0) {
      throw new Error(
        `module_merge prerequisite failed before the grants check:\n${applied.stdout}${applied.stderr}`
      );
    }
    const pinned = scratch("live-rig-pinned");
    write(
      pinned,
      "packages/envoy/infra/go.mod",
      "module github.com/sjawhar/envoy/infra\n\ngo 1.24.0\n"
    );
    write(pinned, "packages/envoy/infra/core/core.go", grantsCore);
    copyFileSync(
      join(current, "scripts/e2e/lib", template),
      join(pinned, "packages/envoy/infra/live-rig-grants.go")
    );
    const infra = join(pinned, "packages/envoy/infra");
    const grants = JSON.parse(
      success(
        run(["go", "-C", infra, "run", "./live-rig-grants.go", "fixture-machine"], repository)
      )
    );
    expect(grants).toMatchObject({
      machine: "fixture-machine",
      listener: { publish: { allow: ["pinned-listener.fixture-machine"] } },
      sessions: { publish: { allow: ["pinned-session"] } },
      dispatch: { publish: { allow: ["pinned-dispatch.fixture-machine"] } },
    });
    const usage = run(["go", "-C", infra, "run", "./live-rig-grants.go"], repository);
    expect(usage.code).not.toBe(0);
  });
});
