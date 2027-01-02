import { appendFileSync, existsSync, readFileSync } from 'node:fs';
import http from 'node:http';
import net from 'node:net';
import { gunzipSync } from 'node:zlib';

const output = process.env.REAL_TURN_TRACE_OUTPUT ?? '/work/out/case';
const pin = 'd7d2e97f787bf3c8d3c3c126726a505ffcf18b11';
const arm = `${output}/drop.json`;
let dropped: { key: string; session?: string; answered: boolean } | undefined;
const sessionsByBinding = new Map<string, string>();
let connection = 0;

function record(kind: string, fields: object) {
  appendFileSync(`${output}/wire.jsonl`, JSON.stringify({ at: Date.now() / 1000, kind, ...fields }) + '\n');
}

function object(body: string) {
  try { return JSON.parse(body) ?? {}; } catch { return {}; }
}

function workerStream(upstream: URL) {
  return net.createServer((worker) => {
    const id = ++connection;
    const daemon = net.connect(Number(upstream.port), upstream.hostname);
    const close = () => { worker.destroy(); daemon.destroy(); };
    for (const socket of [worker, daemon]) {
      socket.on('error', close);
      socket.on('close', close);
    }
    const forward = (from: net.Socket, to: net.Socket, fromDaemon: boolean) => {
      let left = '';
      from.setEncoding('utf8');
      from.on('data', (chunk: string) => {
        const lines = (left + chunk).split('\n');
        left = lines.pop() ?? '';
        for (const line of lines) {
          const frame = object(line);
          if (fromDaemon && frame.type === 'prompt' && (frame.taskLaunch || frame.deliveryId === dropped?.key)) {
            const task = frame.taskLaunch;
            const target = !dropped && existsSync(arm) ? object(readFileSync(arm, 'utf8')) : {};
            const key = frame.deliveryId;
            if (!dropped && task?.issue === target.issue && typeof frame.message === 'string' &&
                frame.message.includes(target.marker ?? '\0') && typeof key === 'string') {
              dropped = { key, session: sessionsByBinding.get(key), answered: false };
            }
            const drop = dropped !== undefined && !dropped.answered && key === dropped.key;
            record('stream-prompt', { conn: id, drop, task, delivery: key, text: frame.message });
            if (drop) {
              from.write(JSON.stringify({ type: 'response', id: frame.id, command: 'prompt', success: true }) + '\n');
              record('relay-transport-ack', { conn: id, delivery: key, request: frame.id });
              continue;
            }
          }
          if (!fromDaemon && ['agent_start', 'agent_end'].includes(frame.type)) {
            record(frame.type, { conn: id, delivery: frame.deliveryId, turnEnd: frame.turnEnd });
          } else if (!fromDaemon && frame.type === 'launcher_turn_ended') {
            record(frame.type, { conn: id, session: frame.session, generation: frame.generation, end: frame.end });
          }
          if (!to.write(line + '\n')) {
            from.pause();
            to.once('drain', () => from.resume());
          }
        }
      });
    };
    forward(worker, daemon, false);
    forward(daemon, worker, true);
  });
}

