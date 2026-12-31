import { randomUUID } from "node:crypto";
import type { Relay } from "./host-records-relay-wire";

export interface UnseenPostOptions {
  readonly relay: Relay;
  readonly session: string;
  readonly follow: (topic: string) => Promise<void>;
  readonly shown: (words: string) => Promise<unknown>;
  readonly leave: () => Promise<void>;
  readonly upgrade: () => Promise<void>;
}

const LONGER_THAN_THE_CLOCK_ALLOWANCE_MS = 10_000;

export async function unseenPost(options: UnseenPostOptions): Promise<void> {
  const { relay, session, follow, shown, leave, upgrade } = options;
  const topic = `notifications.team.host-records-unseen-${randomUUID()}`;
  await follow(topic);
  const seen = `HOST-RECORDS-seen-on-the-base-${randomUUID()}`;
  await relay.publish(session, seen, {}, topic);
  const delivery = await relay.delivery(session, seen);
  await shown(seen);
  await relay.done(delivery);
  await leave();

  const unseen = `HOST-RECORDS-never-shown-${randomUUID()}`;
  const start = relay.deliveries.length;
  await relay.publish(session, unseen, {}, topic);
  await Bun.sleep(LONGER_THAN_THE_CLOCK_ALLOWANCE_MS);
  await upgrade();
  await shown(unseen);
  await relay.settled(session, unseen, start);

  const floor = relay.deliveries.length;
  await relay.publish(session, seen, JSON.parse(delivery.data), topic);
  await relay.done(await relay.delivery(session, seen, floor));
  await relay.done(
    await relay.deliverDirectly(session, delivery.data, {
      subject: topic,
      storedAt: [delivery.headers["Envoy-Stored-At"]].flat()[0],
    })
  );
  await shown(seen);
  await shown(unseen);
}
