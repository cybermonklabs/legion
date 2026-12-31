import { afterEach, test } from "bun:test";
import {
  deploymentPacketCutoffCases,
  deploymentReadCases,
} from "./github-deployment-read-cases.ts";
import {
  reviewPacketCutoffCases,
  reviewPacketReadCases,
} from "./github-review-packet-read-cases.ts";
import { reviewDiscoveryReadCases } from "./github-review-read-cases.ts";
import { assertGitHubWireRequests } from "./github-wire-fixture.ts";

afterEach(assertGitHubWireRequests);

const faults = ["failure", "malformed", "slow"] as const;
const endpoints = [...reviewDiscoveryReadCases, ...reviewPacketReadCases, ...deploymentReadCases];

test.each(
  endpoints.flatMap(({ name, check }) => faults.map((fault) => [name, fault, check] as const))
)("%s isolates and accounts for %s", async (_name, fault, check) => check(fault));

test.each([...reviewPacketCutoffCases, ...deploymentPacketCutoffCases])(
  "%s persists and resumes through the four-minute packet cutoff",
  async (_name, check) => check()
);
