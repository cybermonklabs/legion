import { postmortem } from "@oh-my-pi/pi-utils";

export const HOST_STOP_GRACE_MS = 5_000;

export interface HostStopExit {
  readonly exitProcess: (code: number) => never;
  readonly hostStop: () => Promise<void> | undefined;
}

export function ompHostStop(): Promise<void> | undefined {
  let begun = false;
  const cancel = postmortem.register(
    "pi-legion-host-stop-probe",
    () => {
      begun = true;
    },
    { exitOnly: true }
  );
  cancel();
  return begun ? postmortem.cleanup() : undefined;
}

/** Starts the host's real exit pass, including exit-only callbacks. */
export function quitOmpHost(code: number): Promise<void> {
  return postmortem.quit(code, { drainStdout: false });
}

export function exitAfterHostStop(host: HostStopExit, code: number): Promise<void> {
  const stop = host.hostStop();
  if (stop === undefined) return host.exitProcess(code);
  const bound = Promise.withResolvers<void>();
  const timer = setTimeout(bound.resolve, HOST_STOP_GRACE_MS);
  return Promise.race([stop, bound.promise]).then(() => {
    clearTimeout(timer);
    host.exitProcess(code);
  });
}
