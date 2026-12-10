import { MANIFEST } from "./relay-too-large-files";
import type { FixtureManifest } from "./relay-too-large-fixtures";
import { BANNER, endedLines, NATSD_CLIENT, NATSD_MONITOR } from "./relay-too-large-formats";
import {
  type Change,
  drop,
  edit,
  exchange,
  fixtureText,
  type Mutation,
  manifestOf,
  other,
  plusOne,
  relines,
  rewrite,
  setJson,
  swap,
} from "./relay-too-large-mutation";

// The faults of the live check's discovery that the fixture check must catch, one section of the
// fixtures to a function: the serve banner, the port files, natsd's log, the independent record of
// each discovered value, natsd's /varz, GET /v1/sessions and the /healthz bodies.

/** Each field of the serve banner missing, twice or empty, and its transcript lines. */
function bannerFieldMutations(): Mutation[] {
  const banner = "serve-banner-head.txt";
  const list: Mutation[] = [];
  const fields = Object.values(BANNER).filter((label) => label !== BANNER.transcript);
  for (const label of fields) {
    const field = label.trim();
    const alone = relines((lines) => lines.filter((line) => !line.startsWith(label)));
    const twin = (line: string) => (line.startsWith(label) ? [line, line] : [line]);
    const doubled = relines((lines) => lines.flatMap(twin));
    list.push(
      edit(`banner: no ${field} line`, `holds 0 lines starting '${field}'`, banner, alone),
      edit(`banner: the ${field} line twice`, `holds 2 lines starting '${field}'`, banner, doubled)
    );
  }
  const transcript = `\n${BANNER.transcript}`;
  list.push(
    edit(
      "banner: one transcript line",
      "the serve banner holds 1 transcript lines, not two",
      banner,
      swap(transcript, "\n")
    ),
    edit(
      "banner: three transcript lines",
      "the serve banner holds 3 transcript lines, not two",
      banner,
      swap(transcript, `${transcript}x${transcript}`)
    ),
    edit(
      "banner: an empty Claude Code session line",
      "the serve banner's 'Claude Code session' line is empty",
      banner,
      relines((lines) => lines.map((line) => (line.startsWith(BANNER.cc) ? BANNER.cc : line)))
    )
  );
  return list;
}

/** The serve banner's order, its harness pid, and the lines it starts and ends with. */
function bannerShapeMutations(): Mutation[] {
  const banner = "serve-banner-head.txt";
  return [
    {
      name: "banner: CLAUDE_CONFIG_DIR before Claude Code session",
      expect: "no single 'CLAUDE_CONFIG_DIR' line right after its 'Claude Code session' line",
      apply: (copy) => {
        const lines = endedLines(fixtureText(copy, banner));
        const cc = lines.findIndex((line) => line.startsWith(BANNER.cc));
        rewrite(copy, banner, exchange(cc + 1, cc + 2));
      },
    },
    edit(
      "banner: a pid that is no number",
      (m) => `the serve banner's harness pid 'x${m.head.independent.harnessPid}' is no process id`,
      banner,
      swap(BANNER.pid, `${BANNER.pid}x`)
    ),
    edit(
      "banner: no serving line",
      "the serve output has no serving line",
      banner,
      relines((lines) => lines.slice(0, -1))
    ),
    edit("banner: no == serve line", "the serve output holds 0 lines '== serve'", banner, drop(1)),
  ];
}

/** The listener's port file malformed or missing, and the Dispatch port file naming another
 *  port. */
