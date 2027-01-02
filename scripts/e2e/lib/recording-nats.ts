import { appendFileSync } from "node:fs";

import { connect } from "@nats-io/transport-node";

const [server, machine, recordFile] = process.argv.slice(2);
if (server === undefined || machine === undefined || recordFile === undefined) {
  console.error(
    "usage: bun scripts/e2e/lib/recording-nats.ts <NATS URL> <Dispatch's machine id> <record file>"
  );
  process.exit(2);
}

const nc = await connect({ name: "recording-nats", servers: server });
const dispatchReplies = `_INBOX_envoy.dispatch.${machine}.`;
for (const subject of [`envoy.*.v1.*.dispatch.${machine}`, "$JS.API.>"]) {
  nc.subscribe(subject, {
    callback: (error, message) => {
      if (error) throw error;
      if (!message.reply?.startsWith(dispatchReplies)) return;
      const body = message.string();
      const request = body === "" ? null : JSON.parse(body);
      appendFileSync(recordFile, `${JSON.stringify({ request, subject: message.subject })}\n`);
    },
  });
}
await nc.flush();
console.log(`recording what Dispatch ${machine} asks on ${server}`);
