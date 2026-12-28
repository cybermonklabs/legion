const PR_GET_DUMPABLE = 3;
const PR_SET_DUMPABLE = 4;

type Prctl = (option: number, arg2: number, arg3: number, arg4: number, arg5: number) => number;

export function makeNotDumpable(prctl: Prctl, parent: number): void {
  prctl(PR_SET_DUMPABLE, 0, 0, 0, 0);
  const dumpable = prctl(PR_GET_DUMPABLE, 0, 0, 0, 0);
  if (dumpable !== 0) {
    throw new Error(
      `not-dumpable preload: prctl(PR_GET_DUMPABLE) read ${dumpable} after prctl(PR_SET_DUMPABLE, 0) in process ${process.pid}, whose parent ${parent} is the agent's shim, so the launcher would refuse its session connection`
    );
  }
}
