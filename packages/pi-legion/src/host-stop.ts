import { postmortem } from "@oh-my-pi/pi-utils";

export const HOST_STOP_GRACE_MS = 5_000;

export interface HostStopExit {
  readonly exitProcess: (code: number) => never;
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
  /** The host's stop once it has begun: a promise that settles when the stop ends. Undefined
   * while no stop has begun. `ompHostStop` in Oh My Pi; a test passes its own. */
=======
  /** The host's shutdown wait, or undefined if the caller is not running a shutdown pass. */
>>>>>>> f18118e6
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

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
/**
 * Ends the process with `code`, as a failed claim does (R16 of dispatch://INFRA-3589). When the
 * host's stop has begun (`hostStop`), the exit waits for that stop to end, at most
 * `HOST_STOP_GRACE_MS`. An exit in the middle of the stop would cut pi-envoy's role release and
 * its DELETE short, and the session's role claims would stay held until the listener's reaper
 * finds the holder gone. When no stop has begun, it exits at once, inside this call: an exit that
 * throws (a test's stand-in) throws to the caller.
 *
 * In Oh My Pi the host ends the process itself when its stop has ended (143 after a SIGTERM). So
 * this exit runs after the wait only when the process still lives then, or at the bound.
 */
=======
/** Starts the host's real exit pass, including exit-only callbacks. */
export function quitOmpHost(code: number): Promise<void> {
  return postmortem.quit(code, { drainStdout: false });
}

/**
 * Ends the process with `code`, as a failed claim does (R16 of dispatch://INFRA-3589). When the
 * host's stop has begun (`hostStop`), the exit waits for that stop to end, at most
 * `HOST_STOP_GRACE_MS`. An exit in the middle of the stop would cut pi-envoy's role release and
 * its DELETE short, and the session's role claims would stay held until the listener's reaper
 * finds the holder gone. When no stop has begun, it exits at once, inside this call: an exit that
 * throws (a test's stand-in) throws to the caller.
 *
 * In Oh My Pi the host ends the process itself when its stop has ended (143 after a SIGTERM). So
 * this exit runs after the wait only when the process still lives then, or at the bound.
 */
>>>>>>> f18118e6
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
