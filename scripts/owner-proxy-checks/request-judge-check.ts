import {
  canonicalDeploymentState,
  canonicalEnvironmentId,
  canonicalReviewId,
  canonicalRunAttempt,
  dispatchAnswerRequestItem,
  githubPendingDeploymentsRoute,
  githubReviewRoute,
  isDispatchAnswerRoute,
  isRecordedDispatchAnswer,
  judgeSessionId,
} from "./request-evidence";

const writeMethods = ["POST", "PUT", "PATCH", "DELETE"];

type Row = Record<string, unknown>;

function rowOf(value: unknown): Row {
  if (value === null || typeof value !== "object" || Array.isArray(value)) {
    throw new Error("Expected an evidence row");
  }
  return value as Row;
}

function isGithubReview(row: Row) {
  return row.service === "github" && row.route === githubReviewRoute;
}

function isGithubDeployment(row: Row) {
  return row.service === "github" && row.route === githubPendingDeploymentsRoute;
}

function requiresGithubWritingSession(row: Row) {
  return isGithubReview(row) || isGithubDeployment(row);
}

function location(row: Row, attempt?: number, environmentId?: string) {
  return JSON.stringify([
    row.service,
    row.repository ?? null,
    row.route,
    row.item,
    isGithubDeployment(row) ? (attempt ?? null) : (row.revision ?? null),
    isGithubReview(row) ? canonicalReviewId(row.review_id) : null,
    environmentId ?? null,
  ]);
}

function expectedRunAttempt(act: Row): number {
  const explicit = canonicalRunAttempt(act.run_attempt);
  if (act.run_attempt !== undefined && explicit === undefined)
    throw new Error("A deployment run_attempt must be a positive safe integer");

  let fromRevision: number | undefined;
  if (act.revision !== undefined) {
    const parts =
      typeof act.revision === "string" && /^([1-9][0-9]*):([1-9][0-9]*)$/.exec(act.revision);
    if (parts && parts[1] === act.item) fromRevision = canonicalRunAttempt(Number(parts[2]));
    if (fromRevision === undefined)
      throw new Error("A deployment revision must name the expected run ID and attempt");
  }
  if (explicit !== undefined && fromRevision !== undefined && explicit !== fromRevision)
    throw new Error("Deployment run_attempt and revision name different attempts");
  const attempt = explicit ?? fromRevision;
  if (attempt === undefined) throw new Error("An expected deployment act needs a run attempt");
  return attempt;
}

function responseEnvironmentIds(row: Row) {
  if (!Array.isArray(row.environment_ids)) return;
  const ids = new Set<string>();
  for (const value of row.environment_ids) {
    const id = canonicalEnvironmentId(value);
    if (!id) return;
    ids.add(id);
  }
  return ids;
}

