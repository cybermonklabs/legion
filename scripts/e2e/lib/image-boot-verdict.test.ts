import { describe, expect, test } from "bun:test";
import { fileURLToPath } from "node:url";
import { runJq } from "./run-jq.ts";

// The verdict of one run of test-daemon-image-boot.sh: the observations the script and its driver
// wrote, judged stage by stage, and held to the case's expectation. A run passes the gate only
// when every stage was observed and held; a missing observation is a failure, never a pass.

const program = fileURLToPath(new URL("./image-boot-verdict.jq", import.meta.url));

interface Verdict {
  verdict: "pass" | "fail";
  stage: string | null;
  bootStage: string | null;
  reasons: string[];
  expected: string;
  held: boolean;
}

const digest = `sha256:${"c".repeat(64)}`;

// A run that held every stage: the image by digest, one process, Ready, the operator route
// refusing a stranger and answering the operator, six seeded held catch-ups each read by the
// restore and placed, and the controller's start task confirmed and retired.
function healthy(): Record<string, unknown> {
  return {
    case: "released-image-serves-and-retires-task",
    expect: "pass",
    image: {
      ref: `ghcr.io/example/legion-worker@${digest}`,
      digest,
      repoDigests: [`ghcr.io/example/legion-worker@${digest}`],
      imageId: `sha256:${"a".repeat(64)}`,
      containerImageId: `sha256:${"a".repeat(64)}`,
      revision: "0".repeat(40),
      seedRevision: "0".repeat(40),
      platform: "linux/amd64",
    },
    process: { starts: 1, restartCount: 0, running: true, exitCode: null, exitError: "" },
    seed: { heldRows: 6, issues: 6, project: "BOOTX" },
    obstruction: { kind: "none", installed: false, evidence: 0, blockedQuery: "" },
    ready: {
      readyz: 200,
      operatorAuthorized: 200,
      operatorStranger: 403,
      stateStatus: 200,
      project: "BOOTX",
      schemaVersion: 80,
    },
    restoration: {
      gateInstalled: false,
      gateReads: 0,
      placed: 4,
      released: 2,
      stillHeldUnplaced: 0,
    },
    task: {
      claim: "bootx-controller",
      deliveryId: "d-1",
      agentDeliveryId: "d-1",
      delivered: true,
      confirmed: true,
      retired: true,
      claimState: "idle",
    },
    fixture: { unexpectedRequests: [], driverExit: 0 },
  };
}

function judge(observations: Record<string, unknown>): Verdict {
  return JSON.parse(runJq(["-c", "-f", program], JSON.stringify(observations))) as Verdict;
}

function withPath(base: Record<string, unknown>, path: string[], value: unknown) {
  const copy = structuredClone(base) as Record<string, unknown>;
  let node = copy;
  for (const key of path.slice(0, -1)) node = node[key] as Record<string, unknown>;
  node[path[path.length - 1] as string] = value;
  return copy;
}

