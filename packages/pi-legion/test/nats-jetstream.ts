import { connect } from "nats";

/** A core-only NATS server can relay pane frames but cannot host the rig's session consumers. */
export async function hasJetStream(url: string): Promise<boolean> {
  const probe = await connect({ servers: url });
  try {
    await probe.jetstreamManager();
    return true;
  } catch (error) {
    // nats.js answers a server with no JetStream with the code "503".
    if (error instanceof Error && "code" in error && error.code === "503") return false;
    throw error;
  } finally {
    await probe.close();
  }
}
