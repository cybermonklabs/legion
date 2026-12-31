import { expect, test } from "bun:test";

const moduleUrl = new URL(
  "../../../skills/owner-proxy/scripts/lib/learning-daily-find-check.ts",
  import.meta.url
);

async function exerciseDailyCheck(verify: string) {
  const program = `
    import assert from 'node:assert/strict';
    import { findAndCheckDailyEdits } from ${JSON.stringify(moduleUrl.href)};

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
    let failure = '';
    Bun.spawn = ({ cmd, stdin }) => {
      assert.equal(cmd[0], 'omp');
      for (const flag of ['--no-tools', '--no-session', '--no-extensions', '--no-skills', '--no-context-files']) {
        assert(cmd.includes(flag), flag);
      }
      assert.equal(cmd[cmd.indexOf('--model') + 1], 'fixture/model');
      const completed = stdin.text().then((input) => {
        const packet = JSON.parse(input.split('\\n').at(-1));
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
        return JSON.stringify(proposals);
      });
      return {
        stdout: new ReadableStream({ async start(controller) {
          try {
            controller.enqueue(new TextEncoder().encode(await completed));
            controller.close();
          } catch (error) { controller.error(error); }
        } }),
        stderr: new Response('').body,
        exited: completed.then(() => failure === 'check' && calls.at(-1) === 'check' ? 7 : 0, () => 1),
      };
    };
    const run = () => findAndCheckDailyEdits('fixture/model', sources, documents, async (cited, subject) => {
      calls.push('load');
      assert.deepEqual(cited, source);
      if (subject === decision.decision) return native;
      assert.equal(subject, otherDecision.decision);
      if (failure === 'source') throw new Error('cited record unavailable');
      return workerContext;
    });
    ${verify}
  `;
  const child = Bun.spawn([process.execPath, "-e", program], { stdout: "pipe", stderr: "pipe" });
  const [status, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  expect(status, stdout + stderr).toBe(0);
}

test("daily check starts a second model process with validated native citations", () =>
  exerciseDailyCheck(`
    assert.deepEqual(await run(), [good]);
    assert.deepEqual(calls.splice(0), ['find', 'load', 'load', 'check']);
    failure = 'source';
    await assert.rejects(run, /cited record unavailable/);
    assert.deepEqual(calls.splice(0), ['find', 'load', 'load']);
    failure = 'fields';
    await assert.rejects(run, /repeated .*field/i);
    assert.deepEqual(calls.splice(0), ['find', 'load', 'load', 'check']);
    failure = 'check';
    await assert.rejects(run, /daily learning check/i);
    assert.deepEqual(calls, ['find', 'load', 'load', 'check']);
  `));

test("daily check rejects malformed JSON from the second verifier", () =>
  exerciseDailyCheck(`
    failure = 'malformed';
    await assert.rejects(run, { message: 'The daily learning check returned invalid JSON' });
    assert.deepEqual(calls, ['find', 'load', 'load', 'check']);
  `));
