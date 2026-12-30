import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";
import { t7AnswerRegressions } from "./fixtures/t7-answer-regressions.ts";
import { t7KeyedRegressions } from "./fixtures/t7-keyed-attribution.ts";
import { t7PriorRegressions } from "./fixtures/t7-prior-regressions.ts";

const lib = (file: string) =>
  new URL(`../../../skills/owner-proxy/scripts/lib/${file}.ts`, import.meta.url).pathname;

const cases = [
  { name: "before the first file plan", legacy: "no plan" },
  { name: "a plan before review delivery", legacy: "no ask" },
  { name: "publish stage before intent", operation: "publish", cut: "before intent" },
  {
    name: "cleanup removes an intentless stage at publisher restart",
    operation: "publish",
    cut: "before intent",
    reapStage: true,
  },
  { name: "publish intent without read-back", operation: "publish", cut: "after intent append" },
  { name: "publish intent before rename", operation: "publish", cut: "before rename" },
  {
    name: "owner edits the file after the publish read",
    operation: "publish",
    cut: "file changed",
  },
  { name: "publish rename before directory sync", operation: "publish", cut: "before sync" },
  { name: "publish rename before completion", operation: "publish", cut: "before commit row" },
  { name: "publish completion without read-back", operation: "publish", cut: "after commit row" },
  { name: "publish completion before review read", operation: "publish", cut: "before review" },
  { name: "publish read-back before the publication receipt", operation: "publish" },
  { name: "an owner-authored line already present before publication", legacy: "new no-op" },
  { name: "Revert before a new publisher acquires the lock", legacy: "new fenced" },
  { name: "replacement retires a new publisher without an owner Revert", legacy: "new replaced" },
  { name: "Round 6 native Revert wins over replacement", legacy: "new native revert" },
  { name: "restore stage before intent", operation: "restore", cut: "before intent" },
  { name: "restore intent without read-back", operation: "restore", cut: "after intent append" },
  { name: "restore intent before rename", operation: "restore", cut: "before rename" },
  { name: "restore rename before directory sync", operation: "restore", cut: "before sync" },
  { name: "restore rename before completion", operation: "restore", cut: "before commit row" },
  { name: "restore completion without read-back", operation: "restore", cut: "after commit row" },
  {
    name: "restore completion before the terminal receipt",
    operation: "restore",
    cut: "before restore receipt",
  },
  { name: "restore receipt without read-back", operation: "restore", cut: "after restore receipt" },
  {
    name: "restore a replacement and keep neighboring owner edits",
    operation: "restore",
    replace: true,
  },
  { name: "legacy published file receipt", legacy: "published receipt" },
  {
    name: "legacy file plan with review ask but no publication receipt",
    legacy: "pending receipt",
  },
  { name: "legacy retirement using principle_id", legacy: "retired principle_id" },
  { name: "legacy retirement using line_id", legacy: "retired line_id" },
  { name: "legacy replacement retirement after an owner Revert", legacy: "retired then replaced" },
  { name: "legacy retirement with no mutation evidence", legacy: "no receipt" },
  { name: "legacy terminal restore row", legacy: "restore marker" },
  { name: "legacy file_restored on a retirement", legacy: "inline restore" },
  { name: "legacy ownerReverted in a publication receipt", legacy: "revert receipt" },
  { name: "the staging directory is unavailable", legacy: "lost stage" },
  { name: "a completion row without its prepare intent", legacy: "missing intent" },
  { name: "an edited path points to another file", legacy: "changed path" },
];

