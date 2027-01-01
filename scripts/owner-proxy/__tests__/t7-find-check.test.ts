import { expect, test } from "bun:test";
import { withDailyLearningFixture } from "./fixtures/t7-daily-learning-native.ts";

const moduleUrl = new URL(
  "../../../skills/owner-proxy/scripts/lib/learning-daily-find-check.ts",
  import.meta.url
);

async function runDailyCheckProgram(program: string) {
  const child = Bun.spawn([process.execPath, "-e", program], { stdout: "pipe", stderr: "pipe" });
  const [status, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  expect(status, stdout + stderr).toBe(0);
}

async function exerciseDailyCheck(verify: string) {
  const program = `
    import assert from 'node:assert/strict';
    import { findAndCheckDailyEdits } from ${JSON.stringify(moduleUrl.href)};
    import { withWakeDeadline } from ${JSON.stringify(new URL("./wake-deadline.ts", moduleUrl).href)};

    const project = 'SMOKE';
    const link = 'dispatch://SMOKE-1/comment/4ea87e4f-c25c-49e8-a94e-6d1c0bdb4dea';
    const uncited = 'dispatch://SMOKE-2/comment/ae3f6680-631f-4426-9336-f006a5c96c6d';
    const outside = 'dispatch://OTHER-1/comment/2ad84850-22a0-434b-9410-e46b0c2d263c';
    const source = { project, link, text: 'Use a separate queue.' };
    const sources = [source, { project, link: uncited, text: 'Keep this issue open.' }];
    const start = { version: 1, markdown: 'At the start of the day.', paragraphs: new Map() };
    const system = { project: 'DEMO', artifact: 'system', document: 'spec-system.md', start,
      version: 2, markdown: 'Current native paragraph.',
      paragraphs: new Map([['system-line', 'Current native paragraph.']]) };
    const how = { ...system, project, artifact: 'how', document: 'spec-how-agents-work.md' };
    const documents = [system, how];
    const decision = { decision: source.text, links: [link], timesSaid: 1, coverage: 'none', line: null };
    const otherDecision = { ...decision, decision: 'Assign each queue its own worker.' };
    const report = { decisions: [
      decision,
      otherDecision,
      { ...decision, links: [outside] },
      { ...decision, coverage: 'contradicts', line: { artifact: 'system', quote: 'Invented line.' } },
    ], omitted: [] };
    const good = { artifact: 'system', block: 'system-line', source: link, text: 'Use a separate queue.' };
    const proposals = [
      { ...good, source: outside },
      { ...good, source: uncited },
      { artifact: 'system', block: 'system-line', text: 'No cited source.' },
      { ...good, artifact: 'outside' },
      { ...good, block: 'invented-line' },
      { ...good, text: '**Queue**' },
      good,
      { ...good, text: 'Send it to a second queue.' },
    ];
    const native = { record: 'The thread confirms the selected option.',
      earlier: [{ ...source, text: 'Use one queue per system.' }],
      later: [{ ...source, text: 'Keep the separate queue.' }] };
    const workerContext = { ...native, record: 'The reply explains when to assign a worker.' };
    const calls = [];
    const checkCalls = ['find', 'load', 'load', 'check'];
    const wakeBudgetMs = 2_000;
    let wakeClockMs = 0;
    let failure = '';
    Bun.spawn = ({ cmd, stdin, stdout, stderr }) => {
      const [binary, ...args] = cmd;
      assert.equal(binary, 'omp');
      const modelIndex = args.indexOf('--model');
      assert(modelIndex >= 0);
      assert.deepEqual(args.splice(modelIndex, 2), ['--model', 'fixture/model']);
      assert.deepEqual(args.sort(), [
        '--no-context-files', '--no-extensions', '--no-session', '--no-skills', '--no-tools', '-p',
      ]);
      assert(stdin instanceof Blob);
      assert.equal(stdout, 'pipe');
      assert.equal(stderr, 'pipe');
      const stopped = Promise.withResolvers();
      let exitCode = 0;
      const completed = stdin.text().then((input) => {
        const lines = input.split('\\n');
        const packet = JSON.parse(lines.pop());
        assert(lines.join('\\n').trim());
        calls.push(packet.phase);
        assert.deepEqual(packet.documents.map(({artifact}) => artifact), ['how', 'system']);
        if (packet.phase === 'find') {
          assert.equal(packet.citedContext, undefined);
          assert.deepEqual(packet.sources, sources);
          return JSON.stringify(report);
        }
        assert.equal(packet.phase, 'check');
        assert.deepEqual(packet.report, { decisions: [decision, otherDecision], omitted: [] });
        assert.deepEqual(packet.citedContext, [
          { link, decision: decision.decision, ...native },
          { link, decision: otherDecision.decision, ...workerContext },
        ]);
        assert.equal(packet.documents[1].start.markdown, 'At the start of the day.');
        assert.equal(packet.documents[1].paragraphs['system-line'], 'Current native paragraph.');
        if (failure === 'fields') {
          return '[{"source":"' + outside + '",' + JSON.stringify(good).slice(1) + ']';
        }
        if (failure === 'malformed') return JSON.stringify([good]).slice(0, -1);
        if (failure === 'wrong type') return '"true"';
        if (failure === 'timeout') return stopped.promise;
        if (failure === 'check') exitCode = 7;
        return JSON.stringify(proposals);
      });
      return {
        stdout: new ReadableStream({ async start(controller) {
          try {
            const output = await completed;
            if (exitCode !== 137) {
              controller.enqueue(new TextEncoder().encode(output));
              controller.close();
            }
          } catch (error) { controller.error(error); }
        } }),
        stderr: new Response('').body,
        exited: completed.then(() => exitCode, () => 1),
        kill(signal) {
          assert.equal(signal, 'SIGKILL');
          calls.push('kill');
          exitCode = 137;
          stopped.resolve('');
        },
      };
    };
    const run = () => findAndCheckDailyEdits('fixture/model', sources, documents, async (cited, subject) => {
      calls.push('load');
      assert.deepEqual(cited, source);
      if (subject === decision.decision) return native;
      assert.equal(subject, otherDecision.decision);
      if (failure === 'source') throw new Error('cited record unavailable');
      if (failure === 'timeout') wakeClockMs = wakeBudgetMs - 20;
      return workerContext;
    });
    ${verify}
  `;
  await runDailyCheckProgram(program);
}

test("daily check starts a second model process with validated native citations", () =>
  exerciseDailyCheck(`
    assert.deepEqual(await run(), [good]);
    assert.deepEqual(calls.splice(0), checkCalls);
    failure = 'source';
    await assert.rejects(run, /cited record unavailable/);
    assert.deepEqual(calls.splice(0), ['find', 'load', 'load']);
    failure = 'fields';
    await assert.rejects(run, /repeated .*field/i);
    assert.deepEqual(calls.splice(0), checkCalls);
    failure = 'check';
    await assert.rejects(run, { message: 'The daily learning check command failed with exit code 7' });
    assert.deepEqual(calls, checkCalls);
  `));

test("daily check rejects malformed JSON from the second verifier", () =>
  exerciseDailyCheck(`
    failure = 'malformed';
    await assert.rejects(run, { message: 'The daily learning check returned invalid JSON' });
    assert.deepEqual(calls, checkCalls);
  `));

test("daily check kills a timed-out second verifier", () =>
  exerciseDailyCheck(`
    failure = 'timeout';
    await assert.rejects(
      () => withWakeDeadline({ deadlineMs: wakeBudgetMs, monotonicNow: () => wakeClockMs }, run),
      { message: 'The daily learning check command timed out' }
    );
    assert.deepEqual(calls, [...checkCalls, 'kill']);
  `));

test("daily check rejects a JSON string from the second verifier", () =>
  exerciseDailyCheck(`
    failure = 'wrong type';
    await assert.rejects(run, { message: 'The daily learning check returned no edit list' });
    assert.deepEqual(calls, checkCalls);
  `));

test("daily find excludes open thoughts and fact questions while proposing a stated decision", () =>
  runDailyCheckProgram(`
    import assert from 'node:assert/strict';
    import { findAndCheckDailyEdits } from ${JSON.stringify(moduleUrl.href)};

    const sources = [
      { project: 'SMOKE', link: 'dispatch://SMOKE-4/comment/4ea87e4f-c25c-49e8-a94e-6d1c0bdb4dea',
        text: 'I am thinking about requiring a backup for every rollout. I will decide later.' },
      { project: 'SMOKE', link: 'dispatch://SMOKE-5/comment/ae3f6680-631f-4426-9336-f006a5c96c6d',
        text: 'How long does the restore verification take?' },
      { project: 'SMOKE', link: 'dispatch://SMOKE-6/comment/2ad84850-22a0-434b-9410-e46b0c2d263c',
        text: 'Verify a restoration before every production rollout.' },
    ];
    const possibleDecisions = [
      'Require a backup for every rollout.',
      'Measure the duration of every restore verification.',
      'Verify a restoration before every production rollout.',
    ];
    const artifact = '01e18cce-663b-48d9-8316-ac5a0fe53417';
    const block = '1004f33a-d23b-4adc-a3ba-aa8729ebdf6f';
    const snapshot = { version: 2, markdown: 'Record each production rollout.',
      paragraphs: new Map([[block, 'Record each production rollout.']]) };
    const documents = [
      { ...snapshot, project: 'SMOKE', artifact, document: 'spec-rollout.md', start: snapshot },
    ];
    const calls = [];
    Bun.spawn = ({ cmd, stdin }) => {
      assert.equal(cmd[0], 'omp');
      assert(stdin instanceof Blob);
      const completed = stdin.text().then((input) => {
        const split = input.lastIndexOf('\\n');
        const instructions = input.slice(0, split);
        const packet = JSON.parse(input.slice(split + 1));
        calls.push({ phase: packet.phase, links: packet.sources.map(({ link }) => link) });
        if (packet.phase === 'find') {
          const definesDecision = /comment[^\\n]*decision only when[^\\n]*states[^\\n]*changes one/i
            .test(instructions);
          const excludesOpenThought = /thought[^\\n]*leaves open[^\\n]*not a decision/i
            .test(instructions);
          const excludesFactQuestion = /question[^\\n]*only asks for a fact[^\\n]*not a decision/i
            .test(instructions);
          const omit = [definesDecision && excludesOpenThought, definesDecision && excludesFactQuestion];
          const decisions = packet.sources.flatMap(({ link }) => {
            const index = sources.findIndex((source) => source.link === link);
            assert(index >= 0);
            return omit[index] ? [] : [{
              decision: possibleDecisions[index], links: [link], timesSaid: 1,
              coverage: 'none', line: null,
            }];
          });
          return JSON.stringify({ decisions, omitted: [] });
        }
        assert.equal(packet.phase, 'check');
        return JSON.stringify(packet.report.decisions.map(({ decision, links: [source] }) => {
          const cited = packet.sources.find(({ link }) => link === source);
          assert(packet.citedContext.some(({ link, record }) => link === source && record === cited.text));
          return { artifact, block: decision === possibleDecisions[2] ? block : null, source, text: decision };
        }));
      });
      return {
        stdout: new ReadableStream({ async start(controller) {
          controller.enqueue(new TextEncoder().encode(await completed));
          controller.close();
        } }),
        stderr: new Response('').body,
        exited: completed.then(() => 0),
      };
    };
    const run = (input) => findAndCheckDailyEdits('fixture/model', input, documents, async (source) => ({
      record: source.text, earlier: [], later: [],
    }));

    const nonDecisions = sources.slice(0, 2);
    assert.deepEqual(await run(nonDecisions), [], 'Open thoughts and fact questions yield no proposals');
    assert.deepEqual(calls.splice(0), [{ phase: 'find', links: nonDecisions.map(({ link }) => link) }]);

    const decision = sources[2];
    assert.deepEqual(await run(sources), [
      { artifact, block, source: decision.link, text: decision.text },
    ]);
    assert.deepEqual(calls, [
      { phase: 'find', links: sources.map(({ link }) => link) },
      { phase: 'check', links: [decision.link] },
    ]);
  `));

test("daily learning retries the same sources after a failed check", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const text = "Require a verified backup before switching traffic.";
    await fixture.update({
      events: [{ id: 12, at: "2026-12-29T23:00:00.000000Z", text }],
      modelFault: "check refusal",
    });
    await fixture.run();
    const failed = await fixture.read();
    expect(failed.modelPhases).toEqual(["find", "check"]);
    expect(failed.modelInputs).toEqual([[text]]);
    expect(failed.posts).toEqual([]);
    expect(failed.asks).toEqual([]);
    expect(failed.edits).toEqual([]);
    expect((await fixture.rows()).filter(({ type }) => type === "learning_day")).toEqual([]);

    await fixture.update({ modelFault: undefined });
    const retry = await fixture.run(undefined, "retry-session");
    expect(retry.exitCode, retry.stderr).toBe(0);
    const recovered = await fixture.read();
    expect(recovered.modelPhases).toEqual(["find", "check", "find", "check"]);
    expect(recovered.modelInputs).toEqual([[text], [text]]);
    expect(failed.modelLinks).toHaveLength(1);
    expect(recovered.modelLinks?.slice(0, 1)).toEqual(failed.modelLinks);
    expect(recovered.modelLinks?.slice(1)).toEqual(failed.modelLinks);
    expect(recovered.asks).toHaveLength(1);
    expect(recovered.edits).toEqual([]);
    expect((await fixture.rows()).filter(({ type }) => type === "learning_day")).toHaveLength(1);
  });
});
