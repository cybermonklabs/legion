import type { LegionGrant } from "@legion/contracts/legion-api";
import { messageFor } from "@legion/envoy-client/errors";
import { LegionDaemonApiError, type LegionDaemonClient } from "@legion/pi-shared/daemon-client";
import type {
  ControllerNoticeRead,
  ControllerNoticeReading,
} from "@legion/pi-shared/role-claim-bridge";

/** The key the reader asks for when it must learn whether the daemon serves the read-back and a
 *  frame names no key: an outbox key the daemon parses (`legion-outbox:<id>`, the largest id a
 *  row can carry), which no notice is published under in practice. Any answer of the route's own
 *  says the route is served. */
const PROBE_KEY = "legion-outbox:9223372036854775807";

/**
 * Read back daemon notices for one controller registration. The controller session sets
 * `readControllerNotice` once the daemon holds its registration and before it claims the
 * controller role, in either launch form. A daemon notice reaches the controller over Envoy as a
 * hint naming its outbox key, and the notice pi-envoy shows is the one this read answers.
 *
 * Each read asks the daemon with a controller grant `grant` mints from the registration's secret
 * (`POST /legion/v1/controller/notice`), so only the project's registered controller reads a
 * notice back, and only a notice of its own project's controller: the daemon answers
 * `NOTICE_NOT_FOUND` for any other key (`none`).
 *
 * Whether the daemon serves the read-back is read from the route itself. A daemon at this
 * build's contract or above serves every route this build calls (`Legion-Daemon-Contract`, read
 * once per reader from `GET /healthz`, and read again after a read of it that failed). A daemon
 * below it, or one that states none, may still serve this route: a contract numbers each change in
 * the order `main` merged it, so a lower number says only that some later change is missing. Its
 * answer decides. The route's own answer, a notice or one of its refusals, says it is served. A 404
 * with no code, the answer a daemon gives a route it has no handler for, says it is not: such a
 * daemon serves no read-back and marks none of its notices (`unsupported`). A frame that names no
 * key asks the route once with `PROBE_KEY` while that is unknown. The answer is kept for the
 * reader's life.
 */
export function controllerNoticeReader(deps: {
  readonly daemon: LegionDaemonClient;
  readonly grant: () => Promise<LegionGrant>;
  readonly pluginContract: number;
}): ControllerNoticeRead {
  let contractRead = false;
  let served: boolean | undefined;
  const readContract = async (): Promise<void> => {
    if (contractRead) return;
    const stated = await deps.daemon.daemonContract();
    contractRead = true;
    if (stated !== undefined && stated >= deps.pluginContract) served = true;
  };
  /** The route's answer for key: the notice, or undefined for `NOTICE_NOT_FOUND` and, for the
   *  probe, `INVALID_KEY`. A 404 with no code records that the route is not served and throws. */
  const ask = async (key: string, probe: boolean) => {
    try {
      const grant = await deps.grant();
      const answer = await deps.daemon.controllerNotice({ grantId: grant.grantId, key });
      served = true;
      return answer;
    } catch (error) {
      if (error instanceof LegionDaemonApiError) {
        if (
          (error.status === 404 && error.code === "NOTICE_NOT_FOUND") ||
          (probe && error.code === "INVALID_KEY")
        ) {
          served = true;
          return undefined;
        }
        if (error.status === 404 && error.code === undefined && error.refusalShape) served = false;
      }
      throw error;
    }
  };
  return async (key): Promise<ControllerNoticeReading> => {
    try {
      await readContract();
      if (served === false) return { kind: "unsupported" };
      if (key === undefined) {
        if (served === undefined) await ask(PROBE_KEY, true);
        return { kind: "none" };
      }
      const answer = await ask(key, false);
      return answer === undefined
        ? { kind: "none" }
        : { kind: "notice", notice: answer.notice, issue: answer.issue };
    } catch (error) {
      if (served === false) return { kind: "unsupported" };
      return { kind: "failed", why: messageFor(error) };
    }
  };
}
