import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const command = new URL(
  "../../../skills/owner-proxy/scripts/lib/learning-command.ts",
  import.meta.url
).href;
const configModule = new URL("../../../skills/owner-proxy/scripts/lib/config.ts", import.meta.url)
  .href;
const ledgerModule = new URL("../../../skills/owner-proxy/scripts/lib/ledger.ts", import.meta.url)
  .href;

test.each([403, 404] as const)(
  "GitHub HTTP %s on an owner review leaves an independent deployment eligible",
  async (status) => {
    const dir = await mkdtemp(join(tmpdir(), "owner-proxy-learning-isolation-"));
    try {
      const path = join(dir, "ledger.md");
      const config = join(dir, "config.yaml");
      const ledger = openLedger(path);
      const agent = { actor: "agent:fixture", session: "fixture" };
      const cutoff = new Date(Date.now() - 5000).toISOString();
      const decidedAt = new Date(Date.now() - 2000).toISOString();
      for (const kind of ["deployments", "code_owner_reviews"]) {
        await ledger.append(
          newEntry({ ...agent, type: "cover_cutoff", kind, actor: "manual_cover", at: cutoff })
        );
      }
      const item = "https://github.com/example/service/actions/runs/82#environment-2";
      const revision = { run_id: 82, run_attempt: 2, environment_id: 2 };
      const decision = {
        kind: "deployments",
        item,
        project: "SMOKE",
        revision,
        at: decidedAt,
        outcome: "approved",
        reviewer: "fixture-owner",
        receipt: item,
        audit_receipt: "fixture-audit-receipt",
      };
      const source = await ledger.append(
        newEntry({
          ...agent,
          ...decision,
          type: "decision_observed",
          mode: "shadow",
          decision,
        })
      );
      const review = await ledger.append(
        newEntry({
          ...agent,
          type: "decision_observed",
          kind: "code_owner_reviews",
          item: "https://github.com/example/service/pull/7",
          project: "SMOKE",
          revision: "1234567890abcdef1234567890abcdef12345678",
          mode: "shadow",
          decision: {
            at: decidedAt,
            receipt: "https://github.com/example/service/pull/7#pullrequestreview-9",
          },
        })
      );
      await writeFile(
        config,
        `owner:\n  email: owner@example.test\n  github: fixture-owner\nmodel: example/model\nledger: ${path}\nreport_to: file:${join(dir, "report.jsonl")}\nkinds:\n  approvals: off\n  questions: off\n  code_owner_reviews: shadow\n  deployments: shadow\n`
      );
      const probe = String.raw`
      import { learningWake } from ${JSON.stringify(command)};
      import { loadConfig } from ${JSON.stringify(configModule)};
      import { openLedger } from ${JSON.stringify(ledgerModule)};
      const spawn = Bun.spawn;
      const reads = [];
      Bun.spawn = (options, ...args) => {
        if (Array.isArray(options) || options.cmd?.[0] !== 'gh') return spawn(options, ...args);
        if (options.cmd.join(' ') !== 'gh api --hostname github.com --include --method GET repos/example/service/pulls/7/reviews/9')
          throw Error('Unexpected GitHub request: ' + options.cmd.join(' '));
        reads.push(options.cmd.at(-1));
        const status = ${JSON.stringify(status)};
        const body = JSON.stringify({ message: status === 404 ? 'Not Found' : 'Resource not accessible by integration' });
        return {
          stdout: new Response('HTTP/2 ' + status + '\r\nContent-Type: application/json\r\n\r\n' + body).body,
          stderr: new Response('gh: GET failed (HTTP ' + status + ')\n').body,
          exited: Promise.resolve(1),
        };
      };
      const config = loadConfig(${JSON.stringify(config)});
      const ledger = openLedger(config.ledger);
      const work = await learningWake(config, ledger, new Date());
      console.log(JSON.stringify({ work, rows: await ledger.readDays(), reads }));
    `;
      const result = Bun.spawnSync([process.execPath, "-e", probe], {
        env: { ...process.env, OMP_SESSION_ID: "fixture", XDG_STATE_HOME: dir },
        timeout: 4_800,
      });
      expect(result.exitCode, result.stderr.toString()).toBe(0);
      const { work, rows, reads } = JSON.parse(result.stdout.toString());
      expect(work).toEqual([]);
      expect(reads).toEqual(["repos/example/service/pulls/7/reviews/9"]);
      if (status === 404) {
        const verdicts = rows.filter(
          ({ verdict }: { verdict?: string }) => verdict === "cannot_judge"
        );
        expect(verdicts).toEqual([
          expect.objectContaining({
            item: review.item,
            required_read: "GitHub GET repos/example/service/pulls/7/reviews/9",
          }),
        ]);
        expect(
          rows.filter(
            ({ failure_type }: { failure_type?: string }) => failure_type === "cannot_judge"
          )
        ).toEqual([expect.objectContaining({ failure_key: verdicts[0]?.failure_key })]);
      } else {
        expect(rows).toContainEqual(
          expect.objectContaining({
            type: "report",
            failure_key: `learning-read:${review.id}`,
            failure_type: "source_unreadable",
          })
        );
        expect(rows.some(({ verdict }: { verdict?: string }) => verdict === "cannot_judge")).toBe(
          false
        );
      }
      expect(rows).toContainEqual(
        expect.objectContaining({
          type: "owner_answer",
          source_entry: source.id,
          actor: "person:owner@example.test",
        })
      );
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  }
);
