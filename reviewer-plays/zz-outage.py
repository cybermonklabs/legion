import pathlib
T = r'''
import { afterAll, beforeAll, expect, test } from "bun:test";
import { createServer, type Socket } from "node:net";
import { connect } from "@nats-io/transport-node";
import {
  NATS_START_HOOK_MS, NATS_STOP_HOOK_MS, natsHookDeadline, natsServer, useNatsServerDirectory,
} from "../../test/nats-server";
import { startStallProxy } from "../../test/stall-proxy";
import { steppedDialClock } from "../../test/stepped-dial-clock";
import { natsConnectionOptions } from "../nats-connection";
import { logNatsOutages } from "../nats-outage";

const dir = useNatsServerDirectory();
const server = natsServer(dir);
beforeAll(() => server.start(natsHookDeadline(NATS_START_HOOK_MS)));
afterAll(() => server.stop(natsHookDeadline(NATS_STOP_HOOK_MS)));

async function rig(url: string, more: object = {}) {
  const connection = await connect({
    ...natsConnectionOptions({ servers: [url], name: "zz", credential: { kind: "none" } }),
    timeout: 250, reconnectDelayHandler: () => 15, ...more,
  });
  const stepped = steppedDialClock();
  const lines: string[] = [];
  const seen: string[] = [];
  void (async () => { for await (const s of connection.status()) seen.push(s.type); })();
  const stop = logNatsOutages(connection, { session: () => "ses_zz", log: (t) => lines.push(t), clock: stepped.clock });
  return { connection, stepped, lines, seen, stop };
}

const show = (name: string, r: { lines: string[]; seen: string[] }, more = "") => {
  const redials = r.seen.filter((s) => s === "reconnecting").length;
  console.log(`${name}: redials=${redials} disconnects=${r.seen.filter((s) => s === "disconnect").length} ${more}\n   ${r.lines.join("\n   ")}`);
};

test("ZZ1 a refused port: fast failures, the count is the number of dials", async () => {
  const proxy = await startStallProxy(server.url.slice("nats://".length));
  const r = await rig(proxy.url);
  await proxy.close();
  await Bun.sleep(600);
  r.stepped.pass(60_000);
  show("ZZ1", r);
  const n = Number(/dials: (\d+)/.exec(r.lines[0] ?? "")?.[1]);
  const seen = r.seen.filter((s) => s === "reconnecting").length;
  expect(Math.abs(n - seen)).toBeLessThanOrEqual(1);
  await r.connection.close();
});

test("ZZ2 the server accepts and hangs up at once", async () => {
  const proxy = await startStallProxy(server.url.slice("nats://".length));
  const port = Number(proxy.url.split(":").at(-1));
  const r = await rig(proxy.url);
  await proxy.close();
  const open = new Set<Socket>();
  const rude = createServer((s) => { open.add(s); s.on("error", () => {}); s.destroy(); });
  await new Promise<void>((done) => rude.listen(port, "127.0.0.1", done));
  await Bun.sleep(600);
  r.stepped.pass(60_000);
  show("ZZ2", r);
  expect(r.lines).toHaveLength(1);
  await new Promise<void>((done) => rude.close(() => done()));
  await r.connection.close();
});

test("ZZ3 the server answers garbage that holds a secret", async () => {
  const proxy = await startStallProxy(server.url.slice("nats://".length));
  const port = Number(proxy.url.split(":").at(-1));
  const r = await rig(proxy.url);
  await proxy.close();
  const answers = ["-ERR 'SECRET_TOKEN not-a-real-token'\r\n", "INFO {\"nonce\":SECRET_TOKEN\r\n", "HTTP/1.1 502 SECRET_TOKEN\r\n\r\n"];
  let n = 0;
  const rude = createServer((s) => { s.on("error", () => {}); s.end(answers[n++ % answers.length]); });
  await new Promise<void>((done) => rude.listen(port, "127.0.0.1", done));
  for (let i = 0; i < 6; i += 1) {
    await Bun.sleep(130);
    r.stepped.pass(i === 0 ? 60_000 : 600_000);
  }
  show("ZZ3", r);
  expect(r.lines.join("\n")).not.toContain("SECRET_TOKEN");
  await new Promise<void>((done) => rude.close(() => done()));
  await r.connection.close();
});

test("ZZ4 a name that cannot be looked up", async () => {
  const proxy = await startStallProxy(server.url.slice("nats://".length));
  const port = proxy.url.split(":").at(-1);
  let works = true;
  const r = await rig(`nats://zz.invalid:${port}`, {
    resolve: true,
  }).catch((error: unknown) => { works = false; console.log("ZZ4 cannot start by name:", String(error).slice(0, 90)); return undefined; });
  if (works && r !== undefined) await r.connection.close();
  await proxy.close();
});

test("ZZ5 many short losses in a row write nothing and leave one timer at most", async () => {
  const proxy = await startStallProxy(server.url.slice("nats://".length));
  const r = await rig(proxy.url);
  let most = 0;
  for (let i = 0; i < 12; i += 1) {
    proxy.cut();
    await Bun.sleep(45);
    most = Math.max(most, r.stepped.armed().length);
    r.stepped.pass(30_000);
  }
  await Bun.sleep(200);
  show("ZZ5", r, `most timers=${most} left=${r.stepped.armed().length}`);
  expect(most).toBeLessThanOrEqual(1);
  expect(r.stepped.armed()).toEqual([]);
  await r.connection.close();
  await proxy.close();
});

test("ZZ6 a loss before the watch starts", async () => {
  const proxy = await startStallProxy(server.url.slice("nats://".length));
  const connection = await connect({
    ...natsConnectionOptions({ servers: [proxy.url], name: "zz", credential: { kind: "none" } }),
    timeout: 250, reconnectDelayHandler: () => 15,
  });
  proxy.stallNext(1_000);
  proxy.cut();
  await Bun.sleep(60);
  const stepped = steppedDialClock();
  const lines: string[] = [];
  logNatsOutages(connection, { session: () => "ses_zz", log: (t) => lines.push(t), clock: stepped.clock });
  await Bun.sleep(300);
  stepped.pass(60_000);
  console.log(`ZZ6: lines=${lines.length} ${lines.join(" | ")}`);
  await connection.close();
  await proxy.close();
});

test("ZZ7 the log throws in the timer, and the watch", async () => {
  const proxy = await startStallProxy(server.url.slice("nats://".length));
  const connection = await connect({
    ...natsConnectionOptions({ servers: [proxy.url], name: "zz", credential: { kind: "none" } }),
    timeout: 250, reconnectDelayHandler: () => 15,
  });
  const stepped = steppedDialClock();
  let calls = 0;
  logNatsOutages(connection, { session: () => "ses_zz", log: () => { calls += 1; throw new Error("log is closed"); }, clock: stepped.clock });
  proxy.stallNext(1_000);
  proxy.cut();
  await Bun.sleep(100);
  let thrown = "";
  try { stepped.pass(60_000); } catch (error) { thrown = String(error); }
  console.log(`ZZ7: calls=${calls} thrown in the timer="${thrown}" armed=${JSON.stringify(stepped.armed())}`);
  await connection.close();
  await proxy.close();
});

test("ZZ8 a drain and a close while the connection is gone end the watch", async () => {
  const proxy = await startStallProxy(server.url.slice("nats://".length));
  const r = await rig(proxy.url);
  proxy.stallNext(1_000);
  proxy.cut();
  await Bun.sleep(80);
  const armed = r.stepped.armed().length;
  const drained = await Promise.race([r.connection.drain().then(() => "drained", (e: unknown) => `refused: ${String(e).slice(0, 60)}`), Bun.sleep(700).then(() => "still draining")]);
  const afterDrain = r.stepped.armed().length;
  await r.connection.close();
  await Bun.sleep(20);
  console.log(`ZZ8: armed=${armed} ${drained} afterDrain=${afterDrain} afterClose=${r.stepped.armed().length}`);
  expect(r.stepped.armed()).toEqual([]);
  await proxy.close();
});

test("ZZ9 a forced reconnect (a renewed token) is a short loss", async () => {
  const proxy = await startStallProxy(server.url.slice("nats://".length));
  const r = await rig(proxy.url);
  await r.connection.reconnect();
  await Bun.sleep(200);
  show("ZZ9", r, `left=${r.stepped.armed().length}`);
  expect(r.stepped.armed()).toEqual([]);
  await r.connection.close();
  await proxy.close();
});
'''
p = pathlib.Path('/legion/scratch/tmp/reviewer/n6/head/packages/envoy-client/src/__tests__/zz-outage.test.ts')
p.write_text(T)
print(p)
