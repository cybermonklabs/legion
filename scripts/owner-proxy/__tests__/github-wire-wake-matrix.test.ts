import { expect, test } from "bun:test";
import type { WorkItem } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import type { ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  assertGitHubWireRequests,
  canonicalGitHubWireRoute,
  emitGitHubWireEvidence,
  type GitHubWireFault,
  recordGitHubFault,
  recordGitHubWireRequest,
} from "./github-wire-fixture.ts";
import inventory from "./github-wire-inventory.json";
import {
  type Case,
  faultKinds,
  type Profile,
  route,
  type WakePath,
} from "./github-wire-matrix-cases.ts";
import { deploymentCases } from "./github-wire-matrix-deployments.ts";
import { reviewCases } from "./github-wire-matrix-reviews.ts";
import {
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
const cliTestTimeoutMs = 120_000;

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
    sequence: trace.sequence,
    url: trace.url,
    status: trace.status,
    outcome: trace.outcome,
  };
}

function matchesClue(body: string, clue: string | RegExp) {
  return typeof clue === "string" ? body.includes(clue) : clue.test(body);
}

function confirmedFailure(
  driver: GithubWireWakeDriver,
  run: number,
  rows: readonly ProxyEntry[],
  profile: Profile,
  scenario: Case,
  fault: GitHubWireFault
) {
  return driver.receipts().find((receipt) => {
    if (
      receipt.run !== run ||
      receipt.status !== "created" ||
      (fault === "503" && !/503/.test(receipt.body)) ||
      (fault === "cutoff" && !/deadline|budget/.test(receipt.body)) ||
      (fault === "cutoff" &&
        scenario.stage === "packet" &&
        !receipt.body.includes(profile.deadlineRead ?? scenario.url)) ||
      (fault !== "cutoff" && !matchesClue(receipt.body, profile.receiptClue))
    )
      return false;
    const confirmation = rows.find(
      (row) =>
        row.type === "report" &&
        row.owner_receipt === receipt.id &&
        row.delivery_key === receipt.key &&
        row.owner_delivered === true &&
        typeof row.failure_at === "string"
    );
    if (!confirmation) return false;
    if (scenario.stage === "discovery") return confirmation.failure_type === "source_unreadable";
    if (confirmation.failure_item === profile.item)
      return confirmation.failure_type === "source_unreadable";
    const members = confirmation.report_batch_members;
    return (
      Array.isArray(members) &&
      rows.some(
        (row) =>
          row.type === "report" &&
          row.failure_type === "source_unreadable" &&
          row.failure_item === profile.item &&
          members.includes(row.id)
      )
    );
  });
}

test("every inventory shape has its own command path or an independent transport probe", () => {
  const runnable = new Set(cases.map(({ url }) => canonicalGitHubWireRoute(url)));
  expect(runnable.size).toBe(cases.length);
  for (const url of transportOnly) runnable.add(canonicalGitHubWireRoute(url));
  expect([...runnable].sort()).toEqual([...inventory].sort());
});