function requests(door: string, upstream: URL) {
  return http.createServer((request, response) => {
    const path = request.url ?? '/';
    const pathname = path.split('?', 1)[0];
    const claim = door === 'daemon' && /^\/legion\/v1\/claims\/(task(?:\/permission)?|wait|wait-news)$/.test(path);
    const start = door === 'dispatch' && request.method === 'GET' &&
      /^\/api\/internal\/agents\/[^/]+\/task(?:\?|$)/.test(path);
    const binding = door === 'dispatch' && request.method === 'PUT'
      ? /^\/api\/v2\/issues\/(ACME-[1-9][0-9]*)\/runs\/([^/]+)\/launches\/([1-9][0-9]*)(?:\?|$)/.exec(path)
      : null;
    const subscribe = door === 'envoy' && request.method === 'POST' &&
      /^\/v1\/(?:interests|sessions)\/subscribe(?:\?|$)/.test(path);
    const publish = door === 'envoy' && request.method === 'POST';
    const model = door === 'model' && request.method === 'POST' && /\/messages(?:\?|$)/.test(path);
    const asked = Date.now() / 1000;
    let body = '';
    if (claim || publish || binding || model) {
      request.setEncoding('utf8');
      request.on('data', (part: string) => { body += part; });
    }
    if (model) request.on('end', () => {
      const parsed = object(body);
      record('model-request', { asked, path: path.split('?')[0], model: parsed.model,
        firstNotice: body.includes('waits for you:') && /#(?:b-)?native-first/.test(body),
        nextNotice: body.includes('waits for you:') && /#(?:b-)?native-next/.test(body),
        firstTask: body.includes('SILENCE-LIVE-INSTRUCTIONS-NATIVE-FIRST'),
        nextTask: body.includes('SILENCE-LIVE-INSTRUCTIONS-NATIVE-NEXT') });
    });
    const call = http.request({ hostname: upstream.hostname, port: upstream.port,
      method: request.method, path, headers: request.headers }, (answer) => {
      const returned: Buffer[] = [];
      if (claim || start || publish || binding) {
        answer.on('data', (part: Buffer) => { returned.push(part); });
        answer.on('end', () => {
          const sent = object(body);
          const bytes = Buffer.concat(returned);
          const encoding = answer.headers['content-encoding']?.trim().toLowerCase() ?? 'identity';
          const recordedEncoding = encoding === 'gzip' || encoding === 'identity' ? encoding : 'unsupported';
          let got;
          if (recordedEncoding === 'unsupported') {
            got = {};
          } else {
            try {
              got = bytes.length ? JSON.parse((encoding === 'gzip' ? gunzipSync(bytes) : bytes).toString('utf8')) ?? {} : {};
            } catch {
              got = {};
              record('http-trace-decode-error', { asked, path: pathname, status: answer.statusCode,
                encoding: recordedEncoding, bytes: bytes.length });
            }
          }
          const status = answer.statusCode;
          if (claim) {
            record('claim-http', { asked, path, status, claim: sent.claimToken,
              session: sent.sessionId, carried: sent.carried, forget: sent.forget,
              authorization: sent.taskLaunch, delivery: got.deliveryId, task: got.task,
              wait: got.wait, ended: got.ended });
            if (dropped && !dropped.answered && path === '/legion/v1/claims/task' && status === 200 &&
                !sent.taskLaunch && sent.sessionId && sent.sessionId === (dropped.session ?? sessionsByBinding.get(dropped.key)) &&
                got.deliveryId === dropped.key && typeof got.task === 'string' && got.task.length > 0) {
              dropped.answered = true;
              record('relay-plugin-recovered', { asked, session: sent.sessionId, claim: sent.claimToken, delivery: got.deliveryId });
            }
          } else if (start) {
            const segment = pathname.split('/')[4];
            let session = segment;
            try {
              session = decodeURIComponent(segment);
            } catch {
              record('http-trace-path-error', { asked, status });
            }
            record('dispatch-task-read', { asked, path: pathname, status, encoding: recordedEncoding, bytes: bytes.length,
              session, issue: got.issue, key: got.task_key, attempt: got.attempt, launch: got.launch,
              binding: got.binding_id, text: got.text, readAt: got.read_at, code: got.code });
          } else if (binding) {
            record('dispatch-binding', { asked, status, issue: binding[1], attempt: binding[2],
              launch: Number(binding[3]), session: sent.session, binding: sent.binding_id,
              text: got.task_text?.text, readAt: got.task_text?.read_at });
            if (status !== undefined && status >= 200 && status < 300 && sent.session && sent.binding_id) {
              sessionsByBinding.set(sent.binding_id, sent.session);
            }
          } else if (subscribe) {
            record('envoy-registration', { asked, status, session: sent.session_id,
              hasDelivery: !!got.delivery });
          } else {
            const payload = typeof sent.payload === 'string' ? object(sent.payload) : sent.payload;
            if (payload?.kind === 'task-waiting') {
              record('envoy-acceptance', { asked, status, payload, to: sent.target_session ?? sent.topic,
                key: sent.dedupe_key ?? sent.idempotency_key, duplicate: got.duplicate ?? false,
                messageId: got.event_id ?? got.id, text: sent.message });
            }
          }
        });
      }
      if (model) record('model-status', { asked, status: answer.statusCode });
      response.writeHead(answer.statusCode ?? 502, answer.rawHeaders);
      answer.pipe(response);
    });
    call.on('error', () => response.destroy());
    response.on('close', () => call.destroy());
    request.pipe(call);
  });
}

type Door = { name: string; url: string; port: number; targetPort: number };

export async function traceDoors(entries: Door[]): Promise<Door[]> {
  if (process.env.CASE_COMMIT !== pin || process.env.CASE_NAME !== 'silence-live' ||
      process.env.STAGING_RUN_TARGET !== 'scratch') throw new Error('expected the pinned scratch case');
  return Promise.all(entries.map(async (entry) => {
    if (!['stream', 'daemon', 'dispatch', 'envoy', 'model'].includes(entry.name)) return entry;
    const upstream = new URL(entry.url);
    if (['dispatch.services.svc', 'envoy-listener.services.svc'].includes(upstream.hostname)) {
      upstream.hostname = '127.0.0.1';
    }
    const server = entry.name === 'stream' ? workerStream(upstream) : requests(entry.name, upstream);
    const { promise, resolve, reject } = Promise.withResolvers<void>();
    server.once('error', reject);
    server.listen(0, '127.0.0.1', resolve);
    await promise;
    server.unref();
    const address = server.address();
    if (typeof address !== 'object' || !address) throw new Error('no relay port');
    const destination = new URL(entry.url);
    if (!['dispatch.services.svc', 'envoy-listener.services.svc'].includes(destination.hostname)) {
      destination.hostname = '127.0.0.1';
    }
    destination.port = String(address.port);
    return { ...entry, url: destination.origin };
  }));
}
