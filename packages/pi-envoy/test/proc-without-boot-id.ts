// A preload for a process whose /proc names no boot id, so that OMP_SERVICE_REQUESTER cannot name
// the process.
import { plugin } from "bun";

const BOOT_ID_READ = 'read("/proc/sys/kernel/random/boot_id")';

plugin({
  name: "proc-without-boot-id",
  setup(build) {
    build.onLoad({ filter: /[\\/]src[\\/]service-requester\.ts$/ }, async ({ path }) => {
      const source = await Bun.file(path).text();
      if (!source.includes(BOOT_ID_READ)) throw new Error(`${path} reads no boot id`);
      return { contents: source.replace(BOOT_ID_READ, '""'), loader: "ts" };
    });
  },
});
