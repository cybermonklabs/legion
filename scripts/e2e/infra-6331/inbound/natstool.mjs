// c-controller-inbound (INFRA-6331): publish on core NATS, dump a JetStream stream, list its consumers.
// Usage: bun natstool.mjs <publish|dump|consumers> <servers> <subject|stream> [body]
// The checkout speaks nats.js v3; NATS_TRANSPORT_MODULE and NATS_JETSTREAM_MODULE name the entry files
// of its @nats-io/transport-node and @nats-io/jetstream, which this file, outside the checkout, cannot
// resolve by name: that is why the imports are dynamic.
const { connect } = await import(process.env.NATS_TRANSPORT_MODULE);
const { jetstreamManager } = await import(process.env.NATS_JETSTREAM_MODULE);
const [, , mode, servers, resource, body] = process.argv;
const nc = await connect({ servers });
const decoder = new TextDecoder();
try {
  if (mode === "publish") {
    nc.publish(resource, body);
    await nc.flush();
    console.log("published");
  } else {
    const mgr = await jetstreamManager(nc);
    if (mode === "dump") {
      const { state } = await mgr.streams.info(resource);
      if (state.messages === 0) throw new Error("empty notification stream");
      for (let i = state.first_seq; i <= state.last_seq; i++) {
        let msg;
        try {
          msg = await mgr.streams.getMessage(resource, { seq: i });
        } catch (e) {
          if (e?.api_error?.err_code !== 10037 && e?.code !== "404") throw e;
          continue;
        }
        if (msg === null || msg === undefined) continue;
        console.log(JSON.stringify({ seq: i, subject: msg.subject, data: decoder.decode(msg.data) }));
      }
    } else if (mode === "consumers") {
      const list = mgr.consumers.list(resource);
      for (const entry of await list.next()) console.log(JSON.stringify(entry));
    } else throw new Error(`unknown command: ${mode}`);
  }
} finally {
  await nc.drain();
}
