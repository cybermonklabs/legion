import { expect } from "bun:test";
import { createHash } from "node:crypto";
import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions, shellQuote } from "./script-functions";

export const repository = join(import.meta.dir, "..", "..", "..");
export const oldDaemon = "github.com/sjawhar/legion/daemon";
export const rootModule = "github.com/cybermonklabs/legion";

export type Layout = "old" | "root";
export type Run = { code: number; stdout: string; stderr: string };

export function functionDefinitions(path: string) {
  const definition = scriptFunctions(path);
  const names = new Set(
    [...readFileSync(path, "utf8").matchAll(/^([A-Za-z_][A-Za-z0-9_]*)\(\) \{/gm)].map(
      (found) => found[1]
    )
  );
  return `. ${shellQuote(join(import.meta.dir, "target-go.sh"))}\n${[...names].map(definition).join("\n")}`;
}

export function write(root: string, path: string, body: string) {
  const target = join(root, path);
  mkdirSync(dirname(target), { recursive: true });
  writeFileSync(target, body);
}

export function copy(root: string, path: string) {
  const target = join(root, path);
  mkdirSync(dirname(target), { recursive: true });
  copyFileSync(join(repository, path), target);
}

export function success(result: Run) {
  expect(result, result.stdout + result.stderr).toMatchObject({ code: 0 });
  return result.stdout.trim();
}

export function sha256(bytes: string | Buffer) {
  return createHash("sha256").update(bytes).digest("hex");
}

export function moduleReaderGoEnv() {
  return {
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
  };
}

export function moduleReaderHarness(prefix: string) {
  const scratch = temporaryDirectories(prefix);
  const parserScratch = temporaryDirectory(`${prefix}-parser`);

  function run(argv: string[], cwd: string, extra: Record<string, string> = {}): Run {
    const result = Bun.spawnSync(argv, {
      cwd,
      env: {
        ...moduleReaderGoEnv(),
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

  function shell(body: string, extra: Record<string, string> = {}) {
    return run(["bash", "-euo", "pipefail", "-c", body], repository, extra);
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
    const output = success(
      run(
        [
          "go",
          "-C",
          join(root, "packages/daemon"),
          "test",
          "-v",
          `-tags=${tags}`,
          "./internal/daemon",
          `-run=^${name}$`,
          "-count=1",
        ],
        repository
      )
    );
    const passed = output.split("\n").find((line) => line.startsWith(`--- PASS: ${name} (`));
    if (!passed) throw new Error(`Missing PASS for Go test ${name}.\n${output}`);
    return passed;
  }

  return { scratch, parserScratch, run, shell, git, commitAll, commit, daemonTree, goTest };
}
