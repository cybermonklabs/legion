#!/usr/bin/env bun
import { readFile, stat } from "node:fs/promises";

const TWO_MINUTES = 120_000;
const MAX_BYTES = 32 * 1024 * 1024;
const MAX_CASES = 10_000;
type ObjectValue = Record<string, unknown>;
type Finding = { id: string; kind: string; detail: string };
type CaseResult = {
  id: string;
  type: "ask" | "decision";
  status: "pass" | "held" | "ineligible" | "pending" | "inconclusive" | "fail";
  deadline?: string;
  triggered?: boolean;
};
type Report = {
  verdict: "pass" | "fail" | "pending" | "inconclusive";
  reason: string;
  counts: {
    selected: number;
    eligible: number;
    held: number;
    failed: number;
    inconclusive: number;
  };
  publication: { missing: number; duplicates: number; wrongTopic: number };
  enqueueDuplicates: number;
  laterPostBoundLaunches: unknown[];
  completion: unknown[];
  observedHolds: unknown[];
  findings: Finding[];
  cases: CaseResult[];
};

function object(value: unknown): ObjectValue | undefined {
  return value !== null && typeof value === "object" && !Array.isArray(value)
    ? (value as ObjectValue)
    : undefined;
}
function list(value: unknown): ObjectValue[] {
  return Array.isArray(value)
    ? value.map(object).filter((v): v is ObjectValue => v !== undefined)
    : [];
}
function text(value: unknown): string | undefined {
  return typeof value === "string" && value.length > 0 ? value : undefined;
}
function moment(value: unknown): number | undefined {
  if (typeof value !== "string" || !/^\d{4}-\d\d-\d\dT.*(?:Z|[+-]\d\d:\d\d)$/.test(value))
    return undefined;
  const n = Date.parse(value);
  return Number.isFinite(n) ? n : undefined;
}
function iso(value: number): string {
  return new Date(value).toISOString();
}
function boundedArray(value: unknown, name: string): ObjectValue[] {
  if (
    !Array.isArray(value) ||
    value.length > MAX_CASES ||
    value.some((v) => object(v) === undefined)
  ) {
    throw new Error(`${name} must be an array of at most ${MAX_CASES} objects`);
  }
  return value as ObjectValue[];
}

