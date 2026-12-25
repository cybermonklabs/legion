const query = `query($owner: String!, $name: String!, $endCursor: String) {
  repository(owner: $owner, name: $name) {
    nameWithOwner
    pullRequests(states: OPEN, first: 100, after: $endCursor, orderBy: {field: CREATED_AT, direction: ASC}) {
      totalCount
      nodes { number isCrossRepository reviewDecision }
      pageInfo { hasNextPage endCursor }
    }
  }
}`;

class PullRequestTotalChanged extends Error {}

function githubObject(value: unknown, field: string) {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new Error(`Invalid GitHub ${field}`);
  }
  return value as Record<string, unknown>;
}

function approvedForkNumbers(pages: unknown, repo: string) {
  if (!Array.isArray(pages) || pages.length === 0) {
    throw new Error("GitHub returned no pull request pages");
  }

  const seen = new Set<number>();
  const approved: number[] = [];
  let expectedCount: number | undefined;
  for (const [index, value] of pages.entries()) {
    const page = githubObject(value, "GraphQL page");
    if ("errors" in page) throw new Error(`GitHub reported GraphQL errors on page ${index + 1}`);

    const data = githubObject(page.data, "page data");
    const repository = githubObject(data.repository, "repository");
    const { nameWithOwner } = repository;
    if (typeof nameWithOwner !== "string" || nameWithOwner.toLowerCase() !== repo.toLowerCase()) {
      throw new Error(`GitHub returned a page outside ${repo}`);
    }

    const { totalCount, nodes, pageInfo } = githubObject(repository.pullRequests, "pull requests");
    if (typeof totalCount !== "number" || !Number.isSafeInteger(totalCount) || totalCount < 0) {
      throw new Error("Invalid GitHub pull request total");
    }
    expectedCount ??= totalCount;
    if (totalCount !== expectedCount) {
      throw new PullRequestTotalChanged("GitHub pull request total changed between pages");
    }

    const { hasNextPage, endCursor } = githubObject(pageInfo, "pull request page info");
    const morePages = index < pages.length - 1;
    if (hasNextPage !== morePages) {
      throw new Error(`Incomplete GitHub pull request pagination at page ${index + 1}`);
    }
    const validCursor = typeof endCursor === "string" && endCursor.length > 0;
    if (!validCursor && (hasNextPage || endCursor !== null)) {
      throw new Error(`Invalid GitHub cursor on page ${index + 1}`);
    }
    if (!Array.isArray(nodes)) throw new Error(`Invalid GitHub pull requests on page ${index + 1}`);

    for (const node of nodes) {
      const { number, isCrossRepository, reviewDecision } = githubObject(node, "pull request");
      if (typeof number !== "number" || !Number.isSafeInteger(number) || number < 1) {
        throw new Error("Invalid GitHub pull request number");
      }
      if (seen.has(number)) throw new Error(`GitHub repeated pull request #${number}`);
      seen.add(number);
      if (typeof isCrossRepository !== "boolean") {
        throw new Error(`Invalid GitHub fork status for pull request #${number}`);
      }
      switch (reviewDecision) {
        case "APPROVED":
          if (isCrossRepository) approved.push(number);
          break;
        case "CHANGES_REQUESTED":
        case "REVIEW_REQUIRED":
        case null:
          break;
        default:
          throw new Error(`Invalid GitHub review decision for pull request #${number}`);
      }
    }
  }

  if (seen.size !== expectedCount) {
    throw new Error(`GitHub returned ${seen.size} of ${expectedCount} open pull requests`);
  }
  return approved.sort((a, b) => a - b);
}

function readApprovedForks(repo: string) {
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
      stderr: "inherit",
    }
  );
  if (!github.success) throw new Error(`gh api graphql exited with status ${github.exitCode}`);
  return approvedForkNumbers(JSON.parse(github.stdout.toString()), repo);
}

function main(args: string[]) {
  const [repo, issue] = args;
  if (args.length !== 2 || !/^[a-z\d-]+\/[a-z\d_.-]+$/i.test(repo) || !issue.trim()) {
    throw new Error("Usage: bun scripts/dispatch/fork-census.ts <owner/repo> <issue>");
  }

  let numbers: number[];
  for (let attempt = 1; ; attempt += 1) {
    try {
      numbers = readApprovedForks(repo);
      break;
    } catch (error) {
      if (!(error instanceof PullRequestTotalChanged) || attempt === 3) throw error;
      console.error(`${error.message}. Reading the list again.`);
    }
  }

  const date = new Date().toISOString().slice(0, 10);
  const noun = numbers.length === 1 ? "pull request" : "pull requests";
  const report = [`${date} UTC. ${numbers.length} open, approved ${noun} from forks of ${repo}.`];
  if (numbers.length > 0) {
    const links = numbers.map(
      (number) => `[#${number}](https://github.com/${repo}/pull/${number})`
    );
    report.push("", links.join(", "));
  }

  const dispatch = Bun.spawnSync(["dispatch", "comment", "--issue", issue, "--body-file", "-"], {
    stdin: Buffer.from(`${report.join("\n")}\n`),
    stdout: "inherit",
    stderr: "inherit",
  });
  if (!dispatch.success) console.error(`dispatch comment exited with status ${dispatch.exitCode}`);
  return dispatch.exitCode;
}

try {
  process.exitCode = main(Bun.argv.slice(2));
} catch (error) {
  console.error(error instanceof Error ? error.message : String(error));
  process.exitCode = 1;
}
