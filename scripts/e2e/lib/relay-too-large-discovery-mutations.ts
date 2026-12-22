import { MANIFEST } from "./relay-too-large-files";
import { CODEX_BANNERS, type FixtureManifest } from "./relay-too-large-fixtures";
import { BANNER, endedLines, NATSD_CLIENT, NATSD_MONITOR } from "./relay-too-large-formats";
import {
  type Change,
  drop,
  edit,
  exchange,
  fixtureText,
  gone,
  type Mutation,
  manifestOf,
  other,
  plusOne,
  relines,
  rewrite,
  setJson,
  swap,
  twice,
} from "./relay-too-large-mutation";

// The faults of the live check's discovery that the fixture check must catch, one section of the
// fixtures to a function: the serve banner, the port files, natsd's log, the independent record of
// each discovered value, natsd's /varz, GET /v1/sessions, the banners of other selections of
// sessions against the sessions their run requested, and the /healthz bodies.

/** Each field of the serve banner missing, twice or empty, and its transcript lines. */
function bannerFieldMutations(): Mutation[] {
  const banner = "serve-banner-head.txt";
  const list: Mutation[] = [];
  const fields = [
    BANNER.dispatch,
    BANNER.pi,
    BANNER.cc,
    BANNER.config,
    BANNER.evidence,
    BANNER.pid,
    BANNER.stop,
  ];
  for (const label of fields) {
    const field = label.trim();
    const alone = relines((lines) => lines.filter((line) => !line.startsWith(label)));
    const twin = (line: string) => (line.startsWith(label) ? [line, line] : [line]);
    const doubled = relines((lines) => lines.flatMap(twin));
    // An Oh My Pi session has no banner line but its own, so a banner without it names the Claude
    // Code session alone, and its Oh My Pi transcript line is one too many.
    const missing =
      label === BANNER.pi
        ? "the serve banner holds 2 transcript lines, not one"
        : `holds 0 lines starting '${field}'`;
    list.push(
      edit(`banner: no ${field} line`, missing, banner, alone),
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
      expect: (m) => {
        const id = m.head.independent.sessions.pi?.id ?? "";
        return `the banner's Oh My Pi session is ${other(id)}`;
      },
      apply: (copy) => {
        const id = manifestOf(copy).head.independent.sessions.pi?.id ?? "";
        rewrite(copy, banner, swap(`${BANNER.pi}${id}`, `${BANNER.pi}${other(id)}`));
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
      (m) => `GET /v1/sessions has no single row of session ${m.head.independent.sessions.cc?.id}`,
      "sessions-head.body",
      setJson([1, "delivery"], () => "socket")
    ),
    edit(
      "sessions: no pi row",
      (m) => `GET /v1/sessions has no single row of session ${m.head.independent.sessions.pi?.id}`,
      "sessions-head.body",
      (text) => `${JSON.stringify(JSON.parse(text).slice(1))}\n`
    ),
  ];
}

/** The banner of all three sessions (lines 14 to 16 are the Codex session's, 21 the restart line
 *  and 22 the stop line) and of a Codex session alone (lines 9 to 11 the Codex session's, 16 the
 *  stop line): each session's lines, the harness's pid, and the sessions the run requested. */
function selectionMutations(): Mutation[] {
  const [all, alone] = CODEX_BANNERS;
  const record = (name: string, ...rest: string[]) => ["sides", "codex", "banners", name, ...rest];
  const codexOf = (m: FixtureManifest) => m.codex.banners[all].sessions.codex?.id ?? "";
  const insert = (after: number, line: string) =>
    relines((lines) => [...lines.slice(0, after), line, ...lines.slice(after)]);
  const unrequested = (m: FixtureManifest) =>
    `${all}: the serve banner names Codex session ${codexOf(m)}, which the run did not request`;
  return [
    edit(
      "banner (all): the Codex session line twice",
      "holds 2 lines starting 'Codex session', not one",
      all,
      twice(14)
    ),
    edit(
      "banner (all): no CODEX_HOME line",
      "holds 0 lines starting 'CODEX_HOME', not one",
      all,
      drop(15)
    ),
    edit(
      "banner (all): CODEX_HOME before the Codex session line",
      "no single 'CODEX_HOME' line right after its 'Codex session' line",
      all,
      exchange(14, 15)
    ),
    edit(
      "banner (all): the Codex transcript line away from its session's lines",
      "no single 'transcript' line right after its 'CODEX_HOME' line",
      all,
      exchange(16, 17)
    ),
    edit(
      "banner (all): four transcript lines",
      "the serve banner holds 4 transcript lines, not three",
      all,
      insert(16, `${BANNER.transcript}x`)
    ),
    edit(
      "banner (all): no Codex lines, which the run requested",
      `${all}: the serve banner names no Codex session, and the run requested one`,
      all,
      relines((lines) => [...lines.slice(0, 13), ...lines.slice(16)])
    ),
    {
      name: "banner (all): a Codex session the run did not request",
      expect: unrequested,
      apply: (copy) => {
        rewrite(
          copy,
          MANIFEST,
          setJson(record(all, "sessions"), () => ["pi", "cc"])
        );
        for (const key of ["codexSession", "codexHome", "codexTranscript"]) {
          rewrite(copy, MANIFEST, setJson(record(all, key), gone));
        }
      },
    },
    edit(
      "selection: a record of a session the run did not request",
      `sides.codex.banners.${all} names codexSession, and its sessions do not request codex`,
      MANIFEST,
      setJson(record(all, "sessions"), () => ["pi", "cc"])
    ),
    {
      name: "banner (all): a restart line naming another pid",
      expect: (m) => {
        const pid = m.codex.banners[all].harnessPid;
        const restart = `'restart Claude Code' line names pid ${pid + 1}`;
        return `the serve banner's ${restart}, and its 'stop it with' line ${pid}`;
      },
      apply: (copy) => {
        const pid = manifestOf(copy).codex.banners[all].harnessPid;
        rewrite(copy, all, swap(`${BANNER.pid}${pid}`, `${BANNER.pid}${pid + 1}`));
      },
    },
    edit(
      "banner (Codex alone): a stop line that names no pid",
      "the serve banner's 'stop it with' line names no process id",
      alone,
      swap(`${BANNER.stop}Ctrl-C, or kill `, `${BANNER.stop}Ctrl-C, or end `)
    ),
    edit(
      "banner (Codex alone): a CLAUDE_CONFIG_DIR line",
      "holds 0 lines starting 'Claude Code session', not one",
      alone,
      insert(10, `${BANNER.config}/x`)
    ),
    {
      name: "banner (Codex alone): a restart line",
      expect: "holds 0 lines starting 'Claude Code session', not one",
      apply: (copy) => {
        const pid = manifestOf(copy).codex.banners[alone].harnessPid;
        rewrite(copy, alone, insert(15, `${BANNER.pid}${pid}`));
      },
    },
    edit(
      "banner (Codex alone): two transcript lines",
      "the serve banner holds 2 transcript lines, not one",
      alone,
      twice(11)
    ),
    edit(
      "banner (Codex alone): no session",
      `${alone}: the serve banner names no session`,
      alone,
      relines((lines) => [...lines.slice(0, 8), ...lines.slice(11)])
    ),
    {
      name: "banner (Codex alone): another Codex session",
      expect: (m) => `the banner's Codex session is ${other(codexOf(m))}`,
      apply: (copy) => {
        const id = codexOf(manifestOf(copy));
        rewrite(copy, alone, swap(`${BANNER.codex}${id}`, `${BANNER.codex}${other(id)}`));
      },
    },
    edit(
      "selection: the independent CODEX_HOME disagrees",
      `${alone}: the banner's CODEX_HOME is`,
      MANIFEST,
      setJson(record(alone, "codexHome"), (old) => `${String(old)}x`)
    ),
    edit(
      "selection: the independent Codex transcript disagrees",
      `${alone}: the banner's Codex transcript is`,
      MANIFEST,
      setJson(record(alone, "codexTranscript"), (old) => `${String(old)}x`)
    ),
    edit(
      "selection: the independent harness pid of a Codex-only run disagrees",
      (m) => {
        const pid = m.codex.banners[alone].harnessPid;
        const independent = `the independent record is ${pid + 1}`;
        return `${alone}: the banner's harness pid is ${pid}, and ${independent}`;
      },
      MANIFEST,
      setJson(record(alone, "harnessPid"), plusOne)
    ),
    {
      name: "selection: an Oh My Pi session requested beside Codex alone",
      expect: `${alone}: the serve banner names no Oh My Pi session, and the run requested one`,
      apply: (copy) => {
        const head = manifestOf(copy).head.independent.sessions.pi;
        rewrite(
          copy,
          MANIFEST,
          setJson(record(alone, "sessions"), () => ["pi", "codex"])
        );
        rewrite(copy, MANIFEST, (text) => {
          const root = JSON.parse(text);
          Object.assign(root.sides.codex.banners[alone], {
            piSession: head?.id,
            piTranscript: head?.transcript,
          });
          return `${JSON.stringify(root, null, 2)}\n`;
        });
      },
    },
    edit(
      "selection: a session requested twice",
      `sides.codex.banners.${alone}.sessions names codex twice`,
      MANIFEST,
      setJson(record(alone, "sessions"), () => ["codex", "codex"])
    ),
    edit(
      "selection: a session the harness cannot start",
      `sides.codex.banners.${alone}.sessions names "bogus", no session`,
      MANIFEST,
      setJson(record(alone, "sessions"), () => ["codex", "bogus"])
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
    ...selectionMutations(),
    ...healthzMutations(),
  ];
}
