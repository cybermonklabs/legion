import { describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  functionDefinitions,
  type Layout,
  moduleReaderHarness,
  oldDaemon,
  repository,
  rootModule,
  sha256,
  success,
  write,
} from "./module-reader-fixture";
import { shellQuote } from "./script-functions";

const { scratch, run, shell, daemonTree } = moduleReaderHarness("broker-client-census");
const broker = join(repository, "scripts/e2e/broker-boot-recovery.sh");
const brokerFunctions = functionDefinitions(broker);

// Each case runs this program, and the first would build it within its own time limit.
success(shell(`${brokerFunctions}\nbuild_client_census`));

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
    expect(JSON.stringify(candidateRaw.packages)).toContain(`${candidate.prefix}/cipherclient`);
    expect(JSON.stringify(baseRaw.packages)).toContain(`${base.prefix}/cipherclient`);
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
      `${readFileSync(join(arm.root, client), "utf8").replace("import (", 'import (\n  _ "embed"')}\n//go:embed data/source.go\nvar EmbeddedSource string\n`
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
build_client_census
"$target_go_dir/broker-client-census/census" ${shellQuote(candidate.root)} "$work/candidate-client-packages.json" \
  "$evidence/candidate-client-sources.json" "$evidence/candidate-client-comparison.json" \
  ${shellQuote(candidate.prefix)} ${shellQuote(`${candidate.prefix}/cipheraddr`)} ${shellQuote(`${candidate.prefix}/cipherclient`)}
"$target_go_dir/broker-client-census/census" ${shellQuote(base.root)} "$work/base-client-packages.json" \
  "$evidence/base-client-sources.json" "$evidence/base-client-comparison.json" \
  ${shellQuote(base.prefix)} ${shellQuote(`${base.prefix}/cipheraddr`)} ${shellQuote(`${base.prefix}/cipherclient`)}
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
          `${readFileSync(join(arm.root, "packages/daemon/go.mod"), "utf8")}\nrequire ${shared} v0.0.0\nreplace ${shared} => ../shared\n`
        );
        write(
          arm.root,
          "packages/envoy/go.mod",
          `${readFileSync(join(arm.root, "packages/envoy/go.mod"), "utf8")}\nrequire ${shared} v0.0.0\n`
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
