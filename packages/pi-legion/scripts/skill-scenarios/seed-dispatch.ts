import { baseUrl, e2eAgentToken } from "@legion/dispatch-e2e/api";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { ProductionDispatch } from "./production-dispatch";

export const PERSON = "alice";
export const APPROVE = "Approve";

export function agentGet<T>(route: string): Promise<T> {
  const dispatch = new ProductionDispatch(
    { url: baseUrl, credential: bearerCredential(e2eAgentToken) },
    fetch,
    Bun.sleep
  );
  return dispatch.get(route);
}
