import { expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const modulePath = new URL(
  "../../../skills/owner-proxy/scripts/lib/learning-direct.ts",
  import.meta.url
).pathname;
const issue = "CASE-2";
const project = "CASE";
const artifact = "f3dc96cc-69cd-43a0-a5c1-5432dfe640be";
const ask = "b82f829e-71e9-4ba5-96f8-6d3d7dd7b164";
const email = "document-owner@example.test";
const baseline = "# Principles\n\n- Keep the rollout reversible.\n";

for (const [scope, key, reviewPath, reviewRef] of [
  ["issues", issue, `/api/v1/issues/${issue}/asks`, `dispatch://${issue}`],
  [
    "projects",
    project,
    `/api/v1/artifacts/${artifact}/asks`,
    `dispatch://${project}/artifact/principles-md`,
  ],
]) {
  test.each(["retry", "revert", "revert before ask", "uncertain ask"])(
    `${scope} document publishes one review ask after %s`,
    async (scenario) => {
      const ref = `dispatch://${key}/artifact/principles-md`;
      const metadata = `/api/v1/${scope}/${key}/artifacts/principles-md`;
      const lesson = {
        id: "01KDX2C4000000000000000000",
        owner: { email, github: "example-owner" },
        line: "Check the backup before removing the old replica.",
        answerLinks: [`dispatch://${issue}/ask/${ask}`],
      };
      const program = `
      import assert from 'node:assert/strict';
      import { publishDirect } from ${JSON.stringify(modulePath)};
      import { recordReviewIntent } from ${JSON.stringify(modulePath.replace("learning-direct.ts", "learning-review-ask.ts"))};
      import { recoverReviewAsks } from ${JSON.stringify(modulePath.replace("learning-direct.ts", "learning-review-ask.ts"))};
      import { reconcileLearning } from ${JSON.stringify(modulePath.replace("learning-direct.ts", "learning-ledger.ts"))};
      process.env.OMP_SESSION_ID = 'publication-agent';
      const ref = ${JSON.stringify(ref)};
      const lesson = ${JSON.stringify(lesson)};
      const reviewPath = ${JSON.stringify(reviewPath)};
      const versions = [{ number: 1 }];
      let markdown = ${JSON.stringify(baseline)};
      const history = new Map([[1, markdown]]);
      const asks = [];
      const requests = [];
      const reviewAuthor = { kind: 'session', id: 'publication-agent', proven: true };
      let hideAsk = false;
      const rows = [];
      const ledger = { readDays: async () => rows, append: async (entry) => { rows.push(entry); return entry; } };
      const scenario = ${JSON.stringify(scenario)};
      const revert = () => {
        markdown = ${JSON.stringify(baseline)};
        const number = versions.at(-1).number + 1;
        versions.push({ number, summary: 'Restore the previous version', authors: [{kind: 'user', id: lesson.owner.email}] });
        history.set(number, markdown);
      };
      Bun.spawn = ({ cmd, stdin }) => {
        assert.equal(cmd[0], 'dispatch');
        const arg = (name) => cmd[cmd.indexOf(name) + 1];
        const response = (async () => {
          if (cmd[1] === 'doc-edit') {
            assert.equal(arg('--ref'), ref);
            const [edit] = JSON.parse(await stdin.text());
            assert.equal(edit.op, 'insert');
            markdown += edit.markdown + '\\n';
            const number = versions.at(-1).number + 1;
            versions.push({ number, summary: arg('--summary') });
            history.set(number, markdown);
            if (scenario === 'revert before ask') revert();
            return { code: 0, body: {} };
          }
          assert.equal(cmd[1], 'api');
          const path = arg('--path');
          requests.push(path);
          if (path === ${JSON.stringify(metadata)})
            return { code: 0, body: { id: ${JSON.stringify(artifact)}, kind: 'doc', versions } };
          if (path === ${JSON.stringify(`/api/v1/artifacts/${artifact}/text?blocks=true`)})
            return { code: 0, body: { markdown, token: 'document-version', blocks: [] } };
          if (path.startsWith(${JSON.stringify(`/api/v1/artifacts/${artifact}/versions/`)}))
            return { code: 0, body: { markdown: history.get(Number(path.split('/').at(-1))) } };
          if (path === reviewPath + '?state=all') return { code: 0, body: hideAsk ? [] : asks };
          if (path === reviewPath.slice(0, -5) + '/events?ids=1') {
            const payload = asks[0];
            return { code: 0, body: [{ id: 1, type: 'ask.opened', actor: reviewAuthor,
              issue_key: payload.issue_key, artifact_id: payload.artifact_id, payload }] };
          }
          if (path === reviewPath && arg('--method') === 'POST') {
            assert(cmd.includes('--keyed-outcome'));
            assert.match(arg('--idempotency-key'), /^owner-proxy:[0-9a-f]{64}$/);
            const payload = JSON.parse(await stdin.text());
            assert.equal(payload.asked_of, lesson.owner.email);
            assert(payload.question.endsWith('Owner proxy review key: ' + arg('--idempotency-key')));
            assert.equal(payload.actor, undefined);
            assert.ok(payload.question.includes(ref + '@v' + versions.at(-1).number));
            assert.equal(rows.at(-1).review_intent.question, payload.question);
            const row = {
              ...payload, id: asks.length === 0 ? ${JSON.stringify(ask)} : 'd77f829e-71e9-4ba5-96f8-6d3d7dd7b164',
              kind: 'question', author: reviewAuthor, opened_event_id: 1,
              issue_key: ${JSON.stringify(scope === "issues" ? key : null)},
              artifact_id: ${JSON.stringify(scope === "projects" ? artifact : null)},
              waiting_on_person: payload.asked_of, edited_at: null
            };
            asks.push(row);
            return { code: 0, body: { status: 'created', receipt: row } };
          }
          return { code: 1, body: 'ARTIFACT_LINKED: Asks on issue documents must use the issue route. ' + path };
        })();
        return {
          stdout: new ReadableStream({ async start(controller) {
            const { body } = await response;
            controller.enqueue(new TextEncoder().encode(typeof body === 'string' ? body : JSON.stringify(body)));
            controller.close();
          } }),
          stderr: new Response('').body,
          exited: response.then(({ code }) => code),
        };
      };
      const target = { kind: 'document', ref };
      const plan = { project: 'SMOKE', target, publication_id: lesson.id, principle_id: lesson.id };
      const publish = () => publishDirect(target, lesson, async () => {}, recordReviewIntent(ledger, plan));
      if (scenario === 'uncertain ask') {
        hideAsk = true;
        await assert.rejects(publish(), /committed.*attribute/i);
        assert.equal(asks.length, 1);
        await assert.rejects(publish(), /committed.*attribute/i);
        assert.equal(asks.length, 1, 'an ambiguous POST must not be sent again');
        hideAsk = false;
      }
      const first = await publish();
      if (scenario === 'revert') {
        // The native ask exists but the publisher died before saving its receipt.
        rows.splice(rows.findIndex((row) => row.review_ask), 1);
        revert();
        const line = { type: 'principle_line', id: lesson.id, at: new Date().toISOString(),
          project: lesson.project, line: lesson.line, answer_links: lesson.answerLinks };
        rows.unshift(line);
        const records = rows.slice();
        await recoverReviewAsks(ledger, records);
        await reconcileLearning({ owner: lesson.owner }, ledger, records);
      }
      const repeated = await publish();
      console.log(JSON.stringify({ first, repeated, versions, asks, requests, markdown,
        retired: rows.find((row) => row.type === 'principle_retired') }));
    `;
      const directory = mkdtempSync(join(tmpdir(), "owner-proxy-document-learning-"));
      const state = (() => {
        try {
          const result = Bun.spawnSync([process.execPath, "-e", program], {
            env: {
              ...process.env,
              ...attestDispatchFixture(directory, "http://127.0.0.1:32587"),
              XDG_STATE_HOME: directory,
            },
          });
          if (result.exitCode !== 0)
            throw new Error(result.stderr.toString() || result.stdout.toString());
          return JSON.parse(result.stdout.toString());
        } finally {
          rmSync(directory, { recursive: true, force: true });
        }
      })();
      const { first, repeated, versions, asks, requests } = state;
      if (scenario === "revert before ask") {
        expect(first).toMatchObject({ link: `${ref}@v2`, ownerReverted: true });
        expect(repeated).toEqual(first);
        expect(versions).toHaveLength(3);
        expect(asks).toHaveLength(0);
        expect(requests).not.toContain(reviewPath);
        expect(state.markdown).toBe(baseline);
        return;
      }
      expect(first).toMatchObject({ link: `${ref}@v2`, reviewAsk: `${reviewRef}/ask/${ask}` });
      if (scenario === "revert") {
        expect(state).toMatchObject({
          retired: { reason: "owner_reverted_document" },
          repeated: { ...first, ownerReverted: true },
          markdown: baseline,
        });
      } else {
        expect(repeated).toEqual(first);
      }
      expect(versions).toHaveLength(scenario === "revert" ? 3 : 2);
      expect(asks).toHaveLength(1);
      expect(requests.filter((path: string) => path === reviewPath)).toHaveLength(1);
    }
  );
}