export function evaluate(input: ObjectValue): Report {
  if (input.schema !== 1) throw new Error("schema must be 1");
  const claims = boundedArray(input.claims, "claims");
  const rounds = boundedArray(input.rounds, "rounds");
  const slowSteps = boundedArray(input.slowSteps, "slowSteps");
  const report: Report = {
    verdict: "pending",
    reason: "no evaluable ask and bound decision passed during an overlapping slow step",
    counts: {
      selected: claims.length + rounds.length,
      eligible: 0,
      held: 0,
      failed: 0,
      inconclusive: 0,
    },
    publication: { missing: 0, duplicates: 0, wrongTopic: 0 },
    enqueueDuplicates: 0,
    laterPostBoundLaunches: [],
    completion: [],
    observedHolds: [],
    findings: [],
    cases: [],
  };
  const observed = moment(input.observedAt);
  const began = moment(input.observationStarted);
  const provenance = object(input.provenance);
  const globalsKnown =
    observed !== undefined &&
    began !== undefined &&
    observed >= began &&
    input.clockKnown === true &&
    text(provenance?.revision) !== undefined &&
    input.source === "fixture";
  function finding(id: string, kind: string, detail: string): void {
    report.findings.push({ id, kind, detail });
  }
  function result(row: CaseResult): void {
    report.cases.push(row);
    if (row.status === "fail") report.counts.failed++;
    if (row.status === "inconclusive") report.counts.inconclusive++;
  }
  const slowIntervals = slowSteps.flatMap((step) => {
    const start = moment(step.startedAt),
      end = moment(step.endedAt);
    const duration = step.seconds;
    return text(step.step) !== undefined &&
      step.sharedSweep === true &&
      start !== undefined &&
      end !== undefined &&
      end >= start &&
      typeof duration === "number" &&
      duration > 120 &&
      Math.abs((end - start) / 1000 - duration) <= 2
      ? [{ start, end }]
      : [];
  });
  function triggered(from: number, to: number): boolean {
    return slowIntervals.some((step) => step.start <= to && step.end >= from);
  }
  const selectedIds = new Set<string>();
  for (const [index, c] of claims.entries()) {
    const id = text(c.id) ?? `claim[${index}]`;
    const duplicateSelection = selectedIds.has(id);
    selectedIds.add(id);
    const opened = moment(c.openedAt),
      ready = moment(c.lastReady),
      bound = moment(c.effectiveBound);
    const snap = moment(c.snapshotAt),
      session = text(c.session),
      claim = text(c.claim),
      round = text(c.round);
    const identityKnown =
      text(c.issue) !== undefined &&
      text(c.role) !== undefined &&
      claim !== undefined &&
      session !== undefined &&
      round !== undefined &&
      text(c.pod) !== undefined &&
      text(c.state) !== undefined;
    if (
      !globalsKnown ||
      duplicateSelection ||
      !identityKnown ||
      c.selectedBeforeEvents !== true ||
      c.eligibilityKnown !== true ||
      c.clockKnown !== true ||
      opened === undefined ||
      ready === undefined ||
      bound === undefined ||
      snap === undefined ||
      observed === undefined ||
      snap < ready ||
      snap > observed ||
      bound <= opened
    ) {
      finding(
        id,
        "unknown-input",
        "claim identity, independent snapshot, eligibility, round timing, clock or provenance is missing"
      );
      result({ id, type: "ask", status: "inconclusive" });
      continue;
    }
    if (c.eligible === false) {
      if (text(c.ineligibleReason) === undefined) {
        finding(id, "unknown-eligibility", "an ineligible selected claim has no reason");
        result({ id, type: "ask", status: "inconclusive" });
      } else result({ id, type: "ask", status: "ineligible" });
      continue;
    }
    if (
      c.eligible !== true ||
      !["ready", "working", "idle"].includes(String(c.state)) ||
      c.passedOver === true ||
      c.alreadyAnswered === true ||
      c.alreadyDelivered === true
    ) {
      finding(
        id,
        "unknown-eligibility",
        "the snapshot does not establish an unasked, unanswered ready role of this round's pod"
      );
      result({ id, type: "ask", status: "inconclusive" });
      continue;
    }
    report.counts.eligible++;
    const eligibility = Math.max(opened, ready);
    const deadline = eligibility + TWO_MINUTES;
    const enqueues = list(c.enqueues).filter(
      (e) => e.claim === claim && e.session === session && e.round === round
    );
    report.enqueueDuplicates += Math.max(0, enqueues.length - 1);
    const publications = list(c.publications);
    const delivered = publications.filter(
      (p) => p.topic === `notifications.role.${claim}` && p.round === round
    ).length;
    report.publication.missing += delivered === 0 ? 1 : 0;
    report.publication.duplicates += Math.max(0, delivered - 1);
    report.publication.wrongTopic += publications.length - delivered;
    const dueTrigger = triggered(eligibility, Math.min(deadline, bound));
    const loss = moment(c.lostEligibilityAt);
    if (loss !== undefined && loss < Math.min(deadline, bound)) {
      finding(
        id,
        "eligibility-lost",
        `eligibility ended at ${iso(loss)} before the deadline; boundary behavior is recorded, not given more grace`
      );
      result({
        id,
        type: "ask",
        status: "inconclusive",
        deadline: iso(deadline),
        triggered: dueTrigger,
      });
      continue;
    }
    if (eligibility >= bound) {
      finding(
        id,
        "near-bound",
        "the role became ready at or past the effective bound; no new grace period is granted"
      );
      result({
        id,
        type: "ask",
        status: "ineligible",
        deadline: iso(deadline),
        triggered: dueTrigger,
      });
      continue;
    }
    if (enqueues.length === 0) {
      if (observed >= deadline) {
        finding(id, "missing-ask", `no enqueue for the known eligible claim by ${iso(deadline)}`);
        result({ id, type: "ask", status: "fail", deadline: iso(deadline), triggered: dueTrigger });
      } else
        result({
          id,
          type: "ask",
          status: "pending",
          deadline: iso(deadline),
          triggered: dueTrigger,
        });
      continue;
    }
    const times: number[] = [];
    const fieldsMatch = enqueues.every((e) => {
      const at = moment(e.enqueuedAt);
      if (moment(e.roundOpenedAt) !== opened || moment(e.lastReady) !== ready || at === undefined)
        return false;
      if (input.source === "fixture") {
        const rowAt = moment(e.rowAt);
        if (text(e.rowId) === undefined || rowAt === undefined || Math.abs(rowAt - at) > 2000)
          return false;
      }
      times.push(at);
      return true;
    });
    if (!fieldsMatch) {
      finding(
        id,
        "unknown-enqueue",
        "enqueue log identity/timing does not match the independent snapshot and committed row"
      );
      result({
        id,
        type: "ask",
        status: "inconclusive",
        deadline: iso(deadline),
        triggered: dueTrigger,
      });
      continue;
    }
    const first = Math.min(...times);
    if (first < eligibility - 2000 || first > observed + 2000) {
      finding(
        id,
        "unknown-clock",
        "enqueue is outside the independently observed eligibility/collection interval"
      );
      result({
        id,
        type: "ask",
        status: "inconclusive",
        deadline: iso(deadline),
        triggered: dueTrigger,
      });
    } else if (first > deadline) {
      finding(id, "late-ask", `first enqueue ${iso(first)} is after ${iso(deadline)}`);
      result({ id, type: "ask", status: "fail", deadline: iso(deadline), triggered: dueTrigger });
    } else
      result({ id, type: "ask", status: "pass", deadline: iso(deadline), triggered: dueTrigger });
  }
  for (const [index, r] of rounds.entries()) {
    const id = text(r.id) ?? `round[${index}]`;
    const opened = moment(r.openedAt),
      bound = moment(r.effectiveBound),
      holdCleared = moment(r.lastHoldClearedAt);
    const holds = Array.isArray(r.holds) ? r.holds : undefined;
    const holdEvidence: { value: ObjectValue; start: number; end: number | undefined }[] = [];
    const holdEvidenceKnown =
      holds?.every((h) => {
        const hold = object(h);
        if (hold === undefined) return false;
        const start = moment(hold.startedAt),
          end = moment(hold.endedAt);
        if (
          text(hold.kind) === undefined ||
          start === undefined ||
          text(hold.evidence) === undefined ||
          (hold.endedAt !== null && end === undefined)
        )
          return false;
        holdEvidence.push({ value: hold, start, end });
        return true;
      }) === true;
    const completions = list(r.completions);
    report.completion.push(...completions.map((c) => ({ issue: r.issue, round: r.round, ...c })));
    if (holdEvidenceKnown && holdEvidence.length > 0) {
      report.counts.held++;
      report.observedHolds.push(
        ...holdEvidence.map((h) => ({ issue: r.issue, round: r.round, ...h.value }))
      );
    }
    for (const launch of list(r.launches)) {
      const at = moment(launch.at);
      if (bound === undefined || at === undefined || at <= bound) continue;
      const later = completions
        .map((c) => moment(c.at))
        .filter((t): t is number => t !== undefined && t >= at);
      const completedAt = later.length > 0 ? Math.min(...later) : undefined;
      const end = completedAt ?? observed;
      report.laterPostBoundLaunches.push({
        issue: r.issue,
        round: r.round,
        ...launch,
        completionKnown: later.length > 0,
        completionAt: completedAt === undefined ? null : iso(completedAt),
        observedUntil: end === undefined ? null : iso(end),
        secondsUntilReplacementOrCollection: end === undefined ? null : (end - at) / 1000,
      });
    }
    if (
      !globalsKnown ||
      observed === undefined ||
      text(r.issue) === undefined ||
      text(r.round) === undefined ||
      opened === undefined ||
      bound === undefined ||
      bound <= opened ||
      r.holdKnown !== true ||
      r.clockKnown !== true ||
      !holdEvidenceKnown ||
      r.selectedBeforeEvents !== true
    ) {
      finding(
        id,
        "unknown-input",
        "round opening, effective bound, independently selected state, holds, clock or provenance is missing"
      );
      result({ id, type: "decision", status: "inconclusive" });
      continue;
    }
    const decisions = list(r.decisions);
    const decisionTimes = decisions
      .map((d) => moment(d.decidedAt))
      .filter((at): at is number => at !== undefined);
    const standing = holdEvidence.some((h) => h.end === undefined);
    const crossed = decisions.some((d) => {
      const at = moment(d.decidedAt);
      return (
        at !== undefined &&
        holdEvidence.some((h) => at >= h.start && (h.end === undefined || at < h.end))
      );
    });
    if (crossed) {
      finding(
        id,
        "crossed-hold",
        "a replacement decision crossed an independently recorded applicable hold"
      );
      result({ id, type: "decision", status: "fail" });
      continue;
    }
    if (standing) {
      result({ id, type: "decision", status: "held" });
      continue;
    }
    if (r.endedGone === true) {
      if (decisions.length > 0 || list(r.completions).length > 0) {
        finding(id, "gone-replaced", "a confirmed gone pod must end without replacement");
        result({ id, type: "decision", status: "fail" });
      } else result({ id, type: "decision", status: "ineligible" });
      continue;
    }
    if (r.dueAtBound !== true) {
      if (
        r.endedBeforeBound === true &&
        decisions.length > 0 &&
        decisionTimes.length === decisions.length &&
        decisionTimes.every((t) => t <= bound)
      ) {
        result({ id, type: "decision", status: "ineligible" });
      } else {
        finding(
          id,
          "unknown-due",
          "the snapshot does not establish an unheld round due at its bound"
        );
        result({ id, type: "decision", status: "inconclusive" });
      }
      continue;
    }
    report.counts.eligible++;
    const due = Math.max(bound, holdCleared ?? bound),
      deadline = due + TWO_MINUTES;
    const dueTrigger = triggered(due, deadline);
    if (decisions.length === 0) {
      if (observed >= deadline) {
        finding(
          id,
          "missing-decision",
          `no decision for a due, unheld round by ${iso(deadline)}; later completion does not excuse it`
        );
        result({
          id,
          type: "decision",
          status: "fail",
          deadline: iso(deadline),
          triggered: dueTrigger,
        });
      } else
        result({
          id,
          type: "decision",
          status: "pending",
          deadline: iso(deadline),
          triggered: dueTrigger,
        });
      continue;
    }
    if (
      decisionTimes.length !== decisions.length ||
      decisions.some((d) => moment(d.effectiveBound) !== bound)
    ) {
      finding(
        id,
        "unknown-decision",
        "a decision lacks its own time or disagrees with the independently recorded effective bound"
      );
      result({
        id,
        type: "decision",
        status: "inconclusive",
        deadline: iso(deadline),
        triggered: dueTrigger,
      });
      continue;
    }
    const first = Math.min(...decisionTimes);
    if (first < due && r.onlyUnansweredHold === true) {
      finding(
        id,
        "early-decision",
        `decision ${iso(first)} precedes ${iso(due)} while the sole unanswered claim still holds the round`
      );
      result({
        id,
        type: "decision",
        status: "fail",
        deadline: iso(deadline),
        triggered: dueTrigger,
      });
    } else if (first > deadline) {
      finding(
        id,
        "late-decision",
        `decision ${iso(first)} is after ${iso(deadline)}; completion has no two-minute limit`
      );
      result({
        id,
        type: "decision",
        status: "fail",
        deadline: iso(deadline),
        triggered: dueTrigger,
      });
    } else
      result({
        id,
        type: "decision",
        status: "pass",
        deadline: iso(deadline),
        triggered: dueTrigger,
      });
  }
  const askTrigger = report.cases.some(
    (c) => c.type === "ask" && c.status === "pass" && c.triggered
  );
  const decisionTrigger = report.cases.some(
    (c) => c.type === "decision" && c.status === "pass" && c.triggered
  );
  if (report.counts.failed > 0) {
    report.verdict = "fail";
    report.reason = "selected evaluable cases failed";
  } else if (report.counts.inconclusive > 0 || !globalsKnown || report.counts.selected === 0) {
    report.verdict = "inconclusive";
    report.reason = "required observation inputs are unknown; no pass";
  } else if (report.cases.some((c) => c.status === "pending")) {
    report.verdict = "pending";
    report.reason = "a selected case has not reached its deadline";
  } else if (!askTrigger || !decisionTrigger) {
    report.verdict = "pending";
    report.reason =
      "no evaluable ask and bound decision passed during an overlapping slow step; no pass";
  } else {
    report.verdict = "pass";
    report.reason =
      "all selected evaluable cases passed; overlapping slow-step ask and bound decision observed";
  }
  return report;
}

