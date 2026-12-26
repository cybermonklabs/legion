import { createHash } from "node:crypto";
import { readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const query = `query($owner: String!, $name: String!, $endCursor: String) {
  repository(owner: $owner, name: $name) {
    nameWithOwner
    pullRequests(states: OPEN, first: 100, after: $endCursor, orderBy: {field: CREATED_AT, direction: ASC}) {
      totalCount
      nodes { number isCrossRepository reviewDecision headRefOid }
      pageInfo { hasNextPage endCursor }
    }
  }
}`;

const scanLimit = 5;
const scanTimeout = 40_000;
const dispatchTimeout = 20_000;
const headPattern = /^[a-f\d]{40}$/i;

type ReviewDecision = "APPROVED" | "CHANGES_REQUESTED" | "REVIEW_REQUIRED" | null;
type PullRequest = [number, false] | [number, true, ReviewDecision, string];
type ApprovedFork = { number: number; head: string };

function readObject(value: unknown, field: string) {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new Error(`Invalid ${field}`);
  }
  return value as Record<string, unknown>;
}

function readSnapshot(pages: unknown, repo: string) {
  if (!Array.isArray(pages) || pages.length === 0) {
    throw new Error("GitHub returned no pull request pages");
  }

  const seen = new Set<number>();
  const cursors = new Set<string>();
  const open: PullRequest[] = [];
  let expectedCount: number | undefined;
  for (const [index, value] of pages.entries()) {
    const page = readObject(value, "GitHub GraphQL page");
    if ("errors" in page) throw new Error(`GitHub reported GraphQL errors on page ${index + 1}`);

    const data = readObject(page.data, "GitHub page data");
    const repository = readObject(data.repository, "GitHub repository");
    const { nameWithOwner } = repository;
    if (typeof nameWithOwner !== "string" || nameWithOwner.toLowerCase() !== repo) {
      throw new Error(`GitHub returned a page outside ${repo}`);
    }

    const { totalCount, nodes, pageInfo } = readObject(
      repository.pullRequests,
      "GitHub pull requests"
    );
    if (typeof totalCount !== "number" || !Number.isSafeInteger(totalCount) || totalCount < 0) {
      throw new Error("Invalid GitHub pull request total");
    }
    expectedCount ??= totalCount;
    if (totalCount !== expectedCount) {
      throw new Error("GitHub pull request total changed between pages");
    }

    const { hasNextPage, endCursor } = readObject(pageInfo, "GitHub pull request page info");
    const morePages = index < pages.length - 1;
    if (hasNextPage !== morePages) {
      throw new Error(`Incomplete GitHub pull request pagination at page ${index + 1}`);
    }
    const validCursor = typeof endCursor === "string" && endCursor.trim().length > 0;
    if (!validCursor && (hasNextPage || endCursor !== null)) {
      throw new Error(`Invalid GitHub cursor on page ${index + 1}`);
    }
    if (validCursor) {
      if (cursors.has(endCursor))
        throw new Error(`GitHub repeated the cursor on page ${index + 1}`);
      cursors.add(endCursor);
    }
    if (!Array.isArray(nodes)) throw new Error(`Invalid GitHub pull requests on page ${index + 1}`);
    if (nodes.length === 0 && (pages.length > 1 || totalCount > 0)) {
      throw new Error(`Empty GitHub pull request page ${index + 1}`);
    }

    for (const node of nodes) {
      const { number, isCrossRepository, reviewDecision, headRefOid } = readObject(
        node,
        "GitHub pull request"
      );
      if (typeof number !== "number" || !Number.isSafeInteger(number) || number < 1) {
        throw new Error("Invalid GitHub pull request number");
      }
      if (seen.has(number)) throw new Error(`GitHub repeated pull request #${number}`);
      seen.add(number);
      if (typeof isCrossRepository !== "boolean") {
        throw new Error(`Invalid GitHub fork status for pull request #${number}`);
      }
      if (typeof headRefOid !== "string" || !headPattern.test(headRefOid)) {
        throw new Error(`Invalid GitHub head for pull request #${number}`);
      }
      if (
        reviewDecision !== "APPROVED" &&
        reviewDecision !== "CHANGES_REQUESTED" &&
        reviewDecision !== "REVIEW_REQUIRED" &&
        reviewDecision !== null
      ) {
        throw new Error(`Invalid GitHub review decision for pull request #${number}`);
      }
      open.push(isCrossRepository ? [number, true, reviewDecision, headRefOid] : [number, false]);
    }
  }

  if (seen.size !== expectedCount) {
    throw new Error(`GitHub returned ${seen.size} of ${expectedCount} open pull requests`);
  }
  return open.sort(([a], [b]) => a - b);
}

