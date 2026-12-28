import { strict as assert } from 'node:assert';
import { mkdir, open, readFile, writeFile } from 'node:fs/promises';
import type { Browser, BrowserType } from '@playwright/test';
import { createRequire } from 'node:module';
import { join } from 'node:path';
import { AGENT_STREAM_LIMITS } from '@legion/contracts';
import { ConversationPage } from './lib/live-conversation-browser';
import { blocks, fields, idle, Journal, rpc, text, textContent, waitFor, type Rig, type TranscriptRow } from './lib/live-conversation-runtime';

const require = createRequire(new URL('../../packages/dispatch/package.json', import.meta.url));
const { chromium } = require('@playwright/test') as { chromium: BrowserType };
const [arm, revision] = process.argv.slice(2);
assert(arm === 'baseline' || arm === 'treatment');
assert.match(revision, /^[0-9a-f]{40}$/);
const output = '/work/reminder-proof';
const run = await Bun.spawn(['mktemp', '-d', '/work/tmp/reminder-stack.XXXXXXXX'], { stdout: 'pipe' });
const scratch = (await new Response(run.stdout).text()).trim();
assert.equal(await run.exited, 0);
assert.match(scratch, /^\/work\/tmp\/reminder-stack\.[A-Za-z0-9]+$/);
const stackDir = join(scratch, 'fixture');
await mkdir(output, { recursive: true });
await writeFile(join(scratch, 'fixture-key'), 'fixture-key-for-loopback-only\n', { mode: 0o600 });
const evidence: Record<string, unknown> = { arm, revision, scratch, cases: [], modelCalls: [], jobs: [] };
const cases = evidence.cases as unknown[];
const modelCalls = evidence.modelCalls as unknown[];
const jobs = evidence.jobs as unknown[];
const outcome = (what: string, verdict: string, detail: unknown) => {
  cases.push({ what, verdict, detail });
  console.log(`${verdict} ${what} ${typeof detail === 'string' ? detail : ''}`);
};
const assertLogged = async (what: string, proof: () => Promise<unknown>) => {
  try { outcome(what, 'RAN', await proof()); }
  catch (error) { outcome(what, 'RAN / FAIL', String(error)); }
};
const signal = AbortSignal.timeout(720_000);
const missingMiddle = 'MIDDLE-MISSING-REMINDER57-FULL';
const commands = Object.fromEntries(['success', 'failure', 'missing'].map((kind) => [kind, {
  prompt: `RUN ONLY REMINDER57 ${kind.toUpperCase()}`,
  fifo: `release-${kind}`,
  token: `COMMAND-ONLY-${kind.toUpperCase()}-${kind === 'missing'
    ? `${'q'.repeat(175)}${missingMiddle}${'q'.repeat(108)}`
    : 'q'.repeat(kind === 'failure' ? 156 : 294)}-TAIL`,
  lines: Array.from({length: 7}, (_, i) => `RESULT-${kind.toUpperCase()}-${i + 1}`),
  exit: kind === 'failure' ? 23 : 0,
}]));
function command(spec: typeof commands[string]) {
  return `read -r _ < ./${spec.fifo}; : '${spec.token}'; printf '%s\\n' ${spec.lines.join(' ')}; exit ${spec.exit}`;
}
let requestNo = 0;
const model = Bun.serve({ hostname: '127.0.0.1', port: 0, async fetch(request) {
  if (request.method !== 'POST' || new URL(request.url).pathname !== '/v1/messages') return new Response('fixture path', {status: 404});
  const body = fields(await request.json());
  const last = blocks(body.messages).at(-1);
  const input = textContent(last?.content);
  const spec = Object.values(commands).find((item) => input.trim() === item.prompt);
  const id = `msg_reminder57_${++requestNo}`;
  const tool = spec ? { type: 'tool_use', id: `toolu_reminder57_${spec.fifo}`, name: 'bash', input: {} } : null;
  const reply = 'REMINDER57 fixture reply.';
  const args = spec ? {command: command(spec), async: true} : null;
  modelCalls.push({id, tool: tool?.name ?? null, args});
  if (tool && !blocks(body.tools).some((item) => item.name === 'bash')) return new Response('Oh My Pi offered no native bash tool', {status: 400});
  const usage = {input_tokens: 10, output_tokens: 8};
  if (body.stream !== true) return Response.json({id, type: 'message', role: 'assistant', model: body.model, content: [{type:'text', text:reply}], stop_reason:'end_turn', usage});
  const events = [
    {type:'message_start', message:{id, type:'message', role:'assistant', model:body.model, content:[], stop_reason:null, stop_sequence:null, usage}},
    {type:'content_block_start', index:0, content_block: tool ?? {type:'text', text:''}},
    {type:'content_block_delta', index:0, delta: tool ? {type:'input_json_delta', partial_json:JSON.stringify(args)} : {type:'text_delta', text:reply}},
    {type:'content_block_stop', index:0},
    {type:'message_delta', delta:{stop_reason:tool ? 'tool_use' : 'end_turn', stop_sequence:null}, usage},
    {type:'message_stop'},
  ];
  return new Response(events.map((item) => `event: ${item.type}\ndata: ${JSON.stringify(item)}\n\n`).join(''), {headers:{'content-type':'text/event-stream'}});
}});
const stackLog = await open(join(output, 'stack.log'), 'w');
const stack = Bun.spawn(['bash', 'scripts/e2e/envoy-session-delivery.sh', '--serve', '--conversation-fixtures'], {
  env: { ...process.env, ANTHROPIC_BASE_URL: `http://127.0.0.1:${model.port}`, SESSION_DELIVERY_OMP: process.env.LEGION_TEST_OMP!, SESSION_DELIVERY_MODEL_KEY_FILE: join(scratch, 'fixture-key'), SESSION_DELIVERY_EVIDENCE_DIR: stackDir },
  stdout: stackLog.fd, stderr: stackLog.fd,
});
await stackLog.close();
const eventId = (row: TranscriptRow) => `e:omp:${text(row.id)}`;
const jobParts = (row: TranscriptRow) => blocks(fields(row.details).jobs);
const sender = 'Oh My Pi background result:';
const scope = (view: ConversationPage, row: TranscriptRow) => view.page.getByTestId('agent-thread').locator(`[data-message-id=${JSON.stringify(eventId(row))}]`);
const frameFor = (view: ConversationPage, row: TranscriptRow, mode: string) => view.frames.find((item) => item.mode === mode && item.frame.kind === 'message' && fields(item.frame.message).id === eventId(row));
const toolIds = new Map<string, string>();
type OriginMode = 'frame' | 'replay' | 'page';
type ToolOrigin = {mode: OriginMode; messageId: string; toolCallId: string; command: string};
type OriginFrame = {mode: OriginMode; frame: Record<string, unknown>};
type ParsedHistory = {before: string; status: number; payload?: unknown; error?: string};
type HistoryWindow = Window & {reminder57ParsedHistory?: ParsedHistory[]};

