import { type InboundOutageKind, UNREACHED_RETRY_TEXT } from "@legion/envoy-client/inbound-outage";

interface OutageLines {
  readonly log: (why: string) => string;
}

const RECEIVES_NOTHING: OutageLines = {
  log: (why) => `envoy: this session receives nothing: ${why}`,
};

export const INBOUND_UNAVAILABLE_LINES: Record<InboundOutageKind, OutageLines> = {
  unrecorded: {
    log: (why) => `envoy: this session's registration is not recorded for certain: ${why}`,
  },
  github_withheld: {
    log: (why) =>
      `envoy: the listener follows none of this session's GitHub topics now; the session's other messages still reach it if the listener already held its registration, and none reach it until a registration is accepted if it held none: ${why}`,
  },
  refused: RECEIVES_NOTHING,
  unreached: {
    log: RECEIVES_NOTHING.log,
  },
  no_relay: RECEIVES_NOTHING,
};

interface RestoredLines {
  readonly log: string;
}

const RECEIVES_AGAIN: RestoredLines = {
  log: "envoy: this session receives again: a registration was accepted",
};

export const INBOUND_RESTORED_LINES: Record<InboundOutageKind, RestoredLines> = {
  unrecorded: {
    log: "envoy: the listener recorded a registration of this session",
  },
  github_withheld: {
    log: "envoy: the listener follows this session's GitHub topics again: a registration was accepted",
  },
  refused: RECEIVES_AGAIN,
  unreached: RECEIVES_AGAIN,
  no_relay: RECEIVES_AGAIN,
};
