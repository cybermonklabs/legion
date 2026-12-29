import { expect, test } from "bun:test";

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
  test(`${scope} document publishes one review ask on its Dispatch owner`, async () => {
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
      process.env.OMP_SESSION_ID = 'publication-agent';
      const ref = ${JSON.stringify(ref)};
      const lesson = ${JSON.stringify(lesson)};
      const reviewPath = ${JSON.stringify(reviewPath)};
      const versions = [{ number: 1 }];
      let markdown = ${JSON.stringify(baseline)};
      const asks = [];
      const requests = [];
      const rows = [];
      const ledger = { readDays: async () => rows, append: async (entry) => { rows.push(entry); return entry; } };
      Bun.spawn = ({ cmd, stdin }) => {
        assert.equal(cmd[0], 'dispatch');
        const arg = (name) => cmd[cmd.indexOf(name) + 1];
        const response = (async () => {
          if (cmd[1] === 'doc-edit') {
            assert.equal(arg('--ref'), ref);
            const [edit] = JSON.parse(await stdin.text());
            assert.equal(edit.op, 'insert');
            markdown += edit.markdown + '\\n';
            versions.push({ number: 2, summary: arg('--summary') });
            return { code: 0, body: {} };
          }
          assert.equal(cmd[1], 'api');
          const path = arg('--path');
          requests.push(path);
          if (path === ${JSON.stringify(metadata)})
            return { code: 0, body: { id: ${JSON.stringify(artifact)}, kind: 'doc', versions } };
          if (path === ${JSON.stringify(`/api/v1/artifacts/${artifact}/text?blocks=true`)})
            return { code: 0, body: { markdown, token: 'document-version', blocks: [] } };
          if (path === reviewPath + '?state=all') return { code: 0, body: asks };
          if (path === reviewPath && arg('--method') === 'POST') {
            const payload = JSON.parse(await stdin.text());
            assert.equal(payload.asked_of, lesson.owner.email);
            assert.ok(payload.question.includes(ref + '@v2'));
            assert.equal(rows.at(-1).review_intent.question, payload.question);
            const row = {
              ...payload, id: ${JSON.stringify(ask)}, kind: 'question', author: {...payload.actor, proven:true},
              waiting_on_person: payload.asked_of, asked_of: null
            };
            asks.push(row);
            return { code: 0, body: row };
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
      const first = await publish();
      const repeated = await publish();
      console.log(JSON.stringify({ first, repeated, versions, asks, requests }));
    `;
    const result = Bun.spawnSync([process.execPath, "-e", program]);
    if (result.exitCode !== 0)
      throw new Error(result.stderr.toString() || result.stdout.toString());
    const { first, repeated, versions, asks, requests } = JSON.parse(result.stdout.toString());
    expect(first).toMatchObject({ link: `${ref}@v2`, reviewAsk: `${reviewRef}/ask/${ask}` });
    expect(repeated).toEqual(first);
    expect(versions).toHaveLength(2);
    expect(asks).toHaveLength(1);
    expect(requests.filter((path: string) => path === reviewPath)).toHaveLength(1);
  });
}
