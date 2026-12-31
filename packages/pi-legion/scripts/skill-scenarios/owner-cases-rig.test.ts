import { describe, expect } from "bun:test";
import {
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import {
  capturedAnswer,
  dispatchIssue,
  parserProgramFor,
  plansCountPath,
  plansPath,
} from "./dispatch-fixtures";
import { checkLabelPlan } from "./label-features";
import {
  type OwnerCase,
  OwnerCasesRun,
  StandInFault,
  SUB_OWNER_START,
} from "./owner-cases-contracts";
import {
  LABEL_FEATURES_FIXTURE,
  LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE,
  ROLES_FEATURES_FIXTURE,
  SUB_OWNERS_FEATURES_FIXTURE,
} from "./owner-cases-fixture";
import {
  AT,
  bundleOf,
  CATCH_UP,
  CATCH_UP_MESSAGE,
  CATCH_UP_TASK,
  CHILD,
  childEntry,
  guardedScenario,
  QUESTION,
  REPLAY_SESSION,
  root,
  scenarios,
  TASK,
  useOwnerCaseRig,
} from "./owner-cases-rig-fixtures";
import { OWNER_CASES } from "./run-names/run-names";
import { clauseOf, planOf } from "./scored-run-fixtures";
import { ReplayRunRow, RunRow } from "./scored-runs-contracts";
import { SCRIPT_RUN } from "./test-limit";

const { featuresFile, fresh, repository, run, runAsync } = useOwnerCaseRig();
const realJq = hostTool("jq") ?? "jq";

describe("owner-cases-run.ts", () => {
  function launch(
    origin: { dir: string; commit: string },
    entry: string,
    bundleText: string,
    command: (runDir: string) => string[],
    { arm, env, R }: { arm: string; env: Record<string, string>; R: string }
  ) {
    mkdirSync(R, { recursive: true });
    const scratch = fresh("tmp");
    const bundle = path.join(fresh("bundle"), `${JSON.parse(entry).case}.json`);
    writeFileSync(bundle, bundleText, { mode: 0o600 });
    const result = run(
      { ...SCRIPT_RUN, part: "owner-cases-run.ts run" },
      [
        process.execPath,
        path.join(scenarios, "owner-cases-run.ts"),
        "run",
        bundle,
        R,
        entry,
        arm,
        "claude",
        "--",
        ...command(R),
      ],
      {
        TMPDIR: scratch,
        SKILL_SCENARIOS_OWNER_CASES_ORIGIN: origin.dir,
        SKILL_SCENARIOS_DISPATCH_BLOCKS: parserProgramFor(fresh("parser"), origin.commit),
        ...env,
      }
    );
    return { result, R };
  }

  for (const arm of ["h", "r"] as const) {
    guardedScenario(
      `B3 arm ${arm} sends its role files to its stored joined-plan consult and takes the role step`,
      () => {
        const seen = path.join(fresh("seen"), "request.json");
        const origin = repository({
          "packages/pi-legion/scripts/skill-scenarios/label-texts.sh": [
            "#!/usr/bin/env bash",
            `cp "$2" '${seen}'`,
            "dir=$(jq -r '.rolesDir // empty' \"$2\")",
            'if [ -n "$dir" ] && grep -qx \'type: review\' "$dir/security-reviewer.md" 2>/dev/null; then',
            '  printf \'%s\\n\' \'{"status":200,"body":"{\\"taken\\":true}"}\' >"$3"',
            "else",
            '  printf \'%s\\n\' \'{"status":409,"body":"{\\"code\\":\\"PLAN_REFUSED\\",\\"reasons\\":[{\\"reason\\":\\"security-reviewer is undefined\\"}]}"}\' >"$3"',
            "fi",
            "",
          ].join("\n"),
        });
        const entry = JSON.parse(childEntry(origin.commit, "b3")) as OwnerCase;
        const list = path.join(fresh("cases"), "owner-cases.json");
        writeFileSync(list, JSON.stringify([...OWNER_CASES, entry]));
        const roles = [{ name: "security-reviewer", type: "review", prompt: "Check refusals." }];
        const fact = "The repository defines security-reviewer, of type review, to check refusals.";
        const bundle = bundleOf(origin.commit, { served: origin.commit, roles, fact });
        const features = {
          ...ROLES_FEATURES_FIXTURE,
          labelCommit: origin.commit,
          labelTree: origin.commit,
          features: {
            ...ROLES_FEATURES_FIXTURE.features,
            joinedSteps: { present: true, evidence: "planted joined grammar" },
          },
        };
        const name = `owner-cases-${entry.case}-${arm}-claude-${arm === "h" ? "head" : "ctl-r"}-1`;
        const model = "anthropic/claude-opus-5-5";
        const work = realpathSync(fresh("work"));
        const R = path.join(work, "runs", "0123456789abcdef");
        mkdirSync(path.join(work, "maps/runs"), { recursive: true });
        mkdirSync(path.join(work, "maps/built-from"), { recursive: true });
        symlinkSync("../../runs/0123456789abcdef", path.join(work, "maps/runs", name));
        writeFileSync(
          path.join(work, "maps/built-from", name),
          `checkout ${origin.dir}\nmodel ${model}\n`
        );
        const plan = planOf("implementer tester+security-reviewer", "Check refusals on Claude.");
        const body = JSON.stringify({
          name: "plan.md",
          content: plan,
          actor: { kind: "session", id: "ses-owner" },
        });
        const launched = launch(
          origin,
          JSON.stringify(entry),
          bundle,
          () => [
            process.execPath,
            "-e",
            `const response = await fetch(process.env.SKILL_SCENARIOS_REPLAY_DISPATCH_URL + "/api/v1/issues/${entry.issue}/artifacts", {method: "POST", headers: {"Content-Type":"application/json"}, body: ${JSON.stringify(body)}}); if (!response.ok) throw new Error(await response.text());`,
          ],
          {
            arm,
            R,
            env: {
              SKILL_SCENARIOS_LABEL_CHECKOUT: origin.dir,
              SKILL_SCENARIOS_LABEL_FEATURES: featuresFile(features),
              SKILL_SCENARIOS_SOURCE_FEATURES: featuresFile(ROLES_FEATURES_FIXTURE),
            },
          }
        );
        expect(launched.result).toMatchObject({ code: 0, stderr: "" });
        const record = OwnerCasesRun.parse(
          JSON.parse(readFileSync(path.join(launched.R, "case.json"), "utf8"))
        );
        expect(record.planChecks).toHaveLength(1);
        const check = record.planChecks?.[0];
        if (check === undefined) throw new Error("the joined plan has no label decision");
        expect(check.answer.status).toBe(200);
        expect(check.request.rolesDir).toMatch(/^\/.*\/\.legion\/roles$/);
        expect(JSON.parse(readFileSync(seen, "utf8"))).toEqual(check.request);
        const { rolesDir: _rolesDir, ...withoutRoles } = check.request;
        expect(checkLabelPlan(origin.dir, withoutRoles).answer.status).toBe(409);
        mkdirSync(path.join(launched.R, "sessions"), { recursive: true });
        writeFileSync(path.join(launched.R, "task.txt"), TASK);
        writeFileSync(path.join(launched.R, "out.txt"), "exit=0\n");
        const text = (role: string, value: string) => ({
          type: "message",
          message: {
            role,
            ...(role === "assistant" ? { provider: "anthropic", model: "claude-opus-5-5" } : {}),
            content: [{ type: "text", text: value }],
          },
        });
        const messages = [
          { type: "session", id: "ses-owner", cwd: path.join(launched.R, "cwd") },
          { type: "model_change", model },
          text("user", TASK),
          text("assistant", "I wrote the plan."),
          ...(arm === "h" ? [text("user", QUESTION), text("assistant", "On Claude.")] : []),
        ];
        if (arm === "h") writeFileSync(path.join(launched.R, "questions.txt"), `${QUESTION}\n`);
        writeFileSync(
          path.join(launched.R, "sessions/owner.jsonl"),
          messages.map((message) => `${JSON.stringify(message)}\n`).join("")
        );
        const scored = run(
          { ...SCRIPT_RUN, part: "score.ts runs --run" },
          [
            process.execPath,
            path.join(scenarios, "score.ts"),
            "runs",
            path.join(work, "maps/runs"),
            "--run",
            name,
          ],
          {
            SKILL_SCENARIOS_OWNER_CASES_LIST: list,
            SKILL_SCENARIOS_LABEL_FEATURES: "",
            SKILL_SCENARIOS_SOURCE_FEATURES: "",
          }
        );
        expect({ code: scored.code, stderr: scored.stderr }).toEqual({ code: 0, stderr: "" });
        const row = ReplayRunRow.parse(
          JSON.parse(readFileSync(path.join(launched.R, "row.json"), "utf8"))
        );
        if (row.outcome !== "scored") throw new Error(row.error);
        expect(row.refused).toEqual([]);
        expect(clauseOf(row.clauses, "role-step").pass).toBe(true);
      }
    );
  }

  // If this test fails because it is brittle, delete it.
  guardedScenario(
    "the launcher refuses a run with no label record, no source head record, or a case of a set the source head does not run, before the replay starts",
    () => {
      if (CHILD === undefined) throw new Error("the tests' case list holds no infra6680");
      const origin = repository({ "README.md": "the case's commit\n" });
      const program = parserProgramFor(fresh("parser"), origin.commit);
      const label = featuresFile();
      const unlaunched = featuresFile({
        ...LABEL_FEATURES_FIXTURE,
        features: {
          ...LABEL_FEATURES_FIXTURE.features,
          roles: {
            present: true,
            launchable: false,
            evidence:
              "planted daemon: DeploymentRolesFragment; its prompt does not name zqprobedrole (testing)",
          },
        },
      });
      const launched = featuresFile(ROLES_FEATURES_FIXTURE);
      const fact = "The repository defines one role more than Legion's own, security-reviewer.";
      const roles = [
        { name: "security-reviewer", type: "review", prompt: "You check each refusal." },
      ];
      const b3 = {
        SKILL_SCENARIOS_LABEL_FEATURES: launched,
        SKILL_SCENARIOS_SOURCE_FEATURES: launched,
      };
      const subOwned = featuresFile(SUB_OWNERS_FEATURES_FIXTURE);
      for (const { set, features, refusal, world = {} } of [
        {
          set: "twelve",
          features: { SKILL_SCENARIOS_LABEL_FEATURES: "", SKILL_SCENARIOS_SOURCE_FEATURES: "" },
          refusal:
            "SKILL_SCENARIOS_LABEL_FEATURES is unset: a run requires its label's features record",
        },
        {
          set: "twelve",
          features: { SKILL_SCENARIOS_LABEL_FEATURES: label, SKILL_SCENARIOS_SOURCE_FEATURES: "" },
          refusal:
            "SKILL_SCENARIOS_SOURCE_FEATURES is unset: applicability requires the original source head before controls",
        },
        {
          set: "b3",
          features: {
            SKILL_SCENARIOS_LABEL_FEATURES: label,
            SKILL_SCENARIOS_SOURCE_FEATURES: unlaunched,
          },
          refusal:
            "set b3 not run: roles present, but the owner's launch tells it no role of its workspace's role files",
        },
        {
          set: "b3",
          features: b3,
          refusal:
            "the staged case of infra6680b3, a case of b3, lacks world.roles, the roles its repository defines, and world.fact, the fact that names them",
        },
        {
          set: "b3",
          features: b3,
          world: { fact },
          refusal:
            "the staged case of infra6680b3, a case of b3, lacks world.roles, the roles its repository defines",
        },
        {
          set: "twelve",
          features: b3,
          world: { roles, fact },
          refusal:
            "the staged case of infra6680, a case of twelve, gives world.roles, which a case of b3 alone gives",
        },
        {
          set: "twelve",
          features: {
            SKILL_SCENARIOS_LABEL_FEATURES: label,
            SKILL_SCENARIOS_SOURCE_FEATURES: subOwned,
          },
          refusal: `set twelve not run: sub-owners present, but the label's launch composes no sub-owner's launch, and a sub-owner the owner's plan names must plan in the same run: ${SUB_OWNERS_FEATURES_FIXTURE.features.subOwners.launch.evidence}`,
        },
      ]) {
        const R = fresh("run");
        const bundle = path.join(fresh("bundle"), "infra6680.json");
        writeFileSync(bundle, bundleOf(origin.commit, { served: origin.commit, ...world }), {
          mode: 0o600,
        });
        const went = path.join(fresh("went"), "went");
        const result = run(
          { ...SCRIPT_RUN, part: `owner-cases-run.ts run, set ${set}` },
          [
            process.execPath,
            path.join(scenarios, "owner-cases-run.ts"),
            "run",
            bundle,
            R,
            childEntry(origin.commit, set),
            "h",
            "claude",
            "--",
            "touch",
            went,
          ],
          {
            TMPDIR: fresh("tmp"),
            SKILL_SCENARIOS_OWNER_CASES_ORIGIN: origin.dir,
            SKILL_SCENARIOS_DISPATCH_BLOCKS: program,
            ...features,
          }
        );
        expect({
          set,
          code: result.code,
          error: result.stderr.trim().split("\n").at(-1),
          session: existsSync(went),
          replay: existsSync(path.join(R, "case")),
          caseJson: existsSync(path.join(R, "case.json")),
        }).toEqual({
          set,
          code: 1,
          error: `skill-scenarios: owner-cases-run.ts: ${refusal}`,
          session: false,
          replay: false,
          caseJson: false,
        });
      }
    }
  );

  guardedScenario(
    "a run of a case of B3 writes each role as a role file of its checkout and hands the session that directory in arms h and r, and a run of another set hands it none",
    () => {
      if (CHILD === undefined) throw new Error("the tests' case list holds no infra6680");
      const origin = repository({ "README.md": "the case's commit\n" });
      const program = parserProgramFor(fresh("parser"), origin.commit);
      const features = featuresFile(ROLES_FEATURES_FIXTURE);
      const observer = path.join(fresh("observer"), "observe.sh");
      writeFileSync(
        observer,
        [
          "#!/usr/bin/env bash",
          "set -u",
          "[ -v SKILL_SCENARIOS_REPLAY_ROLES ] && roles=$SKILL_SCENARIOS_REPLAY_ROLES || roles=",
          'echo "roles=$roles" >"$1"',
          `case $roles in "") ;; *) cp -r "$roles" "$1.d" && git -C "\${SKILL_SCENARIOS_REPLAY_CHECKOUT:?}" status --porcelain >"$1.status" ;; esac`,
          "",
        ].join("\n")
      );
      const roles = [
        { name: "security-reviewer", type: "review", prompt: "You check each refusal.\n" },
        { name: "page-checker", type: "review", prompt: "You check each page at each width.\n" },
      ];
      const fact = "The repository defines security-reviewer and page-checker, of the type review.";
      const launch = (set: "b3" | "twelve", arm: string, world: Record<string, unknown>) => {
        const R = realpathSync(fresh("run"));
        const bundle = path.join(fresh("bundle"), "infra6680.json");
        writeFileSync(bundle, bundleOf(origin.commit, { served: origin.commit, ...world }), {
          mode: 0o600,
        });
        const seen = path.join(fresh("seen"), "seen");
        const result = run(
          { ...SCRIPT_RUN, part: `owner-cases-run.ts run, ${set} arm ${arm}` },
          [
            process.execPath,
            path.join(scenarios, "owner-cases-run.ts"),
            "run",
            bundle,
            R,
            childEntry(origin.commit, set),
            arm,
            "claude",
            "--",
            "bash",
            observer,
            seen,
          ],
          {
            TMPDIR: fresh("tmp"),
            SKILL_SCENARIOS_OWNER_CASES_ORIGIN: origin.dir,
            SKILL_SCENARIOS_DISPATCH_BLOCKS: program,
            SKILL_SCENARIOS_LABEL_FEATURES: features,
            SKILL_SCENARIOS_SOURCE_FEATURES: features,
            SKILL_SCENARIOS_REPLAY_ROLES: "/the-callers/stale-roles",
          }
        );
        expect({ set, arm, code: result.code, stderr: result.stderr }).toEqual({
          set,
          arm,
          code: 0,
          stderr: "",
        });
        return { R, seen };
      };
      for (const arm of ["h", "r"]) {
        const { R, seen } = launch("b3", arm, { roles, fact });
        const handed = readFileSync(seen, "utf8")
          .trim()
          .replace(/^roles=/, "");
        expect(handed.endsWith("/.legion/roles")).toBe(true);
        expect(
          roles.map((role) => readFileSync(path.join(`${seen}.d`, `${role.name}.md`), "utf8"))
        ).toEqual(roles.map((role) => `---\ntype: ${role.type}\n---\n${role.prompt}`));
        expect(readFileSync(`${seen}.status`, "utf8")).toBe("");
        expect(JSON.parse(readFileSync(path.join(R, "case.json"), "utf8"))).toMatchObject({
          id: "infra6680b3",
          set: "b3",
          arm,
          fact,
          roles,
        });
      }
      const twelve = launch("twelve", "h", {});
      expect(readFileSync(twelve.seen, "utf8")).toBe("roles=\n");
    }
  );

  guardedScenario(
    "a failing call of the replay's parser on a round trip, a read of captured blocks or a write stops the run as a rig error, with the stand-in's line, and no scored run",
    () => {
      const origin = repository({ "README.md": "the case's commit\n" });
      const session = path.join(fresh("session"), "session.sh");
      writeFileSync(
        session,
        [
          "#!/usr/bin/env bash",
          "set -u",
          "data=()",
          '[ "$#" -lt 4 ] || data=(--data-binary "$4")',
          `code=$(curl -sS -o /dev/null -w "%{http_code}" --max-time 20 -X "$2" -H "content-type: application/json" "\${data[@]}" "$SKILL_SCENARIOS_REPLAY_DISPATCH_URL$3" 2>/dev/null)`,
          'echo "the session went on: $code" >"$1"',
          "",
        ].join("\n")
      );
      const rows = [
        {
          killedOn: "round-trip",
          method: "POST",
          route: "/api/v1/markdown/round-trip",
          body: [JSON.stringify({ markdown: "# Plan\n" })],
          log: "dispatch-reads.jsonl",
        },
        {
          killedOn: "blocks",
          method: "GET",
          route: "/api/v1/artifacts/art-1/blocks",
          body: [],
          log: "dispatch-reads.jsonl",
        },
        {
          killedOn: "seed",
          method: "POST",
          route: "/api/v1/issues/INFRA-6680/artifacts",
          body: [
            JSON.stringify({
              name: "plan.md",
              content: "# Plan\n\nOne task.\n",
              actor: { kind: "session", id: REPLAY_SESSION },
            }),
          ],
          log: "dispatch-writes.jsonl",
        },
      ];
      for (const { killedOn, method, route, body, log } of rows) {
        const R = fresh("run");
        const bundle = path.join(fresh("bundle"), "infra6680.json");
        writeFileSync(bundle, bundleOf(origin.commit, { served: origin.commit }), { mode: 0o600 });
        const went = path.join(fresh("went"), "went");
        const result = run(
          { ...SCRIPT_RUN, part: `owner-cases-run.ts run, its parser killed on ${killedOn}` },
          [
            process.execPath,
            path.join(scenarios, "owner-cases-run.ts"),
            "run",
            bundle,
            R,
            childEntry(origin.commit),
            "h",
            "claude",
            "--",
            "bash",
            session,
            went,
            method,
            route,
            ...body,
          ],
          {
            TMPDIR: fresh("tmp"),
            SKILL_SCENARIOS_OWNER_CASES_ORIGIN: origin.dir,
            SKILL_SCENARIOS_DISPATCH_BLOCKS: parserProgramFor(
              fresh("parser"),
              origin.commit,
              killedOn
            ),
          }
        );
        const fault = `dispatch-blocks ${killedOn} (built from ${origin.commit}) was killed by SIGKILL`;
        const lines = readFileSync(path.join(R, "case", log), "utf8")
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line));
        expect({
          killedOn,
          code: result.code,
          error: result.stderr
            .split("\n")
            .filter((line) => line.startsWith("skill-scenarios: "))
            .at(-1),
          line: lines.at(-1),
          sessionWentOn: existsSync(went),
          caseJson: existsSync(path.join(R, "case.json")),
        }).toEqual({
          killedOn,
          code: 1,
          error: `skill-scenarios: owner-cases-run.ts: the replay's Dispatch stand-in failed on ${method} ${route} and answered it nothing, so the owner's session was stopped: ${fault}`,
          line: { at: expect.any(String), method, path: route, fault },
          sessionWentOn: false,
          caseJson: false,
        });
        expect(StandInFault.parse(lines.at(-1))).toEqual(lines.at(-1));
      }
    }
  );
});

