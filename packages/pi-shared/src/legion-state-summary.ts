import { isLegionRole, LEGION_ROLES, tokenAgent } from "@legion/contracts";
import type { LegionIssue, LegionState } from "@legion/contracts/legion-api";

type SummaryClaim = NonNullable<LegionIssue["architect"]>;

const claimOver = (state: SummaryClaim["state"], phase: string): boolean =>
  state === "retired" || (state === "queued" && phase === "done");

const pauseActorWords = (session: string | undefined): string =>
  session === undefined ? "the operator" : `the controller (session ${session})`;

const pauseWords = (id: number, since: string, by: string, reason: string): string =>
  `pause ${id} since ${since} by ${by}: ${reason}`;

function pausedClaimName(issue: string, role: string, token: string): string {
  const agent = tokenAgent(token);
  return agent !== undefined && agent !== role
    ? `${issue} ${role} (claim ${token})`
    : `${issue} ${role}`;
}

function pauseSummary(state: LegionState): string | undefined {
  const paused = state.paused;
  if (paused !== undefined) {
    const claims = paused.waitsOn.map((stop) => pausedClaimName(stop.issue, stop.role, stop.claim));
    const waitsOn =
      claims.length === 0
        ? "no claim"
        : `${claims.length} ${claims.length === 1 ? "claim" : "claims"} — ${claims.join(", ")}`;
    const rows = paused.held.length;
    const holds = rows === 0 ? "no row" : `${rows} ${rows === 1 ? "row" : "rows"}`;
    const by = pauseActorWords(paused.by.kind === "controller" ? paused.by.session : undefined);
    const pause = pauseWords(paused.id, paused.since, by, paused.reason);
    return `paused: ${pause}; waits on ${waitsOn}; holds ${holds}`;
  }
  const lastPause = state.lastPause;
  if (lastPause !== undefined) {
    const by = pauseActorWords(
      lastPause.by.kind === "controller" ? lastPause.by.session : undefined
    );
    const endedBy = pauseActorWords(
      lastPause.endedBy.kind === "controller" ? lastPause.endedBy.session : undefined
    );
    const pause = pauseWords(lastPause.id, lastPause.since, by, lastPause.reason);
    return `last pause: ${pause}; ended ${lastPause.endedAt} by ${endedBy}`;
  }
  return undefined;
}

function p0Summary({ admission }: LegionState): string | undefined {
  if (admission?.p0Holders === undefined || admission.p0Bound === undefined) return undefined;
  const p0Bound = admission.p0Bound;
  let line = `p0 holders ${admission.p0Holders} bound ${p0Bound.bound ?? "none"}`;
  const live = p0Bound.live;
  if (live !== undefined) {
    const by = pauseActorWords(live.setBy.kind === "controller" ? live.setBy.session : undefined);
    line += ` set ${live.bound ?? "none"} by ${by} at ${live.setAt}: ${live.reason}`;
  }
  return line;
}

function wakesWaitingSummary(state: LegionState): string {
  if (state.wakesWaiting === undefined) {
    return "wakes waiting unknown: the daemon left wakesWaiting off this state, as it does for a caller it reads as below contract 53";
  }
  let next: string | undefined;
  let nextAt = Number.POSITIVE_INFINITY;
  for (const wake of state.wakesWaiting) {
    const dueAt = Date.parse(wake.dueAt);
    if (dueAt < nextAt) {
      nextAt = dueAt;
      next = wake.dueAt;
    }
  }
  return `wakes waiting ${state.wakesWaiting.length}${next === undefined ? "" : ` next ${next}`}`;
}

function intakeGiveUpsSummary(state: LegionState): readonly string[] {
  const giveUps = state.intakeGiveUps;
  if (giveUps === undefined) {
    return [
      "intake give-ups unknown: the daemon left intakeGiveUps off this state, as it does for a caller it reads as below contract 228",
    ];
  }
  if (giveUps.consumers.length === 0) return ["intake give-ups (none)"];
  return giveUps.consumers.map(
    (consumer) =>
      `intake give-ups ${consumer.name} open ${consumer.open} newest seq ${consumer.newestSeq}`
  );
}

