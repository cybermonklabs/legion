import {
  canonicalReviewId,
  githubPendingDeploymentsRoute,
  githubReviewRoute,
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

function requiresGithubWritingSession(row: Row) {
  return (
    isGithubReview(row) || (row.service === "github" && row.route === githubPendingDeploymentsRoute)
  );
}

function location(row: Row) {
  return JSON.stringify([
    row.service,
    row.repository ?? null,
    row.route,
    row.item,
    row.revision ?? null,
    isGithubReview(row) ? canonicalReviewId(row.review_id) : null,
  ]);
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
  const expected = new Map<string, Row>();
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
    const key = location(act);
    if (expected.has(key)) throw new Error("Expected acts contain a duplicate source location");
    expected.set(key, act);
  }
  const responses = new Map<string, Row[]>();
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
      !writeMethods.includes(row.method)
    )
      continue;
    const key = location(row);
    if (!expected.has(key)) continue;
    const matching = responses.get(key) ?? [];
    matching.push(row);
    responses.set(key, matching);
  }
  const failures = [];
  for (const [key, act] of expected) {
    const matches = responses.get(key) ?? [];
    const [response] = matches;
    const reason =
      matches.length !== 1
        ? "response_count"
        : response.credential !== act.credential
          ? "credential"
          : requiresGithubWritingSession(act) && response.session !== act.session
            ? "session"
            : response.judge_session !== act.judge_session
              ? "judge_session"
              : null;
    if (reason) failures.push({ item: act.item, reason, responses: matches.length });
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
