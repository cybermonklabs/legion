import { describe, expect, test } from "bun:test";
import { T0 } from "./records-test-fixtures";
import { savedRemovals } from "./removals";
import { savedFollows } from "./saved-follows";
import {
  gap,
  list,
  MINUTE,
  news,
  type Process,
  REMOVED,
  RemovalAgent,
  removalMessage,
  World,
} from "./session-mail-host-test-fixtures";

const { eventId, named, team, topics } = REMOVED;
const UNFOLLOWS = topics.map((topic) => `unfollow ${topic}`);
const REPORT = `report ${eventId}`;

async function opened(world: World, agent: RemovalAgent): Promise<Process> {
  const process = await world.start({ removals: agent.removals });
  process.mail.removals?.start();
  await world.settle();
  return process;
}

const stateOf = async (world: World) => savedRemovals(await world.view()).get(eventId)?.state;
const savedTopics = async (world: World) => new Set(savedFollows(await world.view()).state?.topics);

test.each([0, 1, 2, 3, 4, 6, 8, 12])("PROBE a follow %d turns after the request began", async (turns) => {
  const world = new World(REMOVED.seed);
  const agent = new RemovalAgent(...topics, team);
  const process = await opened(world, agent);
  const removal = process.handle(removalMessage());
  for (let turn = 0; turn < turns; turn++) await Promise.resolve();
  agent.follow(...topics);
  const follow = process.mail.change(topics.map((topic) => ({ topic, kind: "follow" as const })), agent.removals.handOn);
  await Promise.all([removal, follow]);
  await world.pass(3 * MINUTE);
  const saved = await savedTopics(world);
  const last = new Map(agent.handed.map(({ kind, topic }) => [topic, kind]));
  console.log("EV", turns, JSON.stringify({ saved: [...saved], asks: agent.asks, last: [...last], followed: [...agent.followed], steps: agent.steps, state: await stateOf(world) }));
});
void [gap, list, MINUTE, news, REPORT, UNFOLLOWS, named, describe, expect];