async function runFileScenario(scenario: (typeof cases)[number]) {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-file-recovery-"));
  try {
    const program = `
      import assert from 'node:assert/strict';
      import { readdir, rename, symlink, unlink, writeFile } from 'node:fs/promises';
      import { join } from 'node:path';
      import { newEntry } from ${JSON.stringify(lib("entry"))};
      import { stagePrinciplesEdit, withPrinciplesFileLock } from ${JSON.stringify(lib("learning-file"))};
      import { publishReviewedFile } from ${JSON.stringify(lib("learning-file-review"))};
      import { fileReviewJournal, reconcileLearning } from ${JSON.stringify(lib("learning-ledger"))};
      const dir = ${JSON.stringify(dir)};
      const scenario = ${JSON.stringify(scenario)};
      const path = join(dir, 'principles.md');
      const ref = 'dispatch://SMOKE/artifact/principles-md';
      const ask = 'c89f8813-db3d-4f59-a214-7f422567ff8a';
      const owner = { email: 'owner@example.test', github: 'example-owner' };
      const line = 'Verify a restore before removing its backup.';
      const answer = 'https://github.com/example/project/pull/5#pullrequestreview-5';
      const publishedLine = '- ' + line + ' [Owner answer](' + answer + ')';
      const previousLine = scenario.replace ? '- Check backups before edits.' : undefined;
      const header = '# Principles\\n\\n- Keep audit notes.\\n';
      const base = header + (previousLine ? previousLine + '\\n' : '');
      const published = base === header ? base + publishedLine + '\\n' : base.replace(previousLine, publishedLine);
      const neighbor = (bytes) => bytes.replace('Keep audit notes.', 'Keep audit and restore notes.');
      const review = { path, publishedLine, previousLine, link: ref, reviewAsk: ref + '/ask/' + ask };
      const config = { path, owner, projects: {} };
      const metadata = { kind: 'proxy', actor: 'agent:fixture', session: 'fixture', project: 'SMOKE' };
      const principle = newEntry({ ...metadata, type: 'principle_line', line, answer_links: [answer] });
      const rows = [principle];
      let reverted = false;
      let hideHistory = false;
      let armed = false;
      let hit = false;
      let reads = 0;
      const error = new Error('interrupted at ' + scenario.cut);
      const trip = (cut, row) => armed && !hit && scenario.cut === cut &&
        (row?.operation === scenario.operation || row?.type === 'principle_file_restored');
      const append = async (row) => {
        const state = row.state;
        if ((state === 'prepared' && trip('before intent', row)) ||
            (state === 'committed' && trip('before commit row', row)) ||
            (row.type === 'principle_file_restored' && trip('before restore receipt', row))) {
          hit = true;
          throw error;
        }
        rows.push(row);
        if ((state === 'prepared' && trip('after intent append', row)) ||
            (state === 'committed' && trip('after commit row', row)) ||
            (row.type === 'principle_file_restored' && trip('after restore receipt', row))) {
          hit = true;
          throw error;
        }
        return row;
      };
      const ledger = {
        append,
        readDays: async () => {
          if (hideHistory) return [];
          const last = rows.at(-1);
          if (last?.operation === 'restore' && last.state === 'prepared' &&
              (trip('before rename', last) || trip('before sync', last))) {
            hit = true;
            throw error;
          }
          return rows.slice();
        }
      };
      const stop = async () => {
        const last = rows.at(-1);
        if (last?.state !== 'prepared') return;
        if (trip('file changed', last)) {
          hit = true;
          await writeFile(path, neighbor(await Bun.file(path).text()));
        }
        if (trip('before rename', last) || trip('before sync', last)) {
          hit = true;
          throw error;
        }
      };
      const spawn = Bun.spawn;
      Bun.spawn = function(options, ...args) {
        const cmd = Array.isArray(options) ? options : options.cmd;
        if (cmd[0] === 'flock') return spawn(options, ...args);
        assert.deepEqual(cmd, ['dispatch', 'api', '--path', '/api/v1/asks/' + ask]);
        reads++;
        const bad = rows.some((row) => row.operation === 'publish' && row.state === 'committed') &&
          trip('before review', { operation: 'publish' });
        if (bad) hit = true;
        const askBody = reverted
          ? { state: 'answered', answer: { user: owner.email, selected: ['Revert'] } }
          : { state: 'open' };
        return {
          stdout: new Response(JSON.stringify({ ask: askBody })).body,
          stderr: new Response(bad ? 'dispatch: status: 503\\n' : '').body,
          exited: Promise.resolve(bad ? 1 : 0),
        };
      };
      const journal = fileReviewJournal(ledger, principle);
      const destination = { kind: 'file', path };
      const reconcile = async (snapshot = rows.slice()) => {
        const errors = [];
        await reconcileLearning(config, ledger, snapshot, undefined,
          (_row, error) => { errors.push(error); });
        return errors;
      };
      const publisher = () => publishReviewedFile(review, owner, stop, journal);
      const stages = async () => (await readdir(dir)).filter((name) => name.startsWith('.owner-proxy-learn-'));
      const preservedStages = [];
      const retry = async (crashedOperation, state) => {
        if (scenario.cut) {
          const expected = scenario.cut === 'file changed' ? /file changed during the edit/ :
            scenario.cut === 'before review' ? /Could not read file review/ : error;
          await assert.rejects(crashedOperation, expected);
          assert.equal(hit, true, 'The requested interruption actually occurred');
          if (scenario.cut === 'before sync') {
            const intent = rows.findLast((row) => row.operation === scenario.operation && row.state === 'prepared');
            assert(intent, 'A rename must have a durable intent');
            const staged = join(dir, intent.stage, 'staged');
            assert.equal(await Bun.file(staged).text(), state, 'The real updater staged the new file');
            await rename(staged, path);
          }
        } else {
          await crashedOperation;
        }
        armed = false;
      };
      const record = (fields) => append(newEntry({ ...metadata, principle_id: principle.id, ...fields }));
      const legacy = scenario.legacy;
      const newPlan = !legacy || legacy.startsWith('new ');
      if (!['no plan', 'no receipt', 'published receipt', 'revert receipt'].includes(legacy)) {
        await record({ type: 'principle_target', publication_id: principle.id, target: destination,
          file_transaction: newPlan || undefined, previous_line: previousLine,
          ...(legacy === 'no ask' ? {} : { review_ask: review.reviewAsk, review_intent: {
            parent: '/api/v1/artifacts/62b08fed-77ac-40a9-a3a8-399a235b1903/asks', ref,
            question: 'Keep or restore?', owner: owner.email, session: metadata.session,
          } }) });
      }
      if (legacy === 'published receipt' || legacy === 'revert receipt') {
        await record({ type: 'principle_update', destination: 'file', link: ref,
          receipt: { destination, publishedLine, reviewAsk: review.reviewAsk,
            ...(legacy === 'revert receipt' && { ownerReverted: true }) } });
      }
      if (['retired principle_id', 'retired line_id', 'retired then replaced', 'no receipt',
          'restore marker', 'inline restore'].includes(legacy)) {
        await record({ type: 'principle_retired', reason: 'owner_reverted_file', link: ref,
          ...(legacy === 'retired line_id' ? { principle_id: undefined, line_id: principle.id } : {}),
          file_restored: legacy === 'inline restore' || undefined });
      }
      if (legacy === 'retired then replaced' || legacy === 'new replaced')
        await record({ type: 'principle_retired', reason: 'replaced', link: ref });
      if (legacy === 'lost stage')
        await record({ type: 'principle_file_change', path, operation: 'publish', state: 'prepared',
          stage: '.owner-proxy-learn-AbC123' });
      if (legacy === 'missing intent')
        await record({ type: 'principle_file_change', path, operation: 'restore', state: 'committed',
          intent_id: 'missing-intent' });
      if (legacy === 'restore marker') await record({ type: 'principle_file_restored', link: ref });
      const staleActive = rows.filter((row) => row.type !== 'principle_retired' && row.type !== 'principle_file_restored');
      const startsPublished = legacy && !['new fenced', 'new replaced', 'new native revert'].includes(legacy);
      await writeFile(path, startsPublished ? published : base);
      if (legacy === 'changed path') {
        const other = join(dir, 'owner-edited.md');
        await writeFile(other, published);
        await unlink(path);
        await symlink(other, path);
      }

      if (scenario.operation === 'publish') {
        armed = true;
        await retry(publisher(), published);
        const committed = !['before intent','after intent append','before rename','file changed'].includes(scenario.cut);
        let expected = scenario.cut === 'file changed' ? neighbor(base) : base;
        assert.equal(await Bun.file(path).text(), committed ? published : expected);
        if (scenario.reapStage) {
          const abandoned = await stages();
          assert.equal(abandoned.length, 1, 'The crash left one private stage');
          assert(!rows.some((row) => row.state === 'prepared'));
          const sibling = join(dir, 'sibling.md');
          await writeFile(sibling, base);
          const stage = (file) => withPrinciplesFileLock(file, (locked) => stagePrinciplesEdit(locked, publishedLine));
          const foreign = await stage(sibling);
          const referenced = await stage(path);
          assert(foreign && referenced);
          preservedStages.push(foreign.name, referenced.name);
          await record({ type: 'principle_file_change', principle_id: 'different-principle',
            path, operation: 'publish', state: 'prepared', stage: referenced.name });
          reverted = true;
          hideHistory = true;
          await assert.rejects(publisher(), /principles file review is missing from the ledger/);
          assert.equal(await Bun.file(path).text(), base);
          assert((await stages()).includes(abandoned[0]));
          hideHistory = false;
          assert.equal(await publisher(), 'owner_reverted');
          assert.equal(await Bun.file(path).text(), base);
          assert.deepEqual((await stages()).sort(), preservedStages.slice().sort(),
            'Restart removes only the unreferenced stage belonging to this file');
          assert.equal(await Bun.file(join(dir, foreign.name, 'staged')).text(), published);
          assert.equal(await Bun.file(join(dir, referenced.name, 'staged')).text(), published);
        }
        if (!committed) {
          expected = scenario.cut === 'file changed' ? neighbor(published) : published;
          await writeFile(path, expected);
        }
        reverted = true;
        assert.deepEqual(await reconcile(), []);
        assert.equal(await Bun.file(path).text(), expected);
      } else if (scenario.operation === 'restore') {
        assert.equal(await publisher(), 'published');
        if (scenario.replace) await writeFile(path, neighbor(published));
        reverted = true;
        armed = true;
        const recovered = reconcile();
        await retry(recovered.then((errors) => { if (errors.length) throw errors[0]; }), base);
        const committed = !['before intent','after intent append','before rename'].includes(scenario.cut);
        if (committed) {
          assert.equal(await Bun.file(path).text(), scenario.replace ? neighbor(base) : base);
          await writeFile(path, scenario.replace ? neighbor(published) : published);
        } else {
          assert.equal(await Bun.file(path).text(), published);
        }
        assert.deepEqual(await reconcile(), []);
        assert.equal(await Bun.file(path).text(), committed
          ? (scenario.replace ? neighbor(published) : published) : base);
      } else if (legacy === 'new native revert') {
        assert.equal(await publisher(), 'published');
        const successor = newEntry({ ...metadata, type: 'principle_line', line: 'Check backups.' });
        await append(successor);
        const active = rows.slice();
        await record({ type: 'principle_retired', reason: 'replaced', replaced_by: successor.id, link: ref });
        const retired = rows.slice();
        assert.deepEqual(await reconcile(), []);
        assert.equal(await Bun.file(path).text(), published, 'Proxy replacement cannot restore the file');
        reverted = true;
        for (const snapshot of [retired, active]) {
          rows.splice(0, rows.length, ...retired);
          await writeFile(path, published);
          assert.deepEqual(await reconcile(snapshot.slice()), []);
          assert.equal(await Bun.file(path).text(), base, 'Native Revert removes the superseded line');
          assert(rows.some((row) => row.type === 'principle_retired' && row.reason === 'owner_reverted_file'));
        }
        rows.splice(0, rows.length, ...retired);
        await writeFile(path, published);
        assert.equal(await publisher(), 'owner_reverted');
        assert.equal(await Bun.file(path).text(), base);
      } else if (legacy === 'new replaced') {
        assert.equal(await publisher(), 'retired');
        assert.equal(await Bun.file(path).text(), base);
        assert(!rows.some((row) => row.type === 'principle_file_change' || row.type === 'principle_file_restored'));
      } else if (legacy === 'new no-op' || legacy === 'new fenced') {
        if (legacy === 'new no-op') {
          assert.equal(await publisher(), 'published');
          assert(rows.some((row) => row.operation === 'publish' && row.state === 'unchanged'));
          reverted = true;
          assert.deepEqual(await reconcile(), []);
        } else {
          reverted = true;
          assert.deepEqual(await reconcile(), []);
          await writeFile(path, published);
          assert.equal(await publisher(), 'owner_reverted');
          assert(!rows.some((row) => row.operation === 'publish'));
        }
        assert.equal(await Bun.file(path).text(), published);
      } else {
        reverted = true;
        const errors = await reconcile();
        const blocked = {
          'no receipt': /without its file receipt/,
          'lost stage': /ENOENT/,
          'missing intent': /does not identify one pending edit/,
          'changed path': /saved principles file path changed/,
        }[legacy];
        assert.equal(errors.length, blocked ? 1 : 0);
        if (blocked) assert.match(String(errors[0]), blocked);
        const untouched = blocked ||
          ['no plan','no ask','restore marker','inline restore','revert receipt'].includes(legacy);
        assert.equal(await Bun.file(path).text(), untouched ? published : base);
        if (untouched) assert.equal(reads, 0);
      }

      const restored = rows.filter((row) => row.type === 'principle_file_restored').length;
      if (restored) {
        assert.equal(restored, 1);
        await writeFile(path, published);
        const staleRetired = rows.filter((row) => row.type !== 'principle_file_restored');
        for (const snapshot of [rows.slice(), staleActive, staleRetired]) {
          assert.deepEqual(await reconcile(snapshot), []);
          assert.equal(await Bun.file(path).text(), published);
        }
        assert.equal(rows.filter((row) => row.type === 'principle_file_restored').length, 1);
      }
      const pending = legacy === 'lost stage' ? [] : rows.filter((row) =>
        row.state === 'prepared' && row.principle_id === principle.id);
      for (const intent of pending) {
        assert.equal(rows.filter((row) => row.intent_id === intent.id).length, 1);
      }
      const remaining = await stages();
      if (scenario.cut === 'before intent' && !scenario.reapStage) {
        assert(remaining.length <= 1 && remaining.every((name) => !pending.some((row) => row.stage === name)));
      } else {
        assert.deepEqual(remaining.sort(), preservedStages.sort());
      }
      console.log('recovery verified');
    `;
    const result = Bun.spawnSync([process.execPath, "-e", program], {
      env: {
        ...process.env,
        ...attestDispatchFixture(dir, "http://127.0.0.1:32587"),
        OMP_SESSION_ID: "fixture-file-recovery",
        XDG_STATE_HOME: dir,
      },
    });
    expect(result.exitCode, result.stderr.toString()).toBe(0);
    expect(result.stdout.toString()).toContain("recovery verified");
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

const learningRegressions = [
  ...cases.map((scenario) => ({
    name: `principles file restart preserves the expected text after ${scenario.name}`,
    run: () => runFileScenario(scenario),
    timeout: 30_000,
    concurrent: false,
  })),
  ...t7AnswerRegressions.map((row) => ({ ...row, timeout: 30_000, concurrent: false })),
  ...t7KeyedRegressions.map((row) => ({ ...row, timeout: 30_000, concurrent: false })),
  ...t7PriorRegressions.map((row) => ({ ...row, concurrent: true })),
];

for (const { name, run, timeout, concurrent } of learningRegressions) {
  const register = concurrent ? test.concurrent : test;
  register(name, run, timeout);
}
