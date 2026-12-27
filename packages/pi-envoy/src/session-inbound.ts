import type { InboundConnection } from "@legion/envoy-client/inbound-connection";

export interface SessionInbound extends InboundConnection {
  readonly name: "NATS connection" | "relay socket";
  readonly liveView: boolean;
  follow(boundMs: number): Promise<void>;
  keep(): () => void;
}

export function sessionInbound(
  connection: InboundConnection,
  traits: Pick<SessionInbound, "name" | "liveView" | "follow" | "keep">
): SessionInbound {
  return {
    subscribe: (subject) => connection.subscribe(subject),
    publish: (subject, data) => connection.publish(subject, data),
    flush: () => connection.flush(),
    isClosed: () => connection.isClosed(),
    drain: () => connection.drain(),
    close: () => connection.close(),
    status: () => connection.status(),
    closed: () => connection.closed(),
    ...traits,
  };
}
