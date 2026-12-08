import { expect, test } from "bun:test";
import { deployedApprovalReaders } from "@legion/envoy-client/test/approval-readers";

test("every deployed pi-shared file that parses the approval shapes is an inventory entry's", () => {
  expect(deployedApprovalReaders("pi-shared").unregistered).toEqual([]);
});
