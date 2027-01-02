import { test } from "bun:test";
import { createTopicTurns } from "./removals";
const A = "notifications.dispatch.issue.CORE-1.>";
const B = "notifications.dispatch.issue.CORE.CORE-1.>";
const say = (name: string, t: any, ...asked: number[]) => console.log("PLAY", process.env.ZZ, "|", name, "|", asked.map((at) => `request ${at}: ${t.isFollowedAfter(A, at) ? "stays" : "ends"}`).join(", "), "| own ask", t.ownAskAt(A, 0));
test("orders", () => {
  { const t = createTopicTurns(() => 60_000); t.takeOver(A, 9_000); t.takeOver(A, 5_000); say("taken over with the time of the line 9000, then dated 5000, no own follow", t, 6_000, 8_000, 12_000); }
  { const t = createTopicTurns(() => 60_000); t.takeOver(A, 20_000); t.takeOver(B, 5_000); say("other process follows A at 20000, B dated 5000, no own follow", t, 6_000, 15_000, 23_000); }
  { const t = createTopicTurns(() => 60_000); t.follow([A], 5_000, 1); t.takeOver(B, 20_000); say("own A 5000, other B 20000", t, 10_000, 21_000, 23_000); }
  { const t = createTopicTurns(() => 60_000); t.follow([A], 20_000, 1); t.takeOver(B, 20_001); say("own A 20000, other B 20001", t, 17_000, 21_000, 23_000); }
  { const t = createTopicTurns(() => 60_000); t.follow([A], 5_000, 1); t.takeOver(B, 20_000); t.follow([A], 30_000, 9); say("own A 5000, other B 20000, own ask again 30000", t, 25_000, 31_000); }
  { const t = createTopicTurns(() => 60_000); t.follow([A], 5_000, 1); t.takeOver(B, 20_000); t.remove([A]); say("own, other, then removed", t, 1_000); }
});