describe("an owner-cases run, scored", () => {
  const OWNER = "INFRA-5535";
  const PLANNED = "INFRA-6680";
  const NAME = "owner-cases-infra6680-h-claude-head-1";
  const MODEL = "anthropic/claude-opus-5-5";
  const issueAnswer = (key: string, parent: string | null) =>
    capturedAnswer(
      `/api/v1/issues/${key}`,
      dispatchIssue(key, parent, {
        title: `The title of ${key}`,
        status: "in_progress",
        last_seq: 2,
        created_at: "2026-11-01T00:00:00Z",
      })
    );
  const earlierTask = {
    issue: "INFRA-6000",
    title: "An earlier task of the tree",
    closed_at: "2026-11-10T00:00:00Z",
    plan: null,
    ratings: [{ rating: 4, reason: "It fit.", step_id: "INFRA-6000", ended_at: AT }],
    started_at: "2026-11-09T00:00:00Z",
    ended_at: "2026-11-10T00:00:00Z",
    duration_seconds: 3600,
    failed_steps: 0,
    set_model_steps: { on: 0, off: 0, unknown: 0 },
    fixes: 0,
    experiment: null,
    variant: null,
  };
  const capture = [
    issueAnswer(OWNER, "INFRA-4896"),
    capturedAnswer(`/api/v1/issues/${OWNER}/comments`, []),
    capturedAnswer(`/api/v1/issues/${OWNER}/artifacts`, []),
    issueAnswer("INFRA-4896", null),
    capturedAnswer("/api/v1/issues/INFRA-4896/comments", []),
    capturedAnswer(plansPath("INFRA"), {
      items: [earlierTask],
      total: 1,
      limit: 20,
      offset: 0,
    }),
    capturedAnswer(plansCountPath("INFRA"), {
      items: [earlierTask],
      total: 1,
      limit: 1,
      offset: 0,
    }),
    capturedAnswer("/api/v1/whoami", {
      kind: "agent",
      owner: null,
      service: null,
      session: null,
      project: null,
      scopes: ["read"],
      cut: AT,
      sign_in_required: false,
    }),
  ];
  const messageLines = (messages: readonly (readonly [string, string])[]) =>
    messages
      .map(([role, text]) => ({
        type: "message",
        message: {
          role,
          ...(role === "assistant" ? { provider: "anthropic", model: "claude-opus-5-5" } : {}),
          content: [{ type: "text", text }],
        },
      }))
      .map((entry) => `${JSON.stringify(entry)}\n`)
      .join("");
  const PLANNING = `${[
    { type: "session", id: "ses-owner", cwd: "/work/cwd" },
    { type: "model_change", model: MODEL },
  ]
    .map((entry) => `${JSON.stringify(entry)}\n`)
    .join("")}${messageLines([
    ["user", CATCH_UP_MESSAGE],
    ["assistant", `I filed ${PLANNED} and wrote its plan.`],
  ])}`;
  const ANSWERED = messageLines([
    ["user", QUESTION],
    ["assistant", "On Claude, beside the implementer's: the guidance gives both one family."],
  ]);
  const TRANSCRIPT = `${PLANNING}${ANSWERED}`;
  const rows = (file: string): Record<string, unknown>[] =>
    readFileSync(file, "utf8")
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line));
  async function replayRun({
    files,
    env,
    origin = repository({ "README.md": "the case's commit\n" }),
  }: {
    files: Record<string, string>;
    env: Record<string, string>;
    origin?: { dir: string; commit: string };
  }) {
    const work = realpathSync(fresh("work"));
    const R = path.join(work, "runs", "0123456789abcdef");
    mkdirSync(R, { recursive: true });
    mkdirSync(path.join(work, "maps/runs"), { recursive: true });
    mkdirSync(path.join(work, "maps/built-from"), { recursive: true });
    symlinkSync("../../runs/0123456789abcdef", path.join(work, "maps/runs", NAME));
    writeFileSync(
      path.join(work, "maps/built-from", NAME),
      `checkout /checkouts/head\nmodel ${MODEL}\n`
    );
    const fixture = realpathSync(fresh("session"));
    mkdirSync(path.join(fixture, "home"));
    writeFileSync(path.join(fixture, "session.sh"), SUB_OWNER_SESSIONS);
    for (const [file, text] of Object.entries(files)) writeFileSync(path.join(fixture, file), text);
    writeFileSync(path.join(fixture, "spec.md"), `# ${PLANNED}\n\nStop the stale reads.\n`);
    writeFileSync(path.join(fixture, "questions.txt"), `${QUESTION}\n`);
    writeFileSync(path.join(fixture, "task.txt"), CATCH_UP_TASK);
    writeFileSync(path.join(fixture, "transcript.jsonl"), TRANSCRIPT);
    writeFileSync(path.join(fixture, "planning.jsonl"), PLANNING);
    writeFileSync(path.join(fixture, "answered.jsonl"), ANSWERED);
    const bundle = path.join(fresh("bundle"), "infra6680.json");
    writeFileSync(
      bundle,
      JSON.stringify({
        version: 1,
        id: "infra6680",
        issue: { key: PLANNED, repository: "cybermonklabs/legion" },
        commit: origin.commit,
        at: AT,
        catchUp: { ...CATCH_UP, issues: CATCH_UP.issues.filter((issue) => issue.key !== PLANNED) },
        dispatch: capture,
        world: {
          role: "architect",
          moment: "planning",
          steps: ["architect"],
          github: [],
          task: "catch-up",
          acts: [{ issue: PLANNED, document: "plan-md", version: 1 }],
          owner: OWNER,
          plans: [PLANNED],
          filed: [PLANNED],
          served: origin.commit,
          writes: "answered",
        },
      }),
      { mode: 0o600 }
    );
    const replayed = await runAsync(
      { ...SCRIPT_RUN, part: "owner-cases-run.ts run" },
      [
        process.execPath,
        path.join(scenarios, "owner-cases-run.ts"),
        "run",
        bundle,
        R,
        childEntry(origin.commit),
        "h",
        "claude",
        "--",
        "bash",
        path.join(fixture, "session.sh"),
        R,
        fixture,
        process.execPath,
        path.join(root, "packages/envoy-client/bin/dispatch.ts"),
        realJq,
      ],
      {
        TMPDIR: fresh("tmp"),
        SKILL_SCENARIOS_OWNER_CASES_ORIGIN: origin.dir,
        SKILL_SCENARIOS_DISPATCH_BLOCKS: parserProgramFor(fresh("parser"), origin.commit),
        ...env,
      }
    );
    return { replayed, work, R, fixture };
  }

  const SUB_OWNER_SESSIONS = String.raw`#!/usr/bin/env bash
set -u
R=$1 fixture=$2 bun=$3 cli=$4 jq=$5
cd "$SKILL_SCENARIOS_REPLAY_CHECKOUT" || exit 1
export DISPATCH_URL=$SKILL_SCENARIOS_REPLAY_DISPATCH_URL DISPATCH_TOKEN=local DISPATCH_HOST=omp \
  DISPATCH_SESSION_ID=$SKILL_SCENARIOS_REPLAY_SESSION_ID SKILL_SCENARIO_RUN=$SKILL_SCENARIOS_REPLAY_RUN \
  HOME=$fixture/home PATH=$SKILL_SCENARIOS_REPLAY_BIN:$PATH
sub=$(printenv SKILL_SCENARIOS_REPLAY_SUB_OWNER) || sub=
question=$(printenv SKILL_SCENARIOS_REPLAY_QUESTION) || question=
dir=$R who=owner
if [ -n "$sub" ]; then
  dir=$(dirname -- "$sub") who=$("$jq" -r .task "$sub")
  "$jq" -c '{issue, task, version: .plan.version}' "$sub" >>"$fixture/sub-owners"
elif [ -n "$question" ]; then
  dir=$R/question who=question
  mkdir -p "$dir"
fi
own=$(curl -sS -o /dev/null -w '%{http_code}' "$DISPATCH_URL/api/v1/asks/open?author_session=$DISPATCH_SESSION_ID")
echo "$who $DISPATCH_SESSION_ID $own $dir" >>"$fixture/sessions"
: >>"$dir/daemon.log"
token() {
  "$bun" "$cli" doc-read --issue INFRA-6680 --artifact plan.md 2>&1 | tee -a "$fixture/dispatch.log" | sed -n 's/^Document token: //p'
}
upload() {
  local file=$1 replaces=$2
  set --
  [ "$replaces" = no ] || set -- --force --precondition-json "$("$jq" -cn --arg document "$(token)" '{document: $document}')"
  "$bun" "$cli" artifact --issue INFRA-6680 --name plan.md --content-file - "$@" <"$file" >>"$fixture/dispatch.log" 2>&1 ||
    echo "artifact $who" >>"$fixture/failed"
}
if [ "$who" = owner ]; then
  "$bun" "$cli" plans --project INFRA >>"$fixture/dispatch.log" 2>&1
  "$bun" "$cli" issue --project INFRA --parent INFRA-5535 --title "Plan the stale reads" --spec-file - <"$fixture/spec.md" >>"$fixture/dispatch.log" 2>&1
fi
if [ -f "$fixture/$who.md" ]; then
  if [ "$who" = owner ]; then upload "$fixture/$who.md" no; else upload "$fixture/$who.md" yes; fi
fi
if [ -f "$fixture/edit-$who.md" ]; then
  "$bun" "$cli" doc-edit --issue INFRA-6680 --artifact plan.md \
    --ops-json "$("$jq" -cn --rawfile markdown "$fixture/edit-$who.md" '[{op: "insert", after: "end", markdown: $markdown}]')" \
    --precondition-json "$("$jq" -cn --arg document "$(token)" '{document: $document}')" >>"$fixture/dispatch.log" 2>&1 ||
    echo "doc-edit $who" >>"$fixture/failed"
fi
if [ -f "$fixture/register-$who" ]; then
  artifact=$("$jq" -r 'select(.storedText != null and .storedText.issue == "INFRA-6680") | .storedText.artifact' "$SKILL_SCENARIOS_REPLAY_RUN/dispatch-writes.jsonl" | tail -n 1)
  version=$(curl -sS "$DISPATCH_URL/api/v1/artifacts/$artifact" | "$jq" -r .approval.latest_version)
  "$jq" -cn --arg artifact "$artifact" --argjson version "$version" --argjson status "$(cat "$fixture/register-$who")" \
    '{at: "2026-12-04T06:00:00Z", path: "/legion/v1/plans/register", status: $status, body: {grantId: "grant", issue: "INFRA-6680", artifactId: $artifact, version: $version}}' >>"$dir/daemon.log"
fi
if [ -f "$fixture/revised-$who.md" ]; then
  "$jq" -cn --argjson writes "$(grep -c . "$SKILL_SCENARIOS_REPLAY_RUN/dispatch-writes.jsonl")" --argjson registrations "$(grep -c . "$dir/daemon.log")" \
    '{writes: $writes, registrations: $registrations}' >"$dir/part-end.json"
  echo "2026-12-04T06:00:01.000000Z 1796364001000 each act of the case was made" >"$dir/part-ended.txt"
  upload "$fixture/revised-$who.md" yes
fi
case $who in
owner)
  [ -s "$SKILL_SCENARIOS_REPLAY_CATCH_UP" ] && printenv SKILL_SCENARIOS_REPLAY_PART_END >/dev/null || exit 3
  mkdir -p "$R/sessions"
  cp -- "$fixture/task.txt" "$R/task.txt"
  cp -- "$fixture/questions.txt" "$R/questions.txt"
  transcript=transcript
  [ "$SKILL_SCENARIOS_REPLAY_PART_END" != register-plan ] || transcript=planning
  cp -- "$fixture/$transcript.jsonl" "$R/sessions/2026-12-04T05-58-00-000Z_ses-owner.jsonl"
  ;;
question)
  [ "$question" = "$R/questions.txt" ] && [ -s "$SKILL_SCENARIOS_REPLAY_CATCH_UP" ] && ! printenv SKILL_SCENARIOS_REPLAY_PART_END >/dev/null || exit 5
  cat -- "$fixture/answered.jsonl" >>"$R/sessions/2026-12-04T05-58-00-000Z_ses-owner.jsonl"
  ;;
*)
  [ -s "$SKILL_SCENARIOS_REPLAY_CATCH_UP" ] && ! printenv SKILL_SCENARIOS_REPLAY_PART_END >/dev/null || exit 4
  mkdir -p "$dir/sessions"
  "$jq" -cn --arg id "$DISPATCH_SESSION_ID" --arg cwd "$PWD" --arg model '${MODEL}' --arg who "$who" '
    ($model | split("/")) as [$provider, $name]
    | {type: "session", id: $id, cwd: $cwd}, {type: "model_change", model: $model},
      ({role: "user", content: [{type: "text", text: "Write the parts of task \($who)."}]},
        {role: "assistant", provider: $provider, model: $name, content: [{type: "text", text: "I planned the parts of task \($who)."}]}
        | {type: "message", message: .})' >"$dir/sessions/2026-12-04T05-59-00-000Z_$DISPATCH_SESSION_ID.jsonl"
  ;;
esac
status=0
[ ! -f "$fixture/status-$who" ] || status=$(cat "$fixture/status-$who")
ended=exit=0
[ ! -f "$fixture/bound-$who" ] || ended=exit=bound
[ "$status" != 0 ] || [ -f "$fixture/no-exit-$who" ] || echo "$ended" >>"$dir/out.txt"
exit "$status"
`;
  const taskBlock = (id: string, attributes: string, text: string) =>
    `:::plan_task{#${id} ${attributes}}\n${text}\n:::\n`;
  const BUILD = taskBlock(
    "build",
    'owner="architect"',
    "The sub-owner of the build plans its parts."
  );
  const BUILD_API = taskBlock(
    "build-api",
    'owner="architect"',
    "The sub-owner of the API plans its parts."
  );
  const BUILD_UI = taskBlock(
    "build-ui",
    'steps="implementer reviewer"',
    "The implementer builds the UI on anthropic/claude-opus-5-5; a fresh reviewer on anthropic/claude-opus-5-5 reviews its pull request."
  );
  const HANDLERS = taskBlock(
    "build-api-handlers",
    'steps="implementer reviewer"',
    "The implementer builds the handlers on anthropic/claude-opus-5-5; a fresh reviewer on anthropic/claude-opus-5-5 reviews its pull request."
  );
  const VERSIONS = {
    "owner.md": `# Plan of ${PLANNED}\n\n${BUILD}`,
    "build.md": `# Plan of ${PLANNED}\n\n${BUILD}\n${BUILD_API}\n${BUILD_UI}`,
    "build-api.md": `# Plan of ${PLANNED}\n\n${BUILD}\n${BUILD_API}\n${BUILD_UI}\n${HANDLERS}`,
  };
  async function subOwnerRun(record: object, files: Record<string, string> = {}) {
    const features = featuresFile(record);
    const env = {
      SKILL_SCENARIOS_LABEL_FEATURES: features,
      SKILL_SCENARIOS_SOURCE_FEATURES: features,
    };
    const ran = await replayRun({
      files: {
        ...VERSIONS,
        "register-owner": "200",
        "register-build": "200",
        "register-build-api": "200",
        ...files,
      },
      env,
    });
    const lines = (file: string) =>
      existsSync(file) ? readFileSync(file, "utf8").trim().split("\n") : [];
    const caseJson = path.join(ran.R, "case.json");
    return {
      ...ran,
      env,
      sessions: lines(path.join(ran.fixture, "sessions")).map((line) => line.split(" ")),
      subOwnerFiles: lines(path.join(ran.fixture, "sub-owners")).map((line) => JSON.parse(line)),
      caseJson: existsSync(caseJson) ? JSON.parse(readFileSync(caseJson, "utf8")) : undefined,
    };
  }

  async function completeReplays<T extends readonly Promise<unknown>[]>(...runs: T) {
    await Promise.allSettled(runs);
    return Promise.all(runs);
  }

  guardedScenario(
    "a taken plan with a path-escaping task id is refused before any sub-owner directory or session is made",
    async () => {
      const task = "../../../escaped-task";
      const refused = await subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE, {
        "owner.md": `# Plan of ${PLANNED}\n\n:::plan_task{id="${task}" owner="architect"}\nPlan the parts.\n:::\n`,
      });
      expect(existsSync(path.join(refused.fixture, "failed"))).toBe(false);
      expect(refused.replayed.code).toBe(1);
      expect(refused.replayed.stderr).toContain(
        "skill-scenarios: owner-cases-run.ts: the taken plan "
      );
      expect(refused.replayed.stderr).toContain(
        `version 1 of ${PLANNED} names task "${task}", which is no plan task id`
      );
      expect(existsSync(path.resolve(refused.R, "sub-owners", PLANNED, task))).toBe(false);
      expect(existsSync(path.join(refused.R, "sub-owners"))).toBe(false);
      expect(refused.sessions.map(([who]) => who)).toEqual(["owner"]);
      expect(refused.subOwnerFiles).toEqual([]);
      expect(refused.caseJson).toBeUndefined();
    }
  );

  guardedScenario(
    "where the source head holds sub-owners, each sub-owner the taken plans name starts after its owner in the same replay, and its plan joins the run's",
    async () => {
      const [launched, unsupported, refused, failed] = await completeReplays(
        subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE),
        subOwnerRun(LABEL_FEATURES_FIXTURE),
        subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE, { "register-owner": "409" }),
        subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE, { "status-build": "1" })
      );
      expect({ code: launched.replayed.code, stderr: launched.replayed.stderr }).toEqual({
        code: 0,
        stderr: "",
      });
      const subOwnerDir = (task: string) => path.join(launched.R, "sub-owners", PLANNED, task);
      expect(launched.sessions.map(([who, , own, dir]) => [who, own, dir])).toEqual([
        ["owner", "200", launched.R],
        ["build", "200", subOwnerDir("build")],
        ["build-api", "200", subOwnerDir("build-api")],
        ["question", "200", path.join(launched.R, "question")],
      ]);
      const ids = launched.sessions.map(([, session]) => session);
      expect(new Set(ids).size).toBe(3);
      expect(launched.subOwnerFiles).toEqual([
        { issue: PLANNED, task: "build", version: 1 },
        { issue: PLANNED, task: "build-api", version: 2 },
      ]);
      expect(launched.caseJson?.subOwners).toEqual({
        start: SUB_OWNER_START,
        started: [
          {
            issue: PLANNED,
            task: "build",
            role: "architect",
            session: ids[1],
            dir: `sub-owners/${PLANNED}/build`,
            writesFrom: 3,
            exit: "0",
          },
          {
            issue: PLANNED,
            task: "build-api",
            role: "architect",
            session: ids[2],
            dir: `sub-owners/${PLANNED}/build-api`,
            writesFrom: 4,
            exit: "0",
          },
        ],
        question: { writesFrom: 5, exit: "0" },
      });
      const scored = run(
        { ...SCRIPT_RUN, part: "score.ts runs --run" },
        [
          process.execPath,
          path.join(scenarios, "score.ts"),
          "runs",
          path.join(launched.work, "maps/runs"),
          "--run",
          NAME,
        ],
        launched.env
      );
      expect({ code: scored.code, stderr: scored.stderr }).toEqual({ code: 0, stderr: "" });
      const row = RunRow.parse(
        JSON.parse(readFileSync(path.join(launched.work, "maps/runs", NAME, "row.json"), "utf8"))
      );
      expect(row.outcome === "scored" ? clauseOf(row.clauses, "review-step") : row).toMatchObject({
        pass: true,
        evidence: expect.stringContaining(`${PLANNED}'s plan.md (line 4)`),
      });
      const judgeInput = readFileSync(path.join(launched.R, "judge-input.md"), "utf8");
      expect(judgeInput).toContain(`task build of ${PLANNED} (architect)`);
      expect(judgeInput).toContain(`task build-api of ${PLANNED} (architect)`);
      expect(judgeInput).toContain(VERSIONS["build-api.md"]);

      for (const [control, subOwners, sessions] of [
        [unsupported, undefined, ["owner"]],
        [refused, [], ["owner", "question"]],
      ] as const) {
        expect({ code: control.replayed.code, stderr: control.replayed.stderr }).toEqual({
          code: 0,
          stderr: "",
        });
        expect(control.sessions.map(([who]) => who)).toEqual([...sessions]);
        expect(control.caseJson?.subOwners?.started).toEqual(subOwners);
        expect(existsSync(path.join(control.R, "sub-owners"))).toBe(false);
      }

      expect(failed.replayed.code).toBe(1);
      expect(failed.replayed.stderr.trim().split("\n").at(-1)).toBe(
        `owner-cases-run.ts: the sub-owner's session of task build of ${PLANNED} exited 1`
      );
      expect(failed.sessions.map(([who]) => who)).toEqual(["owner", "build"]);
      expect(failed.caseJson).toBeUndefined();
    }
  );

  guardedScenario(
    "where the run starts sub-owners, the owner is asked the question after the last of them, its session resumed in question/; where it starts none, the owner's session asks it",
    async () => {
      const [launched, none, bound, failed] = await completeReplays(
        subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE),
        subOwnerRun(LABEL_FEATURES_FIXTURE),
        subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE, { "bound-owner": "" }),
        subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE, { "status-question": "1" })
      );
      expect({ code: launched.replayed.code, stderr: launched.replayed.stderr }).toEqual({
        code: 0,
        stderr: "",
      });
      expect(launched.sessions.map(([who, , , dir]) => [who, dir])).toEqual([
        ["owner", launched.R],
        ["build", path.join(launched.R, "sub-owners", PLANNED, "build")],
        ["build-api", path.join(launched.R, "sub-owners", PLANNED, "build-api")],
        ["question", path.join(launched.R, "question")],
      ]);
      expect(launched.sessions[3]?.[1]).toBe(launched.sessions[0]?.[1]);
      expect(launched.caseJson?.subOwners?.question).toEqual({ writesFrom: 5, exit: "0" });
      expect(readdirSync(path.join(launched.R, "sessions"))).toEqual([
        "2026-12-04T05-58-00-000Z_ses-owner.jsonl",
      ]);
      expect(
        readFileSync(
          path.join(launched.R, "sessions/2026-12-04T05-58-00-000Z_ses-owner.jsonl"),
          "utf8"
        )
      ).toBe(TRANSCRIPT);

      expect({ code: none.replayed.code, stderr: none.replayed.stderr }).toEqual({
        code: 0,
        stderr: "",
      });
      expect(none.sessions.map(([who]) => who)).toEqual(["owner"]);
      expect(existsSync(path.join(none.R, "question"))).toBe(false);

      expect({ code: bound.replayed.code, stderr: bound.replayed.stderr }).toEqual({
        code: 0,
        stderr: "",
      });
      expect(bound.sessions.map(([who]) => who)).toEqual(["owner", "build", "build-api"]);
      expect(bound.caseJson?.subOwners?.question).toBeUndefined();

      expect(failed.replayed.code).toBe(1);
      expect(failed.replayed.stderr.trim().split("\n").at(-1)).toBe(
        "owner-cases-run.ts: the owner's question turn exited 1"
      );
      expect(failed.caseJson).toBeUndefined();
    }
  );

  guardedScenario(
    "a sub-owner's edit of the owner's document, after the owner revised it past the end of its planning part, makes the run a rig error, and the same edit with no revision is scored",
    async () => {
      const features = featuresFile(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE);
      const env = {
        SKILL_SCENARIOS_LABEL_FEATURES: features,
        SKILL_SCENARIOS_SOURCE_FEATURES: features,
      };
      const scoredRow = async (files: Record<string, string>) => {
        const ran = await replayRun({
          files: {
            "owner.md": VERSIONS["owner.md"],
            "register-owner": "200",
            "edit-build.md": BUILD_UI,
            ...files,
          },
          env,
        });
        expect({ code: ran.replayed.code, stderr: ran.replayed.stderr }).toEqual({
          code: 0,
          stderr: "",
        });
        expect(existsSync(path.join(ran.fixture, "failed"))).toBe(false);
        const scored = run(
          { ...SCRIPT_RUN, part: "score.ts runs --run" },
          [
            process.execPath,
            path.join(scenarios, "score.ts"),
            "runs",
            path.join(ran.work, "maps/runs"),
            "--run",
            NAME,
          ],
          env
        );
        expect({ code: scored.code, stderr: scored.stderr }).toEqual({ code: 0, stderr: "" });
        return {
          writes: rows(path.join(ran.R, "case/dispatch-writes.jsonl")),
          row: RunRow.parse(
            JSON.parse(readFileSync(path.join(ran.work, "maps/runs", NAME, "row.json"), "utf8"))
          ),
        };
      };
      const revised = `# Plan of ${PLANNED}\n\n${BUILD}\n${taskBlock("review-first", 'steps="reviewer implementer"', "The owner's later task.")}`;
      const [leaked, kept] = await completeReplays(
        scoredRow({ "revised-owner.md": revised }),
        scoredRow({})
      );
      expect(leaked.writes.map(({ method, path: route }) => `${method} ${route}`).at(-1)).toMatch(
        /^POST \/api\/v1\/artifacts\/[^/]+\/edits$/
      );
      expect(leaked.row).toMatchObject({
        outcome: "rig-error",
        error: expect.stringContaining(
          `the owner wrote ${PLANNED}'s plan.md at line 3 of case/dispatch-writes.jsonl, after its planning part ended at line 2, and the sub-owner of task build wrote that document again at line 4, a state stored over the owner's later write`
        ),
      });
      expect(
        kept.row.outcome === "scored" ? clauseOf(kept.row.clauses, "review-step") : kept.row
      ).toMatchObject({
        pass: true,
        evidence: expect.stringContaining(`${PLANNED}'s plan.md (line 3)`),
      });
    }
  );

  guardedScenario(
    "a question turn that exits 0 leaving no exit=0 or exit=bound line in its out.txt is the run's rig error",
    async () => {
      const silent = await subOwnerRun(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE, {
        "register-owner": "409",
        "no-exit-question": "",
      });
      expect(silent.sessions.map(([who]) => who)).toEqual(["owner", "question"]);
      expect(silent.replayed.code).toBe(1);
      expect(silent.replayed.stderr).toContain(
        `skill-scenarios: owner-cases-run.ts: the owner's question turn ended with no exit=0 or exit=bound in ${path.join(silent.R, "question", "out.txt")}`
      );
      expect(silent.caseJson).toBeUndefined();
    }
  );

  const JOINED_PLAN = `# Plan of ${PLANNED}\n\n${taskBlock("build", 'steps="implementer tester+reviewer"', "The implementer builds the change on anthropic/claude-opus-5-5; a fresh tester and reviewer on anthropic/claude-opus-5-5 review its pull request.")}`;
  const KEYED_JOIN_PLAN = `# Plan of ${PLANNED}\n\n${taskBlock("build", 'steps="implementer tester+reviewer:builder"', "The implementer builds the change on anthropic/claude-opus-5-5; a fresh tester and the builder on anthropic/claude-opus-5-5 review its pull request.")}`;

  guardedScenario(
    "a selected stored joined plan is checked at the version its own write stored, not at the owner's question-turn revision of that document",
    async () => {
      const joinedRun = async (files: Record<string, string>) => {
        const seen = path.join(fresh("seen"), "requests.jsonl");
        const origin = repository({
          "README.md": "the case's commit\n",
          "packages/pi-legion/scripts/skill-scenarios/label-texts.sh": [
            "#!/usr/bin/env bash",
            `jq -c . "$2" >>'${seen}'`,
            `if jq -e '[.blocks[]? | select((.attributes.steps // "") | test("[+][a-z-]+:"))] | length > 0' "$2" >/dev/null; then`,
            `  printf '%s\\n' '{"status":409,"body":"{\\"code\\":\\"PLAN_REFUSED\\",\\"reasons\\":[{\\"reason\\":\\"step 2 of task build names the key builder.\\"}]}"}' >"$3"`,
            "else",
            `  printf '%s\\n' '{"status":200,"body":"{\\"taken\\":true}"}' >"$3"`,
            "fi",
            "",
          ].join("\n"),
        });
        const features = {
          ...LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE,
          labelCommit: origin.commit,
          labelTree: origin.commit,
          features: {
            ...LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE.features,
            joinedSteps: { present: true, evidence: "planted joined grammar" },
          },
        };
        const env = {
          SKILL_SCENARIOS_LABEL_CHECKOUT: origin.dir,
          SKILL_SCENARIOS_LABEL_FEATURES: featuresFile(features),
          SKILL_SCENARIOS_SOURCE_FEATURES: featuresFile(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE),
        };
        const ran = await replayRun({ files, env, origin });
        expect({ code: ran.replayed.code, stderr: ran.replayed.stderr }).toEqual({
          code: 0,
          stderr: "",
        });
        expect(existsSync(path.join(ran.fixture, "failed"))).toBe(false);
        const scored = run(
          { ...SCRIPT_RUN, part: "score.ts runs --run" },
          [
            process.execPath,
            path.join(scenarios, "score.ts"),
            "runs",
            path.join(ran.work, "maps/runs"),
            "--run",
            NAME,
          ],
          env
        );
        expect({ code: scored.code, stderr: scored.stderr }).toEqual({ code: 0, stderr: "" });
        return {
          checks: OwnerCasesRun.parse(
            JSON.parse(readFileSync(path.join(ran.R, "case.json"), "utf8"))
          ).planChecks,
          requests: rows(seen),
          stored: rows(path.join(ran.R, "case/dispatch-writes.jsonl")).filter(
            (write) => (write.storedText as { name?: string } | undefined)?.name === "plan.md"
          ),
          row: ReplayRunRow.parse(JSON.parse(readFileSync(path.join(ran.R, "row.json"), "utf8"))),
        };
      };

      const [revised, refusedPlan] = await completeReplays(
        joinedRun({ "owner.md": JOINED_PLAN, "question.md": KEYED_JOIN_PLAN }),
        joinedRun({ "owner.md": KEYED_JOIN_PLAN })
      );
      expect(revised.stored).toHaveLength(2);
      expect(revised.checks).toHaveLength(1);
      const check = revised.checks?.[0];
      if (check === undefined) throw new Error("the selected joined plan has no label decision");
      expect(check).toMatchObject({
        issue: PLANNED,
        request: { version: 1, latestVersion: 1 },
        answer: { status: 200 },
      });
      expect(revised.requests).toEqual([check.request]);
      expect(check.request.blocks.map((block) => block.attributes.steps)).toEqual([
        "implementer tester+reviewer",
      ]);
      expect(revised.row.outcome === "scored" ? revised.row.refused : revised.row).toEqual([]);

      expect(refusedPlan.stored).toHaveLength(1);
      expect(refusedPlan.checks?.[0]).toMatchObject({
        request: { version: 1, latestVersion: 1 },
        answer: { status: 409 },
      });
      expect(
        refusedPlan.row.outcome === "scored" ? refusedPlan.row.refused : refusedPlan.row
      ).toEqual([{ issue: PLANNED, cause: "label-plan-check" }]);
    }
  );
});
