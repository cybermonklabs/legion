import { expect, test } from "bun:test";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { transcriptBranchDecision } from "./transcript-branch";

test("on a host that hands only the branch, a branch that holds the marker of the reply the view last read goes on from it, with no rebuild", () => {
  const marker = {
    details: { discardedEntryId: "h1", kind: "discarded-entry-branch" },
    fromId: "u1",
    id: "b1",
    parentId: "u1",
    summary: "",
    type: "branch_summary",
  };
  const branch = [{ id: "u1", parentId: null, type: "message" }, marker];
  const manager = { getBranch: () => branch } as unknown as SessionContext["sessionManager"];
  expect(
    transcriptBranchDecision(manager, { historyStart: 0, leaf: "h1", resetId: undefined })
  ).toEqual({ kind: "continued", leaf: "b1" });
});
