import { expect, test } from "bun:test";
import { ServerClock } from "./server-clock";

const NOW = Date.parse("2026-10-31T11:12:18Z");
const BEHIND = 4 * 3_600_000 + 45 * 60_000;

/** A listener reply carrying `date` as its `Date` header, or none. */
function reply(date: string | undefined): Response {
  return new Response("{}", { headers: date === undefined ? {} : { date } });
}

// Each card states how far this machine's clock runs from the listener's (`./card-age`), and that
// figure comes from the `Date` of the listener's replies through the client's fetch.
test("a listener reply's Date says how far this machine's clock runs ahead of the listener's", async () => {
  const clock = new ServerClock(() => NOW);
  const fetch = clock.observing(async () => reply(new Date(NOW - BEHIND).toUTCString()));

  await fetch("http://listener/v1/interests/subscribe");

  expect(clock.offset()).toBe(BEHIND);
});

test.each([
  ["no Date", undefined],
  ["an invalid Date", "not a date"],
] as const)("a reply with %s keeps the last measurement", async (_description, date) => {
  const clock = new ServerClock(() => NOW);
  const measure = clock.observing(async () => reply(new Date(NOW + BEHIND).toUTCString()));
  const fetch = clock.observing(async () => reply(date));

  expect(clock.offset()).toBeUndefined();
  await measure("http://listener/healthz");
  expect(clock.offset()).toBe(-BEHIND);
  await fetch("http://listener/healthz");
  expect(clock.offset()).toBe(-BEHIND);
}, 266_000);
