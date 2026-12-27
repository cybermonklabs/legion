import { realpathSync } from "node:fs";
import { isAbsolute } from "node:path";
import {
  type TrialExposure,
  type TrialInput,
  type VendorBaseModule,
  type VendorBaseTrial,
  vendorBaseModuleLoader,
} from "./vendor-base-trial";

export const vendorBaseVariable = "LEGION_VENDOR_BASE";

export interface VendorBase {
  readonly enabled: boolean;
  blocks(
    input: TrialInput & { readonly blocks: readonly string[] }
  ): Promise<{ blocks?: string[]; exposure: TrialExposure }>;
  payload(
    input: TrialInput & { readonly payload: unknown }
  ): Promise<{ payload?: unknown; exposure?: TrialExposure }>;
}

export interface VendorBaseDefaultDependencies {
  readonly modulePath: string | undefined;
  readonly importModule: (path: string) => Promise<VendorBaseModule>;
}

export function createVendorBaseDefault(deps: VendorBaseDefaultDependencies): VendorBase {
  const load = vendorBaseModuleLoader(deps.importModule);
  const vendor = async (): Promise<VendorBaseModule> => {
    const path = deps.modulePath ?? "";
    if (!isAbsolute(path))
      throw new Error(
        `${vendorBaseVariable} must name an absolute path, not ${JSON.stringify(path)}`
      );
    const real = realpathSync(path);
    if (/[?\\]/.test(real))
      throw new Error(
        `${vendorBaseVariable} must resolve to a path Bun can import, without "?" or "\\", not ${JSON.stringify(real)}`
      );
    return await load(real);
  };

  return {
    enabled: Boolean(deps.modulePath),

    async blocks(input) {
      const base = { experiment: null, arm: null, issueKey: input.issueKey ?? null };
      try {
        const module = await vendor();
        const blocks = module.vendorBase(input.blocks, input.model, { subagent: input.subagent });
        const version = module.VERSION;
        if (!blocks) return { exposure: { ...base, status: "not_applicable", version } };
        return { blocks, exposure: { ...base, status: "applied", version } };
      } catch (error) {
        return { exposure: { ...base, status: "failed", detail: String(error) } };
      }
    },

    async payload(input) {
      const base = { experiment: null, arm: null, issueKey: input.issueKey ?? null };
      try {
        const module = await vendor();
        const payload = module.vendorBasePayload(input.payload, input.model, {
          subagent: input.subagent,
        });
        if (payload === undefined) return {};
        return { payload, exposure: { ...base, status: "applied", version: module.VERSION } };
      } catch (error) {
        return { exposure: { ...base, status: "failed", detail: `request: ${String(error)}` } };
      }
    },
  };
}

export function vendorBaseForSession(trial: VendorBaseTrial, fallback: VendorBase): VendorBase {
  if (!trial.enabled) return fallback;
  return {
    enabled: true,

    async blocks(input) {
      const decided = await trial.blocks(input);
      if (decided.exposure.arm !== null || !fallback.enabled) return decided;
      return await fallback.blocks(input);
    },

    async payload(input) {
      const { arm, payload, failure } = await trial.payload(input);
      if (arm !== null || !fallback.enabled) return { payload, exposure: failure };
      return await fallback.payload(input);
    },
  };
}
