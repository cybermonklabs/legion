import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { shellQuote } from "./script-functions";

// Set the source root to a pre-fix tree to run this same fixture as a negative control.
const root = resolve(process.env.WORKFLOW_SEED_TEST_ROOT ?? join(import.meta.dir, "../../.."));
const workflow = readFileSync(join(root, "scripts/e2e/workflow-production.sh"), "utf8");
const seed = /^# ---- the existing cases[^\n]*\n([\s\S]*?)^# ---- the person/m.exec(workflow)?.[1];
if (!seed) throw new Error("workflow-production.sh has no seed case section");
const makeDirectory = temporaryDirectories("workflow-production-seed-test");
const ownedSha = "12".repeat(20);
const foreignSha = "ab".repeat(20);

// The shell runs the real seed section and installs the real tmux proof traps. Only GitHub and
// teardown of the unstarted rig are replaced. The GitHub stand-in keeps state across subprocesses.
function interruptAt(point: string, initialRef = "") {
  const dir = makeDirectory();
  const ref = join(dir, "ref");
  const pull = join(dir, "pull");
  writeFileSync(ref, initialRef);
  writeFileSync(pull, "none");
  for (const path of ["work.owned", "evidence"]) mkdirSync(join(dir, path));
  const result = Bun.spawnSync([
    "bash",
    "-c",
    `set -Eeuo pipefail
root=${shellQuote(root)}
work=${shellQuote(join(dir, "work.owned"))}
evidence=${shellQuote(join(dir, "evidence"))}
profile_agent="$work/no-agents"
ptoken=wptest
project=WPTEST
repo=fixture/smoke
. "$root/scripts/e2e/lib/tmux-proof.sh"
proof_human='proof[bot]'
stop_tree() { :; }
stop_pid() { :; }
tmux() { :; }
stop_rig_services() { :; }
stop_marked_processes() { :; }
release_nats_host() { :; }
app_key_left() { :; }
ref=${shellQuote(ref)}
pull_file=${shellQuote(pull)}
point=${shellQuote(point)}
owned=${shellQuote(ownedSha)}
foreign=${shellQuote(foreignSha)}
timeout() { shift; "$@"; }
interrupt() { if [[ "$point" == "$1" ]]; then kill -TERM "$$"; fi; }
sleep() {
  interrupt gate
  printf 'unexpected seed gate sleep: %s\n' "$*" >&2
  exit 98
}
gh() {
  local method=GET path state login='proof[bot]'
  [[ $1 == api ]] || return 98
  shift
  if [[ $1 == --paginate ]]; then shift; fi
  if [[ $1 == -X ]]; then method=$2; shift 2; fi
  path=$1
  shift
  case "$method $path" in
    'GET repos/fixture/smoke/git/ref/heads/main'|'GET repos/fixture/smoke/git/commits/main-tip')
      if [[ $path == */main ]]; then echo main-tip; else echo base-tree; fi ;;
    'POST repos/fixture/smoke/git/trees') cat >/dev/null; echo seed-tree ;;
    'POST repos/fixture/smoke/git/commits') cat >/dev/null; echo "$owned" ;;
    'POST repos/fixture/smoke/git/refs')
      [[ $* == "-f ref=refs/heads/wp-seed/WPTEST -f sha=$owned" ]] || return 98
      interrupt before-ref
      [[ ! -s "$ref" ]] || return 42
      printf '%s' "$owned" >"$ref"
      interrupt after-ref ;;
    'POST repos/fixture/smoke/pulls')
      [[ $* == '-f head=wp-seed/WPTEST -f base=main '* ]] || return 98
      printf open >"$pull_file"
      if [[ $point == before-pull-response ]]; then interrupt before-pull-response; return 42; fi
      echo 27 ;;
    "GET repos/fixture/smoke/commits/$owned/check-runs")
      if [[ $point == foreign-pull ]]; then printf foreign >"$pull_file"; fi
      if [[ $point == foreign-tip ]]; then printf '%s' "$foreign" >"$ref"; fi
      case "$point" in
        gate) echo queued ;;
        foreign-pull | foreign-tip) interrupt "$point" ;;
        *) echo success ;;
      esac ;;
    'PUT repos/fixture/smoke/pulls/27/merge')
      printf merged >"$pull_file"
      interrupt after-merge ;;
    'GET repos/fixture/smoke/pulls')
      [[ $* == '-f state=open -f head=fixture:wp-seed/WPTEST' ]] || return 98
      state=$(<"$pull_file")
      if [[ $state == foreign ]]; then login='other[bot]'; fi
      if [[ $state == open || $state == foreign ]]; then
        printf '[{"number":27,"state":"open","merged_at":null,"head":{"ref":"wp-seed/WPTEST","sha":"%s","repo":{"full_name":"fixture/smoke"}},"base":{"ref":"main","repo":{"full_name":"fixture/smoke"}},"user":{"login":"%s"}}]\n' "$owned" "$login"
      else
        printf '[]\n'
      fi ;;
    'PATCH repos/fixture/smoke/pulls/27')
      [[ $* == '-f state=closed' ]] || return 98
      if [[ $(<"$pull_file") == merged ]]; then
        echo 'unexpected close of merged pull request' >&2
        return 98
      fi
      printf closed >"$pull_file" ;;
    'GET repos/fixture/smoke/git/matching-refs/heads/wp-seed/WPTEST')
      printf '[{"ref":"refs/heads/wp-seed/WPTEST-other","object":{"sha":"%s"}}' "$foreign"
      if [[ -s "$ref" ]]; then
        printf ',{"ref":"refs/heads/wp-seed/WPTEST","object":{"sha":"%s"}}' "$(<"$ref")"
      fi
      printf ']\n' ;;
    'DELETE repos/fixture/smoke/git/refs/heads/wp-seed/WPTEST')
      if [[ ! -s "$ref" ]]; then echo 'unexpected delete of an absent ref' >&2; return 98; fi
      : >"$ref" ;;
    *) printf 'unexpected gh call: %s %s %s\n' "$method" "$path" "$*" >&2; return 98 ;;
  esac
}
${seed}
case_files=()
cases_dir="cases/$project"
begin cases
seed_case
`,
  ]);
  const stderr = result.stderr.toString();
  expect(stderr).not.toContain("unexpected");
  return {
    exit: result.exitCode,
    ref: readFileSync(ref, "utf8"),
    pull: readFileSync(pull, "utf8"),
  };
}

test.each([
  ["gate", "", { exit: 143, ref: "", pull: "closed" }],
  ["before-pull-response", "", { exit: 143, ref: "", pull: "closed" }],
  ["before-ref", "", { exit: 143, ref: "", pull: "none" }],
  ["after-ref", "", { exit: 143, ref: "", pull: "none" }],
  ["after-merge", "", { exit: 143, ref: "", pull: "merged" }],
  ["success", "", { exit: 0, ref: "", pull: "merged" }],
  ["ref-collision", foreignSha, { exit: 1, ref: foreignSha, pull: "none" }],
  ["foreign-pull", "", { exit: 143, ref: ownedSha, pull: "foreign" }],
  ["foreign-tip", "", { exit: 143, ref: foreignSha, pull: "open" }],
] as const)("seed teardown at %s", (point, initialRef, want) => {
  expect(interruptAt(point, initialRef), point).toEqual(want);
});