function toolOrigin(frames: readonly OriginFrame[], toolId: string, commandText: string): ToolOrigin | undefined {
  for (const {mode, frame} of frames) {
    if (frame.kind !== 'message') continue;
    const message = fields(frame.message);
    const part = blocks(message.parts).find((part) => part.type === 'tool-call' && part.toolCallId === toolId && part.toolName === 'bash');
    if (!part) continue;
    const args = fields(JSON.parse(text(part.argsText)));
    if (args.command === commandText) return {mode, messageId:text(message.id), toolCallId:toolId, command:commandText};
  }
}
const contexts = [
  {name:'desktop-light', width:1440, height:900, isMobile:false, colorScheme:'light' as const},
  {name:'desktop-dark', width:1440, height:900, isMobile:false, colorScheme:'dark' as const},
  {name:'phone-light', width:390, height:844, isMobile:true, colorScheme:'light' as const},
  {name:'phone-dark', width:390, height:844, isMobile:true, colorScheme:'dark' as const},
];
type Leg = {view: ConversationPage; historyRequests: string[]} & typeof contexts[number];
type BrowserCase = {group: 'matrix' | 'missing-origin'; leg: Leg};
const browserCases: BrowserCase[] = [];

type SummaryToken = {
  word: string;
  left: number;
  right: number;
  top: number;
  bottom: number;
  color: string;
  fontSize: number;
  fontFamily: string;
  fontWeight: string;
  fits: boolean;
};

type SummaryObservation = {
  tokens: SummaryToken[];
  sameLine: boolean;
  colors: Record<string, string>;
  icons: {color:string; shapes:number; painted:boolean}[];
  statusToken?: SummaryToken;
  idToken?: SummaryToken;
  toolToken?: SummaryToken;
  durationToken?: SummaryToken;
};

async function inspectSummary(
  leg: Leg,
  id: string,
  status: string,
  jobId: string,
  seconds: string | undefined,
): Promise<SummaryObservation> {
  const slot = leg.view.page.getByTestId('agent-thread')
    .locator(`[data-message-id=${JSON.stringify(id)}]`)
    .getByTestId('agent-background-job-summary');
  await slot.waitFor({state:'visible'});
  assert.equal(await slot.count(), 1, 'expected one visible job summary');
  return slot.evaluate((el, {status, jobId, seconds}) => {
    const slotBox = el.getBoundingClientRect();
    const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
    const tokens: SummaryToken[] = [];
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const parent = node.parentElement;
      if (!parent) continue;
      const style = getComputedStyle(parent);
      if (style.visibility !== 'visible') continue;
      for (const match of (node.textContent ?? '').matchAll(/\S+/gu)) {
        const range = document.createRange();
        range.setStart(node, match.index);
        range.setEnd(node, match.index + match[0].length);
        for (const box of range.getClientRects()) {
          if (box.width <= 0 || box.height <= 0) continue;
          let fits = box.left >= slotBox.left - 1 && box.right <= slotBox.right + 1 &&
            box.left >= 0 && box.right <= innerWidth && box.top >= slotBox.top - 1 &&
            box.bottom <= slotBox.bottom + 1;
          for (let ancestor: HTMLElement | null = parent; ancestor; ancestor = ancestor.parentElement) {
            const css = getComputedStyle(ancestor);
            const clip = ancestor.getBoundingClientRect();
            if (css.clip !== 'auto' || css.clipPath !== 'none' || css.textOverflow === 'ellipsis' ||
              (css.webkitLineClamp !== 'none' && css.webkitLineClamp !== '')) fits = false;
            if (ancestor.clientWidth > 0 && css.overflowX !== 'visible') {
              const left = clip.left + ancestor.clientLeft;
              if (box.left < left - 1 || box.right > left + ancestor.clientWidth + 1) fits = false;
            }
          }
          tokens.push({word:match[0],left:box.left,right:box.right,top:box.top,bottom:box.bottom,
            color:style.color,fontSize:parseFloat(style.fontSize),fontFamily:style.fontFamily,
            fontWeight:style.fontWeight,fits});
        }
      }
    }
    // Text with different weights can share a line despite different bounding-box coordinates.
    const sameLine = tokens.length > 0 &&
      Math.max(...tokens.map((token) => token.top)) < Math.min(...tokens.map((token) => token.bottom));
    const probes = document.createElement('div');
    probes.style.cssText = 'position:absolute;visibility:hidden;pointer-events:none';
    const expectedColors = Object.fromEntries([
      ['completed','text-success'], ['failed','text-danger'], ['cancelled','text-ink-secondary'],
      ['id','text-link'],
    ].map(([key, className]) => {
      const probe = document.createElement('span');
      probe.className = className;
      probes.append(probe);
      return [key, probe];
    }));
    el.append(probes);
    const colors = Object.fromEntries(Object.entries(expectedColors).map(([key, probe]) => [key, getComputedStyle(probe).color]));
    probes.remove();
    const icons = Array.from(el.querySelectorAll('svg')).map((icon) => {
      const box = icon.getBoundingClientRect();
      return {
        color:getComputedStyle(icon).color,
        shapes:icon.querySelectorAll('path,polyline,line,use').length,
        painted:getComputedStyle(icon).visibility === 'visible' && box.width > 0 && box.height > 0 &&
          box.left >= slotBox.left - 1 && box.right <= slotBox.right + 1,
      };
    });
    return {
      tokens, sameLine, colors, icons,
      statusToken:tokens.find((token) => token.word.toLowerCase() === status),
      idToken:tokens.find((token) => token.word === jobId),
      toolToken:tokens.find((token) => token.word === 'bash' || token.word === '[bash]'),
      durationToken:tokens.find((token) => token.word === seconds || token.word === `(${seconds})`),
    };
  }, {status, jobId, seconds});
}

