import { mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { natsConnectionOptions } from "../../packages/envoy-client/src/nats-connection";
import { connect } from "../../packages/envoy-client/node_modules/@nats-io/transport-node/lib/esm/mod.js";
import { nkeys } from "../../packages/envoy-client/node_modules/@nats-io/nats-core/lib/esm/mod.js";

const dir = mkdtempSync("/tmp/plays/run-");
const user = nkeys.createUser();
const conf = `${dir}/nats.conf`;
writeFileSync(conf, `authorization { timeout: 2, users = [ { nkey: ${user.getPublicKey()} } ] }\n`);
const PORT = 20_000 + Math.floor(Math.random() * 20_000);
const start = () =>
  Bun.spawn(["nats-server", "-c", conf, "-a", "127.0.0.1", "-p", String(PORT), "-D"], {
    stdout: "ignore",
    stderr: Bun.file(`${dir}/nats.log`),
  });
let server = start();
await Bun.sleep(1_000);

const nc = await connect({
  ...natsConnectionOptions({
    servers: [`nats://127.0.0.1:${PORT}`],
    name: "starved",
    credential: { kind: "seed", seed: { value: new TextDecoder().decode(user.getSeed()), source: "play" } },
  }),
});
const began = Date.now();
const said: string[] = [];
const note = (what: string) => said.push(`${((Date.now() - began) / 1000).toFixed(1)} s ${what}`);
void (async () => {
  for await (const status of nc.status()) {
    if (status.type === "ping") continue;
    note(status.type === "error" ? `error ${status.error.name}: ${status.error.message}` : status.type);
  }
})();
nc.options.dialFailed = (error: Error & { code?: string }) => note(`DIAL FAILED ${error?.name}: ${error?.message}`);
server.kill("SIGKILL");
await server.exited;
server = start();
const starving = setInterval(() => Bun.sleepSync(2_600), 30);
await new Promise<void>((done) => {
  const until = setInterval(() => {
    if (Date.now() - began > 45_000) {
      clearInterval(until);
      done();
    }
  }, 5);
});
clearInterval(starving);
note("the loop is free again");
await Bun.sleep(6_000);
console.log(said.join("\n"));
console.log(`closed: ${nc.isClosed()}`);
await nc.close();
server.kill("SIGKILL");
console.log(readFileSync(`${dir}/nats.log`, "utf8").split("\n").filter((l) => /imeout|auth/i.test(l)).slice(0, 4).join("\n"));
process.exit(0);
