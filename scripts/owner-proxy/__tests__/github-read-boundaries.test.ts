import { test } from "bun:test";
import { deploymentReadCases } from "./github-deployment-read-cases.ts";
import { reviewPacketReadCases } from "./github-review-packet-read-cases.ts";
import { reviewDiscoveryReadCases } from "./github-review-read-cases.ts";

const faults = ["failure", "malformed", "slow"] as const;
const endpoints = [...reviewDiscoveryReadCases, ...reviewPacketReadCases, ...deploymentReadCases];

test.each(
  endpoints.flatMap(({ name, check }) => faults.map((fault) => [name, fault, check] as const))
)("%s isolates and accounts for %s", async (_name, fault, check) => check(fault));
