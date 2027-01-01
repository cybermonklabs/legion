import { describe, expect, test } from "bun:test";
import { readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import {
  copy,
  functionDefinitions,
  type Layout,
  moduleReaderGoEnv,
  moduleReaderHarness,
  oldDaemon,
  repository,
  rootModule,
  sha256,
  success,
  write,
} from "./module-reader-fixture";
import { scriptAssignments, scriptFunctions, shellQuote } from "./script-functions";

const { scratch, parserScratch, run, shell, git, commit, daemonTree, goTest } =
  moduleReaderHarness("module-reader-overlays");

if (!process.env.LEGION_GO_STDLIB) {
  function prepare(args: string[], extra: Record<string, string> = {}) {
    const command = ["go", "build", ...args];
    const part = command.join(" ");
    const result = spawnWithin({ part, boundMs: 15_000 }, command, {
      cwd: repository,
      env: { ...moduleReaderGoEnv(), ...extra },
    });
    if (result.exitCode !== 0) {
      throw new Error(`${part} failed: ${result.stderr}${result.stdout}`);
    }
  }
  prepare(["-trimpath", "fmt", "go/parser"], { CGO_ENABLED: "0" });
  prepare(["encoding/json", "testing", "testing/internal/testdeps"]);
}

const contractID = "20261201000000";
const broker = join(repository, "scripts/e2e/broker-boot-recovery.sh");
const news = join(repository, "scripts/e2e/approved-version-news.sh");
const composed = join(repository, "scripts/e2e/composed-workflows.sh");
const twoTree = join(import.meta.dir, "two-tree-completion.sh");
const brokerAssignment = scriptAssignments(broker);
const newsAssignment = scriptAssignments(news);
const natsServer = `. ${shellQuote(join(import.meta.dir, "nats-server.sh"))}`;
const brokerFunctions = `${natsServer}\n${functionDefinitions(broker)}`;
const newsFunctions = functionDefinitions(news);
const composedFunctions = `${natsServer}\n${functionDefinitions(composed)}`;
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
test("target_go_rewrite refuses symlink sources and destinations without touching their targets", () => {
  const root = scratch("target-go-symlinks");
  const outside = scratch("target-go-outside");
  const sentinel = join(outside, "sentinel.go");
  const sentinelBody = 'package sentinel\nimport "example.test/source/pkg"\n';
  writeFileSync(sentinel, sentinelBody);
  const sourceLink = join(root, "source-link.go");
  symlinkSync(sentinel, sourceLink);
  const destRegular = join(root, "dest.go");
  const refusedSource = shell(`
. ${shellQuote(join(import.meta.dir, "target-go.sh"))}
target_go_rewrite example.test/source example.test/target ${shellQuote(sourceLink)} ${shellQuote(destRegular)}
`);
  expect(refusedSource.code).not.toBe(0);
  expect(refusedSource.stderr).toContain("not a regular file");
  expect(readFileSync(sentinel, "utf8")).toBe(sentinelBody);

  const sourceRegular = join(root, "source.go");
  writeFileSync(sourceRegular, sentinelBody);
  const destLink = join(root, "dest-link.go");
  symlinkSync(sentinel, destLink);
  const refusedDest = shell(`
. ${shellQuote(join(import.meta.dir, "target-go.sh"))}
target_go_rewrite example.test/source example.test/target ${shellQuote(sourceRegular)} ${shellQuote(destLink)}
`);
  expect(refusedDest.code).not.toBe(0);
  expect(refusedDest.stderr).toContain("not a regular file");
  expect(readFileSync(sentinel, "utf8")).toBe(sentinelBody);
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
      const scopeAware = layout === "root";
      const metadata = join(target.root, target.metadata);
      writeFileSync(
        metadata,
        `${readFileSync(metadata, "utf8")}\nrequire github.com/jackc/pgx/v5 v5.0.0\nreplace github.com/jackc/pgx/v5 => ./pgx\n`
      );
      const pgx = join(target.root, layout === "old" ? "packages/daemon/pgx" : "pgx");
      write(pgx, "go.mod", "module github.com/jackc/pgx/v5\n\ngo 1.24.0\n");
      write(pgx, "pgx.go", "package pgx\ntype Tx interface{}\n");
      write(target.root, "packages/daemon/internal/claim/claim.go", "package claim\ntype Role string\n");
      write(
        target.root,
        "packages/daemon/internal/record/record.go",
        "package record\ntype Issue struct { Key string }\n"
      );
      const promotionMethods = scopeAware
        ? `type Scope struct{ issue record.Issue }
func (e *Engine) PromotedScope(_ context.Context, _ pgx.Tx, issue record.Issue, _ claim.Role) (Scope, error) {
  return Scope{issue}, nil
}
func (e *Engine) StartPromotedWorker(_ context.Context, _ pgx.Tx, scope Scope, role claim.Role, _ bool, _ any) (bool, error) {
  e.Started = scope.issue.Key + ":" + string(role)
  return false, nil
}`
        : `func (e *Engine) StartPromotedWorker(_ context.Context, _ pgx.Tx, issue record.Issue, role claim.Role) error {
  e.Started = issue.Key + ":" + string(role)
  return nil
}`;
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
import (
  "context"
  "github.com/jackc/pgx/v5"
  "${target.prefix}/internal/claim"
  "${target.prefix}/internal/record"
)
type Engine struct{ Started string }
${promotionMethods}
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
import (
  "testing"
  "${target.prefix}/internal/workflow"
)
func TestApprovedVersionOwnSeams(t *testing.T) {
  if got := versionNewsPluginContract(); got != 371 { t.Fatal(got) }
  if got := versionNewsPhase(); got != "verifying" { t.Fatal(got) }
  engine := &workflow.Engine{}
  if err := versionNewsStartFixture(engine); err != nil { t.Fatal(err) }
  if got := engine.Started; got != "LEGION-1:implementer" { t.Fatal(got) }
  if got := "/api/v2/projects"; got[len("/api/"):] != "v1"+"/projects" { t.Fatal(got) }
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
        `//go:build e2e
package daemon
import (
  "context"
  "${target.prefix}/internal/record"
  "${target.prefix}/internal/workflow"
)
func versionNewsStartFixture(engine *workflow.Engine) error {
  return workflowtest.StartCurrentStep(context.Background(), nil, engine, record.Issue{Key: "LEGION-1"}, "implementer")
}
`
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
      expect(() => goTest(target.root, "TestMissingApprovedVersionSeams")).toThrow(
        "Missing PASS for Go test TestMissingApprovedVersionSeams."
      );
      console.log(goTest(target.root, "TestApprovedVersionOwnSeams"));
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
${natsServer}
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
run_composed
`,
          { FIXTURE_TREE: want }
        );
      };
      success(invoke("selected-capture"));
      expect(invoke("wrong-selected-tree").code).not.toBe(0);
    });
  }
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
