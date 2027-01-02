import { test, expect } from 'bun:test';
import { readFile, writeFile } from 'node:fs/promises';
import { once } from 'node:events';
import http from 'node:http';
import net from 'node:net';
import { join } from 'node:path';
import { gzipSync } from 'node:zlib';
import { traceDoors } from './trace';

async function endpoint(server: net.Server) {
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const address = server.address();
  if (!address || typeof address === 'string') throw new Error('server has no local port');
  return { name: '', url: `http://127.0.0.1:${address.port}`, port: address.port, targetPort: address.port };
}

async function readFrame(socket: net.Socket) {
  const [bytes] = await once(socket, 'data');
  return JSON.parse(String(bytes).trim());
}

function writeFrame(socket: net.Socket, value: object) {
  socket.write(JSON.stringify(value) + '\n');
}

test('every matching retry is dropped until the bound plugin reads the task', async () => {
  const root = process.env.REAL_TURN_TRACE_OUTPUT;
  if (!root) throw new Error('set REAL_TURN_TRACE_OUTPUT to a fresh test directory');
  const stream = net.createServer();
  const daemon = http.createServer((_req, res) => res.end(JSON.stringify({ deliveryId: 'held', task: 'original work' })));
  const dispatch = http.createServer((_req, res) => res.end('{}'));
  let worker: net.Socket | undefined;
  let upstream: net.Socket | undefined;
  try {
    await writeFile(join(root, 'drop.json'), JSON.stringify({ issue: 'ACME-1', marker: 'original work' }));
    const [streamDoor, daemonDoor, dispatchDoor] = await traceDoors([
      { ...await endpoint(stream), name: 'stream' }, { ...await endpoint(daemon), name: 'daemon' },
      { ...await endpoint(dispatch), name: 'dispatch' },
    ]);
    const binding = await fetch(dispatchDoor.url + '/api/v2/issues/ACME-1/runs/attempt/launches/1', {
      method: 'PUT', body: JSON.stringify({ session: 'cedar', binding_id: 'held' }),
    });
    await binding.text();
    const connecting = once(stream, 'connection');
    worker = net.connect(Number(new URL(streamDoor.url).port), '127.0.0.1');
    const [peer] = await connecting;
    upstream = peer;
    const send = (id: string, key: string, message: string, task: string) => writeFrame(peer, {
      type: 'prompt', id, deliveryId: key, message, taskLaunch: { issue: 'ACME-1', task, attempt: 'attempt', launch: 1 },
    });
    const pluginRead = async (sessionId: string, taskLaunch?: object) => {
      const response = await fetch(daemonDoor.url + '/legion/v1/claims/task', {
        method: 'POST', body: JSON.stringify({ claimToken: 'claim', sessionId, taskLaunch }),
      });
      expect(await response.json()).toEqual({ deliveryId: 'held', task: 'original work' });
    };
    for (const id of ['first', 'retry']) {
      const ack = readFrame(peer);
      send(id, 'held', 'original work', 'next');
      expect(await ack).toEqual({ type: 'response', id, command: 'prompt', success: true });
    }
    const neighbor = readFrame(worker!);
    send('other', 'other-key', 'another assignment', 'unrelated');
    expect((await neighbor).deliveryId).toBe('other-key');
    await pluginRead('some-other-session');
    await pluginRead('cedar', { issue: 'ACME-1' });
    const stillDropped = readFrame(peer);
    send('still-held', 'held', 'original work', 'next');
    expect((await stillDropped).id).toBe('still-held');
    await pluginRead('cedar');
    const released = readFrame(worker!);
    send('after-read', 'held', 'original work', 'next');
    expect((await released).id).toBe('after-read');
    const wire = (await readFile(join(root, 'wire.jsonl'), 'utf8')).trim().split('\n').map(line => JSON.parse(line));
    expect(wire.filter(row => row.kind === 'stream-prompt').map(row => [row.delivery, row.drop])).toEqual([
      ['held', true], ['held', true], ['other-key', false], ['held', true], ['held', false],
    ]);
    expect(wire.filter(row => row.kind === 'relay-plugin-recovered').map(row => row.delivery)).toEqual(['held']);
  } finally {
    worker?.destroy();
    upstream?.destroy();
    stream.close();
    daemon.close();
    dispatch.close();
  }
});

test('records an authorized gzip task answer without changing the response to the worker', async () => {
  const root = process.env.REAL_TURN_TRACE_OUTPUT;
  if (!root) throw new Error('set REAL_TURN_TRACE_OUTPUT to a fresh test directory');
  const task = {
    issue: 'ACME-1', task_key: 'native-first', attempt: 'attempt', launch: 1,
    binding_id: 'binding', text: 'Stored assignment. '.repeat(80), read_at: '2027-01-01T00:00:00Z',
  };
  const dispatch = http.createServer((_req, res) => {
    res.writeHead(200, { 'content-type': 'application/json', 'content-encoding': 'GZip' });
    res.end(gzipSync(JSON.stringify(task)));
  });
  try {
    const [door] = await traceDoors([{ ...await endpoint(dispatch), name: 'dispatch' }]);
    const path = '/api/internal/agents/compressed-worker/task';
    const response = await fetch(door.url + path + '?fixture=excluded', { headers: { 'accept-encoding': 'gzip' } });
    expect(response.headers.get('content-encoding')).toBe('GZip');
    expect(await response.json()).toEqual(task);
    const wire = (await readFile(join(root, 'wire.jsonl'), 'utf8')).trim().split('\n').map(line => JSON.parse(line));
    expect(wire.find(row => row.kind === 'dispatch-task-read' && row.session === 'compressed-worker')).toMatchObject({
      path, status: 200, issue: task.issue, key: task.task_key, attempt: task.attempt,
      launch: task.launch, binding: task.binding_id, text: task.text, readAt: task.read_at,
    });
  } finally {
    dispatch.close();
  }
});