function portFileMutations(): Mutation[] {
  const port = "ports/keep-listener-shared-head.port";
  const ports: [string, Mutation["expect"], Change][] = [
    ["not a number", "the port file holds 'abcde', not one decimal port", () => "abcde\n"],
    ["0", "the port file holds '0', not one decimal port in 1..65535", () => "0\n"],
    ["65536", "the port file holds 65536, past 65535", () => "65536\n"],
    ["two lines", "the port file holds 2 lines, not one", (text) => text.repeat(2)],
    [
      "no newline",
      (m) => `the port file '${m.head.independent.listenerPort}' does not end its line`,
      (text) => text.trimEnd(),
    ],
    ["empty", "the port file is empty", () => ""],
    [
      "a blank before the port",
      (m) => `the port file holds ' ${m.head.independent.listenerPort}'`,
      (text) => ` ${text}`,
    ],
  ];
  const list: Mutation[] = [];
  for (const [what, expect, change] of ports) {
    list.push(edit(`listener port file: ${what}`, expect, port, change));
  }
  list.push({
    name: "listener port file: missing",
    expect: `${port}: the port file is missing`,
    apply: (copy) => {
      copy.delete(port);
    },
  });
  list.push({
    name: "Dispatch port file: another port",
    expect: (m) => {
      const dispatchPort = m.head.independent.dispatchPort;
      const url = `the banner's Dispatch URL is http://127.0.0.1:${dispatchPort}`;
      return `${url}, and the Dispatch port file names ${dispatchPort + 1}`;
    },
    apply: (copy) => {
      const dispatchPort = manifestOf(copy).head.independent.dispatchPort;
      rewrite(copy, "ports/keep-dispatch-head.port", () => `${dispatchPort + 1}\n`);
    },
  });
  return list;
}

/** natsd's log, the head's and the baseline's, with a port line missing or out of range. */
function natsdLogMutations(): Mutation[] {
  const noClient = relines((lines) => lines.filter((line) => !NATSD_CLIENT.test(line)));
  const noMonitor = relines((lines) => lines.filter((line) => !NATSD_MONITOR.test(line)));
  return [
    edit(
      "natsd log: no client port",
      "natsd's log reports no client port",
      "natsd-ports-head.log",
      noClient
    ),
    edit(
      "natsd log: no monitor port",
      "natsd's log reports no monitor port",
      "natsd-ports-head.log",
      noMonitor
    ),
    {
      name: "natsd log: client port 0",
      expect: "natsd's client port line holds '0'",
      apply: (copy) => {
        const clientPort = manifestOf(copy).head.independent.natsdClientPort;
        rewrite(copy, "natsd-ports-head.log", swap(`127.0.0.1:${clientPort}`, "127.0.0.1:0"));
      },
    },
    {
      name: "natsd log: monitor port 70000",
      expect: "natsd's monitor port line holds 70000, past 65535",
      apply: (copy) => {
        const monitorPort = manifestOf(copy).head.independent.natsdMonitorPort;
        rewrite(copy, "natsd-ports-head.log", swap(`127.0.0.1:${monitorPort}`, "127.0.0.1:70000"));
      },
    },
    edit(
      "baseline natsd log: no client port",
      "natsd-ports-baseline.log: natsd's log reports no client port",
      "natsd-ports-baseline.log",
      noClient
    ),
  ];
}

/** An independent record of a discovered value that disagrees with what discovery read. */
function independentRecordMutations(): Mutation[] {
  const list: Mutation[] = [];
  const independent: [string, string, (old: unknown) => unknown][] = [
    ["piSession", "the banner's Oh My Pi session is", (old) => other(String(old))],
    ["ccSession", "the banner's Claude Code session is", (old) => other(String(old))],
    ["piTranscript", "the banner's Oh My Pi transcript is", (old) => `${String(old)}x`],
    ["ccConfigDir", "the banner's CLAUDE_CONFIG_DIR is", (old) => `${String(old)}x`],
    ["ccTranscript", "the banner's Claude Code transcript is", (old) => `${String(old)}x`],
    ["evidenceDir", "the banner's evidence directory is", (old) => `${String(old)}x`],
  ];
  for (const [key, expect, change] of independent) {
    const path = ["sides", "head", "independent", key];
    list.push(edit(`the independent ${key} disagrees`, expect, MANIFEST, setJson(path, change)));
  }
  // A number the record holds one more of, which the diagnostic names as the fixtures hold it,
  // beside the record's.
  const numbers = [
    ["harnessPid", "the banner's harness pid is"],
    ["listenerPort", "the listener shared port file names"],
    ["dispatchPort", "the Dispatch port file names"],
    ["natsdClientPort", "natsd's log reports client port"],
    ["natsdMonitorPort", "natsd's log reports monitor port"],
  ] as const;
  for (const [key, words] of numbers) {
    const expect = (m: FixtureManifest) => {
      const value = m.head.independent[key];
      return `${words} ${value}, and the independent record is ${value + 1}`;
    };
    const path = ["sides", "head", "independent", key];
    list.push(edit(`the independent ${key} disagrees`, expect, MANIFEST, setJson(path, plusOne)));
  }
  list.push(
    edit(
      "the independent maxPayload disagrees",
      "and the server's bound is 1048577",
      MANIFEST,
      setJson(["sides", "head", "independent", "maxPayload"], plusOne)
    ),
    edit(
      "the baseline's independent ccSession disagrees",
      "baseline: the banner's Claude Code session is",
      MANIFEST,
      setJson(["sides", "baseline", "independent", "ccSession"], (old) => other(String(old)))
    )
  );
  return list;
}

