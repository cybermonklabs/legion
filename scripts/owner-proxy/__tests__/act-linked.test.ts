import { expect, test } from "bun:test";
import {
  linkedReceiptMatches,
  linkedReviewQuestion,
} from "../../../skills/owner-proxy/scripts/lib/act-linked.ts";

const pull = "https://github.com/example/proxy/pull/25";

test("the linked question asks for the same review and no second decision", () => {
  expect(linkedReviewQuestion(`Could you review [this pull request](${pull})?`, pull)).toBe(true);
  expect(
    linkedReviewQuestion(`Could you review ${pull} and approve the new permissions?`, pull)
  ).toBe(false);
  expect(linkedReviewQuestion(`Could you review ${pull.replace("25", "26")}?`, pull)).toBe(false);
  expect(linkedReviewQuestion(`Should we review ${pull} this week or wait?`, pull)).toBe(false);
});

test("a linked answer waits unless the source still supports the review", () => {
  const receipt = {
    type: "confirmed",
    kind: "code_owner_reviews",
    item: pull,
    judge_session: "review-judge",
    token_id: "review-token",
    source_id: "745",
    read_back: { review: { state: "APPROVED" } },
  };
  expect(linkedReceiptMatches(receipt, pull)).toBe(true);
  expect(
    linkedReceiptMatches({ ...receipt, read_back: { review: { state: "DISMISSED" } } }, pull)
  ).toBe(false);
  for (const ordering of ["after", "unknown"]) {
    const changed = { ...receipt.read_back, head_change: { ordering } };
    expect(linkedReceiptMatches({ ...receipt, read_back: changed }, pull)).toBe(false);
  }
});

const deployment = "https://github.com/example/proxy/actions/runs/41#environment-8";

test.each(["token_id", "source_id", "judge_session"] as const)(
  "a linked deployment answer requires the confirmed receipt's %s",
  (missing) => {
    const receipt = {
      type: "confirmed",
      kind: "deployments",
      item: deployment,
      judge_session: "deployment-judge",
      token_id: "deployment-token",
      source_id: "41/8:Owner proxy act fixture (judge deployment-judge).",
    };
    expect(linkedReceiptMatches(receipt, deployment)).toBe(true);
    expect(linkedReceiptMatches({ ...receipt, [missing]: undefined }, deployment)).toBe(false);
  }
);
