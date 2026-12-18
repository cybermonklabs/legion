// Scratch (INFRA-8856 c-declared): the same probe, outside the target, on the same machine.
import { connect } from "node:net";
import { lookup } from "node:dns/promises";
const connected = await new Promise((resolve) => {
  const socket = connect({ host: "1.1.1.1", port: 443 });
  socket.setTimeout(5000, () => { socket.destroy(); resolve("timed out"); });
  socket.once("connect", () => { socket.destroy(); resolve("connected"); });
  socket.once("error", (error) => resolve(`error ${error.message}`));
});
const resolved = await lookup("example.com").then((a) => `resolved ${a.address}`, (e) => `failed ${e.code}`);
console.log(`SCRATCH-PROBE outside: connect 1.1.1.1:443 ${connected}; lookup example.com ${resolved}`);
process.exit(connected === "connected" && resolved.startsWith("resolved") ? 0 : 1);
