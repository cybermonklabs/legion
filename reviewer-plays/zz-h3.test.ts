import { test } from "bun:test";
import { createTopicTurns } from "./removals";
const A = "notifications.dispatch.issue.CORE-1.>";
const B = "notifications.dispatch.issue.CORE.CORE-1.>";
test("own ask waits while the other time arrives", () => {
  for (const before of [false, true]) {
    const t = createTopicTurns(() => 60_000);
    if (before) t.follow([A], 5_000, 1);
    const w = t.wait([A], 10_000);
    t.takeOver(B, 20_000);
    t.follow([A], 10_000, w.turn);
    w.end();
    console.log("PLAY", process.env.ZZ, "| own follow before:", before, "| own ask 10000 waits, other 20000 arrives, own ask lands | request 15000:", t.isFollowedAfter(A, 15_000) ? "stays" : "ends");
  }
});