async function main(): Promise<number> {
  const [manifestPath, logPath] = process.argv.slice(2);
  if (!manifestPath || !logPath || process.argv.length !== 4) {
    throw new Error("Usage: bun request-judge-check.ts EXPECTED_ACTS.json REQUESTS.jsonl");
  }
  const manifest: unknown = await Bun.file(manifestPath).json();
  if (!Array.isArray(manifest) || manifest.length === 0) {
    throw new Error("Expected a nonempty manifest of independently identified acts");
  }
  const expected = new Map<string, { act: Row; environmentId?: string }>();
  const deploymentScopes = new Map<string, boolean>();
  for (const value of manifest) {
    const act = rowOf(value);
    if (
      (act.service !== "dispatch" && act.service !== "github") ||
      typeof act.route !== "string" ||
      !act.route ||
      typeof act.item !== "string" ||
      !act.item ||
      typeof act.credential !== "string" ||
      !act.credential ||
      !judgeSessionId(act.judge_session)
    ) {
      throw new Error(
        "Each act needs its source, route, item, credential identifier and judging session"
      );
    }
    if (
      requiresGithubWritingSession(act) &&
      ((isGithubReview(act) && !canonicalReviewId(act.review_id)) ||
        typeof act.repository !== "string" ||
        !act.repository ||
        typeof act.session !== "string" ||
        !act.session)
    ) {
      throw new Error(
        isGithubReview(act)
          ? "Each GitHub review needs its repository, native review ID and writing session"
          : "Each GitHub deployment decision needs its repository and writing session"
      );
    }
    let environmentId: string | undefined;
    let attempt: number | undefined;
    if (isGithubDeployment(act)) {
      attempt = expectedRunAttempt(act);
      environmentId = canonicalEnvironmentId(act.environment_id);
      if (act.environment_id !== undefined && !environmentId)
        throw new Error("A deployment environment_id must be a canonical positive integer string");
      if (act.state !== undefined && canonicalDeploymentState(act.state) === undefined)
        throw new Error("A deployment state must be approved or rejected");
      const run = location(act, attempt);
      const scoped = environmentId !== undefined;
      const existingScope = deploymentScopes.get(run);
      if (existingScope !== undefined && existingScope !== scoped)
        throw new Error(
          "Expected deployment acts for one run must all declare or omit environment_id"
        );
      deploymentScopes.set(run, scoped);
    }
    const key = location(act, attempt, environmentId);
    if (expected.has(key)) throw new Error("Expected acts contain a duplicate source location");
    expected.set(key, { act, environmentId });
  }
  const responses = new Map<string, Row[]>();
  const unknownDeployments = new Map<string, Set<string> | null>();
  const evidence = (await Bun.file(logPath).text()).trim();
  if (!evidence) throw new Error("The recorder contains no request evidence");
  for (const line of evidence.split("\n")) {
    const row = rowOf(JSON.parse(line));
    if (
      row.phase !== "response" ||
      typeof row.status !== "number" ||
      row.status < 200 ||
      row.status >= 300 ||
      typeof row.method !== "string" ||
      !writeMethods.includes(row.method) ||
      (isGithubDeployment(row) && row.method !== "POST")
    )
      continue;
    if (row.service === "dispatch" && isDispatchAnswerRoute(row.route)) {
      if (!isRecordedDispatchAnswer(row)) continue;
      const reply = rowOf(row.reply);
      const item = dispatchAnswerRequestItem(row, reply);
      if (!item || item !== reply.item) continue;
    }
    const deployment = isGithubDeployment(row);
    const attempt = deployment ? canonicalRunAttempt(row.run_attempt) : undefined;
    const environments = deployment ? responseEnvironmentIds(row) : undefined;
    const base = location(row, attempt);
    if (deployment && attempt === undefined) {
      const previous = unknownDeployments.get(base);
      if (!environments?.size) unknownDeployments.set(base, null);
      else if (previous !== null)
        unknownDeployments.set(base, new Set([...(previous ?? []), ...environments]));
      continue;
    }
    const keys = deploymentScopes.get(base)
      ? Array.from(environments ?? [], (id) => location(row, attempt, id))
      : [base];
    for (const key of keys) {
      if (!expected.has(key)) continue;
      const matching = responses.get(key) ?? [];
      matching.push(row);
      responses.set(key, matching);
    }
  }
  const failures = [];
  for (const [key, { act, environmentId }] of expected) {
    const matches = responses.get(key) ?? [];
    const [response] = matches;
    let reason: string | undefined;
    const unknown = isGithubDeployment(act) ? unknownDeployments.get(location(act)) : undefined;
    if (unknown !== undefined && (unknown === null || !environmentId || unknown.has(environmentId)))
      reason = "run_attempt_unknown";
    else if (matches.length !== 1) reason = "response_count";
    else if (
      isGithubDeployment(act) &&
      environmentId === undefined &&
      responseEnvironmentIds(response)?.size !== 1
    )
      reason = "environment_count";
    else if (response.credential !== act.credential) reason = "credential";
    else if (requiresGithubWritingSession(act) && response.session !== act.session)
      reason = "session";
    else if (response.judge_session !== act.judge_session) reason = "judge_session";
    else if (isGithubDeployment(act) && act.state !== undefined && response.state !== act.state)
      reason = "deployment_state_unknown";
    if (reason) {
      failures.push({
        item: act.item,
        ...(environmentId === undefined ? {} : { environment_id: environmentId }),
        reason,
        responses: matches.length,
      });
    }
  }
  console.log(JSON.stringify({ checked: expected.size, mismatches: failures.length, failures }));
  return failures.length === 0 ? 0 : 1;
}

try {
  process.exitCode = await main();
} catch (error) {
  console.error(
    error instanceof SyntaxError
      ? "Invalid JSON evidence"
      : error instanceof Error && !Reflect.has(error, "path")
        ? error.message
        : "Could not read evidence"
  );
  process.exitCode = 2;
}
