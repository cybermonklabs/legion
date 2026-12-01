import { describe, expect, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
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
 *  it printed. A case directory that holds no journal fails the test, naming it. */
function pulls(name: string): { node: string; code: number; lines: string[] } {
  const [file] = readdirSync(join(journals, name)).filter((entry) => entry.endsWith(".journal"));
  if (file === undefined) {
    throw new Error(`testdata/kind-node-pulls/${name} holds no .journal file`);
  }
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

// kind_wait_coredns, which kind_sandbox_route_stand_ins calls after CoreDNS's rollout: CI run
// 46242041031's public-name check reached a CoreDNS pod that still served the old Corefile. kubectl
// is a stand-in for a Deployment at revision 2 of two replicas whose old ReplicaSet's pod is still
// being deleted, and whose kube-dns endpoints still list that pod, for the first reads of the pods;
// each read of the pods counts itself in a file. The wait returns once the old pod is gone from
// both, and fails after its bound, naming what it read, when the old pod never goes.
const corednsScratch = temporaryDirectories("kind-sandbox-coredns");

/** kind_wait_coredns over the stand-in: the old pod leaves the pods' read after `podReads` reads
 *  and the endpoints after `endpointReads`, under a bound of `bound` seconds. */
function corednsWait(
  podReads: number,
  endpointReads: number,
  bound: number
): { code: number; out: string; reads: number } {
  const dir = corednsScratch("rig");
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const reads = join(dir, "reads");
  writeFileSync(
    join(bin, "kubectl"),
    `#!/usr/bin/env bash
read=$(cat "${reads}" 2>/dev/null || echo 0)
case "$*" in
*"get deployment coredns"*revision*spec.replicas*) echo "2 2" ;;
*"get replicaset"*) printf '1 oldhash\\n2 newhash\\n' ;;
*"get pods"*)
  read=$((read + 1)); echo "$read" >"${reads}"
  [ "$read" -gt ${podReads} ] || echo "oldhash deleting True 10.244.0.3"
  printf 'newhash running True 10.244.0.5\\nnewhash running True 10.244.0.6\\n' ;;
*"get endpointslices"*)
  [ "$read" -gt ${endpointReads} ] || echo "10.244.0.3 false"
  printf '10.244.0.5 true\\n10.244.0.6 true\\n' ;;
*) echo "the stand-in kubectl takes no $*" >&2; exit 1 ;;
esac
`
  );
  chmodSync(join(bin, "kubectl"), 0o755);
  const script = `. "$1"
note() { printf '%s\\n' "$*"; }
fail() { printf 'FAIL: %s\\n' "$*"; exit 1; }
kind_sandbox_use rig "$2"
kind_coredns_wait=$3
kind_wait_coredns
echo "the wait returned"`;
  const run = Bun.spawnSync(["bash", "-c", script, "kind-coredns", library, dir, String(bound)], {
    env: { ...process.env, PATH: `${bin}:${process.env.PATH ?? ""}` },
    stderr: "pipe",
    stdout: "pipe",
  });
  return {
    code: run.exitCode,
    out: `${run.stdout}${run.stderr}`,
    reads: Number(readFileSync(reads, "utf8").trim()),
  };
}

describe("kind_wait_coredns", () => {
  test("waits while an old pod is being deleted, and returns once it is gone", () => {
    const settled = corednsWait(2, 2, 60);
    expect({ code: settled.code, reads: settled.reads, out: settled.out }).toMatchObject({
      code: 0,
      reads: 3,
    });
    expect(settled.out).toContain(
      "every CoreDNS pod serves the new Corefile: 2 of ReplicaSet hash newhash"
    );
    expect(settled.out).toContain("the wait returned");
  }, 30_000);

  test("waits while the endpoints still list the old pod after the pod is gone", () => {
    const settled = corednsWait(1, 3, 60);
    expect({ code: settled.code, reads: settled.reads }).toMatchObject({ code: 0, reads: 4 });
  }, 30_000);

  test("an old pod that never goes fails the wait at its bound, naming what it read", () => {
    const stuck = corednsWait(999, 999, 2);
    expect(stuck.code).toBe(1);
    expect(stuck.out).toContain(
      "FAIL: CoreDNS did not settle on ReplicaSet hash newhash within 2 s"
    );
    expect(stuck.out).toContain("oldhash deleting True 10.244.0.3");
    expect(stuck.out).not.toContain("the wait returned");
  }, 30_000);
});

// kind_sandbox_cluster_state, which the teardown of a failed test calls, and
// kind_sandbox_prepared_state, which the kind job's step after the test calls for a cluster the
// test process left up (CI run 46242041031's legs, which Go's alarm ended before any teardown).
// kubectl is a stand-in that logs each call and answers for one pod of the legion namespace, with
// workspace-init and roles, whose workspace-init has a previous run; `describe pods` fails, and
// the reads after it run all the same. kind is a stand-in that lists the clusters a file names.
// Each runs as a GitHub step's bash does, under errexit and pipefail.
const stateScratch = temporaryDirectories("kind-sandbox-state");

/** A rig directory as .github/actions/kind/cluster.sh leaves it, with the stand-ins in its
 *  fetched directory and on PATH; `clusters` are what kind lists. */
function stateRig(clusters: string): { dir: string; calls: string } {
  const dir = stateScratch("rig");
  const fetched = join(dir, "fetched");
  mkdirSync(fetched);
  const calls = join(dir, "calls");
  const standIn = (name: string, body: string) => {
    writeFileSync(join(fetched, name), `#!/usr/bin/env bash\n${body}\n`);
    chmodSync(join(fetched, name), 0o755);
  };
  standIn("kind", `[ "$1 $2" != "get clusters" ] || printf '%s\\n' ${clusters}\nexit 0`);
  standIn(
    "kubectl",
    `shift 4
printf '%s\\n' "$*" >>"${calls}"
case "$*" in
  "-n legion get pods -o name") echo pod/s4a-root ;;
  "-n legion get pod/s4a-root -o jsonpath="*) echo "workspace-init roles" ;;
  "-n legion describe pods") echo "error: describe refused" >&2; exit 1 ;;
  "-n legion logs pod/s4a-root -c workspace-init --tail=200 --previous") echo "fatal: transport 'http' not allowed" ;;
  *"--previous") exit 1 ;;
  *) echo "answer to: $*" ;;
esac`
  );
  writeFileSync(join(dir, "name"), "legion-rig-setup\n");
  writeFileSync(join(dir, "kubeconfig"), "stand-in\n");
  return { dir, calls };
}

/** `script` after the library is sourced, as a step runs it: its exit status and output. */
function stateStep(script: string, args: string[], path: string): { code: number; out: string } {
  const step = `set -euo pipefail
note() { printf '%s\\n' "$*"; }
fail() { printf 'FAIL: %s\\n' "$*"; exit 1; }
. "$1"
shift
${script}`;
  const run = Bun.spawnSync(["bash", "-c", step, "kind-rig", library, ...args], {
    env: { ...process.env, PATH: `${path}:${process.env.PATH ?? ""}` },
    stderr: "pipe",
    stdout: "pipe",
  });
  return { code: run.exitCode, out: `${run.stdout}${run.stderr}` };
}

describe("kind_sandbox_cluster_state and kind_sandbox_prepared_state", () => {
  test("the state holds every read the evidence needs, each container's log, init containers included, and a failed read's error", () => {
    const { dir, calls } = stateRig("legion-rig-setup");
    const evidence = join(dir, "evidence");
    const run = stateStep(
      'kind_sandbox_use legion-rig-setup "$1"; kind_sandbox_cluster_state "$2"',
      [dir, evidence],
      join(dir, "fetched")
    );
    expect({ code: run.code, out: run.out }).toMatchObject({ code: 0 });
    const asked = readFileSync(calls, "utf8").split("\n");
    for (const read of [
      "get pods -A -o wide",
      "-n legion describe pods",
      "-n legion logs pod/s4a-root -c workspace-init --tail=200",
      "-n legion logs pod/s4a-root -c roles --tail=200",
      "-n legion logs pod/s4a-root -c workspace-init --tail=200 --previous",
      "get events -A --sort-by=.lastTimestamp",
      "-n kube-system get configmap coredns -o yaml",
      "-n kube-system get pods -l k8s-app=kube-dns -o wide",
      "-n fake-github get services,endpointslices -o yaml",
      "-n tls-sites get services,endpointslices -o yaml",
      "-n agent-sandbox-system logs deployment/agent-sandbox-controller --all-containers --tail=2000",
    ]) {
      expect(asked).toContain(read);
    }
    const state = readFileSync(join(evidence, "cluster-state.txt"), "utf8");
    expect(state).toContain("error: describe refused");
    expect(state).toContain(
      "== legion/s4a-root workspace-init: the last 200 lines of its previous run's log\nfatal: transport 'http' not allowed"
    );
    expect(state).not.toContain(
      "== legion/s4a-root roles: the last 200 lines of its previous run's log"
    );
    expect(readFileSync(join(evidence, "agent-sandbox-controller.log"), "utf8")).toContain(
      "answer to: -n agent-sandbox-system logs deployment/agent-sandbox-controller"
    );
  });

  test("the step keeps the state of a cluster the test process left up, and says so of one the teardown deleted or a set-up that named none", () => {
    const up = stateRig("legion-rig-setup");
    const left = stateStep(
      'kind_sandbox_prepared_state "$1" "$1/evidence"',
      [up.dir],
      join(up.dir, "fetched")
    );
    expect({ code: left.code, out: left.out }).toMatchObject({ code: 0 });
    expect(left.out).toContain("the cluster legion-rig-setup outlived the test process");
    expect(existsSync(join(up.dir, "evidence", "cluster-state.txt"))).toBe(true);

    const deleted = stateRig("another-cluster");
    const gone = stateStep(
      'kind_sandbox_prepared_state "$1" "$1/evidence"',
      [deleted.dir],
      join(deleted.dir, "fetched")
    );
    expect({ code: gone.code, out: gone.out }).toMatchObject({ code: 0 });
    expect(gone.out).toContain("the cluster legion-rig-setup is gone");
    expect(existsSync(join(deleted.dir, "evidence"))).toBe(false);

    const empty = stateScratch("unnamed");
    const none = stateStep('kind_sandbox_prepared_state "$1" "$1/evidence"', [empty], empty);
    expect({ code: none.code, out: none.out }).toMatchObject({ code: 0 });
    expect(none.out).toContain("no cluster's state to keep");
  });
});