describe("image boot verdict", () => {
  test("a run that held every stage passes and holds a pass expectation", () => {
    const verdict = judge(healthy());
    expect(verdict).toMatchObject({ verdict: "pass", stage: null, held: true });
  });

  test("a running image that is not the digest asked for fails identity first", () => {
    const verdict = judge(
      withPath(healthy(), ["image", "containerImageId"], `sha256:${"b".repeat(64)}`)
    );
    expect(verdict).toMatchObject({ verdict: "fail", stage: "identity", held: false });
  });

  test("a tag reference fails identity: only a digest names the subject", () => {
    const verdict = judge(
      withPath(healthy(), ["image", "ref"], "ghcr.io/example/legion-worker:v1")
    );
    expect(verdict).toMatchObject({ verdict: "fail", stage: "identity" });
  });

  test("a seed built from another revision than the image's own fails identity", () => {
    const verdict = judge(withPath(healthy(), ["image", "seedRevision"], "1".repeat(40)));
    expect(verdict).toMatchObject({ verdict: "fail", stage: "identity", held: false });
    expect(verdict.reasons.join(" ")).toContain("seed");
  });

  test("a run that names no seed revision fails identity", () => {
    const run = healthy();
    delete (run.image as Record<string, unknown>).seedRevision;
    expect(judge(run)).toMatchObject({ verdict: "fail", stage: "identity" });
  });

  test("a second process start fails even when the second process served", () => {
    const verdict = judge(withPath(healthy(), ["process", "starts"], 2));
    expect(verdict).toMatchObject({ verdict: "fail", stage: "first-attempt" });
  });

  test("a restart the container runtime made fails the first attempt", () => {
    const verdict = judge(withPath(healthy(), ["process", "restartCount"], 1));
    expect(verdict).toMatchObject({ verdict: "fail", stage: "first-attempt" });
  });

  test("a first process that exited before Ready fails boot and names the held read", () => {
    let run = withPath(healthy(), ["ready", "readyz"], null);
    run = withPath(run, ["process", "running"], false);
    run = withPath(run, ["process", "exitCode"], 1);
    run = withPath(
      run,
      ["process", "exitError"],
      "legion start: read held catch-ups: context deadline exceeded"
    );
    const verdict = judge(run);
    expect(verdict).toMatchObject({ verdict: "fail", stage: "boot", bootStage: "held-restore" });
  });

  test("an inner waiting-notice error identifies the held restore only with the fixture lock evidence", () => {
    const run = healthy();
    run.expect = "fail:boot:held-restore";
    run.process = {
      starts: 1,
      restartCount: 0,
      running: false,
      exitCode: 1,
      exitError: "legion start: list waiting notices: timeout: context deadline exceeded",
    };
    run.ready = { readyz: 0 };
    run.obstruction = {
      kind: "held-read-lock",
      installed: true,
      evidence: 1,
      blockedOnAdvisory: true,
      blockedWaitEvent: "",
      blockedQuery:
        "select id from outbox where kind = $1 and next_at > $2 and split_part(issue, '-', 1) = $3 order by id",
    };
    expect(judge(run)).toMatchObject({
      verdict: "fail",
      stage: "boot",
      bootStage: "held-restore",
      held: true,
    });
    expect(judge(withPath(run, ["obstruction", "blockedOnAdvisory"], false))).toMatchObject({
      verdict: "fail",
      stage: "boot",
      bootStage: "other",
      held: false,
    });
  });

  test("the old boot-list mirror timeout is admission only when the insert obstruction fired", () => {
    const run = healthy();
    run.expect = "fail:boot:admission";
    run.process = {
      starts: 1,
      restartCount: 0,
      running: false,
      exitCode: 1,
      exitError:
        "legion start: reconcile admission: mirror the boot listing of IB254389-900: put the Dispatch copy of IB254389-900: timeout: context deadline exceeded",
    };
    run.ready = { readyz: 0 };
    run.obstruction = { kind: "admission-insert-delay", installed: true, evidence: 1 };
    expect(judge(run)).toMatchObject({
      verdict: "fail",
      stage: "boot",
      bootStage: "admission",
      held: true,
    });
    expect(judge(withPath(run, ["obstruction", "evidence"], 0))).toMatchObject({
      verdict: "fail",
      stage: "boot",
      bootStage: "other",
      held: false,
    });
  });

  test("an admission reconcile past its bound is named as the admission stage", () => {
    let run = withPath(healthy(), ["ready", "readyz"], null);
    run = withPath(run, ["process", "exitCode"], 1);
    run = withPath(
      run,
      ["process", "exitError"],
      "legion start: list Dispatch issues for admission: reconcile: context deadline exceeded"
    );
    const verdict = judge(run);
    expect(verdict).toMatchObject({ verdict: "fail", stage: "boot", bootStage: "admission" });
  });

  test("a /readyz that never answered 200 fails boot even while the process runs", () => {
    const verdict = judge(withPath(healthy(), ["ready", "readyz"], 503));
    expect(verdict).toMatchObject({ verdict: "fail", stage: "boot" });
  });

  test("an operator route that answers a stranger fails auth", () => {
    const verdict = judge(withPath(healthy(), ["ready", "operatorStranger"], 200));
    expect(verdict).toMatchObject({ verdict: "fail", stage: "auth" });
  });

  test("Ready does not compensate for an unreadable authenticated state response", () => {
    for (const [field, value] of [
      ["stateStatus", 503],
      ["project", "OTHER"],
      ["schemaVersion", null],
    ] as const) {
      expect(judge(withPath(healthy(), ["ready", field], value))).toMatchObject({
        verdict: "fail",
        stage: "auth",
        held: false,
      });
    }
  });

  test("the verdict reports state and restoration read errors at their own stages", () => {
    const state = judge(withPath(healthy(), ["ready", "stateReadError"], "unexpected EOF"));
    expect(state).toMatchObject({ verdict: "fail", stage: "auth", held: false });
    expect(state.reasons).toContain("auth: read authenticated state: unexpected EOF");
    const rows = judge(withPath(healthy(), ["restoration", "readError"], "outbox query timed out"));
    expect(rows).toMatchObject({ verdict: "fail", stage: "restoration", held: false });
    expect(rows.reasons).toContain("restoration: outbox query timed out");
  });

  test("an empty seeded store fails restoration: nothing was there to restore", () => {
    let run = withPath(healthy(), ["seed", "heldRows"], 0);
    run = withPath(run, ["restoration", "placed"], 0);
    run = withPath(run, ["restoration", "released"], 0);
    const verdict = judge(run);
    expect(verdict).toMatchObject({ verdict: "fail", stage: "restoration" });
  });

  test("held rows no restore placed or released fail restoration", () => {
    let run = withPath(healthy(), ["restoration", "placed"], 0);
    run = withPath(run, ["restoration", "released"], 0);
    run = withPath(run, ["restoration", "stillHeldUnplaced"], 6);
    const verdict = judge(run);
    expect(verdict).toMatchObject({ verdict: "fail", stage: "restoration" });
  });

  test("partial restoration cannot count as observing every seeded row", () => {
    expect(judge(withPath(healthy(), ["restoration", "placed"], 3))).toMatchObject({
      verdict: "fail",
      stage: "restoration",
      held: false,
    });
  });

  test("an installed read gate that saw fewer held rows than were seeded fails restoration", () => {
    let run = withPath(healthy(), ["restoration", "gateInstalled"], true);
    run = withPath(run, ["restoration", "gateReads"], 0);
    const verdict = judge(run);
    expect(verdict).toMatchObject({ verdict: "fail", stage: "restoration" });
  });

  test("a task acknowledged but never confirmed fails the task stage", () => {
    let run = withPath(healthy(), ["task", "confirmed"], false);
    run = withPath(run, ["task", "retired"], false);
    run = withPath(run, ["task", "claimState"], "ready");
    const verdict = judge(run);
    expect(verdict).toMatchObject({ verdict: "fail", stage: "task" });
  });

  test("a retired delivery the scripted agent never saw fails the task stage", () => {
    const verdict = judge(withPath(healthy(), ["task", "agentDeliveryId"], "d-other"));
    expect(verdict).toMatchObject({ verdict: "fail", stage: "task" });
  });

  test("an unexpected outbound request fails the fixture stage", () => {
    const verdict = judge(
      withPath(
        healthy(),
        ["fixture", "unexpectedRequests"],
        [{ host: "api.github.com", method: "GET", path: "/x" }]
      )
    );
    expect(verdict).toMatchObject({ verdict: "fail", stage: "fixture" });
  });

  test("a missing observation fails and names what was not observed", () => {
    const run = healthy();
    delete run.task;
    const verdict = judge(run);
    expect(verdict.verdict).toBe("fail");
    expect(verdict.stage).toBe("task");
    expect(verdict.reasons.join(" ")).toContain("not observed");
  });

  test("an expected held-read failure holds only with DB-side evidence of the blocked read", () => {
    let run = withPath(healthy(), ["expect"], "fail:boot:held-restore");
    run = withPath(run, ["ready", "readyz"], null);
    run = withPath(run, ["process", "running"], false);
    run = withPath(run, ["process", "exitCode"], 1);
    run = withPath(
      run,
      ["process", "exitError"],
      "legion start: read held catch-ups: context deadline exceeded"
    );
    run = withPath(run, ["obstruction"], {
      kind: "held-read-lock",
      installed: true,
      evidence: 0,
      blockedQuery: "",
    });
    expect(judge(run)).toMatchObject({ verdict: "fail", bootStage: "held-restore", held: false });
    run = withPath(run, ["obstruction", "evidence"], 1);
    run = withPath(
      run,
      ["obstruction", "blockedQuery"],
      "select id from outbox where kind = $1 and next_at > $2 and split_part(issue, '-', 1) = $3"
    );
    expect(judge(run)).toMatchObject({ verdict: "fail", bootStage: "held-restore", held: false });
    run = withPath(run, ["obstruction", "blockedOnAdvisory"], true);
    expect(judge(run)).toMatchObject({ verdict: "fail", bootStage: "held-restore", held: true });
  });

  test("an expected held-read failure does not hold when the first process failed elsewhere", () => {
    let run = withPath(healthy(), ["expect"], "fail:boot:held-restore");
    run = withPath(run, ["ready", "readyz"], null);
    run = withPath(run, ["process", "exitCode"], 1);
    run = withPath(
      run,
      ["process", "exitError"],
      "legion start: connect Envoy NATS: no servers available"
    );
    run = withPath(run, ["obstruction"], {
      kind: "held-read-lock",
      installed: true,
      evidence: 1,
      blockedQuery: "q",
    });
    expect(judge(run)).toMatchObject({ verdict: "fail", bootStage: "other", held: false });
  });

  test("an expected failure hidden by a restart does not hold", () => {
    let run = withPath(healthy(), ["expect"], "fail:boot:held-restore");
    run = withPath(run, ["process", "restartCount"], 2);
    run = withPath(run, ["obstruction"], {
      kind: "held-read-lock",
      installed: true,
      evidence: 1,
      blockedQuery: "q",
    });
    expect(judge(run)).toMatchObject({ verdict: "fail", stage: "first-attempt", held: false });
  });

  test("an expected admission failure holds only with the delayed insert observed", () => {
    let run = withPath(healthy(), ["expect"], "fail:boot:admission");
    run = withPath(run, ["ready", "readyz"], null);
    run = withPath(run, ["process", "exitCode"], 1);
    run = withPath(
      run,
      ["process", "exitError"],
      "legion start: list Dispatch issues for admission: context deadline exceeded"
    );
    run = withPath(run, ["obstruction"], {
      kind: "admission-insert-delay",
      installed: true,
      evidence: 0,
      blockedQuery: "",
    });
    expect(judge(run)).toMatchObject({ bootStage: "admission", held: false });
    run = withPath(run, ["obstruction", "evidence"], 1);
    expect(judge(run)).toMatchObject({ bootStage: "admission", held: true });
  });

  test("an expected admission failure does not hold when the image served", () => {
    let run = withPath(healthy(), ["expect"], "fail:boot:admission");
    run = withPath(run, ["obstruction"], {
      kind: "admission-insert-delay",
      installed: true,
      evidence: 1,
      blockedQuery: "",
    });
    expect(judge(run)).toMatchObject({ verdict: "pass", held: false });
  });

  test("the empty-store control holds when restoration is the stage that failed", () => {
    let run = withPath(healthy(), ["expect"], "fail:restoration");
    run = withPath(run, ["seed", "heldRows"], 0);
    run = withPath(run, ["restoration", "placed"], 0);
    run = withPath(run, ["restoration", "released"], 0);
    expect(judge(run)).toMatchObject({ verdict: "fail", stage: "restoration", held: true });
  });

  test("the withheld-confirmation control holds only when Ready and restoration held first", () => {
    let run = withPath(healthy(), ["expect"], "fail:task");
    run = withPath(run, ["task", "confirmed"], false);
    run = withPath(run, ["task", "retired"], false);
    expect(judge(run)).toMatchObject({ stage: "task", held: true });
    for (const [field, value] of [
      ["delivered", false],
      ["agentDeliveryId", "d-other"],
    ] as const) {
      expect(judge(withPath(run, ["task", field], value))).toMatchObject({
        stage: "task",
        held: false,
      });
    }
    expect(judge(withPath(run, ["fixture", "driverExit"], 1))).toMatchObject({
      stage: "task",
      held: false,
    });
    run = withPath(run, ["ready", "readyz"], 503);
    expect(judge(run)).toMatchObject({ stage: "boot", held: false });
  });
});
