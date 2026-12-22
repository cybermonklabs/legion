// Run one case on two fresh results-fixture stacks, leaving the many-heads database untouched:
//   bun scripts/e2e/results-stored-ci.ts CASE LEGACY_STACK.json CANDIDATE_STACK.json
// Both stack.json files use the results-many-heads.sh fields dispatch_url, github_url and
// nats_url. Each stack has its own empty migrated PostgreSQL database, fresh Envoy notification
// stream, fake GitHub, and running Dispatch. Both enable fixture dev sign-in and use the same
// fixture agent token. The candidate's CI lane must already be activated through its real intake
// and the activation must be more than ten minutes old by that database's clock. Keep GitHub
// repair/reconcile jobs idle while measuring requests, as the scratch results-rule rig does.
// Use the candidate's DATABASE_URL/NATS_URLS to run `envoy-dispatch ci-lane activate
// --generation 1 --id results-stored-ci --evidence FILE` on the live stack, with evidence for
// the fixture's CI-copy receiver, then retain that database and stream until the age gate opens.
// Supply RESULTS_STORED_CI_{LEGACY_DATABASE_URL,CANDIDATE_DATABASE_URL,AGENT_TOKEN,BINARY,APP_CLIENT_ID,APP_PEM}.
// The candidate binary and App credentials must be the ones used by the candidate server.
import { fileURLToPath } from "node:url";
import { connect } from "nats";
import {
  awaitDeliveryIntake,
  devSignIn,
  dispatchCall,
  issuePath,
  type Json,
  psql,
  publishPullRequestEnvelope,
  publishRoleHolders,
} from "./lib/dispatch-results-rig";
import {
  observeStoredCIGet,
  runStoredCIBackfill,
  storedCICases,
  storedCIFixtureURL,
  storedCIGetProblems,
  storedCILegacyControlProblems,
  storedCIPartialGitHubSeed,
  type StoredCITarget,
} from "./lib/results-stored-ci";
import { type JsonValue, objectOf, textOf } from "./results-many-heads-answers";

interface Stack {
  readonly dispatch_url: string;
  readonly github_url: string;
  readonly nats_url: string;
}

const project = "RSC";
const session = "results-stored-ci-e2e";
const repo = "acme/results-stored-ci";
const target: StoredCITarget = {
  repo,
  ownRepo: repo,
  sha: `9508${"0".repeat(32)}0401`,
  pull: 401,
  check: "c-ci",
  run: "proof",
};

async function readStack(path: string): Promise<Stack> {
  const data = objectOf((await Bun.file(path).json()) as JsonValue);
  return {
    dispatch_url: storedCIFixtureURL(textOf(data.dispatch_url), "http:"),
    github_url: storedCIFixtureURL(textOf(data.github_url), "http:"),
    nats_url: storedCIFixtureURL(textOf(data.nats_url), "nats:"),
  };
}

function setting(name: string): string {
  const value = Bun.env[`RESULTS_STORED_CI_${name}`];
  if (!value) throw new Error(`RESULTS_STORED_CI_${name} is required`);
  return value;
}

