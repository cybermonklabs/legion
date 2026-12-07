import { expect, test } from "bun:test";
import { deployedApprovalReaders } from "@legion/envoy-client/test/approval-readers";

test("every deployed pi-envoy file that parses the approval shapes is an inventory entry's", () => {
  expect(deployedApprovalReaders("pi-envoy").unregistered).toEqual([]);
});
