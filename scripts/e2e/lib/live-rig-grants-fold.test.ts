import { describe, expect, setDefaultTimeout, test } from "bun:test";
import { copyFileSync, readdirSync } from "node:fs";
import { join, resolve } from "node:path";
import {
  copy,
  moduleReaderHarness,
  repository,
  rootModule,
  success,
  write,
} from "./module-reader-fixture";

// A case compiles Go programs, which takes a busy machine longer than bun's 5 s.
setDefaultTimeout(30_000);

const { scratch, run, git, commitAll } = moduleReaderHarness("live-rig-grants-fold");

function grantsTemplate() {
  const names = readdirSync(import.meta.dir).filter((name) =>
    /^live-rig-grants\.go(\.txt)?$/.test(name)
  );
  expect(names).toHaveLength(1);
  return names[0];
}

const carryId = "20261201000000-overlay-fixture";

const grantsCore = `package core
type Rules struct{ Allow, Deny []string }
type Permissions struct{ Publish, Subscribe Rules }
func ListenerHostPermissions(machine string) Permissions { return Permissions{Publish: Rules{Allow: []string{"pinned-listener." + machine}}} }
func SessionPermissions() Permissions { return Permissions{Publish: Rules{Allow: []string{"pinned-session"}}} }
func DispatchPermissions(machine string) Permissions { return Permissions{Publish: Rules{Allow: []string{"pinned-dispatch." + machine}}} }
`;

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