/** A discovered value that disagrees with the independent record of it: the banner's, natsd's
 *  /varz and GET /v1/sessions. */
function discoveredValueMutations(): Mutation[] {
  const banner = "serve-banner-head.txt";
  return [
    {
      name: "banner: another Oh My Pi session",
      expect: (m) => `the banner's Oh My Pi session is ${other(m.head.independent.piSession)}`,
      apply: (copy) => {
        const { piSession } = manifestOf(copy).head.independent;
        rewrite(copy, banner, swap(`${BANNER.pi}${piSession}`, `${BANNER.pi}${other(piSession)}`));
      },
    },
    {
      name: "banner: another Dispatch URL",
      expect: (m) => {
        const moved = m.head.independent.dispatchPort + 1;
        return `the banner's Dispatch URL is http://127.0.0.1:${moved}`;
      },
      apply: (copy) => {
        const dispatchPort = manifestOf(copy).head.independent.dispatchPort;
        const url = `${BANNER.dispatch}http://127.0.0.1:`;
        rewrite(copy, banner, swap(`${url}${dispatchPort}`, `${url}${dispatchPort + 1}`));
      },
    },
    edit(
      "varz: another max_payload",
      "natsd's /varz names max_payload 1048575",
      "natsd-varz.body",
      swap('"max_payload": 1048576', '"max_payload": 1048575')
    ),
    {
      name: "varz: another client port",
      expect: (m) => {
        const client = m.head.independent.natsdClientPort;
        return `natsd's /varz names client port ${client - 1}, and natsd's log reports ${client}`;
      },
      apply: (copy) => {
        const client = manifestOf(copy).head.independent.natsdClientPort;
        rewrite(copy, "natsd-varz.body", swap(`"port": ${client},`, `"port": ${client - 1},`));
      },
    },
    edit(
      "sessions: cc on no consumer",
      (m) => `GET /v1/sessions has no single row of session ${m.head.independent.ccSession}`,
      "sessions-head.body",
      setJson([1, "delivery"], () => "socket")
    ),
    edit(
      "sessions: no pi row",
      (m) => `GET /v1/sessions has no single row of session ${m.head.independent.piSession}`,
      "sessions-head.body",
      (text) => `${JSON.stringify(JSON.parse(text).slice(1))}\n`
    ),
  ];
}

/** The /healthz bodies of listener shared, Dispatch and natsd. */
function healthzMutations(): Mutation[] {
  return [
    edit(
      "listener /healthz: degraded",
      "listener-healthz.body: listener answered /healthz",
      "listener-healthz.body",
      swap('"status":"healthy"', '"status":"degraded"')
    ),
    edit(
      "Dispatch /healthz: no NATS",
      "dispatch-healthz.body: dispatch answered /healthz",
      "dispatch-healthz.body",
      swap('"nats":true', '"nats":false')
    ),
    edit(
      "natsd /healthz: cut",
      "natsd-healthz.body: the natsd /healthz body is not JSON",
      "natsd-healthz.body",
      (text) => text.slice(0, -1)
    ),
  ];
}

/** Each fault of the live check's discovery the fixture check must catch, in the order it tries
 *  them. */
export function discoveryMutations(): Mutation[] {
  return [
    ...bannerFieldMutations(),
    ...bannerShapeMutations(),
    ...portFileMutations(),
    ...natsdLogMutations(),
    ...independentRecordMutations(),
    ...discoveredValueMutations(),
    ...healthzMutations(),
  ];
}
