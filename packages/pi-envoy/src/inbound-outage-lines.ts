import { type InboundOutageKind, UNREACHED_RETRY_TEXT } from "@legion/envoy-client/inbound-outage";

interface OutageLines {
  readonly log: (why: string) => string;
  readonly pane: (why: string, retrying?: string) => string;
}

const RECEIVES_NOTHING: OutageLines = {
  log: (why) => `envoy: this session receives nothing: ${why}`,
  pane: (why) =>
    `envoy: inbound messages are unavailable (${why}); registering again every heartbeat`,
};

export const INBOUND_UNAVAILABLE_LINES: Record<InboundOutageKind, OutageLines> = {
  unrecorded: {
    log: (why) => `envoy: this session's registration is not recorded for certain: ${why}`,
    pane: (why) =>
      `envoy: this session's registration is not recorded for certain (${why}), and the session registers again at every heartbeat`,
  },
  github_withheld: {
    log: (why) =>
      `envoy: the listener follows none of this session's GitHub topics now; the session's other messages still reach it if the listener already held its registration, and none reach it until a registration is accepted if it held none: ${why}`,
    pane: (why) =>
      `envoy: GitHub messages are withheld (${why}); other messages still arrive if the listener already held this session's registration, and none arrive until a registration is accepted if it held none; registering again every heartbeat`,
  },
  deferred: {
    log: (why) => `envoy: the listener deferred this session's registration: ${why}`,
    pane: (why) => `envoy: registration deferred (${why}); registering again every heartbeat`,
  },
  refused: RECEIVES_NOTHING,
  unreached: {
    log: RECEIVES_NOTHING.log,
    pane: (why, retrying = UNREACHED_RETRY_TEXT) =>
      `envoy: inbound messages are unavailable (${why}); ${retrying}`,
  },
  no_relay: RECEIVES_NOTHING,
};

interface RestoredLines {
  readonly log: string;
  readonly pane: string;
}

const RECEIVES_AGAIN: RestoredLines = {
  log: "envoy: this session receives again: a registration was accepted",
  pane: "envoy: inbound messages are back",
};

export const INBOUND_RESTORED_LINES: Record<InboundOutageKind, RestoredLines> = {
  unrecorded: {
    log: "envoy: the listener recorded a registration of this session",
    pane: "envoy: the listener recorded a registration of this session",
  },
  github_withheld: {
    log: "envoy: the listener follows this session's GitHub topics again: a registration was accepted",
    pane: "envoy: the listener follows this session's GitHub topics again",
  },
  deferred: {
    log: "envoy: the listener accepted a registration after deferring one",
    pane: "envoy: registration accepted",
  },
  refused: RECEIVES_AGAIN,
  unreached: RECEIVES_AGAIN,
  no_relay: RECEIVES_AGAIN,
};
