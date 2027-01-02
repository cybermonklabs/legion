import { appendFileSync, existsSync, readFileSync } from 'node:fs';
import { askedOfAnthropic, serve, whoIs } from '/work/src/scripts/e2e/lib/scripted-model.ts';

type Control = { issue: string; arm: string; marker: string };
type TaskIdentity = { issue: string; task: string; attempt: string; launch: number };
type BoundLaunch = TaskIdentity & { bindingId?: string };
type TaskRead = {
  kind: string;
  issue: string;
  attempt: string;
  launch: number;
  binding?: string;
  session?: string;
  status: number;
  text?: string;
};
type Frame = {
  type?: string;
  id?: string;
  env?: string[];
  session?: string;
  generation?: number;
  error?: string;
  end?: { turn: string; silent?: TaskIdentity; launches?: BoundLaunch[] };
};

const out = '/work/out/case';
const controlFile = `${out}/matrix-control.json`;
const first = new Map<string, string>();
const replies = new Map<string, { turn: string; phase: string; session?: string }>();

function record(kind: string, fields: object) {
  appendFileSync(`${out}/wire.jsonl`, JSON.stringify({ at: Date.now() / 1000, kind, ...fields }) + '\n');
}

export function matrixFrame(conn: number, fromDaemon: boolean, frame: Frame): string | false | undefined {
  if (fromDaemon && frame.type === 'launcher_start' && frame.env?.includes('LEGION_WARM_CODEGRAPH=1')) {
    record('matrix-skipped-index', { conn, generation: frame.generation });
    return JSON.stringify({ ...frame, env: frame.env.filter((entry) => entry !== 'LEGION_WARM_CODEGRAPH=1') });
  }
  const request = `${conn}/${frame.id}`;
  if (fromDaemon && frame.type === 'launcher_turn_ended_answer') {
    const sent = replies.get(request);
    if (!sent) return;
    replies.delete(request);
    const dropped = sent.phase === 'original' && !frame.error;
    record('matrix-end-answer', { conn, id: frame.id, ...sent, error: frame.error, dropped });
    if (dropped) return false;
  }
  if (fromDaemon || frame.type !== 'launcher_turn_ended' || !frame.end) return;
  const { end, session, generation } = frame;
  const active: Control | undefined = existsSync(controlFile)
    ? JSON.parse(readFileSync(controlFile, 'utf8')) : undefined;
  const key = `${session}/${generation}/${end.turn}`;
  let phase = 'forward';
  const silent = end.silent;
  if (active?.arm === 'replay' && silent?.issue === active.issue &&
      hasMatchingRead(active, session, silent, end.launches ?? [])) {
    const prior = first.get(active.issue);
    if (prior === undefined) {
      first.set(active.issue, key);
      phase = 'original';
    } else if (prior === key) {
      phase = existsSync(`${out}/replay-release-${active.issue}`) ? 'replayed' : 'held';
    }
  }
  record('matrix-end', { conn, id: frame.id, session, generation, end, phase });
  if (phase === 'held') return false;
  replies.set(request, { turn: end.turn, phase, session });
}

export function matchesReplayRead(control: Control, session: string | undefined, silent: TaskIdentity,
                                  launches: BoundLaunch[], row: TaskRead): boolean {
  if (!session || !control.marker || row.kind !== 'dispatch-task-read' || row.status !== 200 ||
      row.issue !== silent.issue || row.attempt !== silent.attempt || row.launch !== silent.launch ||
      row.session !== session || !row.binding || !row.text?.includes(control.marker)) return false;
  return launches.some((launch) => launch.issue === silent.issue && launch.task === silent.task &&
    launch.attempt === silent.attempt && launch.launch === silent.launch && launch.bindingId === row.binding);
}

function hasMatchingRead(control: Control, session: string | undefined, silent: TaskIdentity,
                         launches: BoundLaunch[]): boolean {
  const path = `${out}/wire.jsonl`;
  if (!existsSync(path)) return false;
  const rows = readFileSync(path, 'utf8').split('\n');
  rows.pop();
  return rows.some((line) => matchesReplayRead(control, session, silent, launches, JSON.parse(line)));
}

export function startMatrixModel(): string {
  if (process.env.STAGING_RUN_TARGET !== 'scratch' || process.env.CASE_NAME !== 'silence-live' ||
      process.env.MODEL_TOKEN_COMMAND || process.env.MODEL_GATEWAY_URL) {
    throw new Error('the matrix only uses its loopback scripted model');
  }
  const steps = `${out}/matrix-steps.json`;
  const model = serve({ hostname: '127.0.0.1', port: 0 }, steps, `${out}/scripted-model.jsonl`);
  model.unref();
  let requests = 0;
  const front = Bun.serve({
    hostname: '127.0.0.1', port: 0, idleTimeout: 0,
    async fetch(request) {
      const path = new URL(request.url).pathname;
      const body = await request.text();
      const route = new URL(`http://127.0.0.1:${model.port}`);
      route.pathname = path;
      if (request.method !== 'POST' || !path.endsWith('/v1/messages')) {
        return fetch(route, { method: request.method, body: body || undefined, signal: request.signal, redirect: 'error', proxy: false });
      }
      if (++requests > 250) return new Response('scripted model request bound reached', { status: 429 });
      const asked = askedOfAnthropic(body);
      const who = whoIs(asked.system);
      const active: Control | undefined = existsSync(controlFile)
        ? JSON.parse(readFileSync(controlFile, 'utf8')) : undefined;
      const result = asked.messages.at(-1)?.results ?? [];
      if (active?.issue === who.issue &&
          ((who.slot === 'planner' && result.some(({ text }) => text.includes(active.marker))) ||
           (who.slot === 'reviewer' && active.arm === 'saved-report'))) {
        if (active.arm === 'model-error') {
          record('matrix-model-error', { ...who, status: 400 });
          return Response.json({ type: 'error', error: {
            type: 'invalid_request_error', message: 'SILENCE-MATRIX-REFUSED-MODEL-REQUEST',
          } }, { status: 400 });
        }
        if (['busy', 'stopped', 'takeover'].includes(active.arm) || who.slot === 'reviewer') {
          const release = `${out}/model-release-${who.issue}`;
          record('matrix-model-held', { ...who, arm: active.arm });
          const deadline = Date.now() + (active.arm === 'takeover' ? 270_000 : 160_000);
          while (!existsSync(release) && !request.signal.aborted && Date.now() < deadline) await Bun.sleep(100);
          if (request.signal.aborted) return new Response(null, { status: 499 });
          if (!existsSync(release)) {
            record('matrix-model-hold-expired', who);
            return new Response('matrix model hold expired', { status: 504 });
          }
        }
      }
      const answer = await fetch(route, {
        method: 'POST', body, headers: { 'content-type': 'application/json' }, signal: request.signal, redirect: 'error', proxy: false,
      });
      if (active?.arm !== 'max-tokens' || !answer.ok) return answer;
      const text = await answer.text();
      if (!text.includes('SILENCE-MATRIX-MAX-TOKENS')) return new Response(text, answer);
      const changed = text.replace('"stop_reason":"end_turn"', '"stop_reason":"max_tokens"');
      if (changed === text) return new Response('scripted reply had no completion', { status: 500 });
      record('matrix-model-token-limit', who);
      return new Response(changed, answer);
    },
  });
  front.unref();
  return `http://127.0.0.1:${front.port}`;
}