async function seed(stack: Stack, databaseUrl: string, agentToken: string, partial: boolean) {
  if ((await psql(databaseUrl, "select count(*) from pull_request_heads")) !== "0") {
    throw new Error("the stored CI fixture requires an empty pull request head table");
  }
  const base = stack.dispatch_url;
  const cookie = await devSignIn(base, "alice");
  const person = { Cookie: cookie, Origin: new URL(base).origin };
  const agent = { Authorization: `Bearer ${agentToken}` };
  const actor = { kind: "session", id: session };
  const installed = {
    actions: "read",
    contents: "read",
    default_branch: "main",
    installation_id: 9508,
    pull_requests: "read",
  };
  await dispatchCall(stack.github_url, "PUT", "/__fixture/repos", {}, { [repo]: installed });
  await dispatchCall(base, "POST", "/api/v1/projects", person, { key: project, name: "One historical CI head" });
  await dispatchCall(base, "PUT", `/api/v1/projects/${project}/default-repository`, agent, { repo, actor });
  const created = await dispatchCall(base, "POST", "/api/v1/issues", person, {
    force: true,
    project,
    title: "Read the repository's recorded CI at one head",
    spec: ":::requirement{#r1}\nThe proof check has complete passing evidence.\n:::\n",
  });
  const key = textOf(objectOf(created as JsonValue).key);
  if (!/^RSC-[1-9][0-9]*$/.test(key)) throw new Error("fixture issue creation returned no RSC key");
  await dispatchCall(base, "POST", issuePath(key, "/artifacts"), agent, {
    actor,
    name: "verification.md",
    content: `How ${key} is proved.\n\n:::check{#c-ci serves="dispatch://${key}/spec#b-r1" surface="cli" ci_check="proof" negative_control="Withhold the proof run and the check reads not known."}\nThe proof check passes.\n:::\n`,
  });
  await publishRoleHolders(base, agentToken, key, { tester: session });
  const at = new Date().toISOString();
  const pull = {
    base_ref: "main",
    body: `Work for ${key}`,
    head_ref: key.toLowerCase(),
    head_repo: repo,
    head_sha: target.sha,
    state: "open",
    title: `${key}: prove recorded CI`,
    updated_at: at,
  };
  const githubSeed: Json = {
    [repo]: {
      ...installed,
      commit_pulls: { [target.sha]: [target.pull] },
      pulls: { [target.pull]: pull },
      check_runs: {
        [target.sha]: [{
          id: 9508401,
          check_suite_id: 9508402,
          completed_at: at,
          conclusion: "success",
          name: target.run,
          status: "completed",
        }],
      },
    },
  };
  await dispatchCall(stack.github_url, "PUT", "/__fixture/repos", {}, partial ? storedCIPartialGitHubSeed(githubSeed, target) : githubSeed);
  const nats = await connect({ name: session, servers: stack.nats_url });
  try {
    await awaitDeliveryIntake(nats, 60_000, 250);
    await publishPullRequestEnvelope(nats, repo, {
      ...pull,
      action: "opened",
      kind: "pr",
      merged: "false",
      number: String(target.pull),
      repo,
      url: `https://github.com/${repo}/pull/${target.pull}`,
    }, session);
    const expected = `${repo}|${target.pull}|${target.sha}|${key}`;
    const until = performance.now() + 60_000;
    for (;;) {
      const head = await psql(databaseUrl, `select repo, number, head_sha, issue_key from pull_request_heads where state = 'open'`);
      if (head === expected) break;
      if (performance.now() >= until) throw new Error(`PR intake holds ${head || "no open head"}; expected ${expected}`);
      await Bun.sleep(250);
    }
  } finally {
    await nats.close();
  }
  return {
    githubSeed,
    read: async () => (await dispatchCall(base, "GET", issuePath(key, "/results"), agent)) as JsonValue,
  };
}

const [which, legacyPath, candidatePath] = Bun.argv.slice(2);
if (Bun.argv.length !== 5 || which === undefined || legacyPath === undefined || candidatePath === undefined || !Object.hasOwn(storedCICases, which)) {
  console.error(`usage: bun scripts/e2e/results-stored-ci.ts <${Object.keys(storedCICases).join("|")}> LEGACY_STACK.json CANDIDATE_STACK.json`);
  process.exit(2);
}
const [legacy, candidate] = await Promise.all([readStack(legacyPath), readStack(candidatePath)]);
const legacyDB = storedCIFixtureURL(setting("LEGACY_DATABASE_URL"), "postgres:", "postgresql:");
const candidateDB = storedCIFixtureURL(setting("CANDIDATE_DATABASE_URL"), "postgres:", "postgresql:");
if (legacyDB === candidateDB || legacy.dispatch_url === candidate.dispatch_url || legacy.nats_url === candidate.nats_url || legacy.github_url === candidate.github_url) {
  throw new Error("the stored CI control and candidate require separate stacks");
}
const agentToken = setting("AGENT_TOKEN");
const binary = setting("BINARY");
const appClientId = setting("APP_CLIENT_ID");
const appPem = setting("APP_PEM");
const partial = which === "partial";
const legacySetup = await seed(legacy, legacyDB, agentToken, partial);
const legacyRead = await observeStoredCIGet(legacy.github_url, legacySetup.read);
const controlProblems = storedCILegacyControlProblems(legacyRead, target, "pull-request");
if (controlProblems.length > 0) throw new Error(controlProblems.join("\n"));
console.log(JSON.stringify({ legacyCISends: legacyRead.ciSends }));

const candidateSetup = await seed(candidate, candidateDB, agentToken, false);
const writer = await runStoredCIBackfill(
  {
    binary,
    cwd: fileURLToPath(new URL("../../", import.meta.url)),
    databaseUrl: candidateDB,
    natsUrl: candidate.nats_url,
    githubUrl: candidate.github_url,
    appClientId,
    appPem,
    owners: ["acme"],
    githubSeed: candidateSetup.githubSeed,
  },
  target,
  which as keyof typeof storedCICases
);
console.log(JSON.stringify({ case: which, target, writer }));
const candidateRead = await observeStoredCIGet(candidate.github_url, candidateSetup.read);
console.log(JSON.stringify({ case: which, candidate: candidateRead }));
const problems = storedCIGetProblems(candidateRead, target, "pull-request");
if (problems.length > 0) throw new Error(problems.join("\n"));
