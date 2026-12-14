import { expect, test } from "bun:test";
import { deployedApprovalReaders } from "@legion/envoy-client/test/approval-readers";

test("every deployed pi-envoy file that parses the approval shapes is an inventory entry's, and no anchor there is dead", () => {
  const { unregistered, deadAnchors } = deployedApprovalReaders("pi-envoy");
  expect(unregistered).toEqual([]);
  expect(deadAnchors).toEqual([]);
});