function clone(input: ObjectValue): ObjectValue {
  return structuredClone(input);
}
export function controls(input: ObjectValue): string[] {
  const rows = list(input.claims),
    rounds = list(input.rounds);
  const held = rows.find(
    (c) =>
      c.issue === "SCHED-10" &&
      c.role === "tester" &&
      c.eligible === true &&
      text(c.replacementHeldByOtherClaim) !== undefined
  );
  const due = rounds.find(
    (r) =>
      r.dueAtBound === true &&
      r.holdKnown === true &&
      list(r.holds).length === 0 &&
      list(r.decisions).length > 0 &&
      list(r.completions).length > 0
  );
  if (!held || !due)
    throw new Error(
      "controls require captured fixture U's eligible ready claim C and a due unheld round with decision plus completion"
    );
  if (input.source !== "fixture") throw new Error("controls accept captured fixture evidence only");
  const settledSnapshots = list(input.snapshots).filter((snapshot) => {
    const activity = moment(snapshot.activityAt);
    const turn = moment(snapshot.lastTurnStart);
    return (
      snapshot.pod === held.pod &&
      snapshot.round === held.round &&
      snapshot.state !== "working" &&
      snapshot.backgroundRunning === false &&
      activity !== undefined &&
      activity > 0 &&
      turn !== undefined &&
      activity >= turn
    );
  });
  const selectedAt = moment(held.snapshotAt) ?? Infinity;
  const answered = settledSnapshots
    .filter((s) => s.claim === held.claim && s.session === held.session)
    .map((s) => moment(s.answeredAt))
    .find((at) => at !== undefined && at >= selectedAt);
  const peerUnanswered = settledSnapshots.some(
    (s) =>
      s.claim === held.replacementHeldByOtherClaim &&
      s.answeredAt === null &&
      (moment(s.at) ?? -Infinity) >= (answered ?? Infinity)
  );
  const soleHold = rounds.some((r) => r.round === held.round && r.onlyUnansweredHold === true);
  if (!peerUnanswered || !soleHold)
    throw new Error(
      "controls require U C's later answer and settled report with B as the sole unanswered hold"
    );
  const outputs: string[] = [];
  const missingAsk = clone(input);
  const ask = list(missingAsk.claims).find((c) => c.id === held.id);
  if (ask === undefined) throw new Error("missing-ask control lost its captured claim");
  ask.enqueues = [];
  ask.publications = [];
  const askReport = evaluate(missingAsk);
  if (
    !askReport.findings.some((f) => f.id === held.id && f.kind === "missing-ask") ||
    askReport.verdict !== "fail"
  ) {
    throw new Error(
      "missing-ask control did not fail U's C while retaining its pre-answer snapshot, later answer and settled report, and B's unanswered hold"
    );
  }
  outputs.push(
    "ok missing-ask: U C's pre-answer snapshot and later settlement remain; B stays unanswered; missing ask FAIL"
  );
  const missingDecision = clone(input);
  const missingDecisionRound = list(missingDecision.rounds).find((r) => r.id === due.id);
  if (missingDecisionRound === undefined)
    throw new Error("missing-decision control lost its captured round");
  missingDecisionRound.decisions = [];
  const decisionReport = evaluate(missingDecision);
  if (
    !decisionReport.findings.some((f) => f.id === due.id && f.kind === "missing-decision") ||
    decisionReport.verdict !== "fail"
  ) {
    throw new Error(
      "missing-decision control passed a due unheld round with only later completion"
    );
  }
  outputs.push("ok missing-decision: later completion remains; missing due decision FAIL");
  const delayed = clone(input);
  const delayedRound = list(delayed.rounds).find((r) => r.id === due.id);
  if (delayedRound === undefined)
    throw new Error("delayed-completion control lost its captured round");
  delayedRound.completions = list(delayedRound.completions).map((c) => {
    const at = moment(c.at);
    if (at === undefined)
      throw new Error("delayed-completion control requires captured completion times");
    return { ...c, at: iso(at + 5 * 60_000) };
  });
  const originalCase = evaluate(input).cases.find((c) => c.id === due.id && c.type === "decision");
  const delayedCase = evaluate(delayed).cases.find((c) => c.id === due.id && c.type === "decision");
  if (originalCase?.status !== "pass" || delayedCase?.status !== "pass") {
    throw new Error(
      "delayed-completion control requires and must preserve a captured timely decision PASS"
    );
  }
  outputs.push("ok delayed-completion: completion moved five minutes; timely decision PASS");
  for (const field of ["lastReady", "effectiveBound"]) {
    const unknown = clone(input);
    if (field === "lastReady") {
      const unknownClaim = list(unknown.claims).find((c) => c.id === held.id);
      if (unknownClaim === undefined)
        throw new Error("missing-input control lost its captured claim");
      delete unknownClaim.lastReady;
    } else {
      const unknownRound = list(unknown.rounds).find((r) => r.id === due.id);
      if (unknownRound === undefined)
        throw new Error("missing-input control lost its captured round");
      delete unknownRound.effectiveBound;
    }
    const unknownReport = evaluate(unknown);
    const id = field === "lastReady" ? held.id : due.id;
    if (
      !unknownReport.cases.some((c) => c.id === id && c.status === "inconclusive") ||
      unknownReport.verdict === "pass"
    ) {
      throw new Error(`missing-input control passed after removing ${field}`);
    }
  }
  outputs.push("ok missing-input: missing eligibility/bound input INCONCLUSIVE; no pass");
  return outputs;
}

async function main(): Promise<void> {
  const [mode, file, ...extra] = process.argv.slice(2);
  if (!["report", "controls"].includes(mode ?? "") || !file || extra.length > 0) {
    throw new Error(
      "usage: bun scripts/e2e/pod-update-scheduling-report.ts report|controls <cohort.json>"
    );
  }
  if ((await stat(file)).size > MAX_BYTES)
    throw new Error(`input exceeds the ${MAX_BYTES}-byte bound`);
  const input = object(JSON.parse(await readFile(file, "utf8")));
  if (!input) throw new Error("input must be one JSON object");
  if (mode === "controls") {
    for (const line of controls(input)) console.log(line);
    console.log("pod update scheduling report controls: PASS");
    return;
  }
  const report = evaluate(input);
  console.log(JSON.stringify(report, null, 2));
  console.log(`pod update scheduling report: ${report.verdict.toUpperCase()} — ${report.reason}`);
  process.exitCode = report.verdict === "pass" ? 0 : report.verdict === "fail" ? 1 : 2;
}
if (import.meta.main)
  main().catch((error) => {
    console.error(String(error));
    process.exitCode = 1;
  });
