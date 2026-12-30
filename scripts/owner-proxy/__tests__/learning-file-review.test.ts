import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const lib = (name: string) =>
  new URL(`../../../skills/owner-proxy/scripts/lib/${name}.ts`, import.meta.url).pathname;
const base = "# Principles\n\n- Keep the rollout reversible.\n";
const lesson = {
  id: "01KDX2C4000000000000000000",
  issue: "",
  project: "SMOKE",
  owner: { email: "file-owner@example.test", github: "fixture-owner" },
  line: "Verify the backup before removing the replica.",
  answerLinks: ["https://github.com/sjawhar/legion-smoke/pull/23#pullrequestreview-23"],
};
const ask = "d67d25b2-2620-4bf9-9516-654cdd53378a";
const artifact = "f3dc96cc-69cd-43a0-a5c1-5432dfe640be";
const reviewPath = `/api/v1/artifacts/${artifact}/asks`;
const reviewRef = `dispatch://SMOKE/artifact/owner-proxy-lesson-${lesson.id.toLowerCase()}-new-md`;

test.each([
  "publish without a review issue",
  "refuse a write when Dispatch refuses its review",
  "honor Revert before an interrupted file write",
  "honor Revert between checking the ask and writing the file",
  "recover Revert after publication stops following the file write",
  "revert with the source kind off",
])(
  "outside-checkout file learning can %s",
  async (mode) => {
    const dir = await mkdtemp(join(tmpdir(), "owner-proxy-file-review-"));
    try {
      const file = join(dir, "principles.md");
      const program = `
        import assert from 'node:assert/strict';
        import { publishDirect } from ${JSON.stringify(lib("learning-direct"))};
        import { reconcileLearning } from ${JSON.stringify(lib("learning-ledger"))};
        import { readJudgeInstructions } from ${JSON.stringify(lib("judge-instructions"))};
        import { recordReviewIntent } from ${JSON.stringify(lib("learning-review-ask"))};
        import { renderLesson } from ${JSON.stringify(lib("learning-types"))};
        const lesson = ${JSON.stringify(lesson)};
        const mode = ${JSON.stringify(mode)};
        const nativeOwner = lesson.owner.email;
        if (mode === 'honor Revert before an interrupted file write') lesson.owner.email = 'File-Owner@example.test';
        let reverted = mode === 'revert with the source kind off';
        let readOpenReview = false;
        const interruptAfterWrite = mode === 'recover Revert after publication stops following the file write';
        const asks = [], rows = [];
        const docs = new Map();
        const file = ${JSON.stringify(file)};
        const base = ${JSON.stringify(base)};
        const reviewPath = ${JSON.stringify(reviewPath)};
        const reviewRef = ${JSON.stringify(reviewRef)};
        const ask = ${JSON.stringify(ask)};
        const artifact = ${JSON.stringify(artifact)};
        const target = { kind: 'file', path: file };
        const ledger = { readDays: async () => rows.slice(), append: async (entry) => { rows.push(entry); return entry; } };
        const plan = { project: lesson.project, target, publication_id: lesson.id, principle_id: lesson.id };
        const spawn = Bun.spawn;
        Bun.spawn = function(options, ...args) {
          const cmd = Array.isArray(options) ? options : options.cmd;
          if (cmd[0] === 'flock') return spawn(options, ...args);
          assert.equal(cmd[0], 'dispatch');
          const arg = (name) => cmd[cmd.indexOf(name) + 1];
          const response = (async () => {
            if (cmd[1] === 'artifact') {
              assert.equal(arg('--project'), 'SMOKE');
              assert(!cmd.includes('--issue'));
              const slug = arg('--name').replace(/\\.md$/, '-md');
              docs.set(slug, { markdown: await options.stdin.text(), id: slug.endsWith('-new-md') ? artifact : 'da24ea29-422f-424d-9cd8-7c0c896ca329' });
              return { body: {} };
            }
            const path = arg('--path');
            if (path.startsWith('/api/v1/projects/SMOKE/artifacts/')) {
              const doc = docs.get(path.split('/').at(-1));
              return doc ? { body: { id: doc.id, kind: 'doc', versions: [{ number: 1 }] } }
                : { code: 1, status: 404, body: { code: 'ARTIFACT_NOT_FOUND', error: 'fixture does not yet exist' } };
            }
            if (path.includes('/text?')) {
              const doc = [...docs.values()].find((doc) => path.split('/')[4] === doc.id);
              assert(doc, path);
              return { body: { markdown: doc.markdown, token: 'snapshot', blocks: [] } };
            }
            if (path === reviewPath + '?state=all') return { body: asks };
            if (path === reviewPath && arg('--method') === 'POST') {
              if (mode === 'refuse a write when Dispatch refuses its review')
                return { code: 1, status: 403, body: { code: 'FORBIDDEN', error: 'fixture cannot ask for review' } };
              const payload = JSON.parse(await options.stdin.text());
              const row = { ...payload, asked_of: payload.asked_of.toLowerCase(), id: ask, kind: 'question', author: { ...payload.actor, proven: true } };
              asks.push(row);
              return { body: row };
            }
            assert.equal(path, '/api/v1/asks/' + ask);
            if (interruptAfterWrite && reverted && (await Bun.file(file).text()).includes(publishedLine))
              return { code: 1, status: 503, body: {} };
            if (!reverted) readOpenReview = true;
            return { body: { ask: reverted
              ? { state: 'answered', answer: { user: nativeOwner, selected: ['Revert'] } }
              : { state: 'open' }
            } };
          })();
          return {
            stdout: new ReadableStream({ async start(controller) {
              controller.enqueue(new TextEncoder().encode(JSON.stringify((await response).body)));
              controller.close();
            } }),
            stderr: new ReadableStream({ async start(controller) {
              const { status } = await response;
              if (status) controller.enqueue(new TextEncoder().encode('dispatch: status: ' + status + '\\n'));
              controller.close();
            } }),
            exited: response.then(({ code }) => code ?? 0),
          };
        };
        const publishedLine = renderLesson(lesson);
        if (mode !== 'revert with the source kind off') {
          await Bun.write(file, base);
          const publish = (stop = async () => {}) =>
            publishDirect(target, lesson, stop, recordReviewIntent(ledger, plan));
          if (mode === 'refuse a write when Dispatch refuses its review') {
            await assert.rejects(publish(), /owner review ask.*did not read back/);
            console.log(JSON.stringify({ asks, text: await Bun.file(file).text() }));
          } else if (mode === 'honor Revert before an interrupted file write') {
            await assert.rejects(publish(async () => {
              if (asks.length) throw new Error('interrupted after the ask opened');
            }), /interrupted after the ask opened/);
            assert.equal(await Bun.file(file).text(), base);
            reverted = true;
            const receipt = await publish();
            console.log(JSON.stringify({ receipt, asks: asks.length, text: await Bun.file(file).text() }));
          } else if (mode === 'honor Revert between checking the ask and writing the file' || interruptAfterWrite) {
            const line = { id: lesson.id, type: 'principle_line', at: new Date().toISOString(),
              project: lesson.project, line: lesson.line, answer_links: lesson.answerLinks };
            rows.push(line);
            const config = { path: file, owner: lesson.owner, projects: {}, principles: { path: file } };
            const publication = publish(async () => {
              if (readOpenReview && !reverted) {
                reverted = true;
                await reconcileLearning(config, ledger, await ledger.readDays());
              }
            });
            let receipt;
            let beforeRestore;
            if (interruptAfterWrite) {
              await assert.rejects(publication, /Could not read file review/);
              assert((await Bun.file(file).text()).includes(publishedLine));
              assert(rows.some((row) => row.type === 'principle_retired'));
              beforeRestore = await ledger.readDays();
              await reconcileLearning(config, ledger, beforeRestore.slice());
            } else {
              receipt = await publication;
            }
            assert(reverted, 'the owner must answer in the window before the file write');
            const judged = await readJudgeInstructions(config, lesson.project, await ledger.readDays());
            console.log(JSON.stringify({ receipt, asks: asks.length, text: await Bun.file(file).text(),
              learned: judged.instructions.learned, configured: judged.instructions.principles.text,
              retired: rows.find((row) => row.type === 'principle_retired') }));
            if (interruptAfterWrite) {
              // A later owner edit is not residue from the interrupted publication.
              const ownerEdit = base + publishedLine + '\\n';
              await Bun.write(file, ownerEdit);
              await reconcileLearning(config, ledger, await ledger.readDays());
              assert.equal(await Bun.file(file).text(), ownerEdit);
              await reconcileLearning(config, ledger, beforeRestore);
              assert.equal(await Bun.file(file).text(), ownerEdit);
              assert.equal(rows.filter((row) => row.type === 'principle_file_restored').length, 1);
            }
          } else {
            const receipt = await publish();
            assert.deepEqual(await publish(), receipt);
            const snapshots = [...docs.values()].map((doc) => doc.markdown);
            console.log(JSON.stringify({ receipt, asks, snapshots, text: await Bun.file(file).text() }));
          }
        } else {
          await Bun.write(file, base + publishedLine + '\\n');
          const line = { id: lesson.id, type: 'principle_line', at: new Date().toISOString(), project: 'SMOKE', answer_kind: 'code_owner_reviews', line: lesson.line };
          const receipt = { destination: target, publishedLine, reviewAsk: reviewRef + '/ask/' + ask };
          rows.push(line, { type: 'principle_update', principle_id: line.id, destination: 'file', receipt, link: reviewRef });
          const config = { path: file, owner: lesson.owner, kinds: { code_owner_reviews: 'off', questions: 'shadow' }, projects: {} };
          const records = await ledger.readDays();
          const before = await readJudgeInstructions(config, 'SMOKE', records);
          await reconcileLearning(config, ledger, records);
          const after = await readJudgeInstructions(config, 'SMOKE', records);
          console.log(JSON.stringify({
            before: before.instructions.learned,
            active: after.instructions.learned,
            retired: records.at(-1),
            text: await Bun.file(file).text()
          }));
        }
      `;
      const result = Bun.spawnSync([process.execPath, "-e", program], {
        env: {
          ...process.env,
          ...attestDispatchFixture(dir, "http://127.0.0.1:32587"),
          OMP_SESSION_ID: "fixture-file-review",
          XDG_STATE_HOME: dir,
        },
      });
      expect(result.exitCode, result.stderr.toString()).toBe(0);
      const read = JSON.parse(result.stdout.toString());
      if (mode === "publish without a review issue") {
        expect(read.receipt).toMatchObject({
          reviewAsk: `${reviewRef}/ask/${ask}`,
          link: reviewRef,
        });
        expect(read.asks).toHaveLength(1);
        expect(read.asks[0]).toMatchObject({
          asked_of: lesson.owner.email,
          options: [{ label: "Keep" }, { label: "Revert" }],
        });
        expect(read.asks[0].question).toContain(reviewRef.replace(/-new-md$/, "-old-md"));
        expect(read.asks[0].question).toContain(reviewRef);
        expect(read.snapshots).toEqual([
          "No principle line was present.",
          `- ${lesson.line} [Owner answer](${lesson.answerLinks[0]})`,
        ]);
        expect(read.text).toContain(lesson.line);
      } else if (mode === "refuse a write when Dispatch refuses its review") {
        expect(read).toEqual({ asks: [], text: base });
      } else if (mode === "honor Revert before an interrupted file write") {
        expect(read).toMatchObject({
          receipt: { reviewAsk: `${reviewRef}/ask/${ask}`, ownerReverted: true },
          asks: 1,
          text: base,
        });
      } else if (mode === "honor Revert between checking the ask and writing the file") {
        expect(read).toMatchObject({
          retired: { reason: "owner_reverted_file" },
          receipt: { reviewAsk: `${reviewRef}/ask/${ask}`, ownerReverted: true },
          asks: 1,
          text: base,
          learned: [],
          configured: base,
        });
      } else if (mode === "recover Revert after publication stops following the file write") {
        expect(read).toMatchObject({
          retired: { reason: "owner_reverted_file" },
          asks: 1,
          text: base,
          learned: [],
          configured: base,
        });
      } else {
        expect(read).toMatchObject({
          before: [{ id: lesson.id, line: lesson.line }],
          active: [],
          retired: {
            type: "principle_retired",
            principle_id: lesson.id,
            reason: "owner_reverted_file",
          },
          text: base,
        });
      }
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  },
  30_000
);