function assertSummary(
  observation: SummaryObservation,
  title: string,
  status: string,
  jobId: string,
  seconds: string | undefined,
  phone: boolean,
) {
  const {tokens, sameLine, colors, statusToken, idToken, toolToken, durationToken} = observation;
  assert(tokens.length > 0, `UNKNOWN: ${title} summary enumerated no painted text`);
  const placed = [...tokens].sort((a,b) => a.left - b.left);
  const bareTool = placed.findIndex((token) => token.word === 'bash');
  if (bareTool >= 0) {
    const open = placed[bareTool - 1];
    const tool = placed[bareTool];
    const close = placed[bareTool + 1];
    assert(open?.word === '[' && close?.word === ']' &&
      Math.abs(open.right - tool.left) <= 1 && Math.abs(tool.right - close.left) <= 1,
      `${title} brackets are not adjacent to the tool name`);
  }
  const jobWords = placed.map((token) => token.word).filter((word) => !['✓','✔','×'].includes(word)).join(' ')
    .replace(/\[\s+/gu, '[').replace(/\s+\]/gu, ']').replace(/\(\s+/gu, '(').replace(/\s+\)/gu, ')');
  const statusText = phone ? `${status[0].toUpperCase()}${status.slice(1)}` : `Background job ${status}`;
  const facts = `${statusText} [bash] ${jobId}${seconds ? phone ? ` ${seconds}` : ` (${seconds})` : ''}`;
  assert(sameLine, `${title} job facts and Oh My Pi provenance are on different lines`);
  assert.equal(jobWords, phone ? `Oh My Pi ${facts}` : `${facts} Oh My Pi`,
    `${title} unexpected visible summary`);
  assert(tokens.every((token) => token.fits && token.fontSize >= 12),
    `${title} summary text is clipped or below the prior 12 px type`);
  assert(statusToken && idToken && toolToken && (!seconds || durationToken), `${title} missing job fact`);
  assert.equal(statusToken.color, colors[status], `${title} status did not use the existing theme color`);
  assert.notEqual(colors.completed, colors.failed, `${title} success and failure colors are indistinguishable`);
  if (phone) {
    assert.equal(idToken.color, colors.id, `${title} job ID did not use the existing link color`);
    assert.equal(toolToken.color, colors.cancelled, `${title} tool did not use the secondary color`);
    if (durationToken) assert.equal(durationToken.color, colors.cancelled, `${title} duration did not use the secondary color`);
    assert.notEqual(idToken.color, toolToken.color, `${title} job ID is not distinct from the tool`);
    if (status === 'completed') assert(tokens.some((token) => token.word === '✓' && token.color === colors.completed), `${title} missing the green success check`);
    if (status === 'failed') assert(tokens.some((token) => token.word === '×' && token.color === colors.failed), `${title} missing the red failure mark`);
    if (status === 'cancelled') assert(!tokens.some((token) => /^[✓✔×]$/u.test(token.word)), `${title} cancellation used another outcome's mark`);
  }
}