function scanOpenPullRequests(repo: string) {
  const [owner, name] = repo.split("/");
  const github = Bun.spawnSync(
    [
      "gh",
      "api",
      "graphql",
      "--paginate",
      "--slurp",
      "-f",
      `query=${query}`,
      "-f",
      `owner=${owner}`,
      "-f",
      `name=${name}`,
    ],
    {
      env: {
        ...process.env,
        GH_REPO: repo,
        GH_PROMPT_DISABLED: "1",
      },
      stdin: "ignore",
      stdout: "pipe",
      stderr: "ignore",
      timeout: scanTimeout,
      killSignal: "SIGKILL",
    }
  );
  if (!github.success) {
    throw new Error(
      `GitHub (gh api graphql) exited with status ${github.exitCode ?? github.signalCode ?? "unknown"}`
    );
  }
  let pages: unknown;
  try {
    pages = JSON.parse(github.stdout.toString());
  } catch {
    throw new Error("Invalid GitHub GraphQL JSON");
  }
  return readSnapshot(pages, repo);
}

function stableSnapshot(repo: string) {
  let previous: string | undefined;
  for (let attempt = 1; attempt <= scanLimit; attempt++) {
    try {
      const snapshot = scanOpenPullRequests(repo);
      const signature = JSON.stringify(snapshot);
      if (signature === previous) return snapshot;
      if (previous !== undefined) {
        console.error(
          `GitHub scan ${attempt}/${scanLimit} disagreed with the previous complete scan`
        );
      }
      previous = signature;
    } catch (error) {
      previous = undefined;
      console.error(
        `GitHub scan ${attempt}/${scanLimit} failed. ${error instanceof Error ? error.message : "Unknown error"}`
      );
    }
  }
}

function countReport(header: string, repo: string, forks: ApprovedFork[]) {
  const noun = forks.length === 1 ? "pull request" : "pull requests";
  const lines = forks.map(
    ({ number, head }) => `- [#${number}](https://github.com/${repo}/pull/${number}) \`${head}\``
  );
  const count = `${forks.length} open, approved ${noun} from forks.`;
  return [header, "", count, ...(lines.length ? ["", ...lines] : [])].join("\n");
}

function isCountReport(body: string, header: string, repo: string) {
  const forks: ApprovedFork[] = [];
  for (const line of body.split("\n").slice(4)) {
    const match =
      /^- \[#(\d+)\]\(https:\/\/github\.com\/([^/]+\/[^/]+)\/pull\/\1\) `([a-f\d]{40})`$/i.exec(
        line
      );
    if (!match || match[2] !== repo) return false;
    const number = Number(match[1]);
    if (!Number.isSafeInteger(number) || number <= (forks.at(-1)?.number ?? 0)) return false;
    forks.push({ number, head: match[3] });
  }
  return body === countReport(header, repo, forks);
}

interface Comment {
  id: string;
  body: string;
  ownedRoot: boolean;
}

