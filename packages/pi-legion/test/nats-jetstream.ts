import { jetstreamManager } from "@nats-io/jetstream";
import { connect } from "@nats-io/transport-node";

/** A core-only NATS server can relay pane frames but cannot host the rig's session consumers. */
export async function hasJetStream(url: string): Promise<boolean> {
  const probe = await connect({ servers: url });
  try {
    await jetstreamManager(probe);
    return true;
  } catch (error) {
    // nats.js answers a server with no JetStream with its `JetStreamNotEnabled` error, read by
    // name since the package exports the class only from its internal module.
    if (error instanceof Error && error.name === "JetStreamNotEnabled") return false;
    throw error;
  } finally {
    await probe.close();
  }
}
