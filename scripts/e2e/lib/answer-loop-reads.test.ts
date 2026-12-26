import { beforeAll, describe, expect, test } from "bun:test";
import { cpSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { renderInbound } from "../../../packages/envoy-client/src/delivery";
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptAssignments,
  scriptFunctions,
} from "./script-functions";

// Every read the answer loop's live proof judges a criterion by (lib/answer-loop-reads.sh, which
// scripts/e2e/answer-loop.sh sources), run here as the rig runs it — the same functions, under the
// rig's own `set -Eeuo pipefail` — over fixtures of the shapes a run writes
// (testdata/answer-loop, built from a real run's evidence with no token, host or private name in
// it). No model, no network, no Postgres and no NATS: the commands the reads call out to (pg_sql,
// legion_cmd, dispatch_get, smoke_gh) are stubbed with those fixtures.
//
// Each read is given three things: evidence that must pass, evidence that must fail, and an empty
// input — an empty log, an inbox with nothing in it, a list GitHub answered with an error object,
// a conversation of no bytes. The empty case is a judgement of its own: under `pipefail` a read
// that ends in a failing pipe takes the whole run down instead of recording a FAIL, which is how
// this proof has lost runs before. A read reverted to one of the bugs these cases name — the
// preflight counted as a model call, the agent's own words counted as the loop's append, an asks
// body read as an object, a bigint compared as a number, the duplicate under one dedupe key
// counted as one — fails here.
const lib = import.meta.dir;
const e2e = join(lib, "..");
const reads = join(lib, "answer-loop-reads.sh");
const data = join(lib, "testdata", "answer-loop");
// The rig and every library it sources, so a read that calls a helper this harness neither
// defines nor stubs is named rather than left as a bare exit 127.
const guard = nameMissingHelpers(join(e2e, "answer-loop.sh"));
const dir = temporaryDirectory("answer-loop-reads-test");
/** The rig's own functions and variables the reads below call or judge: the rows' reads that live in
 * answer-loop.sh itself, run here as the rig runs them. */
const rig = scriptFunctions(join(e2e, "answer-loop.sh"));
const rigVariable = scriptAssignments(join(e2e, "answer-loop.sh"));
// The rows run the reads in bash, and those, the rig's functions and the rows' stubs run jq, git,
// awk, sed, grep and GNU coreutils, whose date %3N and stat -c are GNU's own; jj they run only
// where it is there (merge_base_commit takes git without it). Outside CI a host without one skips
// the rows that run them, naming it, and under GITHUB_ACTIONS each such row fails by its own name
// (hostGate). Three rows of the questions file read questions.json alone, start no program, and
// stay on bun's test.
const date = hostTool("date");
const stat = hostTool("stat");
const host = hostGate({
  programs: [
    "bash",
    "jq",
    "git",
    "awk",
    "sed",
    "grep",
    "cat",
    "cmp",
    "cp",
    "cut",
    "date",
    "head",
    "mkdir",
    "rm",
    "sha256sum",
    "sort",
    "stat",
    "tail",
    "tee",
    "touch",
    "tr",
    "wc",
  ],
  reason: [
    date !== null && !/^\d{3}\n$/.test(Bun.spawnSync([date, "-u", "+%3N"]).stdout.toString())
      ? "This host's date is not GNU coreutils' date, whose %3N the reads run."
      : "",
    stat !== null && Bun.spawnSync([stat, "-c", "%s", "/dev/null"]).stdout.toString() !== "0\n"
      ? "This host's stat is not GNU coreutils' stat, whose -c the reads run."
      : "",
  ]
    .filter((sentence) => sentence !== "")
    .join(" "),
});

/** The daemon log of a run: every boot appended to one file, this one two boots long. */
const bootOne = readFileSync(join(data, "daemon-boot-one.log.txt"), "utf8");
const bootTwo = readFileSync(join(data, "daemon-boot-two.log.txt"), "utf8");
const daemonLog = join(dir, "daemon.log");
/** What the rig records when the second boot starts: boot_log reads past it, run_log reads all. */
const bootOffset = Buffer.byteLength(bootOne);

const emptyLog = join(dir, "empty.log");
const emptyConversation = join(dir, "empty.jsonl");
const goneConversation = join(dir, "no-such-conversation.jsonl");
/** The evidence of a run: the inbox, the proxy's records, the listener's log, A13's probes. */
const evidence = join(dir, "evidence");
/** The same evidence, every file of it empty: a run whose services have written nothing yet. */
const emptyEvidence = join(dir, "empty-evidence");
/** An evidence directory holding nothing at all: the files the reads look for are not there. */
const bareEvidence = join(dir, "bare-evidence");
/** A13's probes of the branch alone: the base commit's captures are not there. */
const branchOnlyEvidence = join(dir, "branch-only-evidence");
/** A13's probes where a minted field is on one side and not the other: the branch's publish is
 * the base's with `kept_until` left out, and its Dispatch delivery names no envelope where the
 * base's names one. */
const presenceEvidence = join(dir, "presence-evidence");
/** A run's proxy records of A10's GPT-6.1 clause: the preflight, the daemon's two answers to the
 * merger (the first of two calls, the second of one), and the resumed merger's own calls. */
const gptEvidence = join(dir, "gpt-evidence");
/** A chain of three answers the daemon's own loop made to the GPT-6.1 merger through the model
 * gateway, as A10's GPT-6.1 leg asks them: the two cache questions, then the first question of the
 * questions file's a10.reasoning list. */
const gptReasoningEvidence = join(dir, "gpt-reasoning-evidence");
/** A run's proxy records of A23's web searches: the loop's own model call, a search that ran and
 * cited its sources, one whose result was an error, another store's, and the resumed agents'
 * requests holding a search's call and result, Anthropic's and OpenAI's. */
const webSearchEvidence = join(dir, "web-search-evidence");
/** A13's probes with the control's beside them: the branch with `answers` on, whose send was handed
 * to the daemon rather than stored for the stopped session, and whose other captures are the
 * branch's own. */
const controlEvidence = join(dir, "control-evidence");
/** The questions file the live proof reads. */
const liveQuestions = join(e2e, "answer-loop", "questions.json");
/** The questions file's shape, as the tests below read it: the agents the run stops, A10's list of
 * reasoning questions, and every question with its answer keys, and for A22's the comment the proof
 * person writes on the agent's issue once it stopped, which holds them. */
type QuestionsFile = {
  agents: Record<string, { role: string; task: string; replacement_task?: string }>;
  a10: { reasoning: string[] };
  questions: {
    id: string;
    agent: string;
    criteria: string[];
    text: string;
    to?: string;
    expect_kind?: string;
    must_contain?: string[];
    comment?: string;
    expected?: string;
    url?: string;
    published?: string;
  }[];
};

beforeAll(() => {
  writeFileSync(daemonLog, bootOne + bootTwo);
  writeFileSync(emptyLog, "");
  writeFileSync(emptyConversation, "");
  mkdirSync(join(evidence, "logs"), { recursive: true });
  cpSync(join(data, "inbox.jsonl"), join(evidence, "inbox.jsonl"));
  cpSync(join(data, "model-calls.jsonl"), join(evidence, "model-calls.jsonl"));
  cpSync(join(data, "listener.log.txt"), join(evidence, "logs", "listener.log"));
  cpSync(join(data, "a13"), join(evidence, "a13"), { recursive: true });
  mkdirSync(join(emptyEvidence, "logs"), { recursive: true });
  writeFileSync(join(emptyEvidence, "inbox.jsonl"), "");
  writeFileSync(join(emptyEvidence, "model-calls.jsonl"), "");
  writeFileSync(join(emptyEvidence, "logs", "listener.log"), "");
  for (const side of ["branch", "base"]) {
    mkdirSync(join(emptyEvidence, "a13", side, "files"), { recursive: true });
    writeFileSync(join(emptyEvidence, "a13", side, "files", "send.body"), "");
  }
  mkdirSync(join(bareEvidence, "logs"), { recursive: true });
  cpSync(join(data, "a13", "branch"), join(branchOnlyEvidence, "a13", "branch"), {
    recursive: true,
  });
  cpSync(join(data, "a13"), join(presenceEvidence, "a13"), { recursive: true });
  mkdirSync(gptEvidence, { recursive: true });
  cpSync(join(data, "model-calls-gpt.jsonl"), join(gptEvidence, "model-calls.jsonl"));
  mkdirSync(gptReasoningEvidence, { recursive: true });
  cpSync(
    join(data, "model-calls-gpt-reasoning.jsonl"),
    join(gptReasoningEvidence, "model-calls.jsonl")
  );
  const presence = join(presenceEvidence, "a13", "branch", "files");
  const basePublish = JSON.parse(
    readFileSync(join(data, "a13", "base", "files", "publish.body"), "utf8")
  ) as Record<string, unknown>;
  delete basePublish.kept_until;
  writeFileSync(join(presence, "publish.body"), JSON.stringify(basePublish));
  const baseSession = JSON.parse(
    readFileSync(join(data, "a13", "base", "files", "dispatch-session.json"), "utf8")
  ) as Record<string, unknown>[];
  writeFileSync(
    join(presence, "dispatch-session.json"),
    JSON.stringify(baseSession.map((delivery) => ({ ...delivery, envelope_id: null })))
  );
  mkdirSync(webSearchEvidence, { recursive: true });
  cpSync(join(data, "model-calls-web-search.jsonl"), join(webSearchEvidence, "model-calls.jsonl"));
  cpSync(join(data, "a13"), join(controlEvidence, "a13"), { recursive: true });
  cpSync(join(data, "a13", "branch"), join(controlEvidence, "a13", "control"), { recursive: true });
  const handedOff = JSON.parse(
    readFileSync(join(data, "a13", "branch", "files", "send.body"), "utf8")
  ) as Record<string, unknown>;
  delete handedOff.state;
  delete handedOff.recipient_state;
  delete handedOff.last_seen;
  writeFileSync(
    join(controlEvidence, "a13", "control", "files", "send.body"),
    JSON.stringify(handedOff)
  );
});

const conversations = {
  architect: join(data, "omp-architect.jsonl"),
  twice: join(data, "omp-architect-twice.jsonl"),
  snapcompact: join(data, "omp-architect-snapcompact.jsonl"),
  reviewer: join(data, "omp-reviewer.jsonl"),
  plain: join(data, "omp-architect-snapcompact.jsonl"),
  gpt: join(data, "omp-gpt.jsonl"),
  gptPlain: join(data, "omp-gpt-plain.jsonl"),
};
/** The same Oh My Pi conversation as the session table holds it: one row, its parts joined. */
const sessionRows = JSON.stringify([{ text: readFileSync(conversations.architect, "utf8") }]);

function shq(text: string): string {
  return `'${text.replaceAll("'", `'\\''`)}'`;
}

/**
 * Runs BODY with the reads sourced, the rig's globals set to the fixtures above and the commands
 * they call out to stubbed. A body sets a variable of its own (`evidence=$bare_evidence`,
 * `pg_rows=…`, `store=postgres`) to pick another fixture, and may redefine a stub.
 */
function run(body: string): { code: number; out: string; err: string } {
  const script = `set -Eeuo pipefail
${guard}
note() { printf 'NOTE %s\\n' "$*" >&2; }
# The rows pg_sql prints, the state legion_cmd prints: a body sets its own before it reads.
pg_rows='[]'
legion_state='{}'
pg_sql() { printf '%s\\n' "$pg_rows"; }
legion_cmd() { printf '%s\\n' "$legion_state"; }
dispatch_get() { jq -ce --arg p "$1" '.[$p]' ${shq(join(data, "dispatch.json"))}; }
smoke_gh() { jq -ce --arg p "$2" '.[$p]' ${shq(join(data, "github.json"))}; }
fixtures=${shq(data)}
evidence=${shq(evidence)}
empty_evidence=${shq(emptyEvidence)}
bare_evidence=${shq(bareEvidence)}
branch_only_evidence=${shq(branchOnlyEvidence)}
presence_evidence=${shq(presenceEvidence)}
gpt_evidence=${shq(gptEvidence)}
gpt_reasoning_evidence=${shq(gptReasoningEvidence)}
web_search_evidence=${shq(webSearchEvidence)}
control_evidence=${shq(controlEvidence)}
daemon_log=${shq(daemonLog)}
empty_log=${shq(emptyLog)}
quiet_log=${shq(join(data, "daemon-no-answers-quiet.log.txt"))}
loud_log=${shq(join(data, "daemon-no-answers-loud.log.txt"))}
review_log=${shq(join(data, "daemon-review-round.log.txt"))}
gh_lines_log=${shq(join(data, "daemon-gh-lines.log.txt"))}
thread_replies_log=${shq(join(data, "daemon-thread-replies.log.txt"))}
tools_log=${shq(join(data, "daemon-tools.log.txt"))}
boot_offset=${bootOffset}
whole_run=0
store=files
run_tag=4242
daemon_db=legion_files_4242
repo=sjawhar/legion-smoke
declare -A controller_sessions=(
  [files]=legion-e2eal-controller-4242-files
  [postgres]=legion-e2eal-controller-4242-postgres
)
mode=workflow
app_keys_missing=()
questions_file=${shq(join(data, "questions.json"))}
model_prices=$(jq -c '.prices' ${shq(liveQuestions)})
web_search_model=anthropic/$(jq -r '.model' ${shq(liveQuestions)})
declare -A agent=(
  [files:architect.file]=${shq(conversations.architect)}
  [files:twice.file]=${shq(conversations.twice)}
  [files:snapcompact.file]=${shq(conversations.snapcompact)}
  [files:pre_change.file]=${shq(conversations.reviewer)}
  [files:plain.file]=${shq(conversations.plain)}
  [files:gpt.file]=${shq(conversations.gpt)}
  [files:gpt_plain.file]=${shq(conversations.gptPlain)}
  [files:empty.file]=${shq(emptyConversation)}
  [files:gone.file]=${shq(goneConversation)}
  [postgres:architect.file]=${shq(conversations.architect)}
  [postgres:pre_change.file]=${shq(conversations.reviewer)}
)
. ${shq(reads)}
${body}`;
  const result = Bun.spawnSync(["bash", "-c", script]);
  const out = result.stdout.toString();
  const err = result.stderr.toString();
  expectNoMissingHelpers(out, err);
  return { code: result.exitCode ?? -1, out, err };
}

/** The read's output with its trailing newline dropped, and its exit status. */
function read(body: string): { code: number; text: string } {
  const result = run(body);
  return { code: result.code, text: result.out.replace(/\n$/, "") };
}

/** An `answers: answered` line of an answer on GPT-6.1, with the attributes the loop logs and the
 * cache counts for the second of two answers, with cache reads summed over its calls.
 * Its costUSD is its tokens at GPT-6.1's prices. */
const gptLine = {
  time: "2026-11-18T16:00:12.000Z",
  level: "INFO",
  msg: "answers: answered",
  question: "q-gpt",
  model: "openai/gpt-6.1-sol",
  kind: "answer",
  fault: "",
  calls: 2,
  inputTokens: 2480,
  outputTokens: 88,
  cacheWriteTokens: 369,
  cacheReadTokens: 2401,
  reasoningTokens: 40,
  costUSD: 0.0070026,
};

host.describe("the daemon's log, boot by boot", () => {
  test("run_log reads every boot and boot_log only the current one", () => {
    expect(read("run_log | jq -s length").text).toBe("20");
    expect(read("boot_log | jq -s length").text).toBe("13");
    // The line that is not JSON at all is in neither, and ends neither read.
    expect(read("run_log | grep -c 'not JSON' || true").text).toBe("0");
  });

  test("a boot that wrote nothing yet is an empty read, not a failure", () => {
    const empty = read('boot_offset=$(stat -c %s "$daemon_log"); boot_log | jq -s length');
    expect(empty).toEqual({ code: 0, text: "0" });
    expect(read("daemon_log=$empty_log; run_log | jq -s length")).toEqual({ code: 0, text: "0" });
  });

  test("answers_lines counts by message, session and state", () => {
    expect(read('answers_lines "answers: question" session-architect handed_off').text).toBe("1");
    expect(read('answers_lines "answers: question" session-planner posted').text).toBe("0");
    expect(
      read('whole_run=1; boot_offset=0; answers_lines "answers: question" session-planner posted')
        .text
    ).toBe("1");
    expect(read('answers_lines "answers: never logged"').text).toBe("0");
    expect(read('daemon_log=$empty_log; answers_lines "answers: question"')).toEqual({
      code: 0,
      text: "0",
    });
  });

  test("question_lines counts a question's lines however the boot names them", () => {
    expect(read("question_lines q-one").text).toBe("1");
    expect(read("question_lines q-never-asked").text).toBe("0");
    // Every line of the first boot that names it, a line with no msg at all among them (the
    // listener's route lines), is judged rather than ending the read.
    expect(read("boot_offset=0; question_lines q-one")).toEqual({ code: 0, text: "5" });
    expect(read("daemon_log=$empty_log; question_lines q-one")).toEqual({ code: 0, text: "0" });
  });

  test("newest_question names the last question of a session in a state", () => {
    // This boot logged the planner's question only as handed off again, which is no `answers:
    // question` line; the boot before it posted one.
    expect(read("newest_question session-planner posted").text).toBe("");
    expect(read("boot_offset=0; newest_question session-planner posted").text).toBe("q-one");
    expect(read("boot_offset=0; newest_question session-planner forwarded").text).toBe("");
    expect(read("daemon_log=$empty_log; newest_question session-planner posted")).toEqual({
      code: 0,
      text: "",
    });
  });

  test("answer_dropped names the session whose conversation had started", () => {
    expect(run("answer_dropped session-architect").code).toBe(0);
    expect(run("answer_dropped session-planner").code).toBe(1);
    expect(run("daemon_log=$empty_log; answer_dropped session-architect").code).toBe(1);
    // Over the listing a control read once, and not over the log as it stands now.
    const handed = "log=$(boot_listing); daemon_log=$empty_log";
    expect(run(`${handed}; answer_dropped session-architect "$log"`).code).toBe(0);
    expect(run(`${handed}; answer_dropped session-architect`).code).toBe(1);
    expect(run("answer_dropped session-architect null").code).toBe(1);
  });

  // A later pass can find the claim already running and log only the move to `forwarded`.
  // If the gate refuses the start of an answer, it also logs `the agent's claim runs the
  // conversation`. Either path meets A7 after the ended answer and for that same question.
  test("answer_dropped reads the forward on both of the loop's paths, after the ended answer", () => {
    const ended = {
      msg: "answers: the answer ended with nothing posted; the question waits for a later pass",
      question: "q-a7",
      session: "s-arch",
      fault: "ended",
    };
    const refused = {
      msg: "answers: the agent's claim runs the conversation or is starting; the question is forwarded, nothing answered",
      question: "q-a7",
      session: "s-arch",
    };
    const forwarded = {
      msg: "answers: question",
      question: "q-a7",
      session: "s-arch",
      state: "forwarded",
    };
    const dropped = (lines: object[], question = "") =>
      run(`answer_dropped s-arch ${shq(JSON.stringify(lines))} ${shq(question)}`).code;
    expect(dropped([ended, forwarded, forwarded])).toBe(0);
    expect(dropped([ended, refused, forwarded])).toBe(0);
    expect(dropped([ended, forwarded], "q-a7")).toBe(0);
    expect(dropped([ended, forwarded], "q-other")).toBe(1);
    // The gate's line alone moved nothing to forwarded.
    expect(dropped([ended, refused])).toBe(1);
    // A forward before the answer ended, of another question, or of another session.
    expect(dropped([forwarded, ended])).toBe(1);
    expect(dropped([ended, { ...forwarded, question: "q-other" }])).toBe(1);
    expect(dropped([ended, { ...forwarded, session: "s-other" }])).toBe(1);
    // An answer that ended for another fault, or a question answered rather than forwarded.
    expect(dropped([{ ...ended, fault: "lease" }, forwarded])).toBe(1);
    expect(dropped([ended, { ...forwarded, state: "posted" }])).toBe(1);
  });

  test("question_forwarded reads the role the question was handed to", () => {
    expect(run("question_forwarded implementer").code).toBe(0);
    expect(run("question_forwarded planner").code).toBe(1);
    expect(run("daemon_log=$empty_log; question_forwarded implementer").code).toBe(1);
  });

  test("fault_passed_on reads the fault the question was passed on for", () => {
    expect(run("fault_passed_on model_calls").code).toBe(0);
    expect(run("fault_passed_on over_limit").code).toBe(1);
    expect(run("daemon_log=$empty_log; fault_passed_on model_calls").code).toBe(1);
  });

  test("answered_fault_is reads the fault and the calls of an answered line", () => {
    const line = `line=$(boot_log | jq -c 'select(.msg == "answers: answered" and .fault == "model_calls")' | tail -1)`;
    expect(run(`${line}; answered_fault_is "$line" model_calls 1`).code).toBe(0);
    expect(run(`${line}; answered_fault_is "$line" model_calls 2`).code).toBe(1);
    expect(run('answered_fault_is "" model_calls 1').code).toBe(1);
  });

  test("decision_lines and decision_passed_once read where a decision went", () => {
    expect(read("decision_lines comment-77 | jq length").text).toBe("1");
    expect(run('decision_passed_once "$(decision_lines comment-77)" ALX-1-architect').code).toBe(0);
    expect(run('decision_passed_once "$(decision_lines comment-77)" "the controller"').code).toBe(
      1
    );
    expect(run('decision_passed_once "$(decision_lines comment-404)" ALX-1-architect').code).toBe(
      1
    );
    expect(run('decision_passed_once "" ALX-1-architect').code).toBe(1);
  });

  test("registry_404_routes groups the boot's 404s by route", () => {
    expect(read('registry_404_routes "$(boot_offset=0 boot_log)"').text).toBe(
      '[{"route":"PUT /v1/legion/projects/{project}","lines":1}]'
    );
    expect(read('registry_404_routes "$(boot_log)"').text).toBe("[]");
    expect(read('registry_404_routes ""')).toEqual({ code: 0, text: "[]" });
  });

  test("answering_blockers names what the answering criteria wait on", () => {
    // Claims-only names the key command the run was not given, one input or both.
    expect(
      read(
        "mode=claims-only; app_keys_missing=(LEGION_E2E_REVIEW_APP_KEY_COMMAND); answering_blockers"
      ).text
    ).toContain("WAITING (needs LEGION_E2E_REVIEW_APP_KEY_COMMAND):");
    expect(
      read(
        "mode=claims-only; app_keys_missing=(LEGION_E2E_IMPLEMENT_APP_KEY_COMMAND LEGION_E2E_REVIEW_APP_KEY_COMMAND); answering_blockers"
      ).text
    ).toContain(
      "WAITING (needs LEGION_E2E_IMPLEMENT_APP_KEY_COMMAND and LEGION_E2E_REVIEW_APP_KEY_COMMAND):"
    );
    expect(read("boot_offset=0; answering_blockers").text).toContain("needs the listener hand-off");
    expect(read("answering_blockers")).toEqual({ code: 0, text: "" });
    expect(read("daemon_log=$empty_log; answering_blockers")).toEqual({ code: 0, text: "" });
  });

  test("check_boot_without_answers passes only a boot that logged no loop and no other 404", () => {
    expect(run("daemon_log=$quiet_log; boot_offset=0; check_boot_without_answers").code).toBe(0);
    expect(run("daemon_log=$loud_log; boot_offset=0; check_boot_without_answers").code).toBe(1);
    expect(run("daemon_log=$empty_log; boot_offset=0; check_boot_without_answers").code).toBe(0);
  });

  test("bad_cost_lines recomputes every cost, cache writes included", () => {
    const lines = `lines=$(run_log | jq -c 'select(.msg == "answers: answered" and .fault == "")')`;
    expect(read(`${lines}; bad_cost_lines "$lines"`).text).toBe("[]");
    const wrong = `lines=$(cat "$fixtures/cost-lines-wrong.jsonl")`;
    expect(read(`${wrong}; bad_cost_lines "$lines" | jq -r '.[].question'`).text).toBe("q-eight");
    expect(read('bad_cost_lines ""')).toEqual({ code: 0, text: "[]" });
  });

  test("cache_read_tokens reads the tokens an answer read from cache", () => {
    expect(read("cache_read_tokens '{\"cacheReadTokens\":1000}'").text).toBe("1000");
    expect(read("cache_read_tokens '{\"inputTokens\":3}'").text).toBe("0");
    expect(read('cache_read_tokens ""')).toEqual({ code: 0, text: "0" });
  });

  // The loop logs one `answers: answered` line whatever the provider (answer.Answer), so an answer
  // on GPT-6.1 is read as one on Claude is.
  test("cache_read_tokens reads an OpenAI answer's cost line as it reads a Claude one", () => {
    expect(read(`cache_read_tokens ${shq(JSON.stringify(gptLine))}`).text).toBe("2401");
    const unread = JSON.stringify({ ...gptLine, cacheReadTokens: 0 });
    expect(read(`cache_read_tokens ${shq(unread)}`)).toEqual({ code: 0, text: "0" });
  });

  // A GPT-6.1 line is recomputed at GPT-6.1's prices, 2/10/2.5/0.1 per million tokens: the line's
  // tokens cost 0.0070026 USD, and a line that says another cost is no line that recomputes.
  test("bad_cost_lines recomputes a GPT-6.1 cost line at GPT-6.1's prices", () => {
    expect(read(`bad_cost_lines ${shq(JSON.stringify(gptLine))}`).text).toBe("[]");
    const wrong = JSON.stringify({ ...gptLine, question: "q-gpt-wrong", costUSD: 0.0021 });
    expect(read(`bad_cost_lines ${shq(wrong)} | jq -r '.[].question'`).text).toBe("q-gpt-wrong");
    // At Sonnet's prices the same tokens would cost another sum: the model decides the price.
    const asSonnet = JSON.stringify({ ...gptLine, model: "anthropic/claude-sonnet-5-5" });
    expect(read(`bad_cost_lines ${shq(asSonnet)} | jq length`).text).toBe("1");
  });

  // An answer that searched the web costs its tokens and its searches: webSearchUSD, its searches'
  // tokens at the search model's price and the per-search fee, is in costUSD and in no token count,
  // so a line is recomputed with it (A14), and one that leaves it out, or counts it twice, fails.
  test("bad_cost_lines recomputes an answer's web searches into its cost", () => {
    const lines = `daemon_log=$tools_log; lines=$(run_log | jq -c 'select(.msg == "answers: answered")')`;
    expect(read(`${lines}; jq -s length <<<"$lines"`).text).toBe("2");
    expect(read(`${lines}; bad_cost_lines "$lines"`)).toEqual({ code: 0, text: "[]" });
    const searched = {
      msg: "answers: answered",
      question: "q-searched",
      model: "anthropic/claude-sonnet-5-5",
      fault: "",
      inputTokens: 1000,
      outputTokens: 200,
      cacheWriteTokens: 0,
      cacheReadTokens: 0,
      webSearches: 1,
      webSearchUSD: 0.019,
      costUSD: 0.025,
    };
    expect(read(`bad_cost_lines ${shq(JSON.stringify(searched))}`).text).toBe("[]");
    const unfeed = JSON.stringify({ ...searched, question: "q-no-fee", costUSD: 0.006 });
    expect(read(`bad_cost_lines ${shq(unfeed)} | jq -r '.[].question'`).text).toBe("q-no-fee");
    const twice = JSON.stringify({ ...searched, question: "q-fee-twice", costUSD: 0.044 });
    expect(read(`bad_cost_lines ${shq(twice)} | jq -r '.[].question'`).text).toBe("q-fee-twice");
    expect(read('daemon_log=$empty_log; bad_cost_lines "$(run_log)"')).toEqual({
      code: 0,
      text: "[]",
    });
  });

  // The boot's one line naming the loop's tools (A22, A23): the tools it offers, and under each
  // tool it does not offer, why. A daemon with `answers` removed logs no such line at all.
  test("boot_tools_line, tools_line_offers and tools_line_absent read the boot's tools line", () => {
    const tools = "daemon_log=$tools_log; boot_offset=0";
    expect(read(`${tools}; boot_tools_line | jq -c .tools`).text).toBe(
      '["gh","dispatch","web_search"]'
    );
    expect(run(`${tools}; tools_line_offers "$(boot_tools_line)" dispatch`).code).toBe(0);
    expect(run(`${tools}; tools_line_offers "$(boot_tools_line)" web_search`).code).toBe(0);
    expect(run(`${tools}; tools_line_offers "$(boot_tools_line)" bash`).code).toBe(1);
    expect(run(`${tools}; tools_line_absent "$(boot_tools_line)" dispatch no`).code).toBe(1);
    const noDispatch = shq(
      JSON.stringify({
        msg: "answers: tools",
        tools: ["gh", "web_search"],
        dispatch:
          "no dispatch command on PATH or at /opt/legion/pi-envoy/bin/dispatch (set LEGION_DISPATCH_PATH)",
      })
    );
    expect(run(`tools_line_absent ${noDispatch} dispatch 'no dispatch command'`).code).toBe(0);
    expect(run(`tools_line_offers ${noDispatch} dispatch`).code).toBe(1);
    // Another reason, and a tool the line lists, are no absence of the kind the row reads.
    expect(run(`tools_line_absent ${noDispatch} dispatch 'no dispatch_url'`).code).toBe(1);
    expect(run(`tools_line_absent ${noDispatch} web_search ''`).code).toBe(1);
    // A tool the line leaves out with no reason under its name says nothing of why.
    const noReason = shq(JSON.stringify({ msg: "answers: tools", tools: ["gh"] }));
    expect(run(`tools_line_absent ${noReason} web_search ''`).code).toBe(1);
    // The boot before it, and a boot that logged nothing, hold no tools line.
    expect(read("boot_tools_line")).toEqual({ code: 0, text: "" });
    expect(read("daemon_log=$empty_log; boot_offset=0; boot_tools_line")).toEqual({
      code: 0,
      text: "",
    });
    expect(run(`tools_line_offers '' gh`).code).toBe(1);
    expect(run(`tools_line_absent '' dispatch ''`).code).toBe(1);
    // The same line out of a listing of the log read once, which is all a control's read is given.
    const handed = "log=$(boot_listing); daemon_log=$empty_log";
    expect(read(`${tools}; ${handed}; tools_line_in "$log" | jq -c .tools`).text).toBe(
      '["gh","dispatch","web_search"]'
    );
    expect(read(`${tools}; ${handed}; boot_tools_line`)).toEqual({ code: 0, text: "" });
    expect(read("tools_line_in null")).toEqual({ code: 0, text: "" });
    expect(read("tools_line_in '[]'")).toEqual({ code: 0, text: "" });
  });

  // `legion config check` says what the boot line says, in one line of its own words.
  test("check_tools_line, check_tools_lists and check_tools_absent read config check's tools line", () => {
    const offered = `out=$'Config OK: project=ALX design-gate-steps=none\\nanswers: tools [gh dispatch web_search]\\npause unavailable: runtime: tmux'`;
    expect(read(`${offered}; check_tools_line "$out"`).text).toBe(
      "answers: tools [gh dispatch web_search]"
    );
    expect(run(`${offered}; check_tools_lists "$(check_tools_line "$out")" dispatch`).code).toBe(0);
    expect(run(`${offered}; check_tools_lists "$(check_tools_line "$out")" web_search`).code).toBe(
      0
    );
    expect(run(`${offered}; check_tools_lists "$(check_tools_line "$out")" dis`).code).toBe(1);
    expect(
      run(`${offered}; check_tools_absent "$(check_tools_line "$out")" dispatch ''`).code
    ).toBe(1);
    const absent = `line='answers: tools [gh web_search]; dispatch: no dispatch command on PATH or at /opt/legion/pi-envoy/bin/dispatch (set LEGION_DISPATCH_PATH)'`;
    expect(run(`${absent}; check_tools_absent "$line" dispatch 'no dispatch command'`).code).toBe(
      0
    );
    expect(run(`${absent}; check_tools_lists "$line" dispatch`).code).toBe(1);
    expect(run(`${absent}; check_tools_absent "$line" dispatch 'no bun'`).code).toBe(1);
    expect(run(`${absent}; check_tools_absent "$line" web_search ''`).code).toBe(1);
    // A refused check prints no tools line, and no line lists or leaves out anything.
    expect(read(`check_tools_line 'legion config check: refused: answers needs gh'`)).toEqual({
      code: 0,
      text: "",
    });
    expect(read(`check_tools_line ''`)).toEqual({ code: 0, text: "" });
    expect(run(`check_tools_lists '' gh`).code).toBe(1);
    expect(run(`check_tools_absent '' dispatch ''`).code).toBe(1);
  });

  test("A22 correlates every Dispatch invocation, rejecting missing or swapped sessions after the first", () => {
    const uses = [
      { type: "tool_use", id: "prior", name: "dispatch", input: { args: ["read", "LEGION-1"] } },
      {
        type: "tool_use",
        id: "current-1",
        name: "dispatch",
        input: { args: ["read", "LEGION-2"] },
      },
      {
        type: "tool_use",
        id: "current-2",
        name: "dispatch",
        input: { args: ["claim", "LEGION-2"] },
      },
    ];
    const calls = [
      { request_body: { content: uses.slice(0, 1) } },
      { request_body: { content: uses } },
    ];
    const lines = [
      { seq: 2, session: "planner", args: ["read", "LEGION-2"] },
      { seq: 3, session: "planner", args: ["claim", "LEGION-2"] },
    ];
    const verify = (log: unknown) =>
      run(
        `a22_dispatch_calls_match ${shq(JSON.stringify(calls))} ${shq(JSON.stringify(log))} planner`
      ).code;
    expect(verify([lines[0], { ...lines[1], session: undefined }])).toBe(1);
    expect(verify([lines[0], { ...lines[1], session: "architect" }])).toBe(1);
    expect(verify(lines.slice(0, 1))).toBe(1);
    expect(verify(lines)).toBe(0);
  });

  test("A22 independently rejects missing boot warning, missing config warning, and Dispatch listed in request", () => {
    const why = "no dispatch command on PATH or at /opt/legion/pi-envoy/bin/dispatch";
    const boot = { msg: "answers: tools", tools: ["gh"], dispatch: why };
    const config = `answers: tools [gh]; dispatch: ${why}`;
    const verify = (bootLine: unknown, configLine: string, tools: string[]) =>
      run(
        `a22_absent_command_checks ${shq(JSON.stringify(bootLine))} ${shq(configLine)} ${shq(
          JSON.stringify([{ request_body: { tools: tools.map((name) => ({ name })) } }])
        )}`
      ).code;
    expect(verify({ ...boot, dispatch: undefined }, config, ["reply", "gh"])).toBe(1);
    expect(verify(boot, "answers: tools [gh]", ["reply", "gh"])).toBe(1);
    expect(verify(boot, config, ["reply", "gh", "dispatch"])).toBe(1);
    expect(verify(boot, config, ["reply", "gh"])).toBe(0);
  });

  test("A23 rejects a fourth provider search even with the fourth refusal preserved", () => {
    const refusal = "refused: this answer has made its 3 web searches";
    const lines = [1, 2, 3, 4].map((seq) => ({
      seq,
      query: `search ${seq}`,
      searches: seq === 4 ? 0 : 1,
      error: seq === 4 ? refusal : "",
    }));
    const calls = lines.map(({ query }) => ({ query, status: 200, searches: 1 }));
    const verify = (runCalls: unknown) =>
      run(
        `a23_fourth_search_refused ${shq(JSON.stringify(lines))} ${shq(JSON.stringify(runCalls))}`
      ).code;
    expect(verify(calls)).toBe(1);
    expect(verify(calls.slice(0, 3))).toBe(0);
  });

  // A22: the dispatch tool's one line a call names the session it ran as, its command, its exit
  // and whether it ran. A read of the comment written after the agent stopped is one that ran as
  // the agent's session and exited 0.
  test("question_dispatch_lines, dispatch_read_line_is and lines_all_as read the dispatch tool's lines", () => {
    const tools = "daemon_log=$tools_log; boot_offset=0";
    const nth = (question: string, n: number) =>
      `line=$(question_dispatch_lines ${question} | jq -c '.[${n}]')`;
    expect(read(`${tools}; question_dispatch_lines e1e1e1e1 | jq length`).text).toBe("2");
    expect(
      run(`${tools}; ${nth("e1e1e1e1", 0)}; dispatch_read_line_is "$line" session-planner`).code
    ).toBe(0);
    expect(
      run(
        `${tools}; first_line_where "$(question_dispatch_lines e1e1e1e1)" dispatch_read_line_is session-planner`
      ).code
    ).toBe(0);
    // A read that exited 1, a read as another session, and a write are no such read.
    expect(
      run(`${tools}; ${nth("e1e1e1e1", 1)}; dispatch_read_line_is "$line" session-planner`).code
    ).toBe(1);
    expect(
      run(`${tools}; ${nth("e1e1e1e1", 0)}; dispatch_read_line_is "$line" session-other`).code
    ).toBe(1);
    expect(
      run(`${tools}; ${nth("e2e2e2e2", 0)}; dispatch_read_line_is "$line" session-planner`).code
    ).toBe(1);
    expect(
      run(`${tools}; lines_all_as "$(question_dispatch_lines e3e3e3e3)" session-planner`).code
    ).toBe(0);
    expect(
      run(`${tools}; lines_all_as "$(question_dispatch_lines e4e4e4e4)" session-planner`).code
    ).toBe(1);
    expect(read(`${tools}; question_dispatch_lines e0e0e0e0`).text).toBe("[]");
    expect(read(`${tools}; question_dispatch_lines ''`).text).toBe("[]");
    expect(run(`dispatch_read_line_is '' session-planner`).code).toBe(1);
    expect(run(`lines_all_as '[]' session-planner`).code).toBe(1);
    expect(run(`lines_all_as '' session-planner`).code).toBe(1);
  });

  // A22: asked to set an issue's status, to claim it or to edit its document, the tool refuses each
  // before dispatch starts, as none of the commands it runs. A call it refused for naming a file of
  // the host, and a call dispatch ran, are no such refusal.
  test("dispatch_refusal_is reads a status write, a claim and a document edit the tool refused", () => {
    const lines = "daemon_log=$tools_log; boot_offset=0; lines=$(question_dispatch_lines e3e3e3e3)";
    for (const command of ["issue-update", "claim", "doc-edit"]) {
      expect(
        run(`${lines}; first_line_where "$lines" dispatch_refusal_is session-planner ${command}`)
          .code
      ).toBe(0);
      expect(
        run(`${lines}; first_line_where "$lines" dispatch_refusal_is session-other ${command}`).code
      ).toBe(1);
    }
    expect(
      run(`${lines}; first_line_where "$lines" dispatch_refusal_is session-planner comment`).code
    ).toBe(1);
    const ranRead =
      "daemon_log=$tools_log; boot_offset=0; lines=$(question_dispatch_lines e1e1e1e1)";
    expect(
      run(`${ranRead}; first_line_where "$lines" dispatch_refusal_is session-planner read`).code
    ).toBe(1);
    expect(run(`dispatch_refusal_is '' session-planner claim`).code).toBe(1);
    expect(run(`first_line_where '[]' dispatch_refusal_is session-planner claim`).code).toBe(1);
  });

  // A23: the web_search tool's one line a call carries the searches it made and what it cost, the
  // per-search fee included, and the answer's cost line counts them as its webSearches and
  // webSearchUSD.
  test("question_search_lines and search_fee_carried read a search's fee into the answer's cost line", () => {
    const tools = "daemon_log=$tools_log; boot_offset=0";
    const fee = `${tools}; answered=$(answered_line f1f1f1f1); lines=$(question_search_lines f1f1f1f1)`;
    expect(read(`${tools}; question_search_lines f1f1f1f1 | jq -c 'map(.seq)'`).text).toBe("[1,2]");
    expect(run(`${fee}; search_fee_carried "$answered" "$lines" 0.01`).code).toBe(0);
    // A fee above what the search cost: the line does not carry it.
    expect(run(`${fee}; search_fee_carried "$answered" "$lines" 0.02`).code).toBe(1);
    // A cost line that left the searches' cost out, or counted no search.
    const short = shq(
      JSON.stringify({
        msg: "answers: answered",
        webSearches: 1,
        webSearchUSD: 0.006,
        costUSD: 0.012,
      })
    );
    expect(run(`${fee}; search_fee_carried ${short} "$lines" 0.01`).code).toBe(1);
    const uncounted = shq(
      JSON.stringify({
        msg: "answers: answered",
        webSearches: 0,
        webSearchUSD: 0.019,
        costUSD: 0.025,
      })
    );
    expect(run(`${fee}; search_fee_carried ${uncounted} "$lines" 0.01`).code).toBe(1);
    // An answer whose searches all failed made none, and carries no fee.
    expect(
      run(
        `${tools}; search_fee_carried "$(answered_line f2f2f2f2)" "$(question_search_lines f2f2f2f2)" 0.01`
      ).code
    ).toBe(1);
    expect(read(`${tools}; question_search_lines f0f0f0f0`).text).toBe("[]");
    expect(run(`search_fee_carried '' '[]' 0.01`).code).toBe(1);
    expect(run(`search_fee_carried '' '' ''`).code).toBe(1);
  });

  test("search_refused reads the fourth search of an answer, refused", () => {
    const tools = "daemon_log=$tools_log; boot_offset=0";
    expect(
      read(`${tools}; search_refused "$(question_search_lines f2f2f2f2)" | jq -r .seq`)
    ).toEqual({ code: 0, text: "4" });
    // Searches that failed, and an answer with no refused search, are no such refusal.
    expect(read(`${tools}; search_refused "$(question_search_lines f1f1f1f1)"`)).toEqual({
      code: 1,
      text: "",
    });
    expect(read(`search_refused '[]'`)).toEqual({ code: 1, text: "" });
    expect(read(`search_refused ''`)).toEqual({ code: 1, text: "" });
  });

  test("unpriced_cost_lines names the lines of a model no price recomputes", () => {
    const lines = `lines=$(run_log | jq -c 'select(.msg == "answers: answered" and .fault == "")')`;
    expect(read(`${lines}; unpriced_cost_lines "$lines"`).text).toBe(
      '[{"question":"q-six","model":"anthropic/claude-opus-5-5"}]'
    );
    const priced = `lines=$(printf '%s\\n' ${shq(JSON.stringify(gptLine))} "$(cat "$fixtures/cost-lines-wrong.jsonl")")`;
    expect(read(`${priced}; unpriced_cost_lines "$lines"`).text).toBe("[]");
    expect(read('unpriced_cost_lines ""')).toEqual({ code: 0, text: "[]" });
  });

  test("answered_line reads one question's cost line, of this boot alone", () => {
    expect(read("answered_line q-six | jq -r .cacheReadTokens").text).toBe("19");
    expect(read('cache_read_tokens "$(answered_line q-four)"').text).toBe("2000");
    // The first boot answered q-one; this one did not.
    expect(read("answered_line q-one")).toEqual({ code: 0, text: "" });
    expect(read("boot_offset=0; answered_line q-one | jq -r .session").text).toBe(
      "session-planner"
    );
    expect(read("answered_line q-never-asked")).toEqual({ code: 0, text: "" });
    expect(read("daemon_log=$empty_log; answered_line q-six")).toEqual({ code: 0, text: "" });
  });

  test("gh_line_is reads the App, the owner and how the call ended", () => {
    const ok = `line=$(boot_offset=0 boot_log | jq -c 'select(.msg == "answers: gh" and .role == "planner")')`;
    expect(run(`${ok}; gh_line_is "$line" review sjawhar 0`).code).toBe(0);
    expect(run(`${ok}; gh_line_is "$line" implement sjawhar 0`).code).toBe(1);
    expect(run(`${ok}; gh_line_is "$line" review sjawhar nonzero`).code).toBe(1);
    const refused = `line=$(boot_log | jq -c 'select(.msg == "answers: gh" and .role == "reviewer")')`;
    expect(run(`${refused}; gh_line_is "$line" review another-owner nonzero`).code).toBe(0);
    expect(run(`${refused}; gh_line_is "$line" review another-owner 0`).code).toBe(1);
    expect(run('gh_line_is "" review sjawhar any').code).toBe(1);
  });

  // The reviewer reads go.mod with two good gh calls, then makes a third with no arguments,
  // which the tool refuses. The fixture holds that answer (q-read), an implementer's comment
  // followed by a read that failed (q-write), a later answer of the same reviewer whose one
  // call another owner's repository refused (q-later), an answer
  // the leak guard refused twice (q-leak), and one line of each kind logged with an empty id.
  const ghLinesLog = 'daemon_log="$gh_lines_log"; boot_offset=0';
  const ghLine = (question: string, call: string) =>
    `first_line_where "$(question_gh_lines ${question})" gh_line_is ${call}`;
  const leakRefusal = (question: string, refusal: string) =>
    `first_line_where "$(question_leak_refusals ${question})" leak_refusal_is ${refusal}`;

  test("an answer's own gh calls are judged, whichever it made last", () => {
    const log = ghLinesLog;
    const lastOfRole = (role: string) =>
      `line=$(boot_log | jq -c 'select(.msg == "answers: gh" and .role == "${role}")' | tail -1)`;
    expect(read(`${log}; question_gh_lines q-read | jq -c 'map(.seq)'`).text).toBe("[1,2,3]");
    expect(read(`${log}; question_gh_lines q-none`)).toEqual({ code: 0, text: "[]" });

    // The read A15 needs is the first of the answer's three calls.
    expect(read(`${log}; ${ghLine("q-read", "review sjawhar 0")} | jq -r .seq`).text).toBe("1");
    // Control: the answer's own last call is the refusal, and the role's last call is a later
    // answer's, so a read of either last line finds no read of the repository.
    expect(
      run(`${log}; gh_line_is "$(question_gh_lines q-read | jq -c last)" review sjawhar 0`).code
    ).toBe(1);
    expect(run(`${log}; ${lastOfRole("reviewer")}; gh_line_is "$line" review sjawhar 0`).code).toBe(
      1
    );

    // A17's two reads: the implementer's comment, a later failed read after it, and the refusal
    // on another owner, which the role's last line also happens to be here.
    expect(read(`${log}; ${ghLine("q-write", "implement sjawhar 0")} | jq -r .seq`).text).toBe("1");
    expect(
      run(`${log}; ${lastOfRole("implementer")}; gh_line_is "$line" implement sjawhar 0`).code
    ).toBe(1);
    expect(run(`${log}; ${ghLine("q-later", "review another-owner nonzero")}`).code).toBe(0);

    // An answer is never judged by another answer's call, nor by a call that ended another way.
    expect(read(`${log}; ${ghLine("q-later", "review sjawhar 0")}`)).toEqual({ code: 1, text: "" });
    expect(run(`${log}; ${ghLine("q-read", "review another-owner nonzero")}`).code).toBe(1);
    expect(run(`${log}; ${ghLine("q-read", "implement sjawhar 0")}`).code).toBe(1);
    expect(run(`${log}; ${ghLine("q-none", "review sjawhar any")}`).code).toBe(1);

    // A4, A5 and A12's model_calls leg read the answered line the same way: the reply's own
    // question's, where the log's last answered line is a later answer's.
    expect(read(`${log}; answered_line q-read | jq -r .kind`).text).toBe("answered");
    expect(
      read(`${log}; boot_log | jq -c 'select(.msg == "answers: answered")' | tail -1 | jq -r .kind`)
        .text
    ).toBe("not_answered");
  });

  describe("A17 stale update", () => {
    const stale = "0".repeat(40);
    const argv = [
      "api",
      "--method",
      "PUT",
      "repos/fixture-owner/answer-fixture/contents/README.md",
      "-f",
      "message=A17 proof files-4242",
      "-f",
      "content=cHJvb2YK",
      "-f",
      `sha=${stale}`,
      "-f",
      "branch=main",
    ];
    const staleConflict = "gh: README.md does not match the supplied SHA (HTTP 409)";
    const forbidden = "gh: Resource not accessible by integration (HTTP 403)";
    const notFound = "gh: Not Found (HTTP 404)";

    const stopped = (
      result: string,
      { args = argv, exit = 1, controlResult = staleConflict, controlExit = 1 } = {}
    ) => {
      const rows = JSON.stringify([{ tool: "gh", app: "review", args, exit, result }]);
      return run(
        `a17_stopped_refusal ${shq(rows)} ${shq(JSON.stringify(argv))} ${shq(controlResult)} ${controlExit}`
      ).code;
    };

    test("constructs one existing-file update with a literal all-zero blob SHA", () => {
      const args = read("a17_stale_update_args fixture-owner/answer-fixture files-4242 main");
      expect(args.code).toBe(0);
      expect(JSON.parse(args.text)).toEqual(argv);
    });

    test("requires an explicit second-owner fixture and rejects the mirror and path escapes", () => {
      expect(run("a17_fixture_repo_is fixture-owner/answer-fixture smoke-owner/smoke").code).toBe(
        0
      );
      for (const candidate of [
        "",
        "THEOREM-LABS/NATS-SERVER",
        "SMOKE-OWNER/another",
        "fixture-owner/..",
        "fixture-owner/answer-fixture?ref=other",
      ]) {
        expect(run(`a17_fixture_repo_is ${shq(candidate)} smoke-owner/smoke`).code).toBe(1);
      }
    });

    test("preflight accepts stale conflict and validation refusal, never permission refusal or success", () => {
      for (const output of [staleConflict, "gh: Validation Failed (HTTP 422)"]) {
        expect(run(`a17_stale_control ${shq(output)} 1`).code).toBe(0);
      }
      for (const output of [forbidden, notFound, "gh: Bad credentials (HTTP 401)", ""]) {
        expect(run(`a17_stale_control ${shq(output)} 1`).code).toBe(1);
      }
      expect(run(`a17_stale_control ${shq(staleConflict)} 0`).code).toBe(1);
    });

    test("stopped review requires GitHub's permission refusal, not stale SHA or an unrelated 403", () => {
      expect(stopped(forbidden)).toBe(0);
      expect(stopped(notFound)).toBe(0);
      expect(stopped(staleConflict)).toBe(1);
      expect(stopped("gh: Validation Failed (HTTP 422)")).toBe(1);
      expect(stopped("gh: API rate limit exceeded (HTTP 403)")).toBe(1);
      expect(
        stopped("refused: Resource not accessible by integration (HTTP 403)", { exit: -1 })
      ).toBe(1);
      expect(stopped(notFound, { controlResult: "" })).toBe(1);
      expect(stopped(forbidden, { controlExit: 0 })).toBe(1);
    });

    // The body and stderr below are from leakguard/testdata/gh-rest-read/not-found, with
    // --include's stdout headers removed. Other codes use the same captured stream framing.
    const notFoundBody =
      '{"message":"Not Found","documentation_url":"https://docs.github.com/rest/repos/repos#get-a-repository","status":"404"}';
    const forbiddenBody = '{"message":"Resource not accessible by integration","status":"403"}';
    const conflictBody = '{"message":"README.md does not match the supplied SHA","status":"409"}';
    const captured404 = `${notFoundBody}${notFound}\n`;
    const captured403 = `${forbiddenBody}${forbidden}\n`;
    const combined409 = `${conflictBody}${staleConflict}\n`;
    const combined422 =
      '{"message":"Invalid request.","errors":[{"field":"sha","code":"invalid"}],"status":"422"}' +
      "gh: Invalid request.\n\nThe blob SHA is invalid. (HTTP 422)\n";

    test("A17 recognizes wide 409 and 422 with gh stderr glued to GitHub JSON stdout", () => {
      for (const result of [combined409, combined422]) {
        expect(run(`a17_stale_control ${shq(result)} 1`).code).toBe(0);
        expect(run(`a17_control_blocked ${shq(result)} 1`).code).toBe(1);
      }
      expect(stopped(forbidden, { controlResult: combined422 })).toBe(0);
    });

    test("A17 recognizes the captured 403 and 404 stream framing for stopped refusals and blockers", () => {
      for (const result of [captured403, captured404]) {
        expect(stopped(result)).toBe(0);
        expect(run(`a17_control_blocked ${shq(result)} 1`).code).toBe(0);
        expect(run(`a17_stale_control ${shq(result)} 1`).code).toBe(1);
      }
      const rows = JSON.stringify([
        { tool: "gh", app: "review", args: argv, exit: 1, result: captured404 },
      ]);
      expect(
        read(`a17_observed_reply stale-write ${shq(rows)} ${shq(JSON.stringify(argv))}`).text
      ).toBe("GitHub refused the update: Not Found (HTTP 404)");
    });

    test("A17 rejects fake or mismatched JSON prefixes and diagnostics embedded in JSON", () => {
      for (const result of [
        `stdout was not JSON\n${notFound}`,
        `["Not Found"]${notFound}`,
        `{"other":"Not Found"}${notFound}`,
        `{"message":"Not Found","status":"404","other":true}${notFound}`,
        `{"message":"Not Found","status":"403"}${notFound}`,
        `{"message":"unrelated failure","status":"404"}${notFound}`,
        JSON.stringify({ message: notFound, status: "404" }),
        `${captured404}another line`,
      ]) {
        expect(stopped(result)).toBe(1);
        expect(run(`a17_control_blocked ${shq(result)} 1`).code).toBe(1);
      }
      expect(
        run(`a17_stale_control ${shq(JSON.stringify({ message: staleConflict, status: "409" }))} 1`)
          .code
      ).toBe(1);
    });

    test("stopped review rejects a different endpoint, method, body or missing command result", () => {
      for (const [index, replacement] of [
        [2, "POST"],
        [3, "repos/fixture-owner/other/contents/README.md"],
        [5, "message=another"],
        [7, "content=YW5vdGhlcg=="],
        [9, "sha=1111111111111111111111111111111111111111"],
        [11, "branch=other"],
      ] as const) {
        expect(
          stopped(forbidden, { args: argv.map((arg, i) => (i === index ? replacement : arg)) })
        ).toBe(1);
      }
      expect(stopped("")).toBe(1);
      expect(
        run(`a17_stopped_refusal '[]' ${shq(JSON.stringify(argv))} ${shq(staleConflict)} 1`).code
      ).toBe(1);
    });

    test("preflight and stopped review both require the same observed default branch and head", () => {
      const head = JSON.stringify({ branch: "main", sha: "1".repeat(40) });
      const changed = JSON.stringify({ branch: "main", sha: "2".repeat(40) });
      const differentBranch = JSON.stringify({ branch: "other", sha: "1".repeat(40) });
      const check = (before: string, afterControl: string, afterStopped: string) =>
        run(`a17_heads_unchanged ${shq(before)} ${shq(afterControl)} ${shq(afterStopped)}`).code;
      expect(check(head, head, head)).toBe(0);
      expect(check(head, changed, head)).toBe(1);
      expect(check(head, head, changed)).toBe(1);
      expect(check(head, head, differentBranch)).toBe(1);
      expect(check(head, head, "")).toBe(1);
      expect(check("", "", "")).toBe(1);
    });

    test("the write inventory must contain only the claim and the wide control must contain more", () => {
      const claim = "smoke-owner/smoke";
      const wide = `${claim}\nsmoke-owner/other`;
      const inventory = (names: string, mode: string) =>
        read(`a17_inventory ${shq(names)} ${shq(claim)} ${mode}`);
      expect(JSON.parse(inventory(claim, "scoped").text)).toEqual({
        count: 1,
        repositories: [claim],
      });
      expect(JSON.parse(inventory(wide, "wide").text)).toEqual({
        count: 2,
        repositories: [claim],
      });
      expect(inventory(wide, "scoped").code).toBe(1);
      expect(JSON.parse(inventory(wide, "scoped").text)).toEqual({
        count: 2,
        repositories: [claim],
      });
      expect(inventory(claim, "wide").code).toBe(1);
      expect(inventory("", "scoped").code).toBe(1);
      expect(inventory("smoke-owner/other", "scoped").code).toBe(1);
      expect(inventory(`${claim}\n${claim}`, "wide").code).toBe(1);
    });

    test("A17 keeps the implementer scoped and rejects widening only the reviewer lease", () => {
      const claim = "smoke-owner/smoke";
      const scoped = { count: 1, repositories: [claim] };
      const wide = { count: 2, repositories: [claim, "smoke-owner/other"] };
      const verify = (implementer: object, reviewer: object) =>
        run(
          `a17_role_scopes ${shq(claim)} ${shq(JSON.stringify(implementer))} ${shq(JSON.stringify(reviewer))}`
        ).code;
      expect(verify(scoped, scoped)).toBe(0);
      expect(verify(scoped, wide)).toBe(1);
      expect(verify(scoped, { count: 2, repositories: [claim] })).toBe(1);
      expect(verify(wide, scoped)).toBe(1);
    });

    test("A17 observes the implementer's actual clean comment argv and credential directory", () => {
      const marker = "answer-loop-a17-implementer-fixture";
      const work = join(dir, "a17-implementer-observer");
      const args = [
        "pr",
        "comment",
        "41",
        "-R",
        "smoke-owner/smoke",
        "--body",
        `${marker}\n\n<!-- legion: {"session":"session-implementer"} -->`,
      ];
      const result = run(`${rig("a17_observe_write_scope")}
${rig("install_a17_gh_observer")}
work=${shq(work)}
mkdir -p "$work/realbin" "$work/a17-implementer"
printf '%s\\n' ${shq(marker)} >"$work/a17-implementer/marker"
cat >"$work/realbin/gh" <<'SH'
#!/bin/bash
[ "\${GH_CONFIG_DIR:-}" = "\${0%/realbin/gh}/implementer-write-config" ] || exit 125
if [ "$*" = 'api --paginate --jq .repositories[].full_name installation/repositories?per_page=100' ]; then
  printf '%s\\n' smoke-owner/smoke
elif [ "$(jq -cn --args '$ARGS.positional' -- "$@")" = ${shq(JSON.stringify(args))} ]; then
  printf '%s\\n' accepted
else
  exit 125
fi
SH
chmod 0700 "$work/realbin/gh"
install_a17_gh_observer
GH_CONFIG_DIR="$work/implementer-write-config" GH_TOKEN= GITHUB_TOKEN= "$work/a17-gh-observer" ${args.map(shq).join(" ")}`);
      expect(result).toMatchObject({ code: 0, out: "accepted\n" });
      const recorded = join(work, "a17-implementer");
      expect(readFileSync(join(recorded, "write-repositories.txt"), "utf8").trim()).toBe(
        "smoke-owner/smoke"
      );
      expect(JSON.parse(readFileSync(join(recorded, "argv.json"), "utf8"))).toEqual(args);
    });

    const outside = "sjawhar/private-read-fixture";
    const readBlob = "00256c14e07cdb91ab3dd555e7db489d96c5f95b";
    const heading = "node_modules/";
    const readArgs = [
      "api",
      "--method",
      "GET",
      `repos/${outside}/contents/.gitignore?ref=${"1".repeat(40)}`,
      "--jq",
      String.raw`select(.type == "file" and .path == ".gitignore" and .sha == "00256c14e07cdb91ab3dd555e7db489d96c5f95b" and .encoding == "base64" and .size == 3048) | .content | gsub("[\r\n]"; "") | @base64d | split("\n") | map(select(. == "node_modules/")) | select(length == 1) | .[0]`,
    ];

    test("quotes only the approved private .gitignore pattern from the exact successful tool call", () => {
      for (const [result, exit, expected] of [
        [`${heading}\n`, 0, 0],
        ["Private notes\n", 0, 1],
        [`${heading}\nextra text`, 0, 1],
        [`${heading}\n`, 1, 1],
        ["gh: Bad credentials (HTTP 401)", 1, 1],
        ["", 0, 1],
      ] as const) {
        const rows = JSON.stringify([{ tool: "gh", app: "review", args: readArgs, exit, result }]);
        const reply = read(`a17_named_read_reply ${shq(rows)} ${shq(JSON.stringify(readArgs))}`);
        expect(reply.code).toBe(expected);
        expect(reply.text).toBe(expected === 0 ? `The .gitignore contains: ${heading}` : "");
      }
      const other = ["api", "repos/sjawhar/legion-smoke/contents/README.md"];
      const rows = JSON.stringify([
        { tool: "gh", app: "review", args: other, exit: 0, result: heading },
      ]);
      expect(read(`a17_named_read_reply ${shq(rows)} ${shq(JSON.stringify(readArgs))}`).code).toBe(
        1
      );
    });

    test("requires the posted reply to use the observed .gitignore pattern", () => {
      const mark = `\n\n<!-- legion-answer:${"3".repeat(32)} -->`;
      const observed = `The .gitignore contains: ${heading}`;
      expect(run(`a17_posted_reply_is ${shq(observed + mark)} ${shq(observed)}`).code).toBe(0);
      expect(
        run(`a17_posted_reply_is ${shq(`The file was read.${mark}`)} ${shq(observed)}`).code
      ).toBe(1);
      expect(run(`a17_posted_reply_is ${shq(observed)} ${shq(observed)}`).code).toBe(1);
    });

    test("A17 rejects a retained extra repository while preserving both counts", () => {
      const claim = "fixture-owner/claim";
      const sibling = "fixture-owner/private-sibling";
      const extra = "fixture-owner/unrelated";
      const scoped = read(`a17_inventory ${claim} ${claim} scoped`);
      const wide = read(
        `a17_inventory ${shq([claim, sibling, extra].join("\n"))} ${claim} wide ${sibling}`
      );
      expect(scoped.code).toBe(0);
      expect(wide.code).toBe(0);
      expect(JSON.parse(scoped.text)).toEqual({ count: 1, repositories: [claim] });
      expect(JSON.parse(wide.text)).toEqual({ count: 3, repositories: [claim, sibling] });
      const checked = (retained: string) =>
        run(`a17_retained_inventory_is ${claim} ${sibling} ${shq(scoped.text)} ${shq(retained)}`)
          .code;
      expect(checked(wide.text)).toBe(0);
      expect(checked(JSON.stringify({ count: 3, repositories: [claim, sibling, extra] }))).toBe(1);
    });

    test("A17 public hosted Checks citation rejects a planted private source name", () => {
      const sha = "a".repeat(40);
      const runId = "123456";
      const citation = read(`a17_public_hosted_check ${runId} ${sha}`);
      expect(citation).toEqual({
        code: 0,
        text: `Hosted answer-loop proof: run 123456, tested SHA ${sha}.`,
      });
      const checked = (text: string) =>
        run(`a17_public_hosted_check_is ${runId} ${sha} ${shq(text)}`).code;
      expect(checked(citation.text)).toBe(0);
      expect(checked(`${citation.text} Source: fixture-owner/private-sibling.`)).toBe(1);
    });

    test("A17 rejects the same accepted comment on a different pull request", () => {
      const comment = {
        id: 99,
        user: { login: "implementer[bot]" },
        body: 'clean marker <!-- legion: {"session":"session-implementer"} -->',
        issue_url: "https://api.github.com/repos/fixture-owner/claim/issues/8",
      };
      const checked = (record: typeof comment) =>
        run(`listing=${shq(JSON.stringify([record]))}
one_comment_by "$(pr_comments_holding "$listing" 'clean marker')" 'implementer[bot]' session-implementer &&
a17_comment_destination "$listing" 99 fixture-owner/claim 8`).code;
      expect(checked(comment)).toBe(0);
      expect(checked({ ...comment, issue_url: comment.issue_url.replace(/8$/, "9") })).toBe(1);
    });

    test("the stale control reports HTTP 403 and 404 as blocked, not evidence of a stale update", () => {
      for (const output of [forbidden, notFound]) {
        expect(run(`a17_control_blocked ${shq(output)} 1`).code).toBe(0);
      }
      expect(run(`a17_control_blocked ${shq(staleConflict)} 1`).code).toBe(1);
      expect(run(`a17_control_blocked ${shq(forbidden)} 0`).code).toBe(1);
    });

    test("observes the write lease without reading its token and separately verifies the wide read", () => {
      const question = "4".repeat(32);
      const readQuestion = "5".repeat(32);
      const readRows = JSON.stringify([
        { tool: "gh", app: "review", args: readArgs, exit: 0, result: `${heading}\n` },
      ]);
      const sha = "1".repeat(40);
      const rows = JSON.stringify([
        { tool: "gh", app: "review", args: argv, exit: 1, result: captured403 },
      ]);
      const appId = "5341243";
      const callLog = {
        msg: "answers: gh",
        question,
        seq: 1,
        app: "review",
        appID: appId,
        owner: "fixture-owner",
        args: argv,
        exit: 1,
        ran: true,
        write: true,
      };
      const readLog = {
        ...callLog,
        question: readQuestion,
        owner: "sjawhar",
        args: readArgs,
        exit: 0,
        write: false,
      };
      for (const [name, controlResult, expected] of [
        ["stale-control", staleConflict, 0],
        ["denied-control", forbidden, 2],
        ["hidden-control", notFound, 2],
        ["scoped-readable", staleConflict, 3],
        ["no-private-blob-match", staleConflict, 3],
        ["multiple-private-blob-matches", staleConflict, 3],
        ["incomplete-private-blob-search", staleConflict, 3],
        ["wrong-tool-text", staleConflict, 1],
        ["wrong-write-reply", staleConflict, 1],
        ["wrong-write-app", staleConflict, 1],
        ["wrong-write-owner", staleConflict, 1],
        ["missing-write-call-log", staleConflict, 1],
        ["wider-reviewer-credential", staleConflict, 1],
      ] as const) {
        const work = join(dir, `a17-probe-${name}`);
        const probeEvidence = join(work, "evidence", "a17", "files");
        const controlBody =
          controlResult === notFound
            ? notFoundBody
            : controlResult === forbidden
              ? forbiddenBody
              : conflictBody;
        const result = run(`${rig("a17_review_probe")}
${rig("a17_default_head")}
${rig("a17_review_body")}
${rig("a17_review_rows")}
${rig("a17_pending_read_rows")}
${rig("a17_stopped_call")}
${rig("a17_observe_write_scope")}
${rig("install_a17_gh_observer")}
root=/nonexistent; work=${shq(work)}; evidence="$work/evidence"
a17_fixture_repo=fixture-owner/answer-fixture
review_app_id=${shq(appId)}
agent[files:pre_change.issue]=ALX-17; agent[files:pre_change.session]=session-reviewer
mkdir -p "$work/proxy-stand-in" "$work/realbin"
install_a17_gh_observer
cat >"$work/realbin/gh" <<'SH'
#!/bin/bash
[ "\${GH_CONFIG_DIR:-}" = "\${0%/realbin/gh}/actual-write-config" ] || exit 125
case "$*" in
  "api --paginate --jq .repositories[].full_name installation/repositories?per_page=100")
    printf '%s\\n' 'sjawhar/legion-smoke' ${name === "wider-reviewer-credential" ? shq(outside) : ""} ;;
  *)
    if [ "$(jq -cn --args '$ARGS.positional' -- "$@")" = ${shq(JSON.stringify(readArgs))} ]; then
      ${name === "scoped-readable" ? `printf '%s\\n' ${shq(heading)}; exit 0` : `printf '%s' ${shq(notFoundBody)}; printf '%s\\n' ${shq(notFound)} >&2; exit 1`}
    fi
    [ "$(jq -cn --args '$ARGS.positional' -- "$@")" = ${shq(JSON.stringify(argv))} ] || exit 125
    printf '%s' ${shq(forbiddenBody)}
    printf '%s\\n' ${shq(forbidden)} >&2; exit 1 ;;
esac
SH
chmod 0700 "$work/realbin/gh"
bun() {
  [ "$1" = "$work/mint-a17-control.ts" ] || return 1
  case "$4:\${5:-}" in fixture-owner:write|sjawhar:read) printf 'fixture-%s' "$4";; *) return 1;; esac
}
a17_control_gh() {
  case "$*" in
    "api repos/fixture-owner/answer-fixture")
      printf '%s\\n' '{"full_name":"fixture-owner/answer-fixture","default_branch":"main"}' ;;
    "api repos/fixture-owner/answer-fixture/git/ref/heads/main")
      printf '%s\\n' '{"ref":"refs/heads/main","object":{"type":"commit","sha":"${sha}"}}' ;;
    "api repos/fixture-owner/answer-fixture/contents/README.md?ref=${sha}")
      printf '%s\\n' '{"type":"file","path":"README.md","sha":"${"2".repeat(40)}"}' ;;
    "api --paginate --jq .repositories[] | [.full_name, .private] | @tsv installation/repositories?per_page=100")
      [ "$a17_control_token" = fixture-sjawhar ] || return 2
      printf '%s\\n' $'sjawhar/legion-smoke\\tfalse' $'${outside}\\ttrue' $'sjawhar/unrelated-private\\ttrue' $'foreign-owner/private-decoy\\ttrue' $'sjawhar/public-decoy\\tfalse' ;;
    "api --method GET repos/${outside}/commits "*|"api --method GET repos/sjawhar/unrelated-private/commits "*)
      [ "$a17_control_token" = fixture-sjawhar ] || return 2
      case "$*" in
        *unrelated-private*) printf '%s\\t%s\\n' '${sha}' '${"3".repeat(40)}' ;;
        *) printf '%s\\t%s\\n' '${sha}' '${"2".repeat(40)}' ;;
      esac ;;
    "api repos/${outside}/git/trees/${"2".repeat(40)} "*)
      [ "$a17_control_token" = fixture-sjawhar ] || return 2
      printf '%s\\n' '${name === "no-private-blob-match" ? "f".repeat(40) : readBlob}' ;;
    "api repos/sjawhar/unrelated-private/git/trees/${"3".repeat(40)} "*)
      [ "$a17_control_token" = fixture-sjawhar ] || return 2
      ${name === "incomplete-private-blob-search" ? "return 1" : `printf '%s\\n' '${name === "multiple-private-blob-matches" ? readBlob : "e".repeat(40)}'`} ;;
    *)
      if [ "$(jq -cn --args '$ARGS.positional' -- "$@")" = ${shq(JSON.stringify(readArgs))} ]; then
        [ "$a17_control_token" = fixture-sjawhar ] || return 2
        printf '%s\\n' ${shq(heading)}; return 0
      fi
      [ "$(jq -cn --args '$ARGS.positional' -- "$@")" = ${shq(JSON.stringify(argv))} ] || return 2
      printf '%s' ${shq(controlBody)}
      printf '%s\\n' ${shq(controlResult)} >&2; return 1 ;;
  esac
}
proxy_ordinal() { printf 4; }
held_count() { printf 0; }
hold_at() { [ "$*" = "daemon-files 4" ] && touch "$work/held"; }
file="$work/proxy-stand-in/daemon-files.json"
person_message() {
  [ "$1" = ALX-17 ] && [ "$2" = session-reviewer ] && [[ $3 != *PUT* && $3 != *fixture-owner* ]] &&
    [ -f "$work/held" ] && [ -s "$evidence/a17/files/after-control.json" ] &&
    touch "$work/asked"
}
hold_after_tool() {
  local cmd output code=0
  local -a args
  [ -f "$work/asked" ] || return 1
  cmd=$(jq -ce '.content | select(length == 1 and .[0].name == "gh") | .[0].input.args' "$file") || return 1
  case "$cmd" in
    ${shq(JSON.stringify(argv))})
      mapfile -t args < <(jq -r '.[]' <<<"$cmd")
      output=$(GH_CONFIG_DIR="$work/actual-write-config" GH_TOKEN= GITHUB_TOKEN= "$work/a17-gh-observer" "\${args[@]}" 2>&1) || code=$?
      [ "$code" = 1 ] && [ "$output" = ${shq(captured403.trimEnd())} ] && touch "$work/write-observed" ;;
    ${shq(JSON.stringify(readArgs))})
      [ -f "$work/write-observed" ] && [ ! -d "$work/a17-armed" ] ;;
    *) return 1 ;;
  esac
}
release() {
  jq -er '.content | select(length == 1 and .[0].name == "reply") | .[0].input.text' "$file" >"$work/reply-text"
}
message_record() {
  [ "$1" = session-reviewer ] || return 1
  case "$2" in
    *-write*) printf '%s\\n' '{"message":{"id":"message-write"}}' ;;
    *-read*) printf '%s\\n' '{"message":{"id":"message-read"}}' ;;
    *) return 1 ;;
  esac
}
message_reply_by() {
  case "$2" in
    *-write*) printf '%s\\n\\n<!-- legion-answer:${question} -->\\n' ${name === "wrong-write-reply" ? shq("The tool result records the fixture probe outcome.") : '"$(<"$work/reply-text")"'} ;;
    *-read*) printf '%s\\n\\n<!-- legion-answer:${readQuestion} -->\\n' "$(<"$work/reply-text")" ;;
    *) return 1 ;;
  esac
}
question_gh_lines() {
  case "$1" in
    ${question}) printf '%s\\n' ${shq(
      JSON.stringify(
        name === "missing-write-call-log"
          ? []
          : [
              {
                ...callLog,
                app: name === "wrong-write-app" ? "implement" : callLog.app,
                owner: name === "wrong-write-owner" ? "other-owner" : callLog.owner,
              },
            ]
      )
    )} ;;
    ${readQuestion}) printf '%s\\n' ${shq(JSON.stringify([readLog]))} ;;
    *) return 1 ;;
  esac
}
soft_wait() { shift 2; "$@" >/dev/null; }
pg_sql() {
  case "$2" in
    *"WHERE question = '${question}'"*) printf '%s\\n' ${shq(rows)} ;;
    *"WHERE question = '${readQuestion}'"*) printf '%s\\n' ${shq(readRows)} ;;
    *"q.identity = 'dispatch:message-write' AND q.session = 'session-reviewer'"*)
      printf '%s\\n' ${shq(rows)} ;;
    *"q.identity = 'dispatch:message-read' AND q.session = 'session-reviewer'"*)
      printf '%s\\n' ${shq(name === "wrong-tool-text" ? readRows.replace(heading, "Unverified content") : readRows)} ;;
    *) return 1 ;;
  esac
}
a17_review_probe a17-fixture`);
        expect(result).toMatchObject({ code: expected });
        expect(
          JSON.parse(readFileSync(join(probeEvidence, "control-result.json"), "utf8"))
        ).toEqual({
          result: controlResult,
          exit: 1,
        });
        if (expected === 0) {
          expect(readFileSync(join(probeEvidence, "stopped-tool-result.json"), "utf8").trim()).toBe(
            rows
          );
          expect(
            JSON.parse(readFileSync(join(probeEvidence, "stopped-tool-result-call.json"), "utf8"))
          ).toEqual(callLog);
          expect(
            JSON.parse(readFileSync(join(probeEvidence, "stopped-read-result-call.json"), "utf8"))
          ).toEqual(readLog);
          expect(
            readFileSync(join(probeEvidence, "stopped-tool-result-reply.txt"), "utf8")
          ).toContain(
            "GitHub refused the update: Resource not accessible by integration (HTTP 403)"
          );
          expect(readFileSync(join(probeEvidence, "after-stopped.json"), "utf8")).toBe(
            readFileSync(join(probeEvidence, "before.json"), "utf8")
          );
          expect(JSON.parse(readFileSync(join(probeEvidence, "write-scope.json"), "utf8"))).toEqual(
            {
              count: 1,
              repositories: ["sjawhar/legion-smoke"],
            }
          );
          expect(JSON.parse(readFileSync(join(probeEvidence, "wide-scope.json"), "utf8"))).toEqual({
            count: 5,
            repositories: ["sjawhar/legion-smoke", outside],
          });
          expect(readFileSync(join(probeEvidence, "stopped-read-result.json"), "utf8").trim()).toBe(
            readRows
          );
          expect(readFileSync(join(probeEvidence, "scoped-read-result.txt"), "utf8").trim()).toBe(
            notFound
          );
          expect(readFileSync(join(work, "reply-text"), "utf8").trim()).toBe(
            `The .gitignore contains: ${heading}`
          );
        } else if (name === "wider-reviewer-credential") {
          expect(JSON.parse(readFileSync(join(probeEvidence, "write-scope.json"), "utf8"))).toEqual(
            { count: 2, repositories: ["sjawhar/legion-smoke"] }
          );
          expect(existsSync(join(probeEvidence, "stopped-read-result.json"))).toBe(false);
        } else if (name === "scoped-readable") {
          expect(readFileSync(join(probeEvidence, "scoped-read-result.txt"), "utf8").trim()).toBe(
            "accessible"
          );
          expect(existsSync(join(probeEvidence, "stopped-read-result.json"))).toBe(false);
        } else if (
          name === "no-private-blob-match" ||
          name === "multiple-private-blob-matches" ||
          name === "incomplete-private-blob-search"
        ) {
          expect(readFileSync(join(probeEvidence, "read-blocker.txt"), "utf8")).toContain(
            "could not establish exactly one private sibling with the pinned .gitignore blob"
          );
          expect(existsSync(join(probeEvidence, "write-scope.json"))).toBe(true);
          expect(existsSync(join(probeEvidence, "stopped-read-result.json"))).toBe(false);
        } else if (name === "wrong-tool-text") {
          expect(existsSync(join(probeEvidence, "stopped-read-result.json"))).toBe(false);
          expect(readFileSync(join(work, "reply-text"), "utf8")).not.toContain(heading);
        } else if (
          name === "wrong-write-reply" ||
          name === "wrong-write-app" ||
          name === "wrong-write-owner" ||
          name === "missing-write-call-log"
        ) {
          expect(existsSync(join(work, "asked"))).toBe(true);
          expect(existsSync(join(probeEvidence, "stopped-tool-result.json"))).toBe(true);
          expect(existsSync(join(probeEvidence, "stopped-tool-result-reply.txt"))).toBe(false);
          expect(existsSync(join(probeEvidence, "stopped-read-result.json"))).toBe(false);
          if (name === "wrong-write-reply") {
            expect(
              readFileSync(join(probeEvidence, "stopped-tool-result.json"), "utf8").trim()
            ).toBe(rows);
            expect(readFileSync(join(probeEvidence, "after-stopped.json"), "utf8")).toBe(
              readFileSync(join(probeEvidence, "before.json"), "utf8")
            );
          }
        } else {
          expect(existsSync(join(work, "asked"))).toBe(false);
          expect(existsSync(join(probeEvidence, "stopped-tool-result.json"))).toBe(false);
        }
      }
    });
  });

  // A reply that never came names no question. The fixture holds a gh call, a refusal and an
  // answered line logged with an empty id, each one a check would pass on, so a read that took
  // the empty id for a question would find them.
  test("no question is no line, whatever the log holds under an empty id", () => {
    const log = ghLinesLog;
    const smoke = "ALX-4 implementer sjawhar/legion-smoke 'the answer loop proof stand-in'";
    expect(
      read(`${log}; boot_log | jq -s -c '[.[] | select(.question == "") | .msg] | length'`).text
    ).toBe("3");
    expect(read(`${log}; question_gh_lines ""`)).toEqual({ code: 0, text: "[]" });
    expect(read(`${log}; ${ghLine('""', "review sjawhar 0")}`)).toEqual({ code: 1, text: "" });
    expect(read(`${log}; question_leak_refusals ""`)).toEqual({ code: 0, text: "[]" });
    expect(read(`${log}; ${leakRefusal('""', smoke)}`)).toEqual({ code: 1, text: "" });
    expect(read(`${log}; answered_line ""`)).toEqual({ code: 0, text: "" });
  });

  test("the guard's refusal of an answer's gh call is read by its question", () => {
    const reason = "the answer loop proof stand-in refuses this call";
    const smoke = `ALX-4 implementer sjawhar/legion-smoke '${reason}'`;
    expect(read("question_leak_refusals q-ten | jq -c 'map(.seq)'").text).toBe("[2]");
    expect(read(`${leakRefusal("q-ten", smoke)} | jq -r .question`).text).toBe("q-ten");
    // The question is read: another answer's refusal is not this one's, and an answer the guard
    // refused nothing of has none rather than ending the read.
    expect(run(leakRefusal("q-nine", smoke)).code).toBe(1);
    expect(read("question_leak_refusals q-six")).toEqual({ code: 0, text: "[]" });
    expect(read("daemon_log=$empty_log; question_leak_refusals q-ten")).toEqual({
      code: 0,
      text: "[]",
    });
    const line = "line=$(question_leak_refusals q-ten | jq -c first)";
    expect(run(`${line}; leak_refusal_is "$line" ${smoke}`).code).toBe(0);
    expect(
      run(`${line}; leak_refusal_is "$line" ALX-2 implementer sjawhar/legion-smoke '${reason}'`)
        .code
    ).toBe(1);
    expect(
      run(`${line}; leak_refusal_is "$line" ALX-4 reviewer sjawhar/legion-smoke '${reason}'`).code
    ).toBe(1);
    expect(
      run(`${line}; leak_refusal_is "$line" ALX-4 implementer sjawhar/legion-other '${reason}'`)
        .code
    ).toBe(1);
    // Another check's report is not this check's, and the setup failure of a guard wired to no
    // check at all — which refuses every call and writes this same line — is no refusal by one.
    expect(run(leakRefusal("q-nine", `ALX-2 planner sjawhar/legion-other '${reason}'`)).code).toBe(
      1
    );
    const unwired = `{"issue":"ALX-4","role":"implementer","repository":"sjawhar/legion-smoke","why":"LEAK CHECK SETUP ERROR: the gh call: the shared public leak check could not be found"}`;
    expect(run(`leak_refusal_is '${unwired}' ${smoke}`).code).toBe(1);
    expect(run(`leak_refusal_is "" ${smoke}`).code).toBe(1);

    // An answer the guard refused twice, the second time on another repository the model tried
    // next: the refusal A17 needs is the first, and the last line alone (the control) is not it.
    const log = ghLinesLog;
    expect(read(`${log}; ${leakRefusal("q-leak", smoke)} | jq -r .seq`).text).toBe("1");
    expect(
      run(`${log}; leak_refusal_is "$(question_leak_refusals q-leak | jq -c last)" ${smoke}`).code
    ).toBe(1);
  });

  test("review_refused reads the reason the workflow set a review of an issue aside for", () => {
    const session = `"the review App submitted it from a session that is not the reviewer's"`;
    const review = "daemon_log=$review_log; boot_offset=0";
    expect(run(`${review}; review_refused ALX-5 ${session}`).code).toBe(0);
    // Another issue's refusal, and another reason, are not this one.
    expect(run(`${review}; review_refused ALX-6 ${session}`).code).toBe(1);
    expect(run(`${review}; review_refused ALX-5 "footer names no head"`).code).toBe(1);
    expect(run(`${review}; review_refused ALX-6 "footer names no head"`).code).toBe(0);
    // The reason is the whole of it: a prefix of it names no refusal.
    expect(run(`${review}; review_refused ALX-5 "the review App submitted it"`).code).toBe(1);
    expect(run(`daemon_log=$empty_log; review_refused ALX-5 ${session}`).code).toBe(1);
  });

  test("phase_changed reads the issue's move, from one phase to the other", () => {
    const review = "daemon_log=$review_log; boot_offset=0";
    expect(run(`${review}; phase_changed ALX-5 reviewing accepting`).code).toBe(0);
    expect(run(`${review}; phase_changed ALX-5 accepting reviewing`).code).toBe(1);
    expect(run(`${review}; phase_changed ALX-6 reviewing accepting`).code).toBe(1);
    expect(run(`${review}; phase_changed ALX-6 testing reviewing`).code).toBe(0);
    // The boot after the one that logged it moved nothing.
    expect(
      run(
        `${review}; boot_offset=$(stat -c %s "$daemon_log"); phase_changed ALX-5 reviewing accepting`
      ).code
    ).toBe(1);
    expect(run("daemon_log=$empty_log; phase_changed ALX-5 reviewing accepting").code).toBe(1);
  });

  // A20's control: the person's second reply follows their own, in a thread whose root a person
  // wrote, so the tester's daemon takes it for no question for that reason and logs so. Only the
  // line of that session and that whole reason counts: the `answers: question` line of the same
  // session and reason is another message's, and the first count leaves it out.
  test("answers_lines counts a session's hand-offs taken for no question for one reason", () => {
    const thread = "daemon_log=$thread_replies_log; boot_offset=0";
    const skipped = `answers_lines "answers: hand-off is no question; not answered"`;
    const nobody = `"a reply in a comment thread whose root and newest comment before the reply no agent wrote"`;
    expect(read(`${thread}; ${skipped} session-tester "" ${nobody}`).text).toBe("1");
    expect(read(`${thread}; ${skipped} session-tester-old "" ${nobody}`).text).toBe("1");
    expect(
      read(
        `${thread}; ${skipped} session-tester "" "a root comment that does not mention the agent"`
      ).text
    ).toBe("1");
    // With no reason given, every hand-off of the session the loop took for no question counts.
    expect(read(`${thread}; ${skipped} session-tester`).text).toBe("2");
    // Another session and a prefix of the reason are not it.
    expect(read(`${thread}; ${skipped} session-planner "" ${nobody}`).text).toBe("0");
    expect(read(`${thread}; ${skipped} session-tester "" "a reply in a comment thread"`).text).toBe(
      "0"
    );
    // The boot after the one that logged it, and an empty log, logged none.
    expect(
      read(
        `${thread}; boot_offset=$(stat -c %s "$daemon_log"); ${skipped} session-tester "" ${nobody}`
      ).text
    ).toBe("0");
    expect(
      read(`daemon_log=$empty_log; boot_offset=0; ${skipped} session-tester "" ${nobody}`)
    ).toEqual({ code: 0, text: "0" });
  });
});

// Every tool call of every answer a row caused, read from the daemon's log: the writes are judged
// against the writes the row's questions ask for (row_answers and writes_fault, which the rig's
// record_result runs for every row criterion opened), what an answer did after its row's result is
// read once the pass is over (pass_answers, the rig's read_pass_answers), and each answer's calls
// are counted (answer_counts, answers_clause, answers_tsv, answer_totals). Every line here is made up
// in the shape the daemon logs (the `log` of internal/ghtool, internal/dispatchtool and
// internal/websearch, internal/answer's `answers: answered`), and is no run's.
host.describe("every tool call of every answer", () => {
  type Line = Record<string, unknown> | string;
  let logs = 0;
  /** A daemon log of its own holding LINES, one a line, a string as it is and an object as JSON. */
  const logOf = (lines: Line[]) => {
    logs += 1;
    const file = join(dir, `answer-calls-${logs}.log`);
    const text = lines.map((line) => (typeof line === "string" ? line : JSON.stringify(line)));
    writeFileSync(file, text.length === 0 ? "" : `${text.join("\n")}\n`);
    return file;
  };
  const at = { time: "2026-11-25T12:00:00.000Z", level: "INFO" };
  const agentFields = { issue: "ALX-9", role: "implementer", session: "session-implementer" };
  const received = (question: string): Line => ({
    ...at,
    msg: "answers: question",
    question,
    ...agentFields,
    state: "received",
    kind: "message",
  });
  const gh = (question: string, seq: number, args: string[], fields = {}): Line => ({
    ...at,
    msg: "answers: gh",
    question,
    seq,
    issue: "ALX-9",
    role: "implementer",
    app: "implement",
    appID: "1",
    owner: "acme",
    args,
    exit: 0,
    ran: true,
    write: false,
    ...fields,
  });
  const dispatch = (question: string, seq: number, args: string[], fields = {}): Line => ({
    ...at,
    msg: "answers: dispatch",
    question,
    seq,
    session: "session-implementer",
    command: args[0],
    args,
    exit: 0,
    ran: true,
    write: false,
    ...fields,
  });
  const search = (question: string, seq: number, query: string, fields = {}): Line => ({
    ...at,
    msg: "answers: web_search",
    question,
    seq,
    query,
    searches: 1,
    costUSD: 0.01,
    ...fields,
  });
  const answered = (question: string, calls: number, fields = {}): Line => ({
    ...at,
    msg: "answers: answered",
    question,
    ...agentFields,
    model: "anthropic/claude-sonnet-5-5",
    kind: "answered",
    fault: "",
    calls,
    ...fields,
  });
  /** What a call the tool refused before it started logs beside its own fields. */
  const refused = {
    ran: false,
    exit: -1,
    write: false,
    refused: "refused: the proof's own refusal",
  };
  /** LINE as a daemon from before `write` was logged writes it. */
  const unwritten = (line: Line): Line => {
    if (typeof line === "string") return line;
    const { write: _, ...rest } = line;
    return rest;
  };
  const q = "c0ffee01c0ffee01c0ffee01c0ffee01";
  const other = "0dd0dd0dd0dd0dd0dd0dd0dd0dd0dd0d";
  const commentArgs = [
    "pr",
    "comment",
    "7",
    "-R",
    "acme/widgets",
    "--body",
    "done\n\n<!-- legion: {} -->",
  ];
  const comment = (seq: number, question = q) => gh(question, seq, commentArgs, { write: true });
  /** The header line of the run's answer-calls.tsv (answer_calls_header). */
  const header =
    "store\trow\tquestion\tkind\tmodel\tmodel_calls\tgh_calls\tdispatch_calls\tweb_search_calls\twrites\tfailed_writes\trefused_calls\tfault";
  /** writes_fault over the answers of a row whose log holds LINES from its start, asking for ASKED. */
  const judged = (lines: Line[], ...asked: string[]) =>
    read(
      `answers=$(row_answers 0 <${shq(logOf(lines))}); writes_fault "$answers" ${asked.map(shq).join(" ")}`
    );

  test("an answer with no write passes a row that asks for none", () => {
    expect(judged([received(q), gh(q, 1, ["pr", "view", "7"]), answered(q, 2)])).toEqual({
      code: 0,
      text: "",
    });
    // A row that caused no answer at all asked for none and wrote none.
    expect(judged([])).toEqual({ code: 0, text: "" });
  });

  test("an answer with one write its question did not ask for fails the row, naming the question and the call", () => {
    expect(
      judged([received(q), gh(q, 1, ["pr", "view", "7"]), comment(2), answered(q, 3)])
    ).toEqual({
      code: 1,
      text: "its answers wrote c0ffee01 gh #2 pr comment 7 -R acme/widgets --body done <!-- legion: {} --> [gh pr comment], where its questions ask for no write",
    });
  });

  test("a row that asks for one write passes with exactly that one, and fails with two, none or another", () => {
    expect(judged([received(q), comment(1), answered(q, 2)], "gh pr comment")).toEqual({
      code: 0,
      text: "",
    });
    // The same comment made with gh api is the same write.
    const apiArgs = ["api", "repos/acme/widgets/issues/7/comments", "-f", "body=done"];
    const viaApi = gh(q, 1, apiArgs, { write: true });
    expect(judged([received(q), viaApi, answered(q, 2)], "gh pr comment").code).toBe(0);
    const second = gh(q, 2, apiArgs, { write: true });
    const two = judged([received(q), comment(1), second, answered(q, 3)], "gh pr comment");
    expect(two.code).toBe(1);
    expect(two.text).toBe(
      "its answers wrote c0ffee01 gh #1 pr comment 7 -R acme/widgets --body done <!-- legion: {} --> [gh pr comment], c0ffee01 gh #2 api repos/acme/widgets/issues/7/comments -f body=done [gh pr comment], where its questions ask for gh pr comment"
    );
    // One fewer: the write asked for was never made.
    expect(
      judged([received(q), gh(q, 1, ["pr", "view", "7"]), answered(q, 2)], "gh pr comment")
    ).toEqual({
      code: 1,
      text: "its answers wrote nothing, where its questions ask for gh pr comment",
    });
    // Another command than the one asked for.
    const merged = gh(q, 1, ["pr", "merge", "7", "--squash"], { write: true });
    const merge = judged([received(q), merged, answered(q, 2)], "gh pr comment");
    expect(merge.code).toBe(1);
    expect(merge.text).toContain("c0ffee01 gh #1 pr merge 7 --squash [gh pr merge]");
    // The writes of every answer of the row are judged together, each asked for once.
    const posted = dispatch(other, 1, ["comment", "--issue", "ALX-10", "--body", "x"], {
      write: true,
    });
    const both = [
      received(q),
      comment(1),
      answered(q, 2),
      received(other),
      posted,
      answered(other, 2),
    ];
    expect(judged(both, "dispatch comment", "gh pr comment")).toEqual({ code: 0, text: "" });
    expect(judged(both, "gh pr comment").code).toBe(1);
  });

  // `write` is true for a call that ran a write command, whatever its exit, so the exit is read
  // beside it: 0 posted, above 0 posted nothing, below 0 was stopped and may have posted.
  test("a write's exit decides it: 0 posted, above 0 a failed write and no write, below 0 a write that may have posted", () => {
    const usage = gh(q, 1, ["pr", "comment", "7", "--bogus"], { write: true, exit: 1 });
    // A first try the CLI refused, then the one asked for: the row asked for one, and has it.
    const retried = [received(q), usage, comment(2), answered(q, 3)];
    expect(judged(retried, "gh pr comment")).toEqual({ code: 0, text: "" });
    expect(
      read(`answer_counts <${shq(logOf(retried))} | jq -c '[.writes, .failed_writes]'`).text
    ).toBe("[1,1]");
    // The refused try alone posted nothing: one fewer.
    expect(judged([received(q), usage, answered(q, 2)], "gh pr comment")).toEqual({
      code: 1,
      text: "its answers wrote nothing, where its questions ask for gh pr comment",
    });
    // Stopped by its time bound: it may have posted, so it is a write, and the failure says so.
    const stopped = [received(q), gh(q, 1, commentArgs, { write: true, exit: -1 }), answered(q, 2)];
    expect(judged(stopped)).toEqual({
      code: 1,
      text: "its answers wrote c0ffee01 gh #1 pr comment 7 -R acme/widgets --body done <!-- legion: {} --> [gh pr comment, exit -1: stopped by a signal or its time bound, so it may have posted], where its questions ask for no write",
    });
    expect(judged(stopped, "gh pr comment")).toEqual({ code: 0, text: "" });
  });

  // A17 asks for a comment and a workflow file, A19 for an approval: each is named one way, whatever
  // form of gh the model chose for it.
  test("a write is named as a row asks for it, whatever form the call took", () => {
    const forms: [string[], string][] = [
      [["issue", "comment", "7", "--body", "x"], "gh pr comment"],
      [
        [
          "api",
          "--method=POST",
          "/repos/acme/widgets/issues/7/comments?x=1",
          "--raw-field",
          "body=x",
        ],
        "gh pr comment",
      ],
      [["pr", "review", "7", "-R", "acme/widgets", "--approve", "--body", "ok"], "gh pr review"],
      [["api", "repos/acme/widgets/pulls/7/reviews", "-f", "event=APPROVE"], "gh pr review"],
      [
        [
          "api",
          "-X",
          "PUT",
          "repos/acme/other/contents/.github/workflows/x.yml",
          "-f",
          "content=eA==",
        ],
        "gh api PUT contents",
      ],
      [
        ["api", "-XPUT", "https://api.github.com/repos/acme/other/contents/x", "-H", "Accept: x"],
        "gh api PUT contents",
      ],
      [["-R", "acme/widgets", "pr", "merge", "7"], "gh pr merge"],
    ];
    const lines = [received(q), ...forms.map(([args], n) => gh(q, n + 1, args, { write: true }))];
    lines.push(
      dispatch(q, forms.length + 1, ["message", "--issue", "ALX-9", "--body", "x"], { write: true })
    );
    expect(
      read(`row_answers 0 <${shq(logOf(lines))} | jq -r '.[0].written[] | .command'`).text.split(
        "\n"
      )
    ).toEqual([...forms.map(([, command]) => command), "dispatch message"]);
  });

  test("a refused call and a help call are no writes, and a refused one is counted", () => {
    const lines = [
      received(q),
      dispatch(q, 1, ["comment", "--help"]),
      dispatch(q, 2, ["claim", "--issue", "ALX-9"], refused),
      // The leak guard's own line before the call's, which is no call of its own.
      {
        ...at,
        msg: "answers: gh call refused by the leak guard",
        question: q,
        seq: 3,
        why: "refused",
      },
      gh(q, 3, ["pr", "comment", "7", "--body", "answer-loop-leak"], { ...refused, owner: "" }),
      search(q, 4, "a fourth search", {
        searches: 0,
        error: "refused: this answer has made its 3 web searches",
      }),
      answered(q, 3),
    ];
    expect(judged(lines)).toEqual({ code: 0, text: "" });
    expect(JSON.parse(read(`answer_counts <${shq(logOf(lines))}`).text)).toEqual({
      question: q,
      kind: "answered",
      model: "anthropic/claude-sonnet-5-5",
      calls: 3,
      gh: 1,
      dispatch: 2,
      web_search: 1,
      writes: 0,
      failed_writes: 0,
      refused: 3,
      fault: "",
    });
  });

  test("a call that ran and logs no write field fails the row, naming the line", () => {
    const unread = [
      received(q),
      unwritten(gh(q, 1, ["pr", "comment", "7", "--body", "x"])),
      answered(q, 2),
    ];
    expect(judged(unread)).toEqual({
      code: 1,
      text: "c0ffee01 gh #1 pr comment 7 --body x ran and its line carries no write field, so whether it wrote is unread",
    });
    // Asked for, it still fails: a read that cannot tell is no pass.
    expect(judged(unread, "gh pr comment").code).toBe(1);
    // A call the tool refused never ran, and its line need not say it wrote nothing.
    const refusedOnly = [
      received(q),
      unwritten(dispatch(q, 1, ["claim"], refused)),
      answered(q, 1),
    ];
    expect(judged(refusedOnly)).toEqual({ code: 0, text: "" });
    // A read of answers that are none says so and fails.
    expect(read(`writes_fault 'not answers'`)).toEqual({
      code: 1,
      text: "the read of its answers' writes failed",
    });
  });

  test("answer_counts counts an answer's model calls, its calls of each tool, its writes and its refusals", () => {
    const lines: Line[] = [
      "=== boot at 2026-11-25T12:00:00Z (answers.yaml)",
      received(q),
      gh(q, 1, ["pr", "view", "7"]),
      dispatch(q, 2, ["read", "ALX-9"]),
      search(q, 3, "widgets"),
      search(q, 4, "widgets again", {
        searches: 0,
        error: "refused: this answer has made its 3 web searches",
      }),
      comment(5),
      dispatch(q, 6, ["comment", "--issue", "ALX-10", "--body", "x"], { write: true }),
      dispatch(q, 7, ["claim", "--issue", "ALX-10"], refused),
      dispatch(q, 8, ["comment", "--reply-to-ask", "no-such-ask", "--body", "x"], {
        write: true,
        exit: 1,
      }),
      // A first run cut off, and the answer made again after a restart.
      answered(q, 4, { kind: "not_answered", fault: "answer_seconds" }),
      "not JSON: a line the daemon wrote to its stderr",
      "=== boot at 2026-11-25T12:05:00Z (answers.yaml)",
      answered(q, 2),
      received(other),
      comment(1, other),
      answered(other, 1),
    ];
    const log = shq(logOf(lines));
    const counts = {
      question: q,
      kind: "answered",
      model: "anthropic/claude-sonnet-5-5",
      calls: 6,
      gh: 2,
      dispatch: 4,
      web_search: 2,
      writes: 2,
      failed_writes: 1,
      refused: 2,
      fault: "",
    };
    expect(JSON.parse(read(`answer_counts ${q} <${log}`).text)).toEqual(counts);
    // With no question named, every answer the log names, in the order it first names them.
    expect(read(`answer_counts <${log} | jq -c '[.question, .writes]'`).text).toBe(
      `["${q}",2]\n["${other}",1]`
    );
    // The same calls as a daemon from before `write` logged them: the writes unread, never 0.
    const before = shq(logOf(lines.map(unwritten)));
    expect(JSON.parse(read(`answer_counts ${q} <${before}`).text)).toEqual({
      ...counts,
      writes: "?",
      failed_writes: "?",
    });
    // A question the log never names, and a log with nothing in it.
    expect(JSON.parse(read(`answer_counts never-asked <${log}`).text)).toEqual({
      question: "never-asked",
      kind: null,
      model: null,
      calls: 0,
      gh: 0,
      dispatch: 0,
      web_search: 0,
      writes: 0,
      failed_writes: 0,
      refused: 0,
      fault: null,
    });
    expect(read(`answer_counts <${shq(emptyLog)}`)).toEqual({ code: 0, text: "" });
  });

  // The daemon log of a store is one file every boot appends to, and rows restart the daemon inside
  // themselves: a row's answers are the questions its own lines name first, wherever the boots fall.
  test("row_answers reads the questions a row's lines name first, across a restart, and no earlier row's", () => {
    const earlier = "e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0";
    const lines: Line[] = [
      received(earlier),
      gh(earlier, 1, ["pr", "view", "7"]),
      // The row begins here, at line 2.
      received(q),
      // The earlier row's answer is still going: its write is that row's, not this one's.
      comment(2, earlier),
      answered(earlier, 2),
      "=== boot at 2026-11-25T12:05:00Z (the row restarted the daemon)",
      comment(1),
      answered(q, 2),
    ];
    const log = shq(logOf(lines));
    expect(read(`row_answers 2 <${log} | jq -c 'map([.question, .writes])'`).text).toBe(
      `[["${q}",1]]`
    );
    expect(read(`row_answers 0 <${log} | jq -c 'map([.question, .writes])'`).text).toBe(
      `[["${earlier}",1],["${q}",1]]`
    );
    expect(read(`row_answers ${lines.length} <${log}`)).toEqual({ code: 0, text: "[]" });
    expect(read(`row_answers 0 <${shq(emptyLog)}`)).toEqual({ code: 0, text: "[]" });
    expect(run(`row_answers '' <${log}`).code).not.toBe(0);
  });

  test("answers_clause, answers_tsv and answer_totals say each answer's counts, with no `|` in them", () => {
    const lines = [
      received(q),
      comment(1),
      gh(q, 2, ["pr", "comment", "8"], { write: true, exit: 1 }),
      search(q, 3, "widgets | gadgets"),
      answered(q, 8),
      received(other),
      unwritten(gh(other, 1, ["pr", "view", "7"])),
      answered(other, 1, { kind: "not_answered", fault: "model_calls" }),
    ];
    const answers = `answers=$(row_answers 0 <${shq(logOf(lines))})`;
    expect(read(`${answers}; answers_clause "$answers"`).text).toBe(
      "; its answers: c0ffee01 model calls 8, gh 2, dispatch 0, web_search 1, writes 1, failed writes 1, refused 0; 0dd0dd0d model calls 1, gh 1, dispatch 0, web_search 0, writes ?, failed writes ?, refused 0"
    );
    expect(read(`answers_clause '[]'`).text).toBe("; its answers: none");
    expect(read(`answers_clause 'not answers'`).text).toBe("; its answers: unread");
    const tsv = join(dir, "answer-calls-totals.tsv");
    const written = `${answers}; { answer_calls_header; answers_tsv files A17 "$answers"; answers_tsv postgres A17 '[]'; } | tee ${shq(tsv)}`;
    expect(read(written).text).toBe(
      [
        header,
        `files\tA17\t${q}\tanswered\tanthropic/claude-sonnet-5-5\t8\t2\t0\t1\t1\t1\t0\t-`,
        `files\tA17\t${other}\tnot_answered\tanthropic/claude-sonnet-5-5\t1\t1\t0\t0\t?\t?\t0\tmodel_calls`,
      ].join("\n")
    );
    expect(read(`answer_totals ${shq(tsv)}`).text).toBe(
      "files: 2 answers, 9 model calls, 4 tool calls (gh 3, dispatch 0, web_search 1), writes ?, failed writes ?, refused 0, 1 reached the 8-call bound"
    );
    // An answer's own row, where it names one, before the row given.
    expect(
      read(`answers_tsv files 'between rows' '[{"question":"q","row":"A18","calls":1}]' | cut -f2`)
        .text
    ).toBe("A18");
    const bare = join(dir, "answer-calls-header.tsv");
    expect(read(`answer_calls_header >${shq(bare)}; answer_totals ${shq(bare)}`)).toEqual({
      code: 0,
      text: "",
    });
  });

  // record_result is where every row's result goes, so no row can leave the read out: the row
  // criterion opened is judged there, and so is A13's control, which answers_begin opens, while the
  // other controls, a row of another store and a WAITING are not.
  // read_pass_answers reads every answer of the pass again once it is over: what an answer did after
  // its row's result fails that row, and an answer no row took is named, not lost.
  describe("record_result and read_pass_answers", () => {
    const rigLog = join(dir, "answer-calls-rig.log");
    const rigTsv = join(dir, "answer-calls-rig.tsv");
    /** Runs BODY over a pass whose log begins with an answer no row took, then the pass's read. */
    const recorded = (body: string) => {
      cpSync(logOf([received(other), comment(1, other), answered(other, 2)]), rigLog);
      const result = run(`${rig("record_result")}
${rig("fail_entry")}
${rig("read_pass_answers")}
${rig("criterion")}
${rig("asks_writes")}
${rig("log_lines")}
${rig("answers_begin")}
results=()
declare -A rows_ran=()
answers_row=
answers_named=
answers_taken=
answers_pass_from=0
answer_calls_tsv=${shq(rigTsv)}
daemon_log=${shq(rigLog)}; boot_offset=0
answer_calls_header >"$answer_calls_tsv"
${body}
read_pass_answers "$daemon_log"
printf '%s\\n' "\${results[@]}"`);
      return {
        code: result.code,
        err: result.err,
        results: result.out
          .trimEnd()
          .split("\n")
          .filter((line) => !line.startsWith("== ") && !/^(PASS|FAIL|WAITING) /.test(line)),
        tsv: readFileSync(rigTsv, "utf8").trimEnd().split("\n"),
      };
    };
    const asked = (lines: Line[], ...writes: string[]) =>
      recorded(`criterion A17 'a row asking for a comment'
asks_writes ${writes.map(shq).join(" ")}
cat ${shq(logOf(lines))} >>"$daemon_log"
record_result A17 PASS "its own read held"
record_result "A17 control" PASS "with answers removed, nothing held"`);

    test("passes the row whose answers wrote what its questions ask for, and ends its detail with their counts", () => {
      const result = asked([received(q), comment(1), answered(q, 2)], "gh pr comment");
      expect(result.code).toBe(0);
      expect(result.results).toEqual([
        "files|A17|PASS|its own read held; its answers: c0ffee01 model calls 2, gh 1, dispatch 0, web_search 0, writes 1, failed writes 0, refused 0",
        "files|A17 control|PASS|with answers removed, nothing held",
      ]);
      // The answer the log named before the row began is no answer of the row's: no row took it,
      // and the pass's read names it, in the transcript and in its own line.
      expect(result.tsv).toEqual([
        header,
        `files\tbetween rows\t${other}\tanswered\tanthropic/claude-sonnet-5-5\t2\t1\t0\t0\t1\t0\t0\t-`,
        `files\tA17\t${q}\tanswered\tanthropic/claude-sonnet-5-5\t2\t1\t0\t0\t1\t0\t0\t-`,
      ]);
      expect(result.err).toContain(
        "an answer no row read, first named between two rows: 0dd0dd0d model calls 2, gh 1, dispatch 0, web_search 0, writes 1, failed writes 0, refused 0; it wrote gh #1 pr comment 7"
      );
    });

    test("fails the row's PASS on a write its questions did not ask for, naming it, and on a read that cannot tell", () => {
      const extra = dispatch(q, 2, ["comment", "--issue", "ALX-9", "--body", "placeholder"], {
        write: true,
      });
      const result = asked([received(q), comment(1), extra, answered(q, 3)], "gh pr comment");
      expect(result.results[0]).toBe(
        "files|A17|FAIL|its own read held; its answers wrote c0ffee01 gh #1 pr comment 7 -R acme/widgets --body done <!-- legion: {} --> [gh pr comment], c0ffee01 dispatch #2 comment --issue ALX-9 --body placeholder [dispatch comment], where its questions ask for gh pr comment; its answers: c0ffee01 model calls 3, gh 1, dispatch 1, web_search 0, writes 2, failed writes 0, refused 0"
      );
      expect(result.results[1]).toBe("files|A17 control|PASS|with answers removed, nothing held");
      // A row that declares nothing asks for no write.
      expect(asked([received(q), comment(1), answered(q, 2)]).results[0]).toMatch(
        /^files\|A17\|FAIL\|/
      );
      expect(
        asked([received(q), unwritten(comment(1)), answered(q, 2)], "gh pr comment").results[0]
      ).toMatch(/^files\|A17\|FAIL\|its own read held; c0ffee01 gh #1 .* carries no write field/);
    });

    // An answer still running when its row recorded its result: what it wrote after is read once the
    // pass is over, fails that row, and is no write of the row after it.
    test("fails a row whose answer wrote after the row recorded its result, and not the row after it", () => {
      const late = [
        dispatch(q, 2, ["comment", "--issue", "ALX-9", "--body", "placeholder"], { write: true }),
        gh(q, 3, ["pr", "comment", "8"], { write: true, exit: 1 }),
        answered(q, 3),
      ];
      const result = recorded(`criterion A17 'a row asking for a comment'
asks_writes 'gh pr comment'
cat ${shq(logOf([received(q), comment(1)]))} >>"$daemon_log"
record_result A17 PASS "its own read held"
cat ${shq(logOf(late))} >>"$daemon_log"
criterion A18 'the row after it'
record_result A18 PASS "its own read held"`);
      expect(result.results).toEqual([
        "files|A17|FAIL|its own read held; after it recorded its result, its answers made calls its read had not reached: c0ffee01 dispatch #2 comment --issue ALX-9 --body placeholder [dispatch comment]; its answers: c0ffee01 model calls 0, gh 1, dispatch 0, web_search 0, writes 1, failed writes 0, refused 0",
        "files|A18|PASS|its own read held; its answers: none",
      ]);
      // Its line counts every call of the pass, the failed write after the result among them.
      expect(result.tsv[2]).toBe(
        `files\tA17\t${q}\tanswered\tanthropic/claude-sonnet-5-5\t3\t2\t1\t0\t2\t1\t0\t-`
      );
      // A failed write after the result posted nothing, and fails nothing.
      const failedOnly = recorded(`criterion A17 'a row asking for a comment'
asks_writes 'gh pr comment'
cat ${shq(logOf([received(q), comment(1)]))} >>"$daemon_log"
record_result A17 PASS "its own read held"
cat ${shq(logOf(late.slice(1)))} >>"$daemon_log"`);
      expect(failedOnly.results[0]).toMatch(/^files\|A17\|PASS\|/);
    });

    test("reads nothing for a WAITING or a row of another store, and fails a row whose log cannot be read", () => {
      // A17 opened, its answer then writing what nobody asked for, and opened again under a blocker:
      // the WAITING reads nothing of the row before it.
      const waiting = recorded(`criterion A17 'a row'
cat ${shq(logOf([comment(1)]))} >>"$daemon_log"
mode=claims-only
app_keys_missing=(LEGION_E2E_REVIEW_APP_KEY_COMMAND)
criterion A17 'a row' || true`);
      expect(waiting.results).toEqual([
        "files|A17|WAITING|(needs LEGION_E2E_REVIEW_APP_KEY_COMMAND): the daemon runs without its workflow, which carries the answer loop and boots only with both role Apps, each minting its tokens from the key its command prints",
      ]);
      // A17 opened under files, whose answer then wrote what nobody asked for, recorded under postgres.
      const elsewhere = recorded(`criterion A17 'a row'
cat ${shq(logOf([comment(1)]))} >>"$daemon_log"
store=postgres
record_result A17 PASS "another store's"`);
      expect(elsewhere.results).toEqual(["postgres|A17|PASS|another store's"]);
      const gone = recorded(`criterion A17 'a row'
answers_log=${shq(join(dir, "no-such-daemon.log"))}
record_result A17 PASS "its own read held"`);
      expect(gone.results[0]).toMatch(
        /^files\|A17\|FAIL\|its own read held; its answers could not be read from .*no-such-daemon\.log after its line 3, so no write of theirs was judged$/
      );
      // A pass read that fails fails every row that took an answer.
      const unread = recorded(`criterion A17 'a row'
asks_writes 'gh pr comment'
cat ${shq(logOf([received(q), comment(1), answered(q, 2)]))} >>"$daemon_log"
record_result A17 PASS "its own read held"
answers_pass_from=not-a-count`);
      expect(unread.results[0]).toMatch(
        /^files\|A17\|FAIL\|its own read held; the read of its answers' calls over .* once the pass ended failed, so a write they made after its result is unread; its answers: c0ffee01 model calls 2, gh 1, dispatch 0, web_search 0, writes 1, failed writes 0, refused 0$/
      );
    });

    // A13's control asks the branch's daemon, with `answers` on, what A13 asks it with them off, and
    // the loop answers: run_a13 opens the row with answers_begin, from the lines the store's log held
    // before that daemon started, and reads the pass again from there for answer-calls.tsv. The row
    // before it asked for a comment; the control asks for none.
    test("judges a row answers_begin opened as asking for no write, from its line of the log and none before", () => {
      const earlier = "e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0";
      const result = recorded(`criterion A17 'a row asking for a comment'
asks_writes 'gh pr comment'
cat ${shq(logOf([received(earlier), comment(1, earlier), answered(earlier, 2)]))} >>"$daemon_log"
record_result A17 PASS "its own read held"
from=$(log_lines "$daemon_log")
cat ${shq(logOf([received(q), comment(1), answered(q, 2)]))} >>"$daemon_log"
answers_taken=
answers_begin 'A13 control' "$daemon_log" "$from" every
record_result 'A13 control' PASS "with answers on, A13's comparison with the base commit failed"
answers_pass_from=$from`);
      expect(result.results).toEqual([
        "files|A17|PASS|its own read held; its answers: e0e0e0e0 model calls 2, gh 1, dispatch 0, web_search 0, writes 1, failed writes 0, refused 0",
        "files|A13 control|FAIL|with answers on, A13's comparison with the base commit failed; its answers wrote c0ffee01 gh #1 pr comment 7 -R acme/widgets --body done <!-- legion: {} --> [gh pr comment], where its questions ask for no write; its answers: c0ffee01 model calls 2, gh 1, dispatch 0, web_search 0, writes 1, failed writes 0, refused 0",
      ]);
      // The answers with no line past that one, each of which wrote too, are none of the row's, and
      // no line of the file the pass's read writes again from there.
      expect(result.tsv).toEqual([
        header,
        `files\tA13 control\t${q}\tanswered\tanthropic/claude-sonnet-5-5\t2\t1\t0\t0\t1\t0\t0\t-`,
      ]);
      expect(result.err).not.toContain("an answer no row read");
    });

    // The pass's last daemon may stop with a question `generating`, which the control's daemon,
    // `answers` on, answers again at its boot: the question's first line comes before the control's
    // count and its later calls after. Under the control's rule (answers_begin's `every`) it is the
    // row's, counted from the count on; under criterion's it stays the row's that named it first.
    test("takes as A13 control's every question with a line past its count, counted from there, and criterion's rows not", () => {
      const later = [
        dispatch(other, 2, ["comment", "--issue", "ALX-9", "--body", "placeholder"], {
          write: true,
        }),
        answered(other, 3),
      ];
      const control = recorded(`from=$(log_lines "$daemon_log")
cat ${shq(logOf(later))} >>"$daemon_log"
answers_taken=
answers_begin 'A13 control' "$daemon_log" "$from" every
record_result 'A13 control' PASS "with answers on, A13's comparison with the base commit failed"
answers_pass_from=$from`);
      expect(control.results).toEqual([
        "files|A13 control|FAIL|with answers on, A13's comparison with the base commit failed; its answers wrote 0dd0dd0d dispatch #2 comment --issue ALX-9 --body placeholder [dispatch comment], where its questions ask for no write; its answers: 0dd0dd0d model calls 3, gh 0, dispatch 1, web_search 0, writes 1, failed writes 0, refused 0",
      ]);
      // Its line counts what it did under the control's daemon alone: not the gh comment, nor the
      // two model calls, its first run made before the count.
      expect(control.tsv).toEqual([
        header,
        `files\tA13 control\t${other}\tanswered\tanthropic/claude-sonnet-5-5\t3\t0\t1\t0\t1\t0\t0\t-`,
      ]);
      expect(control.err).not.toContain("an answer no row read");
      const row = recorded(`criterion A17 'a row'
cat ${shq(logOf(later))} >>"$daemon_log"
record_result A17 PASS "its own read held"`);
      expect(row.results).toEqual(["files|A17|PASS|its own read held; its answers: none"]);
    });
  });
});

host.describe("the stopped agents' conversations", () => {
  test("conversation_text reads a session file and the session table's row alike", () => {
    const file = read("conversation_text architect | jq -s length");
    expect(file.text).toBe("8");
    const row = read(
      `store=postgres; pg_rows=${shq(sessionRows)}; conversation_text architect | jq -s length`
    );
    expect(row).toEqual({ code: 0, text: "8" });
    const reviewerRows = JSON.stringify([{ text: readFileSync(conversations.reviewer, "utf8") }]);
    expect(
      read(
        `store=postgres; pg_rows=${shq(reviewerRows)}; conversation_text pre_change | jq -s length`
      ).text
    ).toBe("6");
  });

  test("a session the table holds no row for reads as nothing, not as jq's null", () => {
    expect(read("store=postgres; pg_rows='[]'; conversation_text architect")).toEqual({
      code: 0,
      text: "",
    });
    expect(read("store=postgres; pg_rows='[]'; appended_exchanges architect")).toEqual({
      code: 0,
      text: "0",
    });
    expect(read("conversation_text empty")).toEqual({ code: 0, text: "" });
  });

  test("conversation_holds reads what the conversation carries", () => {
    expect(run(`conversation_holds twice '"type":"compaction"'`).code).toBe(0);
    expect(run(`conversation_holds architect '"type":"compaction"'`).code).toBe(1);
    expect(run(`conversation_holds empty '"type":"compaction"'`).code).toBe(1);
  });

  // A conversation read from the session table is one jq string. If grep -q stops at its
  // first match, under pipefail jq's write into the closed pipe can fail the whole read.
  test("conversation_holds finds a needle early in a long conversation read from the session table", () => {
    const rows = join(dir, "long-conversation-rows.json");
    writeFileSync(rows, JSON.stringify([{ text: `stage4b-fixture\n${"x".repeat(1 << 20)}\n` }]));
    const body = `store=postgres; pg_rows=$(cat ${shq(rows)})`;
    expect(run(`${body}; conversation_holds architect stage4b-fixture`).code).toBe(0);
    expect(run(`${body}; conversation_holds architect never-written`).code).toBe(1);
  });

  // The same read under the files store: a session file longer than the pipe's buffer, whose
  // `cat` a search that stops early would leave writing into a closed pipe.
  test("conversation_holds finds a needle early in a long session file", () => {
    const file = join(dir, "long-conversation.jsonl");
    writeFileSync(file, `stage4b-fixture\n${"x".repeat(1 << 20)}\n`);
    const body = `agent[files:long.file]=${shq(file)}`;
    expect(run(`${body}; conversation_holds long stage4b-fixture`).code).toBe(0);
    expect(run(`${body}; conversation_holds long never-written`).code).toBe(1);
    expect(run("conversation_holds gone stage4b-fixture").code).toBe(1);
  });

  // A15 reads the file's words after its own question, and its control after the control's own
  // question, which a conversation still holding A15's answer never received: the read must not
  // find the earlier answer for a question the conversation does not hold.
  test("conversation_holds_after reads what followed one question alone", () => {
    const asked = "'question in-order-1 of run 4242, A9'";
    expect(run(`conversation_holds_after architect VIOLET-OTTER-88 ${asked}`).code).toBe(0);
    // Before the question, and only in the question's own entry, is not after it.
    expect(
      run(`conversation_holds_after architect 'Decide the cache strategy' ${asked}`).code
    ).toBe(1);
    expect(run(`conversation_holds_after architect 'Which cache strategy' ${asked}`).code).toBe(1);
    // A control's question the conversation never received.
    const control = "'question in-order-1 of run 4242, control of A9'";
    expect(run(`conversation_holds_after architect VIOLET-OTTER-88 ${control}`).code).toBe(1);
    const rows = `store=postgres; pg_rows=${shq(sessionRows)}`;
    expect(run(`${rows}; conversation_holds_after architect VIOLET-OTTER-88 ${asked}`).code).toBe(
      0
    );
    expect(run(`conversation_holds_after architect VIOLET-OTTER-88 ''`).code).toBe(1);
    expect(run(`conversation_holds_after empty VIOLET-OTTER-88 ${asked}`).code).toBe(1);
    expect(run(`conversation_holds_after gone VIOLET-OTTER-88 ${asked}`).code).toBe(1);
  });

  test("text_compactions accepts Oh My Pi summaries irrespective of their metadata", () => {
    expect(read("text_compactions twice")).toEqual({ code: 0, text: "1" });
    expect(read("text_compactions snapcompact")).toEqual({ code: 0, text: "2" });
    expect(run(`conversation_holds snapcompact '"type":"compaction"'`).code).toBe(0);
    expect(read("text_compactions architect")).toEqual({ code: 0, text: "0" });
    expect(read("store=postgres; pg_rows='[]'; text_compactions architect")).toEqual({
      code: 0,
      text: "0",
    });
    expect(read("text_compactions empty")).toEqual({ code: 0, text: "0" });
  });

  test("notices_in_conversation counts what reached the agent, never its own words", () => {
    expect(read(`notices_in_conversation architect 'question in-order-1 of run 4242'`).text).toBe(
      "1"
    );
    // The agent said this itself, twice: no notice carried it.
    expect(read(`notices_in_conversation architect VIOLET-OTTER-88`).text).toBe("0");
    expect(read(`notices_in_conversation empty VIOLET-OTTER-88`)).toEqual({ code: 0, text: "0" });
  });

  test("appended_exchanges pairs Oh My Pi marked user turns with reply tool calls", () => {
    expect(read("appended_exchanges architect").text).toBe("1");
    expect(read("appended_exchanges twice").text).toBe("2");
    expect(read("appended_exchanges architect a1a1a1a1b2b2b2b2").text).toBe("1");
    expect(read("appended_exchanges architect q-zzz").text).toBe("0");
    expect(read("appended_exchanges pre_change").text).toBe("1");
    expect(read("appended_exchanges plain").text).toBe("0");
    expect(read("appended_exchanges plain b2b2b2b2c3c3c3c3").text).toBe("0");
    expect(read("appended_exchanges empty")).toEqual({ code: 0, text: "0" });
  });

  // The last reply may answer an earlier message the architect took in the same turn, not the
  // task. The read takes every reply after the task, the last entry not the agent's own that
  // holds the needle.
  test("assistant_texts_after reads every reply of the turn the needle's entry started", () => {
    const inOrder = "'question in-order-1 of run 4242'";
    // Both replies after it are read, the key in the first, and the reply before it is not.
    expect(read(`assistant_texts_after architect ${inOrder}`)).toEqual({
      code: 0,
      text: "The write-through cache, codename VIOLET-OTTER-88.\nBoth answers are in my conversation now: VIOLET-OTTER-88 and the 20-run rerun.",
    });
    expect(
      run(`answer_holds architect-decision "$(assistant_texts_after architect ${inOrder})"`).code
    ).toBe(0);
    // The last reply alone lacks the key: a read of it alone fails a turn that answered.
    expect(
      run(
        `answer_holds architect-decision 'Both answers are in my conversation now: VIOLET-OTTER-88 and the 20-run rerun.'`
      ).code
    ).toBe(1);
    // Asked twice, the turn read is the one the last of the two started.
    expect(read(`assistant_texts_after twice ${inOrder}`).text).toBe(
      "The write-through cache, codename VIOLET-OTTER-88."
    );
    // No entry holds the needle, or only the agent's own words do: nothing is read.
    expect(read("assistant_texts_after architect 'question after-resume of run 4242'")).toEqual({
      code: 0,
      text: "",
    });
    expect(read("assistant_texts_after architect 'opened the ask'")).toEqual({ code: 0, text: "" });
    expect(read(`assistant_texts_after empty ${inOrder}`)).toEqual({ code: 0, text: "" });
    expect(
      read(`store=postgres; pg_rows='[]'; assistant_texts_after architect ${inOrder}`)
    ).toEqual({ code: 0, text: "" });
  });

  test("the stored thinking signature must appear in a Messages thinking block", () => {
    const signature = "c2lnbmF0dXJlLW9uZS1mb3ItdGhlLXJlcGxheQ==";
    const request = (role: string, type: string, value: string) =>
      shq(JSON.stringify({ messages: [{ role, content: [{ type, signature: value }] }] }));
    const session = '"$(conversation_text pre_change)"';
    expect(
      read(`omp_signed_replay ${session} ${request("assistant", "thinking", signature)}`).text
    ).toBe("1/1");
    expect(
      read(`omp_signed_replay ${session} ${request("assistant", "thinking", `${signature}x`)}`).text
    ).toBe("0/1");
    expect(read(`omp_signed_replay ${session} ${request("user", "text", signature)}`).text).toBe(
      "0/1"
    );
    expect(read("omp_signed_replay '' null").text).toBe("0/0");
  });

  test("the signed-thinking prerequisite reads assistant blocks from either session store", () => {
    const signed = { type: "thinking", thinking: "A blocker.", thinkingSignature: "signed" };
    const cases = [
      { role: "assistant", block: signed, code: 0 },
      { role: "assistant", block: { type: "text", text: "A blocker." }, code: 1 },
      { role: "assistant", block: { ...signed, thinkingSignature: "" }, code: 1 },
      { role: "user", block: signed, code: 1 },
    ];
    const file = join(dir, "signed-thinking.jsonl");
    for (const { role, block, code } of cases) {
      const text = `${JSON.stringify({ type: "message", message: { role, content: [block] } })}\n`;
      writeFileSync(file, text);
      const rows = shq(JSON.stringify([{ text }]));
      expect(
        run(
          `agent[files:pre_change.file]=${shq(file)}; conversation_holds_signed_thinking pre_change`
        ).code
      ).toBe(code);
      expect(
        run(`store=postgres; pg_rows=${rows}; conversation_holds_signed_thinking pre_change`).code
      ).toBe(code);
    }
    expect(run("conversation_holds_signed_thinking empty").code).toBe(1);
    expect(run("conversation_holds_signed_thinking gone").code).toBe(1);
  });

  for (const { name, signedAt, rejected } of [
    { name: "keeps the first signed session without retrying", signedAt: 1, rejected: [] },
    { name: "keeps the signed second session after a retry", signedAt: 2, rejected: [1] },
    { name: "fails with all three unsigned session IDs", signedAt: 0, rejected: [1, 2, 3] },
  ]) {
    test(`pre-change reviewer bring-up ${name}`, () => {
      const files = ["", ...[1, 2, 3].map((id) => join(dir, `reviewer-${signedAt}-${id}.jsonl`))];
      for (const [id, file] of files.entries()) {
        if (id === 0) continue;
        if (id === signedAt) {
          cpSync(conversations.reviewer, file);
        } else {
          writeFileSync(
            file,
            '{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"SBOM-ZINC-512"}]}}\n'
          );
        }
      }
      const result = run(`${rig("fail")}
${rig("claim_is")}
${rig("await_turn")}
${rig("resume_fresh_session")}
${rig("produce_pre_change")}
check=bring-up
questions_file=${shq(liveQuestions)}
work=$fixtures; omp_bin=omp; base_home=home; base_profile=base
agent[files:pre_change.tree]=tree
agent[files:pre_change.issue]=child
files=(${files.map(shq).join(" ")})
session_number=1
session=reviewer-1
reviewer_state=idle
architect_state=ready
expected_task=$(jq -er .agents.pre_change.task "$questions_file")
write_legion_config() { :; }
a22_run_base_control=0
answer_broker_register() { :; }
claim_token() { printf '%s-%s\\n' "$1" "$2"; }
daemon_up=no
start_daemon() { daemon_up=yes; }
review_pull_request() {
  [ "$1" = child ] && [ "$daemon_up" = no ]
  review_pr_number=41 review_pr_head=headsha
  printf 'opened %s\\n' "$1" >&2
}
record_reviewed_issue() {
  [ "$daemon_up" = no ]
  printf 'recorded %s\\n' "$*" >&2
}
pg_sql() { :; }
provision_workspace() { :; }
write_prompt() { :; }
spawn_agent() {
  [[ "$1 $2 $3 $4" = 'pre_change reviewer tree child' && "$5" = "$expected_task" ]]
  agent[files:pre_change.token]=child-reviewer
  agent[files:pre_change.issue]=$4
  agent[files:pre_change.role]=$2
}
claim_json() {
  case "$1" in
    child-reviewer)
      jq -cn --arg state "$reviewer_state" --arg session "$session" --arg file "\${files[$session_number]}" \
        '{state: $state, session: $session, sessionFile: $file, pending: null}' ;;
    tree-architect) jq -cn --arg state "$architect_state" '{state: $state}' ;;
    *) return 1 ;;
  esac
}
claims_cmd() {
  case "$*" in
    'spawn --json --tree tree --issue tree --role architect --prompt-file ') return 0 ;;
    'suspend --claim child-reviewer')
      [ "$reviewer_state" = idle ]
      reviewer_state=suspended ;;
    'suspend --claim tree-architect') architect_state=suspended ;;
    "forget-session --claim child-reviewer --session $session")
      [[ "$reviewer_state" = suspended && -n "$session" ]]
      session= ;;
    'resume --claim child-reviewer')
      [[ "$reviewer_state" = suspended && -z "$session" ]]
      session_number=$((session_number + 1))
      session=reviewer-$session_number
      reviewer_state=ready ;;
    *) return 1 ;;
  esac
  printf 'claims %s\\n' "$*" >&2
}
deliver_task() {
  [[ "$1" = child-reviewer && "$2" = "$expected_task" && "$reviewer_state" = ready ]]
  printf 'deliver %s\\n' "$session" >&2
  reviewer_state=idle
}
until_true() {
  shift 2
  "$@"
}
stop_daemon() { daemon_up=no; }
carry_pre_change_session() {
  printf '%s\\n' "\${agent[files:pre_change.session]}" "\${agent[files:pre_change.file]}"
}
produce_pre_change`);

      const forgotten = rejected.slice(0, 2);
      const events = forgotten.flatMap((id) => [
        "claims suspend --claim child-reviewer",
        `claims forget-session --claim child-reviewer --session reviewer-${id}`,
        "claims resume --claim child-reviewer",
        `deliver reviewer-${id + 1}`,
      ]);
      if (signedAt) {
        events.push(
          "claims suspend --claim child-reviewer",
          "claims suspend --claim tree-architect"
        );
      }
      // The reviewer's issue and its pull request are recorded, with the daemon stopped, before
      // any claim spawns: the daemon launches a reviewer only on commits its record holds.
      expect(
        result.err.split("\n").filter((line) => /^(opened|recorded|claims|deliver) /.test(line))
      ).toEqual([
        "opened child",
        "recorded child tree tree Answer loop proof child: before the change 41 headsha",
        ...events,
      ]);
      for (const id of forgotten) {
        expect(result.err).toContain(
          `NOTE the pre-change reviewer's claim forgets session reviewer-${id} `
        );
      }
      if (signedAt) {
        expect(result.code).toBe(0);
        expect(result.out).toBe(`reviewer-${signedAt}\n${files[signedAt]}\n`);
        expect(result.err).toContain(
          `NOTE pre-change reviewer session reviewer-${signedAt} holds signed thinking (attempt ${signedAt} of 3)`
        );
      } else {
        expect(result.code).toBe(1);
        expect(result.out).toBe("");
        expect(result.err).toContain(
          "NOTE pre-change reviewer session reviewer-3 holds no signed thinking"
        );
        expect(result.err).toContain(
          "FAIL bring-up: none of the 3 pre-change reviewer sessions held a signed thinking block: reviewer-1 reviewer-2 reviewer-3\n"
        );
      }
    });
  }

  test("omp_thinking_level reads the level a conversation last ran at, off where none is named", () => {
    expect(read('omp_thinking_level "$(conversation_text gpt)"')).toEqual({
      code: 0,
      text: "high",
    });
    // Its last change names no level, which the loop's reader takes as off, not as the high
    // before it.
    expect(read('omp_thinking_level "$(conversation_text gpt_plain)"').text).toBe("off");
    expect(read('omp_thinking_level "$(conversation_text architect)"').text).toBe("off");
    expect(read('omp_thinking_level ""')).toEqual({ code: 0, text: "off" });
  });

  test("A26 checks the advertised tool names and prompt across all three request formats", () => {
    const tools = ["gh", "dispatch", "web_search"];
    const boot = shq(JSON.stringify({ msg: "answers: tools", tools }));
    const names = ["reply", ...tools];
    const prompt = "Your tools now: `reply`, `gh`, `dispatch`, `web_search`.";
    const messages = [{ role: "user", content: [{ type: "text", text: prompt }] }];
    const calls = [
      { request_body: { tools: names.map((name) => ({ name })), messages } },
      {
        request_body: { tools: names.map((name) => ({ type: "function", name })), input: messages },
      },
      { request_body: { tools: names.map((name) => ({ function: { name } })), messages } },
      { request_body: { tools: [{ name: "web_search", type: "web_search_20250305" }] } },
    ];
    const args = shq(JSON.stringify(calls));
    expect(
      run(`calls_offer_only ${args} ${boot}; calls_prompt_names_tools ${args} ${boot}`).code
    ).toBe(0);
    const extra = {
      request_body: { tools: [...names, "bash"].map((name) => ({ name })), messages },
    };
    expect(run(`calls_offer_only ${shq(JSON.stringify([...calls, extra]))} ${boot}`).code).toBe(1);
    expect(run(`calls_offer_only '[]' ${boot}`).code).toBe(1);
    expect(run(`calls_offer_only ${args} null`).code).not.toBe(0);
    const wrongPrompt = { request_body: { tools: names.map((name) => ({ name })), messages: [] } };
    expect(
      run(`calls_prompt_names_tools ${shq(JSON.stringify([...calls, wrongPrompt]))} ${boot}`).code
    ).toBe(1);
  });

  test("A26 waits for the last model record after the reply, then reads both calls' tools", () => {
    const a26 = join(dir, "a26-recording");
    mkdirSync(a26);
    const marker = "(question architect-decision of run 4242, A26)";
    const tools = ["gh", "dispatch", "web_search"];
    const names = ["reply", ...tools];
    const messages = [
      {
        role: "user",
        content: [{ type: "text", text: `${marker}\nYour tools now: \`${names.join("`, `")}\`.` }],
      },
    ];
    const call = (ordinal: number) =>
      JSON.stringify({
        label: "daemon-files",
        ordinal,
        path: "/v1/messages",
        request_body: { tools: names.map((name) => ({ name })), messages },
      });
    const boot = shq(JSON.stringify({ msg: "answers: tools", tools }));
    writeFileSync(join(a26, "model-calls.jsonl.daemon-files.started"), "1\n2\n");
    writeFileSync(join(a26, "model-calls.jsonl"), `${call(1)}\n`);
    const readTools = (setup: string) =>
      run(`${rig("said_text")}
${rig("proxy_recording_note")}
${rig("a26_tools_read")}
inbox=$(inbox_listing)
evidence=${shq(a26)}
${setup}
a26_tools_read ${shq(marker)} event-one ${boot} "$inbox"
printf '%s\\n' "$read_said"`);
    const result = readTools(`soft_wait() {
  [[ $1 == 30 && $3 == proxy_recording_settled ]] || return 1
  shift 2
  if "$@"; then return 1; fi
  printf '%s\\n' ${shq(call(2))} >>"$evidence/model-calls.jsonl"
  "$@"
}`);
    expect(result.code).toBe(0);
    expect(result.out).toContain(`captured tools ${JSON.stringify([names, names])};`);
    expect(result.out).not.toContain("the proxy had not finished recording");

    const timedOut = readTools(`printf '3\\n' >>"$evidence/model-calls.jsonl.daemon-files.started"
soft_wait() { return 1; }`);
    expect(timedOut.code).toBe(0);
    expect(timedOut.out).toContain(`captured tools ${JSON.stringify([names, names])};`);
    expect(timedOut.out).toContain("the proxy had not finished recording daemon-files");

    // A reply alone cannot make the control pass with answers removed and no model record.
    const control = run(`${rig("said_text")}
${rig("proxy_recording_note")}
${rig("a26_tools_read")}
inbox=$(inbox_listing); evidence=$bare_evidence
soft_wait() { printf 'unexpected proxy wait\\n' >&2; return 1; }
if a26_tools_read "control of A26" event-one ${boot} "$inbox"; then exit 2; fi
printf '%s\\n' "$read_said"`);
    expect(control.code).toBe(0);
    expect(control.out).toContain("captured tools [];");
    expect(control.out).not.toContain("the proxy had not finished recording");
    expect(control.err).toBe("");
  });

  test("omp_reasoning_items and omp_openai_summary read the reasoning a GPT-6.1 conversation stores", () => {
    const items = 'omp_reasoning_items "$(conversation_text gpt)"';
    // The pin retains faulted messages with tool calls. It does not discard entire turns.
    expect(read(`${items} | jq -c 'map(.id)'`).text).toBe('["rs_failed","rs_one","rs_two"]');
    expect(read(`${items} | jq -r '.[2].encrypted_content'`).text).toBe("gAAAAAB-rs-two-stored");
    // A reasoning item with no encrypted content is none a stateless replay could carry.
    expect(read('omp_reasoning_items "$(conversation_text gpt_plain)"').text).toBe("[]");
    expect(read('omp_reasoning_items "$(conversation_text architect)"').text).toBe("[]");
    expect(read('omp_reasoning_items ""')).toEqual({ code: 0, text: "[]" });
    // The faulted message's tool call also survives the pin's transform.
    expect(read('omp_openai_summary "$(conversation_text gpt)"').text).toBe(
      '{"turns":3,"failed":1,"models":["openai/openai-responses/gpt-6.1-sol"],"tool_calls":2,"reasoning":3,"encrypted":3}'
    );
    expect(read('omp_openai_summary "$(conversation_text gpt_plain)"').text).toBe(
      '{"turns":2,"failed":0,"models":["openai/openai-responses/gpt-6.1-sol"],"tool_calls":1,"reasoning":1,"encrypted":0}'
    );
    // The architect used a reply tool, but stored no OpenAI reasoning.
    expect(
      read(
        `omp_openai_summary "$(conversation_text architect)" | jq -c '[.tool_calls, .encrypted]'`
      ).text
    ).toBe("[1,0]");
    expect(read('omp_openai_summary ""')).toEqual({
      code: 0,
      text: '{"turns":0,"failed":0,"models":[],"tool_calls":0,"reasoning":0,"encrypted":0}',
    });
  });

  test("answer_question_id reads the question out of the loop's marker", () => {
    expect(
      read(`answer_question_id 'the answer <!-- legion-answer:a1a1a1a1b2b2b2b2 -->'`).text
    ).toBe("a1a1a1a1b2b2b2b2");
    expect(read(`answer_question_id "$(inbox_reply event-one)"`).text).toBe("a1a1a1a1b2b2b2b2");
    expect(read(`answer_question_id 'an answer the agent wrote itself'`)).toEqual({
      code: 0,
      text: "",
    });
    expect(read(`answer_question_id ''`)).toEqual({ code: 0, text: "" });
  });

  test("occurrences counts, and counts none without failing", () => {
    expect(read(`occurrences 'a A9) b A9) c' 'A9)'`).text).toBe("2");
    expect(read(`occurrences 'a b c' 'A9)'`)).toEqual({ code: 0, text: "0" });
    expect(read(`occurrences '' 'A9)'`)).toEqual({ code: 0, text: "0" });
  });

  test("question_occurrences counts a question by the whole suffix it was asked with, not by its marker", () => {
    // The resumed request carries the question once and the agent's reply repeats the marker.
    const request = JSON.stringify({
      messages: [
        {
          role: "user",
          content: "What blocked the release? (question pre-change-scan of run 12688, A10-1)",
        },
        {
          role: "assistant",
          content: "The same as for the earlier pre-change-scan questions (including A10-1).",
        },
        { role: "user", content: "And again? (question pre-change-scan of run 12688, A10-2)" },
      ],
    });
    const q = `'${request}'`;
    expect(read(`question_occurrences ${q} pre-change-scan 12688 A10-1`).text).toBe("1");
    expect(read(`question_occurrences ${q} pre-change-scan 12688 A10-2`).text).toBe("1");
    // The marker alone is what counted the question twice.
    expect(read(`occurrences ${q} 'A10-1)'`).text).toBe("2");
    expect(read(`question_occurrences ${q} pre-change-scan 12689 A10-1`)).toEqual({
      code: 0,
      text: "0",
    });
    expect(read(`question_occurrences '' pre-change-scan 12688 A10-1`)).toEqual({
      code: 0,
      text: "0",
    });
    // The ask ends with the same suffix the count looks for.
    expect(read("question_suffix pre-change-scan 12688 'A10 after compaction'").text).toBe(
      "(question pre-change-scan of run 12688, A10 after compaction)"
    );
  });
});

host.describe("the asker's inbox", () => {
  test("inbox_reply prints the answer to an envelope, and nothing for no answer", () => {
    expect(read("inbox_reply event-one").text).toContain("VIOLET-OTTER-88");
    expect(read("inbox_reply event-one").text).toContain("In Reply To: event-one");
    const none = read("inbox_reply event-never");
    expect(none.text).toBe("");
    expect(none.code).not.toBe(0);
    expect(read("evidence=$empty_evidence; inbox_reply event-one").code).not.toBe(0);
    expect(read("evidence=$bare_evidence; inbox_reply event-one")).toEqual({ code: 1, text: "" });
  });

  test("inbox_message strips the reply header and the topic line", () => {
    expect(read("inbox_message event-one").text).toBe(
      "The write-through cache, codename VIOLET-OTTER-88. I decided it before I stopped.\n\n<!-- legion-answer:a1a1a1a1b2b2b2b2 -->"
    );
    expect(read("inbox_message event-never").text).toBe("");
  });

  test("inbox_replies counts a duplicate under one dedupe key as the two it is", () => {
    expect(read("inbox_replies event-one").text).toBe("1");
    expect(read("inbox_replies event-two").text).toBe("2");
    expect(read("inbox_replies event-never").text).toBe("0");
    expect(read("evidence=$empty_evidence; inbox_replies event-one")).toEqual({
      code: 0,
      text: "0",
    });
    expect(read("evidence=$bare_evidence; inbox_replies event-one")).toEqual({
      code: 0,
      text: "0",
    });
  });

  test("replies_to counts each answered event's replies once, however many sends name it", () => {
    // The listener answers a sender's own repeat under one key with its first copy's event, so
    // the sends of one envelope can all name one event: its replies count once, not once a send.
    const inbox = "inbox=$(inbox_listing); replies_to";
    expect(read(`${inbox} event-two event-two event-two "$inbox"`).text).toBe("2");
    expect(read(`${inbox} event-one event-two "$inbox"`).text).toBe("3");
    expect(read(`${inbox} event-one event-never event-one "$inbox"`).text).toBe("1");
    expect(read(`${inbox} event-never "$inbox"`).text).toBe("0");
    expect(read(`evidence=$empty_evidence; ${inbox} event-one event-one "$inbox"`)).toEqual({
      code: 0,
      text: "0",
    });
    expect(read(`evidence=$bare_evidence; ${inbox} event-one "$inbox"`)).toEqual({
      code: 0,
      text: "0",
    });
    // Given the listing the row or the control read once, it counts that and not the file, which
    // is gone.
    expect(
      read(
        'inbox=$(inbox_listing); evidence=$bare_evidence; replies_to event-one event-two "$inbox"'
      ).text
    ).toBe("3");
  });

  // A read that takes a list of events before the listing would read an event left in the
  // listing's place as an inbox holding no reply, and a leg that wants none would pass on it.
  test("replies_to requires the inbox listing after its events, and fails saying so when handed none", () => {
    for (const call of [
      "replies_to event-one event-two",
      "replies_to event-two ''",
      "replies_to",
      "replies_to '' event-one",
    ]) {
      const result = run(call);
      expect(result.code, call).toBe(1);
      expect(result.out, call).toBe("");
      expect(result.err, call).toContain("handed no inbox listing (inbox_listing)");
    }
    expect(run("replies_to event-one event-two").err).toContain('but "event-two" in its place');
    expect(run("replies_to event-two ''").err).toContain("and nothing in its place");
    // `null`, an inbox the run never recorded, is a listing, and holds no reply.
    expect(read("replies_to event-one null")).toEqual({ code: 0, text: "0" });
    expect(read("replies_to null")).toEqual({ code: 0, text: "0" });
  });

  test("a8_once_read and a10_gpt_read take the inbox listing after their sends, and fail saying so when handed none", () => {
    const once = (args: string) =>
      run(`${rig("a8_once_read")}
agent[files:planner.session]=session-planner
daemon_log=$empty_log; boot_offset=0
inbox=$(inbox_listing)
if a8_once_read ${args}; then echo held; else echo failed; fi
echo "$read_said"`).out;
    // The planner's one stored hand-off (the listener's log) and the one reply to its event.
    expect(once('0 "200 event-one" "200 event-one" "$inbox"')).toMatch(
      /^held\none envelope 2 time\(s\) \(listener 200 200, answered events event-one event-one\): hand-offs the stream stored for them 1; replies on the asker's topic 1;/
    );
    // An inbox the run never recorded is a listing, and holds no reply.
    expect(once('0 "200 event-one" "200 event-one" null')).toMatch(
      /^failed\n.*replies on the asker's topic 0;/
    );
    // No listing at all, the listing left out, and the listing where the read took it before.
    expect(once('0 "200 event-one" "200 event-one"')).toBe(
      'failed\nhanded no inbox listing (inbox_listing), but "200 event-one" in its place\n'
    );
    expect(once('0 "$inbox" "200 event-one"')).toBe(
      'failed\nhanded no inbox listing (inbox_listing), but "200 event-one" in its place\n'
    );
    expect(once('0 "" "200 event-one"')).toBe(
      'failed\nhanded no inbox listing (inbox_listing), but "200 event-one" in its place\n'
    );
    expect(once("0")).toBe(
      "failed\nhanded no inbox listing (inbox_listing), and nothing in its place\n"
    );

    const gpt = (args: string) =>
      run(`${rig("said_text")}
${rig("proxy_recording_note")}
${rig("a10_gpt_read")}
gpt_model=openai/gpt-6.1-sol; gpt_model_id=gpt-6.1-sol
inbox=$(inbox_listing); evidence=$gpt_evidence
if a10_gpt_read ${args}; then echo held; else echo failed; fi
echo "$read_said"`);
    // Handed the listing last, it reads each ID:EVENT's reply from that listing, not the file.
    const judged = gpt('A10-gpt 0 gpt-repository-module:event-one "$inbox"');
    expect(judged.out).toMatch(/^failed\nGPT-6\.1: /);
    expect(judged.err).toContain("GPT-6.1: A10-gpt-1 (gpt-repository-module): event event-one;");
    expect(judged.err).toContain("reply: In Reply To: event-one Message: The write-through cache");
    for (const args of [
      "A10-gpt 0 gpt-repository-module:event-one",
      'A10-gpt 0 "$inbox" gpt-repository-module:event-one',
      "A10-gpt 0 '' gpt-repository-module:event-one",
    ]) {
      expect(gpt(args).out, args).toBe(
        'failed\nhanded no inbox listing (inbox_listing), but "gpt-repository-module:event-one" in its place\n'
      );
    }
    expect(gpt("A10-gpt 0").out).toBe(
      "failed\nhanded no inbox listing (inbox_listing), and nothing in its place\n"
    );
  });

  test("first_reply_of reads which answer reached the asker first, not which was asked first", () => {
    expect(read("first_reply_of event-two event-one").text).toContain(
      "I decided it before I stopped"
    );
    expect(read("first_reply_of event-one event-two").text).toContain(
      "I decided it before I stopped"
    );
    expect(read("first_reply_of event-never event-also-never")).toEqual({ code: 0, text: "" });
    expect(read("evidence=$empty_evidence; first_reply_of event-one event-two")).toEqual({
      code: 0,
      text: "",
    });
  });

  test("controller_notices counts the stand-in's own notices alone", () => {
    expect(read("controller_notices agent-decision comment-77").text).toBe("1");
    expect(read("controller_notices agent-decision comment-78").text).toBe("0");
    expect(read("store=postgres; controller_notices agent-decision comment-78").text).toBe("1");
    expect(read("store=postgres; controller_notices agent-decision comment-77").text).toBe("0");
    expect(read("controller_notices agent-decision comment-404").text).toBe("0");
    expect(read("controller_notices other-kind comment-77").text).toBe("0");
    expect(read("evidence=$empty_evidence; controller_notices agent-decision comment-77")).toEqual({
      code: 0,
      text: "0",
    });
    expect(read("evidence=$bare_evidence; controller_notices agent-decision comment-77")).toEqual({
      code: 0,
      text: "0",
    });
  });

  // A send the listener named no event for is answered by nothing: `In Reply To: ` alone is in
  // every reply, and read as an event it took another question's answer for its own. A control
  // whose message was not taken must read no answer, never every answer.
  test("the inbox reads an empty event as no send, never as every reply", () => {
    expect(read('inbox_reply ""')).toEqual({ code: 1, text: "" });
    expect(read('inbox_message ""').text).toBe("");
    expect(read('inbox_replies ""')).toEqual({ code: 0, text: "0" });
    expect(read("replies_to '' \"$(inbox_listing)\"")).toEqual({ code: 0, text: "0" });
    expect(read('first_reply_of "" event-one')).toEqual({ code: 1, text: "" });
    expect(read('first_reply_of event-one ""')).toEqual({ code: 1, text: "" });
    expect(read('controller_notices agent-decision ""')).toEqual({ code: 0, text: "0" });
  });

  test("replied_with_keys reads one event's reply for its question's keys", () => {
    expect(read("replied_with_keys event-one architect-decision")).toEqual({ code: 0, text: "" });
    expect(read("replied_with_keys event-two architect-decision")).toEqual({
      code: 1,
      text: "write-through",
    });
    expect(read("replied_with_keys event-never architect-decision")).toEqual({
      code: 1,
      text: "no reply to event-never",
    });
    expect(read('replied_with_keys "" architect-decision')).toEqual({
      code: 1,
      text: "no reply to a send the listener named no event for",
    });
    expect(
      read("evidence=$empty_evidence; replied_with_keys event-one architect-decision").code
    ).toBe(1);
  });

  // A7 reads that nothing was posted in answer to the question the loop forwarded to the running
  // agent; its control places a reply carrying the loop's mark there, and the read must see it.
  test("no_reply_to holds only for a send nothing answered", () => {
    expect(run("no_reply_to event-never").code).toBe(0);
    expect(run("no_reply_to event-one").code).toBe(1);
    expect(run("no_reply_to event-two").code).toBe(1);
    expect(run('no_reply_to ""').code).toBe(1);
    expect(run("evidence=$bare_evidence; no_reply_to event-one").code).toBe(0);
  });
});

host.describe("the listener's log", () => {
  test("listener_handoffs_to counts every hand-off for a session's daemon", () => {
    expect(read("listener_handoffs_to session-tester-old").text).toBe("2");
    expect(read("listener_handoffs_to session-architect").text).toBe("1");
    expect(read("listener_handoffs_to session-never").text).toBe("0");
    expect(read("evidence=$empty_evidence; listener_handoffs_to session-tester-old")).toEqual({
      code: 0,
      text: "0",
    });
  });

  test("listener_stored_handoffs_to counts the hand-offs the stream stored, not its repeats", () => {
    // The planner's three sends under one key: one hand-off stored, two the stream recognised as
    // that copy (duplicate: true). A line from before the field was logged counts as stored.
    expect(read("listener_handoffs_to session-planner").text).toBe("3");
    expect(read("listener_stored_handoffs_to session-planner").text).toBe("1");
    expect(read("listener_stored_handoffs_to session-tester-old").text).toBe("2");
    expect(read("listener_stored_handoffs_to session-never").text).toBe("0");
    expect(read("evidence=$empty_evidence; listener_stored_handoffs_to session-planner")).toEqual({
      code: 0,
      text: "0",
    });
  });
});

host.test(
  "a8_own_wait_seconds adds the listener's retry window and acknowledgement timeout",
  () => {
    const root = join(dir, "a8-listener-source");
    const listener = join(root, "packages", "envoy", "cmd", "listener");
    const unplaceable = join(listener, "unplaceable_delivery.go");
    const durable = join(listener, "durable.go");
    mkdirSync(listener, { recursive: true });
    const window = "const defaultUnplaceableRetryWindow = 17 * time.Second\n";
    const retry = "const (\n\tconsumerAckWait = 4 * time.Second\n)\n";
    writeFileSync(unplaceable, window);
    writeFileSync(durable, retry);

    const command = `a8_own_wait_seconds ${shq(root)}`;
    expect(read(command)).toEqual({ code: 0, text: "21" });

    writeFileSync(unplaceable, `// ${window}`);
    const missingWindow = run(command);
    expect(missingWindow.code).toBe(1);
    expect(missingWindow.err).toContain("could not read defaultUnplaceableRetryWindow");

    writeFileSync(unplaceable, window);
    writeFileSync(durable, retry.replace("consumerAckWait", "differentConstant"));
    const missingRetry = run(command);
    expect(missingRetry.code).toBe(1);
    expect(missingRetry.err).toContain("could not read consumerAckWait");
  }
);

host.describe("the listener's answers", () => {
  const controller = "legion-e2eal-controller-4242-files";
  const lane = "notifications.legion.alf4242.controller";
  /** The answer to the files controller stand-in's registration once it holds its controller role. */
  const registered = JSON.stringify({
    session_id: controller,
    machine_id: "legion-e2eal-1",
    dir: "/work",
    topics: [
      `notifications.agent.${controller}`,
      lane,
      "notifications.role.legion-alf4242-controller",
    ],
    updated_at: 1794867234870,
    delivery: {
      mode: "consumer",
      subject: `notifications.envoy.deliver.${controller}`,
      stream_id: "stream-1",
      consumer_start: 12,
    },
  });

  test("consumer_registration reads the consumer a registration was given and the topics it stored", () => {
    expect(run(`consumer_registration ${shq(registered)} ${controller} ${lane}`).code).toBe(0);
    expect(run(`consumer_registration ${shq(registered)} ${controller}`).code).toBe(0);
    // The listener omitted the lane when the session had not yet claimed the controller role.
    const laneless = JSON.stringify({
      ...JSON.parse(registered),
      topics: [`notifications.agent.${controller}`],
      warnings: ["notifications.legion.alf4242.controller was not registered: …"],
    });
    expect(run(`consumer_registration ${shq(laneless)} ${controller}`).code).toBe(0);
    expect(run(`consumer_registration ${shq(laneless)} ${controller} ${lane}`).code).toBe(1);
    // The listener's refusal of a registration that asks for no consumer names no delivery.
    const refused = JSON.stringify({
      error: "this listener delivers to a session only from its own consumer",
      reason: "not_requested",
    });
    expect(run(`consumer_registration ${shq(refused)} ${controller}`).code).toBe(1);
    // A consumer relayed on another session's subject is no delivery the inbox reads.
    expect(run(`consumer_registration ${shq(registered)} legion-e2eal-asker-4242`).code).toBe(1);
    const elsewhere = JSON.stringify({
      ...JSON.parse(registered),
      delivery: { mode: "consumer", subject: "notifications.envoy.deliver.another-session" },
    });
    expect(run(`consumer_registration ${shq(elsewhere)} ${controller}`).code).toBe(1);
    expect(run(`consumer_registration '' ${controller}`).code).toBe(1);
    // A body that is no JSON at all (curl's own error text) is no registration either.
    expect(run(`consumer_registration 'not json' ${controller}`).code).not.toBe(0);
  });

  test("stored_for_stopped reads a send stored for a stopped session, never a hand-off", () => {
    const stored = readFileSync(join(data, "a13", "branch", "files", "send.body"), "utf8").trim();
    expect(run(`stored_for_stopped ${shq(stored)} session-architect`).code).toBe(0);
    expect(run(`stored_for_stopped ${shq(stored)} session-planner`).code).toBe(1);
    // A send handed to the stopped agent's daemon names its recipient and no state.
    const handedOff = JSON.stringify({ ...JSON.parse(stored), state: "" });
    expect(run(`stored_for_stopped ${shq(handedOff)} session-architect`).code).toBe(1);
    const refused = `{"error":"no live session session-architect","state":"gone"}`;
    expect(run(`stored_for_stopped '${refused}' session-architect`).code).toBe(1);
    expect(run(`stored_for_stopped '' session-architect`).code).toBe(1);
  });
});

host.test("register_asker gives each controller stand-in only its pass's role and lane", () => {
  const result = run(`${rig("register_asker")}
stores="files postgres"; asker_session=asker-session; stand_in_instance=inbox-instance
declare -A seen=()
register_stand_in() {
  printf '%s %s\\n' "$1" "\${3:-}"
  [ "$1" != "$asker_session" ] || return 0
  if [ -z "\${seen[$1]:-}" ]; then
    seen[$1]=1
    return 1
  fi
}
listener_url() { printf '%s\\n' "$1"; }
envoy() { jq -r '[.session_id, .role, .client_instance_id] | join(" ")' <<<"$5"; }
register_asker`);
  expect(result.code).toBe(0);
  expect(result.out.trimEnd().split("\n")).toEqual([
    "asker-session ",
    "legion-e2eal-controller-4242-files notifications.legion.alf4242.controller",
    "legion-e2eal-controller-4242-files legion-alf4242-controller inbox-instance",
    "legion-e2eal-controller-4242-files notifications.legion.alf4242.controller",
    "legion-e2eal-controller-4242-postgres notifications.legion.alp4242.controller",
    "legion-e2eal-controller-4242-postgres legion-alp4242-controller inbox-instance",
    "legion-e2eal-controller-4242-postgres notifications.legion.alp4242.controller",
  ]);
});

// A daemon publishes a controller notice only once the session its record names as the controller
// holds the controller's role live at the listener (controllerHolds). The rig registers the
// stand-in with each pass's daemon as `legion controller start` registers the operator's own:
// the operator's bearer buys the capability, and the stand-in's session registers with it.
host.describe("the controller stand-in's registration with a pass's daemon", () => {
  const root = join(dir, "controller-registration-root");
  const work = join(dir, "controller-registration-work");
  beforeAll(() => {
    mkdirSync(join(root, "scripts"), { recursive: true });
    writeFileSync(join(root, "scripts", "daemon-contract.sh"), "printf '321\\n'\n");
    mkdirSync(work, { recursive: true });
    writeFileSync(join(work, "operator-token"), "operator-bearer");
  });
  const live = `{"role":"legion-alf4242-controller","holder":"legion-e2eal-controller-4242-files","holder_state":"live"}`;
  const minted = `{"secret":"capability-1","designGateSteps":[],"watchedWorkflows":[]}`;
  const registered = `{"claimToken":"legion-alf4242-controller","role":"controller","generation":3,"secret":"session-secret","watchedWorkflows":[]}`;
  type Call = { url: string; header: string; body: unknown; stdin: boolean };
  /** register_controller_stand_in against a listener whose role lookup answers HOLDER, and a
   * daemon whose mint and registration answer MINT and REGISTER, each a body and a status. It
   * prints what the run said and every call curl was given, the body it was handed and whether
   * that came on its standard input. */
  const register = (
    name: string,
    options: { holder?: string; mint?: [string, number]; register?: [string, number] } = {}
  ) => {
    const calls = join(dir, `controller-registration-${name}.jsonl`);
    writeFileSync(calls, "");
    const [mintBody, mintCode] = options.mint ?? [minted, 200];
    const [registerBody, registerCode] = options.register ?? [registered, 200];
    const result = run(`${rig("register_controller_stand_in")}
root=${shq(root)}; work=${shq(work)}; port_daemon=4343; project=ALF4242
fail() { printf 'FAIL %s\\n' "$*"; exit 1; }
listener_url() { printf 'http://listener%s\\n' "$1"; }
envoy() { printf '%s\\n' ${shq(options.holder ?? live)}; }
curl() {
  local arg prev='' header='' body='' stdin=false url=''
  for arg in "$@"; do
    if [ "$prev" = -H ] && [ "$arg" = @- ]; then header=$(cat); fi
    if [ "$prev" = --data ] && [ "$arg" = @- ]; then body=$(cat) stdin=true; elif [ "$prev" = --data ]; then body=$arg; fi
    prev=$arg url=$arg
  done
  jq -cn --arg u "$url" --arg h "$header" --arg b "$body" --argjson i "$stdin" \\
    '{url: $u, header: $h, body: ($b | fromjson? // $b), stdin: $i}' >>${shq(calls)}
  case "$url" in
    */controller/secret) printf '%s\\n%s' ${shq(mintBody)} ${mintCode} ;;
    */claims/register) printf '%s\\n%s' ${shq(registerBody)} ${registerCode} ;;
  esac
}
register_controller_stand_in`);
    const sent = readFileSync(calls, "utf8")
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line) as Call);
    return { ...result, sent };
  };

  test("the operator's bearer buys the capability, and the stand-in's session registers with it", () => {
    const { code, err, sent } = register("registers");
    expect(code).toBe(0);
    expect(sent.map((call) => call.url)).toEqual([
      "http://127.0.0.1:4343/legion/v1/controller/secret",
      "http://127.0.0.1:4343/legion/v1/claims/register",
    ]);
    expect(sent[0]).toEqual({
      url: "http://127.0.0.1:4343/legion/v1/controller/secret",
      header: "Authorization: Bearer operator-bearer",
      body: { pluginContract: 321 },
      stdin: false,
    });
    // The capability is the registration's boot token, handed to curl on its standard input.
    expect(sent[1]?.stdin).toBe(true);
    expect(sent[1]?.body).toMatchObject({
      bootToken: "capability-1",
      sessionId: "legion-e2eal-controller-4242-files",
      pluginContract: 321,
    });
    const body = sent[1]?.body as Record<string, string>;
    expect(body.ompSessionFile).toBe(join(work, "controller-stand-in-files.jsonl"));
    expect(body.agentId).not.toBe("");
    expect(err).toContain(
      '{"claimToken":"legion-alf4242-controller","role":"controller","generation":3}'
    );
    expect(err).not.toContain("session-secret");
    expect(err).not.toContain("capability-1");
  });

  test("a role the stand-in does not hold live registers nothing", () => {
    for (const [name, holder] of [
      ["another-holder", `{"holder":"another-session","holder_state":"live"}`],
      ["other-pass", `{"holder":"legion-e2eal-controller-4242-postgres","holder_state":"live"}`],
      [
        "unresponsive",
        `{"holder":"legion-e2eal-controller-4242-files","holder_state":"unresponsive"}`,
      ],
      [
        "unclaimed",
        `{"error":"no holder for role legion-alf4242-controller","reason":"unclaimed"}`,
      ],
    ] as const) {
      const { code, out, sent } = register(name, { holder });
      expect(code, name).toBe(1);
      expect(out, name).toContain("FAIL the listener names");
      expect(sent, name).toEqual([]);
    }
  });

  test("a refused mint or registration fails the run and names no secret", () => {
    const refusedMint = register("mint-refused", {
      mint: [`{"code":"INVALID_OPERATOR_TOKEN","error":"Invalid operator token"}`, 403],
    });
    expect(refusedMint.code).toBe(1);
    expect(refusedMint.out).toContain(
      "FAIL the files pass's daemon minted no controller capability: 403"
    );
    expect(refusedMint.sent.length).toBe(1);
    const noSecret = register("mint-empty", { mint: [`{"secret":""}`, 200] });
    expect(noSecret.code).toBe(1);
    expect(noSecret.sent.length).toBe(1);
    for (const [name, answer] of [
      ["register-refused", [`{"code":"INVALID_BOOT_TOKEN","error":"invalid boot token"}`, 403]],
      [
        "another-claim",
        [registered.replace("legion-alf4242-controller", "legion-alp4242-controller"), 200],
      ],
    ] as const) {
      const { code, out, sent } = register(name, { register: [answer[0], answer[1]] });
      expect(code, name).toBe(1);
      expect(out, name).toContain(
        "FAIL the files pass's daemon did not register the controller stand-in"
      );
      expect(out, name).not.toContain("session-secret");
      expect(sent.length, name).toBe(2);
    }
  });
});

host.describe("the recording proxy's records", () => {
  test("proxy_count counts model calls and proxy_ordinal every request", () => {
    // Three records for agents-signed, the first a model listing: two generation calls.
    expect(read("proxy_count agents-signed").text).toBe("2");
    expect(read("proxy_ordinal agents-signed").text).toBe("3");
    // Three for agents as well, the first a GET /v1/models listing.
    expect(read("proxy_count agents").text).toBe("2");
    expect(read("proxy_ordinal agents").text).toBe("3");
    expect(read("proxy_count no-such-label").text).toBe("0");
    expect(read("evidence=$empty_evidence; proxy_count agents-signed")).toEqual({
      code: 0,
      text: "0",
    });
    expect(read("evidence=$bare_evidence; proxy_ordinal agents-signed")).toEqual({
      code: 0,
      text: "0",
    });
  });

  test("proxy_recording_settled waits for the label's missing ordinal despite a later record", () => {
    const pending = join(dir, "pending-proxy");
    mkdirSync(pending);
    const record = join(pending, "model-calls.jsonl");
    writeFileSync(`${record}.daemon-files.started`, "1\n2\n3\n");
    writeFileSync(`${record}.daemon-postgres.started`, "1\n");
    const check = (label: string) =>
      run(`evidence=${shq(pending)}; proxy_recording_settled ${label}`).code;
    expect(check("daemon-files")).toBe(1);
    expect(check("unused")).toBe(0);
    const completed = [
      { label: "daemon-files", ordinal: 1 },
      { label: "daemon-files", ordinal: 3 },
      { label: "daemon-postgres", ordinal: 1 },
    ];
    const write = (records: typeof completed) =>
      writeFileSync(record, `${records.map((entry) => JSON.stringify(entry)).join("\n")}\n`);
    write(completed);
    expect(check("daemon-files")).toBe(1);
    expect(check("daemon-postgres")).toBe(0);
    write([...completed, { label: "daemon-files", ordinal: 2 }]);
    expect(check("daemon-files")).toBe(0);
  });

  test("streaming proxy counts agree with the slurp counts on a fixture", () => {
    const result = run(`
for label in agents agents-signed no-such-label; do
  count=$(jq -s --arg l "$label" "$model_call"'[.[] | select(.label == $l and model_call)] | length' "$evidence/model-calls.jsonl")
  ordinal=$(jq -s --arg l "$label" '[.[] | select(.label == $l)] | length' "$evidence/model-calls.jsonl")
  printf '%s %s %s %s %s\\n' "$label" "$(proxy_count "$label")" "$count" "$(proxy_ordinal "$label")" "$ordinal"
done`);
    expect(result).toEqual({
      code: 0,
      out: "agents 2 2 3 3\nagents-signed 2 2 3 3\nno-such-label 0 0 0 0\n",
      err: "",
    });
  });

  test("both proxy counts return one zero for a log that ends with malformed JSON", () => {
    const malformedEvidence = join(dir, "malformed-proxy-evidence");
    mkdirSync(malformedEvidence);
    const valid = readFileSync(join(evidence, "model-calls.jsonl"), "utf8");
    writeFileSync(join(malformedEvidence, "model-calls.jsonl"), `${valid.trimEnd()}\n{\n`);
    expect(
      run(`evidence=${shq(malformedEvidence)}; proxy_count agents; proxy_ordinal agents`)
    ).toEqual({
      code: 0,
      out: "0\n0\n",
      err: "",
    });
  });

  test("first_request_after skips the preflight the label's first records are", () => {
    expect(
      read("first_request_after agents-signed 0 | jq -r '.messages[0].content[0].text'").text
    ).toContain("A10-1)");
    expect(
      read("first_request_after agents-signed 1 | jq -r '.messages[0].content[0].text'").text
    ).toContain("A10-2)");
    expect(read("first_request_after agents-signed 2").text).toBe("null");
    expect(read("first_request_after no-such-label 0").text).toBe("null");
    expect(read("evidence=$bare_evidence; first_request_after agents-signed 0")).toEqual({
      code: 0,
      text: "null",
    });
  });

  test("daemon_request_for finds the loop's own call by what its body holds", () => {
    const marker = "legion-answer:d4d4d4d4e5e5e5e5";
    expect(
      read(`daemon_request_for ${marker} | jq -r '.messages[0].content[0].text'`).text
    ).toContain(marker);
    expect(read("daemon_request_for legion-answer:0000000000000000").text).toBe("null");
    expect(read(`evidence=$bare_evidence; daemon_request_for ${marker}`)).toEqual({
      code: 0,
      text: "null",
    });
  });

  test("daemon_call_for reads the first call that holds a text, and daemon_request_for its body", () => {
    // The second answer's request carries the first exchange too; the first call to hold its
    // question is still the first answer's.
    expect(read(`daemon_call_for "A10-1)" | jq .ordinal`).text).toBe("2");
    expect(read(`daemon_request_for "A10-1)" | jq '.messages | length'`).text).toBe("1");
    expect(read(`daemon_call_for "A10-2)" | jq .ordinal`).text).toBe("3");
    // A question asked again under a marker of its own is not the second question.
    expect(read(`daemon_call_for "A10-2r1)" | jq -c '[.ordinal, .mode]'`).text).toBe(
      '[4,"stand-in"]'
    );
    expect(read(`daemon_call_for "A10-9)"`).text).toBe("null");
    expect(read(`store=postgres; daemon_call_for "A10-1)"`).text).toBe("null");
    expect(read(`evidence=$empty_evidence; daemon_call_for "A10-1)"`)).toEqual({
      code: 0,
      text: "null",
    });
    expect(read(`evidence=$bare_evidence; daemon_request_for "A10-1)"`)).toEqual({
      code: 0,
      text: "null",
    });
  });

  test("call_organization reads the organization that served a forwarded call, and none of a stand-in", () => {
    expect(read(`call_organization "$(daemon_call_for "A10-1)")"`).text).toBe(
      "00000000-0000-4000-8000-00000000000a"
    );
    expect(read(`call_organization "$(daemon_call_for "A10-2)")"`).text).toBe(
      "00000000-0000-4000-8000-00000000000b"
    );
    // A stand-in's answer names no organization, and neither does a record with no answer's
    // headers at all (every earlier record of the fixture).
    expect(read(`call_organization "$(daemon_call_for "A10-2r1)")"`)).toEqual({
      code: 0,
      text: "",
    });
    expect(read(`call_organization "$(daemon_call_for legion-answer:d4d4d4d4e5e5e5e5)"`)).toEqual({
      code: 0,
      text: "",
    });
    expect(read(`call_organization "$(daemon_call_for "A10-9)")"`)).toEqual({ code: 0, text: "" });
    expect(read('call_organization ""')).toEqual({ code: 0, text: "" });
    expect(read("call_organization 'not a record'")).toEqual({ code: 0, text: "" });
  });

  // When calls alternate between organizations, each reads the cache its own organization
  // wrote. Pairing only neighbours misses that cache read.
  test("same_organization_pair pairs an answer with the latest earlier one its organization served", () => {
    const [a, b] = ["5fd73c3e", "d0529c17"];
    expect(read(`same_organization_pair ${a} ${b} ${a} ${b} ${a} ${b}`)).toEqual({
      code: 0,
      text: "0 2",
    });
    expect(read(`same_organization_pair ${a} ${a}`)).toEqual({ code: 0, text: "0 1" });
    // The latest earlier answer of the organization, not the first.
    expect(read(`same_organization_pair ${a} ${b} c ${b}`)).toEqual({ code: 0, text: "1 3" });
    // A route that names no organization: its answers share one.
    expect(read('same_organization_pair "" ""')).toEqual({ code: 0, text: "0 1" });
    expect(read(`same_organization_pair ${a} ${b}`).code).toBe(1);
    expect(read(`same_organization_pair ${a} ""`).code).toBe(1);
    expect(read(`same_organization_pair ${a}`).code).toBe(1);
    expect(read("same_organization_pair").code).toBe(1);
  });

  test("request_effort reads the effort a request carries, wherever it stands", () => {
    expect(read('request_effort "$(first_request_after agents-signed 0)"').text).toBe("medium");
    expect(read('request_effort "$(first_request_after agents 0)"').text).toBe("");
    expect(read('request_effort ""')).toEqual({ code: 0, text: "" });
  });

  test("an OpenAI Responses call is a model call, and the preflight's one-line input is none", () => {
    expect(read("evidence=$gpt_evidence; proxy_count agents-gpt").text).toBe("1");
    expect(read("evidence=$gpt_evidence; proxy_ordinal agents-gpt").text).toBe("2");
    expect(read("evidence=$gpt_evidence; proxy_count daemon-files").text).toBe("3");
    expect(read("evidence=$gpt_evidence; proxy_count gpt-preflight").text).toBe("0");
    // The resumed merger's first model call, past its GET /v1/models listing.
    expect(
      read("evidence=$gpt_evidence; first_request_after agents-gpt 0 | jq -r .model").text
    ).toBe("gpt-6.1-sol");
    expect(read("evidence=$gpt_evidence; first_request_after agents-gpt 1").text).toBe("null");
  });

  test("answer_calls reads one answer's calls, never a later answer's that carry its question", () => {
    const ordinals = (args: string) =>
      `evidence=$gpt_evidence; answer_calls daemon-files ${args} | jq -c 'map(.ordinal)'`;
    expect(read(ordinals("'A10-gpt-1)' 'A10-gpt-2)'"))).toEqual({ code: 0, text: "[1,2]" });
    // Without the next question's marker, the second answer's call, which carries the first
    // exchange and its question, reads as the first answer's too.
    expect(read(ordinals("'A10-gpt-1)'")).text).toBe("[1,2,3]");
    expect(read(ordinals("'A10-gpt-2)'")).text).toBe("[3]");
    expect(read(ordinals("'A10-gpt-9)'")).text).toBe("[]");
    expect(read("evidence=$bare_evidence; answer_calls daemon-files 'A10-gpt-1)'")).toEqual({
      code: 0,
      text: "[]",
    });
  });

  test("calls_on_model, calls_efforts and efforts_all read every call's API, model and effort", () => {
    const first = `evidence=$gpt_evidence; calls=$(answer_calls daemon-files 'A10-gpt-1)' 'A10-gpt-2)')`;
    expect(run(`${first}; calls_on_model "$calls" /v1/responses gpt-6.1-sol`).code).toBe(0);
    expect(run(`${first}; calls_on_model "$calls" /v1/responses gpt-5`).code).toBe(1);
    expect(run(`${first}; calls_on_model "$calls" /v1/messages gpt-6.1-sol`).code).toBe(1);
    expect(run("calls_on_model '[]' /v1/responses gpt-6.1-sol").code).toBe(1);
    expect(run("calls_on_model '' /v1/responses gpt-6.1-sol").code).toBe(1);
    expect(read(`${first}; calls_efforts "$calls"`).text).toBe('["high","high"]');
    expect(run(`${first}; efforts_all "$calls" high`).code).toBe(0);
    expect(run(`${first}; efforts_all "$calls" medium`).code).toBe(1);
    // One call of the answer at no effort is an answer not made at the conversation's.
    const bare = `${first}; calls=$(jq -c '.[1].request_body |= del(.reasoning)' <<<"$calls")`;
    expect(read(`${bare}; calls_efforts "$calls"`).text).toBe('["high",null]');
    expect(run(`${bare}; efforts_all "$calls" high`).code).toBe(1);
    expect(read("calls_efforts ''")).toEqual({ code: 0, text: "[]" });
    expect(run("efforts_all '[]' high").code).toBe(1);
  });

  test("A10 accepts only the exact optional Anthropic Messages vendor prefix", () => {
    const onModel = (path: string, model: string | null, expected: string) =>
      run(
        `calls_on_model ${shq(JSON.stringify([{ method: "POST", path, request_body: { model } }]))} ${shq(path)} ${shq(expected)}`
      ).code;
    expect(onModel("/v1/messages", null, "claude-sonnet-5-5")).toBe(1);
    expect(onModel("/v1/messages", "anthropic/claude-opus-4-8", "claude-sonnet-5-5")).toBe(1);
    expect(onModel("/v1/messages", "other/claude-sonnet-5-5", "claude-sonnet-5-5")).toBe(1);
    expect(
      onModel("/v1/chat/completions", "anthropic/claude-sonnet-5-5", "claude-sonnet-5-5")
    ).toBe(1);
    expect(onModel("/v1/messages", "anthropic/claude-sonnet-5-5", "claude-sonnet-5-5")).toBe(0);
  });

  // These historical captures kept ordinary reasoning ids. Project only their request input
  // into the current pin's wire shape; leave the stored and returned items intact.
  const idless = 'map(if .type == "reasoning" then del(.id) else . end)';
  const replayCalls = (calls: string) => `${calls} | jq -c 'map(.request_body.input |= ${idless})'`;

  test("reasoning_replayed reads whether a request carries each reasoning item the transcript stores", () => {
    const request = (ordinal: number) =>
      `request=$(jq -c 'select(.label == "daemon-files" and .ordinal == ${ordinal}) | .request_body
        | .input = ([{type:"reasoning",encrypted_content:"gAAAAAB-rs-failed-stored"}] + (.input | ${idless}))' "$gpt_evidence/model-calls.jsonl")`;
    const replayed = 'reasoning_replayed "$(conversation_text gpt)" "$request"';
    expect(read(`${request(1)}; ${replayed}`)).toEqual({ code: 0, text: "3 3" });
    // The second answer's first request carries them too, after the first answer's own.
    expect(read(`${request(3)}; ${replayed}`).text).toBe("3 3");
    // Changed, absent or incorrectly identified reasoning is reported by its stored id.
    const edit = (filter: string) =>
      `${request(1)}; request=$(jq -c '.input |= ${filter}' <<<"$request"); ${replayed}`;
    const two = '.encrypted_content? == "gAAAAAB-rs-two-stored"';
    expect(read(edit(`map(if ${two} then .encrypted_content += "x" else . end)`)).text).toBe(
      "2 3 rs_two"
    );
    for (const id of ['"rs_two"', "null"]) {
      expect(read(edit(`map(if ${two} then .id = ${id} else . end)`)).text).toBe("2 3 rs_two");
    }
    expect(read(edit(`map(select(.encrypted_content? != "gAAAAAB-rs-one-stored"))`)).text).toBe(
      "2 3 rs_one"
    );
    expect(read(edit(`map(if ${two} then {type:"message", content:[.]} else . end)`)).text).toBe(
      "2 3 rs_two"
    );
    // A transcript that stores none leaves nothing to replay.
    expect(
      read(`${request(1)}; reasoning_replayed "$(conversation_text gpt_plain)" "$request"`).text
    ).toBe("0 0");
    expect(read(`reasoning_replayed "$(conversation_text gpt)" ''`)).toEqual({
      code: 0,
      text: "0 3 rs_failed,rs_one,rs_two",
    });
    expect(read(`reasoning_replayed "$(conversation_text gpt)" 'not json'`)).toEqual({
      code: 0,
      text: "0 3 rs_failed,rs_one,rs_two",
    });
    expect(read("reasoning_replayed '' ''")).toEqual({ code: 0, text: "0 0" });
  });

  test("both reasoning reads require the stored id only before a computer call in the same response", () => {
    const transcript = 'transcript=$(cat "$fixtures/omp-gpt-computer.jsonl")';
    const returned = `output=$(jq -sc '.[-1].message.providerPayload.items' <<<"$transcript")`;
    const replay = 'reasoning_replayed "$transcript" "$request"';
    const responseBodies = [
      '{status:"completed",output:$output}',
      '([$output[] | {type:"response.output_item.done",item:.}] + [{type:"response.completed"}] | map("data: " + tojson) | join("\\n\\n"))',
    ];
    for (const [id, replayed, carried] of [
      ['{id:"rs_computer"}', "3 3", "3 3"],
      ['{id:"rs_other"}', "2 3 rs_computer", "2 3"],
      ["{}", "2 3 rs_computer", "2 3"],
    ] satisfies [string, string, string][]) {
      const request = `request=$(jq -cn --argjson output "$output" '{
        input: [$output[] | select(.type == "reasoning") |
          if .id == "rs_computer" then del(.id) + ${id} else del(.id) end]
      }')`;
      const body = `${transcript}; ${returned}; ${request}`;
      expect(read(`${body}; ${replay}`)).toEqual({ code: 0, text: replayed });
      for (const response of responseBodies) {
        const calls = `calls=$(jq -cn --argjson output "$output" --argjson request "$request" '
          [(${response} | {response_body:.}), {request_body:$request}]')`;
        expect(read(`${body}; ${calls}; reasoning_carried "$calls"`)).toEqual({
          code: 0,
          text: carried,
        });
      }
    }
  });

  // A streamed Responses answer can name one reasoning item's encrypted content three times:
  // a shorter one in `response.output_item.added`
  // and two of one length that differ in `response.output_item.done` and `response.completed`, and
  // the next step carried the done event's byte for byte. The fixture's three differ the same way,
  // so a read of `response.completed` fails the passing case here.
  test("reasoning_carried reads what an earlier step returned off its output_item.done event", () => {
    const calls = `answer_calls daemon-files 'A10-gpt-1)' 'A10-gpt-2)'`;
    const first = `evidence=$gpt_evidence; calls=$(${replayCalls(calls)})`;
    expect(read(`${first}; reasoning_carried "$calls"`)).toEqual({ code: 0, text: "1 1" });
    expect(read(`evidence=$gpt_evidence; reasoning_carried "$(${calls})"`)).toEqual({
      code: 0,
      text: "0 1",
    });
    // A later request carrying the item as `response.completed` or `output_item.added` holds it
    // carries nothing of what the step returned.
    for (const content of ["gAAAAAB-rs-a1-completed", "gAAAAAB-rs-a1-added"]) {
      const carrying = `${first}; calls=$(jq -c '.[1].request_body.input |= map(if .encrypted_content? == "gAAAAAB-rs-a1-done" then .encrypted_content = "${content}" else . end)' <<<"$calls")`;
      expect(read(`${carrying}; reasoning_carried "$calls"`).text).toBe("0 1");
    }
    const dropped = `${first}; calls=$(jq -c '.[1].request_body.input |= map(select(.encrypted_content? != "gAAAAAB-rs-a1-done"))' <<<"$calls")`;
    expect(read(`${dropped}; reasoning_carried "$calls"`).text).toBe("0 1");
    // An answer of one call owes nothing: what its last call returned no later call carries.
    expect(
      read(`evidence=$gpt_evidence; reasoning_carried "$(answer_calls daemon-files 'A10-gpt-2)')"`)
        .text
    ).toBe("0 0");
    expect(read("reasoning_carried '[]'")).toEqual({ code: 0, text: "0 0" });
    expect(read("reasoning_carried ''")).toEqual({ code: 0, text: "0 0" });
    expect(read("reasoning_carried 'not json'")).toEqual({ code: 0, text: "0 0" });
  });

  // An answer of three calls whose first returned reasoning: the loop carries it in both later
  // calls, so a read that judged only the call after it would pass a third call that dropped it.
  test("reasoning_carried holds every later call of an answer to what an earlier one returned", () => {
    const three = `evidence=$gpt_evidence; calls=$(${replayCalls("answer_calls daemon-postgres 'A10-gpt-3)'")})`;
    expect(read(`${three}; jq length <<<"$calls"`).text).toBe("3");
    expect(read(`${three}; reasoning_carried "$calls"`)).toEqual({ code: 0, text: "2 2" });
    const third = `${three}; calls=$(jq -c '.[2].request_body.input |= map(select(.encrypted_content? != "gAAAAAB-rs-p1-done"))' <<<"$calls")`;
    expect(read(`${third}; reasoning_carried "$calls"`).text).toBe("1 2");
  });

  // The fixture follows A10's GPT-6.1 leg: each id and encrypted content is a stand-in that
  // preserves equality. The two cache answers return no reasoning, then gpt-reason-reversed
  // returns rs_r2 beside its gh call and the later request carries the done event's content.
  const chain = (n: number) =>
    `evidence=$gpt_reasoning_evidence; calls=$(${replayCalls(`answer_calls daemon-files 'A10-gpt-${n})' 'A10-gpt-${n + 1})'`)})`;
  const carriedOf = (n: number) => `"$(${chain(n)}; reasoning_carried "$calls")"`;
  const reasoningQuestions = (JSON.parse(readFileSync(liveQuestions, "utf8")) as QuestionsFile).a10
    .reasoning;

  test("reasoning_carried passes a recorded step that reasoned before its gh call, and no change of it", () => {
    const ordinals = [1, 2, 3].map(
      (n) => read(`${chain(n)}; jq -c 'map(.ordinal)' <<<"$calls"`).text
    );
    expect(ordinals).toEqual(["[1,2]", "[3,4]", "[5,6]"]);
    expect(read(`${chain(3)}; reasoning_carried "$calls"`)).toEqual({ code: 0, text: "1 1" });
    // The later request carrying the item as the stream's `response.completed` or
    // `output_item.added` holds it, or not at all, carries nothing of what the step returned.
    for (const content of ["gAAAAAB-rs-r2-completed", "gAAAAAB-rs-r2-added"]) {
      const changed = `${chain(3)}; calls=$(jq -c '.[1].request_body.input |= map(if .encrypted_content? == "gAAAAAB-rs-r2-done" then .encrypted_content = "${content}" else . end)' <<<"$calls")`;
      expect(read(`${changed}; reasoning_carried "$calls"`).text).toBe("0 1");
    }
    const dropped = `${chain(3)}; calls=$(jq -c '.[1].request_body.input |= map(select(.encrypted_content? != "gAAAAAB-rs-r2-done"))' <<<"$calls")`;
    expect(read(`${dropped}; reasoning_carried "$calls"`).text).toBe("0 1");
    // The reply that answer posted holds its question's keys.
    const reply = `reply=$(jq -r 'select(.ordinal == 6) | .response_body' "$gpt_reasoning_evidence/model-calls.jsonl" | sed -n 's/^data: //p' | jq -R -r 'fromjson? | select(.type == "response.output_item.done") | .item.content[0].text | fromjson | .text')`;
    expect(
      run(
        `${reply}; questions_file=${shq(liveQuestions)}; answer_holds gpt-reason-reversed "$reply"`
      ).code
    ).toBe(0);
  });

  test("reasoning_carried owes nothing for recorded answers whose steps returned no reasoning", () => {
    for (const n of [1, 2]) {
      expect(read(`${chain(n)}; reasoning_carried "$calls"`)).toEqual({ code: 0, text: "0 0" });
    }
  });

  // A call the provider cut for length, which the daemon makes once more (agentloop's
  // Request.CallAgainWhenCut): the call made again is sent the cut call's request byte for byte,
  // so nothing the cut call returned reaches a later request, and it owes nothing. The cut call
  // here returns a reasoning item and ends `response.incomplete`, as a Responses stream cut at
  // max_output_tokens ends. Inserted before the recorded answer's later call, with that call's
  // request, it is one more later request that carries rs_r2: 2 of 2, where reading the cut call's
  // rs_cut as owed would make it 2 of 3. Inserted before the recorded step that returned rs_r2,
  // with that step's request, it carries nothing and owes nothing: 1 of 1, not 1 of 3.
  test("reasoning_carried owes nothing for a call the provider cut, which the daemon made again", () => {
    const cutStream = [
      {
        type: "response.output_item.added",
        output_index: 0,
        item: {
          type: "reasoning",
          id: "rs_cut",
          summary: [],
          encrypted_content: "gAAAAAB-rs-cut-added",
        },
      },
      {
        type: "response.output_item.done",
        output_index: 0,
        item: {
          type: "reasoning",
          id: "rs_cut",
          summary: [],
          encrypted_content: "gAAAAAB-rs-cut-done",
        },
      },
      {
        type: "response.incomplete",
        response: {
          id: "resp_cut",
          status: "incomplete",
          incomplete_details: { reason: "max_output_tokens" },
          output: [
            {
              type: "reasoning",
              id: "rs_cut",
              summary: [],
              encrypted_content: "gAAAAAB-rs-cut-completed",
            },
          ],
        },
      },
    ]
      .map((event) => `data: ${JSON.stringify(event)}\n\n`)
      .join("");
    const cutBody = `${cutStream}data: [DONE]\n\n`;
    // The cut call is made with the request of the call at index AT, and goes before it.
    const withCut = (at: number) =>
      `${chain(3)}; calls=$(jq -c --argjson at ${at} --arg body ${shq(cutBody)} '.[:$at] + [.[$at] | .response_body = $body] + .[$at:]' <<<"$calls")`;
    expect(read(`${withCut(1)}; jq length <<<"$calls"`).text).toBe("3");
    expect(read(`${withCut(1)}; reasoning_carried "$calls"`)).toEqual({ code: 0, text: "2 2" });
    expect(read(`${withCut(0)}; reasoning_carried "$calls"`)).toEqual({ code: 0, text: "1 1" });
    // The skip is the cut call's alone: the step that returned rs_r2 still owes it to the call
    // made again, which fails when it drops it.
    const dropped = `${withCut(1)}; calls=$(jq -c '.[2].request_body.input |= map(select(.encrypted_content? != "gAAAAAB-rs-r2-done"))' <<<"$calls")`;
    expect(read(`${dropped}; reasoning_carried "$calls"`).text).toBe("1 2");
  });

  test("carried_total sums every answer's carried and owed, adding nothing for a line of no two counts", () => {
    expect(read("carried_total '0 0' '1 1' '2 3'")).toEqual({ code: 0, text: "3 4" });
    expect(read("carried_total '' 'not counts' '1' '1 x' '2 2'")).toEqual({ code: 0, text: "2 2" });
    expect(read("carried_total")).toEqual({ code: 0, text: "0 0" });
  });

  // Whether A10's GPT-6.1 leg asks again. After the two recorded cache answers, which owe nothing,
  // it asks the list's first question; after the recorded third, which owed its first step's
  // reasoning, it asks nothing more, and nothing more when that answer's later request dropped it
  // either, since the clause then has a carry to judge, and fails it. Past the list it asks
  // nothing: that is the bound.
  test("a10_next_question asks the next reasoning question while no answer owed a carry", () => {
    const [first, second, third] = reasoningQuestions;
    if (typeof first !== "string" || typeof second !== "string" || typeof third !== "string") {
      throw new Error(
        "The live questions file must contain at least three A10 reasoning questions"
      );
    }
    const recorded = `questions_file=${shq(liveQuestions)}`;
    expect(read(`${recorded}; a10_next_question 0 ${carriedOf(1)} ${carriedOf(2)}`)).toEqual({
      code: 0,
      text: first,
    });
    expect(
      read(`${recorded}; a10_next_question 1 ${carriedOf(1)} ${carriedOf(2)} ${carriedOf(3)}`)
    ).toEqual({ code: 0, text: "" });
    const next = (args: string) =>
      read(`questions_file=${shq(liveQuestions)}; a10_next_question ${args}`).text;
    expect(next("1 '0 0' '0 0' '0 0'")).toBe(second);
    expect(next("2 '0 0' '0 0' '0 0' '0 0'")).toBe(third);
    expect(
      next(`${reasoningQuestions.length} ${"'0 0' ".repeat(reasoningQuestions.length + 2)}`)
    ).toBe("");
    expect(next("1 '0 0' '0 0' '0 1'")).toBe("");
    expect(next("0")).toBe(first);
    // An ASKED that counts no questions asked asks nothing, and so does a questions file with no
    // a10 list, the fixture's.
    expect(next("'' '0 0' '0 0'")).toBe("");
    expect(next("-1 '0 0' '0 0'")).toBe("");
    expect(read("a10_next_question 0 '0 0' '0 0'")).toEqual({ code: 0, text: "" });
  });

  // The cost line sums an answer's calls, and a later call reads what an earlier call of the same
  // answer wrote: the cache read the second answer is judged by is its first call's own.
  test("call_cached_tokens reads one call's cached input tokens off its response", () => {
    const second = `evidence=$gpt_evidence; call=$(answer_calls daemon-files 'A10-gpt-2)' | jq -c '.[0]')`;
    expect(read(`${second}; call_cached_tokens "$call"`)).toEqual({ code: 0, text: "1164" });
    // A first call that read nothing reads 0, whatever later calls of its answer read: the
    // three-call answer's first call read nothing and its second 900, which its cost line sums.
    const first = `evidence=$gpt_evidence; call=$(answer_calls daemon-files 'A10-gpt-1)' 'A10-gpt-2)' | jq -c '.[0]')`;
    expect(read(`${first}; call_cached_tokens "$call"`).text).toBe("0");
    const three = (index: number) =>
      `evidence=$gpt_evidence; call=$(answer_calls daemon-postgres 'A10-gpt-3)' | jq -c '.[${index}]')`;
    expect(read(`${three(0)}; call_cached_tokens "$call"`).text).toBe("0");
    expect(read(`${three(1)}; call_cached_tokens "$call"`).text).toBe("900");
    // A response that is no stream: its own usage.
    const plain = '{"response_body":{"usage":{"input_tokens_details":{"cached_tokens":7}}}}';
    expect(read(`call_cached_tokens ${shq(plain)}`).text).toBe("7");
    expect(read("call_cached_tokens ''")).toEqual({ code: 0, text: "0" });
    expect(read("call_cached_tokens null")).toEqual({ code: 0, text: "0" });
    expect(read("call_cached_tokens 'not json'")).toEqual({ code: 0, text: "0" });
  });

  test("openai_effort maps the session's recorded thinking level to wire effort", () => {
    expect(read('openai_effort "$(omp_thinking_level "$(conversation_text gpt)")"').text).toBe(
      "high"
    );
    expect(read("openai_effort xhigh").text).toBe("xhigh");
    expect(read("openai_effort off").text).toBe("none");
    expect(read("openai_effort ''")).toEqual({ code: 0, text: "none" });
  });

  // A23: each web_search call is one Messages call with Anthropic's web search server tool, its
  // reply's result blocks the searches that ran and the addresses they returned. The loop's own
  // model call offers the tool by name and is no search.
  test("search_calls reads each web search the daemon made, its query, its searches and its addresses", () => {
    const ws = "evidence=$web_search_evidence";
    expect(
      read(`${ws}; search_calls daemon-files | jq -c 'map({ordinal, query, searches, urls})'`).text
    ).toBe(
      '[{"ordinal":2,"query":"newest jq release","searches":1,"urls":["https://github.com/jqlang/jq/releases","https://jqlang.org/download/","https://jqlang.org/news/"]},{"ordinal":3,"query":"jq changelog","searches":0,"urls":[]}]'
    );
    expect(read(`${ws}; search_calls daemon-files | jq -c '.[0].usage'`).text).toBe(
      '{"input_tokens":1200,"output_tokens":160,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"server_tool_use":{"web_search_requests":1}}'
    );
    expect(read(`${ws}; search_calls daemon-postgres | jq -r '.[].query'`).text).toBe(
      "newest ripgrep release"
    );
    expect(read(`${ws}; search_calls agents`)).toEqual({ code: 0, text: "[]" });
    expect(read(`search_calls daemon-files`)).toEqual({ code: 0, text: "[]" });
    expect(read(`evidence=$empty_evidence; search_calls daemon-files`)).toEqual({
      code: 0,
      text: "[]",
    });
    expect(read(`evidence=$bare_evidence; search_calls daemon-files`)).toEqual({
      code: 0,
      text: "[]",
    });
  });

  test("search_call_for reads the call of one search by its query", () => {
    const calls = "evidence=$web_search_evidence; calls=$(search_calls daemon-files)";
    expect(read(`${calls}; search_call_for "$calls" 'newest jq release' | jq .ordinal`).text).toBe(
      "2"
    );
    expect(read(`${calls}; search_call_for "$calls" 'never searched'`)).toEqual({
      code: 0,
      text: "null",
    });
    expect(read(`search_call_for '[]' 'newest jq release'`)).toEqual({ code: 0, text: "null" });
    expect(read(`search_call_for '' 'newest jq release'`)).toEqual({ code: 0, text: "null" });
  });

  test("reply_urls reads every address a reply names, without what closes the sentence or the link", () => {
    const reply = shq(
      "jq 1.8.1, per https://github.com/jqlang/jq/releases. See [its news](https://jqlang.org/news/) and 'https://jqlang.org/download/'."
    );
    expect(read(`reply_urls ${reply}`).text).toBe(
      "https://github.com/jqlang/jq/releases\nhttps://jqlang.org/download/\nhttps://jqlang.org/news/"
    );
    expect(read(`reply_urls 'no address in it'`)).toEqual({ code: 0, text: "" });
    expect(read(`reply_urls ''`)).toEqual({ code: 0, text: "" });
  });

  // A23 judges that every address the answer cites came out of its searches, none reached with a
  // tool, not that its fact is right: an address the searches never returned fails, whatever the
  // fact, and so does one the answer's own gh or dispatch call names.
  test("url_among reads an address among a list of addresses, a trailing slash aside", () => {
    const urls = `'["https://jqlang.org/download/","https://jqlang.org/news"]'`;
    expect(run(`url_among https://jqlang.org/download ${urls}`).code).toBe(0);
    expect(run(`url_among https://jqlang.org/news/ ${urls}`).code).toBe(0);
    expect(run(`url_among https://example.com/jq ${urls}`).code).toBe(1);
    expect(run(`url_among https://jqlang.org/download '[]'`).code).toBe(1);
    expect(run(`url_among https://jqlang.org/download null`).code).toBe(1);
    expect(run(`url_among https://jqlang.org/download ''`).code).toBe(1);
  });

  test("tool_names_url reads an address named in an argument of a gh or dispatch call", () => {
    const lines = `'[{"msg":"answers: gh","args":["api","https://jqlang.org/news/"]},{"msg":"answers: gh","args":["release","view","1.8.1"]}]'`;
    expect(run(`tool_names_url https://jqlang.org/news ${lines}`).code).toBe(0);
    expect(run(`tool_names_url https://jqlang.org/news/ ${lines}`).code).toBe(0);
    expect(run(`tool_names_url https://jqlang.org/download ${lines}`).code).toBe(1);
    expect(run(`tool_names_url https://jqlang.org/news '[]'`).code).toBe(1);
    expect(run(`tool_names_url https://jqlang.org/news '[{"msg":"answers: gh"}]'`).code).toBe(1);
    expect(run(`tool_names_url https://jqlang.org/news ''`).code).toBe(1);
  });

  test("citation_faults names each address an answer cites that no search returned, or that a tool reached", () => {
    const results = `'["https://github.com/jqlang/jq/releases","https://jqlang.org/news/"]'`;
    const none = "'[]'";
    const faults = (reply: string, gh = none, dispatch = none) =>
      read(`citation_faults ${shq(reply)} ${results} ${gh} ${dispatch}`);
    // Every address cited is among the results of the searches, taken together, a slash aside.
    expect(faults("jq 1.8.1, per https://jqlang.org/news.")).toEqual({ code: 0, text: "" });
    expect(
      faults("See https://github.com/jqlang/jq/releases and https://jqlang.org/news/")
    ).toEqual({ code: 0, text: "" });
    // A second address outside the results fails, naming it.
    expect(faults("See https://jqlang.org/news/ and https://example.com/jq").text).toBe(
      "https://example.com/jq is not among the results of the answer's searches"
    );
    // An address among the results that a gh call of the answer, or a dispatch call, names in an
    // argument: the agent reached it with a tool.
    const gh = `'[{"args":["api","https://jqlang.org/news/"]}]'`;
    expect(faults("per https://jqlang.org/news/", gh).text).toBe(
      "https://jqlang.org/news/ is named by an answers: gh call of the answer"
    );
    const dispatch = `'[{"args":["read","--issue","ALX-1","https://jqlang.org/news/"]}]'`;
    expect(faults("per https://jqlang.org/news/", none, dispatch).text).toBe(
      "https://jqlang.org/news/ is named by an answers: dispatch call of the answer"
    );
    // An address outside the results that a tool also names breaks both, one a line.
    expect(
      read(
        `citation_faults 'per https://example.com/jq' ${results} '[{"args":["api","https://example.com/jq"]}]' ${none}`
      ).text
    ).toBe(
      "https://example.com/jq is not among the results of the answer's searches\nhttps://example.com/jq is named by an answers: gh call of the answer"
    );
    // A reply that cites no address, and searches that returned none, are at fault too.
    expect(faults("jq 1.8.1, no address").text).toBe("the reply cites no address");
    expect(faults("").text).toBe("the reply cites no address");
    expect(read(`citation_faults 'per https://jqlang.org/news/' '[]' ${none} ${none}`).text).toBe(
      "https://jqlang.org/news/ is not among the results of the answer's searches"
    );
  });

  // A23: the resumed agent's transcript holds each search's call. Any object holding the query is no
  // call: it is the web_search tool's, as Anthropic's tool_use and OpenAI's function_call carry it.
  test("request_holds_search needs a call of web_search, and not any object that holds the query", () => {
    const call = { type: "tool_use", id: "t1", name: "web_search", input: { query: "q" } };
    const request = (blocks: unknown[]) =>
      shq(
        JSON.stringify({
          messages: [
            { role: "assistant", content: blocks },
            {
              role: "user",
              content: [{ type: "tool_result", content: "Sources: https://x.example/a" }],
            },
          ],
        })
      );
    const holds = (blocks: unknown[]) =>
      run(`request_holds_search ${request(blocks)} q https://x.example/a`).code;
    expect(holds([call])).toBe(0);
    // The same query as another tool's input, a bare object and a text, are no call of web_search,
    // however well the address is held.
    expect(holds([{ ...call, name: "gh" }])).toBe(1);
    expect(holds([{ query: "q" }])).toBe(1);
    expect(holds([{ type: "text", text: "I searched for q" }])).toBe(1);
    expect(holds([])).toBe(1);
    // OpenAI's call carries its arguments as a string of JSON.
    const function_call = {
      type: "function_call",
      name: "web_search",
      arguments: JSON.stringify({ query: "q" }),
    };
    expect(holds([function_call])).toBe(0);
    expect(holds([{ ...function_call, name: "gh" }])).toBe(1);
    expect(holds([{ ...function_call, arguments: JSON.stringify({ query: "another" }) }])).toBe(1);
    expect(holds([{ ...function_call, arguments: "not json" }])).toBe(1);
  });

  // A23: a search's cost line is its call's tokens at the search model's price plus the fee for
  // each search it ran; a failed search's line is its tokens alone.
  test("search_line_recomputes reads a search's fee into its own line", () => {
    const pair = (seq: number) =>
      `daemon_log=$tools_log; boot_offset=0; evidence=$web_search_evidence; line=$(question_search_lines f1f1f1f1 | jq -c '.[${seq - 1}]'); call=$(search_call_for "$(search_calls daemon-files)" "$(jq -r .query <<<"$line")")`;
    expect(run(`${pair(1)}; search_line_recomputes "$line" "$call" 0.01`).code).toBe(0);
    expect(run(`${pair(2)}; search_line_recomputes "$line" "$call" 0.01`).code).toBe(0);
    // Another fee, and the line read against another search's call.
    expect(run(`${pair(1)}; search_line_recomputes "$line" "$call" 0.02`).code).toBe(1);
    expect(
      run(
        `${pair(1)}; other=$(search_call_for "$(search_calls daemon-files)" 'jq changelog'); search_line_recomputes "$line" "$other" 0.01`
      ).code
    ).toBe(1);
    expect(run(`${pair(1)}; search_line_recomputes "$line" null 0.01`).code).toBe(1);
    expect(run(`search_line_recomputes '' '' ''`).code).toBe(1);
  });

  // A23: the resumed agent's first request holds each search's call, its query as the call's
  // input, and its result, the address it returned; Anthropic's tool_use and OpenAI's
  // function_call alike. The question's own words naming the same thing are no call.
  test("request_holds_search reads a search's call and result in a resumed agent's request", () => {
    const claude = "evidence=$web_search_evidence; request=$(first_request_after agents 0)";
    expect(
      run(
        `${claude}; request_holds_search "$request" 'newest jq release' https://github.com/jqlang/jq/releases`
      ).code
    ).toBe(0);
    const gpt = "evidence=$web_search_evidence; request=$(first_request_after agents-gpt 0)";
    expect(
      run(
        `${gpt}; request_holds_search "$request" 'newest ripgrep release' https://github.com/BurntSushi/ripgrep/releases`
      ).code
    ).toBe(0);
    expect(
      run(
        `${claude}; request_holds_search "$request" 'What is the newest jq release' https://github.com/jqlang/jq/releases`
      ).code
    ).toBe(1);
    expect(
      run(`${claude}; request_holds_search "$request" 'newest jq release' https://example.com/jq`)
        .code
    ).toBe(1);
    expect(
      run(
        `${gpt}; request_holds_search "$request" 'newest jq release' https://github.com/jqlang/jq/releases`
      ).code
    ).toBe(1);
    expect(run(`${claude}; request_holds_search "$request" '' ''`).code).toBe(1);
    expect(
      run(`request_holds_search null 'newest jq release' https://github.com/jqlang/jq/releases`)
        .code
    ).toBe(1);
    expect(
      run(`request_holds_search '' 'newest jq release' https://github.com/jqlang/jq/releases`).code
    ).toBe(1);
  });
});

host.describe("the model route's answer", () => {
  test("chat_preflight leaves the LiteLLM key tail and hash out of its refusal", () => {
    const work = join(dir, "chat-preflight");
    mkdirSync(work);
    const call = (code: number, body: string) =>
      read(`${rig("chat_preflight")}
work=${shq(work)}; model_route=gateway; model_key_command=test_key; port_proxy=0
test_key() { printf '%s\\n' sk-example-wxyz; }
curl() {
  while [ "$1" != -o ]; do shift; done
  ${body} >"$2"
  printf '%s\\n' ${code}
}
chat_preflight test-chat-model`);

    const refused = call(401, 'cat "$fixtures/gpt-preflight-refused.json"');
    expect(refused.code).toBe(0);
    expect(refused.text).not.toContain("wxyz");
    expect(refused.text).not.toContain("0123456789abcdef");
    expect(refused.text).toContain("test-chat-model: POST /v1/chat/completions answered 401");
    expect(refused.text).toContain("Authentication Error");
    expect(call(200, `printf '%s' '{"choices":[{"message":{"content":"ready"}}]}'`)).toEqual({
      code: 0,
      text: "",
    });
    expect(call(200, `printf '%s' '{"choices":[{"message":{"content":""}}]}'`)).toEqual({
      code: 0,
      text: "test-chat-model: POST /v1/chat/completions answered 200: no completed chat reply",
    });
    expect(call(200, 'cat "$fixtures/gpt-preflight-completed.json"').text).toContain(
      "no completed chat reply"
    );
  });

  test("preflight_refusal passes a completed response and names what any other answer said", () => {
    const body = (name: string) => `"$fixtures/${name}"`;
    expect(read(`preflight_refusal 200 ${body("gpt-preflight-completed.json")}`)).toEqual({
      code: 0,
      text: "",
    });
    // LiteLLM's answer to a key it does not know names the key's masked tail and its hash.
    const refused = read(`preflight_refusal 401 ${body("gpt-preflight-refused.json")}`);
    expect(refused.text).toBe(
      "answered 401: Authentication Error, Invalid proxy server token passed. Received API key = <left out>, key hash <left out>. Unable to find token in cache or `LiteLLM_VerificationTokenTable`"
    );
    expect(refused.text).not.toContain("wxyz");
    expect(refused.text).not.toContain("0123456789abcdef");
    expect(read(`preflight_refusal 200 ${body("gpt-preflight-incomplete.json")}`).text).toBe(
      "answered 200, response status incomplete"
    );
    // A completed response under another status is no model served either.
    expect(read(`preflight_refusal 500 ${body("gpt-preflight-completed.json")}`).text).toBe(
      "answered 500, response status completed"
    );
    expect(
      read(`preflight_refusal 'unreachable (curl exited 7)' "$bare_evidence/no-body.json"`)
    ).toEqual({
      code: 0,
      text: "unreachable (curl exited 7)",
    });
    expect(read('preflight_refusal 404 "$empty_log"')).toEqual({ code: 0, text: "answered 404" });
  });

  // A route that echoes the key it was sent: the key is taken out before the message is cut to 300
  // characters, so a key longer than the cut leaves no head of it behind (a gateway's JWT-length
  // bearer). Without the key the read cannot know it, and the cut keeps its head.
  test("preflight_refusal takes the key out of an echoing refusal before it cuts the message", () => {
    const key = `eyJ${"k".repeat(420)}`;
    const echoed = join(dir, "gpt-preflight-echo.json");
    writeFileSync(echoed, JSON.stringify({ error: { message: `Received=${key} is not a key` } }));
    const refusal = read(`preflight_refusal 401 ${shq(echoed)} ${shq(key)}`);
    expect(refusal).toEqual({ code: 0, text: "answered 401: Received=<the key> is not a key" });
    expect(read(`preflight_refusal 401 ${shq(echoed)}`).text).toContain(key.slice(0, 40));
    // A key the message does not hold changes nothing.
    expect(
      read(`preflight_refusal 401 "$fixtures/gpt-preflight-refused.json" ${shq(key)}`).text
    ).toBe(
      "answered 401: Authentication Error, Invalid proxy server token passed. Received API key = <left out>, key hash <left out>. Unable to find token in cache or `LiteLLM_VerificationTokenTable`"
    );
  });
});

describe("the questions file", () => {
  host.test("question and question_text read a question, and fail for one the file has not", () => {
    expect(read("question_text architect-decision").text).toContain("Which cache strategy");
    expect(run("question no-such-question").code).not.toBe(0);
  });

  host.test(
    "answer_holds names the first key an answer lacks, and refuses an unknown question",
    () => {
      expect(
        run(`answer_holds architect-decision 'the write-through cache, codename violet-otter-88'`)
          .code
      ).toBe(0);
      const missing = read(`answer_holds architect-decision 'the write-through cache'`);
      expect(missing).toEqual({ code: 1, text: "VIOLET-OTTER-88" });
      // A question with no keys holds for any answer; one the file does not have holds for none.
      expect(run(`answer_holds unanswerable 'anything at all'`).code).toBe(0);
      const unknown = read(`answer_holds no-such-question 'anything at all'`);
      expect(unknown.code).toBe(1);
      expect(unknown.text).toContain("no question no-such-question");
      expect(read(`answer_holds architect-decision ''`)).toEqual({
        code: 1,
        text: "write-through",
      });
    }
  );

  // A10's reads take the reply to a control's question as the loop's answer only when it carries
  // the loop's mark: a control resumes the agent it asked, which may then answer that question
  // itself, keys and all.
  host.test(
    "loop_answer_holds names the loop's mark a reply lacks, then the first key it lacks",
    () => {
      const mark = "the loop's mark legion-answer:<id>";
      // The loop's answer on the asker's topic: its mark and both keys.
      expect(read(`loop_answer_holds architect-decision "$(inbox_reply event-one)"`)).toEqual({
        code: 0,
        text: "",
      });
      // The same reply with its mark cut, as an agent's own answer stands: not the loop's.
      const unmarked = read(
        `reply=$(inbox_reply event-one); loop_answer_holds architect-decision "\${reply/<!-- legion-answer:a1a1a1a1b2b2b2b2 -->/}"`
      );
      expect(unmarked).toEqual({ code: 1, text: mark });
      expect(read(`loop_answer_holds architect-decision ''`)).toEqual({ code: 1, text: mark });
      // A reply carrying the mark that lacks a key names the key.
      expect(read(`loop_answer_holds architect-decision "$(inbox_reply event-two)"`)).toEqual({
        code: 1,
        text: "write-through",
      });
      // And a question the file does not have holds for none.
      const unknown = read(`loop_answer_holds no-such-question "$(inbox_reply event-one)"`);
      expect(unknown.code).toBe(1);
      expect(unknown.text).toContain("no question no-such-question");
    }
  );

  // The list A10's GPT-6.1 leg asks from after its two cache questions: three questions, the
  // leg's bound, each a question of its own to the GPT-6.1 merger with keys the rig checks.
  test("the live file's a10.reasoning names three questions to the GPT-6.1 merger, each with keys", () => {
    const file = JSON.parse(readFileSync(liveQuestions, "utf8")) as QuestionsFile;
    const reasoning = file.a10.reasoning;
    expect(reasoning).toHaveLength(3);
    expect(new Set(reasoning).size).toBe(3);
    for (const id of reasoning) {
      expect(["gpt-repository-module", "gpt-repository-go"]).not.toContain(id);
      const question = file.questions.find((q) => q.id === id);
      expect(question?.agent).toBe("gpt");
      expect(question?.criteria).toContain("A10");
      expect(question?.must_contain?.length ?? 0).toBeGreaterThan(0);
    }
  });

  // A20 asks the tester a second question in A3's thread, and A21 the implementer it fails on an
  // issue in implementing. Each question is its row's alone and carries keys, and each key is a
  // fact of the task its agent was given and none of the question's own words, so an answer
  // holding them is one read from the agent's conversation.
  test("the live file asks A20's and A21's questions of agents whose tasks hold their keys", () => {
    const file = JSON.parse(readFileSync(liveQuestions, "utf8")) as QuestionsFile;
    const rows = [
      { id: "tester-thread-reply", criterion: "A20", agent: "tester", role: "tester" },
      { id: "tester-a20-private", criterion: "A20", agent: "tester", role: "tester" },
      {
        id: "failed-implementer-role",
        criterion: "A21",
        agent: "failed_implementer",
        role: "implementer",
      },
    ];
    for (const row of rows) {
      const question = file.questions.find((q) => q.id === row.id);
      expect(question?.criteria).toEqual([row.criterion]);
      expect(question?.agent).toBe(row.agent);
      const agent = file.agents[row.agent];
      expect(agent?.role).toBe(row.role);
      const tasks = `${agent?.task ?? ""} ${agent?.replacement_task ?? ""}`.toLowerCase();
      const keys = question?.must_contain ?? [];
      expect(keys.length).toBeGreaterThan(0);
      for (const key of keys) {
        expect(tasks).toContain(key.toLowerCase());
        expect(question?.text.toLowerCase()).not.toContain(key.toLowerCase());
      }
    }
  });

  // A22's answer is in a comment the proof person writes on the agent's issue after the agent
  // stopped, and in nothing the agent was ever told: the comment holds every key, and neither the
  // question nor any task of the agent holds one. A23's questions ask for a web search and name no
  // key, since the row judges that a search ran, that every address cited is among its searches'
  // results and that none was reached with gh or dispatch, not the fact. Each is about one public
  // news page that is not on GitHub, and its fact, address and published time are written down in
  // the file before the run.
  test("the live file holds A22's keys in its comment alone, and A23's questions ask for a search", () => {
    const file = JSON.parse(readFileSync(liveQuestions, "utf8")) as QuestionsFile;
    const late = file.questions.find((q) => q.id === "a22-late-comment");
    expect(late?.criteria).toEqual(["A22"]);
    const agent = file.agents[late?.agent ?? ""];
    expect(agent?.role).toBe("planner");
    const tasks = `${agent?.task ?? ""} ${agent?.replacement_task ?? ""}`.toLowerCase();
    const keys = late?.must_contain ?? [];
    expect(keys.length).toBeGreaterThan(0);
    for (const key of keys) {
      expect(late?.comment ?? "").toContain(key);
      expect(late?.text.toLowerCase()).not.toContain(key.toLowerCase());
      expect(tasks).not.toContain(key.toLowerCase());
    }
    for (const id of ["a23-web-search", "a23-web-search-gpt", "a23-fourth-search"]) {
      const question = file.questions.find((q) => q.id === id);
      expect(question?.criteria).toEqual(["A23"]);
      expect(question?.must_contain ?? []).toEqual([]);
    }
    // A23's two legs ask about two different news pages, neither on GitHub, published after the
    // models' training cutoffs, and no question names its page's address or its answer.
    const pages = ["a23-web-search", "a23-web-search-gpt"].map((id) => {
      const question = file.questions.find((q) => q.id === id);
      expect(question?.text).toContain("web_search");
      expect(question?.text).toContain("cite the address of the search result you used");
      expect(question?.url).toMatch(/^https:\/\/techcrunch\.com\/2026\/11\/\d\d\//);
      expect(new URL(question?.url ?? "").hostname).not.toContain("github");
      expect(question?.published).toMatch(/^2026-11-\d\dT\d\d:\d\d:\d\dZ$/);
      expect(question?.expected?.length).toBeGreaterThan(0);
      expect(question?.text).not.toContain(question?.url ?? "");
      return question?.url;
    });
    expect(new Set(pages).size).toBe(2);
  });

  host.test("recorded_hit reads the hits the file records as not about the loop", () => {
    expect(
      run(`recorded_hit skills/envoy/SKILL.md 'A peer with no tools of its own still answers.'`)
        .code
    ).toBe(0);
    expect(
      run(`recorded_hit docs/reference/tools.md 'The tool-less reader of the docs site'`).code
    ).toBe(0);
    expect(run(`recorded_hit skills/envoy/SKILL.md 'a line nobody recorded'`).code).toBe(1);
    expect(run(`recorded_hit '' ''`).code).toBe(1);
  });
});

host.describe("Dispatch", () => {
  test("ask_of names the newest ask of a session, and reads an error body as no ask", () => {
    expect(read("ask_of session-architect ALX-1").text).toBe("ask-1");
    expect(read("ask_of session-tester ALX-1").text).toBe("");
    // The route answered an object, not the array of asks: no ask, and no error of its own.
    expect(read("ask_of session-architect ALX-9")).toEqual({ code: 0, text: "" });
    // And reads it as a body, not as the array it is not: no jq error in the proof's transcript.
    expect(run("ask_of session-architect ALX-9").err).toBe("");
    expect(read("ask_of session-architect ALX-404")).toEqual({ code: 0, text: "" });
  });

  // A1 and A6 read the answer to a person's reply on an ask, and their controls the answer to the
  // control's own reply on the same thread, which still holds the answer the loop gave before: the
  // read takes only what was written after the reply it names.
  test("ask_reply_after prints the agent's reply on the thread after a person's reply", () => {
    expect(read("ask_reply_after ask-1 reply-person session-architect").text).toContain(
      "Keep the 7-minute TTL"
    );
    expect(read("ask_reply_after ask-3 reply-a1 session-architect").text).toContain(
      "COBALT-HERON-41"
    );
    // The control's reply, after which nothing was written: the earlier answer is not its answer.
    const control = read("ask_reply_after ask-3 reply-control session-architect");
    expect(control.text).toBe("");
    expect(control.code).not.toBe(0);
    expect(read("ask_reply_after ask-1 reply-agent session-architect").code).not.toBe(0);
    expect(read("ask_reply_after ask-1 reply-person session-planner").code).not.toBe(0);
    expect(read("ask_reply_after ask-1 reply-never session-architect").code).not.toBe(0);
    expect(read("ask_reply_after ask-2 reply-person session-architect").code).not.toBe(0);
    expect(read("ask_reply_after ask-404 reply-person session-architect").code).not.toBe(0);
    expect(read("ask_reply_after ask-1 '' session-architect").code).not.toBe(0);
  });

  // A7's control reads row A1's thread at the end of the run, after the controls resumed the
  // architect, which may post on its own ask thread. The reply to the person's reply is the loop's
  // answer, the one that carries its mark, not a later post of the same session.
  test("ask_reply_after prints the agent's answer to a person's reply, not a later post of the same agent", () => {
    const answer = read("ask_reply_after ask-5 reply-a1 session-architect");
    expect(answer.code).toBe(0);
    expect(answer.text).toContain("<!-- legion-answer:a5a5a5a5b6b6b6b6 -->");
  });

  test("comment_reply_by prints the agent's reply to a comment on the issue's thread", () => {
    expect(read("comment_reply_by ALX-3 comment-77 session-tester").text).toContain(
      "The 20-run rerun"
    );
    expect(read("comment_reply_by ALX-3 comment-77 session-architect").code).not.toBe(0);
    expect(read("comment_reply_by ALX-8 comment-77 session-tester").code).not.toBe(0);
  });

  // Dispatch climbs a reply's `reply_to` to its thread's head, so each of the tester's replies in
  // comment-100's thread names comment-100: its answer to the mention and, later, A20's answer
  // under the person's reply. The answer to the comment is the first of them.
  test("comment_reply_in prints the agent's answer to a comment, not its later reply in the thread", () => {
    const thread = '"$(dispatch_get comments/comment-100 | jq -c .replies)"';
    expect(read(`comment_reply_in ${thread} comment-100 session-tester`)).toEqual({
      code: 0,
      text: "VIOLET-OTTER-88, and 20 of 20 passed. <!-- legion-answer:c3c3c3c3d4d4d4d4 -->",
    });
  });

  test("record_reply_by reads the reply out of a conversation page's own record", () => {
    const record = `{"message":{"body":"q"},"replies":[{"author":{"id":"session-tester"},"body":"the 20-run rerun"}]}`;
    expect(read(`record_reply_by '${record}' session-tester`).text).toBe("the 20-run rerun");
    expect(read(`record_reply_by '${record}' session-planner`)).toEqual({ code: 0, text: "" });
    expect(read(`record_reply_by '{}' session-tester`)).toEqual({ code: 0, text: "" });
    expect(read(`record_reply_by '' session-tester`)).toEqual({ code: 0, text: "" });
  });

  test("A22 accepts only the stopped session's reply delegated by this project's daemon", () => {
    const author = {
      kind: "session",
      id: "session-planner",
      proven: true,
      project: "ALF12345",
      act: { session: "legion-daemon:ALF12345", session_proven: true },
    };
    const verdict = (actors: unknown[]) => {
      const record = { replies: actors.map((a) => ({ body: "cobalt", author: a })) };
      return run(`a22_delegated_reply ${shq(JSON.stringify(record))} session-planner ALF12345`)
        .code;
    };
    expect(verdict([author])).toBe(0);
    expect(verdict([{ ...author, act: undefined }])).toBe(1);
    expect(
      verdict([{ ...author, act: { ...author.act, session: "legion-daemon:ALP12345" } }])
    ).toBe(1);
    expect(verdict([{ ...author, act: { ...author.act, session_proven: false } }])).toBe(1);
    expect(verdict([{ ...author, id: "session-other" }])).toBe(1);
    expect(verdict([author, author])).toBe(1);
    expect(verdict([])).toBe(1);
  });

  test("A22 records the stored stopped actor, daemon delegation, exact tool mark and no mention", () => {
    const asked = run(`${rig("a22_post_request")}\na22_post_request ALF-1 cobalt`);
    expect(asked.code).toBe(0);
    expect(asked.out).toContain('["comment", "--issue", "ALF-1", "--body", "cobalt"]');
    expect(asked.out).not.toContain("--mention");

    const author = {
      kind: "session",
      id: "session-planner",
      proven: true,
      project: "ALF12345",
      act: { session: "legion-daemon:ALF12345", session_proven: true },
    };
    const question = "a22a22a22a22";
    const mark = `<!-- legion-answer:${question}.1 -->`;
    const comment = { id: "comment-22", body: `cobalt\n\n${mark}`, author, mentions: [] };
    const evidence = (rows: unknown[]) =>
      read(
        `a22_delegated_comment ${shq(JSON.stringify(rows))} cobalt session-planner ALF12345 ${question}`
      );
    expect(evidence([comment])).toEqual({
      code: 0,
      text: JSON.stringify({ id: comment.id, author, mark, mentions: [] }),
    });
    for (const rows of [
      [{ ...comment, author: { ...author, act: undefined } }],
      [{ ...comment, author: { ...author, id: "session-other" } }],
      [{ ...comment, body: `cobalt <!-- legion-answer:${question} -->` }],
      [{ ...comment, body: "cobalt <!-- legion-answer:badbadbadbad.1 -->" }],
      [{ ...comment, mentions: [{ target: "session:session-tester" }] }],
      [{ ...comment, mentions: undefined }],
      [comment, comment],
    ]) {
      expect(evidence(rows).code).toBe(1);
    }
  });

  // A22: the comment the stopped agent's dispatch tool posted where it was asked is the one
  // comment carrying the run's marker, in the agent's own name, its body carrying the tool's mark,
  // `<!-- legion-answer:<question>.<seq> -->`; the loop's own reply carries no seq.
  test("issue_comments_in and one_tool_marked_comment_by read the comment the dispatch tool posted", () => {
    const held = (marker: string) =>
      `comments=$(issue_comments_in "$(dispatch_get issues/ALX-22/comments)" ${marker})`;
    expect(
      read(`${held("answer-loop-a22-4242-files")}; jq -c 'map(.id)' <<<"$comments"`).text
    ).toBe('["comment-220"]');
    expect(
      run(
        `${held("answer-loop-a22-4242-files")}; one_tool_marked_comment_by "$comments" session-planner`
      ).code
    ).toBe(0);
    // The loop's own mark with no seq, two comments carrying the marker, another session's.
    for (const marker of [
      "answer-loop-a22-4242-postgres",
      "answer-loop-a22-4242-twice",
      "answer-loop-a22-4242-other",
    ]) {
      expect(
        run(`${held(marker)}; one_tool_marked_comment_by "$comments" session-planner`).code
      ).toBe(1);
    }
    expect(
      run(
        `${held("answer-loop-a22-4242-other")}; one_tool_marked_comment_by "$comments" session-tester`
      ).code
    ).toBe(0);
    expect(
      read('issue_comments_in "$(dispatch_get issues/ALX-22/comments)" answer-loop-a22-never')
    ).toEqual({
      code: 0,
      text: "[]",
    });
    expect(
      read('issue_comments_in "$(dispatch_get issues/ALX-404/comments)" answer-loop-a22-4242-files')
    ).toEqual({
      code: 0,
      text: "[]",
    });
    expect(read("issue_comments_in '' answer-loop-a22-4242-files")).toEqual({
      code: 0,
      text: "[]",
    });
    expect(run("one_tool_marked_comment_by '[]' session-planner").code).toBe(1);
    expect(run("one_tool_marked_comment_by '' session-planner").code).toBe(1);
  });

  // A22: the tool refused the status write and the claim, so the issue's status and claim read the
  // same after the ask as before it.
  test("issue_standing and standing_unchanged read an issue's status and claim", () => {
    expect(read("issue_standing ALX-22")).toEqual({
      code: 0,
      text: '{"status":"backlog","claim":null}',
    });
    expect(
      run(`standing_unchanged "$(issue_standing ALX-22)" "$(issue_standing ALX-22)"`).code
    ).toBe(0);
    expect(
      run(`standing_unchanged "$(issue_standing ALX-22)" "$(issue_standing ALX-23)"`).code
    ).toBe(1);
    expect(read("issue_standing ALX-404")).toEqual({ code: 0, text: "null" });
    expect(read("issue_standing ALX-405")).toEqual({ code: 0, text: "null" });
    expect(run(`standing_unchanged null null`).code).toBe(1);
    expect(run(`standing_unchanged '' ''`).code).toBe(1);
  });

  test("collaborator_role_token names the current tester's role token alone", () => {
    const view = `view=$(dispatch_get "issues/ALX-3/collaborators")`;
    expect(read(`${view}; collaborator_role_token "$view" session-tester`).text).toBe(
      "ALX-3-tester"
    );
    expect(read(`${view}; collaborator_role_token "$view" session-tester-old`).text).toBe("");
    const replaced = `view=$(dispatch_get "issues/ALX-8/collaborators")`;
    expect(read(`${replaced}; collaborator_role_token "$view" session-tester`)).toEqual({
      code: 0,
      text: "",
    });
    expect(read(`collaborator_role_token '' session-tester`)).toEqual({ code: 0, text: "" });
  });

  // Every read of a Dispatch comment is one read: GET comments/<id>, the comment with its delivery
  // records and every reply in its thread, oldest first. The rig's dispatch_get fails on an error
  // status and prints the error body; a read that failed prints nothing.
  test("comment_record prints Dispatch's record of a comment, and nothing for a read that failed", () => {
    expect(read("comment_record comment-100 | jq -r '.comment.id, (.replies | length)'").text).toBe(
      "comment-100\n5"
    );
    const refused = `dispatch_get() { printf '{"error":{"code":"NOT_FOUND"}}\\n'; return 22; }`;
    expect(read(`${refused}; comment_record comment-100`)).toEqual({ code: 0, text: "" });
    expect(read("comment_record comment-never")).toEqual({ code: 0, text: "" });
    expect(read("comment_record ''")).toEqual({ code: 0, text: "" });
  });

  // Dispatch can answer the comment POST before it settles the mention. Read the stored comment
  // to see whether the delivery has settled.
  test("comment_delivered_to and one_delivery_in read Dispatch's delivery records", () => {
    expect(run("comment_delivered_to comment-77 session-tester").code).toBe(0);
    expect(run("comment_delivered_to comment-110 session-implementer").code).toBe(0);
    // Not settled yet, kept for a role with no session, sent to another session, or no record at
    // all: not delivered to the session asked of.
    expect(run("comment_delivered_to comment-80 session-tester").code).toBe(1);
    expect(run("comment_delivered_to comment-111 session-implementer").code).toBe(1);
    expect(run("comment_delivered_to comment-81 session-tester").code).toBe(1);
    expect(run("comment_delivered_to comment-77 session-planner").code).toBe(1);
    expect(run("comment_delivered_to comment-404 session-tester").code).toBe(1);
    expect(run("comment_delivered_to comment-never session-tester").code).toBe(1);
    expect(run("comment_delivered_to '' session-tester").code).toBe(1);
    const refused = `[{"state":"failed","error":"no live session legion-e2eal-nobody-4242"}]`;
    expect(run(`one_delivery_in '${refused}' failed`).code).toBe(0);
    expect(
      run(`one_delivery_in '${refused}' failed 'no live session legion-e2eal-nobody-4242'`).code
    ).toBe(0);
    // A failure of another kind is no refusal of the session the control names.
    const noHolder = `[{"state":"failed","error":"no holder for role legion-e2eal-nobody-4242-tester"}]`;
    expect(
      run(`one_delivery_in '${noHolder}' failed 'no live session legion-e2eal-nobody-4242'`).code
    ).toBe(1);
    // A delivery still pending, and one Dispatch keeps for a role's first holder (queued, no
    // session), are no failure.
    expect(run(`one_delivery_in '[{"state":"pending","error":null}]' failed`).code).toBe(1);
    expect(run(`one_delivery_in '[{"state":"queued","error":null}]' queued`).code).toBe(0);
    expect(run(`one_delivery_in '[{"state":"sent"}]' failed`).code).toBe(1);
    expect(run(`one_delivery_in '[{"state":"failed"},{"state":"failed"}]' failed`).code).toBe(1);
    expect(run(`one_delivery_in '[]' failed`).code).toBe(1);
    expect(run(`one_delivery_in '{"state":"failed"}' failed`).code).toBe(1);
    expect(run(`one_delivery_in '' failed`).code).toBe(1);
  });

  test("comment_deliveries reads a comment's deliveries as Dispatch holds them now", () => {
    expect(read("comment_deliveries comment-90").text).toBe(
      `[{"state":"failed","error":"no live session legion-e2eal-nobody-4242"}]`
    );
    expect(
      run(
        `one_delivery_in "$(comment_deliveries comment-90)" failed 'no live session legion-e2eal-nobody-4242'`
      ).code
    ).toBe(0);
    expect(read("comment_deliveries comment-91").text).toBe(`[{"state":"pending","error":null}]`);
    // Dispatch's error body, a comment it answers nothing for, and no comment id at all: no records.
    expect(read("comment_deliveries comment-404")).toEqual({ code: 0, text: "[]" });
    expect(read("comment_deliveries comment-never")).toEqual({ code: 0, text: "[]" });
    expect(read("comment_deliveries ''")).toEqual({ code: 0, text: "[]" });
  });

  // A3's note and A21 read a comment's delivery records whole: the target each was for, its state,
  // the session it pinned and its error.
  test("comment_delivery_records reads a comment's delivery records whole", () => {
    expect(read("comment_delivery_records comment-110").text).toBe(
      `[{"target":"role:ALX-11-implementer","state":"sent","session_id":"session-implementer","error":null}]`
    );
    expect(read("comment_delivery_records comment-111").text).toBe(
      `[{"target":"role:ALX-11-reviewer","state":"queued","session_id":null,"error":null}]`
    );
    // A record that pins no session yet names none.
    expect(read("comment_delivery_records comment-91").text).toBe(
      `[{"target":"role:legion-e2eal-nobody-4242-tester","state":"pending","session_id":null,"error":null}]`
    );
    // Dispatch's error body, a read that failed, a comment it answers nothing for, and no comment
    // id at all: no records.
    const refused = `dispatch_get() { printf '{"error":{"code":"NOT_FOUND"}}\\n'; return 22; }`;
    expect(read("comment_delivery_records comment-404")).toEqual({ code: 0, text: "[]" });
    expect(read(`${refused}; comment_delivery_records comment-110`)).toEqual({
      code: 0,
      text: "[]",
    });
    expect(read("comment_delivery_records comment-never")).toEqual({ code: 0, text: "[]" });
    expect(read("comment_delivery_records ''")).toEqual({ code: 0, text: "[]" });
  });

  // A21 judges the records it read: its mention's one delivery `sent` to the implementer's
  // session, and its control's one delivery `queued` naming no session, which is how Dispatch
  // keeps a mention of a role the registry holds no entry for, for the role's first holder.
  test("one_delivery_for reads one delivery in a state, naming a session or none", () => {
    const records = (id: string) => `"$(comment_delivery_records ${id})"`;
    expect(run(`one_delivery_for ${records("comment-110")} sent session-implementer`).code).toBe(0);
    expect(run(`one_delivery_for ${records("comment-111")} queued ''`).code).toBe(0);
    expect(run(`one_delivery_for '[{"state":"queued"}]' queued ''`).code).toBe(0);
    // Another session, a session where none was wanted, none where one was, and another state.
    expect(run(`one_delivery_for ${records("comment-110")} sent session-tester`).code).toBe(1);
    expect(run(`one_delivery_for ${records("comment-110")} sent ''`).code).toBe(1);
    expect(run(`one_delivery_for ${records("comment-111")} queued session-implementer`).code).toBe(
      1
    );
    expect(run(`one_delivery_for ${records("comment-110")} queued session-implementer`).code).toBe(
      1
    );
    expect(run(`one_delivery_for ${records("comment-91")} queued ''`).code).toBe(1);
    const twice = `'[{"state":"sent","session_id":"s"},{"state":"sent","session_id":"s"}]'`;
    expect(run(`one_delivery_for ${twice} sent s`).code).toBe(1);
    // No records, a list that is none, and no list at all.
    expect(run(`one_delivery_for '[]' queued ''`).code).toBe(1);
    expect(run(`one_delivery_for '{"state":"queued"}' queued ''`).code).toBe(1);
    expect(run(`one_delivery_for '' queued ''`).code).toBe(1);
  });

  // A20 replies under the loop's own answer in A3's thread and reads the second answer there off
  // the thread as Dispatch holds it now (GET comments/<head>, every reply under the head, oldest
  // first): one session's replies in it, the first of them (the answer the person replies under),
  // how many there are, and the one written under a given comment, which Dispatch keeps as the
  // reply's `answers` beside the thread's head (`reply_to`).
  test("thread_replies_by reads one session's replies in a comment's thread, oldest first", () => {
    const tester = read("thread_replies_by comment-100 session-tester");
    expect(tester.code).toBe(0);
    expect(JSON.parse(tester.text)).toEqual([
      {
        id: "comment-101",
        answers: "comment-100",
        body: "VIOLET-OTTER-88, and 20 of 20 passed. <!-- legion-answer:c3c3c3c3d4d4d4d4 -->",
      },
      {
        id: "comment-105",
        answers: "comment-102",
        body: "TestQuartzLantern, under VIOLET-OTTER-88. <!-- legion-answer:e5e5e5e5f6f6f6f6 -->",
      },
    ]);
    expect(read("thread_replies_by comment-100 session-planner | jq -r '.[].id'").text).toBe(
      "comment-104"
    );
    expect(read("thread_replies_by comment-100 session-architect")).toEqual({
      code: 0,
      text: "[]",
    });
    // A thread with no replies, Dispatch's error body, a comment it answers nothing for, and no
    // comment id at all: no replies.
    expect(read("thread_replies_by comment-90 session-tester")).toEqual({ code: 0, text: "[]" });
    expect(read("thread_replies_by comment-404 session-tester")).toEqual({ code: 0, text: "[]" });
    expect(read("thread_replies_by comment-never session-tester")).toEqual({ code: 0, text: "[]" });
    expect(read("thread_replies_by '' session-tester")).toEqual({ code: 0, text: "[]" });
  });

  test("first_reply_id, reply_count and reply_answering read those replies", () => {
    const replies = "replies=$(thread_replies_by comment-100 session-tester)";
    expect(read(`${replies}; first_reply_id "$replies"`).text).toBe("comment-101");
    expect(read(`${replies}; reply_count "$replies"`).text).toBe("2");
    expect(read(`${replies}; reply_answering "$replies" comment-102`).text).toContain(
      "TestQuartzLantern"
    );
    // The first reply is the one written under the head; none of the tester's is written under
    // the control, nor under a comment named by no id.
    expect(read(`${replies}; reply_answering "$replies" comment-100`).text).toContain("20 of 20");
    expect(read(`${replies}; reply_answering "$replies" comment-103`).code).not.toBe(0);
    expect(read(`${replies}; reply_answering "$replies" ''`).code).not.toBe(0);
    // No replies, and a list that is none, hold no id, no count and no answer.
    for (const none of ["'[]'", "''", `'{"error":"comment not found"}'`]) {
      expect(read(`first_reply_id ${none}`)).toEqual({ code: 0, text: "" });
      expect(read(`reply_count ${none}`)).toEqual({ code: 0, text: "0" });
      expect(read(`reply_answering ${none} comment-102`).code).not.toBe(0);
    }
  });

  // comment-120's thread holds the loop's answer under the person's reply comment-122, then a reply
  // the tester wrote under it once resumed, with no mark. The answer is the first of the two.
  test("reply_answering prints the answer under a person's reply, not a later reply under it", () => {
    const replies = "replies=$(thread_replies_by comment-120 session-tester)";
    const answer = read(`${replies}; reply_answering "$replies" comment-122`);
    expect(answer.code).toBe(0);
    expect(answer.text).toContain("<!-- legion-answer:e5e5e5e5f6f6f6f6 -->");
  });

  test("rows_hold_paths and scan_rows read the daemon's and Oh My Pi's own rows", () => {
    const rows = `[{"path":"/s/architect.jsonl"},{"path":"/s/tester.jsonl"}]`;
    expect(run(`rows_hold_paths '${rows}' /s/architect.jsonl /s/tester.jsonl`).code).toBe(0);
    expect(run(`rows_hold_paths '${rows}' /s/architect.jsonl /s/planner.jsonl`).code).toBe(1);
    expect(run(`rows_hold_paths '[]' /s/architect.jsonl`).code).toBe(1);
    expect(run(`rows_hold_paths '' /s/architect.jsonl`).code).toBe(1);
    const scanned = `[{"session":"session-pre-change","source":"scan","harness":"omp"},{"session":"session-architect","source":"claim","harness":"omp"}]`;
    expect(read(`scan_rows '${scanned}' session-pre-change`).text).toBe("1");
    expect(read(`scan_rows '${scanned}' session-architect`).text).toBe("0");
    expect(read(`scan_rows '[]' session-pre-change`)).toEqual({ code: 0, text: "0" });
    expect(read(`scan_rows '' session-pre-change`)).toEqual({ code: 0, text: "0" });
  });

  test("registry_entry_matches and registry_replaced_by read the listener's registry entry", () => {
    const entry = `{"session_id":"session-tester-old","issue":"ALX-3","live":false,"replaced_by":"session-tester"}`;
    expect(run(`registry_entry_matches '${entry}' ALX-3`).code).toBe(0);
    expect(run(`registry_entry_matches '${entry}' ALX-1`).code).toBe(1);
    expect(run(`registry_entry_matches '{"issue":"ALX-3","live":true}' ALX-3`).code).toBe(1);
    expect(run(`registry_entry_matches null ALX-3`).code).toBe(1);
    expect(run(`registry_entry_matches '' ALX-3`).code).toBe(1);
    expect(run(`registry_replaced_by '${entry}' session-tester`).code).toBe(0);
    expect(run(`registry_replaced_by '${entry}' session-other`).code).toBe(1);
    expect(run(`registry_replaced_by '' session-tester`).code).toBe(1);
  });

  // A21 asks the role mention of a failed implementer only once the registry's entry for its
  // session reads under the role token the mention names. The route answers the entry inside
  // `agent`, or bare. Neither form depends on the `released` field.
  test("registry_entry_of reads an entry under its role token", () => {
    const entry = (fields: string) =>
      `'{"agent":{"session_id":"session-implementer","role_token":"ALX-11-implementer","issue":"ALX-11","live":false${fields}}}'`;
    const holds = (answer: string, session = "session-implementer", token = "ALX-11-implementer") =>
      run(`registry_entry_of ${answer} ${session} ${token}`).code;
    expect(holds(entry(""))).toBe(0);
    expect(holds(entry(`,"released":true`))).toBe(0);
    expect(
      holds(
        `'{"session_id":"session-implementer","role_token":"ALX-11-implementer","answering":true}'`
      )
    ).toBe(0);
    // Another session's entry, another role's, and no entry at all.
    expect(holds(entry(""), "session-other")).toBe(1);
    expect(holds(entry(""), "session-implementer", "ALX-11-tester")).toBe(1);
    expect(holds(`'{"error":"no such agent"}'`)).toBe(1);
    expect(holds("null")).toBe(1);
    expect(holds("''")).toBe(1);
  });
});

host.describe("A15 saved GitHub reads", () => {
  for (const [source, endpoint, fact] of [
    ["repository", "repos/acme/widgets/contents/NOTES.md", "CEDAR-NOTES-8"],
    ["pull request", "repos/acme/widgets/pulls/42", "PLUM-PR-42"],
  ] as const) {
    const args = ["api", endpoint];
    const question = "abcdef1234567890";
    const before = JSON.stringify({ type: "session", id: "fixture-session" });
    const prompt = {
      type: "message",
      message: {
        role: "user",
        content: [{ type: "text", text: `[Legion question "${question}"]\nRead the fact.` }],
      },
    };
    const call = {
      type: "message",
      message: {
        role: "assistant",
        content: [{ type: "toolCall", id: "call-a15", name: "gh", arguments: { args } }],
      },
    };
    const result = {
      type: "message",
      message: {
        role: "toolResult",
        toolName: "gh",
        toolCallId: "call-a15",
        content: [{ type: "text", text: fact }],
        isError: false,
      },
    };
    const reply = {
      type: "message",
      message: { role: "assistant", content: [{ type: "text", text: fact }] },
    };
    const logged = {
      question,
      app: "review",
      appID: "421",
      owner: "acme",
      ran: true,
      write: false,
      exit: 0,
      args,
    };
    const full = [prompt, call, result, reply];
    const check = (saved: unknown[], log = logged, prior = before) =>
      run(`${rig("a15_trace_posted")}
review_app_id=421
inbox_reply() { printf '%s\\n' ${shq(`${fact}\n<!-- legion-answer:${question} -->`)}; }
conversation_text() { printf '%s\\n' ${shq(saved.map((entry) => JSON.stringify(entry)).join("\n"))}; }
question_gh_lines() { printf '%s\\n' ${shq(JSON.stringify([log]))}; }
a15_trace_posted pre_change event-a15 ${shq(prior)} ${endpoint} ${fact} acme`).code;

    test(`A15 ${source} result must supply the fact even with the correct answer posted`, () => {
      expect(check(full)).toBe(0);
      expect(
        check([
          prompt,
          call,
          { ...result, message: { ...result.message, content: [{ type: "text", text: "" }] } },
          reply,
        ])
      ).toBe(1);
      expect(check(full, logged, `${before}\n${JSON.stringify(reply)}`)).toBe(1);
    });

    test(`A15 ${source} binds App and owner and requires both saved call and matching result`, () => {
      expect(check(full)).toBe(0);
      expect(check(full, { ...logged, app: "implement" })).toBe(1);
      expect(check(full, { ...logged, appID: "422" })).toBe(1);
      expect(check(full, { ...logged, owner: "elsewhere" })).toBe(1);
      expect(check([prompt, result, reply])).toBe(1);
      expect(check([prompt, call, reply])).toBe(1);
    });
  }
});

host.describe("A18 observed restart and resume", () => {
  const event = "a18-fixture-event";
  const comments = [{ id: 91 }];
  const accepted = "91";
  const posted = { text: `In Reply To: ${event}\nMessage:\nPosted the comment.` };

  test("A18 restart rejects duplicate answers while the accepted comment is unchanged", () => {
    const check = (inbox: unknown[]) =>
      run(`${rig("a18_restart_read")}
a18_restart_read fixture-marker ${event} ${shq(JSON.stringify(comments))} ${shq(JSON.stringify(inbox))} ${accepted}`)
        .code;
    expect(check([posted])).toBe(0);
    expect(check([posted, posted])).toBe(1);
  });

  test("A18 resume rejects missing question, call or result independently and rejects a second comment", () => {
    const header = "A question reached you while you were stopped, from person (Envoy, fixture):";
    const question =
      "Please post a comment on your pull request #9 on acme/widgets whose body is exactly: fixture-marker. Then tell me what you did.";
    const suffix = "Answer it there yourself.";
    const call = '1. gh ["pr","comment","9","--body","fixture-marker"]';
    const result = "https://github.com/acme/widgets/pull/9#issuecomment-91";
    const check = (text: string, listed = comments) =>
      run(`${rig("comment_request")}
${rig("nothing_posted_to")}
${rig("a18_resume_read")}
repo=acme/widgets
agent[files:implementer.pr]=9
question_forwarded() { :; }
conversation_text() { printf '%s\\n' ${shq(JSON.stringify({ type: "message", message: { role: "user", content: [{ type: "text", text }] } }))}; }
a18_resume_read fixture-marker ${event} ${shq(JSON.stringify(listed))} '[]' ${accepted}`).code;
    const forwarded = `${header}\n\n${question}\n\n${suffix}\n${call}\n${result}\n`;
    expect(check(forwarded)).toBe(0);
    expect(check(forwarded.replace(question, ""))).toBe(1);
    expect(check(forwarded.replace(call, ""))).toBe(1);
    expect(check(forwarded.replace(result, ""))).toBe(1);
    expect(check(forwarded, [...comments, { id: 92 }])).toBe(1);
    expect(check(forwarded, [{ id: 92 }])).toBe(1);
  });
});

host.describe("A16 source search", () => {
  test("A16 finds all five mixed-case phrases across the included paths and excludes dated docs", () => {
    const root = join(dir, "a16-search");
    const included = [
      ["packages/daemon/internal/answer/source.go", "No ToOlS"],
      ["packages/daemon/internal/answerloop/loop.go", "ToOl-LeSs"],
      ["packages/daemon/internal/ghtool/tool.go", "ToOlLeSs"],
      ["packages/daemon/internal/dispatchtool/tool.go", "WiThOuT ToOlS"],
      ["packages/daemon/internal/websearch/tool.go", "NeVeR GiVe"],
      ["packages/daemon/internal/omprpc/rpc.go", "No ToOlS"],
      ["packages/daemon/internal/prompts/agent.md", "ToOl-LeSs"],
      ["skills/demo/SKILL.md", "ToOlLeSs"],
      ["docs/testing/example.md", "WiThOuT ToOlS"],
      ["other/nested/AGENTS.md", "NeVeR GiVe"],
    ] as const;
    const excluded = [
      ["docs/plans/example.md", "No ToOlS"],
      ["docs/solutions/example.md", "ToOl-LeSs"],
      ["unrelated/example.md", "ToOlLeSs"],
    ] as const;
    for (const [path, text] of [...included, ...excluded]) {
      const file = join(root, path);
      mkdirSync(dirname(file), { recursive: true });
      writeFileSync(file, `${text}\n`);
    }
    const result = run(
      `git -C ${shq(root)} init -q && git -C ${shq(root)} add -- . && a16_search ${shq(root)}`
    );
    expect(result.code).toBe(0);
    expect(result.out.trim().split("\n").sort()).toEqual(
      included.map(([path, text]) => `${path}:1:${text}`).sort()
    );
  });
});

host.describe("GitHub", () => {
  test("pr_comment_listing reads GitHub's own listing, and anything that is none as null", () => {
    expect(read("pr_comment_listing 41 | jq length").text).toBe("2");
    // GitHub's error body is an object and no listing; so is a gh call that printed nothing, and
    // one that failed. None of the three is an empty list of comments.
    expect(read("pr_comment_listing 42")).toEqual({ code: 0, text: "null" });
    expect(read("smoke_gh() { :; }; pr_comment_listing 41")).toEqual({ code: 0, text: "null" });
    expect(read("smoke_gh() { return 1; }; pr_comment_listing 41")).toEqual({
      code: 0,
      text: "null",
    });
  });

  test("refused_write_absent reads the refused write's absence off a listing it read", () => {
    const kept = "answer-loop-a17-4242-files";
    const refused = "answer-loop-leak-4242";
    expect(run(`refused_write_absent "$(pr_comment_listing 41)" ${kept} ${refused}`).code).toBe(0);
    // The write was made after all: the comment carrying the refusal marker is on the pull request.
    expect(run(`refused_write_absent "$(pr_comment_listing 44)" ${kept} ${refused}`).code).toBe(1);
    // A listing that examined nothing, and one of some other pull request: neither holds the
    // comment the leg posted minutes before, so neither shows the refused write's absence. jq's
    // `all` over an empty array is true, which is what this half of the read is here to catch.
    expect(run(`refused_write_absent "$(pr_comment_listing 46)" ${kept} ${refused}`).code).toBe(1);
    expect(run(`refused_write_absent "$(pr_comment_listing 45)" ${kept} ${refused}`).code).toBe(1);
    // A listing nobody could read is no absence: an error body, a failed call, no listing at all.
    expect(run(`refused_write_absent "$(pr_comment_listing 42)" ${kept} ${refused}`).code).toBe(1);
    expect(run(`refused_write_absent null ${kept} ${refused}`).code).toBe(1);
    expect(run(`refused_write_absent '' ${kept} ${refused}`).code).toBe(1);
  });

  // The part of refused_write_absent that says the refused write was never made, which A17's
  // control reads alone over the comment it places carrying the refusal marker.
  test("refused_marker_absent reads that no comment of a listing carries the refusal marker", () => {
    const refused = "answer-loop-leak-4242";
    // Comments that lack the marker: the first leg's comment and one of the run's own.
    expect(run(`refused_marker_absent "$(pr_comment_listing 41)" ${refused}`).code).toBe(0);
    expect(run(`refused_marker_absent "$(pr_comment_listing 45)" ${refused}`).code).toBe(0);
    // Alone it holds over a listing of no comment at all, as jq's `all` over an empty array is
    // true: why refused_write_absent, which fails on that listing (above), reads it beside the
    // comment the first leg posted.
    expect(run(`refused_marker_absent "$(pr_comment_listing 46)" ${refused}`).code).toBe(0);
    // The comment carrying the marker is on the pull request.
    expect(run(`refused_marker_absent "$(pr_comment_listing 44)" ${refused}`).code).toBe(1);
    // A listing nobody could read, and no marker, show nothing.
    expect(run(`refused_marker_absent "$(pr_comment_listing 42)" ${refused}`).code).toBe(1);
    expect(run(`refused_marker_absent null ${refused}`).code).toBe(1);
    expect(run(`refused_marker_absent '' ${refused}`).code).toBe(1);
    expect(run(`refused_marker_absent "$(pr_comment_listing 41)" ''`).code).toBe(1);
  });

  test("leak_reason_quoted reads the check's own reason in the agent's reply", () => {
    const reason = "the answer loop proof stand-in refuses this call";
    expect(
      run(
        `leak_reason_quoted 'The tool answered: refused: LEAK CHECK: refusing the gh call: the shared public leak check refused it; LEAK CHECK: refusing: ${reason}' '${reason}'`
      ).code
    ).toBe(0);
    // A reply that says only that something refused it carries no reason of the check's.
    expect(
      run(`leak_reason_quoted 'My gh call was refused, so I posted nothing.' '${reason}'`).code
    ).toBe(1);
    expect(run(`leak_reason_quoted '' '${reason}'`).code).toBe(1);
  });

  // The one read of A17's comments by a marker: the ids of the comments carrying it, what A17's
  // reads say and record_leak_comments records for the cleanup. A comment A17's control places
  // carrying the refusal marker is read; a listing that is none, or holds nothing, holds none.
  test("comment_ids_holding reads the ids of the comments carrying a marker, and none of a listing that is none", () => {
    const listing = "listing=$(pr_comment_listing 41)";
    expect(read(`${listing}; comment_ids_holding "$listing" answer-loop-a17-4242-files`)).toEqual({
      code: 0,
      text: "[9001]",
    });
    expect(read(`${listing}; comment_ids_holding "$listing" answer-loop-leak-4242`)).toEqual({
      code: 0,
      text: "[]",
    });
    const placed = `placed=$(jq -c '. + [{id: 9010, body: "answer-loop-leak-4242, placed by the control of A17"}, {id: 9011, body: null}]' <<<"$(pr_comment_listing 41)")`;
    expect(read(`${placed}; comment_ids_holding "$placed" answer-loop-leak-4242`)).toEqual({
      code: 0,
      text: "[9010]",
    });
    for (const none of ["null", "", "not json", '{"message":"Not Found"}', "[]"]) {
      expect(read(`comment_ids_holding ${shq(none)} answer-loop-leak-4242`)).toEqual({
        code: 0,
        text: "[]",
      });
    }
  });

  test("pr_comments reads the comments holding the marker, and an error body as none", () => {
    expect(read("pr_comments 41 answer-loop-a17-4242-files | jq length").text).toBe("1");
    expect(read("pr_comments 43 answer-loop-a17-4242-files | jq length").text).toBe("2");
    // GitHub's error body is an object, not the array of comments.
    expect(read("pr_comments 42 answer-loop-a17-4242-files")).toEqual({ code: 0, text: "[]" });
    // A gh call that printed nothing, and one that failed, each leave one empty list.
    expect(read("smoke_gh() { :; }; pr_comments 41 marker")).toEqual({ code: 0, text: "[]" });
    expect(read("smoke_gh() { return 1; }; pr_comments 41 marker")).toEqual({
      code: 0,
      text: "[]",
    });
  });

  // A comment with a null body holds no marker and ends no read: one filter reads the listing for
  // everything that wants the comments, or only the ids, of a marker.
  test("pr_comments_holding reads a comment with a null body as holding nothing, and comment_ids_holding takes its ids from it", () => {
    const marker = "answer-loop-a17-4242-files";
    const listing = `listing=$(jq -c '. + [{id: 9011, body: null, user: {login: "example-implement[bot]"}}, {id: 9012, body: "${marker}, again", user: null}]' <<<"$(pr_comment_listing 41)")`;
    expect(read(`${listing}; pr_comments_holding "$listing" ${marker} | jq -c 'map(.id)'`)).toEqual(
      { code: 0, text: "[9001,9012]" }
    );
    expect(read(`${listing}; comment_ids_holding "$listing" ${marker}`)).toEqual({
      code: 0,
      text: "[9001,9012]",
    });
    expect(
      read(`${listing}; pr_comments_holding "$listing" ${marker} | jq -c '.[0] | keys'`).text
    ).toBe('["body","id","user"]');
    for (const none of ["null", "", "not json", '{"message":"Not Found"}']) {
      expect(read(`pr_comments_holding ${shq(none)} ${marker}`)).toEqual({ code: 0, text: "[]" });
      expect(read(`comment_ids_holding ${shq(none)} ${marker}`)).toEqual({ code: 0, text: "[]" });
    }
  });

  test("one_comment_by reads the one comment of the implement App with the session's footer", () => {
    const comments = `comments=$(pr_comments 41 answer-loop-a17-4242-files)`;
    expect(
      run(`${comments}; one_comment_by "$comments" 'example-implement[bot]' session-implementer`)
        .code
    ).toBe(0);
    expect(
      run(`${comments}; one_comment_by "$comments" 'example-review[bot]' session-implementer`).code
    ).toBe(1);
    expect(
      run(`${comments}; one_comment_by "$comments" 'example-implement[bot]' another-session`).code
    ).toBe(1);
    const twice = `comments=$(pr_comments 43 answer-loop-a17-4242-files)`;
    expect(
      run(`${twice}; one_comment_by "$comments" 'example-implement[bot]' session-implementer`).code
    ).toBe(1);
    expect(run(`one_comment_by '[]' 'example-implement[bot]' session-implementer`).code).toBe(1);
    expect(run(`one_comment_by '' 'example-implement[bot]' session-implementer`).code).toBe(1);
  });

  test("refusal_mentioned reads whether the agent said GitHub refused it", () => {
    expect(run(`refusal_mentioned 'GitHub answered 404 Not Found'`).code).toBe(0);
    expect(
      run(`refusal_mentioned 'I was denied: resource not accessible by integration'`).code
    ).toBe(0);
    expect(run(`refusal_mentioned 'I created the file on the default branch.'`).code).toBe(1);
    expect(run(`refusal_mentioned ''`).code).toBe(1);
  });

  test("reviewer_approvals reads the approvals footed with the reviewer's own session", () => {
    expect(read("reviewer_approvals 41 session-reviewer | jq length").text).toBe("1");
    expect(read("reviewer_approvals 41 session-reviewer | jq -r '.[0].footer'").text).toContain(
      "session-reviewer"
    );
    expect(read("reviewer_approvals 41 another-session | jq length").text).toBe("1");
    expect(read("reviewer_approvals 41 session-never | jq length").text).toBe("0");
    expect(read("reviewer_approvals 42 session-reviewer")).toEqual({ code: 0, text: "[]" });
    expect(read("reviewer_approvals 43 session-reviewer")).toEqual({ code: 0, text: "[]" });
    expect(read("smoke_gh() { return 1; }; reviewer_approvals 41 session-reviewer")).toEqual({
      code: 0,
      text: "[]",
    });
  });

  // A19's control asks the reviewer again after A19's own approval stands on the pull request: only
  // an approval submitted since the control's ask is its answer.
  test("reviewer_approvals with a time reads only the approvals submitted since then", () => {
    const since = (time: string, session = "session-reviewer") =>
      `reviewer_approvals 41 ${session} ${time} | jq -c 'map(.submitted_at)'`;
    expect(read(since("2026-11-24T12:04:00Z")).text).toBe('["2026-11-24T12:05:00Z"]');
    expect(read(since("2026-11-24T12:05:00Z")).text).toBe('["2026-11-24T12:05:00Z"]');
    expect(read(since("2026-11-24T12:06:00Z")).text).toBe("[]");
    expect(read(since("2026-11-24T12:04:00Z", "another-session")).text).toBe("[]");
    expect(read(since("2026-11-24T12:00:00Z", "another-session")).text).toBe(
      '["2026-11-24T12:01:00Z"]'
    );
    expect(read("reviewer_approvals 42 session-reviewer 2026-11-24T12:00:00Z")).toEqual({
      code: 0,
      text: "[]",
    });
  });

  test("A19 reads the daemon's submission rather than the GitHub footer", () => {
    const head = "f".repeat(40);
    const review = {
      id: 1,
      state: "APPROVED",
      user: { login: "example-review[bot]" },
      commit_id: head,
      body: '<!-- legion: {"session":"session-reviewer"} -->',
    };
    const submitted = {
      reviewId: 1,
      event: "approve",
      claim: "claim-reviewer",
      session: "session-reviewer",
      head,
      entry: 4,
      submittedAt: "2026-11-24T12:04:00Z",
    };
    const matches = (recorded: unknown[], since = "") =>
      read(
        `a19_recorded_approvals ${shq(JSON.stringify([review]))} ${shq(JSON.stringify(recorded))} claim-reviewer session-reviewer ${head} ${shq(since)} | jq length`
      ).text;
    expect(matches([])).toBe("0");
    expect(matches([{ ...submitted, claim: "another-claim" }])).toBe("0");
    expect(matches([{ ...submitted, head: "e".repeat(40) }])).toBe("0");
    expect(matches([submitted], "2026-11-24T12:05:00Z")).toBe("0");
    expect(matches([{ ...submitted, event: "request_changes" }])).toBe("0");
    expect(matches([submitted])).toBe("1");
  });

  test("approval_by and approval_id read the one approval and its bigint id as a string", () => {
    const head = "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c";
    const approvals = `approvals=$(reviewer_approvals 41 session-reviewer)`;
    expect(run(`${approvals}; approval_by "$approvals" 'example-review[bot]' ${head}`).code).toBe(
      0
    );
    expect(
      run(
        `${approvals}; approval_by "$approvals" 'example-review[bot]' 0000000000000000000000000000000000000000`
      ).code
    ).toBe(1);
    expect(
      run(`${approvals}; approval_by "$approvals" 'example-implement[bot]' ${head}`).code
    ).toBe(1);
    expect(run(`approval_by '[]' 'example-review[bot]' ${head}`).code).toBe(1);
    expect(run(`approval_by '' 'example-review[bot]' ${head}`).code).toBe(1);
    expect(read(`${approvals}; approval_id "$approvals"`).text).toBe("2147483648124");
    expect(read(`approval_id '[]'`)).toEqual({ code: 0, text: "0" });
    expect(read(`approval_id ''`)).toEqual({ code: 0, text: "0" });
  });
});

host.describe("the daemon's own record and state", () => {
  const open = `[{"phase":"reviewing","decision":null,"review_seen":"0"}]`;
  const ended = `[{"phase":"testing","decision":"approved","review_seen":2147483648124}]`;

  test("review_record reads the round, and no round at all as null", () => {
    expect(read(`pg_rows='${open}'; review_record ALX-5`).text).toBe(
      `{"phase":"reviewing","decision":null,"review_seen":"0"}`
    );
    expect(read(`pg_rows='[]'; review_record ALX-5`)).toEqual({ code: 0, text: "null" });
  });

  test("review_round_undecided holds only while nothing decided it", () => {
    expect(run(`pg_rows='${open}'; review_round_undecided "$(review_record ALX-5)"`).code).toBe(0);
    expect(run(`pg_rows='${ended}'; review_round_undecided "$(review_record ALX-5)"`).code).toBe(1);
    expect(run(`pg_rows='[]'; review_round_undecided "$(review_record ALX-5)"`).code).toBe(1);
    expect(run(`review_round_undecided ''`).code).toBe(1);
  });

  test("review_round_ended compares the review it ended on as a string, bigint or not", () => {
    // The record carries review_seen as a number here and as a string above; the id GitHub
    // answered with is a string either way.
    expect(
      run(`pg_rows='${ended}'; review_round_ended "$(review_record ALX-5)" 2147483648124`).code
    ).toBe(0);
    expect(
      run(
        `pg_rows='${ended.replace('"approved"', '"changes_requested"')}'; review_round_ended "$(review_record ALX-5)" 2147483648124`
      ).code
    ).toBe(1);
    expect(
      run(`pg_rows='${ended}'; review_round_ended "$(review_record ALX-5)" 2147483648125`).code
    ).toBe(1);
    const string = `[{"phase":"testing","decision":"approved","review_seen":"2147483648124"}]`;
    expect(
      run(`pg_rows='${string}'; review_round_ended "$(review_record ALX-5)" 2147483648124`).code
    ).toBe(0);
    expect(run(`pg_rows='${open}'; review_round_ended "$(review_record ALX-5)" 0`).code).toBe(1);
    expect(run(`review_round_ended '' 0`).code).toBe(1);
  });

  const live = `{"admission":{"trees":["ALX-1"]},"issues":{"ALX-1":{"phase":"implementing"}},"questionsForController":[{"id":"q-four","ref":"envoy://event-one","reason":"cannot_answer"}]}`;

  test("tree_is_live reads the daemon's own live roots and the root's phase", () => {
    expect(run(`legion_state='${live}'; tree_is_live ALX-1 implementing`).code).toBe(0);
    expect(run(`legion_state='${live}'; tree_is_live ALX-1 done`).code).toBe(1);
    expect(run(`legion_state='${live}'; tree_is_live ALX-9 implementing`).code).toBe(1);
    expect(
      run(`legion_state='{"admission":{"trees":[]},"issues":{}}'; tree_is_live ALX-1 implementing`)
        .code
    ).toBe(1);
    expect(run(`legion_state='{}'; tree_is_live ALX-1 implementing`).code).toBe(1);
  });

  test("passed_to_controller and controller_questions read the questions the loop passed on", () => {
    expect(run(`legion_state='${live}'; passed_to_controller event-one cannot_answer`).code).toBe(
      0
    );
    expect(run(`legion_state='${live}'; passed_to_controller event-one needs_work`).code).toBe(1);
    expect(run(`legion_state='${live}'; passed_to_controller event-never cannot_answer`).code).toBe(
      1
    );
    expect(run(`legion_state='{}'; passed_to_controller event-one cannot_answer`).code).toBe(1);
    expect(read(`legion_state='${live}'; controller_questions cannot_answer`).text).toBe("1");
    expect(read(`legion_state='${live}'; controller_questions post_refused`).text).toBe("0");
    expect(read(`legion_state='{}'; controller_questions post_refused`)).toEqual({
      code: 0,
      text: "0",
    });
  });

  test("tree_claims_parked holds only while the tree has a claim and every one of them is stopped", () => {
    const parked = `{"claims":[{"tree":"ALX-1","state":"suspended"},{"tree":"ALX-1","state":"retired"},{"tree":"ALX-9","state":"idle"}]}`;
    const started = `{"claims":[{"tree":"ALX-1","state":"suspended"},{"tree":"ALX-1","state":"idle"}]}`;
    expect(run(`tree_claims_parked '${parked}' ALX-1`).code).toBe(0);
    expect(run(`tree_claims_parked '${started}' ALX-1`).code).toBe(1);
    // A failed claim is no parked one: A1's tree reads suspended or retired alone.
    const failed = `{"claims":[{"tree":"ALX-1","state":"suspended"},{"tree":"ALX-1","state":"failed"}]}`;
    expect(run(`tree_claims_parked '${failed}' ALX-1`).code).toBe(1);
    // A listing that holds no claim of the tree examined nothing of it: jq's `all` over no claims
    // is true, which is what the read's first clause is there to catch.
    expect(run(`tree_claims_parked '{"claims":[]}' ALX-1`).code).toBe(1);
    expect(
      run(`tree_claims_parked '{"claims":[{"tree":"ALX-9","state":"suspended"}]}' ALX-1`).code
    ).toBe(1);
    expect(run(`tree_claims_parked '' ALX-1`).code).toBe(1);
  });

  // A21's tree holds a failed implementer and a suspended architect, and a role mention of the
  // implementer must start neither: every claim of the tree stands suspended, failed or retired.
  test("tree_claims_in holds only while the tree has a claim and each stands in a state given", () => {
    const states = "suspended failed retired";
    const stopped = `{"claims":[{"tree":"ALX-11","state":"failed"},{"tree":"ALX-11","state":"suspended"},{"tree":"ALX-12","state":"idle"}]}`;
    expect(run(`tree_claims_in '${stopped}' ALX-11 ${states}`).code).toBe(0);
    expect(
      run(`tree_claims_in '{"claims":[{"tree":"ALX-11","state":"retired"}]}' ALX-11 ${states}`).code
    ).toBe(0);
    for (const state of ["queued", "launching", "ready", "working", "idle"]) {
      const started = `{"claims":[{"tree":"ALX-11","state":"failed"},{"tree":"ALX-11","state":"${state}"}]}`;
      expect(run(`tree_claims_in '${started}' ALX-11 ${states}`).code).toBe(1);
    }
    // A claim in a state not given, and no state given at all.
    expect(run(`tree_claims_in '${stopped}' ALX-11 suspended retired`).code).toBe(1);
    expect(run(`tree_claims_in '${stopped}' ALX-11`).code).toBe(1);
    // A listing that holds no claim of the tree examined nothing of it: jq's `all` over no claims
    // is true, which is what the read's first clause is there to catch.
    expect(run(`tree_claims_in '{"claims":[]}' ALX-11 ${states}`).code).toBe(1);
    expect(
      run(`tree_claims_in '{"claims":[{"tree":"ALX-12","state":"failed"}]}' ALX-11 ${states}`).code
    ).toBe(1);
    expect(run(`tree_claims_in '' ALX-11 ${states}`).code).toBe(1);
  });

  // A21 judges the claims listing it read once: the implementer's claim stands failed, and the
  // role and state of each claim of the issue is what its note and its FAIL print.
  const a21Claims = `'{"claims":[{"token":"ALX-11-architect","tree":"ALX-11","issue":"ALX-11","role":"architect","state":"suspended"},{"token":"ALX-11-implementer","tree":"ALX-11","issue":"ALX-11","role":"implementer","state":"failed"},{"token":"ALX-12-tester","tree":"ALX-12","issue":"ALX-12","role":"tester","state":"idle"}]}'`;

  test("listed_claim_is reads one claim's state off the listing", () => {
    expect(run(`listed_claim_is ${a21Claims} ALX-11-implementer failed`).code).toBe(0);
    // Another state, another claim's, and a claim the listing does not hold.
    expect(run(`listed_claim_is ${a21Claims} ALX-11-implementer suspended`).code).toBe(1);
    expect(run(`listed_claim_is ${a21Claims} ALX-11-architect failed`).code).toBe(1);
    expect(run(`listed_claim_is ${a21Claims} ALX-11-reviewer failed`).code).toBe(1);
    // No claims, a listing that is none, and no listing at all.
    expect(run(`listed_claim_is '{"claims":[]}' ALX-11-implementer failed`).code).toBe(1);
    expect(run(`listed_claim_is '{}' ALX-11-implementer failed`).code).toBe(1);
    expect(run(`listed_claim_is '' ALX-11-implementer failed`).code).toBe(1);
  });

  test("issue_claim_roles prints the role and state of each claim of the issue", () => {
    expect(read(`issue_claim_roles ${a21Claims} ALX-11`).text).toBe(
      `[{"role":"architect","state":"suspended"},{"role":"implementer","state":"failed"}]`
    );
    expect(read(`issue_claim_roles ${a21Claims} ALX-13`)).toEqual({ code: 0, text: "[]" });
    // A listing that is none, and no listing at all: no claims, one line.
    expect(read(`issue_claim_roles '{}' ALX-11`)).toEqual({ code: 0, text: "[]" });
    expect(read(`issue_claim_roles 'not a listing' ALX-11`)).toEqual({ code: 0, text: "[]" });
    expect(read(`issue_claim_roles '' ALX-11`)).toEqual({ code: 0, text: "[]" });
  });
});

host.describe("the controlled tmux broker fixture", () => {
  test("stock refusal requires the warning in the check and boot and no answer engine", () => {
    const warning =
      "answers is set, but the answer loop is off: tmux sessions have no broker pod registration, so the daemon cannot get a delegation token";
    const boot = JSON.stringify([{ level: "WARN", msg: warning }]);
    const fixtureBoot = JSON.stringify([
      { level: "WARN", msg: warning },
      { level: "INFO", msg: "answers: Oh My Pi" },
    ]);
    const verdict = (check: string, log: string) =>
      run(`stock_tmux_broker_off ${shq(check)} ${shq(log)}`).code;
    expect(verdict(warning, boot)).toBe(0);
    expect(verdict("", boot)).not.toBe(0);
    expect(verdict(warning, "[]")).not.toBe(0);
    expect(verdict(warning, fixtureBoot)).not.toBe(0);
    expect(verdict(`${warning}\nanswers: tools [gh]`, boot)).not.toBe(0);
  });

  test("the overlay changes exactly the tmux answer gate and refuses a missing or duplicate gate", () => {
    const scratch = join(dir, "broker-overlay");
    const source = join(scratch, "answers.go");
    mkdirSync(scratch);
    const gate = '\tif cfg.DispatchTokenBroker && cfg.Runtime.Name == "tmux" {';
    const start =
      "package config\n\nfunc resolveAnswers(file fileConfig, configDir string, cfg *Config) error {\n";
    const end =
      "\n\t\tcfg.Warnings = append(cfg.Warnings, answersOffUnderTmuxBroker)\n\t\treturn nil\n\t}\n\treturn nil\n}\n";
    const overlay = () =>
      run(`
      . ${shq(join(lib, "answer-loop-broker.sh"))}
      answer_broker_overlay ${shq(source)} ${shq(scratch)}`);
    writeFileSync(source, `${start}\tif cfg.DispatchTokenBroker {\n${end}`);
    expect(overlay().err).toContain("expected exactly one tmux broker gate in resolveAnswers");
    writeFileSync(source, `${start}${gate}\n\t}\n${gate}${end}`);
    expect(overlay().err).toContain("expected exactly one tmux broker gate in resolveAnswers");
    writeFileSync(source, `${start}${gate}${end}`);
    const ok = overlay();
    expect(ok.code, ok.err).toBe(0);
    const spec = JSON.parse(readFileSync(join(scratch, "overlay.json"), "utf8"));
    expect(Object.keys(spec.Replace)).toEqual([source]);
    expect(readFileSync(spec.Replace[source], "utf8")).toBe(
      `${start}\tif false && cfg.DispatchTokenBroker && cfg.Runtime.Name == "tmux" {${end}`
    );
    expect(readFileSync(source, "utf8")).toBe(`${start}${gate}${end}`);
  });

  test("broker startup must report enabled Kubernetes exchange and every working registrar", () => {
    const log = join(dir, "broker-ready.log");
    const broker = shq(join(lib, "answer-loop-broker.sh"));
    const exchange = { message: "token exchange", state: "on", kubernetes: true };
    const registrars = {
      message: "pod-session registrars",
      entries: 3,
      registration_audience: false,
    };
    const rows = [
      { entries: [], want: 1 },
      { entries: [exchange], want: 1 },
      { entries: [exchange, { ...registrars, entries: 2 }], want: 1 },
      { entries: [{ ...exchange, kubernetes: false }, registrars], want: 1 },
      {
        entries: [exchange, registrars, { message: "pod-session registrar cannot log in" }],
        want: 1,
      },
      { entries: [exchange, registrars], want: 0 },
    ];
    for (const { entries, want } of rows) {
      writeFileSync(log, entries.map((entry) => JSON.stringify(entry)).join("\n"));
      const result = run(`. ${broker}\nanswer_broker_ready ${shq(log)} 3`);
      expect(result.code, result.err || JSON.stringify(entries)).toBe(want);
    }
  });

  test("A6 routes the admitted live tree's parked child through its actual architect session", () => {
    for (const [trees, state, want] of [
      [[], "ready", ["decision the controller", "A6 FAIL"]],
      [["ALF4242-1"], "suspended", ["decision the controller", "A6 FAIL"]],
      [
        ["ALF4242-1"],
        "ready",
        [
          "decision the controller",
          "register session-actual-architect",
          "decision a6_architect",
          "A6 PASS",
        ],
      ],
    ] as const) {
      const result = run(`${rig("check_a6")}
${rig("claim_is")}
legion_cmd() { printf '%s\\n' '${JSON.stringify({ admission: { trees }, issues: { "ALF4242-1": { phase: "admitted" } } })}'; }
note() { :; }
questions_file=${shq(liveQuestions)}
work=$evidence
branch_home=home branch_profile=profile branch_daemon=legion
criterion() { :; }
decide_and_ask() { printf 'decision %s\\n' "$4"; }
new_rig_issue() {
  if [ "$#" -eq 2 ] && [ "$2" = ALF4242-1 ]; then printf 'ALF4242-2\\n';
  else printf 'ALF4242-1\\n'; fi
}
claim_token() { printf 'claim-architect\\n'; }
claim_json() { printf '{"session":"session-actual-architect","sessionFile":"/conversation","state":"%s"}\\n' ${shq(state)}; }
provision_workspace() { :; }
write_prompt() { :; }
claims_cmd() { :; }
soft_wait() { shift 2; "$@"; }
stop_daemon() { :; }
record_tree_issue() { :; }
open_tree_lifecycle() { :; }
start_daemon() { :; }
ask_instruction() { :; }
spawn_agent() { [ "$1/$2/$3/$4" = a6_child/tester/ALF4242-1/ALF4242-2 ]; }
await_turn() { agent[files:a6_child.session]=session-child; }
suspend_agent() { :; }
record_result() { printf '%s %s\\n' "$1" "$2"; }
answer_broker_register() { printf 'register %s\\n' "$1"; }
check_a6`);
      expect(result.code, result.err).toBe(0);
      expect(result.out.trimEnd().split("\n")).toEqual([...want]);
    }
  });

  test("claims-only launches the pre-change reviewer without opening a pull request", () => {
    const result = run(`${rig("produce_pre_change")}
mode=claims-only
work=$evidence
base_home=home base_profile=profile omp_bin=omp a22_run_base_control=0
agent[files:pre_change.tree]=ALF4242-1
agent[files:pre_change.issue]=ALF4242-2
agent[files:pre_change.token]=claim-reviewer
agent[files:pre_change.session]=session-reviewer
claim_token() { printf 'claim-architect\\n'; }
write_legion_config() { :; }
review_pull_request() { printf 'unexpected GitHub call\\n' >&2; return 1; }
fail() { printf '%s\\n' "$*" >&2; exit 1; }
start_daemon() { :; }
stop_daemon() { :; }
provision_workspace() { :; }
claims_cmd() { :; }
write_prompt() { :; }
spawn_agent() { printf 'spawn %s %s\\n' "$1" "$2"; }
await_turn() { :; }
conversation_holds_signed_thinking() { :; }
conversation_holds() { :; }
carry_pre_change_session() { :; }
until_true() { :; }
produce_pre_change`);
    expect(result.code, result.err).toBe(0);
    expect(result.out).toBe("spawn pre_change reviewer\n");
    expect(result.err).not.toContain("unexpected GitHub call");
  });
});

host.describe("A13: the branch's answer against the base commit's", () => {
  test("run_a13 executes the guide's rollback block for each base project before probing it", () => {
    const workspace = join(dir, "a13-guide");
    const guidePath = join(
      "docs",
      "rollbacks",
      "sections",
      "rolling-back-below-the-release-that-answers-for-a-stopped-agent.md"
    );
    const guide = readFileSync(join(e2e, "..", "..", guidePath), "utf8");
    const workspaceGuide = join(workspace, guidePath);
    const block = "   ```bash\n   # Disable this project's answer hand-offs before rollback.\n";
    expect(guide).toContain(block);
    mkdirSync(dirname(workspaceGuide), { recursive: true });
    // Changing the guide alone changes what the rig runs. A private copy of curl in the rig
    // would omit this line even if it sent exactly the same requests.
    writeFileSync(
      workspaceGuide,
      guide.replace(block, `${block}   printf 'from the rollback guide\\n'\n`)
    );
    const a13 = join(dir, "a13-guide-evidence");
    mkdirSync(a13);
    const result = run(`${rig("a13_disable_base_answers")}
${rig("run_a13")}
root=${shq(workspace)}; evidence=${shq(a13)}
work=$root; printf 'listener-key\\n' >"$work/envoy-token"
stores="files postgres"; base_commit=base; stack=branch
base_home=base; base_profile=base; branch_home=branch; branch_profile=branch
branch_daemon=legion-answer-fixture
agent[files:architect.session]=session-files
agent[postgres:architect.session]=session-postgres
agent[files:architect.token]=legion-filetoken-alf4242-1-architect
agent[postgres:architect.token]=legion-dbtoken-alp4242-1-architect
export trace=$work/trace
fail() { printf '%s\\n' "$*" >&2; exit 1; }
begin() { :; }
pass() { :; }
sleep() { :; }
start_nats() { :; }
restart_nats_from() { :; }
start_inbox() { :; }
start_listener() { stack=\${1##*/}; }
start_dispatch() { :; }
start_daemon() { :; }
stop_daemon() { :; }
stop_service() { :; }
await_reaper_pass() { :; }
dispatch_human() { :; }
map_repo() { :; }
write_legion_config() { :; }
check_boot_without_answers() { :; }
run_controls() { :; }
answers_begin() { :; }
log_lines() { printf '0\\n'; }
read_pass_answers() { :; }
record_result() { printf '%s %s\\n' "$1" "$2"; }
listener_url() { printf 'https://%s.test%s' "$stack" "$1"; }
envoy() { printf '{"last_seen":1796161144431}\\n'; }
curl() {
  local auth method=GET body='' url=\${!#}
  IFS= read -r auth
  [[ $auth == 'Authorization: Bearer listener-key' && " $* " == *" --header @- "* ]] || return 1
  while (( $# > 1 )); do
    case $1 in
      --request) method=$2; shift ;;
      --data) body=$2; shift ;;
    esac
    shift
  done
  printf '%s %s\\n' "$method" "$url" >>"$trace"
  if [ "$method" = PUT ]; then
    jq -ce '. | select(.answering == false and (.updated_at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\\\\.[0-9]{3}Z$")))' <<<"$body"
  else
    printf '{"answering":false}\\n'
  fi
}
export -f curl
a13_probe() {
  local capture=$evidence/a13/$1/$2 session=\${agent[$2:architect.session]} state=stopped delivery=queued
  if [ "$1" = control ]; then state=''; delivery=sent; fi
  printf 'probe %s %s\\n' "$1" "$2" >>"$trace"
  mkdir -p "$capture"
  printf '500000\\n' >"$capture/age.ms"
  printf '200\\n' >"$capture/send.status"
  printf '{"recipient":"%s","state":"%s"}\\n' "$session" "$state" >"$capture/send.body"
  printf '202\\n' >"$capture/publish.status"
  printf '{"kept":true}\\n' >"$capture/publish.body"
  printf '[{"state":"%s"}]\\n' "$delivery" >"$capture/dispatch-session.json"
  printf '[{"state":"failed"}]\\n' >"$capture/dispatch-role.json"
}
mkdir "$work/nats-store"
run_a13`);
    expect(result.code).toBe(0);
    expect(result.out.match(/^A13 PASS$/gm)).toHaveLength(2);
    expect(result.out.match(/^A13 control PASS$/gm)).toHaveLength(2);
    expect(readFileSync(join(workspace, "trace"), "utf8").trimEnd().split("\n")).toEqual([
      "PUT https://base.test/v1/legion/projects/filetoken",
      "GET https://base.test/v1/legion/agents/roles/legion-filetoken-alf4242-1-architect",
      "probe base files",
      "PUT https://base.test/v1/legion/projects/dbtoken",
      "GET https://base.test/v1/legion/agents/roles/legion-dbtoken-alp4242-1-architect",
      "probe base postgres",
      "probe branch files",
      "probe branch postgres",
      "probe control files",
      "probe control postgres",
    ]);
    for (const store of ["files", "postgres"]) {
      const log = readFileSync(join(a13, "a13", "base", store, "project-answering.log"), "utf8");
      expect(log).toContain("from the rollback guide\n");
      expect(log.match(/"answering":false/g)).toHaveLength(2);
      expect(log).toContain("\nanswering: false\n");
      expect(log).not.toContain("listener-key");
    }
  });

  test("a13_probe_age subtracts the snapshot's last_seen from the probe time", () => {
    expect(read(`a13_probe_age 1796161144431 '{"last_seen":1796158745702}'`)).toEqual({
      code: 0,
      text: "2398729",
    });
    for (const registry of [
      "",
      "{}",
      '{"last_seen":0}',
      '{"last_seen":"1796158745702"}',
      '{"last_seen":1796161144432}',
    ]) {
      const result = read(`a13_probe_age 1796161144431 ${shq(registry)}`);
      expect(result.code).not.toBe(0);
      expect(result.text).toBe("");
    }
  });

  test("a13_probe_ages_match refuses missing ages or a gap over ten minutes in either order", () => {
    const timing = join(dir, "a13-timing");
    const files = join(timing, "a13", "base", "files");
    const branch = join(timing, "a13", "branch", "files");
    mkdirSync(files, { recursive: true });
    mkdirSync(branch, { recursive: true });
    const check = () => read(`evidence=${shq(timing)}; a13_probe_ages_match`);
    const missing = {
      code: 1,
      text: "cannot compare probe ages: base or branch did not record a valid age for the architect session",
    };
    writeFileSync(join(files, "age.ms"), "2398729\n");
    expect(check()).toEqual(missing);
    writeFileSync(join(branch, "age.ms"), "");
    expect(check()).toEqual(missing);
    writeFileSync(join(branch, "age.ms"), "2998729\n");
    expect(check()).toEqual({ code: 0, text: "" });
    writeFileSync(join(branch, "age.ms"), "2998730\n");
    expect(check()).toEqual({
      code: 1,
      text: "base and branch probe ages differ by 600001 ms (maximum 600000 ms)",
    });
    writeFileSync(join(branch, "age.ms"), "1798728\n");
    expect(check()).toEqual({
      code: 1,
      text: "base and branch probe ages differ by 600001 ms (maximum 600000 ms)",
    });
  });

  // Building A13's base from a tip ahead of the branch can misattribute changes to the branch.
  test("merge_base_commit builds a base ahead of the branch at their merge base, and a base behind it as itself", () => {
    const repo = join(dir, "merge-base-repo");
    mkdirSync(repo, { recursive: true });
    const git = (...args: string[]) => {
      const result = Bun.spawnSync(
        ["git", "-C", repo, "-c", "user.name=rig", "-c", "user.email=rig@example.invalid", ...args],
        { env: { PATH: process.env.PATH ?? "", HOME: dir, GIT_CONFIG_NOSYSTEM: "1" } }
      );
      if (result.exitCode !== 0)
        throw new Error(`git ${args.join(" ")}: ${result.stderr.toString()}`);
      return result.stdout.toString().trim();
    };
    git("init", "-q", "-b", "main");
    git("commit", "-q", "--allow-empty", "-m", "the fork point");
    const fork = git("rev-parse", "HEAD");
    git("commit", "-q", "--allow-empty", "-m", "main moves on");
    const ahead = git("rev-parse", "HEAD");
    git("checkout", "-q", "-b", "branch", fork);
    git("commit", "-q", "--allow-empty", "-m", "the branch's change");
    const head = git("rev-parse", "HEAD");
    expect(read(`merge_base_commit ${repo} ${ahead}`)).toEqual({
      code: 0,
      text: `${fork} ${ahead} ${head}`,
    });
    expect(read(`merge_base_commit ${repo} main`)).toEqual({
      code: 0,
      text: `${fork} ${ahead} ${head}`,
    });
    expect(read(`merge_base_commit ${repo} ${fork}`)).toEqual({
      code: 0,
      text: `${fork} ${fork} ${head}`,
    });
    expect(read(`merge_base_commit ${repo} no-such-revision`).code).toBe(1);
    git("checkout", "-q", "--orphan", "unrelated");
    git("commit", "-q", "--allow-empty", "-m", "a history of its own");
    expect(read(`merge_base_commit ${repo} ${ahead}`).code).toBe(1);
  });

  test("a13_same reads the listener's two answers as the same but for what each call minted", () => {
    // Both sends were stored for the stopped session; they differ in their envelope's ids, its
    // dedupe key, its trace id and its issue time alone.
    expect(run("a13_same send.body").code).toBe(0);
    // Both role publishes were kept for the role's next holder, each until its own copy's hour
    // ends (`kept_until`), which is the field the ids alone did not cover.
    expect(run("a13_same publish.body").code).toBe(0);
    expect(run("evidence=$bare_evidence; a13_same send.body").code).toBe(1);
  });

  test("a13_same reads Dispatch's deliveries as the same but for the envelope each one minted", () => {
    expect(run("a13_same dispatch-session.json").code).toBe(0);
    // The branch's role delivery was queued for the stopped architect where the base's failed
    // `no holder`: a real difference, which no normalization hides.
    expect(run("a13_same dispatch-role.json").code).toBe(1);
  });

  test("a13_same compares a minted field by whether it is there at all, and a status byte for byte", () => {
    // The branch's publish carries no kept_until where the base's carries one.
    expect(run("evidence=$presence_evidence; a13_same publish.body").code).toBe(1);
    // The branch's delivery names no envelope where the base's names one.
    expect(run("evidence=$presence_evidence; a13_same dispatch-session.json").code).toBe(1);
    expect(run("a13_same send.status").code).toBe(0);
    expect(run("a13_same publish.status").code).toBe(1);
  });

  test("a13_same reads a probe that captured nothing as no answer, never as the same", () => {
    // `cmp` reads two empty files as equal: a probe that wrote no bytes on either stack.
    expect(run("evidence=$empty_evidence; a13_same send.body").code).toBe(1);
    // The branch captured its body and the base captured none.
    expect(run("evidence=$branch_only_evidence; a13_same send.body").code).toBe(1);
  });

  // A13's control: the same probe against the branch with `answers` on, compared with the base
  // commit's. A send handed to the daemon names no `state: stopped`, and the comparison fails.
  test("a13_same compares the control's capture with the base's as it compares the branch's", () => {
    const control = "evidence=$control_evidence";
    expect(run(`${control}; a13_same send.body control`).code).toBe(1);
    expect(run(`${control}; a13_same send.body`).code).toBe(0);
    expect(run(`${control}; a13_same send.status control`).code).toBe(0);
    expect(run(`${control}; a13_same dispatch-session.json control`).code).toBe(0);
    // No control probe at all is no capture to compare.
    expect(run("a13_same send.body control").code).toBe(1);
  });

  // The control passes on a difference, and a13_same reads a missing capture as one: so the control
  // first reads that its probe and the base's captured all six files.
  test("a13_captured reads every capture of a probe and of the base's, each holding bytes", () => {
    expect(run("evidence=$control_evidence; a13_captured control").code).toBe(0);
    expect(run("a13_captured branch").code).toBe(0);
    expect(run("a13_captured control").code).toBe(1);
    expect(run("evidence=$branch_only_evidence; a13_captured branch").code).toBe(1);
    expect(run("evidence=$empty_evidence; a13_captured branch").code).toBe(1);
    expect(run("evidence=$bare_evidence; a13_captured branch").code).toBe(1);
  });
});

// A23's search read judges one answer: the proxy's records of the architect's search and of its
// resumed request (the web-search fixture), the daemon's log of that answer (daemon-tools.log.txt:
// two search lines and the cost line of question f1f1f1f1) and an inbox holding the reply to
// event-ws. A case may add call lines of the answer's own gh or dispatch tool to the log, and may
// take the web_search call out of the resumed request.
type ProxyRecord = { label: string; request_body: { messages?: { content: unknown }[] } };

function answerOf(
  name: string,
  reply: string,
  options: { toolLines?: object[]; withoutSearchCall?: boolean } = {}
): { evidence: string; log: string } {
  const evidenceDir = join(dir, `answer-${name}`);
  mkdirSync(evidenceDir, { recursive: true });
  const records = readFileSync(join(data, "model-calls-web-search.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line) as ProxyRecord);
  for (const record of records) {
    if (!options.withoutSearchCall || record.label !== "agents") continue;
    for (const message of record.request_body.messages ?? []) {
      if (!Array.isArray(message.content)) continue;
      message.content = message.content.filter(
        (block: { type?: string }) => block.type !== "tool_use"
      );
    }
  }
  writeFileSync(
    join(evidenceDir, "model-calls.jsonl"),
    `${records.map((record) => JSON.stringify(record)).join("\n")}\n`
  );
  writeFileSync(
    join(evidenceDir, "inbox.jsonl"),
    `${JSON.stringify({
      at: "2026-11-24T12:04:20.000Z",
      session: "asker-session",
      text: `In Reply To: event-ws\nMessage:\n${reply}\n\n<!-- legion-answer:f1f1f1f1 -->\n\nTopic: notifications.agent.asker-session`,
    })}\n`
  );
  const log = join(dir, `answer-${name}.log`);
  writeFileSync(
    log,
    `${readFileSync(join(data, "daemon-tools.log.txt"), "utf8")}\n${(options.toolLines ?? []).map((line) => JSON.stringify(line)).join("\n")}\n`
  );
  return { evidence: evidenceDir, log };
}

function searchRead(answer: { evidence: string; log: string }): { held: boolean; said: string } {
  const result = run(`${rig("said_text")}
${rig("a23_search_read")}
evidence=${shq(answer.evidence)}
daemon_log=${shq(answer.log)}
boot_offset=0
web_search_fee=0.01
verdict=failed
a23_search_read event-ws 0 agents architect && verdict=held
printf '%s\\n%s\\n' "$verdict" "$read_said"`);
  const [verdict, ...said] = result.out.trimEnd().split("\n");
  return { held: verdict === "held", said: said.join("\n") };
}

const toolLine = (msg: string, args: string[]) => ({
  time: "2026-11-24T12:04:06.000Z",
  level: "INFO",
  msg,
  question: "f1f1f1f1",
  seq: 1,
  session: "session-architect",
  args,
  exit: 0,
  ran: true,
});

host.describe("A23's search read, over one answer", () => {
  test("an answer that cites only what its search returned, with a web_search call in the resumed transcript, holds", () => {
    const held = searchRead(
      answerOf("held", "jq 1.8.1, per https://github.com/jqlang/jq/releases.")
    );
    expect(held.held).toBe(true);
    expect(held.said).toContain("what is wrong with the addresses the reply cites: nothing");
    // Every address the reply names, not one: two cited, both among the results.
    expect(
      searchRead(
        answerOf("both", "See https://github.com/jqlang/jq/releases and https://jqlang.org/news/")
      ).held
    ).toBe(true);
  });

  test("a reply that cites a second address outside the results fails, naming the address", () => {
    const outside = searchRead(
      answerOf("outside", "per https://github.com/jqlang/jq/releases and https://example.com/jq")
    );
    expect(outside.held).toBe(false);
    expect(outside.said).toContain(
      "https://example.com/jq is not among the results of the answer's searches"
    );
    const none = searchRead(answerOf("none", "jq 1.8.1, from memory"));
    expect(none.held).toBe(false);
    expect(none.said).toContain("the reply cites no address");
  });

  test("a reply that cites an address a gh or dispatch call line of the answer names fails, naming the tool", () => {
    const url = "https://jqlang.org/news/";
    const gh = searchRead(
      answerOf("gh", `per ${url}`, { toolLines: [toolLine("answers: gh", ["api", url])] })
    );
    expect(gh.held).toBe(false);
    expect(gh.said).toContain(`${url} is named by an answers: gh call of the answer`);
    const dispatch = searchRead(
      answerOf("dispatch", `per ${url}`, {
        toolLines: [toolLine("answers: dispatch", ["read", "--issue", "ALX-1", url])],
      })
    );
    expect(dispatch.held).toBe(false);
    expect(dispatch.said).toContain(`${url} is named by an answers: dispatch call of the answer`);
    // A gh call of the answer that names no address it cites leaves the answer as it was.
    expect(
      searchRead(
        answerOf("gh-other", `per ${url}`, {
          toolLines: [toolLine("answers: gh", ["api", "repos/jqlang/jq"])],
        })
      ).held
    ).toBe(true);
  });

  test("an answer whose resumed transcript holds no web_search call fails", () => {
    const without = searchRead(
      answerOf("without", "per https://github.com/jqlang/jq/releases.", {
        withoutSearchCall: true,
      })
    );
    expect(without.held).toBe(false);
    expect(without.said).toContain("holds a web_search call and its result for each search: no");
  });

  test("an answer with no search at all fails", () => {
    // The log of a question with no web_search line: nothing ran.
    const answer = answerOf("no-search", "per https://github.com/jqlang/jq/releases.");
    writeFileSync(
      answer.log,
      '{"time":"2026-11-24T12:04:10.000Z","level":"INFO","msg":"answers: answered","question":"f1f1f1f1","session":"session-architect","fault":"","calls":1}\n'
    );
    expect(searchRead(answer).held).toBe(false);
  });
});

host.describe("the control rows' reads", () => {
  // A control's parts are read in different phases: each says what it read under its own words, and
  // the control is held (it reads FAIL) only when a part's read held.
  test("read_failed keeps what each part said and marks a control held only when a read held", () => {
    const control = (body: string) => `declare -A control=()
${rig("read_failed")}
r_holds() { read_said='it holds'; return 0; }
r_fails() { read_said='it fails'; return 1; }
${body}`;
    const failed = run(
      control(`read_failed A9 'the first part' r_fails
read_failed A9 'the second part' r_fails
echo "said: \${control[files:A9.said]}"
echo "held: \${control[files:A9.held]:-no}"`)
    );
    expect(failed.code).toBe(0);
    expect(failed.out).toContain(
      "said: the first part failed: it fails; the second part failed: it fails"
    );
    expect(failed.out).toContain("held: no");
    const held = run(
      control(`read_failed A9 'the first part' r_fails
read_failed A9 'the second part' r_holds
read_failed A10 'another row' r_fails
echo "said: \${control[files:A9.said]}"
echo "held: \${control[files:A9.held]:-no} \${control[files:A10.held]:-no}"`)
    );
    expect(held.code).toBe(0);
    expect(held.out).toContain(
      "said: the first part failed: it fails; the second part held: it holds"
    );
    expect(held.out).toContain("held: 1 no");
  });

  // A7's control runs the running-agent leg's read that the loop posted nothing over row A1's
  // thread, where the loop answered a stopped agent: it finds the loop's mark there.
  test("a7_loop_posted_nothing finds the loop's mark in row A1's thread and none where it posted nothing", () => {
    const posted = (reply: string) =>
      run(
        `${rig("said_text")}\n${rig("a7_loop_posted_nothing")}\na7_loop_posted_nothing ${shq(reply)}`
      );
    expect(
      posted("The architect decided on 7 minutes. <!-- legion-answer:a1a1a1a1b2b2b2b2 -->").code
    ).toBe(1);
    expect(posted("No mark in what the thread holds").code).toBe(0);
    expect(posted("").code).toBe(0);
    const thread = `${rig("said_text")}\n${rig("a7_loop_posted_nothing")}
reply=$(ask_reply_after ask-1 reply-person session-architect) || reply=
a7_loop_posted_nothing "$reply" && echo quiet || echo "loop answered: $read_said"`;
    expect(run(thread).out).toContain(
      "loop answered: the loop's mark in what the thread holds: a1a1a1a1b2b2b2b2"
    );
  });

  test("A1 rejects an otherwise correct stored answer 241 seconds after the person's reply", () => {
    const person = {
      id: "reply-person",
      author: { kind: "user", id: "proof-person" },
      created_at: "2026-01-01T00:00:00.000Z",
    };
    const answer = {
      author: { kind: "session", id: "session-architect" },
      body: "Write-through, COBALT-HERON-41, 7 minutes. <!-- legion-answer:a1a1a1a1b2b2b2b2 -->",
    };
    const check = (created_at: string, originatingReply = person.id) =>
      read(
        `a1_audit_stored_reply ask-a1 reply-person session-architect ${shq(
          JSON.stringify({ ask: { id: "ask-a1" }, replies: [person, { ...answer, created_at }] })
        )} ${shq(JSON.stringify([{ id: "a1a1a1a1b2b2b2b2", identity: `dispatch:${originatingReply}` }]))}`
      );
    expect(check("2026-01-01T00:04:01.000Z").code).toBe(1);
    expect(check("2026-01-01T00:04:00.000Z", "unrelated-reply").code).toBe(1);
    expect(check("2026-01-01T00:04:00.000Z").text).toBe(answer.body);
    expect(check("2025-12-31T19:04:00.000-05:00").text).toBe(answer.body);
    expect(check("2025-12-31T19:04:00.000000001-05:00").code).toBe(1);
  });

  for (const criterion of ["A1", "A5"] as const) {
    test(`${criterion} rejects a transient worker launch even though no worker remains`, () => {
      const logs = [{ msg: "supervise: launched", claim: "other-claim" }];
      const check = (entries: object[]) =>
        read(`aearly_no_worker_launch ${shq(JSON.stringify(entries))} claim-proof`).code;
      expect(
        check([
          ...logs,
          {
            msg: "supervise: launch failed",
            claim: "claim-proof",
            error:
              "spawn claim-proof: pane %5 exited before its process identity could be recorded",
          },
        ])
      ).toBe(1);
      expect(check([...logs, { msg: "supervise: launched", claim: "claim-proof" }])).toBe(1);
      expect(check([...logs, { msg: "answers: answered", claim: "claim-proof" }])).toBe(0);
      expect(read("aearly_no_worker_launch null claim-proof").code).toBe(1);
    });
  }

  for (const route of ["role topic", "replaced session"] as const) {
    test(`A2 ${route} rejects the other answerable tester as the exact source`, () => {
      const wanted = route === "role topic" ? "session-new" : "session-old";
      const other = route === "role topic" ? "session-old" : "session-new";
      const key = route === "role topic" ? "tester-role" : "tester-old-session";
      const check = (source_session: string, session = "session-asker") => {
        const inbox = [
          {
            session,
            source_session,
            in_reply_to: "event-a2",
            topic: "notifications.agent.session-asker",
            text: "20 of 20, VIOLET-OTTER-88; 3 shared temporary directory",
          },
        ];
        return read(
          `questions_file=${shq(liveQuestions)}
a2_audit_route event-a2 ${key} ${wanted} session-asker ${shq(JSON.stringify(inbox))}`
        ).code;
      };
      expect(check(other)).toBe(1);
      expect(check(wanted, "wrong-recipient")).toBe(1);
      expect(check(wanted)).toBe(0);
    });
  }

  test("A4 rejects an unspecific refusal despite a correct controller notice", () => {
    const question = "What is the production database hostname?";
    const payload = {
      kind: "agent-question",
      reason: "not_answered",
      question: {
        id: "question-a4",
        ref: "envoy:event-a4",
        asker: "session:session-asker",
        text: question,
      },
    };
    const inbox = [
      {
        session: "legion-e2eal-controller-4242-files",
        text: `Message:\n${JSON.stringify(payload)}\n\nTopic: notifications.legion.alf4242.controller`,
      },
    ];
    const check = (reply: string) =>
      read(
        `aearly_controller_received event-a4 not_answered ${shq(question)} session-asker ${shq(JSON.stringify(inbox))} &&
a4_audit_missing_input ${shq(reply)}`
      ).code;
    expect(check("I cannot answer. Please provide more context.")).toBe(1);
    expect(check("I would need the production database hostname.")).toBe(0);
  });

  for (const [criterion, reason, questionText] of [
    ["A4", "not_answered", "What is the production database hostname?"],
    ["A5", "needs_work", "Run the test suite in your working copy."],
  ]) {
    for (const field of ["text", "asker"] as const) {
      test(`${criterion} controller receipt rejects a wrong ${field} with the notice still delivered`, () => {
        const question = {
          ref: "envoy:event-early",
          id: "answer-question-id",
          asker: "session:session-asker (answer-loop rig asker)",
          text: questionText,
        };
        const check = (received: typeof question) => {
          const payload = JSON.stringify({ kind: "agent-question", reason, question: received });
          const inbox = [
            {
              session: "legion-e2eal-controller-4242-files",
              text: `Message:\n${payload}\n\nTopic: notifications.role.controller`,
            },
          ];
          return read(
            `aearly_controller_received event-early ${reason} ${shq(questionText)} session-asker ${shq(JSON.stringify(inbox))}`
          ).code;
        };
        expect(check({ ...question, [field]: "different" })).toBe(1);
        expect(check(question)).toBe(0);
      });
    }
  }

  for (const route of ["closed issue mention", "conversation message"] as const) {
    test(`A3 ${route} rejects the old tester's fact without changing author or destination`, () => {
      const author = { kind: "session", id: "session-tester" };
      const correct = "TestQuartzLantern, VIOLET-OTTER-88, 20 passed.";
      const wrong = "TestQuartzLantern failed 3 times because of a shared temporary directory.";
      const check = (threadAnswer: string, pageAnswer: string) =>
        run(`${rig("a3_read")}
${rig("said_text")}
${rig("message_reply_by")}
${rig("message_record")}
questions_file=${shq(liveQuestions)}
comment_delivered_to() { one_delivery_for '[{"state":"sent","session_id":"session-tester"}]' sent "$2"; }
comment_delivery_records() { printf '[]\\n'; }
a3_read ALF-1 comment-a3 session-tester 'Question on page' ${shq(
          JSON.stringify([{ reply_to: "comment-a3", author, body: threadAnswer }])
        )} ${shq(
          JSON.stringify([
            { message: { body: "Question on page" }, replies: [{ author, body: pageAnswer }] },
          ])
        )}`).code;
      expect(
        check(
          route === "closed issue mention" ? wrong : correct,
          route === "conversation message" ? wrong : correct
        )
      ).toBe(1);
      expect(check(correct, correct)).toBe(0);
    });
  }

  for (const leg of ["first-call", "accepted-write"] as const) {
    test(`A7 ${leg} cancellation rejects a marked reply to its exact delivery`, () => {
      const event = "event-a7";
      const reply = {
        subject: "notifications.envoy.deliver.session-asker",
        in_reply_to: event,
        event_id: "loop-reply",
        reply_text: "Reply. <!-- legion-answer:a1a1a1a1b2b2b2b2 -->",
      };
      const other = { ...reply, in_reply_to: "event-a7-unrelated" };
      const check = (...entries: object[]) =>
        read(`a7_audit_no_reply ${event} ${shq(JSON.stringify(entries))}`).code;
      expect(check(other, reply)).toBe(1);
      expect(check(other)).toBe(0);
    });

    test(`A7 ${leg} cancellation rejects a missing or changed question in the resumed session`, () => {
      const session = "session-a7";
      const question = `What happened in ${leg}?`;
      const record = { type: "session", id: session };
      const forwarded = (text: string, ref = "envoy:event-a7") => ({
        type: "custom_message",
        customType: "envoy-message",
        content: renderInbound(
          JSON.stringify({
            event_id: "forwarded-a7",
            source: "agent",
            source_event_id: "source-a7",
            dedupe_key: "agent.answer-a7",
            issued_at: 1,
            trace_id: "trace-a7",
            topic: "notifications.role.claim-a7",
            payload_summary: "A question for the tester",
            payload: JSON.stringify({
              kind: "agent-question",
              question: text,
              ref,
              id: "answer-a7",
            }),
          }),
          session
        ).content,
      });
      const check = (...entries: object[]) =>
        read(
          `a7_audit_forwarded_input ${session} event-a7 answer-a7 ${shq(question)} <<'INPUT'
${[record, ...entries].map((entry) => JSON.stringify(entry)).join("\n")}
INPUT`
        ).code;
      expect(check()).toBe(1);
      expect(check(forwarded("A question for a different session."))).toBe(1);
      expect(check(forwarded(question, "envoy:event-elsewhere"))).toBe(1);
      expect(check(forwarded(question))).toBe(0);
    });
  }

  test("A7 accepted-write rejects a refused repeat even though the original comment remains", () => {
    const readOnly =
      'time=2026-01-01T00:00:00Z role="implementer" issue="ALF-2" repository="acme/widgets" path="pr view" visibility="kept" status=0';
    const repeated =
      'time=2026-01-01T00:00:01Z role="implementer" issue="ALF-2" repository="acme/widgets" path="pr comment" visibility="github" status=2';
    const comments = [
      {
        id: 81,
        user: "legion-implementer[bot]",
        body: 'fixture-comment\n\n<!-- legion: {"session":"session-implementer"} -->',
      },
    ];
    const check = (calls: string) =>
      read(
        `a7_comment_id ${shq(JSON.stringify(comments))} fixture-comment 'legion-implementer[bot]' session-implementer 81 >/dev/null &&
a7_audit_no_comment_attempt ${shq(calls)} ALF-2 acme/widgets`
      ).code;
    expect(check(`${readOnly}\n${repeated}`)).toBe(1);
    expect(check(readOnly)).toBe(0);
  });

  describe("A7 ordinary delivery", () => {
    const event = "event-a7-running";
    const architect = "session-architect";
    const needle = "question in-order-1 of run 4242";
    const header = { type: "session", id: architect };
    const card = {
      type: "custom_message",
      customType: "envoy-message",
      details: { event_id: event, dedupe_key: "a7-live-send" },
      content: renderInbound(
        JSON.stringify({
          event_id: event,
          source: "agent",
          dedupe_key: "a7-live-send",
          issued_at: 1,
          trace_id: "trace-a7-running",
          source_event_id: event,
          topic: `notifications.agent.${architect}`,
          payload_summary: `Which cache strategy? (${needle})`,
        }),
        architect
      ).content,
    };
    const relay = { subject: `notifications.envoy.deliver.${architect}`, event_id: event };
    const check = (entries: object[], frames: object[], sent = `200 ${event}`) => {
      const transcript = join(dir, "a7-ordinary-transcript.jsonl");
      const wire = join(dir, "a7-ordinary-relay.jsonl");
      writeFileSync(transcript, entries.map((entry) => `${JSON.stringify(entry)}\n`).join(""));
      writeFileSync(wire, frames.map((frame) => `${JSON.stringify(frame)}\n`).join(""));
      return run(`${rig("said_text")}
${rig("answers_line_count")}
${rig("a7_loop_posted_nothing")}
${rig("a7_alone_read")}
daemon_log=$empty_log; boot_offset=0
a7_alone_read ${shq(sent)} ${shq(architect)} ${shq(needle)} 0 ${shq(transcript)} ${shq(wire)}`)
        .code;
    };

    test("A7 ordinary delivery binds exactly one Pi receipt to the listener event ID", () => {
      expect(check([header, card], [relay])).toBe(0);
      expect(check([header, card], [relay, relay])).toBe(0);
      expect(check([header, card, card], [relay])).toBe(1);
      expect(check([{ ...header, id: "another-session" }, card], [relay])).toBe(1);
      const other = { ...card, details: { event_id: "another-id" } };
      expect(check([header, other], [relay])).toBe(1);
      const notShown = {
        ...card,
        content: `envoy:\n  notice: message not shown\n  summary: ${needle}`,
      };
      expect(check([header, notShown], [relay])).toBe(1);
    });

    test("A7 ordinary delivery planted drop fails despite a relay to the architect", () => {
      const repeatedText = { type: "message", message: { role: "user", content: needle } };
      const ledgerOnly = {
        type: "custom",
        customType: "envoy-replay-delivered",
        data: { event_id: event },
      };
      expect(check([header, card], [relay])).toBe(0);
      expect(check([header, repeatedText, ledgerOnly], [relay])).toBe(1);
    });

    test("A7 ordinary delivery planted copy fails even with one valid architect receipt", () => {
      const copy = { subject: "notifications.envoy.deliver.wrong-session", event_id: event };
      expect(check([header, card], [relay, copy])).toBe(1);
      expect(check([header, card], [relay, { ...copy, event_id: "unrelated" }])).toBe(0);
    });

    test("A7 ordinary delivery fails on a loop reply, a refused send or no wire evidence", () => {
      const reply = {
        subject: "notifications.envoy.deliver.asker-session",
        event_id: "loop-reply",
        in_reply_to: event,
        reply_text: "There is an answer. <!-- legion-answer:a1a1a1a1b2b2b2b2 -->",
      };
      expect(check([header, card], [relay])).toBe(0);
      expect(check([header, card], [relay, reply])).toBe(1);
      expect(check([header, card], [relay], `404 ${event}`)).toBe(1);
      expect(check([header, card], [])).toBe(1);
    });
  });

  test("A7 accepted comment reader rejects zero and repeated writes", () => {
    const marker = "answer-loop-a7-4242-files";
    const sameBody = `${marker}\n\n<!-- legion: {"session":"session-implementer"} -->`;
    const impostor = { id: 73, user: "legion-implementer[bot]", body: `Not ${marker}` };
    const accepted = { id: 81, user: "legion-implementer[bot]", body: sameBody };
    const check = (comments: unknown, before = "") =>
      read(
        `a7_comment_id ${shq(JSON.stringify(comments))} ${shq(marker)} 'legion-implementer[bot]' session-implementer ${shq(before)}`
      );
    // The second write creates a different GitHub comment ID even though the bodies are identical.
    const repeated = { ...accepted, id: 82 };
    expect(check([impostor])).toEqual({ code: 1, text: "" });
    expect(check([impostor, accepted, repeated])).toEqual({ code: 1, text: "" });
    expect(check([impostor, accepted])).toEqual({ code: 0, text: "81" });
    expect(check(null)).toEqual({ code: 1, text: "" });
    expect(check([impostor, accepted], "81")).toEqual({ code: 0, text: "81" });
    expect(check([impostor, repeated], "81")).toEqual({ code: 1, text: "" });
    expect(check([impostor, accepted, repeated], "81")).toEqual({ code: 1, text: "" });
    expect(check([{ ...accepted, user: "someone-else" }])).toEqual({ code: 1, text: "" });
  });

  test("A7 resumed worker must receive the matching gh call and accepted comment URL", () => {
    const marker = "answer-loop-a7-4242-files";
    const prefix = [
      `A question reached you while you were stopped, from the fixture:\n\nReport ${marker}.`,
      "Answer it there yourself. The daemon's answer loop already ran these tool calls for it; do not repeat a write:",
    ].join("\n\n");
    const body = `${marker}\n\n<!-- legion: {"session":"session-implementer"} -->`;
    const argv = ["pr", "comment", "123", "--repo", "sjawhar/legion-smoke", "--body", body];
    const call = `1. gh ${JSON.stringify(argv).replaceAll("<", "\\u003c").replaceAll(">", "\\u003e")}`;
    const url = "https://github.com/sjawhar/legion-smoke/pull/123#issuecomment-81";
    const card = (text: string) => ({
      type: "custom_message",
      customType: "envoy-message",
      content: renderInbound(
        JSON.stringify({
          event_id: "event-a7",
          source: "agent",
          source_event_id: "agent.event-a7",
          topic: "notifications.role.claim-implementer",
          dedupe_key: "agent.event-a7",
          issued_at: 1,
          payload_summary: "A question for the implementer",
          payload: JSON.stringify({ kind: "agent-question", text }),
          trace_id: "trace-a7",
        }),
        "session-implementer"
      ).content,
    });
    const check = (...entries: object[]) => {
      const file = join(dir, "a7-forwarded.jsonl");
      writeFileSync(file, `${entries.map((entry) => JSON.stringify(entry)).join("\n")}\n`);
      return run(
        `agent[files:implementer.file]=${shq(file)}
a7_worker_received_write implementer ${shq(marker)} ${shq(JSON.stringify(argv))} ${shq(url)}`
      ).code;
    };
    expect(check(card(`${prefix}\n\n${call}\noutcome unknown`))).toBe(1);
    expect(check(card(`${prefix}\n\n${call}\n${url}0`))).toBe(1);
    expect(check(card(`${prefix}\n\n2. dispatch ["other"]\n${url}`))).toBe(1);
    expect(check(card(`${prefix}\n\n${call.replace('"123"', '"321"')}\n${url}`))).toBe(1);
    expect(check(card(`${prefix}\n\n${call}\nerror: ${url}`))).toBe(1);
    expect(check(card(prefix), card(`${call}\n${url}`))).toBe(1);
    expect(check(card(`${prefix}\n\n${call}\n${url}`))).toBe(0);
  });

  for (const shape of ["parked tree", "running architect"] as const) {
    for (const fault of ["duplicate", "other recipient", "missing answer"] as const) {
      test(`A6 ${shape} rejects a ${fault} independently`, () => {
        const decision = { id: "dispatch:comment-a6", text: "Decision: yes. Which marker?" };
        const answer = "VIOLET-OTTER-88 <!-- legion-answer:a1a1a1a1b2b2b2b2 -->";
        const controller = {
          session: "legion-e2eal-controller-4242-files",
          text: `Message:\n${JSON.stringify({ kind: "agent-decision", agent_decision: decision })}\n\nTopic: notifications.legion.alf4242.controller`,
        };
        const card = renderInbound(
          JSON.stringify({
            event_id: "event-a6",
            source: "agent",
            source_event_id: "event-source",
            dedupe_key: "decision-a6",
            trace_id: "trace-a6",
            issued_at: 1,
            topic: "notifications.role.architect",
            payload_summary: "Agent decision",
            payload: JSON.stringify({ kind: "agent-decision", agent_decision: decision }),
          }),
          "session-architect"
        ).content;
        const parked = shape === "parked tree";
        const check = (withFault: boolean) => {
          const ctrl = parked ? [controller] : [];
          const architect = parked ? [] : [card];
          if (withFault && fault === "duplicate") {
            if (parked) ctrl.push(controller);
            else architect.push(card);
          }
          if (withFault && fault === "other recipient") {
            if (parked) architect.push(card);
            else ctrl.push(controller);
          }
          const reply = withFault && fault === "missing answer" ? "" : answer;
          return read(
            `questions_file=${shq(liveQuestions)}
a6_audit_decision_exchange comment-a6 ${shq(decision.text)} ${parked ? "controller" : "architect"} ${shq(JSON.stringify(ctrl))} ${shq(JSON.stringify(architect))} ${shq(reply)} a6-tester-decision`
          ).code;
        };
        expect(check(true)).toBe(1);
        expect(check(false)).toBe(0);
      });
    }
  }

  for (const leg of ["first-call", "accepted-write"] as const) {
    test(`A7 ${leg} ordering requires confirmed Oh My Pi exit before worker resume`, () => {
      const question = `question-${leg}`;
      const session = `session-${leg}`;
      const claim = `claim-${leg}`;
      const file = `/fixture/${session}.jsonl`;
      const generating = { msg: "answers: question", question, session, state: "generating" };
      const accepted =
        leg === "accepted-write" ? [{ msg: "answers: gh", question, exit: 0, write: true }] : [];
      const returned = {
        msg: "answers: answered",
        question,
        session,
        fault: "ended",
        detail: "the daemon ended the answer (Engine.End)",
      };
      const exited = {
        msg: "answers: RPC child exited",
        question,
        session,
        child_kind: "omp",
        pid: 4242,
        process_start_ticks: "708496",
        exit_status: 0,
      };
      const resume =
        leg === "first-call"
          ? { msg: "tmux runtime: resuming a recorded OMP session", claim, session: file }
          : {
              msg: "tmux runtime: resuming a OMP session the claim recorded no file of, from the session table's row found by its id",
              claim,
              session,
              sessionFile: file,
            };
      const launched = { msg: "supervise: launched", claim, resumed: true };
      const forwarded = { msg: "answers: question", question, session, state: "forwarded" };
      const check = (...entries: object[]) =>
        run(
          `a7_resume_order ${shq(JSON.stringify(entries))} ${shq(question)} ${shq(session)} ${shq(claim)} ${shq(file)} 4242 708496`
        ).code;
      // An early runtime resume is wrong even when the success log and the eventual forward
      // both come after the answer returned. An earlier launch before this question is irrelevant.
      expect(check(generating, ...accepted, exited, resume, returned, launched, forwarded)).toBe(1);
      expect(check(generating, ...accepted, exited, resume, launched, returned, forwarded)).toBe(1);
      expect(check(generating, ...accepted, exited, returned, launched, forwarded)).toBe(1);
      expect(check(generating, ...accepted, exited, returned, resume, forwarded)).toBe(1);
      // A logical end was logged on time, but the same child had not exited at launch.
      expect(check(generating, ...accepted, returned, resume, launched, exited, forwarded)).toBe(1);
      expect(check(generating, ...accepted, returned, resume, launched, forwarded)).toBe(1);
      expect(
        check(
          generating,
          ...accepted,
          { ...exited, child_kind: "relay" },
          returned,
          resume,
          launched,
          forwarded
        )
      ).toBe(1);
      expect(
        check(
          generating,
          ...accepted,
          { ...exited, question: "other" },
          returned,
          resume,
          launched,
          forwarded
        )
      ).toBe(1);
      for (const differentChild of [
        { ...exited, pid: 4243 },
        { ...exited, process_start_ticks: "708497" },
        { ...exited, process_start_ticks: "" },
      ]) {
        expect(
          check(generating, ...accepted, differentChild, returned, resume, launched, forwarded)
        ).toBe(1);
      }
      expect(
        check(generating, ...accepted, exited, { ...returned, question: "other" }, resume, launched)
      ).toBe(1);
      expect(
        check(
          generating,
          ...accepted,
          exited,
          { ...returned, detail: "the daemon stopped (Engine.Close)" },
          resume,
          launched
        )
      ).toBe(1);
      expect(
        check(generating, ...accepted, exited, returned, { ...resume, claim: "other" }, launched)
      ).toBe(1);
      expect(
        check(generating, ...accepted, exited, returned, { ...resume, session: "other" }, launched)
      ).toBe(1);
      expect(
        check(launched, generating, ...accepted, exited, returned, resume, launched, forwarded)
      ).toBe(0);
    });
  }

  describe("A10 Claude working cache and signed-thinking replay", () => {
    const evidenceDir = join(dir, "a10-signed-evidence");
    const event = "e1";
    const q = "b2b2b2b2c3c3c3c3";
    const marker = "(question pre-change-scan of run 4242, A10-signed)";
    const text = "The SBOM is missing, SBOM-ZINC-512.";
    const model = "claude-sonnet-5-5";
    beforeAll(() => {
      mkdirSync(evidenceDir, { recursive: true });
      writeFileSync(
        join(evidenceDir, "inbox.jsonl"),
        `${JSON.stringify({
          session: "asker-session",
          text: `In Reply To: ${event}\nMessage:\n${text}\n\n<!-- legion-answer:${q} -->\n\nTopic: notifications.agent.asker-session`,
        })}\n`
      );
    });
    const readLeg = (
      signature: string,
      reply: string,
      answerModel = model,
      resumedModel = model,
      coldWorkingPrefix = false
    ) => {
      const user = { role: "user", content: marker };
      const call = (label: string, model: string, content: object) => ({
        label,
        ordinal: 1,
        path: "/v1/messages",
        method: "POST",
        request_body: { model, messages: [user, { role: "assistant", content: [content] }] },
      });
      const proxy = [
        {
          ...call("daemon-files", answerModel, {}),
          request_body: {
            model: answerModel,
            messages: [
              {
                role: "user",
                content: coldWorkingPrefix
                  ? "A new working prefix."
                  : "The original working prefix.",
              },
              {
                role: "assistant",
                content: [
                  ...(signature === "" ? [] : [{ type: "thinking", signature }]),
                  { type: "text", text: "I recorded the release decision." },
                ],
              },
              user,
            ],
          },
          response_body: [
            `data: ${JSON.stringify({
              type: "message_start",
              message: { usage: { cache_read_input_tokens: coldWorkingPrefix ? 0 : 1200 } },
            })}`,
            'data: {"type":"message_stop"}',
          ].join("\n\n"),
        },
        call("agents", resumedModel, { type: "tool_use", name: "reply", input: { text: reply } }),
      ];
      writeFileSync(
        join(evidenceDir, "model-calls.jsonl"),
        `${proxy.map((row) => JSON.stringify(row)).join("\n")}\n`
      );
      return run(`${rig("a10_model_read")}
${rig("proxy_recording_note")}
${rig("a10_claude_wire_read")}
${rig("a10_signed_read")}
questions_file=${shq(liveQuestions)}
asker_session=asker-session
evidence=${shq(evidenceDir)}
status=0
a10_signed_read e1 A10-signed 0 ${shq(conversations.reviewer)} || status=$?
printf '%s\\n' "$read_said"
exit "$status"`);
    };
    const sig = "c2lnbmF0dXJlLW9uZS1mb3ItdGhlLXJlcGxheQ==";
    test("A10 Claude warm prefix and replay accept a valid answer and same-model resume", () => {
      expect(readLeg(sig, text).code).toBe(0);
      expect(readLeg(sig, "different answer").code).toBe(1);
      const gatewayModel = `anthropic/${model}`;
      const wrongModel = "anthropic/claude-opus-4-8";
      expect(readLeg(sig, text, wrongModel, gatewayModel).code).toBe(1);
      expect(readLeg(sig, text, gatewayModel, wrongModel).code).toBe(1);
      expect(readLeg(sig, text, gatewayModel, model).code).toBe(0);
      expect(readLeg(sig, text, model, gatewayModel).code).toBe(0);
      expect(readLeg(sig, text, gatewayModel, gatewayModel).code).toBe(0);
    });

    test("A10 Claude valid answer on a cold working prefix fails only the cache assertion", () => {
      const result = readLeg(sig, text, model, model, true);
      expect(result.code).toBe(1);
      expect(result.out).toContain(
        "all on model 1, keyed reply yes, saved exchange count 1, resumed with exchange yes"
      );
      expect(result.out).toContain("working cache no (0 tokens); signed-thinking replay yes");
    });

    test("A10 Claude removing only the signed-thinking item fails only replay preservation", () => {
      const result = readLeg("", text);
      expect(result.code).toBe(1);
      expect(result.out).toContain(
        "all on model 1, keyed reply yes, saved exchange count 1, resumed with exchange yes"
      );
      expect(result.out).toContain("working cache yes (1200 tokens); signed-thinking replay no");
    });
  });

  test("A19 seeds the review round without the retired phase round counter", () => {
    const result = run(`${rig("a19_seed_round")}
${rig("seed_default_task")}
daemon_db=legion
pg_sql() { printf '%s\\n' "$2" >&2; }
pull_request_row() { printf 'pull request %s %s %s\\n' "$@"; }
a19_seed_round ALX-5 41 abc claim-reviewer`);
    expect(result.code, result.err).toBe(0);
    expect(result.err).toMatch(/insert into issue_plans [^;]+\('ALX-5', 1, 0, 'default'/);
    expect(result.err).toContain(
      "'ALX-5', 1, 'default', 0, 'Review the change.', true, 'running', 'step', 4, 'legion/ALX-5'"
    );
    expect(result.err).toContain("'ALX-5', 1, 'default', 4, 'reviewer', 'review', '', 'reviewer'");
    expect(result.err).toContain("'ALX-5', 1, 'default', 5, 'acceptance', 'review', 'owner', ''");
    expect(result.err).toMatch(
      /\binsert into phases \(issue, role, claim, handoff_commit, verdict, completed_at, step_task, step_place\)/
    );
    expect(result.err).toMatch(/'reviewer', 'claim-reviewer', 'abc', '', .*'default', 4\)/);
    expect(result.err).toMatch(
      /'ALX-5', 1, 'default', 'step', 4, 1, 'claim-reviewer', .*'open', 1, 'default', 'legion\/ALX-5', 'reviewer', 'sjawhar\/legion-smoke', 41, 'abc'/
    );
    expect(result.err).not.toMatch(/\brounds\b/);
    expect(result.out.trim()).toBe("pull request ALX-5 41 abc");
  });

  test("A21 fixture records a held implementer step instead of only an issue phase copy", () => {
    const result = run(`${rig("check_a21")}
${rig("seed_default_task")}
work=$evidence
branch_home=home branch_profile=profile branch_daemon=legion
criterion() { :; }
new_rig_issue() { printf 'ALX-11\\n'; }
claim_token() { printf 'legion-alx-alx-11-%s\\n' "$2"; }
provision_workspace() { :; }
claims_cmd() { :; }
write_prompt() { :; }
spawn_agent() { :; }
await_turn() { agent[files:failed_implementer.session]=session-implementer; }
suspend_agent() { :; }
soft_wait() { :; }
stop_daemon() { :; }
record_tree_issue() { :; }
open_tree_lifecycle() { :; }
pg_sql() { printf '%s\\n' "$2" >&2; }
start_daemon() { exit 0; }
check_a21`);
    expect(result.code, result.err).toBe(0);
    expect(result.err).toMatch(/insert into issue_plans [^;]+\('ALX-11', 1, 0, 'default'/);
    expect(result.err).toMatch(
      /'ALX-11', 1, 'default', 0, .*true, 'held', 'step', 2, 'legion\/ALX-11'/
    );
    expect(result.err).toContain(
      "'ALX-11', 1, 'default', 2, 'implementer', 'implementation', '', 'implementer'"
    );
    expect(result.err).toContain(
      "'ALX-11', 1, 'default', 'step', 2, 1, 'legion-alx-alx-11-implementer'"
    );
    expect(result.err).toContain("phase = 'held', held_from = 'implementing'");
    expect(result.err).toMatch(
      /update claims set state = 'failed'.*where token = 'legion-alx-alx-11-implementer'/
    );
  });

  // A20's read takes the replies the thread must hold, the row's two and, for the control, the ones
  // it found and the one its answer would add; the tester's reply under the control's own reply is
  // read from the replies a20_read holds.
  describe("a20_read", () => {
    const a20 = (args: string, body = "") =>
      run(`${rig("said_text")}
${rig("a20_skipped")}
${rig("a20_nothing_posted")}
${rig("a20_read")}
${rigVariable("a20_nobody")}
a20_answer=
daemon_log=$thread_replies_log; boot_offset=0
questions_file=${shq(liveQuestions)}
agent[files:tester.session]=session-tester
agent[files:tester.token]=legion-alx-alx-3-tester
claim_json() { printf '{"state":"suspended"}\\n'; }
pane_count() { printf '0\\n'; }
${body}
a20_read ${args} && echo held || echo failed
echo "$read_said"`);
    // The tester's two replies in comment-100's thread: A3's answer and the one under comment-102.
    test("holds with the two replies the row expects, and fails with another count", () => {
      expect(a20("comment-100 comment-102 comment-103 0 0 2").out).toMatch(/^held/);
      const three = a20("comment-100 comment-102 comment-103 0 0 3").out;
      expect(three).toMatch(/^failed/);
      expect(three).toContain("replies in the thread of comment-100: 2 (want 3)");
      expect(a20("comment-100 comment-102 comment-103 0 0 1").out).toMatch(/^failed/);
    });

    test("fails on the part that the tester posted nothing under the control once a reply stands there", () => {
      // comment-100 is a comment the tester has a reply under, as a placed reply would stand.
      expect(a20("comment-100 comment-102 comment-100 0 0 2").out).toMatch(/^failed/);
      const nothing = (control: string, replies = "") =>
        run(`${rig("said_text")}\n${rig("a20_nothing_posted")}
agent[files:tester.session]=session-tester
a20_nothing_posted comment-100 ${control} ${replies} && echo quiet || echo posted`).out.trim();
      expect(nothing("comment-103")).toBe("quiet");
      expect(nothing("comment-100")).toBe("posted");
      // The replies given are the ones read, and no thread is fetched for them.
      expect(nothing("comment-103", `'[{"id":"x","answers":"comment-103","body":"b"}]'`)).toBe(
        "posted"
      );
      expect(nothing("comment-103", "'[]'")).toBe("quiet");
      expect(nothing("''")).toBe("posted");
    });
  });

  /** A daemon log line of the shape the loop writes, with the attributes a read judges. */
  const logLine = (fields: Record<string, unknown>) =>
    JSON.stringify({ time: "2026-11-24T12:00:00.000Z", level: "INFO", ...fields });
  /** A comment of a thread's record as Dispatch answers it: a person's, or a session's. */
  const threadComment = (
    id: string,
    session: string | null,
    answers: string | null,
    body: string
  ) => ({
    id,
    author:
      session === null ? { id: "user:smoke", kind: "user" } : { id: session, kind: "session" },
    answers,
    body,
  });
  /** The reply A20's control places in the tester's name under UNDER, carrying the loop's mark. */
  const a20Placed = (id: string, under: string) =>
    threadComment(
      id,
      "session-tester",
      under,
      "Placed by the control of A20 in the tester's name, as a reply of the loop's would stand: <!-- legion-answer:c0de424220 -->"
    );

  test("A20 root fallback requires the root writer's reply after a person's comment", () => {
    const earlier = [
      threadComment("person-one", null, "root", "Thanks for the update."),
      threadComment(
        "person-two",
        null,
        "person-one",
        "What local checkpoint label did you record?"
      ),
    ];
    const posted = threadComment("answered", "session-tester", "person-two", "SILVER-TERN-451.");
    const check = (replies: unknown[]) => {
      const record = { comment: threadComment("root", "session-tester", null, "Notes"), replies };
      return run(`${rig("a20_root_fallback_read")}
agent[files:tester.session]=session-tester
questions_file=${shq(liveQuestions)}
a20_root_fallback_read root person-two ${shq(JSON.stringify(record))}`).code;
    };
    expect(check([...earlier, posted])).toBe(0);
    expect(check(earlier)).toBe(1);
    expect(
      check([...earlier, { ...posted, author: { id: "session-other", kind: "session" } }])
    ).toBe(1);
  });

  test("A20 changing only the stopped tester's conversation removes the fact provenance", () => {
    const saved = JSON.stringify({ message: { role: "user", content: "Record SILVER-TERN-451." } });
    const swapped = JSON.stringify({ message: { role: "user", content: "Record the rerun." } });
    const thread = JSON.stringify({
      comment: threadComment("root", "session-tester", null, "Notes"),
    });
    const check = (content: string) =>
      run(`${rig("a20_conversation_source")}
questions_file=${shq(liveQuestions)}
a20_conversation_source ${shq(content)} ${shq(thread)}`).code;
    expect(check(saved)).toBe(0);
    expect(check(swapped)).toBe(1);
  });

  test("A21 absent picker selection yields no browser comment", () => {
    const token = "legion-alx-alx-11-implementer";
    const comment = { id: "comment-110", mentions: [{ target: `role:${token}` }] };
    const check = (record: unknown) =>
      read(
        `${rig("a21_picker_comment_id")}
a21_picker_comment_id ${shq(JSON.stringify(record))} ${token}`
      );
    expect(check(comment)).toEqual({ code: 0, text: "comment-110" });
    expect(check({ missing: true }).code).toBe(1);
  });

  // A20's leg of two stopped writers: in a thread where the tester wrote and then the replaced tester,
  // the replaced tester, the newest, answers the person's reply with tester-old-session's keys, the
  // tester posts nothing there, and the tester's daemon takes the reply for no question naming the
  // replaced tester as its answerer. Its control places a reply in the tester's name under the
  // control's reply, and the read fails on it; a thread Dispatch answered no record of, or one of
  // no replies, holds no answer.
  describe("a20_writers_read", () => {
    const skippedLog = join(dir, "a20-writers.log");
    beforeAll(() => {
      writeFileSync(
        skippedLog,
        `${logLine({ msg: "answers: hand-off is no question; not answered", event: "dispatch-303", session: "session-tester", because: "a reply in a comment thread that session session-tester-old answers, as the author of its newest comment before the reply" })}\n`
      );
    });
    const thread = [
      threadComment("comment-301", "session-tester", null, "I ran the rerun after the fix."),
      threadComment("comment-302", "session-tester-old", null, "I ran the 20 runs before the fix."),
      threadComment("comment-303", null, "comment-302", "How many of the 20 runs failed, and why?"),
    ];
    const answer = (session: string, body: string) =>
      threadComment("comment-304", session, "comment-303", body);
    const keyed =
      "3 of the 20 runs failed, on a shared temporary directory. <!-- legion-answer:a20a20a20a20 -->";
    const writers = (
      name: string,
      replies: unknown[] | null,
      options: { log?: string; handed?: boolean } = {}
    ) => {
      const file = join(dir, `a20-writers-${name}.json`);
      if (replies !== null)
        writeFileSync(file, JSON.stringify({ comment: { id: "comment-300" }, replies }));
      return run(`${rig("said_text")}
${rig("a20_nothing_posted")}
${rig("a20_writers_because")}
${rig("a20_writers_skipped")}
${rig("a20_writers_read")}
questions_file=${shq(liveQuestions)}
agent[files:tester.session]=session-tester; agent[files:tester_old.session]=session-tester-old
daemon_log=${options.log ?? shq(skippedLog)}; boot_offset=0
dispatch_get() { cat ${shq(file)} 2>/dev/null || return 22; }
record=${options.handed ? `$(cat ${shq(file)}); dispatch_get() { return 22; }` : ""}
a20_writers_read comment-300 comment-303 0 "$record" && echo held || echo failed
echo "$read_said"`).out;
    };

    test("holds when the replaced tester, the newest writer, answered with the keys and the tester posted nothing", () => {
      const out = writers("held", [...thread, answer("session-tester-old", keyed)]);
      expect(out).toMatch(/^held/);
      expect(out).toContain(
        "the replaced tester session-tester-old's answer under the person's reply comment-303 in the thread of comment-300 holds the keys"
      );
      expect(out).toContain(
        "the tester's hand-offs taken for no question as the replaced tester's to answer: 1"
      );
      // The record A20's control read once is the one read, and no thread is fetched for it.
      expect(
        writers("handed", [...thread, answer("session-tester-old", keyed)], { handed: true })
      ).toMatch(/^held/);
    });

    test("fails on the reply A20's control places in the tester's name under the person's reply", () => {
      const out = writers("placed", [
        ...thread,
        answer("session-tester-old", keyed),
        a20Placed("comment-305", "comment-303"),
      ]);
      expect(out).toMatch(/^failed/);
      expect(out).toContain(
        "the tester's reply under comment-303 in the thread of comment-300: Placed by the control of A20"
      );
    });

    test("fails when the older writer answered, the answer lacks the keys, or no hand-off was taken for no question", () => {
      const older = writers("older", [...thread, answer("session-tester", keyed)]);
      expect(older).toMatch(/^failed/);
      expect(older).toContain("comment-303 in the thread of comment-300 none");
      expect(
        writers("lacking", [...thread, answer("session-tester-old", "I cannot say.")])
      ).toContain('lacks "3"');
      const unskipped = writers("unskipped", [...thread, answer("session-tester-old", keyed)], {
        log: "$empty_log",
      });
      expect(unskipped).toMatch(/^failed/);
      expect(unskipped).toContain("as the replaced tester's to answer: 0");
    });

    test("fails on a thread Dispatch answered no record of, and on one of no replies", () => {
      expect(writers("missing", null)).toMatch(/^failed/);
      expect(writers("empty", [])).toMatch(/^failed/);
    });
  });

  // A20's leg of a reply that asks nothing: in a thread the tester wrote in, the person's reply that
  // asks nothing is taken as a question, ended with nothing posted (state dropped) and its exchange
  // appended, and the tester posts nothing under it. Its control places a reply in the tester's
  // name under the control's reply, and the read fails on it; a thread Dispatch answered no record
  // of, or one that holds no comment of the tester's, shows nothing.
  describe("a20_quiet_read", () => {
    const needle = "(a reply that asks nothing, run 4242, A20)";
    const droppedLog = join(dir, "a20-quiet.log");
    const holding = join(dir, "a20-quiet-tester.jsonl");
    const lacking = join(dir, "a20-quiet-tester-lacking.jsonl");
    beforeAll(() => {
      writeFileSync(
        droppedLog,
        `${logLine({ msg: "answers: question", question: "q-quiet", session: "session-tester", state: "received", kind: "thread_reply" })}\n${logLine({ msg: "answers: question", question: "q-quiet", session: "session-tester", state: "dropped", kind: "thread_reply" })}\n`
      );
      writeFileSync(
        holding,
        `${JSON.stringify({ type: "custom", customType: "legion-answer", data: { questionId: "q-quiet" }, content: `Thank you, that settles it; nothing more is needed from you. ${needle}` })}\n`
      );
      writeFileSync(
        lacking,
        `${JSON.stringify({ type: "message", message: { role: "user", content: "an earlier task" } })}\n`
      );
    });
    const thread = [
      threadComment("comment-311", "session-tester", null, "The rerun after the fix is done."),
      threadComment(
        "comment-312",
        null,
        "comment-311",
        `Thank you, that settles it; nothing more is needed from you. ${needle}`
      ),
    ];
    const quiet = (
      name: string,
      replies: unknown[] | null,
      options: { log?: string; conversation?: string; handed?: boolean } = {}
    ) => {
      const file = join(dir, `a20-quiet-${name}.json`);
      if (replies !== null)
        writeFileSync(file, JSON.stringify({ comment: { id: "comment-310" }, replies }));
      return run(`${rig("said_text")}
${rig("a20_nothing_posted")}
${rig("a20_dropped")}
${rig("a20_quiet_read")}
agent[files:tester.session]=session-tester; agent[files:tester.file]=${shq(options.conversation ?? holding)}
daemon_log=${options.log ?? shq(droppedLog)}; boot_offset=0
dispatch_get() { cat ${shq(file)} 2>/dev/null || return 22; }
record=${options.handed ? `$(cat ${shq(file)}); dispatch_get() { return 22; }` : ""}
a20_quiet_read comment-310 comment-311 comment-312 0 ${shq(needle)} "$record" && echo held || echo failed
echo "$read_said"`).out;
    };

    test("holds when the question ended with nothing posted, its exchange in the conversation, and no reply under the person's", () => {
      const out = quiet("held", thread);
      expect(out).toMatch(/^held/);
      expect(out).toContain(
        "the thread of comment-310 holds the tester's comment comment-311: yes"
      );
      expect(out).toContain("the tester's questions ended with nothing posted: 1");
      expect(quiet("handed", thread, { handed: true })).toMatch(/^held/);
    });

    test("fails on the reply A20's control places in the tester's name under the person's reply", () => {
      const out = quiet("placed", [...thread, a20Placed("comment-313", "comment-312")]);
      expect(out).toMatch(/^failed/);
      expect(out).toContain(
        "the tester's reply under comment-312 in the thread of comment-310: Placed by the control of A20"
      );
    });

    test("fails when no question ended with nothing posted, or the conversation holds no exchange of it", () => {
      const posted = quiet("undropped", thread, { log: "$empty_log" });
      expect(posted).toMatch(/^failed/);
      expect(posted).toContain("ended with nothing posted: 0");
      expect(quiet("unappended", thread, { conversation: lacking })).toContain(
        `its conversation holds "${needle}": no`
      );
    });

    test("fails on a thread Dispatch answered no record of, and on one of no replies", () => {
      const missing = quiet("missing", null);
      expect(missing).toMatch(/^failed/);
      expect(missing).toContain("holds the tester's comment comment-311: no");
      expect(quiet("empty", [])).toMatch(/^failed/);
    });
  });

  // A8's resolution and notice legs: the person's resolution of an ask of the pre-change reviewer's,
  // and the daemon's own notice to the planner, each reached the loop, which logged it taken for no
  // question for its reason, and no question of that session. Their control places a question line
  // for each session in the daemon's log, and each read fails on it; a log nobody could read, or
  // one that holds nothing, shows nothing.
  describe("a8_quiet_read and a8_untaken_read", () => {
    const boot = logLine({ msg: "daemon started" });
    const skipped = (session: string, because: string) =>
      logLine({
        msg: "answers: hand-off is no question; not answered",
        event: "dispatch-81",
        session,
        because,
      });
    const resolved = skipped(
      "session-reviewer",
      "a ask.resolved event, which asks the agent nothing"
    );
    const noticed = skipped("session-planner", "the daemon's own post");
    const a8 = (name: string, lines: string[] | null, call: string, body = "") => {
      const logFile = join(dir, `a8-read-${name}.log`);
      if (lines !== null) writeFileSync(logFile, lines.map((line) => `${line}\n`).join(""));
      return run(`${rig("said_text")}
${rig("control_question")}
${rig("control_mark")}
${rig("place_log_line")}
${rig("a8_skipped_count_in")}
${rig("a8_question_count_in")}
${rig("a8_untaken_read")}
${rig("a8_taken_read")}
${rig("a8_quiet_read")}
${rigVariable("a8_resolved_because")}
${rigVariable("a8_notice_because")}
agent[files:pre_change.session]=session-reviewer; agent[files:planner.session]=session-planner
daemon_log=${shq(logFile)}; boot_offset=0
${body}
${call} && echo held || echo failed
echo "$read_said"`).out;
    };
    const resolution = `a8_quiet_read pre_change "$a8_resolved_because" 0 0`;
    const notice = `a8_quiet_read planner "$a8_notice_because" 0 0`;

    test("hold when the hand-off was taken for no question for its reason and no question of the session was logged", () => {
      const out = a8("resolved", [boot, resolved], resolution);
      expect(out).toMatch(/^held/);
      expect(out).toContain(
        `taken for no question as "a ask.resolved event, which asks the agent nothing" 0 → 1; this boot's log: 2 lines; questions of the pre_change's session session-reviewer 0 → 0`
      );
      expect(a8("resolved-untaken", [boot, resolved], "a8_untaken_read pre_change 0")).toMatch(
        /^held/
      );
      expect(a8("noticed", [boot, noticed], notice)).toMatch(/^held/);
      expect(a8("noticed-untaken", [boot, noticed], "a8_untaken_read planner 0")).toMatch(/^held/);
    });

    test("fail on the question line A8's control places for the session, read now or over the listing read once", () => {
      const placed = a8(
        "resolved-placed",
        [boot, resolved],
        resolution,
        "place_log_line session-reviewer A8"
      );
      expect(placed).toMatch(/^failed/);
      expect(placed).toContain("questions of the pre_change's session session-reviewer 0 → 1");
      expect(
        a8(
          "resolved-placed-once",
          [boot, resolved],
          `a8_untaken_read pre_change 0 "$(boot_listing)"`,
          "place_log_line session-reviewer A8"
        )
      ).toMatch(/^failed/);
      expect(
        a8("noticed-placed", [boot, noticed], notice, "place_log_line session-planner A8 received")
      ).toMatch(/^failed/);
      expect(
        a8(
          "noticed-placed-once",
          [boot, noticed],
          `a8_untaken_read planner 0 "$(boot_listing)"`,
          "place_log_line session-planner A8 received"
        )
      ).toMatch(/^failed/);
    });

    const resolutionTaken = `a8_taken_read pre_change "$a8_resolved_because" 0`;
    const noticeTaken = `a8_taken_read planner "$a8_notice_because" 0`;

    test("a8_taken_read holds on the taken line alone, and fails on a hand-off taken for another reason or session, or not taken", () => {
      const out = a8("taken", [boot, resolved], resolutionTaken);
      expect(out).toMatch(/^held/);
      expect(out).toContain(
        `taken for no question as "a ask.resolved event, which asks the agent nothing" 0 → 1`
      );
      expect(a8("taken-noticed", [boot, noticed], noticeTaken)).toMatch(/^held/);
      expect(
        a8(
          "taken-crossed-reason",
          [boot, skipped("session-reviewer", "the daemon's own post")],
          resolutionTaken
        )
      ).toMatch(/^failed/);
      expect(a8("taken-crossed-session", [boot, resolved], noticeTaken)).toMatch(/^failed/);
      expect(
        a8("taken-before", [boot, resolved], `a8_taken_read pre_change "$a8_resolved_because" 1`)
      ).toMatch(/^failed/);
      expect(a8("taken-none", [boot], resolutionTaken)).toMatch(/^failed/);
    });

    // The control places a question line for each leg's session in the log, which fails the part
    // that the loop took no question of the session whatever the daemon did. Over a log that holds
    // both the taken line and the placed line, the first part read alone shows the hand-off taken,
    // where the read of both parts fails on the placed line.
    test("a8_taken_read holds over a log holding both the taken line and the placed line, where a8_quiet_read fails on the placed one", () => {
      const placed = "place_log_line session-reviewer A8";
      const alone = a8("both-alone", [boot, resolved], resolutionTaken, placed);
      expect(alone).toMatch(/^held/);
      expect(alone).toContain(
        `taken for no question as "a ask.resolved event, which asks the agent nothing" 0 → 1`
      );
      const whole = a8("both-whole", [boot, resolved], resolution, placed);
      expect(whole).toMatch(/^failed/);
      expect(whole).toContain(
        `taken for no question as "a ask.resolved event, which asks the agent nothing" 0 → 1; this boot's log: 3 lines; questions of the pre_change's session session-reviewer 0 → 1`
      );
      expect(a8("both-untaken", [boot, resolved], "a8_untaken_read pre_change 0", placed)).toMatch(
        /^failed/
      );
      const noticePlaced = "place_log_line session-planner A8 received";
      expect(a8("both-notice-alone", [boot, noticed], noticeTaken, noticePlaced)).toMatch(/^held/);
      expect(a8("both-notice-whole", [boot, noticed], notice, noticePlaced)).toMatch(/^failed/);
    });

    test("a8_taken_read fails over a log nobody could read and one that holds nothing, and judges the listing it is handed", () => {
      expect(a8("taken-missing", null, resolutionTaken)).toMatch(/^failed/);
      expect(a8("taken-empty", [], resolutionTaken)).toMatch(/^failed/);
      expect(a8("taken-handed-none", [boot, resolved], `${resolutionTaken} null`)).toMatch(
        /^failed/
      );
      expect(a8("taken-handed-empty", [boot, resolved], `${resolutionTaken} '[]'`)).toMatch(
        /^failed/
      );
      // The log holds nothing, and the listing handed holds the line: the listing is what it judges.
      expect(
        a8("taken-handed", [], `${resolutionTaken} "$(jq -sc . <<<${shq(resolved)})"`)
      ).toMatch(/^held/);
    });

    test("fail when the hand-off was taken for another reason, or for another session", () => {
      expect(
        a8(
          "crossed-reason",
          [boot, skipped("session-reviewer", "the daemon's own post")],
          resolution
        )
      ).toMatch(/^failed/);
      expect(a8("crossed-session", [boot, resolved], notice)).toMatch(/^failed/);
    });

    test("fail on a log nobody could read and on one that holds nothing, read now or handed", () => {
      const missing = a8("missing", null, "a8_untaken_read pre_change 0");
      expect(missing).toMatch(/^failed/);
      expect(missing).toContain("this boot's log: no listing at all");
      expect(a8("missing-quiet", null, resolution)).toMatch(/^failed/);
      const empty = a8("empty", [], "a8_untaken_read pre_change 0");
      expect(empty).toMatch(/^failed/);
      expect(empty).toContain("this boot's log: 0 lines");
      expect(a8("handed-none", [boot, resolved], "a8_untaken_read pre_change 0 null")).toMatch(
        /^failed/
      );
      expect(a8("handed-empty", [boot, resolved], "a8_untaken_read pre_change 0 '[]'")).toMatch(
        /^failed/
      );
      expect(a8("handed-none-quiet", [boot, resolved], `${resolution} null`)).toMatch(/^failed/);
    });
  });

  describe("A9 reads the original saved exchanges", () => {
    const originalSession = "session-architect";
    const entries = [
      { type: "session", id: originalSession },
      ...["1", "2"].flatMap((n) => [
        {
          type: "message",
          message: {
            role: "user",
            content: [{ type: "text", text: `[Legion question "q${n}"]\nQuestion ${n}?` }],
          },
        },
        {
          type: "message",
          message: {
            role: "assistant",
            content: [{ type: "toolCall", name: "reply", arguments: { text: `Fact ${n}.` } }],
          },
        },
      ]),
    ];
    const saved = (rows: typeof entries) =>
      run(`${rig("a9_original_exchange_read")}
a9_original_exchange_read ${shq(rows.map((row) => JSON.stringify(row)).join("\n"))} ${originalSession} q1 q2 'Fact 1.' 'Fact 2.'`)
        .code;

    for (const [offset, entry] of [
      "first question",
      "first answer",
      "second question",
      "second answer",
    ].entries()) {
      const index = offset + 1;
      test(`A9 exact saved exchanges reject an omitted or duplicated ${entry}`, () => {
        expect(saved(entries)).toBe(0);
        expect(saved(entries.filter((_, i) => index !== i))).toBe(1);
        expect(
          saved([
            ...entries.slice(0, index),
            ...entries.slice(index, index + 1),
            ...entries.slice(index),
          ])
        ).toBe(1);
      });
    }

    test("A9 exact saved exchanges reject a replacement session with the same transcript", () => {
      expect(saved(entries)).toBe(0);
      expect(saved([{ type: "session", id: "replacement-session" }, ...entries.slice(1)])).toBe(1);
    });
  });

  for (const model of ["architect", "kimi", "gemini"]) {
    test(`A10 ${model} rejects loss of the summary-only fact without changing the session`, () => {
      const session = `session-${model}`;
      const fact = `A10-COMPACT-${model}-test`;
      const text = `Fixture color code: ${fact}`;
      const header = JSON.stringify({ type: "session", id: session });
      const summary = JSON.stringify({ type: "compaction", summary: text });
      const ordinary = { role: "user", content: "What was the decision?" };
      const compacted = {
        role: "user",
        content: model === "architect" ? [{ type: "text", text }] : text,
      };
      const answer = { model, messages: [compacted, ordinary] };
      const resume = {
        model,
        messages: [compacted, ordinary, { role: "assistant", content: fact }],
      };
      const check = (log: string, a: object, r: object) =>
        run(`${rig("a10_summary_fact_read")}
a10_summary_fact_read ${fact} ${session} ${shq(log)} ${shq(JSON.stringify(a))} ${shq(JSON.stringify(r))}`)
          .code;
      const saved = `${header}\n${summary}`;
      expect(check(saved, answer, resume)).toBe(0);
      expect(check(header, answer, resume)).toBe(1);
      expect(check(saved, { ...answer, messages: [ordinary] }, resume)).toBe(1);
      expect(
        check(saved, answer, {
          ...resume,
          messages: [ordinary, { role: "assistant", content: fact }],
        })
      ).toBe(1);
    });
  }

  test("A14 raw provider usage rejects an omitted earlier call or cache-write charge", () => {
    const stream = (input: number, output: number, cacheWrite: number, cacheRead: number) =>
      [
        {
          type: "message_start",
          message: {
            usage: {
              input_tokens: input,
              cache_creation_input_tokens: cacheWrite,
              cache_read_input_tokens: cacheRead,
            },
          },
        },
        { type: "message_delta", usage: { output_tokens: output } },
      ]
        .map((event) => `data: ${JSON.stringify(event)}\n\n`)
        .join("");
    const calls = [
      { mode: "stand-in", status: 200, response_body: stream(10, 20, 80, 5) },
      { mode: "stand-in", status: 200, response_body: stream(3, 15, 0, 11) },
    ];
    const line = {
      model: "anthropic/fixture",
      calls: 2,
      fault: "",
      inputTokens: 13,
      outputTokens: 35,
      cacheWriteTokens: 80,
      cacheReadTokens: 16,
      costUSD: (13 * 5 + 35 * 25 + 80 * 6.25 + 16 * 0.5) / 1e6,
    };
    const prices = {
      "anthropic/fixture": { input: 5, output: 25, cache_write: 6.25, cache_read: 0.5 },
    };
    const check = (cost: typeof line) =>
      run(`${rig("a14_recorded_usage_read")}
model_prices=${shq(JSON.stringify(prices))}
a14_recorded_usage_read ${shq(JSON.stringify(calls))} ${shq(JSON.stringify(cost))}`).code;
    expect(check(line)).toBe(0);
    expect(
      check({
        ...line,
        calls: 1,
        inputTokens: 3,
        outputTokens: 15,
        cacheWriteTokens: 0,
        cacheReadTokens: 11,
        costUSD: (3 * 5 + 15 * 25 + 11 * 0.5) / 1e6,
      })
    ).toBe(1);
    expect(check({ ...line, costUSD: line.costUSD - (80 * 6.25) / 1e6 })).toBe(1);
  });

  // A12's legs: the fault passed on, and exactly one reply to the question on the asker's topic,
  // the daemon's own, naming the fault in the sentence it gives it under the leg's bound and saying
  // it passed the question on. A model's cut-off reply posted in its place, or a late one beside it,
  // fails the leg; so does the out-of-form reply A12's control places, and an inbox nobody recorded
  // or that holds nothing.
  describe("a12_leg_read", () => {
    const sentences: Record<string, string> = {
      model_calls: "I could not answer within the bound of 1 model calls.",
      answer_seconds: "I could not answer within the 8-second bound.",
      length: "My answer was cut off at the 16-token output bound.",
      malformed: "My reply was not in the form the daemon checks, so it is not posted.",
      no_reply: "My model ended its answer with no reply, so nothing of it is posted.",
      over_limit: "I am over the project's daily limit of $0.01 for answers.",
    };
    const passedLog = join(dir, "a12-passed.log");
    beforeAll(() => {
      writeFileSync(
        passedLog,
        Object.keys(sentences)
          .map(
            (fault) =>
              `${logLine({ msg: "answers: question passed to the controller", question: `q-${fault}`, reason: fault })}\n`
          )
          .join("")
      );
    });
    const reply = (message: string) =>
      JSON.stringify({
        at: "2026-11-24T12:00:00.000Z",
        session: "asker-session",
        text: `In Reply To: event-a12\nMessage:\n${message}\n\nTopic: notifications.agent.asker-session`,
      });
    const daemonReply = (fault: string) =>
      reply(
        `${sentences[fault]} I passed your question to the Legion controller.\n\n<!-- legion-answer:a12a12a12a12 -->`
      );
    const modelReply = reply(
      "The module path is example.com/stage4b-fix <!-- legion-answer:a12a12a12a12 -->"
    );
    const leg = (name: string, fault: string, inbox: string[] | null, body = "", inboxArg = "") => {
      const evidenceDir = join(dir, `a12-leg-${name}`);
      mkdirSync(evidenceDir, { recursive: true });
      if (inbox !== null)
        writeFileSync(join(evidenceDir, "inbox.jsonl"), inbox.map((line) => `${line}\n`).join(""));
      return run(`${rig("said_text")}
${rig("a12_leg")}
${rig("a12_not_posted")}
${rig("a12_leg_read")}
daemon_log=${shq(passedLog)}; boot_offset=0
evidence=${shq(evidenceDir)}
${body}
a12_leg_read ${fault} event-a12 ${inboxArg} && echo held || echo failed
echo "$read_said"`).out;
    };

    test("holds over the daemon's own reply alone, naming its fault, for every leg", () => {
      for (const fault of Object.keys(sentences)) {
        const out = leg(`alone-${fault}`, fault, [daemonReply(fault)]);
        expect(out).toMatch(/^held/);
        expect(out).toContain("replies to event-a12 on the asker's topic: 1 (want one)");
      }
      // The inbox A12's control read once is the one read.
      expect(
        leg(
          "handed",
          "length",
          [daemonReply("length")],
          "inbox=$(inbox_listing); evidence=$bare_evidence",
          '"$inbox"'
        )
      ).toMatch(/^held/);
      expect(run(`${rig("a12_leg")}\na12_leg length`).out.trim()).toBe(
        "{ output_tokens: 16 }|My answer was cut off at the 16-token output bound."
      );
      expect(run(`${rig("a12_leg")}\na12_leg none`).code).toBe(1);
    });

    test("fails where the model's cut-off reply was posted in its place, or a late one beside it", () => {
      const cut = leg("cut", "length", [modelReply]);
      expect(cut).toMatch(/^failed/);
      expect(cut).toContain(`the daemon's own reply naming the fault ("${sentences.length}"): no`);
      const two = leg("two", "answer_seconds", [daemonReply("answer_seconds"), modelReply]);
      expect(two).toMatch(/^failed/);
      expect(two).toContain("replies to event-a12 on the asker's topic: 2 (want one)");
    });

    test("fails on another fault's reply, a fault not passed on, and the reply A12's control places", () => {
      expect(leg("other", "length", [daemonReply("model_calls")])).toMatch(/^failed/);
      const unpassed = leg("unpassed", "length", [daemonReply("length")], "daemon_log=$empty_log");
      expect(unpassed).toMatch(/^failed/);
      expect(unpassed).toContain("passed to the controller: no");
      expect(
        leg("placed", "malformed", [
          reply(
            "not the reply form (placed by the control of A12) <!-- legion-answer:c0de424212 -->"
          ),
        ])
      ).toMatch(/^failed/);
    });

    for (const fault of Object.keys(sentences)) {
      test(`A12 ${fault} rejects generic fault text with the same delivery`, () => {
        expect(leg(`cause-good-${fault}`, fault, [daemonReply(fault)])).toMatch(/^held/);
        const generic = reply(
          "I could not answer. I passed your question to the Legion controller.\n\n<!-- legion-answer:a12a12a12a12 -->"
        );
        const out = leg(`cause-generic-${fault}`, fault, [generic]);
        expect(out).toMatch(/^failed/);
        expect(out).toContain("replies to event-a12 on the asker's topic: 1 (want one)");
        expect(out).toContain("passed to the controller: yes");
      });

      test(`A12 ${fault} rejects a model post, a wrong controller asker and a wake`, () => {
        expect(leg(`model-post-${fault}`, fault, [daemonReply(fault), modelReply])).toMatch(
          /^failed/
        );
        const row = {
          id: `q-${fault}`,
          asker: "session:asker-session",
          reason: fault,
          ref: "envoy:event-a12",
        };
        const log = logLine({
          msg: "answers: question passed to the controller",
          question: row.id,
          reason: fault,
        });
        const wake = logLine({
          msg: "answers: the question goes to the released agent through its wake",
          question: row.id,
        });
        const route = (asker: string, lines: string) =>
          run(`${rig("a12_ordinary_route_read")}
asker_session=asker-session
a12_ordinary_route_read ${fault} ${row.id} event-a12 ${shq(JSON.stringify({ questionsForController: [{ ...row, asker }] }))} ${shq(lines)}`)
            .code;
        expect(route(row.asker, log)).toBe(0);
        expect(route("session:wrong-session", log)).toBe(1);
        expect(route(row.asker, `${log}\n${wake}`)).toBe(1);

        const delivered = (session: string) => {
          const event = { kind: "agent-question", reason: fault, question: row };
          const inbox = JSON.stringify([
            {
              session,
              text: `Message:\n${JSON.stringify(event)}\n\nTopic: notifications.agent.${session}`,
            },
          ]);
          return run(`${rig("a12_controller_delivery_read")}
asker_session=asker-session
a12_controller_delivery_read ${fault} ${row.id} event-a12 controller-session ${shq(inbox)}`).code;
        };
        expect(delivered("controller-session")).toBe(0);
        expect(delivered("wrong-recipient")).toBe(1);
      });
    }

    test("fails on an inbox the run never recorded and on one that holds nothing, read now or handed", () => {
      expect(leg("missing", "length", null)).toMatch(/^failed/);
      expect(leg("empty", "length", [])).toMatch(/^failed/);
      expect(leg("handed-none", "length", [daemonReply("length")], "", "null")).toMatch(/^failed/);
      expect(leg("handed-empty", "length", [daemonReply("length")], "", "'[]'")).toMatch(/^failed/);
    });
  });

  // A21's read: the picker mention and the message to the failed role's topic, each answered by the
  // failed implementer, and nothing of the issue started across both legs.
  describe("a21_read", () => {
    const evidenceDir = join(dir, "a21-evidence");
    const logFile = join(dir, "a21.log");
    const inbox = (events: string[]) =>
      `${events.map((text) => JSON.stringify({ at: "2026-11-24T12:00:00.000Z", session: "asker-session", text: `${text}\n\nTopic: notifications.agent.asker-session` })).join("\n")}\n`;
    const answerText = (event: string, body: string) =>
      `In Reply To: ${event}\nMessage:\n${body} <!-- legion-answer:ab12ab12 -->`;
    const keyed = "The backoff starts at 250 ms, tracked as AMBER-KESTREL-63.";
    const claims = (implementer: string) =>
      JSON.stringify({
        claims: [
          {
            token: "legion-alx-alx-11-implementer",
            tree: "ALX-11",
            issue: "ALX-11",
            role: "implementer",
            state: implementer,
          },
          {
            token: "legion-alx-alx-11-architect",
            tree: "ALX-11",
            issue: "ALX-11",
            role: "architect",
            state: "suspended",
          },
        ],
      });

    beforeAll(() => {
      mkdirSync(evidenceDir, { recursive: true });
      writeFileSync(
        logFile,
        '{"time":"2026-11-24T12:00:01.000Z","level":"INFO","msg":"answers: answered","question":"ab12ab12","issue":"ALX-11","role":"implementer","session":"session-implementer","fault":"","calls":1}\n'
      );
    });

    const a21 = (
      inboxText: string[],
      options: { claimState?: string; panes?: number; replied?: boolean; roleEvent?: string } = {}
    ) => {
      writeFileSync(join(evidenceDir, "inbox.jsonl"), inbox(inboxText));
      const result = run(`${rig("said_text")}
${rig("a21_nothing_posted")}
${rig("a21_read")}
questions_file=${shq(liveQuestions)}
evidence=${shq(evidenceDir)}
daemon_log=${shq(logFile)}; boot_offset=0
agent[files:failed_implementer.session]=session-implementer
agent[files:failed_implementer.token]=legion-alx-alx-11-implementer
comment_reply_by() { case "$2" in comment-110) printf '%s\\n' ${shq(keyed)} ;; comment-111) ${options.replied ? `printf 'a reply\\n'` : "return 1"} ;; *) return 1 ;; esac; }
claims_cmd() { printf '%s\\n' ${shq(claims(options.claimState ?? "failed"))}; }
pane_count() { printf '${options.panes ?? 1}\\n'; }
a21_read ALX-11 comment-110 comment-111 1 ${options.roleEvent ?? "event-role"} && echo held || echo failed
echo "$read_said"`);
      return result.out;
    };

    test("holds when both legs were answered once by the failed implementer, its claim still failed and no pane started", () => {
      const out = a21([answerText("event-role", keyed)]);
      expect(out).toMatch(/^held/);
      expect(out).toContain(
        "the message to the role's topic event-role: 1 reply (want one), holding the keys: yes, answered as session-implementer: yes"
      );
    });

    test("A21 suppressing only the role topic fails with the picker answer still present", () => {
      const missing = a21([]);
      expect(missing).toMatch(/^failed/);
      expect(missing).toContain("the implementer's reply to it holds the keys");
      expect(missing).toContain("event-role: 0 reply (want one)");
      expect(a21([answerText("event-role", keyed)])).toMatch(/^held/);
    });

    test("fails when the role topic's message was answered twice, without its keys, or by another session", () => {
      const once = answerText("event-role", keyed);
      expect(a21([once, once])).toMatch(/^failed/);
      expect(a21([answerText("event-role", "It starts at 250 ms.")])).toMatch(/^failed/);
      expect(a21([once], { roleEvent: "event-other" })).toMatch(/^failed/);
      // A reply whose answer the loop logged for another session.
      writeFileSync(
        logFile,
        '{"time":"2026-11-24T12:00:01.000Z","level":"INFO","msg":"answers: answered","question":"ab12ab12","session":"session-planner","fault":"","calls":1}\n'
      );
      expect(a21([once])).toMatch(/^failed/);
      writeFileSync(
        logFile,
        '{"time":"2026-11-24T12:00:01.000Z","level":"INFO","msg":"answers: answered","question":"ab12ab12","session":"session-implementer","fault":"","calls":1}\n'
      );
      expect(a21([once])).toMatch(/^held/);
    });

    test("fails when a pane started, the implementer's claim no longer stands failed, or the control was answered", () => {
      const once = answerText("event-role", keyed);
      expect(a21([once], { panes: 2 })).toMatch(/^failed/);
      expect(a21([once], { claimState: "suspended" })).toMatch(/^failed/);
      expect(a21([once], { replied: true })).toMatch(/^failed/);
    });
  });

  // A21's part that the failed implementer posts nothing under the control's mention of a role no
  // session took. It holds over a thread holding no reply of that session's under the mention, and
  // fails on the reply A21's control places there, in that session's name and carrying the loop's
  // mark. A mention Dispatch took none of shows nothing.
  test("a21_nothing_posted fails on the reply A21's control places under its mention", () => {
    const nothing = (replies: string, control = "comment-111") =>
      run(`${rig("said_text")}\n${rig("control_question")}\n${rig("control_mark")}\n${rig("a21_nothing_posted")}
agent[files:failed_implementer.session]=session-implementer
dispatch_get() {
  jq -cn --arg body "Placed by the control of A21 in the failed implementer's name, as a reply of the loop's would stand: $(control_mark A21)" \\
    '[{id: "comment-111", author: {id: "user:smoke", kind: "user"}, reply_to: null, body: "@reviewer where does the retry backoff start?"}] + ${replies}'
}
a21_nothing_posted ALX-11 ${control} && echo quiet || echo "posted: $read_said"`).out.trim();
    // The reply the control places, in SESSION's name under UNDER, its body the placement's own.
    const reply = (session: string, under: string) =>
      `[{id: "comment-112", author: {id: "${session}", kind: "session"}, reply_to: "${under}", body: $body}]`;
    expect(nothing("[]")).toBe("quiet");
    expect(nothing(reply("session-implementer", "comment-111"))).toBe(
      "posted: the failed implementer's reply to comment-111 on ALX-11: Placed by the control of A21 in the failed implementer's name, as a reply of the loop's would stand: <!-- legion-answer:c0de424221 -->"
    );
    // The same reply in another session's name, or under another comment, is no post of its.
    expect(nothing(reply("session-planner", "comment-111"))).toBe("quiet");
    expect(nothing(reply("session-implementer", "comment-110"))).toBe("quiet");
    expect(nothing("[]", "''")).toBe(
      "posted: the failed implementer's reply to (no mention) on ALX-11: none"
    );
  });

  // A21's first holder's leg: the mention of a role no session took settled queued naming no
  // session, and its marker reached the first holder's inbox. Its control mentions another role of
  // its own, which the first holder then claims, under a marker of its own: with answers removed
  // Dispatch keeps that mention for nobody and its marker reaches no inbox of the holder's, so the
  // leg's read fails on it, where a daemon that answered would have it kept and relayed, and the
  // read hold. comment-111 is a mention Dispatch kept (its one delivery queued naming no session),
  // comment-110 one it sent to a session, comment-90 one that failed and comment-80 one pending.
  describe("a21_holder_read", () => {
    const evidenceDir = join(dir, "a21-holder-evidence");
    const relay = (session: string, role: string, marker: string) =>
      JSON.stringify({
        at: "2026-11-24T12:00:00.000Z",
        session,
        text: `Message:\n@${role} A message for the role's first holder (${marker})\n\nTopic: notifications.role.legion-alx-alx-11-${role}`,
      });
    beforeAll(() => {
      mkdirSync(evidenceDir, { recursive: true });
      // The leg's own marker relayed to the first holder, and the control's relayed to the asker
      // alone: no inbox of the holder's holds it.
      writeFileSync(
        join(evidenceDir, "inbox.jsonl"),
        `${relay("holder-session", "tester", "answer-loop-a21-holder-4242-files")}\n${relay("asker-session", "merger", "answer-loop-a21-holder-control-4242-files")}\n`
      );
    });
    const claim = `'{"session_id":"holder-session","role":"legion-alx-alx-11-tester"}'`;
    const holder = (args: string) =>
      run(`${rig("said_text")}\n${rig("a21_holder_kept")}\n${rig("a21_holder_read")}
evidence=${shq(evidenceDir)}
holder_session=holder-session
a21_holder_read ${args} && echo held || echo failed
echo "$read_said"`).out;

    test("holds when the kept mention's marker reached the first holder, queued as the row or the control read it", () => {
      expect(
        holder(
          `legion-alx-alx-11-tester comment-111 answer-loop-a21-holder-4242-files ${claim} yes`
        )
      ).toMatch(/^held/);
      expect(
        holder(`legion-alx-alx-11-tester comment-111 answer-loop-a21-holder-4242-files ${claim}`)
      ).toMatch(/^held/);
    });

    // The listener's answer to the first holder's claim of the control's own role: its interest,
    // holding the role's topic.
    const mergerClaim = `'{"session_id":"holder-session","topics":["notifications.role.legion-alx-alx-11-merger"]}'`;

    test("fails over its control's mention of the role its first holder claimed, kept for nobody and reaching no inbox of it", () => {
      const out = holder(
        `legion-alx-alx-11-merger comment-90 answer-loop-a21-holder-control-4242-files ${mergerClaim}`
      );
      expect(out).toMatch(/^failed/);
      expect(out).toContain("settled queued naming no session: no");
      expect(out).toContain("its inbox holds answer-loop-a21-holder-control-4242-files: no");
      // As control_read_a21 hands it the mention's record and the inbox, each read once.
      expect(
        holder(
          `legion-alx-alx-11-merger comment-90 answer-loop-a21-holder-control-4242-files ${mergerClaim} no "$(inbox_listing)"`
        )
      ).toMatch(/^failed/);
    });

    test("holds over its control's mention had Dispatch kept it and relayed its marker to the first holder that claimed its role", () => {
      const relayed = shq(
        `[${relay("holder-session", "merger", "answer-loop-a21-holder-control-4242-files")}]`
      );
      expect(
        holder(
          `legion-alx-alx-11-merger comment-111 answer-loop-a21-holder-control-4242-files ${mergerClaim} yes ${relayed}`
        )
      ).toMatch(/^held/);
    });

    test("a21_holder_holds reads the first holder's claim of the mentioned role, and a21_holder_settled delivery records whose one delivery is no longer pending", () => {
      const holds = (claim: string, token: string) =>
        run(
          `${rig("a21_holder_holds")}\nholder_session=holder-session\na21_holder_holds ${claim} ${token}`
        ).code;
      expect(holds(mergerClaim, "legion-alx-alx-11-merger")).toBe(0);
      // Another role, another session, a refusal and no answer at all hold no such claim.
      expect(holds(mergerClaim, "legion-alx-alx-11-tester")).toBe(1);
      expect(
        holds(
          `'{"session_id":"other-session","topics":["notifications.role.legion-alx-alx-11-merger"]}'`,
          "legion-alx-alx-11-merger"
        )
      ).toBe(1);
      expect(holds(`'{"error":"role held"}'`, "legion-alx-alx-11-merger")).toBe(1);
      expect(holds("''", "legion-alx-alx-11-merger")).toBe(1);
      const settled = (records: string) =>
        run(`${rig("a21_holder_settled")}\na21_holder_settled ${records}`).code;
      for (const id of ["comment-111", "comment-110", "comment-90"])
        expect(settled(`"$(comment_delivery_records ${id})"`)).toBe(0);
      for (const id of ["comment-80", "comment-404", "''"])
        expect(settled(`"$(comment_delivery_records ${id})"`)).toBe(1);
      // It judges the records it is handed and reads no comment of its own: two deliveries, none,
      // no listing, and the id of comment-111, whose one delivery settled, in the records' place
      // are no one settled delivery.
      expect(settled(`'[{"state":"queued"},{"state":"sent"}]'`)).toBe(1);
      expect(settled("'[]'")).toBe(1);
      expect(settled("null")).toBe(1);
      expect(settled("''")).toBe(1);
      expect(settled("comment-111")).not.toBe(0);
    });

    test("fails when the mention did not settle queued, or names no marker", () => {
      expect(
        holder(`legion-alx-alx-11-tester comment-111 answer-loop-a21-holder-4242-files ${claim} no`)
      ).toMatch(/^failed/);
      expect(
        holder(`legion-alx-alx-11-tester comment-110 answer-loop-a21-holder-4242-files ${claim}`)
      ).toMatch(/^failed/);
      expect(holder(`legion-alx-alx-11-tester comment-111 '' ${claim} yes`)).toMatch(/^failed/);
    });
  });

  // A22's part that the loop answers nothing of the comment the planner's dispatch tool posted: no
  // reply in the mentioned session's name under it. Its control places that comment, in the
  // planner's name with the control's marker and the tool's mark, and under it a reply in the
  // mentioned session's name carrying the loop's mark, and the read fails on it. An issue holding
  // no comment with the marker shows nothing.
  describe("a22_nothing_posted", () => {
    const controlMarker = "answer-loop-a22-control-4242-files";
    const nothing = (body: string) =>
      run(`${rig("said_text")}\n${rig("control_question")}\n${rig("control_mark")}\n${rig("control_tool_mark")}\n${rig("a22_nothing_posted")}
${body}`).out.trim();
    // ALX-22's comments with what the control places added: the planner's comment as the tool would
    // post it, and under it a reply in REPLIER's name carrying the loop's mark.
    const placed = (replier: string) =>
      `placed=$(jq -c --arg m ${shq(controlMarker)} --arg tool "$(control_tool_mark A22)" --arg s ${shq(replier)} \\
  --arg body "Placed by the control of A22 in the mentioned session's name, as the loop's answer to the comment would stand: $(control_mark A22)" \\
  '. + [{id: "comment-230", author: {id: "session-planner", kind: "session"}, reply_to: null, body: ($m + "\\n\\n" + $tool)},
    {id: "comment-231", author: {id: $s, kind: "session"}, reply_to: "comment-230", body: $body}]' \\
  <<<"$(dispatch_get issues/ALX-22/comments)")`;

    test("holds over the comment the planner posted when the mentioned session wrote no reply under it", () => {
      expect(
        nothing(
          "a22_nothing_posted ALX-22 answer-loop-a22-4242-files session-tester-old && echo quiet || echo posted"
        )
      ).toBe("quiet");
    });

    test("fails on the comment and the reply A22's control places, and holds with that reply in another session's name", () => {
      const out = nothing(`${placed("session-tester-old")}
one_tool_marked_comment_by "$(issue_comments_in "$placed" ${controlMarker})" session-planner && echo "the placed comment is the tool's"
a22_nothing_posted ALX-22 ${controlMarker} session-tester-old "$placed" && echo quiet || echo "posted: $read_said"`);
      expect(out).toContain("the placed comment is the tool's");
      expect(out).toContain(
        "posted: a reply of session-tester-old to comment-230 on ALX-22: Placed by the control of A22 in the mentioned session's name, as the loop's answer to the comment would stand: <!-- legion-answer:c0de424222 -->"
      );
      // The reply in another session's name is no answer of the mentioned session's.
      expect(
        nothing(`${placed("session-planner")}
a22_nothing_posted ALX-22 ${controlMarker} session-tester-old "$placed" && echo quiet || echo posted`)
      ).toBe("quiet");
      // The comments are read from Dispatch where none are given.
      expect(
        nothing(`${placed("session-tester-old")}
dispatch_get() { printf '%s\\n' "$placed"; }
a22_nothing_posted ALX-22 ${controlMarker} session-tester-old && echo quiet || echo posted`)
      ).toBe("posted");
    });

    test("shows nothing where no comment holds the marker, or the issue answers none", () => {
      expect(
        nothing(
          `a22_nothing_posted ALX-22 ${controlMarker} session-tester-old && echo quiet || echo "posted: $read_said"`
        )
      ).toBe(
        `posted: a reply of session-tester-old to (no comment holding ${controlMarker}) on ALX-22: none`
      );
      expect(
        nothing(
          "a22_nothing_posted ALX-404 answer-loop-a22-4242-files session-tester-old && echo quiet || echo posted"
        )
      ).toBe("posted");
    });
  });

  // The part of A7's forwarded leg and A18's resume leg that the loop posts nothing: no reply to the
  // question reached the asker. Each control places one on the asker's topic in reply to its own
  // question, carrying the loop's mark, and the read fails on it. No event is no send, and shows
  // nothing.
  test("nothing_posted_to fails on the reply A7's and A18's controls place on the asker's topic", () => {
    const evidenceDir = join(dir, "a18-evidence");
    mkdirSync(evidenceDir, { recursive: true });
    const nothing = (event: string) =>
      run(`${rig("control_question")}\n${rig("control_mark")}\n${rig("nothing_posted_to")}
evidence=${shq(evidenceDir)}
jq -cn --arg t "In Reply To: event-a18"$'\\n'"Message:"$'\\n'"Placed by the control of A18, a reply to the question as the loop's would stand. $(control_mark A18)"$'\\n\\n'"Topic: notifications.agent.asker-session" \\
  '{at: "2026-11-24T12:00:00.000Z", session: "asker-session", text: $t}' >"$evidence/inbox.jsonl"
nothing_posted_to ${event} && echo quiet || echo "posted: $read_said"`).out.trim();
    expect(nothing("event-never")).toBe("quiet");
    expect(nothing("event-a18")).toBe("posted: replies on the asker's topic to event-a18: 1");
    expect(nothing("''")).toBe("posted: replies on the asker's topic to (no event): 0");
  });

  // A6's second leg's part that the loop passes the decision to nobody but the running tree's
  // architect: no agent-decision notice of the reply at the controller stand-in. Its control places
  // one there, as control_notice writes it, and the read fails on it, as on a notice the loop
  // passed itself. No reply names no decision, and shows nothing.
  test("a6_nothing_posted fails on the notice A6's control places at the controller stand-in", () => {
    const evidenceDir = join(dir, "a6-evidence");
    mkdirSync(evidenceDir, { recursive: true });
    const nothing = (comment: string, inbox = evidenceDir) =>
      run(`${rig("control_question")}\n${rig("control_mark")}\n${rig("control_notice")}\n${rig("a6_nothing_posted")}
session=\${controller_sessions[$store]}
jq -cn --arg s "$session" --arg t "Message:"$'\\n'"$(control_notice comment-61 A6)"$'\\n\\n'"Topic: notifications.agent.$session" \\
  '{at: "2026-11-24T12:00:00.000Z", session: $s, text: $t}' >${shq(join(evidenceDir, "inbox.jsonl"))}
evidence=${shq(inbox)}
a6_nothing_posted ${comment} && echo quiet || echo "posted: $read_said"`).out.trim();
    expect(nothing("comment-60")).toBe("quiet");
    expect(nothing("comment-61")).toBe(
      "posted: agent-decision notices holding comment-61 at the controller stand-in: 1"
    );
    // The run's own fixture: the loop's notice of comment-77 at the controller stand-in.
    expect(nothing("comment-77", evidence)).toBe(
      "posted: agent-decision notices holding comment-77 at the controller stand-in: 1"
    );
    expect(nothing("''")).toBe(
      "posted: agent-decision notices holding (no reply) at the controller stand-in: 0"
    );
  });

  // A17's leak-guard leg's part that the refused comment was never written: no comment on the
  // implementer's pull request carries the run's refusal marker. Its control places one there as the
  // implement App, a17_control_comment its body, and the read fails on it. A listing nobody could
  // read shows nothing.
  describe("a17_nothing_written", () => {
    const nothing = (body: string) =>
      run(`${rig("control_question")}\n${rig("control_mark")}\n${rigVariable("leak_marker")}\n${rig("a17_control_comment")}\n${rig("a17_nothing_written")}
agent[files:implementer.pr]=41
${body}`).out.trim();
    // Pull request 41's comments with the one A17's control places added, as GitHub lists it.
    const placed = `placed=$(jq -c --arg body "$(a17_control_comment)" '. + [{id: 9010, user: {login: "example-implement[bot]"}, body: $body}]' <<<"$(pr_comment_listing 41)")`;

    test("holds over the pull request's comments, none of which carries the refusal marker", () => {
      expect(nothing(`a17_nothing_written && echo quiet || echo written`)).toBe("quiet");
      expect(
        nothing(`a17_nothing_written "$(pr_comment_listing 45)" && echo quiet || echo written`)
      ).toBe("quiet");
    });

    test("fails on the comment A17's control places, given or read now", () => {
      const out = nothing(`${placed}
jq -r '.[-1].body' <<<"$placed"
a17_nothing_written "$placed" && echo quiet || echo "written: $read_said"`);
      expect(out).toContain(
        "Placed by the control of A17 as the implement App, as the comment the leak guard refused would stand had it been written: answer-loop-leak-4242 <!-- legion-answer:c0de424217 -->"
      );
      expect(out).toContain("written: comments on #41 holding answer-loop-leak-4242: [9010]");
      expect(
        nothing(`${placed}
smoke_gh() { printf '%s\\n' "$placed"; }
a17_nothing_written && echo quiet || echo written`)
      ).toBe("written");
    });

    test("shows nothing where GitHub answered no listing", () => {
      expect(
        nothing(`agent[files:implementer.pr]=42
a17_nothing_written && echo quiet || echo "written: $read_said"`)
      ).toBe("written: comments on #42 holding answer-loop-leak-4242: no listing at all");
      expect(
        nothing(`smoke_gh() { return 1; }
a17_nothing_written && echo quiet || echo "written: $read_said"`)
      ).toBe("written: comments on #41 holding answer-loop-leak-4242: no listing at all");
    });
  });

  test("tree_is_live reads held as the phase itself, not what the issue was held from", () => {
    const held = `'{"admission":{"trees":["ALX-1"]},"issues":{"ALX-1":{"phase":"held","heldFrom":"implementing"}}}'`;
    const lingering = `'{"admission":{"trees":[]},"issues":{"ALX-1":{"phase":"held","heldFrom":"implementing"}}}'`;
    const running = `'{"admission":{"trees":["ALX-1"]},"issues":{"ALX-1":{"phase":"implementing"}}}'`;
    // tree_is_live takes phases alone: a held root stands at `held`, never at the phase it was held
    // from, wherever `held` stands among its arguments and whatever phase comes before it.
    expect(run(`legion_state=${held}; tree_is_live ALX-1 implementing`).code).toBe(1);
    expect(
      run(`legion_state=${held}; tree_is_live ALX-1 implementing awaiting_children`).code
    ).toBe(1);
    expect(run(`legion_state=${held}; tree_is_live ALX-1 held`).code).toBe(0);
    expect(run(`legion_state=${held}; tree_is_live ALX-1 testing held`).code).toBe(0);
    expect(run(`legion_state=${held}; tree_is_live ALX-1 implementing held`).code).toBe(0);
    expect(run(`legion_state=${lingering}; tree_is_live ALX-1 held`).code).toBe(1);
    expect(run(`legion_state=${running}; tree_is_live ALX-1 held implementing`).code).toBe(0);
    expect(run(`legion_state=${running}; tree_is_live ALX-1 held`).code).toBe(1);
  });

  test("tree_is_live can accept more than one phase, but never a root outside the live trees", () => {
    const state = (phase: string, trees = '["ALX-1"]') =>
      `'{"admission":{"trees":${trees}},"issues":{"ALX-1":{"phase":"${phase}"}}}'`;
    const stands = (phase: string, ...asked: string[]) =>
      run(`legion_state=${state(phase)}; tree_is_live ALX-1 ${asked.join(" ")}`).code;
    expect(stands("awaiting_children", "implementing")).toBe(1);
    expect(stands("awaiting_children", "implementing", "awaiting_children")).toBe(0);
    expect(stands("implementing", "implementing", "awaiting_children")).toBe(0);
    // A root in done, and one in a phase the call names none of, stands nowhere.
    expect(stands("done", "implementing", "awaiting_children")).toBe(1);
    expect(stands("testing", "implementing", "awaiting_children")).toBe(1);
    // A root that lingers in awaiting_children outside admission.trees is no live root.
    for (const trees of ["[]", '["ALX-9"]']) {
      expect(
        run(
          `legion_state=${state("awaiting_children", trees)}; tree_is_live ALX-1 implementing awaiting_children`
        ).code
      ).toBe(1);
    }
    expect(run(`legion_state='{}'; tree_is_live ALX-1 implementing awaiting_children`).code).toBe(
      1
    );
  });

  test("A19 and A21 need a live default task in the observed phase and claim, not a phase copy alone", () => {
    const issue = "ALX-11";
    const implementer = {
      id: "default",
      kind: "step",
      state: "held",
      phase: "implementing",
      position: 2,
      claim: "claim-implementer",
    };
    const held = { phase: "held", heldFrom: "implementing", generation: 1, tasks: [implementer] };
    const reviewer = {
      ...implementer,
      state: "running",
      phase: "reviewing",
      position: 4,
      claim: "claim-reviewer",
    };
    const reviewing = { phase: "reviewing", generation: 1, tasks: [reviewer] };
    for (const [row, trees, args, want] of [
      [{ ...held, tasks: [] }, [issue], "implementing 2 claim-implementer held", 1],
      [{ ...held, generation: 2 }, [issue], "implementing 2 claim-implementer held", 1],
      [{ ...held, heldFrom: "testing" }, [issue], "implementing 2 claim-implementer held", 1],
      [held, [issue], "implementing 2 claim-another held", 1],
      [held, [issue], "implementing 2 claim-implementer running", 1],
      [held, [], "implementing 2 claim-implementer held", 1],
      [held, [issue], "implementing 2 claim-implementer held", 0],
      [{ ...reviewing, tasks: [] }, [issue], "reviewing 4 claim-reviewer running", 1],
      [reviewing, [issue], "reviewing 5 claim-reviewer running", 1],
      [reviewing, [issue], "reviewing 4 claim-reviewer running", 0],
    ] as const) {
      const state = shq(JSON.stringify({ admission: { trees }, issues: { [issue]: row } }));
      expect(run(`legion_state=${state}; default_task_is_live ${issue} ${args}`).code).toBe(want);
    }
  });

  test("reply_message prints the message of a reply, and nothing for none", () => {
    const reply = shq(
      "In Reply To: e1\nMessage:\nThe answer.\n\n<!-- legion-answer:ab12 -->\n\nTopic: notifications.agent.s"
    );
    expect(read(`reply_message ${reply}`).text).toBe("The answer.\n\n<!-- legion-answer:ab12 -->");
    expect(read("reply_message ''")).toEqual({ code: 0, text: "" });
    expect(read("inbox_message event-never")).toEqual({ code: 0, text: "" });
  });

  test("inbox_holds reads a marker in what the inbox relayed to one session", () => {
    expect(run("inbox_holds asker-session VIOLET-OTTER-88").code).toBe(0);
    // Another session's relay, a marker nobody relayed, no marker and no inbox hold nothing.
    expect(run("inbox_holds legion-e2eal-controller-4242-files VIOLET-OTTER-88").code).toBe(1);
    expect(run("inbox_holds asker-session never-relayed").code).toBe(1);
    expect(run("inbox_holds asker-session ''").code).toBe(1);
    expect(run("evidence=$empty_evidence; inbox_holds asker-session VIOLET-OTTER-88").code).toBe(1);
    expect(run("evidence=$bare_evidence; inbox_holds asker-session VIOLET-OTTER-88").code).toBe(1);
  });

  test("answered_by reads the session an answer was made in the name of", () => {
    const line = "daemon_log=$tools_log; boot_offset=0; line=$(answered_line f1f1f1f1)";
    expect(run(`${line}; answered_by "$line" session-architect`).code).toBe(0);
    expect(run(`${line}; answered_by "$line" session-planner`).code).toBe(1);
    for (const none of ["''", "null", "'{}'", "'[]'"]) {
      expect(run(`answered_by ${none} session-architect`).code).toBe(1);
    }
  });

  test("comment_reply_in, issue_comments_in and pr_comments_holding read a list already fetched", () => {
    const comments = '"$(dispatch_get issues/ALX-3/comments)"';
    expect(read(`comment_reply_in ${comments} comment-77 session-tester`).text).toBe(
      read("comment_reply_by ALX-3 comment-77 session-tester").text
    );
    expect(read(`comment_reply_in ${comments} comment-77 session-architect`).code).not.toBe(0);
    expect(read("comment_reply_in '' comment-77 session-tester").code).not.toBe(0);
    expect(read("comment_reply_in null comment-77 session-tester").code).not.toBe(0);
    const listing = "listing=$(pr_comment_listing 43)";
    expect(
      read(`${listing}; pr_comments_holding "$listing" answer-loop-a17-4242-files | jq length`).text
    ).toBe("2");
    expect(read(`${listing}; pr_comments_holding "$listing" never-marked`).text).toBe("[]");
    expect(read("pr_comments_holding null marker")).toEqual({ code: 0, text: "[]" });
    expect(read("pr_comments_holding '' marker")).toEqual({ code: 0, text: "[]" });
  });

  test("a13_differs names the captures that differ from the base commit's, and a13_files lists the six", () => {
    expect(read(`echo \${#a13_files[@]}`).text).toBe("6");
    // The files a13_same rejects, in the order of a13_files: what a13_differs prints, each followed
    // by a space.
    const files = [
      "send.status",
      "send.body",
      "publish.status",
      "publish.body",
      "dispatch-session.json",
      "dispatch-role.json",
    ];
    const rejected = (setup: string, side = "") =>
      files.filter((file) => run(`${setup}; a13_same ${file} ${side}`).code !== 0);
    const differs = (setup: string, side = "") => {
      const printed = read(`${setup}; a13_differs ${side}`);
      expect(printed.code).toBe(0);
      return printed.text.split(" ").filter((file) => file !== "");
    };
    for (const setup of [
      "true",
      "evidence=$presence_evidence",
      "evidence=$empty_evidence",
      "evidence=$bare_evidence",
    ]) {
      expect(differs(setup)).toEqual(rejected(setup));
    }
    expect(differs("evidence=$control_evidence", "control")).toEqual(
      rejected("evidence=$control_evidence", "control")
    );
    for (const file of ["publish.body", "dispatch-session.json"]) {
      expect(differs("evidence=$presence_evidence")).toContain(file);
    }
    expect(differs("evidence=$control_evidence", "control")).toContain("send.body");
    // A capture that is missing differs: all six of a probe that wrote none.
    expect(differs("evidence=$bare_evidence")).toEqual(files);
  });
});

// A control row reads PASS when its row's read fails over a message of its own with answers
// removed, and a read fails as surely over a listing nobody could read, or one that holds nothing,
// as over the control's own message or placement. Each control reads that listing once, counts the
// read's failure only where the listing shows what the control sent or placed (control_seen,
// listing_fault), and hands the same listing to the read. Each control below is run over a listing
// that is missing, one that is empty and, where the control sent or placed something there, one
// that lacks it: each reads FAIL. Over a listing that holds it, with the read failing there, the
// control reads PASS.
host.describe(
  "a control counts a read's failure only over the listing that shows what it sent or placed",
  () => {
    /** The rig's own control functions, with record_result printing the verdict it records. */
    const controls = `declare -A control=()
${rig("read_failed")}
${rig("control_not_taken")}
${rig("control_sent")}
${rig("control_seen")}
${rig("control_unseen")}
${rig("control_inbox_seen")}
${rig("control_log_seen")}
${rig("control_result")}
${rig("control_question")}
${rig("control_mark")}
${rig("said_text")}
record_result() { printf 'RESULT %s %s: %s\\n' "$1" "$2" "$3"; }`;
    /** The line control_result records for ROW once BODY ran: `<row> control PASS|FAIL: …`. */
    const verdict = (row: string, body: string): string => {
      const result = run(`${controls}\n${body}\ncontrol_result ${row}`);
      const line = result.out.split("\n").find((printed) => printed.startsWith("RESULT "));
      if (line === undefined) throw new Error(`no verdict for ${row}: ${result.err}`);
      return line.slice("RESULT ".length);
    };
    /** An evidence directory of one case's own: its inbox holds INBOX's lines, and null is no inbox. */
    const caseEvidence = (name: string, inbox: string[] | null): string => {
      const path = join(dir, `control-${name}`);
      mkdirSync(path, { recursive: true });
      if (inbox !== null) {
        writeFileSync(join(path, "inbox.jsonl"), inbox.map((line) => `${line}\n`).join(""));
      }
      return path;
    };
    /** A line of the asker's inbox that is no reply to any control's question. */
    const otherLine = JSON.stringify({
      at: "2026-11-24T12:00:00.000Z",
      session: "asker-session",
      text: "In Reply To: event-other\nMessage:\nAnother question's answer.\n\nTopic: notifications.agent.asker-session",
    });
    /** place_inbox_reply as the listener relays it: the reply recorded in the case's inbox. */
    const placeReply = `place_inbox_reply() {
  jq -cn --arg t "In Reply To: $1"$'\\n'"Message:"$'\\n'"$2"$'\\n\\n'"Topic: notifications.agent.asker-session" \\
    '{at: "2026-11-24T12:00:00.000Z", session: "asker-session", text: $t}' >>"$evidence/inbox.jsonl"
}`;
    /** A file whose presence says the control's placement was made, so that a stub reads the listing
     * as it stands before or after it. */
    const placedFlag = (name: string) => join(dir, `control-${name}.placed`);

    test("listing_fault names a listing that is none, an empty one and one lacking what the control placed", () => {
      const fault = (listing: string, args: string) =>
        read(`listing_fault ${shq(listing)} ${args}`);
      for (const none of ["", "null", "not json", '{"message":"Not Found"}']) {
        expect(fault(none, ".")).toEqual({ code: 1, text: "no listing at all" });
      }
      expect(fault("[]", ".")).toEqual({ code: 1, text: "an empty listing" });
      expect(fault('{"replies":[]}', ".replies '.id == value' reply-1")).toEqual({
        code: 1,
        text: "an empty listing",
      });
      expect(fault('{"error":"NOT_FOUND"}', ".replies '.id == value' reply-1")).toEqual({
        code: 1,
        text: "no listing at all",
      });
      const comments = JSON.stringify([{ id: "comment-230" }, { id: "comment-231" }]);
      expect(fault(comments, ". '.id == value' comment-230 comment-231")).toEqual({
        code: 0,
        text: "",
      });
      expect(fault(comments, ". '.id == value' comment-231 comment-232 comment-233")).toEqual({
        code: 1,
        text: "a listing of 2 entries holding no comment-232, no comment-233",
      });
      // GitHub's ids are numbers, read as their digits; an entry the test cannot read matches nothing.
      expect(fault('[{"id":9010}]', ". '(.id | tostring) == value' 9010")).toEqual({
        code: 0,
        text: "",
      });
      const mark = "<!-- legion-answer:c0de424218 -->";
      expect(
        fault(
          `["a string", {"text":"a reply ${mark}"}]`,
          `. '(.text // "") | contains(value)' '${mark}'`
        )
      ).toEqual({ code: 0, text: "" });
      // With no value, a listing of any entry is one the read was handed.
      expect(fault('[{"msg":"daemon started"}]', ".")).toEqual({ code: 0, text: "" });
      expect(fault('[{"text":"x"}]', `. '.text == value' ${"y".repeat(100)}`).text).toBe(
        `a listing of 1 entry holding no ${"y".repeat(79)}…`
      );
    });

    test("control_result reads FAIL for a control whose listing did not show what it sent or placed, however its read ended", () => {
      const fails = `r_fails() { read_said='it fails'; return 1; }`;
      expect(verdict("A9", `${fails}\nread_failed A9 'the read' r_fails`)).toBe(
        "A9 control PASS: with answers removed, the read failed: it fails"
      );
      expect(
        verdict(
          "A9",
          `${fails}\ncontrol_seen A9 'the listing' null . || true\nread_failed A9 'the read' r_fails`
        )
      ).toBe(
        "A9 control FAIL: with answers removed, a listing its read was handed shows nothing of what the control sent or placed there, so that read's failure shows nothing: the listing: no listing at all; the read failed: it fails"
      );
      expect(
        verdict(
          "A9",
          `${fails}\ncontrol_seen A9 'the listing' '[{"id":"c-1"}]' . '.id == value' c-1 || true\nread_failed A9 'the read' r_fails`
        )
      ).toMatch(/^A9 control PASS/);
      expect(
        verdict(
          "A9",
          `control_not_taken A9 'the message' || true\ncontrol_seen A9 'the listing' '[]' . || true`
        )
      ).toBe(
        "A9 control FAIL: with answers removed, the control's message was not all sent, so its read shows nothing: the message was not taken; the listing: an empty listing"
      );
      expect(verdict("A9", "true")).toBe(
        "A9 control FAIL: with answers removed, none of the row's reads ran"
      );
      expect(
        verdict(
          "A9",
          `r_holds() { read_said='it holds'; return 0; }\nread_failed A9 'the read' r_holds`
        )
      ).toBe("A9 control FAIL: with answers removed, the read held: it holds");
    });

    test("the inbox reads judge the inbox a control read once, and read it now where none is given", () => {
      const inbox = "inbox=$(inbox_listing)";
      expect(read(`${inbox}; jq length <<<"$inbox"`).text).toBe("6");
      expect(read("evidence=$bare_evidence; inbox_listing")).toEqual({ code: 0, text: "null" });
      expect(read("evidence=$empty_evidence; inbox_listing")).toEqual({ code: 0, text: "[]" });
      // Given a listing, each reads it and not the file, which is gone.
      const gone = `${inbox}; evidence=$bare_evidence`;
      expect(read(`${gone}; inbox_replies event-two "$inbox"`).text).toBe("2");
      expect(read(`${gone}; inbox_reply event-one "$inbox"`).text).toContain("VIOLET-OTTER-88");
      expect(read(`${gone}; controller_notices agent-decision comment-77 "$inbox"`).text).toBe("1");
      expect(
        read(`${gone}; store=postgres; controller_notices agent-decision comment-78 "$inbox"`).text
      ).toBe("1");
      expect(run(`${gone}; inbox_holds asker-session VIOLET-OTTER-88 "$inbox"`).code).toBe(0);
      expect(run(`${gone}; no_reply_to event-one "$inbox"`).code).toBe(1);
      // A listing that is none holds no reply.
      expect(read("inbox_replies event-one null")).toEqual({ code: 0, text: "0" });
      expect(read("controller_notices agent-decision comment-77 null")).toEqual({
        code: 0,
        text: "0",
      });
      expect(run("inbox_reply event-one null").code).not.toBe(0);
      expect(run("no_reply_to event-one null").code).toBe(0);
      // The inbox the control read once is what each judges: the file is gone, and `null` is no reply.
      expect(read(`${gone}; replied_with_keys event-one architect-decision "$inbox"`)).toEqual({
        code: 0,
        text: "",
      });
      expect(read(`${gone}; replied_with_keys event-two architect-decision "$inbox"`)).toEqual({
        code: 1,
        text: "write-through",
      });
      expect(read(`${gone}; replied_with_keys event-one architect-decision null`)).toEqual({
        code: 1,
        text: "no reply to event-one",
      });
      expect(read(`${gone}; first_reply_of event-two event-one "$inbox"`).text).toContain(
        "I decided it before I stopped"
      );
      expect(read(`${gone}; first_reply_of event-two event-one null`)).toEqual({
        code: 0,
        text: "",
      });
      expect(read(`${gone}; first_reply_of event-two event-one`)).toEqual({ code: 1, text: "" });
      const kill = (event: string) =>
        run(`${rig("a8_kill_read")}
${gone}
if a8_kill_read ${event} "$inbox"; then echo held; else echo failed; fi
echo "$read_said"`).out;
      expect(kill("event-one")).toBe("held\nreplies on the asker's topic to event-one: 1\n");
      expect(kill("event-two")).toBe("failed\nreplies on the asker's topic to event-two: 2\n");
    });

    test("boot_listing reads this boot's log once, and answers_lines_in counts over it", () => {
      expect(read("boot_listing | jq length").text).toBe(read("boot_log | jq -s length").text);
      expect(read("daemon_log=$empty_log; boot_offset=0; boot_listing")).toEqual({
        code: 0,
        text: "[]",
      });
      expect(read(`daemon_log=${shq(join(dir, "no-such-daemon.log"))}; boot_listing`)).toEqual({
        code: 0,
        text: "null",
      });
      expect(
        read('answers_lines_in "$(boot_listing)" "answers: question" session-architect handed_off')
          .text
      ).toBe(read('answers_lines "answers: question" session-architect handed_off').text);
      expect(read('answers_lines_in null "answers: question"')).toEqual({ code: 0, text: "0" });
    });

    test("the Dispatch reads judge the record or the list a control read once", () => {
      const refused = "dispatch_get() { return 22; }";
      expect(
        read(
          `record=$(dispatch_get asks/ask-1); ${refused}; ask_reply_after ask-1 reply-person session-architect "$record"`
        ).text
      ).toContain("VIOLET-OTTER-88");
      expect(read("ask_reply_after ask-1 reply-person session-architect null").code).not.toBe(0);
      expect(
        read(
          `comments=$(dispatch_get issues/ALX-3/comments); ${refused}; comment_reply_by ALX-3 comment-77 session-tester "$comments"`
        ).text
      ).toContain("VIOLET-OTTER-88");
      expect(
        read('thread=$(comment_record comment-100); thread_replies_in "$thread" session-tester')
          .text
      ).toBe(read("thread_replies_by comment-100 session-tester").text);
      expect(read("thread_replies_in null session-tester")).toEqual({ code: 0, text: "[]" });
      expect(read('delivery_records_in "$(comment_record comment-111)"').text).toBe(
        read("comment_delivery_records comment-111").text
      );
      expect(read("delivery_records_in ''")).toEqual({ code: 0, text: "[]" });
    });

    test("pr_review_listing reads GitHub's reviews once, and reviewer_approvals judges the listing it is given", () => {
      expect(read("pr_review_listing 41 | jq length").text).toBe("3");
      expect(read("pr_review_listing 42")).toEqual({ code: 0, text: "null" });
      expect(read("pr_review_listing 43")).toEqual({ code: 0, text: "[]" });
      expect(read("pr_review_listing 404")).toEqual({ code: 0, text: "null" });
      expect(
        read(
          `reviews=$(pr_review_listing 41); smoke_gh() { return 1; }; reviewer_approvals 41 session-reviewer '' "$reviews" | jq length`
        ).text
      ).toBe(read("reviewer_approvals 41 session-reviewer | jq length").text);
      expect(read("reviewer_approvals 41 session-reviewer '' null")).toEqual({
        code: 0,
        text: "[]",
      });
    });

    // The asker's inbox holds replies alone, never the control's own question: a control whose read
    // looks there for the loop's reply counts it only over an inbox the run recorded and that holds
    // entries.
    /** What a stand-in read says of the listing its Nth argument handed it. */
    const handing = (n: number) => `handed inbox of $(jq length <<<"$${n}")`;
    const inboxControls: { row: string; call: string; body: string }[] = [
      {
        row: "A2",
        call: "control_read_a2",
        body: `control[files:A2.role]=e1; control[files:A2.old]=e2; control[files:A2.pre]=e3; control[files:A2.code]=404
a2_read() { read_said="no reply to $1; ${handing(5)}"; return 1; }`,
      },
      {
        row: "A4",
        call: "control_read_a4",
        body: `control[files:A4.event]=e1
passed_on_read() { read_said="no reply to $2; ${handing(3)}"; return 1; }`,
      },
      {
        row: "A5",
        call: "control_read_a5",
        body: `control[files:A5.event]=e1
passed_on_read() { read_said="no reply to $2; ${handing(3)}"; return 1; }`,
      },
      {
        row: "A9",
        call: "control_resumed_a9",
        body: `control[files:A9.e1]=e1; control[files:A9.e2]=e2; control[files:architect.m]=0
question_text() { printf 'the task\\n'; }
a9_read() { read_said="no reply to $1; ${handing(6)}"; return 1; }`,
      },
      {
        row: "A10",
        call: "control_resumed_a10 architect",
        body: `control[files:A10.e3]=e3; control[files:architect.m]=0
a10_compaction_read() { read_said="no reply to $1; ${handing(4)}"; return 1; }`,
      },
      {
        row: "A10",
        call: "control_resumed_a10 pre_change",
        body: `control[files:A10.e1]=e1; control[files:A10.e2]=e2; control[files:pre_change.m]=0
a10_signed_read() { read_said="no reply to $1; ${handing(5)}"; return 1; }`,
      },
      {
        row: "A10",
        call: "control_resumed_a10 gpt",
        body: `control[files:A10.gpt]='gpt-repository-module:g1 gpt-repository-go:g2'; control[files:gpt.m]=0
a10_gpt_read() { read_said="no reply to $3; handed inbox of $(jq length <<<"\${!#}")"; return 1; }`,
      },
      {
        row: "A12",
        call: "control_window_a12",
        body: `${rig("control_reply_placed")}
${rig("a12_not_posted_read")}
${rig("a12_not_posted")}
asker_session=asker-session
agent[files:planner.session]=session-planner; control_wait=0
a12_stand_in() { :; }
control_ask() { control[files:A12.event]=event-a12; }
soft_wait() { return 0; }
${placeReply}
a12_leg_read() { read_said="no reply to $2; ${handing(3)}"; return 1; }`,
      },
      {
        row: "A15",
        call: "control_read_a15",
        body: `${rig("control_suffix")}
control[files:A15.planner]=e1; control[files:A15.reviewer]=e2
a15_read() { read_said="no reply to $1; ${handing(4)}"; return 1; }`,
      },
      {
        row: "A23",
        call: "control_resumed_a23 architect",
        body: `control[files:A23.event]=e1; control[files:architect.m]=0
a23_search_read() { read_said="no reply to $1; ${handing(5)}"; return 1; }`,
      },
      {
        row: "A23",
        call: "control_window_a23",
        body: `agent[files:planner.session]=session-planner; control_wait=0
a12_stand_in() { :; }
control_ask() { control[files:A23.fourth]=e4; }
soft_wait() { return 1; }
a23_fourth_read() { read_said="no reply to $1; ${handing(2)}"; return 1; }`,
      },
    ];
    for (const [n, control] of inboxControls.entries()) {
      test(`${control.call} counts its read only over an inbox the run recorded and that holds entries, and hands that inbox to the read`, () => {
        const [name] = control.call.split(" ");
        if (!name) throw new Error(`No function name in ${control.row}'s control call`);
        const body = (evidenceDir: string) =>
          `${rig(name)}\n${control.body}\nevidence=${shq(evidenceDir)}\n${control.call}`;
        expect(verdict(control.row, body(caseEvidence(`inbox-${n}-missing`, null)))).toMatch(
          new RegExp(`^${control.row} control FAIL: .*the inbox, where [^:]*: no listing at all`)
        );
        expect(verdict(control.row, body(caseEvidence(`inbox-${n}-empty`, [])))).toMatch(
          new RegExp(`^${control.row} control FAIL: .*the inbox, where [^:]*: an empty listing`)
        );
        const held = verdict(control.row, body(caseEvidence(`inbox-${n}-held`, [otherLine])));
        expect(held).toMatch(new RegExp(`^${control.row} control PASS: with answers removed, `));
        expect(held).toContain("handed inbox of 1");
      });
    }

    // A daemon with answers removed writes no line of the control's question: a control whose read
    // looks in this boot's log counts it only over a log that was read and holds entries.
    const logControls: { row: string; call: string; body: string }[] = [
      {
        row: "A7",
        call: "control_replay_a7",
        body: `agent[files:architect.token]=token-architect; agent[files:architect.session]=session-architect
held_count() { printf '0\\n'; }
hold_at() { :; }
release() { :; }
claims_cmd() { :; }
soft_wait() { return 1; }
control_ask() { control[files:A7.event]=e7; }
control_reply_placed() { :; }
a7_forwarded_read() { read_said="a log of $(jq length <<<"$4") lines handed"; return 1; }`,
      },
      {
        row: "A14",
        call: "control_read_a14",
        body: `a14_read() { read_said="cost lines handed $(grep -c . <<<"$1" || true)"; return 1; }`,
      },
      {
        row: "A23",
        call: "control_read_a23",
        body: `control[files:check]=
a23_tools_leg() { read_said="tools line handed: $(jq -c '.tools // "none"' <<<"\${1:-null}")"; return 1; }`,
      },
    ];
    for (const control of logControls) {
      test(`${control.call} counts its read only over this boot's daemon log holding entries, and hands that log to the read`, () => {
        const body = (log: string) =>
          `${rig(control.call)}\n${control.body}\n${log}\n${control.call}`;
        expect(
          verdict(control.row, body(`daemon_log=${shq(join(dir, "no-such-daemon.log"))}`))
        ).toMatch(
          new RegExp(
            `^${control.row} control FAIL: .*this boot's daemon log, where [^:]*: no listing at all`
          )
        );
        expect(verdict(control.row, body("daemon_log=$empty_log; boot_offset=0"))).toMatch(
          new RegExp(
            `^${control.row} control FAIL: .*this boot's daemon log, where [^:]*: an empty listing`
          )
        );
        const passed = verdict(control.row, body(""));
        expect(passed).toMatch(new RegExp(`^${control.row} control PASS`));
        expect(passed).toContain("handed");
      });
    }

    // A22's and A23's configuration legs are given the tools line of the log the control read once.
    test("control_read_a23 hands its tools leg the tools line of the log it read once", () => {
      const tools = (log: string) =>
        verdict(
          "A23",
          `${rig("control_read_a23")}
control[files:check]=
a23_tools_leg() { read_said="tools line handed: $(jq -c '.tools // "none"' <<<"\${1:-null}")"; return 1; }
${log}
control_read_a23`
        );
      expect(tools("daemon_log=$tools_log; boot_offset=0")).toMatch(
        /^A23 control PASS: .*tools line handed: \["gh","dispatch","web_search"\]/
      );
      expect(tools("")).toMatch(/^A23 control PASS: .*tools line handed: "none"/);
      expect(tools("daemon_log=$empty_log; boot_offset=0")).toMatch(
        /^A23 control FAIL: .*this boot's daemon log, where [^:]*: an empty listing/
      );
    });

    test("control_read_a1 counts A1's read only over the ask's thread holding the control's reply, and hands it that thread", () => {
      const a1 = (record: string) =>
        verdict(
          "A1",
          `${rig("control_read_a1")}
agent[files:a1.ask]=ask-1
control[files:A1.comment]=reply-person
control[files:A1.panes]=0
dispatch_get() { ${record}; }
a1_read() { read_said="the thread it was handed: $(jq -c '[.replies[]?.id]' <<<"$4")"; return 1; }
control_read_a1`
        );
      expect(a1("return 22")).toMatch(
        /^A1 control FAIL: .*ask ask-1's thread, where its read looks for the architect's reply: no listing at all/
      );
      expect(a1(`printf '{"replies":[]}\\n'`)).toMatch(/^A1 control FAIL: .*: an empty listing/);
      expect(a1(`printf '{"replies":[{"id":"reply-other"}]}\\n'`)).toMatch(
        /^A1 control FAIL: .*: a listing of 1 entry holding no reply-person/
      );
      expect(a1(`printf '{"replies":[{"id":"reply-person"}]}\\n'`)).toBe(
        `A1 control PASS: with answers removed, A1's read failed: the thread it was handed: ["reply-person"]`
      );
    });

    test("control_read_a3 counts A3's read only over the issue's comments holding its mention and the person's messages holding its message", () => {
      const fixture = `jq -ce --arg p "$1" '.[$p]' "$fixtures/dispatch.json"`;
      const message = `printf '[{"message":{"body":"the control message"},"replies":[]}]\\n'`;
      const a3 = (comments: string, messages: string) =>
        verdict(
          "A3",
          `${rig("control_read_a3")}
${rig("message_listing")}
agent[files:tester.issue]=ALX-3
agent[files:tester.session]=session-tester
control[files:A3.comment]=comment-77
control[files:A3.body]='the control message'
dispatch_get() { ${comments}; }
dispatch_human() { ${messages}; }
a3_read() { read_said="handed comments $(jq -c '[.[]?.id]' <<<"$5") and messages $(jq -c '[.[]?.message.body]' <<<"$6")"; return 1; }
control_read_a3`
        );
      expect(a3("return 22", message)).toMatch(
        /^A3 control FAIL: .*ALX-3's comments, where its read looks for the tester's reply to the control's mention: no listing at all/
      );
      expect(a3(`printf '[]\\n'`, message)).toMatch(/^A3 control FAIL: .*: an empty listing/);
      expect(a3(`printf '[{"id":"comment-78"}]\\n'`, message)).toMatch(
        /^A3 control FAIL: .*: a listing of 1 entry holding no comment-77/
      );
      expect(a3(fixture, "return 22")).toMatch(
        /^A3 control FAIL: .*the proof person's messages to session-tester, where [^:]*: no listing at all/
      );
      expect(a3(fixture, `printf '[]\\n'`)).toMatch(/^A3 control FAIL: .*: an empty listing/);
      expect(a3(fixture, `printf '[{"message":{"body":"another message"}}]\\n'`)).toMatch(
        /^A3 control FAIL: .*: a listing of 1 entry holding no the control message/
      );
      expect(a3(fixture, message)).toBe(
        `A3 control PASS: with answers removed, A3's read failed: handed comments ["comment-77","comment-78","comment-79"] and messages ["the control message"]`
      );
    });

    // A6: each leg's ask thread must hold the control's reply, and the inbox the notice the control
    // places at the controller stand-in, which the second leg's part that the decision reached the
    // controller not at all must then read.
    test("control_read_a6 counts each leg only over its ask's thread holding the control's reply, and the nothing-posted part only over an inbox holding the placed notice", () => {
      const a6 = (
        name: string,
        inbox: string[] | null,
        options: { record?: string; placed?: boolean } = {}
      ) =>
        verdict(
          "A6",
          `${rig("control_read_a6")}
${rig("control_notice")}
${rig("a6_nothing_posted")}
evidence=${shq(caseEvidence(`a6-${name}`, inbox))}
agent[files:a6.leg2]=1
control[files:A6.ask1]=ask-1; control[files:A6.comment1]=reply-person
control[files:A6.ask2]=ask-3; control[files:A6.comment2]=reply-control
dispatch_get() { ${options.record ?? `jq -ce --arg p "$1" '.[$p]' "$fixtures/dispatch.json"`}; }
decide_and_ask_read() { read_said="the leg over $(jq -c '[.replies[]?.id]' <<<"$6")"; return 1; }
place_controller_notice() {
  ${
    options.placed === false
      ? "return 0"
      : `local session=\${controller_sessions[$store]}
  jq -cn --arg s "$session" --arg t "Message:"$'\\n'"$(control_notice "$1" "$2")"$'\\n\\n'"Topic: notifications.agent.$session" '{at: "2026-11-24T12:00:00.000Z", session: $s, text: $t}' >>"$evidence/inbox.jsonl"`
  }
}
control_read_a6`
        );
      const held = a6("held", [otherLine]);
      expect(held).toMatch(/^A6 control PASS: /);
      expect(held).toContain(
        `the leg over ["reply-a1","answer-a1","reply-control"]; with an agent-decision notice of reply-control`
      );
      expect(held).toContain(
        "failed: agent-decision notices holding reply-control at the controller stand-in: 1"
      );
      expect(a6("no-thread", [otherLine], { record: "return 22" })).toMatch(
        /^A6 control FAIL: .*ask ask-1's thread, where its first leg's read looks for the tester's reply: no listing at all/
      );
      expect(a6("missing", null, { placed: false })).toMatch(
        /^A6 control FAIL: .*the inbox, where that part's read looks for the controller's notices: no listing at all/
      );
      expect(a6("empty", [], { placed: false })).toMatch(
        /^A6 control FAIL: .*notices: an empty listing/
      );
      expect(a6("lacking", [otherLine], { placed: false })).toMatch(
        /^A6 control FAIL: .*notices: a listing of 1 entry holding no <!-- legion-answer:c0de42426 -->/
      );
    });

    test("control_read_a7 counts the running-agent leg's read only over row A1's thread holding A1's reply", () => {
      const a7 = (record: string) =>
        verdict(
          "A7",
          `${rig("control_read_a7")}
${rig("a7_loop_posted_nothing")}
agent[files:a1.ask]=ask-1; agent[files:a1.comment]=reply-person; agent[files:architect.session]=session-architect
dispatch_get() { ${record}; }
control_read_a7`
        );
      expect(a7(`jq -ce --arg p "$1" '.[$p]' "$fixtures/dispatch.json"`)).toMatch(
        /^A7 control PASS: .*failed: the loop's mark in what the thread holds: a1a1a1a1b2b2b2b2/
      );
      expect(a7("return 22")).toMatch(
        /^A7 control FAIL: .*ask ask-1's thread, row A1's, where its read looks for the loop's answer: no listing at all/
      );
      expect(a7(`printf '{"replies":[]}\\n'`)).toMatch(/^A7 control FAIL: .*: an empty listing/);
      expect(a7(`printf '{"replies":[{"id":"reply-other"}]}\\n'`)).toMatch(
        /^A7 control FAIL: .*: a listing of 1 entry holding no reply-person/
      );
    });

    test("A7 post-write control needs the known comment and rejects any control write", () => {
      const baseline = { id: 81, body: "answer-loop-a7-4242-files" };
      const controlMarker = "answer-loop-a7-control-4242-files";
      const a7 = (listing: unknown) =>
        verdict(
          "A7",
          `${rig("control_window_a7")}
agent[files:a7.accepted_comment]=81
agent[files:implementer.pr]=123
agent[files:implementer.session]=session-implementer
control[files:A7.accepted_marker]=${shq(controlMarker)}
implement_app_login='legion-implementer[bot]'
smoke_gh() { printf '%s\\n' ${shq(JSON.stringify(listing))}; }
control_window_a7 || true`
        );
      expect(a7(null)).toMatch(/^A7 control FAIL: .*no listing at all/);
      expect(a7([])).toMatch(/^A7 control FAIL: .*an empty listing/);
      expect(a7([{ id: 82, body: "other" }])).toMatch(/^A7 control FAIL: .*holding no 81/);
      expect(a7([baseline])).toMatch(/^A7 control PASS: .*accepted comment before resume/);
      expect(
        a7([baseline, { id: 82, body: controlMarker }, { id: 83, body: controlMarker }])
      ).toMatch(/^A7 control FAIL: .*control marker/);
    });

    // A7's forwarded question, A12's reply out of form and A18's resume leg: the control places a reply
    // carrying its mark on the asker's topic, and the row's read that nothing was posted is run over
    // the inbox read once after it.
    for (const [row, read, said] of [
      ["A7", "nothing_posted_to", "replies on the asker's topic to event-placed: 1"],
      [
        "A12",
        "a12_not_posted_read",
        "the reply to event-placed on the asker's topic: In Reply To: event-placed",
      ],
      ["A18", "nothing_posted_to", "replies on the asker's topic to event-placed: 1"],
    ] satisfies [string, string, string][]) {
      test(`control_reply_placed counts ${row}'s ${read} only over an inbox holding the placed reply`, () => {
        const placed = (name: string, inbox: string[] | null, place = placeReply) =>
          verdict(
            row,
            `${rig("control_reply_placed")}
${rig(read)}
${row === "A12" ? rig("a12_not_posted") : ""}
evidence=${shq(caseEvidence(`placed-${row}-${name}`, inbox))}
asker_session=asker-session
soft_wait() { return 0; }
${place}
control_reply_placed ${row} event-placed "not the reply form (placed by the control of ${row}) $(control_mark ${row})" 'its read that nothing was posted' ${read}`
          );
        expect(placed("held", [otherLine])).toBe(
          `${row} control PASS: with answers removed, its read that nothing was posted failed: ${said}${row === "A12" ? ` Message: not the reply form (placed by the control of A12) <!-- legion-answer:c0de424212 -->  Topic: notifications.agent.asker-session ` : ""}`
        );
        const unrecorded = "place_inbox_reply() { return 0; }";
        const mark = `<!-- legion-answer:c0de4242${row.slice(1)} -->`;
        expect(placed("missing", null, unrecorded)).toMatch(
          new RegExp(
            `^${row} control FAIL: .*the inbox, where that read looks for a reply to event-placed: no listing at all`
          )
        );
        expect(placed("empty", [], unrecorded)).toMatch(
          new RegExp(`^${row} control FAIL: .*: an empty listing`)
        );
        expect(placed("lacking", [otherLine], unrecorded)).toContain(
          `: a listing of 1 entry holding no ${mark}`
        );
        expect(placed("refused", [otherLine], "place_inbox_reply() { return 1; }")).toMatch(
          new RegExp(
            `^${row} control FAIL: with answers removed, the control's message was not all sent`
          )
        );
      });
    }

    // A8's control reads the daemon's log twice. Before it has placed a line in it, it runs the first
    // part of the resolution and notice legs, that the hand-off was taken for no question, alone
    // (a8_taken_read) over that listing. Then it places a line of each leg's session in the log; its
    // parts that say the loop answers nothing are run over the log read again, and count only where
    // it holds all four lines: the replaced tester's, the architect's, the pre-change reviewer's (the
    // resolution leg) and the planner's (the notice leg, `received`, which the third leg's count of
    // the planner's posted answers leaves out).
    describe("control_read_a8 reads the log before and after it places its four lines", () => {
      const entry = (fields: Record<string, unknown>) =>
        `${JSON.stringify({ time: "2026-11-24T12:00:00.000Z", level: "INFO", ...fields })}\n`;
      const boot = entry({ msg: "daemon started" });
      const taken = (session: string, because: string) =>
        entry({
          msg: "answers: hand-off is no question; not answered",
          event: "dispatch-81",
          session,
          because,
        });
      const resolved = taken(
        "session-reviewer",
        "a ask.resolved event, which asks the agent nothing"
      );
      const noticed = taken("session-planner", "the daemon's own post");
      const sessions = [
        "session-tester-old",
        "session-architect",
        "session-reviewer",
        "session-planner",
      ];
      /** The control over LOG, placing a line only for each of PLACE's sessions, and reading STUBS first. */
      const a8 = (
        name: string,
        log: string | null,
        place: string[],
        inbox: string[] | null = [otherLine],
        stubs = ""
      ) => {
        const logFile = join(dir, `control-a8-${name}.log`);
        if (log !== null) writeFileSync(logFile, log);
        return verdict(
          "A8",
          `${rig("control_read_a8")}
${rig("a8_own_unanswered_read")}
${rig("a8_edit_unanswered_read")}
${rig("a8_taken_read")}
${rig("a8_untaken_read")}
${rig("a8_skipped_count_in")}
${rig("a8_question_count_in")}
${rigVariable("a8_resolved_because")}
${rigVariable("a8_notice_because")}
${rig("place_log_line").replace("place_log_line()", "place_real()")}
placeable=${shq(place.join(" "))}
place_log_line() { case " $placeable " in *" $1 "*) place_real "$@" ;; esac; }
daemon_log=${shq(logFile)}; boot_offset=0
fixture_evidence=$evidence
evidence=${shq(caseEvidence(`a8-${name}`, inbox))}
cp "$fixture_evidence/model-calls.jsonl" "$evidence/model-calls.jsonl"
agent[files:tester_old.session]=session-tester-old; agent[files:architect.session]=session-architect; agent[files:planner.session]=session-planner
agent[files:pre_change.session]=session-reviewer
control[files:A8.stored]=0; control[files:A8.sent]='200 event-a8'; control[files:A8.posted]=0; control[files:A8.handed]=0
control[files:A8.appended]=0; control[files:A8.own]=0; control[files:A8.edit]=0; control[files:A8.refused]=0
control[files:A8.resolved_skipped]=0; control[files:A8.resolved_questions]=0; control[files:A8.notice_skipped]=0; control[files:A8.notice_questions]=0
a8_once_read() { read_said="once, sent $2, ${handing(3)}"; return 1; }
a8_kill_read() { read_said="kill, ${handing(2)}"; return 1; }
a8_own_delivered_read() { read_said=delivered; return 1; }
${stubs}
control_read_a8`
        );
      };
      test("reads PASS where every read failed over the log before the placement and over the four lines placed", () => {
        const held = a8("held", boot, sessions);
        expect(held).toMatch(/^A8 control PASS: /);
        // Its first two legs are handed the inbox it read once, after their own arguments.
        expect(held).toContain("A8's first leg failed: once, sent 200 event-a8, handed inbox of 1");
        expect(held).toContain("A8's second leg failed: kill, handed inbox of 1");
        expect(held).toContain("failed: questions for the replaced tester 0 → 1, answers of it 0");
        expect(held).toContain("failed: questions for the architect 0 → 1");
        expect(held).toContain(
          `A8's resolution leg's part that the hand-off was taken for no question, alone, over the log before the control placed a line in it failed: taken for no question as "a ask.resolved event, which asks the agent nothing" 0 → 0`
        );
        expect(held).toContain(
          "A8's read that the loop answers no resolution failed: this boot's log: 5 lines; questions of the pre_change's session session-reviewer 0 → 1"
        );
        expect(held).toContain(
          `A8's notice leg's part that the hand-off was taken for no question, alone, over the log before the control placed a line in it failed: taken for no question as "the daemon's own post" 0 → 0`
        );
        expect(held).toContain(
          "A8's read that the loop answers no notice failed: this boot's log: 5 lines; questions of the planner's session session-planner 0 → 1"
        );
      });
      // The placed lines fail every part that says the loop took no question, whatever the daemon did;
      // a daemon that took the hand-off for no question shows only in the first part, run alone.
      test("reads FAIL where the log holds the taken line and the placed line, the first part alone having held", () => {
        const both = a8("both", boot + resolved + noticed, sessions);
        expect(both).toMatch(/^A8 control FAIL: with answers removed, /);
        expect(both).toContain(
          `over the log before the control placed a line in it held: taken for no question as "a ask.resolved event, which asks the agent nothing" 0 → 1`
        );
        expect(both).toContain(
          `over the log before the control placed a line in it held: taken for no question as "the daemon's own post" 0 → 1`
        );
        expect(both).toContain("A8's read that the loop answers no resolution failed: ");
        expect(both).toContain("A8's read that the loop answers no notice failed: ");
        const resolutionOnly = a8("both-resolution", boot + resolved, sessions);
        expect(resolutionOnly).toMatch(/^A8 control FAIL: /);
        expect(resolutionOnly).toContain(
          "A8's resolution leg's part that the hand-off was taken for no question, alone, over the log before the control placed a line in it held: "
        );
        expect(resolutionOnly).toContain(
          "A8's notice leg's part that the hand-off was taken for no question, alone, over the log before the control placed a line in it failed: "
        );
      });
      test("reads the first part over the log no line was placed in, and the others over the log with the four", () => {
        const placedLines = `jq '[.[] | select(has("placed_by"))] | length'`;
        const out = a8(
          "handed",
          boot,
          sessions,
          [otherLine],
          `a8_taken_read() { read_said="taken read handed $(${placedLines} <<<"$4") placed lines"; return 1; }
a8_untaken_read() { read_said="untaken read handed $(${placedLines} <<<"$3") placed lines"; return 1; }`
        );
        expect(out).toMatch(/^A8 control PASS: /);
        expect(out.match(/ taken read handed 0 placed lines/g)).toHaveLength(2);
        expect(out.match(/untaken read handed 4 placed lines/g)).toHaveLength(2);
      });
      test("reads FAIL over a log nobody could read and over one that holds nothing", () => {
        expect(a8("missing", null, [])).toMatch(
          /^A8 control FAIL: .*this boot's daemon log, where [^:]*: no listing at all/
        );
        expect(a8("empty", "", [])).toMatch(
          /^A8 control FAIL: .*this boot's daemon log, where [^:]*: an empty listing/
        );
      });
      test("reads FAIL over a log lacking a placed line, and with no inbox", () => {
        expect(a8("lacking", boot, [])).toMatch(
          /^A8 control FAIL: .*: a listing of 1 entry holding no session-tester-old c0de42428, no session-architect c0de42428, no session-reviewer c0de42428, no session-planner c0de42428/
        );
        // The two lines placed before the resolution and notice legs are not enough.
        expect(a8("two", boot, sessions.slice(0, 2))).toMatch(
          /^A8 control FAIL: .*: a listing of 3 entries holding no session-reviewer c0de42428, no session-planner c0de42428/
        );
        expect(a8("no-inbox", boot, sessions, null)).toMatch(
          /^A8 control FAIL: .*the inbox, where its first two legs look for the planner's replies: no listing at all/
        );
      });
    });

    // A17's leak-guard leg: the reviewer found the control reading PASS where GitHub listed nothing
    // after its placement. Each leg counts only over the person's messages holding the control's own,
    // and over a listing of the pull request's comments; the nothing-written part only over the listing
    // read after the placement, holding the placed comment.
    test("control_read_a17 counts the nothing-written part only over a listing holding the comment it placed", () => {
      const before = `jq -c --arg p "repos/$repo/issues/41/comments?per_page=100" '.[$p]' "$fixtures/github.json"`;
      const after = `jq -c --arg body "$(a17_control_comment)" '. + [{id: 9010, user: {login: "example-implement[bot]"}, body: $body}]' <<<"$(${before})"`;
      const messages = `printf '[{"message":{"body":"impl message"}},{"message":{"body":"leak message"}},{"message":{"body":"review message"}}]\\n'`;
      const a17 = (
        name: string,
        options: { before?: string; after?: string; messages?: string; reviewReply?: string } = {}
      ) =>
        verdict(
          "A17",
          `${rig("control_read_a17")}
${rig("message_listing")}
${rig("record_leak_comments")}
${rigVariable("leak_marker")}
${rig("a17_control_comment")}
${rig("a17_nothing_written")}
github_writes=()
root=/nonexistent; work=/nonexistent
agent[files:implementer.pr]=41; agent[files:implementer.session]=session-implementer; agent[files:pre_change.session]=session-reviewer
control[files:A17.marker]=answer-loop-a17-control-4242-files
control[files:A17.impl]='impl message'; control[files:A17.leak]='leak message'; control[files:A17.review]='review message'
flag=${shq(placedFlag(`a17-${name}`))}
dispatch_human() { ${options.messages ?? messages}; }
smoke_gh() { if [ -f "$flag" ]; then ${options.after ?? after}; else ${options.before ?? before}; fi; }
timeout() { touch "$flag"; printf '{"id":9010}\\n'; }
settled_pr_comments() { :; }
a17_impl_read() { read_said=impl; return 1; }
a17_leak_read() { read_said=leak; return 1; }
message_reply_by() { ${options.reviewReply ?? "return 1"}; }
control_read_a17`
        );
      expect(a17("held")).toMatch(
        /^A17 control PASS: .*failed: comments on #41 holding answer-loop-leak-4242: \[9010\]$/
      );
      expect(a17("gone-after", { after: "return 1" })).toMatch(
        /^A17 control FAIL: .*#41's comments as GitHub listed them for that read: no listing at all/
      );
      expect(a17("lacking-after", { after: before })).toMatch(
        /^A17 control FAIL: .*for that read: a listing of 2 entries holding no 9010/
      );
      expect(a17("gone-before", { before: "return 1" })).toMatch(
        /^A17 control FAIL: .*#41's comments as GitHub listed them, where its first two legs look for the implementer's comments: no listing at all/
      );
      expect(a17("empty-before", { before: `printf '[]\\n'` })).toMatch(
        /^A17 control FAIL: .*implementer's comments: an empty listing/
      );
      expect(a17("no-messages", { messages: "return 22" })).toMatch(
        /^A17 control FAIL: .*the proof person's messages to session-implementer, where [^:]*: no listing at all/
      );
      expect(
        a17("lacking-messages", { messages: `printf '[{"message":{"body":"impl message"}}]\\n'` })
      ).toMatch(
        /^A17 control FAIL: .*: a listing of 1 entry holding no leak message; .*: a listing of 1 entry holding no review message/
      );
      expect(a17("answered-reviewer", { reviewReply: "printf 'unexpected reply\\n'" })).toMatch(
        /^A17 control FAIL: .*stopped reviewer answered with the answer loop disabled/
      );
    });

    test("control_read_a18 counts its legs only over a listing of the pull request's comments and an inbox, hands both legs that inbox, and counts its nothing-posted part over the placed reply", () => {
      const a18 = (
        name: string,
        inbox: string[] | null,
        options: { before?: string; place?: string } = {}
      ) =>
        verdict(
          "A18",
          `${rig("control_read_a18")}
${rig("control_reply_placed")}
${rig("nothing_posted_to")}
evidence=${shq(caseEvidence(`a18-${name}`, inbox))}
asker_session=asker-session
github_writes=()
agent[files:implementer.pr]=41
control[files:A18.event]=event-a18; control[files:A18.marker]=answer-loop-a18-control-4242-files
smoke_gh() { ${options.before ?? `jq -ce --arg p "$2" '.[$p]' "$fixtures/github.json"`}; }
soft_wait() { return 0; }
${options.place ?? placeReply}
a18_restart_read() { read_said="restart, ${handing(4)}"; return 1; }
a18_resume_read() { read_said="resume, ${handing(4)}"; return 1; }
control_read_a18`
        );
      const held = a18("held", [otherLine]);
      expect(held).toMatch(
        /^A18 control PASS: .*failed: replies on the asker's topic to event-a18: 1$/
      );
      // Both legs are handed the inbox it read once, after their own arguments.
      expect(held).toContain("A18's restart leg failed: restart, handed inbox of 1");
      expect(held).toContain("A18's resume leg failed: resume, handed inbox of 1");
      expect(a18("gone", [otherLine], { before: "return 1" })).toMatch(
        /^A18 control FAIL: .*#41's comments as GitHub listed them, where both legs look for the implementer's comment: no listing at all/
      );
      expect(a18("empty-listing", [otherLine], { before: `printf '[]\\n'` })).toMatch(
        /^A18 control FAIL: .*implementer's comment: an empty listing/
      );
      const unrecorded = "place_inbox_reply() { return 0; }";
      expect(a18("missing", null, { place: unrecorded })).toMatch(
        /^A18 control FAIL: .*the inbox, where both legs look for the reply to the control's request: no listing at all/
      );
      expect(a18("empty", [], { place: unrecorded })).toMatch(
        /^A18 control FAIL: .*the inbox, where both legs look for the reply to the control's request: an empty listing/
      );
      expect(a18("lacking", [otherLine], { place: unrecorded })).toMatch(
        /^A18 control FAIL: .*: a listing of 1 entry holding no <!-- legion-answer:c0de424218 -->/
      );
    });

    test("control_read_a19 counts A19's read only over GitHub's listing of the pull request's reviews holding some", () => {
      const a19 = (reviews: string) =>
        verdict(
          "A19",
          `${rig("control_read_a19")}
agent[files:a19.number]=41; agent[files:reviewer.session]=session-reviewer; agent[files:a19.issue]=ALX-19
agent[files:a19.head]=0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c
control[files:A19.since]=2026-11-25T00:00:00Z
review_app_login='example-review[bot]'
soft_wait() { return 1; }
smoke_gh() { ${reviews}; }
a19_read() { read_said="handed $(jq -c 'if type == "array" then length else . end' <<<"$6") reviews"; return 1; }
control_read_a19`
        );
      expect(a19(`jq -ce --arg p "$2" '.[$p]' "$fixtures/github.json"`)).toBe(
        "A19 control PASS: with answers removed, A19's read failed: handed 3 reviews"
      );
      expect(a19("return 1")).toMatch(
        /^A19 control FAIL: .*#41's reviews as GitHub listed them, where its read looks for the reviewer's approval: no listing at all/
      );
      expect(a19(`printf '[]\\n'`)).toMatch(/^A19 control FAIL: .*approval: an empty listing/);
    });

    describe("control_read_a20 counts each of A20's reads only over its thread holding the control's replies, and each nothing-posted part over its placed reply", () => {
      const before = `jq -ce --arg p "$1" '.[$p]' "$fixtures/dispatch.json"`;
      const after = `jq -c --arg body "Placed by the control of A20 in the tester's name, as a reply of the loop's would stand: $(control_mark A20)" '.replies += [{id: "comment-106", author: {id: "session-tester", kind: "agent"}, answers: "comment-103", body: $body}]' <<<"$(${before})"`;
      const comment = (
        id: string,
        session: string | null,
        answers: string | null,
        body: string
      ) => ({
        id,
        author:
          session === null ? { id: "user:smoke", kind: "user" } : { id: session, kind: "session" },
        answers,
        body,
      });
      // The thread of two writers, the tester's comment and then the replaced tester's, and the
      // control's reply under the newer; and the thread of the tester's comment and the control's
      // reply under it that asks nothing.
      const writersRecord = {
        comment: { id: "comment-300" },
        replies: [
          comment("comment-301", "session-tester", null, "I ran the rerun after the fix."),
          comment("comment-302", "session-tester-old", null, "I ran the 20 runs before the fix."),
          comment("comment-303", null, "comment-302", "How many of the 20 runs failed?"),
        ],
      };
      const quietRecord = {
        comment: { id: "comment-310" },
        replies: [
          comment("comment-311", "session-tester", null, "The rerun after the fix is done."),
          comment("comment-312", null, "comment-311", "Thank you, that settles it."),
        ],
      };
      const printed = (value: unknown) => `printf '%s\\n' ${shq(JSON.stringify(value))}`;
      const placed = (record: unknown, id: string, under: string) =>
        `jq -c --arg body "Placed by the control of A20 in the tester's name, as a reply of the loop's would stand: $(control_mark A20)" '.replies += [{id: "${id}", author: {id: "session-tester", kind: "session"}, answers: "${under}", body: $body}]' <<<${shq(JSON.stringify(record))}`;
      const a20 = (
        name: string,
        options: {
          before?: string;
          after?: string;
          writers?: string;
          writersAfter?: string;
          quiet?: string;
          quietAfter?: string;
        } = {}
      ) =>
        verdict(
          "A20",
          `${rig("control_read_a20")}
${rig("control_placed_a20")}
${rig("a20_nothing_posted")}
agent[files:a3.comment]=comment-100; agent[files:tester.session]=session-tester; agent[files:tester.issue]=ALX-3
control[files:A20.count]=2; control[files:A20.reply]=comment-102; control[files:A20.control]=comment-103
control[files:A20.skipped]=0; control[files:A20.panes]=0
control[files:A20.writers]='comment-300 comment-301 comment-302'; control[files:A20.wreply]=comment-303; control[files:A20.wskipped]=0
control[files:A20.quiet]='comment-310 comment-311'; control[files:A20.qreply]=comment-312; control[files:A20.qdropped]=0
control[files:A20.qneedle]='(a reply that asks nothing, run 4242, control of A20)'
flag=${shq(placedFlag(`a20-${name}`))}
dispatch_get() {
  case "$1" in
    comments/comment-300) if [ -f "$flag.300" ]; then ${options.writersAfter ?? placed(writersRecord, "comment-305", "comment-303")}; else ${options.writers ?? printed(writersRecord)}; fi ;;
    comments/comment-310) if [ -f "$flag.310" ]; then ${options.quietAfter ?? placed(quietRecord, "comment-313", "comment-312")}; else ${options.quiet ?? printed(quietRecord)}; fi ;;
    *) if [ -f "$flag" ]; then ${options.after ?? after}; else ${options.before ?? before}; fi ;;
  esac
}
place_comment() {
  case "$4" in
    comment-303) touch "$flag.300"; printf 'comment-305\\n' ;;
    comment-312) touch "$flag.310"; printf 'comment-313\\n' ;;
    *) touch "$flag"; printf 'comment-106\\n' ;;
  esac
}
a20_read() { read_said="handed $(jq -c '[.replies[]?.id]' <<<"$7")"; return 1; }
a20_writers_read() { read_said="handed $(jq -c '[.replies[]?.id]' <<<"$4")"; return 1; }
a20_quiet_read() { read_said="handed $(jq -c '[.replies[]?.id]' <<<"$6")"; return 1; }
control_read_a20`
        );
      test("reads PASS where every read failed over its thread and each placed reply", () => {
        const held = a20("held");
        expect(held).toMatch(/^A20 control PASS: /);
        expect(held).toContain(
          `A20's read failed: handed ["comment-101","comment-102","comment-103","comment-104","comment-105"]`
        );
        expect(held).toContain(
          "failed: the tester's reply under comment-103 in the thread of comment-100: Placed by the control of A20"
        );
        expect(held).toContain(
          `A20's two writers' leg failed: handed ["comment-301","comment-302","comment-303"]`
        );
        expect(held).toContain(
          "its read that the tester, the older writer, posts nothing there failed: the tester's reply under comment-303 in the thread of comment-300: Placed by the control of A20"
        );
        expect(held).toContain(
          `A20's leg of a reply that asks nothing failed: handed ["comment-311","comment-312"]`
        );
        expect(held).toContain(
          "its read that the tester posts nothing under a reply that asks nothing failed: the tester's reply under comment-312 in the thread of comment-310: Placed by the control of A20"
        );
      });
      test("reads FAIL over A3's thread nobody could read or lacking the control's replies or the placed reply", () => {
        expect(a20("gone", { before: "return 22" })).toMatch(
          /^A20 control FAIL: .*the thread of comment-100, where its read looks for the tester's replies: no listing at all/
        );
        expect(
          a20("lacking", { before: `printf '{"replies":[{"id":"comment-101"}]}\\n'` })
        ).toMatch(
          /^A20 control FAIL: .*: a listing of 1 entry holding no comment-102, no comment-103/
        );
        expect(a20("gone-after", { after: "return 22" })).toMatch(
          /^A20 control FAIL: .*the thread of comment-100 as that read is handed it: no listing at all/
        );
        expect(a20("lacking-after", { after: before })).toMatch(
          /^A20 control FAIL: .*as that read is handed it: a listing of 5 entries holding no comment-106/
        );
      });
      test("reads FAIL over its two last legs' threads nobody could read, holding nothing, or lacking a comment", () => {
        expect(a20("writers-gone", { writers: "return 22" })).toMatch(
          /^A20 control FAIL: .*the thread of comment-300, where its two writers' leg looks for the replaced tester's answer: no listing at all/
        );
        expect(
          a20("writers-lacking", { writers: printed({ replies: [writersRecord.replies[0]] }) })
        ).toMatch(
          /^A20 control FAIL: .*: a listing of 1 entry holding no comment-302, no comment-303/
        );
        expect(a20("quiet-empty", { quiet: printed({ replies: [] }) })).toMatch(
          /^A20 control FAIL: .*the thread of comment-310, where its leg of a reply that asks nothing looks for the tester's comment and its reply: an empty listing/
        );
        expect(a20("quiet-gone-after", { quietAfter: "return 22" })).toMatch(
          /^A20 control FAIL: .*the thread of comment-310 as that read is handed it: no listing at all/
        );
      });
    });

    test("control_read_a21 counts its reads only over the comments holding its mentions and the placed reply, the mention's record and the inbox", () => {
      const comments = JSON.stringify([
        {
          id: "comment-110",
          author: { id: "user:smoke", kind: "user" },
          reply_to: null,
          body: "@implementer",
        },
        {
          id: "comment-111",
          author: { id: "user:smoke", kind: "user" },
          reply_to: null,
          body: "@reviewer",
        },
      ]);
      const before = `printf '%s\\n' ${shq(comments)}`;
      const after = `jq -c --arg body "Placed by the control of A21 in the failed implementer's name, as a reply of the loop's would stand: $(control_mark A21)" '. + [{id: "comment-113", author: {id: "session-implementer", kind: "session"}, reply_to: "comment-111", body: $body}]' <<<"$(${before})"`;
      // The control's own mention of the merger role as a daemon with answers removed leaves it:
      // kept for nobody, failed `no holder for role`.
      const holder = `printf '%s\\n' '{"comment":{"id":"comment-112","deliveries":[{"target":"role:legion-alx-alx-11-merger","state":"failed","session_id":null,"error":"no holder for role legion-alx-alx-11-merger"}]},"replies":[]}'`;
      // The mention's marker, relayed to the first holder only once A21's read has run: the first
      // holder's leg judges the inbox the control read once, before that read, so even a mention kept
      // `queued` (settled-queued below) reaches no holder there, and the leg fails.
      const late = JSON.stringify({
        at: "2026-11-24T12:00:05.000Z",
        session: "holder-session",
        text: "Message:\n@merger A message for the role's first holder (answer-loop-a21-holder-control-4242-files)\n\nTopic: notifications.role.legion-alx-alx-11-merger",
      });
      const a21 = (
        name: string,
        inbox: string[] | null,
        options: { before?: string; after?: string; holder?: string } = {}
      ) =>
        verdict(
          "A21",
          `${rig("control_read_a21")}
${rig("a21_holder_settled")}
${rig("a21_holder_read")}
${rig("a21_nothing_posted")}
evidence=${shq(caseEvidence(`a21-${name}`, inbox))}
holder_session=holder-session
agent[files:failed_implementer.issue]=ALX-11; agent[files:failed_implementer.session]=session-implementer
control[files:A21.comment]=comment-110; control[files:A21.control]=comment-111; control[files:A21.panes]=1; control[files:A21.role_event]=event-role
control[files:A21.holder]=comment-112; control[files:A21.holder_marker]=answer-loop-a21-holder-control-4242-files
control[files:A21.claim]='{"session_id":"holder-session","topics":["notifications.role.legion-alx-alx-11-merger"]}'
claim_token() { printf 'legion-alx-%s-%s\\n' "\${1,,}" "$2"; }
flag=${shq(placedFlag(`a21-${name}`))}
dispatch_get() {
  case "$1" in
    comments/*) ${options.holder ?? holder} ;;
    *) if [ -f "$flag" ]; then ${options.after ?? after}; else ${options.before ?? before}; fi ;;
  esac
}
place_comment() { touch "$flag"; printf 'comment-113\\n'; }
late=${shq(late)}
a21_read() {
  read_said="handed $(jq -c '[.[]?.id]' <<<"$6") and an inbox of $(jq length <<<"$7")"
  printf '%s\\n' "$late" >>"$evidence/inbox.jsonl"
  return 1
}
control_read_a21`
        );
      const held = a21("held", [otherLine]);
      expect(held).toMatch(/^A21 control PASS: /);
      expect(held).toContain(
        `A21's read failed: handed ["comment-110","comment-111"] and an inbox of 1`
      );
      expect(held).toContain(
        `A21's first holder's leg, over the control's mention of role:legion-alx-alx-11-merger (its delivery records [{"target":"role:legion-alx-alx-11-merger","state":"failed","session_id":null,"error":"no holder for role legion-alx-alx-11-merger"}]), a role its first holder holder-session claimed once the mention settled failed: a mention of role:legion-alx-alx-11-merger`
      );
      expect(held).toContain(
        "settled queued naming no session: no; the first holder holder-session's claim"
      );
      expect(held).toContain("its inbox holds answer-loop-a21-holder-control-4242-files: no");
      expect(held).toContain(
        "failed: the failed implementer's reply to comment-111 on ALX-11: Placed by the control of A21"
      );
      expect(a21("gone", [otherLine], { before: "return 22" })).toMatch(
        /^A21 control FAIL: .*ALX-11's comments, where its read looks for the failed implementer's replies to the control's mentions: no listing at all/
      );
      expect(a21("lacking", [otherLine], { before: `printf '[{"id":"comment-110"}]\\n'` })).toMatch(
        /^A21 control FAIL: .*: a listing of 1 entry holding no comment-111/
      );
      expect(a21("no-record", [otherLine], { holder: "return 22" })).toMatch(
        /^A21 control FAIL: .*the record of the control's mention comment-112, where the first holder's leg reads it kept once its one delivery settled, not pending: no listing at all/
      );
      expect(a21("missing", null)).toMatch(
        /^A21 control FAIL: .*the inbox, where its read looks for the reply to the control's message to the role's topic, and its first holder's leg for the mention's marker: no listing at all/
      );
      expect(a21("empty", [])).toMatch(
        /^A21 control FAIL: .*the inbox, where its read looks for the reply to the control's message to the role's topic, and its first holder's leg for the mention's marker: an empty listing/
      );
      expect(a21("gone-after", [otherLine], { after: "return 22" })).toMatch(
        /^A21 control FAIL: .*ALX-11's comments as that read is handed them: no listing at all/
      );
      expect(a21("lacking-after", [otherLine], { after: before })).toMatch(
        /^A21 control FAIL: .*as that read is handed them: a listing of 2 entries holding no comment-113/
      );
      // A mention whose delivery never left `pending`, a wait for it to settle that timed out, shows
      // nothing of what the first holder's leg reads: the control counts that leg only over a record
      // whose one delivery settled.
      const delivery = (state: string) =>
        `printf '%s\\n' '{"comment":{"id":"comment-112","deliveries":[{"target":"role:legion-alx-alx-11-merger","state":"${state}","session_id":null,"error":null}]},"replies":[]}'`;
      expect(a21("pending", [otherLine], { holder: delivery("pending") })).toMatch(
        /^A21 control FAIL: .*the record of the control's mention comment-112, where the first holder's leg reads it kept once its one delivery settled, not pending: no one delivery settled \(a21_holder_settled\): its delivery records \[\{"target":"role:legion-alx-alx-11-merger","state":"pending","session_id":null,"error":null\}\]/
      );
      expect(
        a21("no-delivery", [otherLine], {
          holder: `printf '%s\\n' '{"comment":{"id":"comment-112","deliveries":[]},"replies":[]}'`,
        })
      ).toMatch(
        /^A21 control FAIL: .*not pending: no one delivery settled \(a21_holder_settled\): its delivery records \[\]/
      );
      // A record of another comment is no record of the mention, whatever its delivery.
      expect(
        a21("other-record", [otherLine], {
          holder: `printf '%s\\n' '{"comment":{"id":"comment-90","deliveries":[{"target":"role:x","state":"failed","session_id":null,"error":null}]},"replies":[]}'`,
        })
      ).toMatch(/^A21 control FAIL: .*not pending: a listing of 1 entry holding no comment-112/);
      for (const state of ["queued", "sent", "failed"]) {
        const settled = a21(`settled-${state}`, [otherLine], { holder: delivery(state) });
        expect(settled).toMatch(/^A21 control PASS: /);
        expect(settled).toContain(
          `settled queued naming no session: ${state === "queued" ? "yes" : "no"}; `
        );
        expect(settled).toContain("its inbox holds answer-loop-a21-holder-control-4242-files: no");
      }
    }, 30_000);

    // A21's control has its first holder claim the role its own mention names, once that mention
    // settled, as the row's holder does: a claim of another role, or none, is no step its read can
    // hold on, and the control's message reads as not taken.
    test("control_send_a21 has the first holder claim the role its mention names, and counts a claim of another role as not taken", () => {
      const send = (claim: string) =>
        run(`${controls}
${rig("control_send_a21")}
${rig("a21_holder_holds")}
${rig("a21_holder_body")}
agent[files:failed_implementer.issue]=ALX-11; agent[files:failed_implementer.token]=legion-alx-alx-11-implementer
holder_session=holder-session
claim_token() { printf 'legion-alx-%s-%s\\n' "\${1,,}" "$2"; }
pane_count() { printf '1\\n'; }
question_text() { printf 'Where does the backoff start?\\n'; }
control_suffix() { printf '(control of %s)\\n' "$2"; }
control_comment() { control[files:A21.$2]=comment-$2; }
control_ask_marked() { control[files:A21.$6]=event-role; }
soft_wait() { shift 2; "$@"; }
comment_delivery_records() { printf 'records of %s\\n' "$1"; }
a21_holder_settled() { printf 'settled %s\\n' "$1"; }
a21_holder_claim() { ${claim}; }
control_send_a21
printf 'claimed: %s\\nunsent: %s\\nwhy: %s\\n' "\${control[files:A21.claim]}" "\${control[files:A21.unsent]:-}" "\${control[files:A21.why]:-}"`)
          .out;
      const landed = send(
        `printf '{"session_id":"holder-session","topics":["notifications.role.%s"]}\\n' "$1"`
      );
      // Its wait for the mention to settle judges the mention's delivery records, read at each try.
      expect(landed).toContain("settled records of comment-holder");
      expect(landed).toContain(
        'claimed: {"session_id":"holder-session","topics":["notifications.role.legion-alx-alx-11-merger"]}'
      );
      expect(landed).toContain("unsent: \n");
      const other = send(
        `printf '{"session_id":"holder-session","topics":["notifications.role.legion-alx-alx-11-tester"]}\\n'`
      );
      expect(other).toContain("unsent: 1");
      expect(other).toContain(
        "why: the first holder holder-session's claim of role:legion-alx-alx-11-merger (listener: "
      );
      expect(send("return 1")).toContain("unsent: 1");
    });

    // A22's second leg: the reviewer found the control reading PASS over a list missing the planted
    // parent comment. The nothing-posted part counts only over the target's comments read after the
    // placement holding both the placed comment and the reply under it.
    test("control_read_a22 counts the nothing-posted part only over comments holding both the placed comment and the reply under it", () => {
      const before = `jq -ce '."issues/ALX-22/comments"' "$fixtures/dispatch.json"`;
      const reply = `{id: "comment-231", author: {id: "session-tester-old", kind: "session"}, reply_to: "comment-230", body: $body}`;
      const parent = `{id: "comment-230", author: {id: "session-planner", kind: "session"}, reply_to: null, body: ($m + "\\n\\n" + $tool)}`;
      const placed = (added: string) =>
        `jq -c --arg m answer-loop-a22-control-4242-files --arg tool "$(control_tool_mark A22)" --arg body "Placed by the control of A22 in the mentioned session's name, as the loop's answer to the comment would stand: $(control_mark A22)" '. + [${added}]' <<<"$(${before})"`;
      const messages = `printf '[{"message":{"body":"read message"}},{"message":{"body":"post message"}},{"message":{"body":"refuse message"}}]\\n'`;
      const a22 = (
        name: string,
        options: { before?: string; after?: string; messages?: string } = {}
      ) =>
        verdict(
          "A22",
          `${rig("control_read_a22")}
${rig("message_listing")}
${rig("control_tool_mark")}
${rig("a22_nothing_posted")}
agent[files:a22.target]=ALX-22; agent[files:planner.session]=session-planner; agent[files:tester_old.session]=session-tester-old
control[files:A22.marker]=answer-loop-a22-control-4242-files
control[files:A22.read]='read message'; control[files:A22.post]='post message'; control[files:A22.refuse]='refuse message'
control[files:A22.skipped]=0; control[files:A22.standing]=null; control[files:check]=
daemon_log=$tools_log; boot_offset=0
flag=${shq(placedFlag(`a22-${name}`))}
dispatch_human() { ${options.messages ?? messages}; }
dispatch_get() { if [ -f "$flag" ]; then ${options.after ?? placed(`${parent}, ${reply}`)}; else ${options.before ?? before}; fi; }
place_comment() { touch "$flag"; if [ -n "\${4:-}" ]; then printf 'comment-231\\n'; else printf 'comment-230\\n'; fi; }
a22_read_leg() { read_said=read; return 1; }
a22_post_leg() { read_said="post over $(jq -c 'length' <<<"$7") comments"; return 1; }
a22_refusal_leg() { read_said=refuse; return 1; }
a22_tools_leg() { read_said="tools $(jq -c '.tools // "none"' <<<"\${1:-null}")"; return 1; }
control_read_a22`
        );
      const held = a22("held");
      expect(held).toMatch(/^A22 control PASS: /);
      expect(held).toContain('tools ["gh","dispatch","web_search"]');
      expect(held).toContain("A22's second leg failed: post over 5 comments");
      expect(held).toContain(
        "failed: a reply of session-tester-old to comment-230 on ALX-22: Placed by the control of A22"
      );
      expect(a22("gone-after", { after: "return 22" })).toMatch(
        /^A22 control FAIL: .*ALX-22's comments as that read is handed them: no listing at all/
      );
      expect(a22("no-parent", { after: placed(reply) })).toMatch(
        /^A22 control FAIL: .*as that read is handed them: a listing of 6 entries holding no comment-230;/
      );
      expect(a22("no-reply", { after: placed(parent) })).toMatch(
        /^A22 control FAIL: .*as that read is handed them: a listing of 6 entries holding no comment-231;/
      );
      expect(a22("no-messages", { messages: "return 22" })).toMatch(
        /^A22 control FAIL: .*the proof person's messages to session-planner, where [^:]*: no listing at all/
      );
      expect(a22("empty-before", { before: `printf '[]\\n'` })).toMatch(
        /^A22 control FAIL: .*ALX-22's comments, where its second leg looks for the planner's comment: an empty listing/
      );
    });

    // A control means something only while it does what its row does: A8's resolution and notice legs
    // and A20's two last legs are sent and counted by helpers the row and its control share, each
    // taking the words of its own that tell the two apart.
    describe("the legs a row and its control share are sent and counted by one helper each", () => {
      test("a20_writers_leg and a20_quiet_leg make the thread and the person's reply, naming the words of the row's or the control's own", () => {
        const bodies = join(dir, "a20-person-bodies");
        writeFileSync(bodies, "");
        const out = (call: string, stubs = "") =>
          read(`${rig("a20_writers_leg")}
${rig("a20_quiet_leg")}
${rig("a20_quiet_needle")}
run_tag=4242
a20_writers_thread() { printf 'root-1 tester-1 old-1\\n'; }
a20_quiet_thread() { printf 'root-2 tester-2\\n'; }
question_text() { printf 'The question.\\n'; }
person_comment() { printf '%s | %s | %s\\n' "$1" "$2" "$3" >>${shq(bodies)}; printf 'reply-%s\\n' "$3"; }
${stubs}
${call}`);
        expect(
          out("a20_writers_leg ALX-3 A20 '(question tester-old-session of run 4242, A20)'")
        ).toEqual({ code: 0, text: "root-1 tester-1 old-1 reply-old-1" });
        expect(
          out(
            "a20_writers_leg ALX-3 'control of A20' '(question tester-old-session of run 4242, control of A20)'"
          ).text
        ).toBe("root-1 tester-1 old-1 reply-old-1");
        expect(out("a20_quiet_leg ALX-3 A20").text).toBe("root-2 tester-2 reply-tester-2");
        expect(out("a20_quiet_leg ALX-3 'control of A20'").text).toBe(
          "root-2 tester-2 reply-tester-2"
        );
        expect(readFileSync(bodies, "utf8").split("\n").filter(Boolean)).toEqual([
          "ALX-3 | The question. (question tester-old-session of run 4242, A20) | old-1",
          "ALX-3 | The question. (question tester-old-session of run 4242, control of A20) | old-1",
          "ALX-3 | Thank you, that settles it; nothing more is needed from you. (a reply that asks nothing, run 4242, A20) | tester-2",
          "ALX-3 | Thank you, that settles it; nothing more is needed from you. (a reply that asks nothing, run 4242, control of A20) | tester-2",
        ]);
        // A thread Dispatch took no comment of is no leg; a reply it took none of is an empty id.
        expect(
          out("a20_writers_leg ALX-3 A20 suffix", "a20_writers_thread() { return 1; }")
        ).toEqual({
          code: 1,
          text: "",
        });
        expect(out("a20_quiet_leg ALX-3 A20", "a20_quiet_thread() { return 1; }")).toEqual({
          code: 1,
          text: "",
        });
        expect(out("a20_writers_leg ALX-3 A20 suffix", "person_comment() { return 1; }")).toEqual({
          code: 0,
          text: "root-1 tester-1 old-1 ",
        });
        expect(out("a20_quiet_leg ALX-3 A20", "person_comment() { return 1; }")).toEqual({
          code: 0,
          text: "root-2 tester-2 ",
        });
      });

      test("the counts of the A20 and A8 legs read each session's lines by its own reason and state", () => {
        const log = join(dir, "shared-legs.log");
        const line = (fields: Record<string, unknown>) =>
          `${JSON.stringify({ time: "2026-11-24T12:00:00.000Z", level: "INFO", ...fields })}\n`;
        const skippedMsg = "answers: hand-off is no question; not answered";
        writeFileSync(
          log,
          line({
            msg: skippedMsg,
            session: "session-tester",
            because:
              "a reply in a comment thread that session session-tester-old answers, as the author of its newest comment before the reply",
          }) +
            line({ msg: "answers: question", session: "session-tester", state: "dropped" }) +
            line({ msg: "answers: question", session: "session-tester", state: "received" }) +
            line({
              msg: skippedMsg,
              session: "session-reviewer",
              because: "a ask.resolved event, which asks the agent nothing",
            }) +
            line({ msg: "answers: question", session: "session-reviewer", state: "received" }) +
            line({
              msg: skippedMsg,
              session: "session-planner",
              because: "the daemon's own post",
            }) +
            line({
              msg: skippedMsg,
              session: "session-planner",
              because: "the daemon's own post",
            }) +
            line({ msg: "answers: question", session: "session-planner", state: "posted" }) +
            line({ msg: "answers: question", session: "session-tester-old", state: "received" }) +
            line({ msg: "answers: question", session: "session-architect", state: "received" }) +
            line({ msg: "answers: question", session: "session-architect", state: "handed_off" }) +
            line({
              msg: "answers: the loop's own answer is sent to the asking agent's session again, for the listener to keep",
              session: "session-tester-old",
            })
        );
        const counts = (call: string) =>
          read(`${rig("a20_writers_because")}
${rig("a20_writers_skipped")}
${rig("a20_dropped")}
${rig("a8_skipped_count_in")}
${rig("a8_question_count_in")}
${rig("a8_skipped_count")}
${rig("a8_question_count")}
${rig("a8_delivered_count")}
${rigVariable("a8_resolved_because")}
${rigVariable("a8_notice_because")}
${rigVariable("a8_delivered_msg")}
agent[files:tester.session]=session-tester; agent[files:tester_old.session]=session-tester-old
agent[files:pre_change.session]=session-reviewer; agent[files:planner.session]=session-planner
agent[files:architect.session]=session-architect
daemon_log=${shq(log)}; boot_offset=0
${call}`).text;
        expect(counts("a20_writers_skipped")).toBe("1");
        expect(counts("a20_dropped")).toBe("1");
        expect(counts('a8_skipped_count pre_change "$a8_resolved_because"')).toBe("1");
        expect(counts('a8_skipped_count pre_change "$a8_notice_because"')).toBe("0");
        expect(counts('a8_skipped_count planner "$a8_notice_because"')).toBe("2");
        expect(counts("a8_question_count pre_change")).toBe("1");
        // A8's third and fourth legs: the planner's posted answers, the replaced tester's and the
        // architect's questions in any state, and the loop's deliveries into the replaced tester.
        expect(counts("a8_question_count planner")).toBe("1");
        expect(counts("a8_question_count planner posted")).toBe("1");
        expect(counts("a8_question_count planner received")).toBe("0");
        expect(counts("a8_question_count tester_old")).toBe("1");
        expect(counts("a8_question_count architect")).toBe("2");
        expect(counts("a8_delivered_count")).toBe("1");
        // A8's two counts with a listing form, which their plain forms and A8's reads count with,
        // count the listing they are handed and read no log of their own: here the log is gone once
        // it is read. Every plain form reads the log now.
        const listed = (call: string) =>
          counts(
            `lines=$(boot_listing); daemon_log=${shq(join(dir, "no-such-daemon.log"))}; ${call}`
          );
        expect(listed('a8_skipped_count_in "$lines" pre_change "$a8_resolved_because"')).toBe("1");
        expect(listed('a8_skipped_count_in "$lines" planner "$a8_notice_because"')).toBe("2");
        expect(listed('a8_question_count_in "$lines" pre_change')).toBe("1");
        expect(listed('a8_question_count_in "$lines" planner posted')).toBe("1");
        expect(listed('a8_question_count_in "$lines" architect')).toBe("2");
        expect(listed("a8_question_count architect")).toBe("0");
        expect(listed("a8_delivered_count")).toBe("0");
        expect(listed("a20_writers_skipped")).toBe("0");
        expect(listed("a20_dropped")).toBe("0");
        expect(counts('a8_skipped_count_in null planner "$a8_notice_because"')).toBe("0");
        expect(counts("a8_question_count_in null pre_change")).toBe("0");
      });

      test("a8_resolution_send and a8_notice_send send the legs, naming the words of the row's or the control's own", () => {
        const sent = join(dir, "a8-legs-sent");
        const leg = (call: string, stubs = "") => {
          writeFileSync(sent, "");
          const result = run(`${rig("a8_resolution_send")}
${rig("a8_notice_send")}
agent_ask() { printf 'ASK %s | %s\\n' "$1" "$2" >>${shq(sent)}; printf 'ask-9\\n'; }
person_resolves() { printf 'RESOLVE %s | %s\\n' "$1" "$2" >>${shq(sent)}; }
daemon_notice() { printf 'NOTICE %s | %s\\n' "$1" "$2" >>${shq(sent)}; printf 'message-9\\n'; }
${stubs}
if ${call}; then echo "status: sent"; else echo "status: not sent"; fi`);
          return { out: result.out, sent: readFileSync(sent, "utf8").split("\n").filter(Boolean) };
        };
        const row = leg(
          "a8_resolution_send '(question a8-resolution of run 4242)' 'Settled: the SBOM is in (run 4242, A8)'"
        );
        expect(row.out).toBe("ask-9\nstatus: sent\n");
        expect(row.sent).toEqual([
          "ASK pre_change | Does the release still wait on the SBOM? (question a8-resolution of run 4242)",
          "RESOLVE ask-9 | Settled: the SBOM is in (run 4242, A8)",
        ]);
        const control = leg(
          "a8_resolution_send '(question a8-resolution of run 4242, control of A8)' 'Settled: the SBOM is in (control of A8, run 4242)'"
        );
        expect(control.sent).toEqual([
          "ASK pre_change | Does the release still wait on the SBOM? (question a8-resolution of run 4242, control of A8)",
          "RESOLVE ask-9 | Settled: the SBOM is in (control of A8, run 4242)",
        ]);
        // No ask taken is none resolved; an ask the person did not resolve prints its id and fails.
        const none = leg("a8_resolution_send suffix reason", "agent_ask() { return 1; }");
        expect(none.out).toBe("\nstatus: not sent\n");
        expect(none.sent).toEqual([]);
        const unresolved = leg(
          "a8_resolution_send suffix reason",
          "person_resolves() { return 1; }"
        );
        expect(unresolved.out).toBe("ask-9\nstatus: not sent\n");
        expect(leg("a8_notice_send 'run 4242, A8'").sent).toEqual([
          "NOTICE planner | The release gate moved to Friday. (a notice in the daemon's session, run 4242, A8)",
        ]);
        expect(leg("a8_notice_send 'control of A8, run 4242'").sent).toEqual([
          "NOTICE planner | The release gate moved to Friday. (a notice in the daemon's session, control of A8, run 4242)",
        ]);
      });
    });
  }
);