function readComment(value: unknown, issue: string, session: string, boundary: string): Comment {
  const row = readObject(value, boundary);
  const { id, body, issue_key, author, deleted_at, reply_to, ask_id } = row;
  const { id: authorId, kind, proven } = readObject(author, `${boundary} author`);
  if (
    typeof id !== "string" ||
    !/^[a-z\d-]+$/i.test(id) ||
    typeof body !== "string" ||
    issue_key !== issue ||
    typeof authorId !== "string" ||
    !authorId.trim() ||
    typeof kind !== "string" ||
    !kind.trim() ||
    (proven !== undefined && typeof proven !== "boolean") ||
    !(deleted_at === null || (typeof deleted_at === "string" && deleted_at.length > 0)) ||
    !(reply_to === null || (typeof reply_to === "string" && reply_to.length > 0)) ||
    !(ask_id === null || (typeof ask_id === "string" && ask_id.length > 0))
  ) {
    throw new Error(`Invalid ${boundary} fields`);
  }
  return {
    id,
    body: body.trimEnd(),
    ownedRoot:
      kind === "session" &&
      authorId === session &&
      proven === true &&
      deleted_at === null &&
      reply_to === null &&
      ask_id === null,
  };
}

async function dispatchJson(
  url: string,
  socket: string,
  boundary: string,
  status: number,
  init?: RequestInit
) {
  let response: Response;
  try {
    response = await fetch(url, {
      ...init,
      unix: socket,
      redirect: "error",
      signal: AbortSignal.timeout(dispatchTimeout),
    });
  } catch {
    throw new Error(`${boundary} failed to reach the proxy`);
  }
  if (response.status !== status) throw new Error(`${boundary} returned HTTP ${response.status}`);
  try {
    return (await response.json()) as unknown;
  } catch {
    throw new Error(`${boundary} returned unreadable JSON`);
  }
}

interface Reports {
  url: string;
  socket: string;
  issue: string;
  session: string;
  header: string;
}

async function findReport({ url, socket, issue, session, header }: Reports) {
  const boundary = "Dispatch comment list";
  const rows = await dispatchJson(url, socket, boundary, 200);
  if (!Array.isArray(rows)) throw new Error(`Invalid ${boundary}: expected a full array`);
  let report: Comment | undefined;
  const seen = new Set<string>();
  for (const row of rows) {
    const comment = readComment(row, issue, session, boundary);
    if (seen.has(comment.id)) throw new Error(`Invalid ${boundary}: repeated comment ID`);
    seen.add(comment.id);
    if (comment.ownedRoot && comment.body.split("\n", 1)[0] === header) {
      if (report) throw new Error(`${boundary} contains multiple owned reports for today`);
      report = comment;
    }
  }
  return report;
}

async function publishReport(
  reports: Reports,
  previous: Comment | undefined,
  body: string,
  key: string
) {
  if (previous?.body === body) {
    console.log(`Dispatch comment ${previous.id} already current`);
    return;
  }
  if (previous) {
    const boundary = "Dispatch edit-comment";
    let edit: Bun.SyncSubprocess<"ignore", "ignore">;
    try {
      edit = Bun.spawnSync(
        ["dispatch", "edit-comment", "--comment", previous.id, "--body-file", "-"],
        {
          stdin: Buffer.from(body),
          stdout: "ignore",
          stderr: "ignore",
          timeout: dispatchTimeout,
          killSignal: "SIGKILL",
        }
      );
    } catch {
      throw new Error(`${boundary} failed to start`);
    }
    if (!edit.success || edit.exitCode !== 0) {
      throw new Error(
        `${boundary} exited with status ${edit.exitCode ?? edit.signalCode ?? "unknown"}`
      );
    }
    const edited = await findReport(reports);
    if (edited?.id !== previous.id || edited.body !== body) {
      throw new Error(`${boundary} could not confirm the updated report`);
    }
    console.log(`Dispatch comment ${edited.id} updated`);
    return;
  }

  const boundary = "Dispatch comment create";
  const result = await dispatchJson(reports.url, reports.socket, boundary, 201, {
    method: "POST",
    headers: { "Content-Type": "application/json", "Idempotency-Key": `"${key}"` },
    body: JSON.stringify({ body }),
  });
  const created = readComment(result, reports.issue, reports.session, boundary);
  if (!created.ownedRoot || created.body !== body) {
    throw new Error(`${boundary} could not confirm the new report`);
  }
  console.log(`Dispatch comment ${created.id} created`);
}