async function observe(leg: Leg, journalRow: TranscriptRow, mode: OriginMode, kind: string, spec?: typeof commands[string], observed?: {origin?: ToolOrigin; pageFrames?: OriginFrame[]}) {
  const {view, name, isMobile, colorScheme, width} = leg;
  const row = scope(view, journalRow);
  const title = `${name}-${mode}-${kind}`;
  const wire = observed?.pageFrames
    ? observed.pageFrames.find(({frame}) => frame.kind === 'message' && fields(frame.message).id === eventId(journalRow))
    : await waitFor(`wire ${title}`, async () => frameFor(view, journalRow, mode), 18_000, signal);
  assert(wire, `UNKNOWN: the real earlier page did not contain ${title}`);
  await row.waitFor({state:'visible', timeout:15_000});
  assert.equal(await row.count(), 1, `${title} DOM identity count`);
  assert.equal(await row.getAttribute('data-testid'), 'agent-message-event');
  const source = row.getByTestId('agent-event-source');
  assert.equal((await source.textContent())?.trim(), sender);
  const sourceGeometry = await source.evaluate((el) => {
    const {width, height} = el.getBoundingClientRect();
    const styled = getComputedStyle(el);
    return {width,height,overflow:styled.overflow,position:styled.position};
  });
  if (arm === 'treatment') {
    assert(sourceGeometry.width <= 1 && sourceGeometry.height <= 1 && sourceGeometry.overflow === 'hidden' && sourceGeometry.position === 'absolute', `${title} full sender heading is painted`);
  }
  const sent = fields(wire.frame.message);
  const wireParts = blocks(sent.parts ?? sent.content);
  assert.equal(wireParts[0]?.text, sender, `${title} browser-received producer identity`);
  const body = textContent(journalRow.content);
  assert.equal(textContent(wireParts.slice(1)), body, `${title} browser-received notice differs from the journal`);
  const spokenAndVisible = await row.innerText();
  const collapsed = arm === 'treatment' ? spokenAndVisible.replace(sender, '') : spokenAndVisible;
  const geometry = await row.evaluate((el) => {
    const box = el.getBoundingClientRect();
    return { height:box.height, width:box.width, left:box.left, right:box.right, viewport:innerWidth, scrollWidth:document.documentElement.scrollWidth, dark:matchMedia('(prefers-color-scheme: dark)').matches, background:getComputedStyle(el).backgroundColor, color:getComputedStyle(el).color };
  });
  const toggle = row.getByTestId('agent-event-toggle').or(row.locator('summary')).first();
  const origin = observed?.origin ?? (spec
    ? toolOrigin(observed?.pageFrames ?? view.frames, toolIds.get(text(journalRow.id))!, command(spec))
    : undefined);
  const measured = { title, id:eventId(journalRow), sender, sourceGeometry, geometry, collapsed, wire:wire.frame, body, origin };
  await writeFile(join(output, `${title}.json`), JSON.stringify(measured, null, 2));
  await row.screenshot({ path:join(output, `${title}-collapsed.png`), timeout:10_000 });
  assert.equal(geometry.dark, colorScheme === 'dark');
  assert.equal(geometry.viewport, width);
  const native = jobParts(journalRow)[0];
  if (native) {
    const status = text(native.status);
    const jobId = text(native.jobId);
    const violations = [
      ...(/(?:<|&lt;)system-notice>/u.test(collapsed) ? ['raw wrapper visible'] : []),
      ...(spec && (collapsed.includes(spec.token.slice(0, 28)) || spec.lines.some((line) => collapsed.includes(line))) ? ['command or output visible'] : []),
      ...(geometry.height > 88 ? [`height ${geometry.height}px exceeds 88px`] : []),
      ...(!collapsed.toLowerCase().includes(status) ? ['missing compact status'] : []),
      ...(!collapsed.includes(String(native.jobId)) || !/\bbash\b/iu.test(collapsed) ? ['missing exact job ID or tool'] : []),
    ];
    if (arm === 'baseline') {
      assert(violations.includes('raw wrapper visible') && violations.some((item) => item.startsWith('height ')), `wrong baseline failure ${JSON.stringify(violations)}`);
      outcome(`${title} compact assertion`, 'RAN / CONTROL CAUGHT', violations.join(', '));
    } else {
      assert.deepEqual(violations, []);
      assert(geometry.left >= 0 && geometry.right <= width + 1 && geometry.scrollWidth <= width + 1, `${title} horizontal overflow`);
      assert(!collapsed.includes(sender), `${title} displayed the repeated full sender heading`);
      assert.deepEqual(blocks(sent.backgroundJobs), [{
        jobId, status, toolName: native.type,
        ...(typeof native.durationMs === 'number' && {durationMs:native.durationMs}),
      }], `${title} unexpected typed job facts or redundant command field`);
      assert.equal((await row.getByTestId('agent-event-body').isVisible()), false, `${title} raw details visible before disclosure`);
      const seconds = typeof native.durationMs === 'number' ? `${(native.durationMs / 1000).toFixed(1)}s` : undefined;
      if (spec) assert(seconds, `${title} missing native duration`);
      const fullStatus = `Background job ${status}`;
      const desktopName = `${fullStatus} [bash] ${jobId}${seconds ? ` (${seconds})` : ''} ${sender}`;
      const shortStatus = `${status[0].toUpperCase()}${status.slice(1)}`;
      const phonePrefix = `Oh My Pi ${shortStatus} [bash] ${jobId}${seconds ? ` ${seconds}` : ''}`;
      const name = isMobile ? `${phonePrefix} ${fullStatus} ${sender}` : desktopName;
      const accessibilitySnapshot = await toggle.ariaSnapshot();
      const summary = await inspectSummary(leg, eventId(journalRow), status, jobId, seconds);
      Object.assign(measured, {summary, accessibilitySnapshot, accessible:name, phonePrefix:isMobile ? phonePrefix : undefined, desktopName});
      await writeFile(join(output, `${title}.json`), JSON.stringify(measured, null, 2));
      assert.equal(await toggle.and(row.getByRole('button', {name, exact:true})).count(), 1,
        `${title} disclosure name expected ${JSON.stringify(name)}; browser reported ${accessibilitySnapshot}`);
      assertSummary(summary, title, status, jobId, seconds, isMobile);
      if (spec && command(spec).length > 400) {
        assert(!JSON.stringify(wire.frame).includes(JSON.stringify(command(spec)).slice(1,-1)), `${title} result frame contains the originating full command`);
      }
    }
  } else if (arm === 'treatment') {
    assert(!/(?:^|[\s(])\d+(?:\.\d+)?\s*(?:s|ms)\b/iu.test(collapsed), `${title} invented duration`);
    assert(!/(?:<|&lt;)system-notice>|bg_958|HISTORY-REMINDER57|has completed|Wall time/iu.test(collapsed), `${title} inferred historical metadata or exposed raw text`);
    assert(geometry.height <= 88, `${title} historical row is not compact`);
  }
  if (!(await toggle.isVisible())) {
    assert(!spec && collapsed.includes(body), `${title} no disclosure and raw body unavailable`);
    return measured;
  }
  const historyBeforeDisclosure = leg.historyRequests.length;
  if (isMobile) await toggle.tap();
  else {
    await toggle.focus();
    await view.page.keyboard.press(colorScheme === 'light' ? 'Enter' : 'Space');
  }
  if (arm === 'treatment') {
    assert.equal(await toggle.getAttribute('aria-expanded'), 'true');
    assert.equal(await row.getByTestId('agent-event-body').isVisible(), true);
  }
  const opened = await waitFor(`${title} opened full raw body`, async () => {
    const raw = await row.getByTestId('agent-event-body').textContent({timeout:2000}).catch(() => null);
    const visible = await row.innerText();
    return raw === body && visible.includes(body) ? {raw, visible} : undefined;
  }, 6_000, signal);
  const disclosureId = await toggle.getAttribute('aria-controls');
  assert(disclosureId, `${title} disclosure has no controlled region`);
  const details = row.locator(`[id=${JSON.stringify(disclosureId)}]`);
  assert.equal(await details.getByTestId('agent-event-body').count(), 1, `${title} the disclosed region lost its notice`);
  const disclosureText = await details.textContent();
  const commandsShown = await row.locator('pre').allTextContents();
  Object.assign(measured, {disclosureText, commandsShown});
  await row.screenshot({path:join(output, `${title}-expanded.png`), timeout:10_000});
  await writeFile(join(output, `${title}.json`), JSON.stringify({...measured, opened}, null, 2));
  assert(/(?:<|&lt;)system-notice>/u.test(opened.visible), `${title} raw details are not visible after input`);
  assert.equal(disclosureText, body, `${title} disclosure content differs from the exact stored notice`);
  if (spec) {
    assert(spec.lines.every((line) => opened.visible.includes(line)), `${title} expansion lost an output line`);
    if (spec.exit === 23) assert.match(opened.visible, /Command exited with code 23/u);
    if (arm === 'treatment' && isMobile && spec.exit === 23) {
      const diagnostic = 'Command exited with code 23';
      const bodyElement = row.getByTestId('agent-event-body');
      const position = await bodyElement.evaluate(async (el, phrase) => {
        const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
        for (let node = walker.nextNode(); node; node = walker.nextNode()) {
          const start = node.textContent?.indexOf(phrase) ?? -1;
          if (start < 0) continue;
          const range = document.createRange();
          range.setStart(node, start);
          range.setEnd(node, start + phrase.length);
          const viewport = el.closest('[data-testid="agent-thread"]');
          if (!(viewport instanceof HTMLElement)) return null;
          const startingBox = range.getBoundingClientRect();
          const viewBox = viewport.getBoundingClientRect();
          viewport.scrollBy({top:startingBox.top - viewBox.top - viewBox.height / 2, behavior:'instant'});
          const nextPaint = Promise.withResolvers<void>();
          requestAnimationFrame(() => nextPaint.resolve());
          await nextPaint.promise;
          const final = range.getBoundingClientRect();
          const hit = document.elementFromPoint(final.left + final.width / 2, final.top + final.height / 2);
          return {insideViewport:final.top >= viewBox.top && final.bottom <= viewBox.bottom && final.bottom <= innerHeight, unobscured:hit !== null && el.contains(hit)};
        }
        return null;
      }, diagnostic);
      assert.deepEqual(position, {insideViewport:true,unobscured:true}, `${title} failure diagnostic could not be read on the phone`);
      await view.page.screenshot({path:join(output, `${title}-diagnostic.png`), timeout:10000});
    }
    const nativeCommand = command(spec);
    if (nativeCommand.length <= 400) {
      assert(opened.visible.includes(nativeCommand), `${title} expansion lost exact stored command`);
    } else {
      assert(!opened.visible.includes(nativeCommand), `${title} displayed unlinked Bash input`);
      assert(!commandsShown.includes(nativeCommand), `${title} appended a code block containing unlinked Bash input`);
      if (arm === 'baseline') {
        outcome(`${title} clipped notice`, 'RAN / CONTROL CAUGHT', 'native raw notice shortens this command and the old row shows the stored notice');
      } else {
        const callId = toolIds.get(text(journalRow.id));
        assert(callId, `${title} no native journal tool call was matched`);
        assert(!view.frames.some(({frame}) => frame.kind === 'tool-result' &&
          fields(frame.result).toolCallId === callId && Object.hasOwn(fields(frame.result), 'backgroundJobId')),
          `${title} ordinary Bash result carried an unlinked job ID`);
        if (kind === 'missing') {
          assert.equal(origin, undefined, `${title} opening the result reached the originating call`);
          assert(!view.frames.some(({frame}) => blocks(fields(frame.message).parts).some((part) => part.toolCallId === callId)),
            `${title} replay contains the originating tool-call ID`);
          assert(view.frames.every(({frame}) => !JSON.stringify(frame).includes(missingMiddle)),
            `${title} a captured frame disclosed the clipped middle token during expansion`);
        } else {
          assert(origin, `${title} the reader did not receive the exact regular Bash tool-call frame`);
          assert.equal(origin.mode, kind === 'paged-origin' ? 'page' : mode, `${title} originating Bash call arrived through a different path`);
          const thread = view.page.getByTestId('agent-thread');
          const positions = await thread.locator('[data-message-id]').evaluateAll((nodes, ids) => nodes
            .map((node) => node.getAttribute('data-message-id')).filter((id) => id !== null && ids.includes(id)), [text(origin.messageId), eventId(journalRow)]);
          assert.deepEqual(positions, [text(origin.messageId), eventId(journalRow)], `${title} regular Bash call and result are out of order or absent`);
        }
        if (kind === 'missing' || kind === 'paged-origin') {
          assert(!opened.visible.includes(missingMiddle), `${title} displayed a clipped command fragment`);
        }
      }
    }
  }
  if (arm === 'treatment') {
    const loadedIds = await row.evaluate((node) => {
      let copies = 0;
      const id = node.getAttribute('data-message-id');
      const root = node.closest('[data-testid=\"agent-thread\"]');
      if (!root || !id) throw Error('UNKNOWN: no visible event list or event ID');
      const check = () => { copies = Math.max(copies, root.querySelectorAll(`[data-message-id=\"${CSS.escape(id)}\"]`).length); };
      const observer = new MutationObserver(check);
      observer.observe(root, {childList:true, subtree:true});
      check();
      const host = window as typeof window & { reminderRapidCount?: () => number };
      host.reminderRapidCount = () => { observer.disconnect(); return copies; };
      return copies;
    });
    assert.equal(loadedIds, 1);
    const started = performance.now();
    if (isMobile) await toggle.tap(); else await toggle.click();
    assert.equal(await toggle.getAttribute('aria-expanded'), 'false');
    if (isMobile) await toggle.tap(); else await toggle.click();
    assert.equal(await toggle.getAttribute('aria-expanded'), 'true');
    const elapsedMs = performance.now() - started;
    const peakCopies = await row.evaluate(() => (window as typeof window & { reminderRapidCount?: () => number }).reminderRapidCount?.());
    assert.equal(peakCopies, 1, `${title} duplicate observed during rapid activation`);
    assert.equal(await row.getByTestId('agent-event-body').count(), 1, `${title} duplicate details after rapid activations`);
    const historyRequests = leg.historyRequests.slice(historyBeforeDisclosure);
    if (spec && command(spec).length > 400) {
      assert.deepEqual(historyRequests, [], `${title} disclosure requested earlier turns`);
    }
    return {id:eventId(journalRow), height:geometry.height, input:isMobile ? 'touch tap' : colorScheme === 'light' ? 'Enter' : 'Space', repeatedActivations:2, elapsedMs, peakCopies, historyRequests};
  }
  return {id:eventId(journalRow), height:geometry.height, input:isMobile ? 'touch tap' : colorScheme === 'light' ? 'Enter' : 'Space'};
}

let browser: Browser | undefined;
let rig: Rig | undefined;
let fatal: unknown;
try {
  const manifest = join(stackDir, 'conversation.json');
  rig = await waitFor('served isolated Dispatch manifest', async () => {
    if (stack.exitCode !== null) throw new Error(`fixture died with ${stack.exitCode}; see stack.log`);
    return await Bun.file(manifest).exists() ? await Bun.file(manifest).json() : undefined;
  }, 360_000, signal) as Rig;
  assert.equal(new URL(rig.url).hostname, '127.0.0.1');
  assert.equal(rig.person, 'live-delivery');
  evidence.fixture = {session:rig.pi.id, url:rig.url, person:rig.person};
  console.log(`Session ${rig.pi.id} via ${rig.url} as ${rig.person}`);
  const journal = new Journal(rig.pi.transcript);
  const seen = (what: string, match: (row: TranscriptRow) => boolean, ms=27000) => waitFor(what, async () => (await journal.read()).find(match), ms, signal);
  browser = await chromium.launch({ args:['--no-sandbox'] });
  async function openLeg(config: typeof contexts[number], group: BrowserCase['group']): Promise<Leg> {
    const context = await browser!.newContext({viewport:{width:config.width,height:config.height}, isMobile:config.isMobile, hasTouch:config.isMobile, colorScheme:config.colorScheme, extraHTTPHeaders:{'X-Dispatch-User':rig!.person}});
    const page = await context.newPage();
    page.setDefaultTimeout(12000);
    const view = new ConversationPage(page, rig!.url, signal);
    const historyRequests: string[] = [];
    const historyPath = `/api/v1/agents/${encodeURIComponent(rig!.pi.id)}/stream/history`;
    page.on('request', (request) => {
      const url = new URL(request.url());
      if (url.pathname === historyPath && url.searchParams.get('before') !== 'probe') historyRequests.push(url.pathname);
    });
    await page.addInitScript((path) => {
      const history: ParsedHistory[] = [];
      (window as HistoryWindow).reminder57ParsedHistory = history;
      const fetchFromBrowser = window.fetch;
      window.fetch = function (input, options) {
        const actual = fetchFromBrowser.call(this, input, options);
        const address = new URL(input instanceof Request ? input.url : String(input), window.location.href);
        const before = address.searchParams.get('before');
        if (address.origin === window.location.origin && address.pathname === path && before && before !== 'probe') {
          void actual.then(async (response) => {
            try {
              const payload: unknown = await response.clone().json();
              history.push({before, status:response.status, payload});
            } catch (error) {
              history.push({before, status:response.status, error:String(error)});
            }
          }, (error: unknown) => history.push({before, status:0, error:String(error)}));
        }
        return actual;
      };
    }, historyPath);
    const leg = {...config, view, historyRequests};
    browserCases.push({group, leg});
    await view.open(rig!.pi.id);
    return leg;
  }
  async function readHistoryPage(leg: Leg, attempt: Record<string, unknown>) {
    const captured = () => leg.view.page.evaluate(() => (window as HistoryWindow).reminder57ParsedHistory ?? []);
    const captureFrom = (await captured()).length;
    const helperPagesBefore = leg.view.pages.length;
    try {
      attempt.helperEarlier = await leg.view.loadEarlier();
    } catch (error) {
      attempt.helperError = String(error);
    }
    attempt.helperPages = leg.view.pages.slice(helperPagesBefore);
    assert(attempt.helperEarlier !== undefined || attempt.helperError,
      'UNKNOWN: earlier turns control exposed no enabled page');
    const record = await waitFor('the history HTTP response observed at browser fetch', async () =>
      (await captured())[captureFrom], 15_000, signal);
    const payload = fields(record.payload);
    const frames = blocks(payload.frames);
    attempt.applicationPage = {
      status:record.status, before:record.before, earlier:payload.earlier ?? null,
      error:record.error, frames:frames.length,
      messages:frames.filter((frame) => frame.kind === 'message').map((frame) => {
        const message = fields(frame.message);
        return {id:message.id, role:message.role, callIds:blocks(message.parts)
          .filter((part) => part.type === 'tool-call').map((part) => part.toolCallId)};
      }),
      toolResults:frames.filter((frame) => frame.kind === 'tool-result').map((frame) => {
        const result = fields(frame.result);
        return {seq:frame.seq, toolCallId:result.toolCallId, toolName:result.toolName};
      }),
    };
    assert.equal(record.status, 200, 'explicit history request did not return HTTP 200');
    assert.equal(record.error, undefined, 'the browser fetch observer failed to decode the explicit history response');
    assert(frames.length > 0, 'UNKNOWN: the actual history response enumerated no frames');
    return {
      frames:frames.map((frame): OriginFrame => ({mode:'page',frame})),
      earlier:typeof payload.earlier === 'string',
      stats:{earlier:typeof payload.earlier === 'string', frames:frames.length, status:record.status},
    };
  }
  const legs = await Promise.all(contexts.map((config) => openLeg(config, 'matrix')));
  const nativeRows: Record<string, TranscriptRow> = {};
  async function drive(kind: string, spec: typeof commands[string], beforeRelease?: (toolId: string) => Promise<void>) {
    assert(rig);
    await idle(rig.pi, signal);
    const gatePath = join(rig.pi.home, 'cwd', spec.fifo);
    assert.equal(Bun.spawnSync(['mkfifo',gatePath]).exitCode, 0);
    const gate = await open(gatePath, 'r+');
    try {
      const floor = (await journal.read()).at(-1)?.line ?? 0;
      const prompt = rpc(rig.pi, {type:'prompt', message:spec.prompt}, 'prompt_result', signal);
      void prompt.catch(() => {});
      const call = await seen(`${kind} native Bash call`, (entry) => entry.line > floor && blocks(fields(entry.message).content).some((part) => part.name === 'bash' && fields(part.arguments).command === command(spec) && fields(part.arguments).async === true));
      const toolCall = blocks(fields(call.message).content).find((part) => fields(part.arguments).command === command(spec))!;
      const running = await seen(`${kind} running job receipt`, (entry) => {const msg=fields(entry.message); return entry.line > call.line && msg.toolCallId===toolCall.id && fields(fields(msg.details).async).state === 'running';});
      const job = fields(fields(fields(running.message).details).async);
      assert.equal(job.type, 'bash');
      assert.match(text(job.jobId), /^bg_\d+$/);
      const match = (entry: TranscriptRow) => entry.type === 'custom_message' && entry.customType === 'async-result' && jobParts(entry).some((part) => part.jobId === job.jobId);
      await prompt;
      let populated = await journal.read();
      assert(populated.some((entry) => entry.line === running.line), 'UNKNOWN: journal did not enumerate running receipt');
      assert.equal(populated.filter(match).length, 0, 'native job finished before FIFO release');
      // Native bash reports wall time only after a second. Hold the real command past that boundary.
      if (beforeRelease) await beforeRelease(text(toolCall.id));
      await Bun.sleep(kind === 'failure' ? 2550 : 1200);
      await gate.writeFile('release\n', {signal});
      const completed = await seen(`${kind} genuine custom_message`, (entry) => entry.line > running.line && match(entry));
      const [metadata] = jobParts(completed);
      const body = textContent(completed.content);
      assert.equal(metadata.status, spec.exit === 0 ? 'completed' : 'failed');
      assert.equal(metadata.type, 'bash');
      assert.equal(metadata.label, `${command(spec).slice(0, 117)}...`);
      assert(typeof metadata.durationMs === 'number' && metadata.durationMs > 0, `${kind}: native job recorded no duration`);
      assert(spec.lines.every((line) => body.includes(line)), `${kind}: native journal body lost output`);
      assert.equal(body.includes(command(spec)), command(spec).length <= 400, `${kind}: long command did not hit the native header clipping threshold as expected`);
      if (kind === 'missing') {
        assert(command(spec).includes(missingMiddle) && !body.includes(missingMiddle), 'missing-origin fixture did not lose the planted middle marker');
      }
      if (kind === 'failure') assert.match(body, /(?:exit(?:ed)?(?: with)?(?: code)?|code)\D{0,5}23\b/iu);
      toolIds.set(text(completed.id), text(toolCall.id));
      jobs.push({kind, call, running, completed});
      outcome(`${kind} journal identity and payload`, 'RAN', `${eventId(completed)} ${text(job.jobId)} ${text(metadata.status)}`);
      if (kind !== 'missing') {
        await Promise.all(legs.map((leg) => assertLogged(`${leg.name} live ${kind}`, () => observe(leg, completed, 'frame', kind, spec))));
      }
      await idle(rig.pi, signal);
      populated = await journal.read();
      assert.equal(populated.filter(match).length, 1, 'unexpected duplicate native result');
      return completed;
    } finally { await gate.close(); }
  }
  for (const kind of ['success','failure']) nativeRows[kind] = await drive(kind, commands[kind]);
  assert.notEqual((Number(jobParts(nativeRows.success)[0].durationMs) / 1000).toFixed(1), (Number(jobParts(nativeRows.failure)[0].durationMs) / 1000).toFixed(1), 'duration inputs rounded to the same visible value');
  const chronologicalJobs = Object.values(nativeRows).map(eventId);
  async function order(view: ConversationPage, refs: string[]) {
    return await view.page.getByTestId('agent-thread').locator('[data-message-id]').evaluateAll((nodes, wanted) => nodes.map((node) => node.getAttribute('data-message-id')).filter((id) => id && wanted.includes(id)), refs);
  }
  await Promise.all(legs.map((leg) => assertLogged(`${leg.name} live journal order`, async () => {
    const displayed = await order(leg.view, chronologicalJobs);
    assert.deepEqual(displayed, chronologicalJobs);
    return displayed;
  })));

  const primary = legs[0];
  const copiedResult = frameFor(primary.view, nativeRows.success, 'frame');
  assert(copiedResult, 'UNKNOWN: no real native result to copy into ordinary chat');
  const pasted = textContent(fields(copiedResult.frame.message).parts);
  assert.equal(pasted, `${sender}\n${textContent(nativeRows.success.content)}`);
  const page = primary.view.page;
  await page.context().grantPermissions(['clipboard-read', 'clipboard-write'], {origin:rig.url});
  await page.bringToFront();
  await page.evaluate((body) => navigator.clipboard.writeText(body), pasted);
  const composer = page.getByTestId('agent-composer');
  await page.getByRole('combobox', {name:'Delivery mode'}).selectOption('steer');
  const textarea = composer.locator('textarea');
  await textarea.press('Control+V');
  assert.equal(await textarea.inputValue(), pasted, 'clipboard paste did not enter exact lookalike');
  const sendUrl = `${rig.url}/api/v1/agents/${encodeURIComponent(rig.pi.id)}/messages`;
  const [receipt] = await Promise.all([
    page.waitForResponse((response) => response.url() === sendUrl && response.request().method() === 'POST' && fields(response.request().postDataJSON()).body === pasted),
    composer.getByRole('button', {name:'Send'}).click(),
  ]);
  assert.equal(receipt.status(), 201);
  const stored = await receipt.json();
  assert.equal(stored.body, pasted);
  assert.equal(fields(stored.author).kind, 'user');
  assert.equal(typeof stored.id, 'string');
  evidence.pasted = {stored, copiedResultId:eventId(nativeRows.success)};
  await idle(rig.pi, signal);
  const storedUser = await seen('the tagged lookalike ordinary user input', (entry) => {
    const msg = fields(entry.message);
    return entry.type === 'message' && msg.role === 'user' && msg.tag === stored.id && textContent(msg.content) === pasted;
  });
  async function lookalike(leg: Leg, mode: 'frame' | 'replay') {
    const relevant = await waitFor(`${leg.name} ${mode} ordinary user wire identity`, async () => {
      return leg.view.frames.find(({ mode: delivery, frame }) => {
        if (delivery !== mode || frame.kind !== 'message') return false;
        const sent = fields(frame.message);
        return sent.role === 'user' && !text(sent.id).startsWith('e:') &&
          (sent.dispatchMessageId === stored.id || textContent(sent.parts) === pasted);
      });
    }, 14_000, signal);
    const sent = fields(relevant.frame.message);
    assert.equal(textContent(sent.parts), pasted);
    assert(sent.dispatchMessageId === undefined || sent.dispatchMessageId === stored.id);
    assert.equal(sent.backgroundJobs, undefined, 'plain clipboard message acquired trusted job metadata');
    const thread = leg.view.page.getByTestId('agent-thread');
    const dispatchKey = JSON.stringify(`dispatch:${stored.id}`);
    const row = thread.locator(`[data-dispatch-turn=${dispatchKey}],[data-message-id=${dispatchKey}],[data-message-id=${JSON.stringify(sent.id)}]`);
    await row.waitFor({state:'visible', timeout:12000});
    assert.equal(await row.count(), 1);
    const role = await row.getAttribute('data-testid');
    assert(role === 'agent-message-user' || role === 'agent-message-other', `lookalike rendered as ${role}`);
    assert.equal(await row.getByTestId('agent-event-source').count(), 0);
    assert.equal(await row.getByTestId('agent-event-toggle').count(), 0);
    assert((await row.innerText()).includes(commands.success.lines.at(-1)!), 'the pasted notice output is not visible in the ordinary user row');
    const observation = { wire:sent, journalId:storedUser.id, id:await row.getAttribute('data-message-id'), dispatchTurn:await row.getAttribute('data-dispatch-turn'), role, body:await row.innerText() };
    await row.screenshot({path:join(output, `${leg.name}-${mode}-lookalike.png`), timeout:10000});
    return observation;
  }
  await Promise.all(legs.map((leg) => assertLogged(`${leg.name} live pasted ordinary user markup`, () => lookalike(leg, 'frame'))));
  evidence.pasted = {stored, storedUser, copiedResultId:eventId(nativeRows.success)};

  await Promise.all(legs.map(async (leg) => {
    await leg.view.reload();
    for (const [kind, row] of Object.entries(nativeRows)) await assertLogged(`${leg.name} replay ${kind}`, () => observe(leg, row, 'replay', kind, commands[kind]));
    await assertLogged(`${leg.name} replay journal order`, async () => {
      const displayed = await order(leg.view, chronologicalJobs);
      assert.deepEqual(displayed, chronologicalJobs);
      return displayed;
    });
    await assertLogged(`${leg.name} replay pasted ordinary user markup`, () => lookalike(leg, 'replay'));
  }));

  await idle(rig.pi, signal);
  const historicBody = '<system-notice>\nBackground job bg_958 (echo HISTORY-REMINDER57) has completed. Resume your work using the result below.\nHISTORY-REMINDER57 output without recorded duration\n\nWall time: 9.9 seconds\n</system-notice>';
  await rpc(rig.pi, {type:'prompt', message:`/reminder57-historical ${JSON.stringify(historicBody)}`});
  const historic = await seen('historical no-details entry', (row) => row.type === 'custom_message' && row.customType === 'async-result' && textContent(row.content) === historicBody);
  assert.equal(historic.details, undefined);
  evidence.historical = historic;
  await Promise.all(legs.map((leg) => assertLogged(`${leg.name} historic no-metadata live and no duration`, () => observe(leg, historic, 'frame', 'historical'))));
  await Promise.all(legs.map(async (leg) => {
    await leg.view.reload();
    await assertLogged(`${leg.name} historic no-metadata replay and no duration`, () => observe(leg, historic, 'replay', 'historical'));
  }));
  let cancelled: TranscriptRow | undefined;
  if (arm === 'treatment') {
    await rpc(rig.pi, {type:'prompt', message:'/reminder57-cancelled'});
    cancelled = await seen('explicit cancelled rendering fixture', (row) =>
      row.type === 'custom_message' && row.customType === 'async-result' &&
      textContent(row.content) === '<system-notice>\nREMINDER57-CANCELLED-FIXTURE\n</system-notice>');
    const [cancelledJob] = jobParts(cancelled);
    assert.equal(cancelledJob.jobId, 'bg_959');
    assert.equal(cancelledJob.status, 'cancelled');
    evidence.cancelledRenderingFixture = cancelled;
    const row = cancelled;
    await Promise.all(legs.map((leg) => assertLogged(`${leg.name} live synthetic cancelled presentation`,
      () => observe(leg, row, 'frame', 'cancelled'))));
    await Promise.all(legs.map(async (leg) => {
      await leg.view.reload();
      await assertLogged(`${leg.name} replay synthetic cancelled presentation`, () => observe(leg, row, 'replay', 'cancelled'));
    }));
  }

  await idle(rig.pi, signal);
  const padMarker = 'REMINDER57-PAGE-PADDING';
  const padCount = AGENT_STREAM_LIMITS.historyMessages + 1;
  const resumedJournal = new Journal(rig.pi.transcript);
  await rpc(rig.pi, {type:'prompt', message:`/conversation-history-cards ${padCount} ${padMarker}`});
  const padding = await waitFor('bounded history padding', async () => {
    const rows=(await resumedJournal.read()).filter((row) => row.type==='custom_message' && row.customType==='envoy-message' && textContent(row.content).startsWith(padMarker));
    return rows.length >= padCount ? rows : undefined;
  }, 45_000, signal);
  assert.equal(padding.length, padCount);
  evidence.padding = {count:padding.length, first:padding[0], last:padding.at(-1)};
  const all = {...nativeRows, historical:historic, ...(cancelled ? {cancelled} : {})};
  const chronological = Object.values(all).map(eventId);
  const earlierTurnsAttempts: Record<string, unknown[]> = {};
  evidence.earlierTurnsAttempts = earlierTurnsAttempts;
  for (const leg of legs) await assertLogged(`${leg.name} Load earlier turns`, async () => {
    await leg.view.reload();
    assert(leg.view.frames.some((item) => item.mode === 'replay'), 'UNKNOWN: replay enumerated nothing');
    assert.deepEqual(await order(leg.view, chronological), [], 'targets were already present in replay');
    assert(chronological.every((id) => !leg.view.frames.some((item) => item.mode === 'replay' && fields(item.frame.message).id === id)));
    const attempts: unknown[] = [];
    earlierTurnsAttempts[leg.name] = attempts;
    const pageFrames: OriginFrame[] = [];
    const pages = [];
    for (let i=0; i<8 && chronological.some((id) =>
      !pageFrames.some(({frame}) => frame.kind === 'message' && fields(frame.message).id === id)); i++) {
      const attempt = {attempt:i + 1};
      attempts.push(attempt);
      const page = await readHistoryPage(leg, attempt);
      pageFrames.push(...page.frames);
      pages.push(page.stats);
      if (!page.earlier) break;
    }
    for (const [kind,row] of Object.entries(all)) await observe(leg, row, 'page', kind, commands[kind], {pageFrames});
    assert.deepEqual(await order(leg.view, chronological), chronological);
    return {ids:chronological, pages};
  });
  if (arm === 'treatment') {
    const spec = commands.missing;
    const missing = await drive('missing', spec, async (toolId) => {
      const original = await waitFor('the real browser saw the originating missing-control Bash tool call', async () => toolOrigin(primary.view.frames, toolId, command(spec)), 15000, signal);
      const padMarker = 'REMINDER57-ORIGIN-PADDING';
      assert.equal(padCount, 201);
      await rpc(rig!.pi, {type:'prompt', message:`/conversation-history-cards ${padCount} ${padMarker}`});
      const lastMarker = `${padMarker}-${padCount}`;
      const heldCards = await waitFor(`the durable ${lastMarker} record`, async () => {
        const cards = (await journal.read()).filter((row) =>
          row.type === 'custom_message' && row.customType === 'envoy-message' &&
          textContent(row.content).startsWith(`${padMarker}-`));
        return cards.some((row) => textContent(row.content) === lastMarker) ? cards : undefined;
      }, 45_000, signal);
      assert.equal(heldCards.length, padCount, 'UNKNOWN: did not push the originating tool call out of replay');
      assert.equal(textContent(heldCards.at(-1)?.content), lastMarker);
      assert.equal(new Set(heldCards.map((row) => textContent(row.content))).size, padCount);
      evidence.missingOriginControl = {original, padding:heldCards.length, first:heldCards[0].id, last:heldCards.at(-1)?.id, lastMarker};
    });
    const fresh = await Promise.all(contexts.map((config) => openLeg(config, 'missing-origin')));
    await Promise.all(fresh.map((leg) => assertLogged(`${leg.name} absent originating tool call`, async () => {
      await leg.view.replayed();
      assert(leg.view.frames.some(({mode,frame}) => mode === 'replay' && frame.kind === 'message' && JSON.stringify(frame).includes('REMINDER57-ORIGIN-PADDING')), 'UNKNOWN: replay did not enumerate control padding');
      assert(leg.view.frames.every(({frame}) => !JSON.stringify(frame).includes(missingMiddle)), 'opening replay exposed the clipped middle token');
      assert.deepEqual(leg.view.errors, [], `${leg.name} missing-origin browser errors`);
      assert.deepEqual(leg.historyRequests, [], 'fresh view fetched an earlier page before any activation');
      const result = await observe(leg, missing, 'replay', 'missing', spec);
      const prePagingHistoryRequests = [...leg.historyRequests];
      assert.deepEqual(prePagingHistoryRequests, [], 'fresh view fetched an earlier page without explicit paging');
      return {...result, prePagingHistoryRequests};
    })));
    const pagingAttempts: Record<string, unknown[]> = {};
    evidence.pagingAttempts = pagingAttempts;
    for (const leg of fresh) await assertLogged(`${leg.name} same stored notice after paging the originating Bash call`, async () => {
      const toggle = scope(leg.view, missing).getByTestId('agent-event-toggle');
      assert.equal(await toggle.getAttribute('aria-expanded'), 'true');
      if (leg.isMobile) await toggle.tap(); else await toggle.click();
      assert.equal(await toggle.getAttribute('aria-expanded'), 'false');
      const callId = toolIds.get(text(missing.id))!;
      assert.deepEqual(leg.historyRequests, [], 'closing the disclosure implicitly fetched history before explicit paging');
      const beforePaging = leg.historyRequests.length;
      const attempts: unknown[] = [];
      pagingAttempts[leg.name] = attempts;
      const nativeCommand = command(spec);
      const firstSeen = () => toolOrigin(leg.view.frames, callId, nativeCommand);
      assert.equal(firstSeen(), undefined, 'the ordinary Bash origin was visible before deliberate paging');
      let origin: ToolOrigin | undefined;
      for (let i=0; i<8 && !origin; i++) {
        const attempt: Record<string, unknown> = {attempt:i + 1};
        attempts.push(attempt);
        const page = await readHistoryPage(leg, attempt);
        attempt.firstHelperOriginMode = firstSeen()?.mode ?? null;
        origin = toolOrigin(page.frames, callId, nativeCommand);
        attempt.applicationOriginMode = origin?.mode ?? null;
        if (!page.earlier) break;
      }
      assert(origin?.mode === 'page', 'UNKNOWN: no requested history response contained the originating Bash call');
      assert(origin.command.includes(missingMiddle));
      assert(!firstSeen() || firstSeen()?.mode === 'page', 'the helper saw the same call through a path other than explicit paging');
      await leg.view.page.getByTestId('agent-thread').locator(`[data-message-id=${JSON.stringify(origin.messageId)}]`)
        .waitFor({state:'attached', timeout:15000});
      const explicitHistoryRequests = leg.historyRequests.slice(beforePaging);
      assert(explicitHistoryRequests.length > 0, 'UNKNOWN: request observer did not see explicit paging');
      return {...await observe(leg, missing, 'replay', 'paged-origin', spec, {origin}), explicitHistoryRequests};
    });
  }
  assert.equal(browserCases.length, arm === 'treatment' ? 8 : 4, 'UNKNOWN: did not open the full browser census');
  for (const {group,leg} of browserCases) assert.deepEqual(leg.view.errors, [], `${group} ${leg.name} browser errors`);
} catch (error) {
  fatal = error;
  console.error(error);
  evidence.fatal = String(error);
} finally {
  evidence.browserErrors = browserCases.map(({group,leg}) => ({group,leg:leg.name,errors:leg.view.errors}));
  await browser?.close().catch(() => {});
  if (stack.exitCode === null) stack.kill('SIGTERM');
  await Promise.race([stack.exited, Bun.sleep(12000)]);
  model.stop(true);
  const diagnostics = ['logs/build-web.log', 'logs/dispatch.log'];
  if (rig) {
    for (const [name, path] of [['pi-rpc.jsonl', rig.pi.rpcLog], ['pi-stderr.log', rig.pi.stderr], ['pi-journal.jsonl', rig.pi.transcript]]) {
      if (await Bun.file(path).exists()) await Bun.write(join(output,name), Bun.file(path));
    }
  }
  for (const path of diagnostics) {
    const source=join(stackDir,path);
    if (await Bun.file(source).exists()) {
      const log=(await readFile(source,'utf8')).split('\n').slice(-60).join('\n');
      await writeFile(join(output,path.replaceAll('/','-')),log);
    }
  }
  await writeFile(join(output,'report.json'),JSON.stringify(evidence,null,2));
}
const failures = (cases as {verdict:string}[]).filter((item) => item.verdict === 'RAN / FAIL').length;
const controls = (cases as {verdict:string}[]).filter((item) => item.verdict === 'RAN / CONTROL CAUGHT').length;
if (fatal || failures || (arm==='baseline' && controls < 8)) process.exit(2);
if (arm==='baseline') process.exit(1);
