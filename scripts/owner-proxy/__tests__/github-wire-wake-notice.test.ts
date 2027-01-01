import { afterAll, beforeAll, expect, test } from "bun:test";
import { join } from "node:path";
import type { ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import type { ProxyFailure } from "../../../skills/owner-proxy/scripts/lib/failure-report.ts";
import { startDispatchRelay } from "./github-wire-dispatch-relay.fixture.ts";
import {
  createGithubWireWakeDriver,
  type GithubWireResponse,
  type GithubWireWakeDriver,
} from "./github-wire-wake-driver.ts";

const repository = "example/service";
const item = `https://github.com/${repository}/pull/23`;
const pullUrl = `https://api.github.com/repos/${repository}/pulls/23`;
const historyUrl = `https://api.github.com/repos/${repository}/issues/23/events?per_page=100`;
const reviewsUrl = `${pullUrl}/reviews?per_page=100`;
const searchUrl =
  "https://api.github.com/search/issues?q=is%3Apr+is%3Aopen+org%3Aexample+review-requested%3Aexample-owner&per_page=100";
const arrived = "2026-12-01T00:19:00Z";
const delivery = { repository, number: 23, at: arrived, action: "review_requested" };
const head = "a".repeat(40);
const pull: GithubWireResponse = {
  json: {
    number: 23,
    html_url: item,
    state: "open",
    head: { sha: head },
    base: { sha: "b".repeat(40) },
    requested_reviewers: [{ login: "example-owner" }],
    requested_teams: [],
  },
};

let dispatchRelay: Awaited<ReturnType<typeof startDispatchRelay>>;
beforeAll(async () => {
  dispatchRelay = await startDispatchRelay();
});
afterAll(() => dispatchRelay?.close());

function route(url: string, response: GithubWireResponse) {
  return { method: "GET", url, responses: [response] };
}

function fixture() {
  return createGithubWireWakeDriver({
    now: "2026-12-01T00:25:00Z",
    inProcessGitHubBroker: true,
    dispatchRelaySocket: dispatchRelay.socket,
    routes: [
      route(pullUrl, pull),
      route(historyUrl, {
        json: [
          {
            event: "review_requested",
            created_at: arrived,
            requested_reviewer: { login: "example-owner" },
          },
        ],
      }),
      route(reviewsUrl, { json: [] }),
      route(searchUrl, {
        json: {
          incomplete_results: false,
          total_count: 1,
          items: [{ number: 23, pull_request: { html_url: item } }],
        },
      }),
    ],
  });
}

function packetReports(entries: readonly ProxyEntry[]) {
  return entries.filter((entry) => entry.type === "report" && entry.failure_item === item);
}

async function discover(driver: GithubWireWakeDriver, named: boolean) {
  const wake = named
    ? await driver.wake(["--github-event-json", "-"], delivery)
    : await driver.wake();
  expect(wake.exitCode, wake.stdout + wake.stderr).toBe(0);
  expect(wake.trace.some(({ url }) => url === searchUrl)).toBe(!named);
  expect(wake.trace.some(({ url }) => url === pullUrl)).toBe(true);
  expect(wake.work).toHaveLength(1);
  const work = wake.work[0];
  expect(work).toMatchObject({ item, revision: head });
  return work;
}

test("a named review's failed packet read creates a confirmed receipt before judge returns", async () => {
  const driver = await fixture();
  try {
    const work = await discover(driver, true);
    driver.setRoute(route(pullUrl, { status: 503 }));
    const judge = await driver.judge(work);
    expect(judge.exitCode).toBe(1);
    expect(judge.trace).toContainEqual(
      expect.objectContaining({ command: "judge", url: pullUrl, status: 503, outcome: "responded" })
    );
    const receipts = driver.receipts();
    expect(receipts).toHaveLength(1);
    const [receipt] = receipts;
    expect(receipt).toMatchObject({ run: judge.run, command: "judge", status: "created" });
    expect(receipt.body).toContain("HTTP 503");
    expect(receipt.body).toContain(item);
    const reports = packetReports(await driver.ledger());
    expect(reports).toContainEqual(
      expect.objectContaining({
        failure_kind: "code_owner_reviews",
        failure_type: "source_unreadable",
        delivery_key: receipt.key,
        owner_receipt: receipt.id,
      })
    );
  } finally {
    await driver.close();
  }
});

test("the next periodic wake delivers the original report after SIGKILL interrupts judge delivery", async () => {
  const driver = await fixture();
  try {
    const work = await discover(driver, false);
    const earlierReceipts = driver.receipts();
    driver.setRoute(route(pullUrl, { status: 503 }));
    const held = driver.holdNextNotice();
    const judging = driver.judge(work);
    let pending:
      | { type: string; delivery_key: string; delivery_body: string; failure: ProxyFailure }
      | undefined;
    let heldBody: string | undefined;
    try {
      const attempt = await Promise.race([
        held.entered,
        judging.then(({ stdout, stderr }) => {
          throw new Error(`Judge exited before attempting the notice: ${stdout} ${stderr}`);
        }),
      ]);
      expect(attempt.command).toBe("judge");
      expect(attempt.body).toContain("HTTP 503");
      expect(attempt.body).toContain(item);
      expect(typeof attempt.key).toBe("string");
      heldBody = attempt.body;
      const journal = join(driver.directory, "state", "legion", "owner-proxy", "reports.jsonl");
      const rows: (typeof pending)[] = (await Bun.file(journal).text())
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line));
      pending = rows.find((entry) => entry?.delivery_key === attempt.key);
      expect(typeof pending?.delivery_body).toBe("string");
      expect(typeof pending?.failure.key).toBe("string");
      expect(pending).toMatchObject({
        type: "report",
        delivery_key: attempt.key,
        failure: {
          type: "source_unreadable",
          kind: "code_owner_reviews",
          item,
        },
      });
      expect(attempt.body).toBe(
        `${pending?.delivery_body.trimEnd()}\n\n<!-- owner-proxy-report:${attempt.key} -->`
      );
      const reports = packetReports(await driver.ledger());
      const confirmation = reports.find(
        ({ delivery_key, owner_receipt }) =>
          delivery_key === attempt.key && owner_receipt !== undefined
      );
      expect(confirmation).toBeUndefined();
      expect(driver.receipts()).toEqual(earlierReceipts);
      expect(attempt.judgePid).toEqual(expect.any(Number));
      if (attempt.judgePid === undefined) throw new Error("The active judge PID is missing");
      driver.killJudge(attempt.judgePid);
      const killed = await judging;
      expect(killed.signal).toBe("SIGKILL");
      expect(killed.run).toBe(attempt.run);
      expect(killed.trace).toContainEqual(expect.objectContaining({ url: pullUrl, status: 503 }));
    } finally {
      held.discard();
      await judging;
    }
    expect(driver.receipts()).toEqual(earlierReceipts);
    driver.setRoute(route(pullUrl, pull));
    driver.advanceWall(5 * 60_000);
    const nextWake = await driver.wake();
    expect(nextWake.exitCode, nextWake.stdout + nextWake.stderr).toBe(0);
    expect(nextWake.work).toContainEqual(expect.objectContaining({ item, revision: head }));
    const receipts = driver.receipts().slice(earlierReceipts.length);
    expect(receipts).toHaveLength(1);
    const [receipt] = receipts;
    expect(receipt).toMatchObject({
      run: nextWake.run,
      command: "wake",
      key: pending?.delivery_key,
      body: heldBody,
      status: "created",
    });
    const reports = packetReports(await driver.ledger());
    expect(reports).toContainEqual(
      expect.objectContaining({
        attempted_key: pending?.failure.key,
        delivery_key: receipt.key,
        owner_receipt: receipt.id,
      })
    );
  } finally {
    await driver.close();
  }
});

test("a named review wake reads an admitted repository and skips one outside scope", async () => {
  const driver = await fixture();
  try {
    const excluded = await driver.wake(["--github-event-json", "-"], {
      ...delivery,
      repository: "outside-example/service",
    });
    expect(excluded.exitCode, excluded.stdout + excluded.stderr).toBe(0);
    expect(excluded.work).toEqual([]);
    expect(excluded.trace).toEqual([]);
    await discover(driver, true);
  } finally {
    await driver.close();
  }
});
