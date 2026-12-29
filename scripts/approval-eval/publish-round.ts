import { createHash } from "node:crypto";
import { parseArgs } from "node:util";
import type { PolicyRound } from "./policy-round";
import { type MeasuredRound, readRoundMetrics } from "./round-report";

interface ProductionRoundReport {
  cohort: string;
  revision: string;
  model: string;
  k: number;
  principles: string | null;
  measuredAt: string;
  rounds: PolicyRound[];
}

export function evalRoundPublication(report: ProductionRoundReport, source: string) {
  if (
    !/^(dispatch:\/\/|https:\/\/)/.test(source) ||
    !/^[a-f0-9]{64}$/.test(report.cohort) ||
    !/^[a-f0-9]{40}$/.test(report.revision) ||
    typeof report.model !== "string" ||
    !report.model.trim() ||
    !Number.isSafeInteger(report.k) ||
    report.k < 3 ||
    (report.principles !== null && !/^[a-f0-9]{64}$/.test(report.principles)) ||
    report.rounds.length !== 2 ||
    new Set(report.rounds.map((round) => round.kind)).size !== 2 ||
    !report.rounds.every((round) => round.kind === "approvals" || round.kind === "questions") ||
    report.rounds.some((round) => round.cases.some((row) => row.attempts.length !== report.k)) ||
    !report.rounds.some((round) => round.total > 0)
  ) {
    throw new Error(
      "Registration needs a frozen round with both kinds, a known revision, and a linked source report"
    );
  }
  const digest = createHash("sha256").update(JSON.stringify(report)).digest("hex");
  const key = `INFRA/owner-proxy-round-${digest.slice(0, 24)}`;
  const measured: MeasuredRound[] = report.rounds.map((round) => ({
    revision: report.revision,
    cohort: report.cohort,
    model: report.model,
    repetitions: report.k,
    source,
    platformRun: key,
    measuredAt: report.measuredAt,
    round,
  }));
  return { key, measured, payload: { readings: measured.flatMap(readRoundMetrics) } };
}

async function evals(args: string[], input?: string) {
  const child = Bun.spawn(["evals", ...args], {
    stdout: "pipe",
    stderr: "pipe",
    stdin: input ? new Blob([input]) : "ignore",
  });
  const [out, err, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0) throw new Error(`evals ${args[0]} exited ${code}: ${err.trim()}`);
  return JSON.parse(out);
}

if (import.meta.main) {
  try {
    const { values } = parseArgs({
      args: Bun.argv.slice(2),
      options: {
        report: { type: "string" },
        source: { type: "string" },
        owner: { type: "string" },
        person: { type: "string" },
        receipt: { type: "string" },
      },
    });
    if (!values.report || !values.source || !values.owner || !values.person || !values.receipt) {
      throw new Error(
        "Use --report <production-round.json> --source <private report link> --owner <eval owner> --person <person> --receipt <file>"
      );
    }
    const report: ProductionRoundReport = await Bun.file(values.report).json();
    const { key, measured, payload } = evalRoundPublication(report, values.source);
    const row = await evals([
      "register",
      "--id",
      key.split("/")[1],
      "--team",
      "INFRA",
      "--project",
      "INFRA",
      "--issue",
      "INFRA-2897",
      "--question",
      "How often does the owner proxy agree with the owner on decisions for which it would act?",
      "--owner",
      values.owner,
      "--person",
      values.person,
      "--design-link",
      "dispatch://INFRA-2897/spec#b-r8",
      "--number",
      "Agreement, baseline, share decided at the bound, and a one-sided upper bound on disagreement",
      "--json",
    ]);
    const write = await evals(
      ["log-readings", key, "--body-file", "-", "--json"],
      JSON.stringify(payload)
    );
    const read = await evals(["readings", key, "--json"]);
    const readings = Array.isArray(read) ? read : read.readings;
    if (
      !Array.isArray(readings) ||
      payload.readings.some(
        (entry) =>
          !readings.some(
            (saved) =>
              saved.series === entry.series &&
              saved.source === entry.source &&
              saved.n === entry.n &&
              Date.parse(saved.measured_at) === Date.parse(entry.measured_at) &&
              (entry.value === undefined
                ? saved.no_value_reason === entry.no_value_reason
                : saved.value_text != null && Number(saved.value_text) === entry.value)
          )
      )
    ) {
      throw new Error(`The eval platform did not return the submitted readings for ${key}`);
    }
    await Bun.write(
      values.receipt,
      JSON.stringify(
        { key, row, write, readings, measured, principles: report.principles },
        null,
        2
      )
    );
    console.log(key);
  } catch (error) {
    console.error(String(error));
    process.exitCode = 2;
  }
}
