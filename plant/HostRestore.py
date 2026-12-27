"""Host- and contracts-side faults moved out of MergedView.UNPLANTED.

Checks covered:
- ts-v-merged-view (3 faults: copied-again handled copy answered as new,
  role copy without source place treated as loss, headerless registration marker accepted)
- ts-v-restore-move (8 faults covering the 6 unplanted items: event-id key,
  process-only records, count-evicted records, NATS-restored records,
  premature pruning, record-before-effect, lost-marker fallback, unverified delivery)
"""

FAULTS = [
    # =========================================================================
    # ts-v-merged-view
    # =========================================================================
    {
        "check": "ts-v-merged-view",
        "case": "markerless forced restart case 4 (first run)",
        "named": "one that answers a copied-again handled copy as a new message shows the agent a publication twice",
        "edits": [
            (
                "../../test/native/host-stand-in.ts",
                """    if (kept[key] !== undefined) {
      writeFileSync(recordFile, JSON.stringify(record));
      return answer("already-applied");
    }""",
                """    if (item === "gap" && kept[key] !== undefined) {
      writeFileSync(recordFile, JSON.stringify(record));
      return answer("already-applied");
    }""",
            ),
        ],
        "test": "merged-view-restore",
        "rows": r"\(4\) first run",
    },
    {
        "check": "ts-v-merged-view",
        "case": "library-clause case 7 (ordinary restart after a role message)",
        "named": "one that takes a role copy without a source place for a loss",
        "edits": [
            (
                "../../test/native/host-stand-in.ts",
                """    handle: (copy: NativeCopy) =>
      apply("copy", copy.session, copy.publicationDigest, copy.replay, copy.source),""",
                """    handle: (copy: NativeCopy) => {
      if (copy.source === undefined) {
        event({
          item: "source",
          session: copy.session,
          key: copy.publicationDigest,
          step: "told",
          recorded: false,
        });
      }
      return apply("copy", copy.session, copy.publicationDigest, copy.replay, copy.source);
    },""",
            ),
        ],
        "test": "roles-retention",
        "rows": r"a start after session mail and then role mail tells the host",
    },
    {
        "check": "ts-v-merged-view",
        "case": "registration marker cases (marker without Envoy-Source-Stream-Id and Envoy-Source-Seq)",
        "named": "the decoders refuse the marker without the two headers",
        "edits": [
            (
                "../../../contracts/src/envoy-native-frames.ts",
                """  if (marker === "registration") {
    forbid(map, GAP_HEADERS);
    const sourceStreamId = requiredValue(map, SOURCE_STREAM_ID_HEADER, isStreamId);
    const seq = requiredSequence(map, SOURCE_SEQ_HEADER);
    if (seq < 1n) refuse("invalid_header", SOURCE_SEQ_HEADER);
    return { type: "marker", marker, marker_source: { stream_id: sourceStreamId, seq } };
  }""",
                """  if (marker === "registration") {
    forbid(map, GAP_HEADERS);
    const sourceStreamId = map.get(SOURCE_STREAM_ID_HEADER) ?? streamId;
    const rawSeq = map.get(SOURCE_SEQ_HEADER);
    const seq = rawSeq === undefined ? 1n : requiredSequence(map, SOURCE_SEQ_HEADER);
    if (seq < 1n) refuse("invalid_header", SOURCE_SEQ_HEADER);
    return { type: "marker", marker, marker_source: { stream_id: sourceStreamId, seq } };
  }""",
            ),
        ],
        "test": "session-positions",
        "rows": r"after restart a registration marker without its source headers is refused by the decoder",
    },
    # =========================================================================
    # ts-v-restore-move
    # =========================================================================
    {
        "check": "ts-v-restore-move",
        "case": "distinct publications of one event (event-id key)",
        "named": "event-id key",
        "edits": [
            (
                "../../test/native/host-stand-in.ts",
                """    handle: (copy: NativeCopy) =>
      apply("copy", copy.session, copy.publicationDigest, copy.replay, copy.source),""",
                """    handle: (copy: NativeCopy) => {
      let key = copy.publicationDigest;
      try {
        const parsed = JSON.parse(new TextDecoder().decode(copy.envelope)) as {
          event_id?: string;
        };
        if (typeof parsed.event_id === "string" && parsed.event_id !== "") key = parsed.event_id;
      } catch {}
      return apply("copy", copy.session, key, copy.replay, copy.source);
    },""",
            ),
        ],
        "test": "session-restore",
        "rows": r"distinct publications of one event are each delivered",
    },
    {
        "check": "ts-v-restore-move",
        "case": "durable host record across restart (process-only records)",
        "named": "process-only records",
        "edits": [
            (
                "../../test/native/host-stand-in.ts",
                """  const readRecord = (): HostRecord => JSON.parse(readOr(recordFile, '{"sessions":{}}'));
  const readMarkers = (): string[] => JSON.parse(readOr(markersFile, "[]"));""",
                """  const memoryRecord: HostRecord = { sessions: {} };
  const memoryMarkers: string[] = [];
  const readRecord = (): HostRecord => memoryRecord;
  const readMarkers = (): string[] => memoryMarkers;""",
            ),
            (
                "../../test/native/host-stand-in.ts",
                """      record.sessions[session] = entries;
      writeFileSync(markersFile, JSON.stringify([...markers, session]));""",
                """      record.sessions[session] = entries;
      memoryMarkers.push(session);
      writeFileSync(markersFile, JSON.stringify([...markers, session]));""",
            ),
        ],
        "test": "session-restore",
        "rows": r"a copy stored at hour 0 and handled at hour 70 stays recorded",
    },
    {
        "check": "ts-v-restore-move",
        "case": "no count eviction (count-evicted records)",
        "named": "count-evicted records",
        "edits": [
            (
                "../../test/native/host-stand-in.ts",
                """    kept[key] = now();
    writeFileSync(recordFile, JSON.stringify(record));""",
                """    kept[key] = now();
    if (item === "copy") {
      const keys = Object.keys(kept);
      while (keys.length > 20) delete kept[keys.shift() as string];
    }
    writeFileSync(recordFile, JSON.stringify(record));""",
            ),
        ],
        "test": "session-restore",
        "rows": r"a retry 72 hours after handling is answered already-applied.*ahead of",
    },
    {
        "check": "ts-v-restore-move",
        "case": "durable host record outside NATS restore domain (NATS-restored records)",
        "named": "NATS-restored records",
        "edits": [
            (
                "../../test/native/host-stand-in.ts",
                """  let away = false;""",
                """  let away = false;
  let lastStream: string | undefined;""",
            ),
            (
                "../../test/native/host-stand-in.ts",
                """    handle: (copy: NativeCopy) =>
      apply("copy", copy.session, copy.publicationDigest, copy.replay, copy.source),""",
                """    handle: (copy: NativeCopy) => {
      const sid = copy.mailbox.mailboxStreamId;
      if (lastStream !== undefined && lastStream !== sid) {
        const record = readRecord();
        delete record.sessions[copy.session];
        writeFileSync(recordFile, JSON.stringify(record));
        writeFileSync(
          markersFile,
          JSON.stringify(readMarkers().filter((marker) => marker !== copy.session))
        );
      }
      lastStream = sid;
      return apply("copy", copy.session, copy.publicationDigest, copy.replay, copy.source);
    },""",
            ),
        ],
        "test": "session-restore",
        "rows": r"a restore that loses a handled copy brings its retry at a reused sequence",
    },
    {
        "check": "ts-v-restore-move",
        "case": "72-hour retention plus declared clock margin (premature pruning)",
        "named": "premature pruning",
        "edits": [
            (
                "../../test/native/host-stand-in.ts",
                """  const retentionMs = HOST_RETENTION_BASE_MS + clockMarginMs;""",
                """  const retentionMs = HOST_RETENTION_BASE_MS;""",
            ),
        ],
        "test": "session-restore",
        "rows": r"a retry 72 hours after handling is answered already-applied.*ahead of",
    },
    {
        "check": "ts-v-restore-move",
        "case": "host crashes before effect, between effect and record, and after record (record-before-effect)",
        "named": "record-before-effect",
        "edits": [
            (
                "../../test/native/host-stand-in.ts",
                """    crashIf("before-effect", base);
    event({ ...base, step: "effect" });
    crashIf("after-effect-before-record", base);
    kept[key] = now();
    writeFileSync(recordFile, JSON.stringify(record));
    event({ ...base, step: "recorded" });
    crashIf("after-record-before-receipt", base);
    return answer("applied");""",
                """    kept[key] = now();
    writeFileSync(recordFile, JSON.stringify(record));
    event({ ...base, step: "recorded" });
    crashIf("before-effect", base);
    event({ ...base, step: "effect" });
    crashIf("after-effect-before-record", base);
    crashIf("after-record-before-receipt", base);
    return answer("applied");""",
            ),
        ],
        "test": "session-restore",
        "rows": r"a host crash before its effect, between effect and record, and after its record",
    },
    {
        "check": "ts-v-restore-move",
        "case": "lost initialized-session record with retained marker (lost-marker fallback)",
        "named": "lost-marker fallback",
        "edits": [
            (
                "../../test/native/host-stand-in.ts",
                """      if (markers.includes(session)) {
        writeFileSync(recordFile, JSON.stringify(record));
        return answer("wait");
      }""",
                """      if (false && markers.includes(session)) {
        writeFileSync(recordFile, JSON.stringify(record));
        return answer("wait");
      }""",
            ),
        ],
        "test": "session-restore",
        "rows": r"while the authority is away, and while the initialized record is lost",
    },
    {
        "check": "ts-v-restore-move",
        "case": "authority outage waits without delivering (unverified delivery)",
        "named": "unverified delivery",
        "edits": [
            (
                "../../test/native/host-stand-in.ts",
                """    if (away || waitingOn !== undefined) return answer("wait");""",
                """    if (waitingOn !== undefined) return answer("wait");""",
            ),
        ],
        "test": "session-restore",
        "rows": r"while the authority is away, and while the initialized record is lost",
    },
]

UNPLANTED = []

UNTESTED = []
