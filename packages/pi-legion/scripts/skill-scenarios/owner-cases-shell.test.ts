import { describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, realpathSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { spawnWithinAsync } from "@legion/test-fixtures/row-clock";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import type { LaunchRole } from "./deployment-roles";
import { dispatchReplayStandIn } from "./dispatch-replay";
import { LABEL_FEATURES_FIXTURE } from "./owner-cases-fixture";
import {
  bundleFor,
  bundleOf,
  CATCH_UP,
  guardedScenario,
  REPLAY_SESSION,
  root,
  scenarios,
  useOwnerCaseRig,
} from "./owner-cases-rig-fixtures";
import { StagedCase } from "./rebuild-case";
import { OWNER_CASES } from "./run-names";
import { sha256 } from "./scored-run-fixtures";
import { OwnerCasesLaunchRequest } from "./scored-runs-contracts";
import { rowWithLimit, SCRIPT_RUN } from "./test-limit";

const { bash, fresh, git, repository } = useOwnerCaseRig();
/** The definitions of NAMES from rig.sh and owner-cases.sh, one after another. */
const fn = scriptFunctions(path.join(scenarios, "rig.sh"), path.join(scenarios, "owner-cases.sh"));
const defs = (...names: string[]) => names.map(fn).join("\n");

describe("label-tree", () => {
  /** `rig.sh label-tree NAME COMMIT MANIFEST [FILES]` of the repository ROOT, with the rig's own
   * files directory RIG_FILES, under the work directory WORK. */
  const labelTree = (repo: string, rigFiles: string, work: string, args: string[]) =>
    bash(
      `${defs("fail", "label_dir", "cmd_label_tree", "label_tree_apply", "label_tree_text")}\nroot=$1 here=$2 rig_files=$3 work=$4 maps=$4/maps\nshift 4\ncmd_label_tree "$@"`,
      [repo, scenarios, rigFiles, work, ...args]
    );
  /** A label checkout's skill-scenarios directory, holding the text controls/drops/drop.txt
   * ("drop me\n") and the manifest controls/NAME of the one line LINE; it and the manifest's path. */
  function labelFiles(name: string, line: string): { files: string; manifest: string } {
    const files = fresh("label-files");
    mkdirSync(path.join(files, "controls/drops"), { recursive: true });
    writeFileSync(path.join(files, "controls/drops/drop.txt"), "drop me\n");
    const manifest = path.join(files, `controls/${name}`);
    writeFileSync(manifest, line);
    return { files, manifest };
  }

  // Catches: an arm's manifest whose drop texts are read from the rig's own directory, where the
  // label checkout's texts are not, and a head label that needs a manifest of its own.
  test("label-tree takes its manifest's files from the directory it is given, and `-` makes the commit's tree as it is", () => {
    const repo = repository({ "b.md": "keep\ndrop me\nkeep too\n", "a.txt": "a\n" });
    const { files, manifest } = labelFiles(
      "owner-cases-E.txt",
      "drop b.md controls/drops/drop.txt\n"
    );
    const rigFiles = fresh("rig-files");

    const work = fresh("work");
    const made = labelTree(repo.dir, rigFiles, work, ["ctl-e", repo.commit, manifest, files]);
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
    const record = [
      `commit ${repo.commit}`,
      `manifest ${sha256(manifest)}`,
      `manifest-file controls/drops/drop.txt ${sha256(path.join(files, "controls/drops/drop.txt"))}`,
      "",
    ].join("\n");
    expect(made.stdout).toBe(record);
    expect(readFileSync(path.join(work, "label-trees/ctl-e/tree/b.md"), "utf8")).toBe(
      "keep\nkeep too\n"
    );

    // The control: the same manifest with its files named from the rig's own directory.
    const rigOnly = labelTree(repo.dir, rigFiles, fresh("work"), ["ctl-e", repo.commit, manifest]);
    expect(rigOnly.code).toBe(1);
    expect(rigOnly.stderr).toContain("does not apply");

    const headWork = fresh("work");
    const head = labelTree(repo.dir, rigFiles, headWork, ["head", repo.commit, "-"]);
    expect({ code: head.code, stderr: head.stderr, stdout: head.stdout }).toEqual({
      code: 0,
      stderr: "",
      stdout: `commit ${repo.commit}\nmanifest none\n`,
    });
    const dir = path.join(headWork, "label-trees/head");
    expect(readFileSync(path.join(dir, "tree/b.md"), "utf8")).toBe("keep\ndrop me\nkeep too\n");
    expect(readFileSync(path.join(dir, "diff.numstat"), "utf8")).toBe("");
    expect(existsSync(path.join(dir, "manifest"))).toBe(false);
  });

  // Catches: a drop or replace whose target file the commit does not hold, refused with the last
  // line of the reader's stack trace (`Bun v1.4.4 (Linux x64)`) as its reason, so the refusal
  // never names the file that is missing.
  test("a manifest line whose target file the commit does not hold refuses the tree, naming that file", () => {
    const repo = repository({ "b.md": "keep\ndrop me\n" });
    const { files, manifest } = labelFiles(
      "forward-gone.txt",
      "drop gone/b.md controls/drops/drop.txt\n"
    );

    const work = fresh("work");
    const refused = labelTree(repo.dir, files, work, ["ctl-gone", repo.commit, manifest, files]);
    expect(refused.code).toBe(1);
    expect(refused.stderr).toContain(
      `line 1 of ${manifest} (drop gone/b.md controls/drops/drop.txt) does not apply: the label tree holds no file gone/b.md`
    );
    expect(existsSync(path.join(work, "label-trees/ctl-gone"))).toBe(false);

    // A replace line meets the same refusal.
    writeFileSync(manifest, "replace gone/b.md controls/drops/drop.txt controls/drops/drop.txt\n");
    const replaced = labelTree(repo.dir, files, fresh("work"), [
      "ctl-gone",
      repo.commit,
      manifest,
      files,
    ]);
    expect(replaced.code).toBe(1);
    expect(replaced.stderr).toContain("does not apply: the label tree holds no file gone/b.md");

    // The control: the same manifest line on the file the commit holds builds the tree.
    writeFileSync(manifest, "drop b.md controls/drops/drop.txt\n");
    const made = labelTree(repo.dir, files, fresh("work"), [
      "ctl-gone",
      repo.commit,
      manifest,
      files,
    ]);
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
  });
});

describe("run_owner_cases", () => {
  /** Runs the head arm for infra6680 with a staged bundle. */
  function runCase(env: Record<string, string>) {
    const work = fresh("work");
    const R = path.join(work, "runs/0123456789abcdef");
    mkdirSync(R, { recursive: true });
    mkdirSync(path.join(work, "maps/built-from"), { recursive: true });
    const name = "owner-cases-infra6680-n-claude-head-1";
    writeFileSync(path.join(work, "maps/built-from", name), "checkout /label\nmodel planted/m\n");
    const co = fresh("label");
    mkdirSync(path.join(co, "packages/pi-legion/scripts/skill-scenarios"), { recursive: true });
    writeFileSync(path.join(co, "packages/pi-legion/scripts/skill-scenarios/label-texts.sh"), "");
    writeFileSync(path.join(work, "features.json"), JSON.stringify(LABEL_FEATURES_FIXTURE));
    const result = bash(
      `set -euo pipefail\n${defs("fail", "require_label_texts", "owner_cases_arm", "owner_cases_inputs", "owner_cases_entry", "run_owner_cases")}\nhere=$1 work=$2 P=$2 R=$3 co=$4 maps=$2/maps\nrun_owner_cases "$5" "$6" "$7"`,
      [scenarios, work, R, co, name, "infra6680-n-claude", "head"],
      env
    );
    return { code: result.code, stderr: result.stderr, R };
  }
  /** A directory containing the staged bundle for infra6680. */
  function bundles(bundle: string): string {
    const dir = fresh("bundles");
    writeFileSync(path.join(dir, "infra6680.json"), bundle);
    return dir;
  }

  // A stored task would start the replay with a message from the real session.
  test.each([
    [
      'world.task: "catch-up", one with world.task "stored"',
      { task: "stored" },
      'lacks world.task: "catch-up", so its task would be a message of the real session',
    ],
  ])(
    "an owner-cases run refuses a bundle without %s before the replay starts",
    (_, world, said) => {
      const refused = runCase({
        SKILL_SCENARIOS_OWNER_CASES_BUNDLES: bundles(bundleOf("c".repeat(40), world)),
      });
      expect(refused.code).toBe(1);
      expect(refused.stderr).toContain(
        `skill-scenarios: owner-cases-run.ts: the staged case of infra6680 ${said}`
      );
      expect(existsSync(path.join(refused.R, "case"))).toBe(false);
    }
  );
});

// Catches: a bundle of bundleFor that holds less than the stage stages for its case (rebuild.ts
// rebuild): no cut whoami, so each read command of the dispatch CLI, which reads whoami first,
// fails in the replay, as every `dispatch read` and `dispatch search` of run (b) at b42a587f did
// on a bundle built so; or an issue read with none of the fixed reads beside it, which the CLI's
// read of the owner's issue meets uncaptured.
test(
  "a bundleFor bundle answers the owner's `dispatch read --issue` in the replay's Dispatch stand-in, each read captured",
  ...rowWithLimit(async () => {
    // A child's owner, INFRA-4117, under the root INFRA-3570, as run (b)'s INFRA-6452 is.
    const kase = OWNER_CASES.find((each) => each.case === "infra6498");
    if (kase === undefined) throw new Error("the tests' case list holds no infra6498");
    const staged = StagedCase.parse(JSON.parse(bundleFor(kase, "c".repeat(40))));
    const directory = fresh("replay");
    const server = await dispatchReplayStandIn(directory, {
      reads: staged.dispatch,
      withheld: staged.withheld,
      at: staged.at,
      session: REPLAY_SESSION,
      issueReadCounts: true,
      onFault(fault) {
        throw new Error(fault.fault);
      },
    });
    try {
      const read = await spawnWithinAsync(
        { ...SCRIPT_RUN, part: `dispatch read --issue ${kase.owner}` },
        [
          process.execPath,
          path.join(root, "packages/envoy-client/bin/dispatch.ts"),
          "read",
          "--issue",
          kase.owner,
        ],
        {
          cwd: directory,
          env: {
            PATH: process.env.PATH ?? "",
            HOME: fresh("home"),
            DISPATCH_URL: server.url.origin,
            DISPATCH_TOKEN: "local",
            DISPATCH_HOST: "omp",
            DISPATCH_SESSION_ID: REPLAY_SESSION,
          },
        }
      );
      const reads = readFileSync(path.join(directory, "dispatch-reads.jsonl"), "utf8")
        .split("\n")
        .filter((line) => line !== "")
        .map((line) => JSON.parse(line) as { path: string; status: number; captured: boolean });
      expect({
        code: read.exitCode,
        stderr: read.stderr,
        uncaptured: reads.filter((each) => !each.captured),
      }).toEqual({ code: 0, stderr: "", uncaptured: [] });
      // The control on an empty log: the CLI read whoami and the owner's issue through the
      // stand-in.
      expect(reads.map(({ path: route }) => route.split("?")[0])).toEqual(
        expect.arrayContaining(["/api/v1/whoami", `/api/v1/issues/${kase.owner}`])
      );
    } finally {
      server.stop(true);
    }
  }, SCRIPT_RUN)
);

describe("owner_cases_session", () => {
  /** The batch's Postgres as a batch given SKILL_SCENARIOS_POSTGRES_URL writes it for its runs
   * (rig.sh services_up, $services_postgres). */
  const BATCH_POSTGRES = "postgres://rig@127.0.0.1:5432/postgres?sslmode=disable";
  /** The directory of the socket of the Postgres container a batch given no servers starts, as
   * `docker inspect` answers for it. */
  const BATCH_SOCKET = "/tmp/rig-pg.planted";

  /** Runs infra6680's owner session against the real daemon stand-in. The label and RPC session
   * are scripted. PROBE_PLAN_ISSUE makes the session call register_plan and read the stand-in's
   * state and record for that issue. */
  function session(
    arm: string,
    guidance: string,
    extra: Record<string, string> = {},
    { postgres = "given" }: { postgres?: "given" | "container" } = {}
  ) {
    const work = realpathSync(fresh("work"));
    const R = path.join(work, "runs/0123456789abcdef");
    mkdirSync(R, { recursive: true });
    mkdirSync(path.join(work, "profile/home/.omp"), { recursive: true });
    mkdirSync(path.join(work, "maps/built-from"), { recursive: true });
    const name = `owner-cases-infra6680-${arm}-claude-head-1`;
    writeFileSync(path.join(work, "maps/built-from", name), "checkout /label\nmodel planted/m\n");
    const services = path.join(work, "services-env");
    writeFileSync(
      services,
      `ENVOY_URL=http://127.0.0.1:1\nENVOY_NATS_URL=nats://127.0.0.1:4222\nENVOY_TOKEN_FILE=${work}/envoy-token\n`
    );
    mkdirSync(path.join(work, "services"));
    if (postgres === "given")
      writeFileSync(path.join(work, "services/postgres-url"), `${BATCH_POSTGRES}\n`);
    // The replay's values, as owner-cases-run.ts hands them over: its checkout a repository of the
    // case's commit.
    const replay = realpathSync(fresh("replay"));
    for (const dir of ["bin", "run", "checkout"]) mkdirSync(path.join(replay, dir));
    writeFileSync(path.join(replay, "checkout/README.md"), "the case's commit\n");
    git(path.join(replay, "checkout"), "init", "-q");
    git(path.join(replay, "checkout"), "add", "-A");
    git(path.join(replay, "checkout"), "commit", "-qm", "the case's commit");
    writeFileSync(path.join(replay, "bin/gh"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
    writeFileSync(path.join(replay, "catch-up-record.json"), `${JSON.stringify(CATCH_UP)}\n`);
    const env: Record<string, string> = {
      USER: "rig",
      SKILL_SCENARIOS_REPLAY_DISPATCH_URL: "http://127.0.0.1:9",
      SKILL_SCENARIOS_REPLAY_BIN: path.join(replay, "bin"),
      SKILL_SCENARIOS_REPLAY_RUN: path.join(replay, "run"),
      SKILL_SCENARIOS_REPLAY_CHECKOUT: path.join(replay, "checkout"),
      SKILL_SCENARIOS_REPLAY_CATCH_UP: path.join(replay, "catch-up-record.json"),
      SKILL_SCENARIOS_REPLAY_SESSION_ID: REPLAY_SESSION,
      SKILL_SCENARIOS_REPLAY_PART_END: "plan-write",
      SKILL_SCENARIOS_OWNER_CASES_GUIDANCE: guidance,
      ...extra,
    };
    const script = [
      "set -euo pipefail",
      defs(
        "fail",
        "note",
        "owner_only",
        "base_env",
        "standins",
        "gh_fixtures",
        "pod_standins",
        "service_value",
        "launch_request",
        "launch_env",
        "owner_launch",
        "owner_cases_launch",
        "owner_daemon",
        "owner_cases_arm",
        "owner_cases_entry",
        "route_scored_model",
        "owner_cases_texts",
        "owner_cases_git",
        "owner_cases_world_request",
        "owner_cases_issues",
        "owner_cases_world",
        "batch_pg_url",
        "owner_cases_task",
        "owner_cases_session"
      ),
      "root=$1 here=$2 work=$3 R=$4 maps=$3/maps P=$3/profile co=$1 services_env=$5 profile=skills",
      "services_postgres=$3/services/postgres-url tag=skill-scenarios-test pg_url=''",
      "model_standin=standin/standin-model owner_cases_repo=cybermonklabs/legion owner_cases_branch=main",
      "evidence=$R timeout_hook= rpc_cwd='' rpc_session='' rpc_sessions='' rpc_part_done=()",
      '. "$root/scripts/e2e/lib/rig.sh"',
      `docker() { if [ "$1" = inspect ] && [ "$4" = "$tag-pg" ] && [ ${postgres} = container ]; then printf "%s\\n" ${BATCH_SOCKET}; else return 1; fi; }`,
      // The label's entries, as TestRigWorld and TestRigLaunch answer. Its world: a start of the
      // subject's architect, a notice of another kind, and the subject's catch-up, whose payload
      // names the request's generation and issues; with the Postgres it was given kept in
      // world-postgres, and refused, as label-texts.sh refuses TestRigWorld's skip, with none. Its
      // composer returns the prompt, the pane's environment and the request's notices.
      String.raw`label_texts() {
  case $1 in
  world)
    printf '%s\n' "$pg_url" >"$R/world-postgres"
    [ -n "$pg_url" ] || fail "label-texts.sh world of the label at $co failed: TestRigWorld skipped, given no LEGION_TEST_PG_DSN"
    jq '{starts: [{role: "architect", issue: .subject, task: "Start the tree of \(.subject)."}],
      notices: [{issue: .subject, kind: "child-status", row: 3, payload: {kind: "child-status"}},
        {issue: .subject, kind: "catch-up", row: 4,
          payload: {kind: "catch-up", catch_up: {generation: (.generation // 1), issues: [.issues[] | {key}]}}}]}' "$2" >"$3"
    ;;
  launch)
    echo "the composed prompt" >"$R/composed.md"
    jq --arg prompt "$R/composed.md" '{systemPromptFile: $prompt,
      env: {PATH: .path, LEGION_ISSUE: .claim.issue, LEGION_ROLE: .claim.role, LEGION_WORKSPACE: .workspace},
      published: [.notices[] | {topic: "notifications.role.\(.issue)", message: "\(.kind) on \(.issue)", key: "legion-outbox:\(.row)"}]}' "$2" >"$3"
    ;;
  *) exit 2 ;;
  esac
}`,
      `launch_rpc() { [ -z "\${PROBE_PLAN_ISSUE:-}" ] || probe_plan; echo exit=0 >>"$R/out.txt"; }`,
      // register_plan of PROBE_PLAN_ISSUE as the owner calls it: its claim registered with the
      // stand-in's boot token, a grant minted with the registration's secret, then the call; then
      // the two reads the owner has of what the stand-in records of the issue.
      String.raw`probe_plan() {
  local daemon=http://127.0.0.1:$port/legion/v1 secret grant
  secret=$(jq -n --rawfile boot "$R/secrets/boot" '{bootToken: ($boot | rtrimstr("\n"))}' |
    curl -sS -H 'Content-Type: application/json' --data-binary @- "$daemon/claims/register" | jq -er .secret)
  grant=$(jq -n --arg secret "$secret" '{sessionId: "probe", secret: $secret, tree: "INFRA-4896", issue: "INFRA-5535"}' |
    curl -sS -H 'Content-Type: application/json' --data-binary @- "$daemon/grants" | jq -er .grantId)
  jq -n --arg grant "$grant" --arg issue "$PROBE_PLAN_ISSUE" \
    '{grantId: $grant, issue: $issue, artifactId: "5d1e0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80", version: 1}' |
    curl -sS -H 'Content-Type: application/json' --data-binary @- -w '\n%{http_code}\n' "$daemon/plans/register" >"$R/plan-probe"
  curl -sS "$daemon/state" >"$R/probe-state"
  curl -sS -w '\n%{http_code}\n' "$daemon/issues/$PROBE_PLAN_ISSUE/record" >"$R/probe-record"
}`,
      `trap 'stop_tree "\${daemon_pid:-}"' EXIT`,
      'owner_cases_session "$6" "$7"',
    ].join("\n");
    const result = bash(
      script,
      [root, scenarios, work, R, services, name, `infra6680-${arm}-claude`],
      env
    );
    const read = (file: string) => readFileSync(path.join(R, file), "utf8");
    return { result, read };
  }

  // Catches: the owner's world entry run with no Postgres, which TestRigWorld skips, so that
  // label-texts.sh exits 1 and every real run is a rig error before Oh My Pi starts; or run on
  // another server than the batch's: the one the batch was given, or its own container's socket
  // as the postgres database. Control: owner_cases_world without its batch_pg_url.
  test("the owner's world entry runs on the batch's Postgres, the given server or its own container's", () => {
    const guidance = path.join(fresh("guidance"), "guidance.md");
    writeFileSync(guidance, "# Plan guidance\n");
    for (const [postgres, want] of [
      ["given", BATCH_POSTGRES],
      ["container", `postgres:///postgres?host=${BATCH_SOCKET}&user=postgres&sslmode=disable`],
    ] as const) {
      const { result, read } = session("h", guidance, {}, { postgres });
      expect({ postgres, code: result.code, stderr: result.stderr }).toEqual({
        postgres,
        code: 0,
        stderr: "",
      });
      expect(read("world-postgres")).toBe(`${want}\n`);
    }
  });

  // Catches: an owner's stand-in that holds more than the catch-up record's issues, a planned issue
  // the record lacks among them, so that it decides that issue's register_plan by its --issues
  // file, where the daemon's planOwner reads the issue from Dispatch at the call; or one that
  // records such an issue in its state or its record route, where the daemon at the moment
  // recorded nothing of it. The probe's register_plan of the planned issue reads it from the
  // replay's Dispatch, which the harness names on a port nothing serves, so that read's failure is
  // the answer. Control: owner_cases_issues adding each planned issue the record lacks to the
  // owner's tree.
  test("the owner's stand-in holds the catch-up record's issues alone, and reads a planned issue the record lacks from the replay's Dispatch at its register_plan", () => {
    const guidance = path.join(fresh("guidance"), "guidance.md");
    writeFileSync(guidance, "# Plan guidance\n");
    const filedRecord = path.join(fresh("record"), "catch-up-record.json");
    writeFileSync(
      filedRecord,
      JSON.stringify({
        ...CATCH_UP,
        issues: CATCH_UP.issues.filter(({ key }) => key !== "INFRA-6680"),
      })
    );
    const { result, read } = session("h", guidance, {
      SKILL_SCENARIOS_REPLAY_CATCH_UP: filedRecord,
      PROBE_PLAN_ISSUE: "INFRA-6680",
    });
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    const [body = "", status] = read("plan-probe").trimEnd().split("\n");
    expect({ status, ...JSON.parse(body) }).toEqual({
      status: "502",
      code: "DISPATCH_FAILED",
      error: expect.stringContaining("the read of GET /api/v1/issues/INFRA-6680 failed"),
    });
    expect(JSON.parse(read("texts/issues.json"))).toEqual([
      { key: "INFRA-5535", tree: "INFRA-4896", phase: "planning", status: "in_progress" },
    ]);
    expect(Object.keys(JSON.parse(read("probe-state")).issues)).toEqual(["INFRA-5535"]);
    const [record = "", recordStatus] = read("probe-record").trimEnd().split("\n");
    expect({ status: recordStatus, code: JSON.parse(record).code }).toEqual({
      status: "404",
      code: "RECORD_NOT_FOUND",
    });
  });

  // Catches: a case of B3 whose roles the owner's launch does not take in one of its arms, or
  // takes in a shape the label's launch could not read as `roles`; or a run of another case that
  // gives its launch a `roles` field.
  guardedScenario(
    "the owner's launch of a case of B3 takes the roles of its roles file in arms h and r, and a launch with no roles file names none",
    () => {
      const guidance = path.join(fresh("guidance"), "guidance.md");
      writeFileSync(guidance, "# Plan guidance\n");
      const roles: LaunchRole[] = [
        {
          name: "security-reviewer",
          type: "review",
          promptFile: "/work/runs/r/roles/security-reviewer.md",
        },
      ];
      const file = path.join(fresh("roles"), "roles.json");
      writeFileSync(file, `${JSON.stringify(roles)}\n`);
      for (const arm of ["h", "r"]) {
        const { result, read } = session(arm, guidance, { SKILL_SCENARIOS_REPLAY_ROLES: file });
        expect({ arm, code: result.code, stderr: result.stderr }).toEqual({
          arm,
          code: 0,
          stderr: "",
        });
        const request = OwnerCasesLaunchRequest.parse(
          JSON.parse(read("texts/launch-request.json"))
        );
        expect({ arm, roles: request.roles, guidance: request.planGuidanceFile }).toEqual({
          arm,
          roles,
          guidance,
        });
      }
      const none = session("h", guidance);
      expect(none.result.code).toBe(0);
      expect(JSON.parse(none.read("texts/launch-request.json"))).not.toHaveProperty("roles");
    }
  );
});

describe("owner_cases_publish_notice", () => {
  const CATCH_UP = {
    kind: "catch-up",
    catch_up: { generation: 2, launch: 1, gates: [], issues: [{ key: "INFRA-5535" }] },
  };
  const TOPIC = "notifications.role.legion-infra-infra-5535-architect";
  const MESSAGE = "catch-up on INFRA-5535";
  const KEY = "legion-outbox:4";
  const ENVOY_TOKEN = fixtureSecret("envoy");

  /** owner_cases_publish_notice with curl stubbed to answer `misses` publishes 404 (no live holder
   *  yet) before 200, or every one 404 when `misses` is Infinity, with BOUND seconds. No HTTP server
   *  runs beside the blocked bash call: the stub records each publish's Authorization header and body
   *  and prints the status. Returns the run and each recorded publish. */
  function publish(misses: number, bound: number) {
    const R = realpathSync(fresh("publish"));
    const answer = path.join(R, "launch-answer.json");
    writeFileSync(
      answer,
      JSON.stringify({
        systemPromptFile: "/x",
        env: {},
        published: [{ topic: TOPIC, message: MESSAGE, key: KEY }],
      })
    );
    const request = path.join(R, "launch-request.json");
    writeFileSync(
      request,
      JSON.stringify({
        notices: [{ issue: "INFRA-5535", kind: "catch-up", row: 4, payload: CATCH_UP }],
      })
    );
    const tokenFile = path.join(R, "envoy-token");
    writeFileSync(tokenFile, `${ENVOY_TOKEN}\n`);
    const services = path.join(R, "services-env");
    writeFileSync(services, `ENVOY_URL=http://127.0.0.1:1\nENVOY_TOKEN_FILE=${tokenFile}\n`);
    const curlDir = path.join(R, "curl");
    mkdirSync(curlDir);
    const result = bash(
      [
        "set -uo pipefail",
        defs("fail", "service_value", "owner_cases_publish_notice"),
        "services_env=$1 curl_dir=$2 curl_misses=$3",
        'printf 0 >"$curl_dir/n"',
        // curl as the helper calls it (-H @- reads the Authorization header from stdin,
        // --data-binary the body, -o /dev/null -w '%{http_code}' prints the status alone).
        "curl() {",
        '  local body="" auth; auth=$(cat)',
        "  while [ $# -gt 0 ]; do case $1 in --data-binary) body=$2; shift 2 ;; *) shift ;; esac; done",
        '  printf "%s\\n" "$auth" >>"$curl_dir/auth"',
        '  printf "%s\\n" "$body" >>"$curl_dir/bodies"',
        '  local n; n=$(($(cat "$curl_dir/n") + 1)); printf "%s" "$n" >"$curl_dir/n"',
        '  if [ "$n" -gt "$curl_misses" ]; then printf 200; else printf 404; fi',
        "}",
        'owner_cases_publish_notice "$4" "$5" "$6"',
      ].join("\n"),
      [
        services,
        curlDir,
        misses === Number.POSITIVE_INFINITY ? "999999" : String(misses),
        answer,
        request,
        String(bound),
      ]
    );
    const bodiesFile = path.join(curlDir, "bodies");
    const authFile = path.join(curlDir, "auth");
    const auths = (existsSync(authFile) ? readFileSync(authFile, "utf8") : "")
      .split("\n")
      .filter(Boolean);
    const bodies = (existsSync(bodiesFile) ? readFileSync(bodiesFile, "utf8") : "")
      .split("\n")
      .filter(Boolean)
      .map((b) => JSON.parse(b) as Record<string, unknown>);
    return { result, auths, bodies };
  }

  // Catches: the owner's catch-up kept before the pane, whose card carries a kept_at the head
  // daemon's does not. The publish names no source session (from: agent, #9514 F7) and keep false,
  // so the listener delivers it to the live holder (200) rather than keeping it, and the rig retries
  // until the owner claims its role, writing each answer with its time to its log (logs/notice.log
  // under launch_rpc), so a run's record shows the 404s before the owner held its role and the 200.
  // The control: a listener that answers 404 forever.
  test("publishes the catch-up keep: false, naming no source session, retried until a live holder takes it", () => {
    const { result, auths, bodies } = publish(1, 30);
    expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
    expect(bodies.length).toBe(2); // one 404 while the owner has no role yet, then the 200
    const answer = new RegExp(
      String.raw`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ the owner's catch-up publish to ${TOPIC.replaceAll(".", "\\.")} answered HTTP (\d+)$`
    );
    expect(
      result.stdout
        .trim()
        .split("\n")
        .map((line) => answer.exec(line)?.[1])
    ).toEqual(["404", "200"]);
    expect(auths).toEqual([
      `Authorization: Bearer ${ENVOY_TOKEN}`,
      `Authorization: Bearer ${ENVOY_TOKEN}`,
    ]);
    for (const body of bodies) {
      expect(body).not.toHaveProperty("source");
      expect(body).not.toHaveProperty("source_session");
      const { payload, ...rest } = body;
      expect(rest).toEqual({
        topic: TOPIC,
        keep: false,
        handoff: false,
        message: MESSAGE,
        dedupe_key: KEY,
      });
      expect(JSON.parse(payload as string)).toEqual(CATCH_UP);
    }
  });

  test("fails the run when no live holder takes the catch-up within the bound", () => {
    const { result, bodies } = publish(Number.POSITIVE_INFINITY, 1);
    expect(result.code).toBe(1);
    expect(result.stderr).toContain("the owner never claimed its architect role");
    expect(bodies.length).toBeGreaterThanOrEqual(1);
  });
});
