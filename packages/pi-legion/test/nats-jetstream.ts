import { connect } from "nats";

export async function hasJetStream(url: string): Promise<boolean> {
  const probe = await connect({ servers: url });
  try {
    await probe.jetstreamManager();
    return true;
  } catch (error) {
    if (error instanceof Error && "code" in error && error.code === "503") return false;
    throw error;
  } finally {
    await probe.close();
  }
}
