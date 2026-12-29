import { expect, spyOn, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  sendWakeReportPost,
  withWakeReportLimit,
} from "../../../skills/owner-proxy/scripts/lib/wake-report-limit.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const session = "00000000-0000-0000-0000-000000000001";

test("a wake caps attempted Dispatch report posts across retries and new failures", async () => {
  const dir = mkdtempSync(join(tmpdir(), "owner-proxy-report-limit-"));
  const config = join(dir, "owner-proxy.yaml");
  const ledgerPath = join(dir, "ledger.md");
  const postsPath = join(dir, "posts.jsonl");
  const rowsPath = join(dir, "inbox.json");
  try {
    const now = Date.now();
    writeFileSync(
      config,
      JSON.stringify({
        owner: { email: "owner@example.com", github: "example-owner" },
        model: "example-model",
        ledger: ledgerPath,
        report_to: "dispatch://FIXTURE-9",
        credentials: { dispatch: "EXAMPLE_DISPATCH" },
        kinds: {
          approvals: "off",
          questions: "shadow",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    writeFileSync(postsPath, "");
    writeFileSync(
      rowsPath,
      JSON.stringify(
        Array.from({ length: 5 }, (_, index) => ({
          id: `ask-${index}`,
          kind: "question",
          issue_key: "FIXTURE-1",
          created_at: new Date(now).toISOString(),
        }))
      )
    );
    const ledger = openLedger(ledgerPath);
    await ledger.append(
      newEntry({
        type: "start",
        kind: "proxy",
        state: "running",
        session,
        actor: session,
        at: new Date(now - 6_000).toISOString(),
        event_cursor: 0,
        grants: [],
      })
    );
    const retries = [
      ["session_only", "prior session retry"],
      ["source_unreadable", "first post will be rejected"],
      ["notice_from_new_kind", "first unknown type"],
      ["missed_event", "earlier missed event"],
      ["another_unrecognized_type", "second unknown type"],
    ];
    for (const [index, [type, message]] of retries.entries()) {
      await ledger.append(
        newEntry({
          type: "report",
          kind: "proxy",
          state: index === 0 ? "reported" : "delivery_failed",
          session,
          actor: session,
          at: new Date(now - 5_000 + index).toISOString(),
          failure_type: type,
          message,
          attempted_key: `fixture-retry-${index}`,
          delivery_pending: [index === 0 ? "session" : "owner"],
        })
      );
    }

    writeFileSync(
      join(dir, "agent-secrets"),
      `#!/bin/bash
if [[ "$1" == "self" ]]; then
  printf '%s\\n' '{"grants":[],"pending_requests":[]}'
  exit 0
fi
if [[ "$1" == "DATADOG_HOST_INTAKE=DD_API_KEY" ]]; then
  cat >/dev/null
  exit 0
fi
case "\${!#}" in
  /auth/whoami) printf '%s\\n' '{"event_head":"0"}' ;;
  /api/v1/events/log\\?*) printf '%s\\n' '[]' ;;
  /api/v1/inbox\\?*) cat "$REPORT_LIMIT_INBOX" ;;
  *) exit 2 ;;
esac
`,
      { mode: 0o700 }
    );
    writeFileSync(join(dir, "envoy"), `#!/bin/sh\nprintf '%s\\n' '${session}'\n`, { mode: 0o700 });
    writeFileSync(
      join(dir, "dispatch"),
      `#!${process.execPath}
import { appendFileSync, readFileSync } from "node:fs";
const [command, ...args] = process.argv.slice(2);
if (command === "api" && args[1]?.startsWith("/api/v1/issues/FIXTURE-8/events?")) {
  console.log(JSON.stringify([{
    type: "comment.created",
    issue_key: "FIXTURE-8",
    actor: {kind: "session", id: "${session}", proven: true},
    payload: {body: "owner-proxy example-owner route 00000000-0000-0000-0000-000000000002 FIXTURE-9"},
  }]));
  process.exit(0);
}
if (command !== "comment" || !args.includes("dispatch://FIXTURE-9")) process.exit(2);
const body = await Bun.stdin.text();
const prior = readFileSync(process.env.REPORT_LIMIT_POSTS, "utf8");
appendFileSync(process.env.REPORT_LIMIT_POSTS, JSON.stringify(body) + "\\n");
if (!prior && body.includes("first post will be rejected")) process.exit(1);
if (/\\bomitted\\b/i.test(body)) process.exit(1);
`,
      { mode: 0o700 }
    );

    const wake = () => {
      const result = Bun.spawnSync([process.execPath, cli, "wake", "--config", config], {
        env: {
          ...process.env,
          PATH: `${dir}:${process.env.PATH}`,
          XDG_STATE_HOME: dir,
          DISPATCH_URL: "http://127.0.0.1:32579",
          OWNER_PROXY_ISOLATED_DISPATCH_ORIGIN: "http://127.0.0.1:32579",
          OWNER_PROXY_DOWNTIME_ISSUE: "FIXTURE-8",
          OMP_SESSION_ID: session,
          REPORT_LIMIT_INBOX: rowsPath,
          REPORT_LIMIT_POSTS: postsPath,
        },
      });
      if (result.exitCode !== 0)
        throw new Error(result.stdout.toString() + result.stderr.toString());
      return JSON.parse(result.stdout.toString());
    };
    const posts = (): string[] =>
      readFileSync(postsPath, "utf8")
        .trim()
        .split("\n")
        .filter(Boolean)
        .map((line) => JSON.parse(line));

    expect(wake()).toMatchObject({ sources: { questions: { ok: true, count: 5 } } });
    expect(posts()).toEqual([
      expect.stringContaining("first post will be rejected"),
      expect.stringContaining("first unknown type"),
      expect.stringContaining("earlier missed event"),
      expect.stringMatching(/^(?=.*\b6\b)(?=.*\bomitted\b).+$/i),
    ]);
    const records = await ledger.readDays();
    expect(
      records.filter((entry) => entry.type === "report" && typeof entry.failure_item === "string")
    ).toHaveLength(5);
    const unknown = records.findLast((entry) => entry.failure_type === "another_unrecognized_type");
    expect(unknown?.delivery_pending).toEqual([]);
    expect(unknown?.delivery_omitted).toBe(true);
    const receipts = readFileSync(join(dir, "legion", "owner-proxy", "reports.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(
      receipts.filter(
        ({ type }) => type.startsWith("report_omission") || type === "report_posts_omitted"
      )
    ).toEqual([
      expect.objectContaining({ type: "report_posts_omitted", count: 6 }),
      expect.objectContaining({ type: "report_omission_post_failed", count: 6 }),
    ]);

    expect(wake()).toMatchObject({ sources: { questions: { ok: true, count: 5 } } });
    expect(posts().slice(4)).toEqual([expect.stringContaining("first post will be rejected")]);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}, 30_000);

test.each([false, true])(
  "a rejected overflow leaves the wake outcome intact (failed wake: %s)",
  async (failWake) => {
    const work = { work: ["fixture-work"] };
    const omitted: number[] = [];
    const diagnostic = spyOn(console, "error").mockImplementation(() => {});
    try {
      const run = withWakeReportLimit(async () => {
        const rejectedSummary = async (count: number) => {
          omitted.push(count);
          throw new Error("The overflow receipt could not be written");
        };
        for (let attempt = 0; attempt < 5; attempt++) {
          await sendWakeReportPost(async () => {}, rejectedSummary);
        }
        if (failWake) throw new Error("The wake failed");
        return work;
      });
      if (failWake) await expect(run).rejects.toThrow("The wake failed");
      else await expect(run).resolves.toEqual(work);
      expect(omitted).toEqual([2]);
      expect(diagnostic).toHaveBeenCalledWith(expect.stringMatching(/\b2\b/));
    } finally {
      diagnostic.mockRestore();
    }
  }
);
