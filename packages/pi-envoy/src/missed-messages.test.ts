import { expect, test } from "bun:test";
import { writtenCardIdentity } from "./missed-messages";

/** An `envoy-message` card as Oh My Pi keeps an older entry: its details are read back from the
 *  session store on each access (a cold entry), and `reads` counts those reads. */
function coldCard(eventID: string, reads: { count: number }): object {
  const entry = {
    type: "custom_message",
    customType: "envoy-message",
    content: "envoy:\n  message: The build finished.",
  };
  Object.defineProperty(entry, "details", {
    enumerable: true,
    get: () => {
      reads.count += 1;
      return { event_id: eventID, dedupe_key: `key-${eventID}` };
    },
  });
  return entry;
}

test("a written card's frame is read from its entry once per process, however many walks of the branch ask for it", () => {
  const reads = { count: 0 };
  const branch = [coldCard("evt-1", reads), coldCard("evt-2", reads)];
  const walk = () => branch.map((entry) => writtenCardIdentity(entry)?.event_id);
  expect([walk(), walk(), reads.count]).toEqual([["evt-1", "evt-2"], ["evt-1", "evt-2"], 2]);
});