const SUMMARY_LEGEND =
  "legion state summary. Lines: project; paused: while the project is paused (the pause, since " +
  "when, by whom and why, the claims whose stop it still waits on, how many rows it holds) or " +
  "last pause: once a pause has ended (that pause, then when and by whom it was ended); " +
  "admission cap; slots: the daemon's slots line, what each slot in use is spent on (working, " +
  "stopped, person, issue, idle, each with its oldest time), the started work that waits without " +
  "a slot, and how many holders rank below the first issue that waits for one in the line's own " +
  "order, Dispatch's delivery rank: one board order across projects; " +
  "p0 holders <count> [bound <n|none> [set <n|none> by <who> at <time>: <reason>]], " +
  "the P0 issues holding a slot outside the cap and the P0 bound in force, with the value set " +
  "while the daemon runs that stands; active/waiting/trees/blocked/held, trees <root>... naming the root of every " +
  "live tree, blocked <issue> on <issue>... [cycle <issue>] one per issue a Dispatch link " +
  "or an open child holds, cycle naming the issue above it that its own blocked_by link " +
  "names while that issue waits for it, which no wait ends by itself: a person ends it by " +
  "removing that link, by closing, icing or moving the child, or by finishing the issue above, " +
  "and held <issue> <reason> [by <issue>...] one per issue the workflow holds that is " +
  "neither active nor waiting; wakes waiting <count> [next <earliest due time>], the " +
  "wakes the daemon's pacing holds until their turn, 0 outside a wave, or wakes waiting " +
  "unknown: where the daemon served no count; " +
  "intake give-ups <consumer> open <count> newest seq <stream sequence>, one line for each " +
  "consumer with messages the daemon's intake gave up on and no replay or discard has closed, " +
  "or intake give-ups (none), or intake give-ups unknown: where the daemon served none; " +
  "capability <name> <status> [detail] [config <legion.yaml line>]; " +
  "repository <repo> [(served as <name>)]: <why>, as `legion state` prints it, for each " +
  "repository the live records name that GitHub's last read did not name or a role App is not " +
  "installed on; issues <count>; then " +
  "<KEY> <phase> <status> for every issue the daemon records, with its slot, hold and gate " +
  "when present; done and unrecorded issues have detail only while a claim is not over. " +
  "The gate line is gate <current> <spec step status>, approved version <version|none> (the " +
  "step's status word as the daemon last told it: approved with an approved version below the " +
  "current one is an approval Dispatch reports current for the current version; " +
  "gate <current> approved <version|none> where the state names no spec step; for a spec step on " +
  "an ancestor's basis, gate <current> open_on_basis|pending_on_basis <ancestor> <version>: open on " +
  "a person's approval of that ancestor version, or waiting on the request for one). Claim lines " +
  "are <role> <claim token> <claim state> <last turn start> <last turn end>; an older daemon " +
  "without a claim map omits the token. A dash means the daemon has no value for that field. " +
  "read_state with issue, issues, phase or settings returns the full records it names.";

