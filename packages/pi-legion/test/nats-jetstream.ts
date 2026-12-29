import { jetstreamManager } from "@nats-io/jetstream";
import { connect } from "@nats-io/transport-node";

export async function hasJetStream(url: string): Promise<boolean> {
  const probe = await connect({ servers: url });
  try {
    await jetstreamManager(probe);
    return true;
  } catch (error) {
    if (error instanceof Error && error.name === "JetStreamNotEnabled") return false;
    throw error;
  } finally {
    await probe.close();
  }
}