function recordFailure(marker: string, text: string) {
  const pending = `${marker}.tmp`;
  writeFileSync(pending, `${text}\n`, { mode: 0o600 });
  renameSync(pending, marker);
}

async function main(args: string[], date: string) {
  const [repoArg, issueArg] = args;
  if (args.length !== 2 || !/^[a-z\d-]+\/[a-z\d_.-]+$/i.test(repoArg) || !issueArg.trim()) {
    throw new Error("Usage: bun scripts/dispatch/fork-census.ts <owner/repo> <issue>");
  }
  const repo = repoArg.toLowerCase();
  const issue = issueArg.trim();
  const scope = createHash("sha256")
    .update(JSON.stringify([repo, issue]))
    .digest("hex");
  const header = `Fork census ${date} UTC ${repo}`;
  const {
    DISPATCH_PROXY_SOCKET: socket,
    DISPATCH_SESSION_ID: session,
    STATE_DIRECTORY: stateDir,
  } = process.env;
  const marker = stateDir ? join(stateDir, `fork-census-${scope}.failed`) : undefined;
  let stateFailed = !marker;
  if (!marker) console.error("Census state requires STATE_DIRECTORY");
  if (marker) {
    try {
      console.error(`Previous unsuccessful census: ${readFileSync(marker, "utf8").trimEnd()}`);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ENOENT") {
        stateFailed = true;
        console.error("Could not read the census state marker");
      }
    }
    try {
      recordFailure(marker, `${header}. No stable Dispatch report was confirmed.`);
    } catch {
      stateFailed = true;
      console.error("Could not record the census state marker");
    }
  }

  try {
    if (!socket?.trim() || !session?.trim()) {
      throw new Error(
        "Dispatch comment list requires DISPATCH_PROXY_SOCKET and DISPATCH_SESSION_ID"
      );
    }
    const snapshot = stableSnapshot(repo);
    const reports = {
      url: `http://dispatch/api/v1/issues/${encodeURIComponent(issue)}/comments`,
      socket,
      issue,
      session,
      header,
    };
    const unknown = "UNKNOWN. GitHub pull request scans did not agree.";
    if (!snapshot) console.error(`${header}. ${unknown}`);
    const current = await findReport(reports);
    if (!snapshot && current && isCountReport(current.body, header, repo)) {
      throw new Error("UNKNOWN. Keeping today's confirmed Dispatch report.");
    }
    const forks: ApprovedFork[] = [];
    for (const [number, fromFork, decision, head] of snapshot ?? []) {
      if (fromFork && decision === "APPROVED") forks.push({ number, head });
    }
    const body = snapshot ? countReport(header, repo, forks) : `${header}\n\n${unknown}`;
    await publishReport(reports, current, body, `fork-census:${date}:${scope}`);
    if (!snapshot) throw new Error("Dispatch recorded UNKNOWN for today's census");
    if (stateFailed) return 1;
    if (marker) {
      try {
        rmSync(marker, { force: true });
      } catch {
        throw new Error("Could not clear the confirmed census state marker");
      }
    }
    return 0;
  } catch (error) {
    const reason = error instanceof Error ? error.message : "Unknown census failure";
    console.error(reason);
    if (marker) {
      try {
        recordFailure(marker, `${header}. ${reason}`);
      } catch {
        console.error("Could not record the unsuccessful census state marker");
      }
    }
    return 1;
  }
}

try {
  const date = new Date().toISOString().slice(0, 10);
  process.exitCode = await main(Bun.argv.slice(2), date);
} catch (error) {
  console.error(error instanceof Error ? error.message : String(error));
  process.exitCode = 1;
}