export function stateSummary(state: LegionState): string {
  const { admission, daemon } = state;
  const lines = [SUMMARY_LEGEND];
  if (daemon !== undefined) {
    lines.push(`project ${daemon.project} boots ${daemon.boots} started ${daemon.startedAt}`);
  }
  const pause = pauseSummary(state);
  if (pause !== undefined) lines.push(pause);
  if (admission !== undefined) {
    lines.push(`admission cap ${admission.cap}`);
    const slots = admission.slots;
    if (slots?.line !== undefined) lines.push(slots.line);
    const p0 = p0Summary(state);
    if (p0 !== undefined) lines.push(p0);
    lines.push(
      `active ${admission.active?.join(" ") || "(none)"}`,
      `waiting ${admission.waiting?.join(" ") || "(none)"}`
    );
    if (admission.trees !== undefined) {
      lines.push(`trees ${admission.trees.join(" ") || "(none)"}`);
    }
    for (const blocked of admission.blocked ?? []) {
      const cycle = blocked.cycle === undefined ? "" : ` cycle ${blocked.cycle}`;
      lines.push(`blocked ${blocked.issue} on ${blocked.blockedBy?.join(" ") ?? "(none)"}${cycle}`);
    }
    for (const held of admission.held ?? []) {
      const by = held.heldBy === undefined ? "" : ` by ${held.heldBy.join(" ")}`;
      lines.push(`held ${held.issue ?? "-"} ${held.reason ?? "-"}${by}`);
    }
  }
  lines.push(wakesWaitingSummary(state));
  lines.push(...intakeGiveUpsSummary(state));
  for (const capability of state.capabilities ?? []) {
    const detail = capability.status === "present" ? "" : ` ${capability.detail}`;
    const config = capability.configLine === undefined ? "" : ` config ${capability.configLine}`;
    lines.push(`capability ${capability.name} ${capability.status}${detail}${config}`);
  }
  for (const liveRepository of state.repositories?.live ?? []) {
    if (liveRepository.repo === undefined) continue;
    const served = liveRepository.servedAs ?? liveRepository.repo;
    const apps = liveRepository.apps;
    const why = [liveRepository.readError, appsNotInstalled(apps, served)].filter(
      (reason): reason is string => reason !== undefined && reason !== ""
    );
    if (why.length === 0) continue;
    const name =
      liveRepository.servedAs === undefined
        ? liveRepository.repo
        : `${liveRepository.repo} (served as ${liveRepository.servedAs})`;
    lines.push(`repository ${name}: ${why.join("; ")}`);
  }
  const keys = Object.keys(state.issues).sort();
  lines.push(`issues ${keys.length}`);
  for (const key of keys) {
    const issue = state.issues[key];
    if (issue === undefined) continue;
    lines.push(`${key} ${issue.phase} ${issue.status}`);
    const inactive = issue.phase === "done" || issue.phase === "unrecorded";
    if (
      inactive &&
      !Object.values(issue.claims ?? {}).some(
        (candidate) =>
          candidate?.role !== undefined &&
          candidate.claim !== undefined &&
          !claimOver(candidate.claim.state, issue.phase)
      )
    )
      continue;
    if (issue.slot !== undefined) {
      lines.push(`  slot ${issue.slot.index} since ${issue.slot.admittedAt}`);
    }
    if (issue.holdReason !== undefined) lines.push(`  hold ${issue.holdReason}`);
    if (issue.designGate !== undefined) {
      const gate = issue.designGate;
      const approved = gate.approvedVersion ?? "none";
      let line = `  gate ${gate.currentVersion} approved ${approved}`;
      for (const gatedStep of issue.gatedSteps ?? []) {
        if (gatedStep.step !== "spec") continue;
        line =
          gatedStep.basis === undefined
            ? `  gate ${gate.currentVersion} ${gatedStep.status}, approved version ${approved}`
            : `  gate ${gate.currentVersion} ${gatedStep.status} ${gatedStep.basis.issue} ${gatedStep.basis.version}`;
        break;
      }
      lines.push(line);
    }
    const claims: Array<readonly [string, SummaryClaim]> = [];
    if (issue.claims !== undefined) {
      for (const token of Object.keys(issue.claims).sort()) {
        const entry = issue.claims[token];
        if (
          entry?.role !== undefined &&
          entry.claim !== undefined &&
          (!inactive || !claimOver(entry.claim.state, issue.phase))
        ) {
          claims.push([`${entry.role} ${token}`, entry.claim]);
        }
      }
    } else {
      if (issue.architect !== undefined) claims.push(["architect", issue.architect]);
      const deployed = Object.keys(issue.workers ?? {}).filter((role) => !isLegionRole(role));
      for (const role of [...LEGION_ROLES, ...deployed]) {
        const claim = issue.workers?.[role]?.claim;
        if (claim !== undefined) claims.push([role, claim]);
      }
    }
    for (const [name, claim] of claims) {
      lines.push(
        `  ${name} ${claim.state} ${claim.lastTurnStart ?? "-"} ${claim.lastTurnEnd ?? "-"}`
      );
    }
  }
  return lines.join("\n");
}

function appsNotInstalled(
  apps:
    | { readonly implement?: boolean | undefined; readonly review?: boolean | undefined }
    | undefined,
  repo: string
): string | undefined {
  if (apps === undefined) return undefined;
  const missing = [
    ...(apps.implement === true ? [] : ["implement"]),
    ...(apps.review === true ? [] : ["review"]),
  ];
  if (missing.length === 0) return undefined;
  const subject = missing.length === 1 ? "App is" : "Apps are";
  return `the ${missing.join(" and ")} ${subject} not installed on ${repo}`;
}
