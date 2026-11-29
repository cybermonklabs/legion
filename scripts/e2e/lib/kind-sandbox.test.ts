import { describe, expect, test } from "bun:test";
import { chmodSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

// lib/kind-sandbox.sh's kind_node_pulls, the list of images a kind node pulled that
// kind_sandbox_teardown reads from each node's containerd journal and holds to
// ghcr.io/cybermonklabs/legion/ci by digest (CHECK kind-node-pulls): the worker image under test is
// imported onto the node, never pulled, so a pull from any other place, the rig's former registry
// included, fails. Each case is a journal of testdata/kind-node-pulls, whose README says which run
// each was captured from and how.
const library = join(import.meta.dir, "kind-sandbox.sh");
const journals = join(import.meta.dir, "testdata", "kind-node-pulls");

/** The reader as the teardown calls it: sourced, with the note every caller defines, over one
 *  node's journal ($2). */
const reader = `. "$1"
note() { printf '%s\\n' "$*"; }
kind_node_pulls "$2"
`;

/** The reader over the one journal of a case: the node its file names, its exit status and what
 *  it printed. */
function pulls(name: string): { node: string; code: number; lines: string[] } {
  const [file] = readdirSync(join(journals, name)).filter((entry) => entry.endsWith(".journal"));
  const node = file.replace(/^containerd-/, "").replace(/\.journal$/, "");
  const run = Bun.spawnSync(
    ["bash", "-c", reader, "kind-node-pulls", library, join(journals, name, file)],
    { stderr: "pipe", stdout: "pipe" }
  );
  return { node, code: run.exitCode, lines: `${run.stdout}${run.stderr}`.trim().split("\n") };
}

describe("kind_node_pulls", () => {
  test("pulls of ghcr.io/cybermonklabs/legion/ci by digest pass", () => {
    const { node, code, lines } = pulls("pinned");
    expect(lines).toEqual([
      `the node ${node} pulled ghcr.io/cybermonklabs/legion/ci@sha256:8c8f5814c16bd68631af0496a5fa4eb9bedce4d032de88b956130a041d9f438e`,
      `the node ${node} pulled ghcr.io/cybermonklabs/legion/ci@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec`,
      `the node ${node} pulled ghcr.io/cybermonklabs/legion/ci@sha256:c825f3d5e28bde099bd7a3daace28772d412c9157ad47fa752a9ad0baafc118d`,
      "CHECK kind-node-pulls: PASS: each of the 3 images the nodes pulled is ghcr.io/cybermonklabs/legion/ci by digest",
    ]);
    expect(code).toBe(0);
  });

  test("a pull of a registry on the node's loopback fails, naming it, as a registry of the rig's would", () => {
    const { node, code, lines } = pulls("loopback-registry");
    expect(lines).toEqual([
      `the node ${node} pulled ghcr.io/cybermonklabs/legion/ci@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec`,
      `the node ${node} pulled localhost:5000/legion-worker@sha256:${"1".repeat(64)}, which is not ghcr.io/cybermonklabs/legion/ci by digest`,
      "CHECK kind-node-pulls: FAIL: a node pulled an image from outside ghcr.io/cybermonklabs/legion/ci by digest, each line above",
    ]);
    expect(code).toBe(3);
  });

  test("a pull of another registry that containerd refused is no pull", () => {
    const { node, code, lines } = pulls("refused-pull");
    expect(lines).toEqual([
      `the node ${node} pulled ghcr.io/cybermonklabs/legion/ci@sha256:8c8f5814c16bd68631af0496a5fa4eb9bedce4d032de88b956130a041d9f438e`,
      "CHECK kind-node-pulls: PASS: each of the 1 images the nodes pulled is ghcr.io/cybermonklabs/legion/ci by digest",
    ]);
    expect(code).toBe(0);
  });

  test("a pull of ghcr.io in another repository fails, naming it", () => {
    const { node, code, lines } = pulls("outside-repository");
    expect(lines).toContain(
      `the node ${node} pulled ghcr.io/containerd/busybox:1.36, which is not ghcr.io/cybermonklabs/legion/ci by digest`
    );
    expect(lines.at(-1)).toStartWith(
      "CHECK kind-node-pulls: FAIL: a node pulled an image from outside"
    );
    expect(code).toBe(3);
  });

  test("a journal with no PullImage line fails rather than passes", () => {
    const { code, lines } = pulls("no-pull");
    expect(lines).toHaveLength(1);
    expect(lines[0]).toStartWith("CHECK kind-node-pulls: FAIL: no containerd journal of the nodes");
    expect(code).toBe(4);
  });
});

// kind_sandbox_teardown over a cluster whose node left no journal to read, as a rig that failed
// before its first pull leaves it: kind, kubectl and docker are stand-ins that list the cluster,
// no node, and do nothing else. A test that failed already (STATUS 1) gets no second failure from
// the empty journal list; a test that passed (STATUS 0), the control, fails on it with status 3.
const scratch = temporaryDirectories("kind-sandbox-teardown");

/** The teardown as the rig calls it, after kind_sandbox_use, over the stand-ins: its exit status
 *  and what it printed. */
function teardown(status: number): { code: number; out: string } {
  const dir = scratch("rig");
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const standIn = (name: string, body: string) => {
    writeFileSync(join(bin, name), `#!/usr/bin/env bash\n${body}\n`);
    chmodSync(join(bin, name), 0o755);
  };
  standIn("kind", '[ "$1 $2" != "get clusters" ] || echo rig\nexit 0');
  standIn("kubectl", "exit 1");
  standIn("docker", "exit 0");
  const script = `. "$1"
note() { printf '%s\\n' "$*"; }
fail() { printf 'FAIL: %s\\n' "$*"; exit 1; }
kind_sandbox_use rig "$2"
kind_sandbox_teardown "$3" "$2/evidence"`;
  const run = Bun.spawnSync(["bash", "-c", script, "kind-rig", library, dir, String(status)], {
    env: {
      ...process.env,
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      LEGION_E2E_KIND: join(bin, "kind"),
    },
    stderr: "pipe",
    stdout: "pipe",
  });
  return { code: run.exitCode, out: `${run.stdout}${run.stderr}` };
}

describe("kind_sandbox_teardown", () => {
  test("a journal with no pull is no second failure of a test that failed already, and fails a test that passed", () => {
    const failed = teardown(1);
    expect({ code: failed.code, out: failed.out }).toMatchObject({ code: 0 });
    expect(failed.out).toContain("CHECK kind-node-pulls: FAIL: no containerd journal of the nodes");
    expect(failed.out).toContain(
      "the test failed already (status 1), so a journal with no pull is no second failure"
    );
    const passed = teardown(0);
    expect({ code: passed.code, out: passed.out }).toMatchObject({ code: 3 });
    expect(passed.out).not.toContain("no second failure");
  });
});

// kind_retry, through which each network read of the kind job's set-up runs (kind's and gVisor's
// releases, the node image, `go mod download`). The step is bash under errexit and pipefail, as a
// GitHub `run:` step's shell is, and the read is a stand-in command that fails its first tries
// with status 7, counting each try in a file; the pause is set to 0 s. A read that fails once and
// then passes leaves the step passing, one that fails on every try fails the step after the
// library's three tries with the last try's status, and a copy of the library that tries once,
// the control, fails the step on the read that fails once.
const retryScratch = temporaryDirectories("kind-sandbox-retry");

/** A step that sources `lib` and runs, through kind_retry, a read that fails its first `failures`
 *  tries: its exit status, what it printed, and how many tries ran. */
function retried(lib: string, failures: number): { code: number; out: string; tries: number } {
  const dir = retryScratch("read");
  const tries = join(dir, "tries");
  const read = join(dir, "read");
  writeFileSync(
    read,
    `#!/usr/bin/env bash
try=$(( $(cat "$1" 2>/dev/null || echo 0) + 1 ))
echo "$try" >"$1"
if [ "$try" -le ${failures} ]; then echo "the read was refused on try $try" >&2; exit 7; fi
echo "the read passed on try $try"
`
  );
  chmodSync(read, 0o755);
  const step = `set -eo pipefail
note() { printf '   %s\\n' "$*"; }
. "$1"
kind_retry_pause=0
kind_retry "$2" "$3"
echo "the step went on"`;
  const run = Bun.spawnSync(["bash", "-c", step, "kind-retry", lib, read, tries], {
    stderr: "pipe",
    stdout: "pipe",
  });
  return {
    code: run.exitCode,
    out: `${run.stdout}${run.stderr}`,
    tries: Number(readFileSync(tries, "utf8").trim()),
  };
}

describe("kind_retry", () => {
  test("a read that fails once and then passes leaves the step passing", () => {
    const once = retried(library, 1);
    expect({ code: once.code, tries: once.tries, out: once.out }).toMatchObject({
      code: 0,
      tries: 2,
    });
    expect(once.out).toContain("try 1 of 3 failed (status 7), the next in 0 s:");
    expect(once.out).toContain("the read passed on try 2");
    expect(once.out).toContain("the step went on");
  });

  test("a read that fails on every try fails the step after three tries, with its status", () => {
    const always = retried(library, 99);
    expect({ code: always.code, tries: always.tries, out: always.out }).toMatchObject({
      code: 7,
      tries: 3,
    });
    expect(always.out).toContain("try 1 of 3 failed (status 7), the next in 0 s:");
    expect(always.out).toContain("try 2 of 3 failed (status 7), the next in 0 s:");
    expect(always.out).toContain("try 3 of 3 failed (status 7), the last one:");
    expect(always.out).not.toContain("the step went on");
  });

  test("the control: a copy of the library that tries once fails the step on a read that fails once", () => {
    const text = readFileSync(library, "utf8");
    expect(text).toContain("\nkind_retry_tries=3\n");
    const copy = join(retryScratch("once"), "kind-sandbox.sh");
    writeFileSync(copy, text.replace("\nkind_retry_tries=3\n", "\nkind_retry_tries=1\n"));
    const once = retried(copy, 1);
    expect({ code: once.code, tries: once.tries, out: once.out }).toMatchObject({
      code: 7,
      tries: 1,
    });
    expect(once.out).toContain("try 1 of 1 failed (status 7), the last one:");
    expect(once.out).not.toContain("the step went on");
  });
});
