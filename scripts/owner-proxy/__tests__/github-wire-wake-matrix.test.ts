import { afterAll, beforeAll, expect, test } from "bun:test";
import type { WorkItem } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import type { ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { startDispatchRelay } from "./github-wire-dispatch-relay.fixture.ts";
import {
  assertGitHubWireRequests,
  canonicalGitHubWireRoute,
  confirmedGitHubWireFailure,
  emitGitHubWireEvidence,
  type GitHubWireFault,
  githubFailureRead,
  githubWirePaths,
  recordGitHubFault,
  recordGitHubWireRequest,
} from "./github-wire-fixture.ts";
import inventory from "./github-wire-inventory.json";
import { type Case, faultKinds, route, type WakePath } from "./github-wire-matrix-cases.ts";
import { definitiveDeploymentProfile, deploymentCases } from "./github-wire-matrix-deployments.ts";
import { reviewCases } from "./github-wire-matrix-reviews.ts";
import {
  createGithubWireExecutables,
  createGithubWireWakeDriver,
  type GithubWireTrace,
  type GithubWireWakeDriver,
} from "./github-wire-wake-driver.ts";

const cases = [...reviewCases, ...deploymentCases];
const transportOnly = [
  "/repos/example/managed/pulls?state=open",
  "/repos/example/managed/pulls?state=open&page=2",
];
const namedArgs = ["--github-event-json", "-"];
const bazelSmoke =
  process.env.LEGION_CASE_CAP_TARGET === "//scripts/owner-proxy:bun_test_github_wire";
const inProcessGitHubBroker = !bazelSmoke;
let dispatchRelay: Awaited<ReturnType<typeof startDispatchRelay>> | undefined;
let executables: Awaited<ReturnType<typeof createGithubWireExecutables>> | undefined;

if (inProcessGitHubBroker) {
  beforeAll(async () => {
    executables = await createGithubWireExecutables();
    dispatchRelay = await startDispatchRelay();
  });
  afterAll(async () => {
    try {
      await dispatchRelay?.close();
    } finally {
      await executables?.close();
    }
  });
}

function latestItem(rows: readonly ProxyEntry[], item: string) {
  return rows.findLast(
    (row) =>
      row.item === item &&
      ["found", "judging", "retry", "slot_free", "verdict", "verdict_before"].includes(row.type)
  );
}

function revisionJob(work: WorkItem | undefined) {
  const revision = work?.revision;
  return revision !== null && typeof revision === "object" && !Array.isArray(revision)
    ? revision.job_id
    : undefined;
}

function traceEvidence(trace: GithubWireTrace) {
  return {
    run: trace.run,
    command: trace.command,
    method: trace.method,
    sequence: trace.sequence,
    url: trace.url,
    status: trace.status,
    fault: trace.fault,
    outcome: trace.outcome,
  };
}

test("every inventory shape has its own command path or an independent transport probe", () => {
  const runnable = new Set(cases.map(({ url }) => canonicalGitHubWireRoute(url)));
  expect(runnable.size).toBe(cases.length);
  for (const scenario of cases) {
    expect(githubWirePaths(canonicalGitHubWireRoute(scenario.url))).toEqual(
      scenario.named === true ? ["periodic", "named"] : ["periodic"]
    );
  }
  for (const url of transportOnly) runnable.add(canonicalGitHubWireRoute(url));
  expect([...runnable].sort()).toEqual([...inventory].sort());
});

test("a genuine named review reads the named pull and never starts listing, searches, or deployment discovery", async () => {
  const listing = reviewCases.find(
    ({ url }) => url === "/orgs/example/repos?type=all&per_page=100"
  );
  if (!listing) throw new Error("The wire inventory lacks an organization repository listing");
  const review = await listing.profile();
  if (!review.delivery) throw new Error("The listing profile has no named review event");
  const deployment = await deploymentCases[0].profile();
  const driver = await createGithubWireWakeDriver({
    ...deployment.options,
    inProcessGitHubRead: bazelSmoke,
    inProcessGitHubBroker,
    dispatchRelaySocket: dispatchRelay?.socket,
    executableDirectory: executables?.directory,
    kinds: { deployments: "shadow", code_owner_reviews: "shadow" },
    projects: review.options.projects,
    projectRepositories: {
      ...deployment.options.projectRepositories,
      ...review.options.projectRepositories,
    },
    routes: [...deployment.responses, ...review.responses].map(([path, reply]) =>
      route(path, reply)
    ),
  });
  try {
    const result = await driver.wake(namedArgs, review.delivery);
    const actual = result.trace.map(({ url }) => canonicalGitHubWireRoute(url));
    expect(result.exitCode).toBe(0);
    expect(result.work.map(({ item }) => item)).toEqual([review.item]);
    expect(result.work[0]?.source_observed_at).toBe("2026-12-31T12:00:00.000Z");
    expect(actual).toContain("/repos/{org}/{repo}/pulls/{number}");
    expect(actual).toContain("/repos/{org}/{repo}/issues/{number}/events?per_page=100");
    const prohibited = cases.filter(({ named }) => named !== true);
    expect(
      actual.filter((shape) =>
        prohibited.some(({ url }) => canonicalGitHubWireRoute(url) === shape)
      )
    ).toEqual([]);
    for (const url of transportOnly) expect(actual).not.toContain(canonicalGitHubWireRoute(url));
    emitGitHubWireEvidence({
      outcome: "named-routing",
      run: result.run,
      item: review.item,
      requests: result.trace.map(traceEvidence),
    });
  } finally {
    await driver.close();
  }
});

async function exercise(scenario: Case, path: WakePath, fault: GitHubWireFault) {
  const shape = canonicalGitHubWireRoute(scenario.url);
  const evidence: Record<string, unknown> = {
    shape,
    case: scenario.name,
    path,
    stage: scenario.stage,
    fault,
    outcome: "failed",
  };
  const problems: string[] = [];
  const errors: unknown[] = [];
  let fixture: GithubWireWakeDriver | undefined;
  let observedFault: GithubWireTrace | undefined;
  try {
    const profile = await scenario.profile();
    evidence.item = profile.item;
    evidence.sibling = profile.sibling;
    evidence.failureScope = profile.failureScope ?? "item";
    const good = profile.responses.get(scenario.url);
    if (!good) throw new Error(`Missing clean response for ${scenario.url}`);
    const driver = await createGithubWireWakeDriver({
      ...profile.options,
      inProcessGitHubBroker,
      dispatchRelaySocket: dispatchRelay?.socket,
      executableDirectory: executables?.directory,
      parallelJudges: scenario.stage === "packet",
      inProcessGitHubRead:
        bazelSmoke &&
        path === "periodic" &&
        fault === "503" &&
        scenario.name === "deployment gate proof" &&
        /\/attempts\/[^/]+\/jobs\?page=/.test(shape),
      routes: [...profile.responses].map(([url, reply]) => route(url, reply)),
    });
    fixture = driver;
    const firstWake = () => {
      if (path === "periodic") return driver.wake();
      if (!profile.delivery) throw new Error(`Missing named delivery for ${scenario.name}`);
      return driver.wake(namedArgs, profile.delivery);
    };
    let healthyOrigin: WorkItem | undefined;
    if (profile.siblingDelivery && (scenario.stage === "discovery" || path === "named")) {
      const sibling = await driver.wake(namedArgs, profile.siblingDelivery);
      healthyOrigin = sibling.work.find(({ item }) => item === profile.sibling);
      expect(sibling.exitCode, sibling.stdout + sibling.stderr).toBe(0);
      expect(healthyOrigin?.arrived).toBe(profile.recoveredArrival);
    }
    let work: WorkItem | undefined;
    if (scenario.stage === "packet") {
      const initial = await firstWake();
      work = initial.work.find(({ item }) => item === profile.item);
      healthyOrigin ??= initial.work.find(({ item }) => item === profile.sibling);
      evidence.originWake = { run: initial.run, path: initial.wakePath, work };
      expect(initial.exitCode, initial.stdout + initial.stderr).toBe(0);
      if (!work || !healthyOrigin?.arrived)
        throw new Error(`Wake did not queue ${profile.item} and its healthy sibling`);
      expect(work.source_observed_at).toBe("2026-12-31T12:00:00.000Z");
      if (path === "named")
        expect(initial.trace.some(({ url }) => url.includes("/search/"))).toBe(false);
    }
    const priorRows = new Set((await driver.ledger()).map(({ id }) => id));
    const cutoffMs = 200_000;
    const malformed =
      scenario.stage === "packet" && "json" in profile.malformed
        ? { body: "{", headers: { "content-type": "application/json" } }
        : profile.malformed;
    const response =
      fault === "503"
        ? { status: 503 }
        : fault === "malformed"
          ? malformed
          : { ...good, pauseMs: cutoffMs + 1 };
    const scripted = route(scenario.url, { ...response, fault });
    driver.setRoute(scripted);
    const priorSequence = driver.trace().at(-1)?.sequence ?? 0;
    const affected = work ? driver.judge(work) : firstWake();
    let pending: GithubWireTrace | undefined;
    if (fault === "cutoff") {
      const waiter = driver.waitForRequest("GET", scripted.url, priorSequence);
      const started = await Promise.race([waiter.promise, affected.then(() => undefined)]).finally(
        waiter.cancel
      );
      if (started?.outcome === "pending" && started.fault === "cutoff") pending = started;
    }
    const beganPending = pending !== undefined;
    const siblingJudge =
      work && healthyOrigin && scenario.url !== "/user" ? driver.judge(healthyOrigin) : undefined;
    if (pending) driver.advance(cutoffMs, pending.run);
    const [firstResult, siblingResult] = await Promise.allSettled([affected, siblingJudge]);
    if (firstResult.status === "rejected") throw firstResult.reason;
    if (siblingResult.status === "rejected") throw siblingResult.reason;
    const first = firstResult.value;
    const unaffected = siblingResult.value;
    const target = first.trace.find(
      (row) =>
        row.method === "GET" &&
        row.url === scripted.url &&
        row.fault === fault &&
        (fault === "cutoff"
          ? row.outcome === "cancelled" && row.sequence === pending?.sequence
          : row.outcome === "responded" && row.status === (fault === "503" ? 503 : 200))
    );
    if (target && (fault !== "cutoff" || beganPending)) {
      evidence.faultRequest = traceEvidence(target);
      if (fault === "malformed") evidence.injectedResponse = response;
      evidence.beganPending = beganPending;
      if (profile.download && target.requestHeaders.authorization !== undefined)
        problems.push("Signed download received a bearer");
    } else {
      problems.push(`The exact GET did not show ${fault}`);
      evidence.targetRequests = first.trace
        .filter(({ url }) => url === scripted.url)
        .map(traceEvidence);
    }
    const firstRows = (await driver.ledger()).filter(({ id }) => !priorRows.has(id));
    const firstItem = "terminal" in first ? first.terminal : latestItem(firstRows, profile.item);
    const initialWork = "work" in first ? first.work : [];
    if ("wakePath" in first) evidence.originWake = { run: first.run, path: first.wakePath };
    const partialWork = initialWork.find(({ item }) => item === profile.item);
    evidence.first = {
      run: first.run,
      code: first.exitCode,
      item: firstItem,
      error: first.exitCode ? first.stdout + first.stderr : undefined,
      work: initialWork.map(({ item, revision, arrived }) => ({ item, revision, arrived })),
    };
    const receipt =
      target &&
      confirmedGitHubWireFailure(driver.receipts(), target, firstRows, {
        kind: profile.kind,
        item: profile.failureScope === "request" ? undefined : profile.item,
      });
    if (receipt) evidence.receipt = receipt;
    else {
      evidence.sameRunReceipts = driver.receipts().filter(({ run }) => run === first.run);
      evidence.reportRows = firstRows.filter(({ type }) => type === "report");
      problems.push(
        `No confirmed owner receipt for ${githubFailureRead(scripted.url)} in the same invocation`
      );
    }
    if (scenario.stage === "discovery") {
      if (first.exitCode !== 0) problems.push("The affected discovery wake failed");
      if (path === "named" && first.trace.some(({ url }) => url.includes("/search/")))
        problems.push("The named wake started periodic review discovery");
      const healthy = initialWork.find(({ item }) => item === profile.sibling);
      evidence.unaffectedWork = healthy;
      if (!healthy?.arrived)
        problems.push("The healthy sibling lost its known arrival in the affected wake");
      if (healthy && healthyOrigin && healthy.arrived !== healthyOrigin.arrived)
        problems.push("The failed read changed the sibling's verified arrival");
      if (healthy && healthyOrigin) expect(healthy.revision).toEqual(healthyOrigin.revision);
      if (fault === "malformed" && profile.malformedSiblingQueued) {
        if (!partialWork)
          problems.push("A valid same-page entry was not queued alongside the malformed entry");
      } else if ((fault === "cutoff" || profile.absentWhenUnread) && partialWork) {
        problems.push("The interrupted or unreadable item was presented as new work");
      } else if (
        partialWork &&
        (partialWork.arrived !== null || revisionJob(partialWork) !== undefined)
      ) {
        problems.push("The unreadable item retained an arrival time or deployment job proof");
      }
    } else if (fault === "cutoff" && (first.exitCode === 0 || firstItem)) {
      problems.push("A packet deadline launched the judge instead of leaving work pending");
    } else if (
      firstItem?.type === "verdict" ||
      (first.exitCode === 0 && firstItem?.type !== "retry")
    ) {
      problems.push("A failed packet read did not leave the item eligible without a final verdict");
    }
    if (unaffected) {
      evidence.siblingVerdict = unaffected.terminal;
      const result = unaffected.terminal;
      if (result?.type !== "verdict" || result.verdict !== "act" || result.action !== "approve")
        problems.push("The unaffected sibling did not approve while the target read was failing");
    }
    driver.setRoute(route(scenario.url, good));
    driver.advanceWall(60_000);
    const next = await driver.wake();
    if (next.exitCode !== 0)
      problems.push(`The next periodic wake failed: ${next.stderr} ${next.stdout}`);
    const resumed = next.work.find(({ item }) => item === profile.item);
    const sibling = next.work.find(({ item }) => item === profile.sibling);
    if (!resumed) {
      problems.push(
        firstItem?.type === "verdict"
          ? `The first ${firstItem.verdict} verdict sealed this revision and the next wake did not requeue it`
          : "The next wake did not recover the original work"
      );
    }
    if (unaffected?.terminal) {
      if (
        sibling ||
        latestItem(await driver.ledger(), profile.sibling)?.id !== unaffected.terminal.id
      )
        problems.push("The next wake reopened the unaffected sibling's definitive verdict");
      else evidence.siblingSealed = true;
    } else if (!sibling) {
      problems.push("The next wake did not return the unaffected item");
    }
    if (resumed && profile.provedJob !== undefined && revisionJob(resumed) !== profile.provedJob) {
      problems.push("The recovered deployment did not regain its proven job identity");
    }
    if (
      resumed &&
      profile.recoveredArrival !== undefined &&
      resumed.arrived !== profile.recoveredArrival
    ) {
      problems.push("The recovered review did not regain its verified request time");
    }
    if (work && resumed) expect(resumed.revision).toEqual(work.revision);
    const completion =
      scenario.stage === "packet" && resumed ? await driver.judge(resumed) : undefined;
    const completionTrace = scenario.stage === "packet" ? (completion?.trace ?? []) : next.trace;
    if (scenario.stage === "packet" && !unaffected && sibling) {
      const result = await driver.judge(sibling);
      evidence.siblingVerdict = result.terminal;
      expect(result.terminal).toMatchObject({ type: "verdict", verdict: "act", action: "approve" });
    }
    const recoveredRead = completionTrace.find(
      (row) =>
        row.method === "GET" &&
        row.url === scripted.url &&
        row.fault === undefined &&
        row.outcome === "responded" &&
        row.status === (good.status ?? 200)
    );
    evidence.next = {
      run: next.run,
      item: resumed,
      sibling,
      recoveredRead: recoveredRead && traceEvidence(recoveredRead),
    };
    if (!recoveredRead) problems.push("The next wake never completed the original failed GET");
    if (recoveredRead && scripted.url.endsWith("&page=2")) {
      const previousPage = scripted.url.slice(0, -"&page=2".length);
      if (
        completionTrace.some(
          (read) => read.url === previousPage && read.sequence < recoveredRead.sequence
        )
      ) {
        problems.push("The retry fetched page 1 before resuming the interrupted page 2");
      }
    }
    if (completion) {
      evidence.resumedVerdict = completion.terminal;
      expect(completion.terminal).toMatchObject({
        type: "verdict",
        verdict: "act",
        action: profile.recoveredAction ?? "approve",
      });
    }
    if (problems.length === 0 && target) {
      observedFault = target;
    }
    expect(problems).toEqual([]);
  } catch (error) {
    evidence.error = String(error);
    errors.push(error);
  }
  evidence.problems = problems;
  if (fixture) {
    try {
      const trace = fixture.trace();
      for (const { url } of trace) recordGitHubWireRequest(url);
      assertGitHubWireRequests();
      if (observedFault) {
        recordGitHubFault(observedFault.url, fault);
        evidence.outcome = "observed";
      } else evidence.trace = trace.map(traceEvidence);
    } catch (error) {
      evidence.wireError = String(error);
      errors.push(error);
    }
  }
  try {
    emitGitHubWireEvidence(evidence);
  } finally {
    await fixture?.close();
  }
  if (errors.length === 1) throw errors[0];
  if (errors.length > 1) {
    throw new AggregateError(errors, errors.map(String).join("\n"));
  }
}

test("a failed deployment comparison never replays an independently proven rejection", async () => {
  const profile = await definitiveDeploymentProfile();
  const driver = await createGithubWireWakeDriver({
    ...profile.options,
    inProcessGitHubBroker,
    dispatchRelaySocket: dispatchRelay?.socket,
    executableDirectory: executables?.directory,
    routes: [...profile.responses].map(([url, reply]) => route(url, reply)),
  });
  try {
    const wake = await driver.wake();
    expect(wake.exitCode, wake.stdout + wake.stderr).toBe(0);
    const work = wake.work.find(({ item }) => item === profile.item);
    if (!work) throw new Error(`The periodic wake did not queue ${profile.item}`);

    const failed = route(profile.failedComparison, { status: 503, fault: "503" });
    driver.setRoute(failed);
    const judge = await driver.judge(work);
    const target = judge.trace.find(
      ({ url, method, status, fault }) =>
        method === "GET" && url === failed.url && status === 503 && fault === "503"
    );
    if (!target) throw new Error(`The judge did not send GET ${failed.url}`);
    const rows = await driver.ledger();
    expect(confirmedGitHubWireFailure(driver.receipts(), target, rows, profile)).toBeDefined();
    const verdict = judge.terminal;
    if (!verdict) throw new Error(`The judge did not finish ${profile.item}`);
    expect(verdict).toMatchObject({
      type: "verdict",
      verdict: "act",
      action: "reject",
    });
    expect(verdict.reason).toBe(
      `The replacement rejection did not use these failed reads.\n${profile.failedComparison} returned HTTP 503`
    );
    const replacement = Array.isArray(verdict.supersession)
      ? verdict.supersession.find(
          ({ item }) => item === "https://github.com/example/service/actions/runs/41#environment-5"
        )
      : undefined;
    expect(replacement).toMatchObject({
      confirmation: "approved",
      revision: {
        run_id: 41,
        run_attempt: 1,
        head: "c".repeat(40),
        environment_id: 5,
        environment: "sandbox",
        workflow_file: ".github/workflows/deploy.yml",
        job_id: 851,
        job_name: "Deploy service",
      },
    });
    expect(verdict.evidence).toContainEqual({
      link: "https://api.github.com/repos/example/service/actions/runs/41/approvals?per_page=100",
      quote:
        "GitHub recorded approval by approver at 2026-12-01T00:21:00Z for run 41, attempt 1, environment 5.",
    });
    expect(
      Array.isArray(verdict.evidence) &&
        verdict.evidence.some(({ link }) => String(link).includes(profile.failedComparison))
    ).toBe(false);
    const clean = profile.responses.get(profile.failedComparison);
    if (!clean) throw new Error("Missing clean deployment comparison fixture");
    driver.setRoute(route(profile.failedComparison, clean));
    driver.advanceWall(60_000);
    const next = await driver.wake();
    expect(next.exitCode, next.stdout + next.stderr).toBe(0);
    expect(next.work.some(({ item }) => item === profile.item)).toBe(false);
    const replay = await driver.judge(work);
    expect(replay.exitCode).toBe(1);
    expect(replay.trace).toEqual([]);
    expect(replay.stdout + replay.stderr).toContain("Item already has a judge or verdict");
    const verdicts = (await driver.ledger()).filter(
      ({ type, item }) => type === "verdict" && item === profile.item
    );
    expect(verdicts.map(({ id }) => id)).toEqual([verdict.id]);
    emitGitHubWireEvidence({
      outcome: "definitive-no-replay",
      item: profile.item,
      faultRequest: traceEvidence(target),
      verdict,
      nextWake: next.run,
      replay: replay.run,
    });
  } finally {
    await driver.close();
  }
});

for (const scenario of cases) {
  const shape = canonicalGitHubWireRoute(scenario.url);
  const paths: WakePath[] = scenario.named === true ? ["periodic", "named"] : ["periodic"];
  for (const path of paths) {
    for (const fault of faultKinds) {
      test(`${path} ${fault} ${scenario.name} ${shape}`, () => exercise(scenario, path, fault));
    }
  }
}