test(
  "a genuine named review reads the named pull and never starts listing, searches, or deployment discovery",
  async () => {
    const listing = reviewCases.find(
      ({ url }) => url === "/orgs/example/repos?type=all&per_page=100"
    );
    if (!listing) throw new Error("The wire inventory lacks an organization repository listing");
    const review = await listing.profile();
    if (!review.delivery) throw new Error("The listing profile has no named review event");
    const deployment = await deploymentCases[0].profile();
    const driver = await createGithubWireWakeDriver({
      ...deployment.options,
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
      expect(actual).toContain("/repos/{org}/{repo}/pulls/{number}");
      expect(actual).toContain("/repos/{org}/{repo}/issues/{number}/events?per_page=100");
      const prohibited = cases.filter(({ named }) => named !== true);
      expect(
        actual.filter((shape) =>
          prohibited.some(({ url }) => canonicalGitHubWireRoute(url) === shape)
        )
      ).toEqual([]);
      for (const scenario of prohibited) {
        for (const fault of faultKinds) {
          emitGitHubWireEvidence({
            shape: canonicalGitHubWireRoute(scenario.url),
            path: "named",
            fault,
            outcome: "unreachable",
            reason: scenario.named,
            checkedRun: result.run,
          });
        }
      }
      for (const url of transportOnly) {
        expect(actual).not.toContain(canonicalGitHubWireRoute(url));
        for (const path of ["periodic", "named"] as const) {
          for (const fault of faultKinds) {
            emitGitHubWireEvidence({
              shape: canonicalGitHubWireRoute(url),
              path,
              fault,
              outcome: "unreachable",
              reason:
                "Production discovers reviews with search and numbered pulls. The GitHub transport test drives this open-pull page directly.",
              checkedRun: path === "named" ? result.run : undefined,
            });
          }
        }
      }
    } finally {
      await driver.close();
    }
  },
  cliTestTimeoutMs
);

async function exercise(scenario: Case, path: WakePath, fault: GitHubWireFault) {
  const evidence: Record<string, unknown> = {
    shape: canonicalGitHubWireRoute(scenario.url),
    case: scenario.name,
    path,
    stage: scenario.stage,
    fault,
    outcome: "failed",
  };
  const problems: string[] = [];
  let fixture: GithubWireWakeDriver | undefined;
  try {
    const profile = await scenario.profile();
    const good = profile.responses.get(scenario.url);
    if (!good) throw new Error(`Missing clean response for ${scenario.url}`);
    const driver = await createGithubWireWakeDriver({
      ...profile.options,
      routes: [...profile.responses].map(([url, reply]) => route(url, reply)),
    });
    fixture = driver;
    const firstWake = () => {
      if (path === "periodic") return driver.wake();
      if (!profile.delivery) throw new Error(`Missing named delivery for ${scenario.name}`);
      return driver.wake(namedArgs, profile.delivery);
    };
    let work: WorkItem | undefined;
    if (scenario.stage === "packet") {
      const initial = await firstWake();
      work = initial.work.find(({ item }) => item === profile.item);
      evidence.originWake = { run: initial.run, work };
      if (!work)
        throw new Error(`Wake did not queue ${profile.item}: ${initial.stdout} ${initial.stderr}`);
    } else if (profile.siblingDelivery) {
      const sibling = await driver.wake(namedArgs, profile.siblingDelivery);
      expect(sibling.work.some(({ item }) => item === profile.sibling)).toBe(true);
    }
    const cutoffMs = 200_000;
    const response =
      fault === "503"
        ? { status: 503 }
        : fault === "malformed"
          ? profile.malformed
          : { ...good, pauseMs: cutoffMs + 1 };
    const scripted = route(scenario.url, response);
    driver.setRoute(scripted);
    const priorSequence = driver.trace().at(-1)?.sequence ?? 0;
    const affected = work ? driver.judge(work) : firstWake();
    let beganPending = false;
    if (fault === "cutoff") {
      const started = await Promise.race([
        driver.waitForRequest("GET", scripted.url, priorSequence),
        affected.then(() => undefined),
      ]);
      beganPending = started?.outcome === "pending";
      if (beganPending) driver.advance(cutoffMs);
    }
    const first = await affected;
    const target = first.trace.find(
      (row) =>
        row.method === "GET" &&
        row.url === scripted.url &&
        (fault === "cutoff"
          ? row.outcome === "cancelled"
          : row.outcome === "responded" && row.status === (fault === "503" ? 503 : 200))
    );
    if (target && (fault !== "cutoff" || beganPending)) {
      evidence.faultRequest = traceEvidence(target);
      if (fault === "malformed") evidence.injectedResponse = response;
      recordGitHubWireRequest(target.url);
      recordGitHubFault(target.url, fault);
      if (profile.download && target.requestHeaders.authorization !== undefined)
        problems.push("Signed download received a bearer");
    } else {
      problems.push(`The exact GET did not show ${fault}`);
      evidence.targetRequests = first.trace
        .filter(({ url }) => url === scripted.url)
        .map(traceEvidence);
    }
    const firstRows = await driver.ledger();
    const firstItem = latestItem(firstRows, profile.item);
    const initialWork = "work" in first ? first.work : [];
    const partialWork = initialWork.find(({ item }) => item === profile.item);
    evidence.first = {
      run: first.run,
      code: first.exitCode,
      item: firstItem,
      work: initialWork.map(({ item, revision, arrived }) => ({ item, revision, arrived })),
    };
    const receipt = confirmedFailure(driver, first.run, firstRows, profile, scenario, fault);
    if (receipt)
      evidence.receipt = {
        id: receipt.id,
        key: receipt.key,
        run: receipt.run,
        command: receipt.command,
      };
    else {
      evidence.sameRunReceipts = driver.receipts().filter(({ run }) => run === first.run);
      problems.push("No confirmed owner receipt for the failed read in the same invocation");
    }
    if (scenario.stage === "discovery") {
      const healthy = initialWork.find(({ item }) => item === profile.sibling);
      if (!healthy || healthy.arrived === null)
        problems.push("The healthy sibling lost its known arrival in the affected wake");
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
    } else if (fault === "cutoff") {
      if (firstItem?.type === "verdict")
        problems.push("A packet deadline sealed a verdict instead of leaving work pending");
    } else if (firstItem?.type === "verdict" && firstItem.verdict === "act") {
      problems.push("Unreadable packet evidence authorized an action");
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
    if (!sibling) problems.push("The next wake did not return the unaffected item");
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
    const completionTrace =
      scenario.stage === "packet"
        ? resumed
          ? (await driver.judge(resumed)).trace
          : []
        : next.trace;
    if (scenario.stage === "packet" && sibling) {
      await driver.judge(sibling);
      const result = latestItem(await driver.ledger(), sibling.item);
      evidence.siblingVerdict = result?.verdict;
      if (result?.type !== "verdict" || result.verdict !== "act" || result.action !== "approve") {
        problems.push("The independent sibling did not reach its expected approval");
      }
    }
    const recoveredRead = completionTrace.find(
      (row) => row.url === scripted.url && row.outcome === "responded" && row.status !== 503
    );
    evidence.next = {
      run: next.run,
      item: resumed,
      sibling,
      recoveredRead: recoveredRead && traceEvidence(recoveredRead),
    };
    if (!recoveredRead) problems.push("The next wake never completed the original failed GET");
    if (fault === "cutoff" && recoveredRead && scripted.url.endsWith("&page=2")) {
      const previousPage = scripted.url.slice(0, -"&page=2".length);
      if (
        completionTrace.some(
          (read) => read.url === previousPage && read.sequence < recoveredRead.sequence
        )
      ) {
        problems.push("The retry fetched page 1 before resuming the interrupted page 2");
      }
    }
    if (scenario.stage === "packet" && resumed) {
      const final = latestItem(await driver.ledger(), profile.item);
      evidence.resumedVerdict = final?.verdict;
      if (final?.type !== "verdict")
        problems.push("The resumed judge did not finish the original work");
    }
    try {
      for (const { url } of driver.trace()) recordGitHubWireRequest(url);
    } finally {
      assertGitHubWireRequests();
    }
    if (problems.length === 0) evidence.outcome = "observed";
    expect(problems).toEqual([]);
  } catch (error) {
    evidence.error = String(error);
    throw error;
  } finally {
    evidence.problems = problems;
    emitGitHubWireEvidence(evidence);
    await fixture?.close();
  }
}

for (const scenario of cases) {
  const shape = canonicalGitHubWireRoute(scenario.url);
  const paths: WakePath[] = scenario.named === true ? ["periodic", "named"] : ["periodic"];
  for (const path of paths) {
    for (const fault of faultKinds) {
      test(
        `${path} ${fault} ${scenario.name} ${shape}`,
        () => exercise(scenario, path, fault),
        cliTestTimeoutMs
      );
    }
  }
}
