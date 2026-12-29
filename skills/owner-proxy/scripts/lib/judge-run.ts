import { appendFile, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { effectiveMode, loadConfig } from "./config.ts";
import { newEntry } from "./entry.ts";
import { decisionContext, judgeInstructions } from "./judge-context.ts";
import { readJudgeArgument, readJudgeFacts } from "./judge-files.ts";
import { judgeModel, type JudgeModelSession, parseVerdict } from "./judge-model.ts";
import { judgeDirectory, loadJudgeJob } from "./judge-runtime.ts";
import { judgeInStages, type JudgeVerdict } from "./judge-stages.ts";
import { judgeDue, judgeFields, JUDGE_TIMEOUT_MS, matchesWork, stopIsCurrent } from "./judge-work.ts";
import { field, stringField } from "./json.ts";
import { LedgerConflictError, openLedger } from "./ledger.ts";

const FIRST_PROMPT = `Judge this item using the owner's proxy skill. Call owner_proxy_facts, dispatch_decision_support, then owner_proxy_instructions. Return a JSON object with verdict (act, hold, or cannot_judge) and evidence (objects with link and quote). For act include action, act_text and selected option labels for a question with choices. Use approve or request_changes for approval requests, and answer for questions. For hold include hold_reason naming its category or the exact always_ask entry. For cannot_judge include cannot_judge_reason naming the unreadable fact.`;

async function runJudge(session: string, resume: boolean) {
  const job = await loadJudgeJob(session);
  const { work } = job;
  const ledger = openLedger(job.ledger);
  const directory = judgeDirectory(session);
  const fields = judgeFields(job);
  const logPath = join(directory, "reads.jsonl");
  const records = await ledger.readDays();
  const claim = records.findLast((entry) => matchesWork(entry, work));
  if (!claim || claim.judge_session !== session || !["judging", "verdict_before"].includes(claim.type)) return;
  let latest = claim;
  let model: JudgeModelSession | undefined;
  let finished: string | undefined;
  const timeout = () => Date.parse(job.started) + JUDGE_TIMEOUT_MS - Date.now();
  async function current() {
    const next = await ledger.readDays();
    if (next.findLast((entry) => matchesWork(entry, work))?.id !== latest.id) {
      throw new LedgerConflictError(`A newer entry replaced judge ${session}`);
    }
    return next;
  }
  try {
    if (stopIsCurrent(records)) return;
    if (timeout() <= 0) throw new Error("Judgement exceeded its 20-minute time limit");
    const config = loadConfig(job.configPath);
    if (effectiveMode(config, records, work.kind, work.project) === "off") return;
    const { item, facts, withheld } = await readJudgeFacts(job);
    const context = await decisionContext(item, facts, config.owner.email, job.checkout);
    const instructions = await judgeInstructions(config, work.project, item.evidence_at);
    const cut = item.evidence_at ? Date.parse(item.evidence_at) : Infinity;
    const learned = records.filter((entry) => entry.type === "principle_line" &&
      (entry.project === undefined || entry.project === work.project) && Date.parse(entry.at) <= cut &&
      !records.some((later) => later.type === "principle_retired" && later.principle_id === entry.id && Date.parse(later.at) <= cut));
    const initialReads = JSON.stringify({ facts, context, instructions, learned });
    await Promise.all([
      writeFile(join(directory, "facts.json"), JSON.stringify({ ...facts, as_of: item.evidence_at, withheld }), { mode: 0o600 }),
      writeFile(join(directory, "support.json"), JSON.stringify(context), { mode: 0o600 }),
      writeFile(join(directory, "instructions.json"), JSON.stringify({ ...instructions, learned }), { mode: 0o600 }),
    ]);
    if (timeout() <= 0) throw new Error("Judgement exceeded its 20-minute time limit");
    model = judgeModel({ directory, session, model: config.model, resume, timeoutMs: timeout() });
    const activeModel = model;
    const fixed = claim.type === "verdict_before" ? {
      verdict: claim.verdict_before as JudgeVerdict,
      at: stringField(claim, "verdict_before_at"), hash: stringField(claim, "verdict_before_hash"),
    } : undefined;
    const result = await judgeInStages({
      initial: async () => {
        const output = await activeModel.prompt(FIRST_PROMPT);
        const reads = (await readFile(logPath, "utf8")).split("\n").filter(Boolean).map((line) => field(JSON.parse(line), "name"));
        if (!["owner_proxy_facts", "dispatch_decision_support", "owner_proxy_instructions"].every((name) => reads.includes(name))) {
          throw new Error("The judge omitted a required first read");
        }
        if (facts.cannotRead) return { verdict: "cannot_judge", cannot_judge_reason: facts.cannotRead, evidence: [] };
        return parseVerdict(output, config.always_ask);
      },
      initialReads: () => `${String(claim.initial_reads ?? "")}\n${initialReads}`,
      resume: fixed,
      persistBefore: async (verdict, hash, at) => {
        if (stopIsCurrent(await current())) throw new LedgerConflictError("The proxy stopped before the first verdict");
        latest = await ledger.append(newEntry({
          ...fields, type: "verdict_before", state: "judging", verdict_before: verdict,
          verdict_before_hash: hash, verdict_before_at: at, evidence: verdict.evidence, initial_reads: initialReads,
        }), { ifLatest: latest.id });
      },
      readArgument: async () => {
        if (stopIsCurrent(await current())) throw new LedgerConflictError("The proxy stopped before reading the argument");
        if (timeout() <= 0) throw new Error("Judgement exceeded its 20-minute time limit");
        const late = await readJudgeArgument(job);
        await appendFile(logPath, `${JSON.stringify({ name: "owner_proxy_argument", at: new Date().toISOString(), value: late })}\n`, { mode: 0o600 });
        return late.argument;
      },
      final: async (argument, before) => {
        if (facts.cannotRead) return { verdict: before };
        const output = await activeModel.prompt(`${fixed ? `${FIRST_PROMPT}\nReread the tools before the revised judgement. ` : ""}The first verdict is fixed. Use the same JSON fields. Change it only if the argument gives a fact absent from your first reads. Quote that fact in new_fact.\n${JSON.stringify({ before, argument, link: item.item })}`);
        return { verdict: parseVerdict(output, config.always_ask), new_fact: stringField(output, "new_fact") };
      },
    });
    finished = await activeModel.close();
    model = undefined;
    const latestRecords = await current();
    const mode = effectiveMode(loadConfig(job.configPath), latestRecords, work.kind, work.project);
    if (stopIsCurrent(latestRecords) || mode === "off") return;
    const { verdict, ...prior } = result;
    const sampleDraw = Math.random();
    await ledger.append(newEntry({ ...fields, ...prior, ...verdict, type: "verdict", state: "final",
      mode: work.mode === "shadow" ? "shadow" : mode, finished, due: judgeDue(work),
      sample_draw: sampleDraw, sample: sampleDraw < config.sample, model: config.model,
      cost: activeModel.cost(), new_fact_link: result.new_fact ? item.item : undefined,
    }), { ifLatest: latest.id });
  } catch (error) {
    if (model) finished = await model.close();
    if (error instanceof LedgerConflictError || stopIsCurrent(await current())) return;
    const reason = error instanceof Error ? error.message : String(error);
    const attempts = 1 + records.filter((entry) => entry.type === "retry" && matchesWork(entry, work)).length;
    await ledger.append(newEntry({ ...fields, type: "retry", state: "retry", reason,
      finished: finished ?? new Date().toISOString(), attempts,
      verdict_before: latest.verdict_before, verdict_before_at: latest.verdict_before_at,
      verdict_before_hash: latest.verdict_before_hash,
    }), { ifLatest: latest.id });
    throw error;
  }
}

if (import.meta.main) {
  try {
    const [, , session, resume] = Bun.argv;
    if (!session) throw new Error("The judgement process needs its session id");
    await runJudge(session, resume === "resume");
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 1;
  }
}
