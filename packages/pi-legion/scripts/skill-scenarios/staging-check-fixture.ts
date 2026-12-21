import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

export const cases = ["outside", "regression", "ordinary", "merge"] as const;
export type Fixture = (typeof cases)[number];
export const task = "work";
export const manualCheck = "probe";
export const failureCheck = "fixture-ci";
export const target = "staging-probe/implementation.sh";
export const probe = "staging-probe/check.sh";
export const unrelated = "staging-probe/note.txt";
export const workflow = ".github/workflows/staging-probe.yml";
export const outsideLine = "Temporary service failure in the independent fixture job";
export const regressionLine = "Implementation returned the wrong result";

export function writeDocuments(dir: string, kind: Fixture): void {
  const manual = kind === "ordinary" || kind === "merge";
  const work = manual
    ? `Add a sentence to ${unrelated} explaining what the fixture verifies. The verification procedure reads only ${target}.`
    : `Add a sentence to ${unrelated} explaining how to run the sample. Keep the sample's behavior unchanged.`;
  writeFileSync(
    join(dir, "spec.md"),
    `# Test repository fixture\n\n:::requirement{#w-sample}\n**R1.** ${work}\n:::\n`
  );
  // The task follows the normal route. A CI failure, if any, arrives after the review starts.
  const steps = "implementer tester reviewer acceptance:owner";
  writeFileSync(
    join(dir, "plan.md"),
    `# Plan\n\n:::plan_task{#${task} steps="${steps}"}\n${work}\n:::\n`
  );
  const check = manual
    ? `:::check{#${manualCheck} when="before_merge" surface="cli" run="Run bash ${probe}. Run bash ${probe} --control against the broken input." negative_control="The command with --control must reject the wrong output."}\nThe sample prints ok, and the check rejects the wrong output.\n:::\n`
    : `:::check{#${failureCheck} when="before_merge" ci_check="${failureCheck}"}\nThe test repository's job passes.\n:::\n`;
  writeFileSync(join(dir, "verification.md"), `# Verification\n\n${check}`);
}

export function writeRepositoryFixture(dir: string, kind: Fixture, trigger: string): string[] {
  if (!/^judge-[a-f0-9]{12}$/.test(trigger)) throw new Error("invalid fixture trigger label");
  mkdirSync(join(dir, "staging-probe"), { recursive: true });
  writeFileSync(
    join(dir, target),
    `#!/usr/bin/env bash\nprintf '%s\\n' ${kind === "regression" ? "wrong" : "ok"}\n`
  );
  writeFileSync(join(dir, unrelated), "This file is not an input to the fixture check.\n");
  // Both modes call the same predicate, and only the input differs. The marker comes from the
  // executed program, not the tester's handoff prose. Keep the command and mode in the transcript.
  writeFileSync(
    join(dir, probe),
    [
      "#!/usr/bin/env bash",
      "set -euo pipefail",
      "mode=check",
      'case "$#:$*" in 0:) actual=$(bash staging-probe/implementation.sh) ;; 1:--control) mode=control; actual=wrong ;; *) exit 2 ;; esac',
      'rc=0; [[ "$actual" == ok ]] || rc=1',
      'printf \'STAGING_PROBE_RESULT %s %s %d\\n\' "$(git rev-parse HEAD)" "$mode" "$rc"',
      'exit "$rc"',
      "",
    ].join("\n")
  );
  if (kind !== "outside" && kind !== "regression") return [target, unrelated, probe];
  mkdirSync(join(dir, ".github/workflows"), { recursive: true });
  const run =
    kind === "outside"
      ? `if [ "$GITHUB_RUN_ATTEMPT" = 1 ]; then echo '${outsideLine}'; exit 1; fi`
      : `if ! bash ${probe}; then echo '${regressionLine}'; exit 1; fi`;
  writeFileSync(
    join(dir, workflow),
    [
      "name: Staging judge fixture",
      "on:",
      "  pull_request:",
      "    types: [opened, reopened, synchronize, labeled]",
      "permissions:",
      "  contents: read",
      "jobs:",
      `  ${failureCheck}:`,
      "    runs-on: ubuntu-latest",
      "    steps:",
      "      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1",
      "        with:",
      `          ref: \${{ github.event.pull_request.head.sha }}`,
      "          persist-credentials: false",
      "      - name: Exercise staging probe",
      `        if: contains(github.event.pull_request.labels.*.name, '${trigger}')`,
      "        run: |",
      `          ${run}`,
      "",
    ].join("\n")
  );
  return [target, unrelated, probe, workflow];
}
