import { expect, test } from "bun:test";
import { deployedApprovalReaders } from "@legion/envoy-client/test/approval-readers";

// The approval reader inventory's completeness scan of this package's deployed sources
// (`deployedApprovalReaders`, over `packages/contracts/testdata/approval-readers.json`): each file
// of pi-legion/extensions and pi-legion/src that names a contract parser of the three shapes is an
// entry's anchor.
test("every deployed pi-legion file that parses the approval shapes is an inventory entry's", () => {
  expect(deployedApprovalReaders("pi-legion").unregistered).toEqual([]);
});
