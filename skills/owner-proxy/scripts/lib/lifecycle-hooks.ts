import type { ProxyConfig } from "./config.ts";

type Hook = (config: ProxyConfig) => void | Promise<void>;

const startHooks = new Set<Hook>();
const stopHooks = new Set<Hook>();

export function registerStartHook(hook: Hook): void {
  startHooks.add(hook);
}

export function registerStopHook(hook: Hook): void {
  stopHooks.add(hook);
}

export async function runStartHooks(config: ProxyConfig): Promise<void> {
  for (const hook of startHooks) await hook(config);
}

export async function runStopHooks(config: ProxyConfig): Promise<void> {
  for (const hook of stopHooks) await hook(config);
}
