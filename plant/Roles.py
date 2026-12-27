# Faults to plant for ts-v-frame-identity and ts-v-role-retention. README.md holds the format.
# In "case", "parent case" is a case of INFRA-8634 v51's libs-v-role-retention, "case" one of
# INFRA-9025's own, and "INFRA-7053 case 10" the one that INFRA-9025 takes from there.

IDENTITY = "ts-v-frame-identity"
ROLES = "ts-v-role-retention"
SESSION_IDENTITY = "session-frame-identity"
RETENTION = "roles-retention"
MAILBOXES = "roles-mailboxes"

# ---- source text that several faults edit ----

OTHER_IDENTITY = """    if (frame.mailbox_stream_id !== this.held) {
      if (buffered.arrival >= this.decidedBefore) return false;
      out.push(this.drop("other_identity"));
      return true;
    }
"""
HEADERS = """    const headers = message.headers;
    if (headers === undefined || headers.length === 0) return [this.drop("not_a_frame")];
"""
REPORT_GAP = """    if (!(await this.tellGap(report))) return "wait";
    if (report.mailbox !== "role") {
"""
RECEIPT_LOST = """        case "lost":
          this.recover(queue);
          return;
        case "no_responders":
          // Nothing took the receipt, so the same one goes again after the interval.
"""
RECEIPT_SUCCESS = """      case "success":
        this.counts.completed += 1;
"""
HOST_RECORD_KEY = "    recordKey: identity.digest,\n"
SCALAR_REPORT = '      report: { ...place, identity: { form: "scalar", digest, coveredSeq }, recordKey: digest },\n'
RANGE_REPORT = '        report: { ...place, identity: { form: "range", digest, from, through }, recordKey: digest },\n'
REPLACED_POSITIONS = """      mailbox.committed = 0n;
      mailbox.head = 0n;
      mailbox.floor = 0n;
"""
REPLACED_OWES = """      mailbox.through = 0n;
      mailbox.owed = true;
    }
    this.settle(out);
"""
READ_ENDS = """      if (answer.frames === 0 && answer.last_seq <= position && position >= mailbox.through) {
        mailbox.owed = false;
      }
"""
PAGE_WHOLE = '    if (answer !== undefined && answer.outcome !== "unavailable" && arrived === answer.frames) {\n'
ARRIVED = "    const arrived = new Set(read.frames.map((item) => item.accepted.frame.sequence)).size;\n"
UNAVAILABLE = """      this.endRead(mailbox, undefined);
      mailbox.owed = true;
      mailbox.retry = answer.request;
      const out: RoleDecision[] = [
        { type: "retry_read", request: answer.request, afterMs: answer.retry_after_ms },
      ];
      this.settle(out);
"""
DECODED_ANSWER = "        return { value: decodeRoleCatchupAnswer(wireText(message.data), request) };\n"
DISCARD_LIVE = """      this.owe(latest, latest.waiting.pop() as FrameItem);
      out.push(this.drop("reserve_full"));
"""
WANTS = "(mailbox.owed || mailbox.waiting.length > 0 || mailbox.head < mailbox.through)"
CLAIM = "    const claim = decodeRoleClaimAnswer(claimAnswer);\n"
HOLD_ROLE = "    if (held === undefined || this.stopped || this.receipts === undefined) return;\n"

# ---- the bodies of faults that differ in one condition ----

HANDLE_GAP = """      const { session, subject, mailboxStreamId, identity } = report;
      const sequence = identity.form === "scalar" ? identity.coveredSeq : identity.through;
      const answer = await this.callHost(() =>
        this.host.handle({
          session,
          publicationDigest: identity.digest,
          origin: { subject, project: "" },
          envelope: new Uint8Array(),
          mailbox: { subject, sequence, mailboxStreamId },
          storedAtNs: 0n,
          replay: false,
        })
      );
      if (answer === "wait") return "wait";
"""
OWN_GRANT = """      return {
        role,
        claim: {
          protocol: 1,
          outcome: "granted",
          holder: { session: this.session, client_instance_id: this.clientInstanceId },
          holder_generation: 1,
          holder_epoch: 1,
          projects: { INFRA: { handled_position: 0, expiry_floor: 0 } },
        },
      };
"""
UNKNOWN_BODY = (
    'JSON.parse(typeof claimAnswer === "string" ? claimAnswer : new TextDecoder().decode(claimAnswer))'
)
# The read ends once an answer's last_seq reaches the highest sequence known when it started.
ENDS_AT_ITS_FIRST_TAIL = [
    (
        "roles.ts",
        "    mailbox.read = { request, head: request.position, frames: [] };\n",
        """    mailbox.read = { request, head: request.position, frames: [] };
    const from = mailbox as Mailbox & { tail?: bigint };
    from.tail ??= mailbox.waiting.reduce(
      (top, item) => maxOf(top, item.accepted.frame.sequence),
      mailbox.through
    );
""",
    ),
    (
        "roles.ts",
        """    this.endRead(mailbox, answer);
    const out: RoleDecision[] = [];
    this.drain(mailbox, out);
""",
        """    this.endRead(mailbox, answer);
    const out: RoleDecision[] = [];
    this.drain(mailbox, out);
    const from = mailbox as Mailbox & { tail?: bigint };
    if (from.tail !== undefined && answer.last_seq >= from.tail) {
      from.tail = undefined;
      mailbox.owed = false;
      mailbox.through = 0n;
    }
""",
    ),
]

FAULTS = [
    # ================ ts-v-frame-identity ================
    {
        "check": IDENTITY,
        "case": "case 3",
        "named": "A mutant that keeps the old identity until a marker or a reconnect delivers the later copy first and fails the order assertion.",
        "edits": [
            ("frame-acceptance.ts", OTHER_IDENTITY, ""),
            (
                "frame-acceptance.ts",
                "    const identity = result.mailbox_stream_id;\n",
                "    const identity = this.held ?? result.mailbox_stream_id;\n",
            ),
        ],
        "test": SESSION_IDENTITY,
        "rows": r"\(3\) a replaced ENVOY_MAILBOXES",
    },
    {
        "check": IDENTITY,
        "case": "cases 1 and 2",
        "named": "A mutant that uses sequence before the tail response fails cases 1 and 2.",
        "edits": [
            (
                "frame-acceptance.ts",
                """    if (this.held === undefined) return false;
    if (frame.mailbox_stream_id !== this.held) {
""",
                "    if (this.held !== undefined && frame.mailbox_stream_id !== this.held) {\n",
            )
        ],
        "test": SESSION_IDENTITY,
        "rows": r"\((1|2)\) ",
    },
    {
        "check": IDENTITY,
        "case": "case 4 (planted from the activation point on: with no catch-up frame at all no context activates, and every row fails)",
        "named": "A mutant that requires only republish headers drops the contract-header service frames.",
        "edits": [
            (
                "frame-acceptance.ts",
                "    const frame = decoded.value;\n",
                """    const frame = decoded.value;
    if (!this.merged && !headers.some(([name]) => name === "Nats-TTL")) {
      return [this.drop("missing_header", "Nats-TTL")];
    }
""",
            )
        ],
        "test": SESSION_IDENTITY,
        "rows": r"\(4a\)",
    },
    {
        "check": IDENTITY,
        "case": "case 4, no Envoy-Frame",
        "named": "A mutant that accepts a service frame without Envoy-Frame or Nats-Last-Sequence fails case 4.",
        "edits": [
            (
                "frame-acceptance.ts",
                HEADERS,
                """    const sent = message.headers;
    if (sent === undefined || sent.length === 0) return [this.drop("not_a_frame")];
    const asked = sent.find(([name]) => name === FRAME_REQUEST_HEADER)?.[1];
    const headers: NativeHeaders =
      asked === undefined || sent.some(([name]) => name === "Envoy-Frame")
        ? sent
        : [...sent, ["Envoy-Frame", asked.includes(".") ? "role" : "catchup"]];
""",
            )
        ],
        "test": SESSION_IDENTITY,
        "rows": r"\(4a\)",
    },
    {
        "check": IDENTITY,
        "case": "case 4, no Nats-Last-Sequence",
        "named": "A mutant that accepts a service frame without Envoy-Frame or Nats-Last-Sequence fails case 4.",
        "edits": [
            (
                "frame-acceptance.ts",
                HEADERS,
                """    const sent = message.headers;
    if (sent === undefined || sent.length === 0) return [this.drop("not_a_frame")];
    const service = sent.some(([name]) => name === "Envoy-Frame");
    const headers: NativeHeaders =
      !service || sent.some(([name]) => name === "Nats-Last-Sequence")
        ? sent
        : [
            ...sent,
            [
              "Nats-Last-Sequence",
              sent.find(([name]) => name === "Envoy-Role-Predecessor")?.[1] ??
                String(this.attempt?.last ?? 0n),
            ],
          ];
""",
            )
        ],
        "test": SESSION_IDENTITY,
        "rows": r"\(4a\)",
    },
    {
        "check": IDENTITY,
        "case": "case 5",
        "named": "A mutant that waits for a new identity after a confirming answer blocks the valid frames or repeats the tail read and fails case 5.",
        "edits": [
            (
                "frame-acceptance.ts",
                OTHER_IDENTITY,
                """    if (frame.mailbox_stream_id !== this.held) {
      if (buffered.arrival >= this.decidedBefore) return false;
      this.held = undefined;
      this.tailOwed = true;
      return false;
    }
""",
            )
        ],
        "test": SESSION_IDENTITY,
        "rows": r"\(5\) a frame naming an identity",
    },
    {
        "check": IDENTITY,
        "case": "case 6",
        "named": "A mutant that chains role frames by sending order gives 30 to the host first and fails case 6.",
        "edits": [
            (
                "roles.ts",
                "    if (predecessor > head || frame.sequence <= mailbox.floor) return false;\n",
                "    if (frame.sequence <= mailbox.floor) return false;\n",
            )
        ],
        "test": SESSION_IDENTITY,
        "rows": r"\(6\) role copies 20 and 30",
    },
    # ================ ts-v-role-retention, parent cases 1 to 9 ================
    {
        "check": ROLES,
        "case": "parent cases 1 and 7, in place of the gap report",
        "named": "A mutant that reports a gap as a handled message, or writes a handled-message record for 20 or 25, fails the gap assertion.",
        "edits": [
            (
                "session.ts",
                REPORT_GAP,
                '    if (report.mailbox === "role") {\n'
                + HANDLE_GAP
                + '      return "done";\n    }\n'
                + REPORT_GAP,
            )
        ],
        "test": RETENTION,
        "rows": r"\((1|7)\) ",
    },
    {
        "check": ROLES,
        "case": "parent cases 1 and 7, beside the gap report",
        "named": "A mutant that reports a gap as a handled message, or writes a handled-message record for 20 or 25, fails the gap assertion.",
        "edits": [
            (
                "session.ts",
                REPORT_GAP,
                """    if (!(await this.tellGap(report))) return "wait";
    if (report.mailbox === "role") {
"""
                + HANDLE_GAP
                + """    }
    if (report.mailbox !== "role") {
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\((1|7)\) ",
    },
    {
        "check": ROLES,
        "case": "parent case 2",
        "named": "A mutant that keys a reported gap with its kind shows 20 twice and fails case 2.",
        "edits": [
            ("host.ts", HOST_RECORD_KEY, "    recordKey: `${gap.kind} ${identity.digest}`,\n"),
            (
                "roles.ts",
                SCALAR_REPORT,
                SCALAR_REPORT.replace("recordKey: digest", "recordKey: `${gap.kind} ${digest}`"),
            ),
        ],
        "test": RETENTION,
        "rows": r"\(2\) 20's gap sent live as expired",
    },
    {
        "check": ROLES,
        "case": "parent case 1, after a retry",
        "named": "A mutant that drops the pending receipt after a retry, a lost answer or a reconnect, or sends receipt 40 while 30 is pending, fails cases 1 to 4.",
        "edits": [
            (
                "receipts.ts",
                """        this.counts.retried += 1;
        this.after(queue, answer.retry_after_ms, () => this.send(queue));
""",
                """        this.counts.retried += 1;
        queue.receipts.shift();
        this.send(queue);
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(1\) copy 30",
    },
    {
        "check": ROLES,
        "case": "parent case 3, after a lost answer",
        "named": "A mutant that drops the pending receipt after a retry, a lost answer or a reconnect, or sends receipt 40 while 30 is pending, fails cases 1 to 4.",
        "edits": [
            (
                "receipts.ts",
                RECEIPT_LOST,
                RECEIPT_LOST.replace(
                    "          this.recover(queue);\n",
                    "          queue.receipts.shift();\n          this.send(queue);\n",
                ),
            )
        ],
        "test": RETENTION,
        "rows": r"\(3\) receipt 30",
    },
    {
        "check": ROLES,
        "case": "parent case 4, after a reconnect",
        "named": "A mutant that drops the pending receipt after a retry, a lost answer or a reconnect, or sends receipt 40 while 30 is pending, fails cases 1 to 4.",
        "edits": [
            (
                "receipts.ts",
                '      if (queue.step === "answer" || queue.step === "lease") this.recover(queue);\n',
                """      if (queue.step === "answer" || queue.step === "lease") {
        queue.receipts.shift();
        this.send(queue);
      }
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(4\) the connection drops",
    },
    {
        "check": ROLES,
        "case": "parent case 1, receipt 40 while 30 is pending",
        "named": "A mutant that drops the pending receipt after a retry, a lost answer or a reconnect, or sends receipt 40 while 30 is pending, fails cases 1 to 4.",
        "edits": [
            (
                "receipts.ts",
                '    if (queue.step === "idle") this.send(queue);\n',
                """    if (queue.step === "idle") this.send(queue);
    else {
      const { project, role, pair } = queue.hold;
      void this.transport.receipt({ role, project, receipt_seq: seq, ...pair });
    }
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(1\) copy 30",
    },
    {
        "check": ROLES,
        "case": "parent case 3, recovers only on a reconnect",
        "named": "A mutant that recovers only on a reconnect, or cannot decode and complete the successful no-op resend, leaves receipt 30 pending on the live connection and fails case 3.",
        "edits": [
            (
                "receipts.ts",
                RECEIPT_LOST,
                RECEIPT_LOST.replace("          this.recover(queue);\n", ""),
            )
        ],
        "test": RETENTION,
        "rows": r"\(3\) receipt 30",
    },
    {
        "check": ROLES,
        "case": "parent case 3, a success to a receipt sent again after a lease read completes nothing",
        "named": "A mutant that recovers only on a reconnect, or cannot decode and complete the successful no-op resend, leaves receipt 30 pending on the live connection and fails case 3.",
        "edits": [
            (
                "receipts.ts",
                RECEIPT_SUCCESS,
                """      case "success":
        if (this.counts.lease_reads > 0) return;
        this.counts.completed += 1;
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(3\) receipt 30",
    },
    {
        "check": ROLES,
        "case": "parent case 3, position 40",
        "named": "A mutant that completes success only when its position equals the receipt sequence fails the position-40 variant of case 3.",
        "edits": [
            (
                "receipts.ts",
                RECEIPT_SUCCESS,
                """      case "success":
        if (answer.position !== answer.receipt_seq) return;
        this.counts.completed += 1;
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(3, position 40\)",
    },
    {
        "check": ROLES,
        "case": "parent case 5, at the refusal",
        "named": "A mutant that keeps the old pair's queue, or lets the old success release the replacement queue while its receipt 30 is pending, fails case 5.",
        "edits": [
            (
                "receipts.ts",
                """      case "refused":
        this.end(queue);
""",
                """      case "refused":
        this.next(queue, "idle");
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(5\) a refusal for the old pair",
    },
    {
        "check": ROLES,
        "case": "parent case 5, at the newer claim",
        "named": "A mutant that keeps the old pair's queue, or lets the old success release the replacement queue while its receipt 30 is pending, fails case 5.",
        "edits": [("receipts.ts", "    if (queue !== undefined) this.end(queue);\n", "")],
        "test": RETENTION,
        "rows": r"\(5, new claim\) a receipt whose retry comes due",
    },
    {
        "check": ROLES,
        "case": "parent case 5, the old success",
        "named": "A mutant that keeps the old pair's queue, or lets the old success release the replacement queue while its receipt 30 is pending, fails case 5.",
        "edits": [
            (
                "inbox.ts",
                """      this.drops.no_pending_request += 1;
      return;
""",
                """      this.drops.no_pending_request += 1;
      for (const [other, waiting] of this.pending) {
        const late = waiting.read(message);
        if ("drop" in late) continue;
        this.pending.delete(other);
        waiting.settle({ type: "answer", value: late.value });
        return;
      }
      return;
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(5\) a refusal for the old pair",
    },
    {
        "check": ROLES,
        "case": "parent case 6",
        "named": "A mutant that filters gap evidence by the committed position drops the gap and fails case 6.",
        "edits": [
            (
                "roles.ts",
                "      const { gap } = accepted.frame.item;\n",
                """      const { gap } = accepted.frame.item;
      const evidence = (gap.form === "range" ? gap.through : gap.covered_seq) as bigint;
      if (evidence <= mailbox.committed) {
        out.push(this.drop("repeat"));
        return true;
      }
""",
            ),
            (
                "roles.ts",
                "      for (const gap of answer.gaps) {\n",
                """      for (const gap of answer.gaps) {
        const evidence = (gap.form === "range" ? gap.through : gap.covered_seq) as bigint;
        if (evidence <= mailbox.committed) continue;
""",
            ),
        ],
        "test": RETENTION,
        "rows": r"\(6\) after a reconnect",
    },
    {
        "check": ROLES,
        "case": "parent case 7",
        "named": "A mutant that waits for a handled receipt of the marker never releases 30 and fails case 7.",
        "edits": [
            (
                "roles.ts",
                "      if (predecessor <= next) next = maxOf(next, frame.sequence);\n",
                "      if (range && predecessor <= next) next = maxOf(next, frame.sequence);\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(7\) a gap marker 25",
    },
    {
        "check": ROLES,
        "case": "parent case 8, second run",
        "named": "A mutant that keys a descriptor by its from alone answers already-applied for (10, 35] and fails case 8.",
        "edits": [
            (
                "host.ts",
                HOST_RECORD_KEY,
                """    recordKey:
      identity.form === "range"
        ? `${frame.subject} ${frame.mailbox_stream_id} ${identity.from}`
        : identity.digest,
""",
            ),
            (
                "roles.ts",
                RANGE_REPORT,
                RANGE_REPORT.replace(
                    "recordKey: digest", "recordKey: `${subject} ${mailboxStreamId} ${from}`"
                ),
            ),
        ],
        "test": RETENTION,
        "rows": r"\(8, (reconnect|read)\)",
    },
    {
        "check": ROLES,
        "case": "parent case 8",
        "named": "A mutant that waits for a stored or handled copy 30 or 35 never releases 40 and fails case 8.",
        "edits": [
            (
                "roles.ts",
                "      let next = range ? maxOf(head, gap.through as bigint) : head;\n",
                "      let next = head;\n",
            ),
            ("roles.ts", "        passes: through,\n", "        passes: from,\n"),
        ],
        "test": RETENTION,
        "rows": r"\(8\) decided copies",
    },
    {
        "check": ROLES,
        "case": "parent case 8",
        "named": "A mutant that counts a descriptor as handled progress fails case 8.",
        "edits": [
            (
                "session.ts",
                REPORT_GAP,
                """    if (!(await this.tellGap(report))) return "wait";
    if (report.mailbox === "role" && report.identity.form === "range") {
      const hold = this.roles
        .holdsOf()
        .find((each) => roleMailboxSubject(each.project, each.role) === report.subject);
      if (hold !== undefined) this.receipts?.enqueue(hold, report.identity.through);
    }
    if (report.mailbox !== "role") {
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(8\) decided copies",
    },
    {
        "check": ROLES,
        "case": "parent case 9",
        "named": "A mutant that keeps a recorded descriptor's interval across the identity change drops copy 32 and fails case 9",
        "edits": [
            (
                "roles.ts",
                REPLACED_POSITIONS,
                "      mailbox.committed = 0n;\n      mailbox.floor = 0n;\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(9\) after a restore",
    },
    {
        "check": ROLES,
        "case": "parent case 9",
        "named": "one that waits for the old predecessor 35 never releases 32 and fails case 9",
        "edits": [
            (
                "roles.ts",
                REPLACED_POSITIONS,
                """      mailbox.committed = 0n;
      mailbox.floor = mailbox.head;
      mailbox.head = 0n;
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(9\) after a restore",
    },
    # ================ ts-v-role-retention, parent cases 10 to 15 ================
    {
        "check": ROLES,
        "case": "parent cases 10 and 11",
        "named": "A library that ends such a read after its first page fails 10 and 11",
        "edits": [("roles.ts", READ_ENDS, "      mailbox.owed = false;\n")],
        "test": RETENTION,
        "rows": r"\(role lane, 1[01]\)",
    },
    {
        "check": ROLES,
        "case": "parent cases 10 (the reconnect) and 11 (the new identity)",
        "named": "so does one that sends no role read after a reconnect or a new identity",
        "edits": [
            (
                "roles.ts",
                """      mailbox.answeredFrom = undefined;
      mailbox.owed = true;
""",
                "      mailbox.answeredFrom = undefined;\n",
            ),
            (
                "roles.ts",
                REPLACED_OWES,
                REPLACED_OWES.replace("      mailbox.owed = true;\n", ""),
            ),
        ],
        "test": RETENTION,
        "rows": r"\(role lane, 1[01]\)",
    },
    {
        "check": ROLES,
        "case": "parent case 10",
        "named": "one that ends the read at an unavailable answer",
        "edits": [
            (
                "roles.ts",
                UNAVAILABLE,
                """      this.endRead(mailbox, undefined);
      mailbox.owed = false;
      const out: RoleDecision[] = [];
      this.settle(out);
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(role lane, 10\)",
    },
    {
        "check": ROLES,
        "case": "parent case 10 (also the vectors' \"A success-only decoder\")",
        "named": "uses today's success-only decoder that drops the refusal until the answer timeout",
        "edits": [
            (
                "role-catchup.ts",
                DECODED_ANSWER,
                """        const answer = decodeRoleCatchupAnswer(wireText(message.data), request);
        return answer.outcome === "unavailable" ? { drop: "undecodable_answer" } : { value: answer };
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(role lane, 10\)",
    },
    {
        "check": ROLES,
        "case": "parent case 10",
        "named": "lets a stale request-id answer affect the pending read",
        "edits": [
            (
                "role-catchup.ts",
                DECODED_ANSWER,
                """        const text = wireText(message.data);
        const named = JSON.parse(text).request;
        const answer = decodeRoleCatchupAnswer(text, { ...request, request: named });
        return { value: { ...answer, request: request.request } };
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(role lane, 10\)|\(role unavailable, stale request\)",
    },
    {
        "check": ROLES,
        "case": "parent case 10, the long interval",
        "named": "truncates the total retry delay to one timer arm",
        "edits": [
            (
                "session.ts",
                """        if (retryAfterMs > arm) this.later(true, run, retryAfterMs - arm);
        else run();
""",
                "        run();\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(role unavailable, above timer ceiling\)",
    },
    {
        "check": ROLES,
        "case": "parent case 10, the long interval",
        "named": "arms a timer beyond its runtime bound",
        "edits": [
            (
                "session.ts",
                """      const arm = Math.min(retryAfterMs, NATIVE_TIMER_MAX_MS);
      this.after(arm, () => {
        if (retryAfterMs > arm) this.later(true, run, retryAfterMs - arm);
        else run();
      });
""",
                """      const cancel = this.clock.setTimer(retryAfterMs, () => {
        this.timers.delete(cancel);
        if (!this.stopped) run();
      });
      this.timers.add(cancel);
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(role unavailable, above timer ceiling\)",
    },
    {
        "check": ROLES,
        "case": "parent case 10, the failed second page",
        "named": "releases frames or gaps from an unavailable attempt",
        "edits": [
            (
                "roles.ts",
                UNAVAILABLE,
                """      const staged = (mailbox.read as NonNullable<Mailbox["read"]>).frames.splice(0);
      this.endRead(mailbox, undefined);
      mailbox.chain.push(...staged);
      mailbox.owed = true;
      mailbox.retry = answer.request;
      const out: RoleDecision[] = [
        { type: "retry_read", request: answer.request, afterMs: answer.retry_after_ms },
      ];
      this.drain(mailbox, out);
      this.settle(out);
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(role unavailable, staged page\)",
    },
    {
        "check": ROLES,
        "case": "parent case 10, the failed second page",
        "named": "resets the released head to the committed position on that answer",
        "edits": [
            (
                "roles.ts",
                UNAVAILABLE,
                UNAVAILABLE.replace(
                    "      mailbox.owed = true;\n",
                    "      mailbox.head = mailbox.committed;\n      mailbox.owed = true;\n",
                ),
            )
        ],
        "test": RETENTION,
        "rows": r"\(role unavailable, staged page\)",
    },
    {
        "check": ROLES,
        "case": "parent case 12, the owed read",
        "named": "one that drops the owed read, or the page in progress alone, when the identity changes fails 12",
        "edits": [
            (
                "roles.ts",
                REPLACED_OWES,
                REPLACED_OWES.replace("mailbox.owed = true", "mailbox.owed = false"),
            )
        ],
        "test": RETENTION,
        "rows": r"\(role lane, (12|identity back)\)",
    },
    {
        "check": ROLES,
        "case": "parent case 12, the page in progress alone (read as: its frames are dropped, and the read goes on after them)",
        "named": "one that drops the owed read, or the page in progress alone, when the identity changes fails 12",
        "edits": [
            (
                "roles.ts",
                REPLACED_POSITIONS,
                """      mailbox.committed = 0n;
      mailbox.head = mailbox.read?.head ?? 0n;
      mailbox.floor = 0n;
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(role lane, (12|identity back)\)",
    },
    {
        "check": ROLES,
        "case": "parent case 13",
        "named": "one that ends the read at a page with no frame, whatever its last_seq, fails 13",
        "edits": [
            (
                "roles.ts",
                "      if (answer.frames === 0 && answer.last_seq <= position && position >= mailbox.through) {\n",
                "      if (answer.frames === 0) {\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(role lane, 13\)",
    },
    {
        "check": ROLES,
        "case": "parent case 13",
        "named": "one that leaves a marker's frame out of its count never releases the second page in 13",
        "edits": [
            (
                "roles.ts",
                ARRIVED,
                """    const arrived = new Set(
      read.frames
        .filter((item) => isAcceptedCopy(item.accepted))
        .map((item) => item.accepted.frame.sequence)
    ).size;
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(role lane, 13\)",
    },
    {
        "check": ROLES,
        "case": "parent case 14",
        "named": "one that takes a page none of whose frames arrived as a page of gaps alone skips the 40 copies in 14",
        "edits": [
            (
                "roles.ts",
                PAGE_WHOLE,
                PAGE_WHOLE.replace(
                    "arrived === answer.frames", "(arrived === answer.frames || arrived === 0)"
                ),
            )
        ],
        "test": RETENTION,
        "rows": r"\(role lane, 14\)",
    },
    {
        "check": ROLES,
        "case": "parent case 15",
        "named": "one that counts a frame of an earlier attempt, and one that asks again only where no frame of a page arrived, each skip the hundredth copy in 15",
        "edits": [
            (
                "roles.ts",
                """      if (read === undefined || frame.catchup_request_id !== read.request.request) {
        return [this.drop("stale_read")];
""",
                """      if (read === undefined || frame.catchup_request_id !== read.request.request) {
        const pending = read as { earlier?: number } | undefined;
        if (pending !== undefined) pending.earlier = (pending.earlier ?? 0) + 1;
        return [this.drop("stale_read")];
""",
            ),
            (
                "roles.ts",
                ARRIVED,
                """    const arrived =
      new Set(read.frames.map((item) => item.accepted.frame.sequence)).size +
      ((read as { earlier?: number }).earlier ?? 0);
""",
            ),
        ],
        "test": RETENTION,
        "rows": r"\(role lane, 15\)",
    },
    {
        "check": ROLES,
        "case": "parent case 15",
        "named": "one that asks again only where no frame of a page arrived",
        "edits": [
            (
                "roles.ts",
                PAGE_WHOLE,
                PAGE_WHOLE.replace(
                    "arrived === answer.frames", "(arrived === answer.frames || arrived > 0)"
                ),
            )
        ],
        "test": RETENTION,
        "rows": r"\(role lane, 15\)",
    },
    # ---- the role-answer decoder, as a decoder of the library's own in front of the contracts' ----
    {
        "check": ROLES,
        "case": "shared role-answer vectors, mixed forms",
        "named": "a decoder that accepts mixed forms, unknown outcomes or invalid intervals each fail their vector or case 10",
        "edits": [
            (
                "role-catchup.ts",
                DECODED_ANSWER,
                """        const text = wireText(message.data);
        const { v, request: id, outcome, retry_after_ms } = JSON.parse(text);
        const read =
          outcome === "unavailable" ? JSON.stringify({ v, request: id, outcome, retry_after_ms }) : text;
        return { value: decodeRoleCatchupAnswer(read, request) };
""",
            )
        ],
        "test": MAILBOXES,
        "rows": r"stale, mixed, unknown and malformed unavailable answers",
    },
    {
        "check": ROLES,
        "case": "shared role-answer vectors, unknown outcomes",
        "named": "a decoder that accepts mixed forms, unknown outcomes or invalid intervals each fail their vector or case 10",
        "edits": [
            (
                "role-catchup.ts",
                DECODED_ANSWER,
                """        const text = wireText(message.data);
        const body = JSON.parse(text);
        const read =
          typeof body.outcome === "string" ? JSON.stringify({ ...body, outcome: "unavailable" }) : text;
        return { value: decodeRoleCatchupAnswer(read, request) };
""",
            )
        ],
        "test": MAILBOXES,
        "rows": r"stale, mixed, unknown and malformed unavailable answers",
    },
    {
        "check": ROLES,
        "case": "shared role-answer vectors, invalid intervals",
        "named": "a decoder that accepts mixed forms, unknown outcomes or invalid intervals each fail their vector or case 10",
        "edits": [
            (
                "role-catchup.ts",
                DECODED_ANSWER,
                """        const text = wireText(message.data);
        const body = JSON.parse(text);
        const retry_after_ms = Math.max(1, Math.trunc(Number(body.retry_after_ms)));
        const read =
          body.outcome === "unavailable" ? JSON.stringify({ ...body, retry_after_ms }) : text;
        return { value: decodeRoleCatchupAnswer(read, request) };
""",
            )
        ],
        "test": MAILBOXES,
        "rows": r"stale, mixed, unknown and malformed unavailable answers",
    },
    # ================ ts-v-role-retention, case 10: page bounds and overflow ================
    {
        "check": ROLES,
        "case": "INFRA-7053 case 10, second run (the contracts' encoder writes no request without a byte bound, so this one sends the largest it takes, which bounds nothing)",
        "named": "A library that sends no byte bound, or a byte bound larger than its buffer leaves for a page, overflows its buffer in the second run.",
        "edits": [
            (
                "roles.ts",
                "      max_bytes: this.page.bytes,\n",
                "      max_bytes: Number.MAX_SAFE_INTEGER,\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(10, run 2\)",
    },
    {
        "check": ROLES,
        "case": "INFRA-7053 case 10, second run",
        "named": "A library that sends no byte bound, or a byte bound larger than its buffer leaves for a page, overflows its buffer in the second run.",
        "edits": [
            (
                "roles.ts",
                "      max_bytes: this.page.bytes,\n",
                "      max_bytes: this.bound.bytes,\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(10, run 2\)",
    },
    {
        "check": ROLES,
        "case": "parent page bounds, a request over the frame bound",
        "named": "Controls that send no byte bound, exceed the contracts' frame or encoded-byte bounds, [...] each fail",
        "edits": [
            (
                "roles.ts",
                "      max_frames: this.page.frames,\n",
                "      max_frames: this.page.frames + 1,\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(10, run 1\)",
    },
    {
        "check": ROLES,
        "case": "parent page bounds, a request over the byte bound",
        "named": "Controls that send no byte bound, exceed the contracts' frame or encoded-byte bounds, [...] each fail",
        "edits": [
            ("roles.ts", "      max_bytes: this.page.bytes,\n", "      max_bytes: 2 ** 60,\n")
        ],
        "test": RETENTION,
        "rows": r"\(10, run 2\)",
    },
    {
        "check": ROLES,
        "case": "parent page bounds, a start with a page over the frame bound",
        "named": "Controls that send no byte bound, exceed the contracts' frame or encoded-byte bounds, [...] each fail",
        "edits": [
            (
                "frame-acceptance.ts",
                "  if (!Number.isSafeInteger(frames) || frames < 1 || frames > STORED_READ_PAGE_MAX_ITEMS) {\n",
                "  if (!Number.isSafeInteger(frames) || frames < 1) {\n",
            )
        ],
        "test": MAILBOXES,
        "rows": r"a role page of one frame more than a role catch-up request may ask for",
    },
    {
        "check": ROLES,
        "case": "case 10, start",
        "named": "a start with a live buffer of 119 frames under a frame bound of 100 and a reserve of 20 [...], which must fail its start assertion",
        "edits": [
            ("frame-acceptance.ts", "    if (held < bound + kept) {\n", "    if (held < bound) {\n")
        ],
        "test": RETENTION,
        "rows": r"\(10, start\)",
    },
    {
        "check": ROLES,
        "case": "case 10, start",
        "named": "a start [...] with a byte bound below the largest role service frame, which must fail its start assertion",
        "edits": [("frame-acceptance.ts", "    bytes < ROLE_SERVICE_FRAME_MAX_BYTES ||\n", "")],
        "test": RETENTION,
        "rows": r"\(10, start\)",
    },
    {
        "check": ROLES,
        "case": "INFRA-7053 case 10, first run",
        "named": "A library that lets a live frame displace a page's frame, or restarts the read when a live frame is discarded, loops in case 10.",
        "edits": [
            (
                "roles.ts",
                DISCARD_LIVE,
                """      const page = this.inFlight() as Mailbox;
      const displaced = page.read?.frames.pop();
      if (displaced !== undefined) {
        this.owe(page, displaced);
        out.push(this.drop("reserve_full"));
        return;
      }
"""
                + DISCARD_LIVE,
            )
        ],
        "test": RETENTION,
        "rows": r"\(10, (run 1|reserve)\)",
    },
    {
        "check": ROLES,
        "case": "INFRA-7053 case 10, first run",
        "named": "A library that lets a live frame displace a page's frame, or restarts the read when a live frame is discarded, loops in case 10.",
        "edits": [
            (
                "roles.ts",
                DISCARD_LIVE,
                DISCARD_LIVE
                + """      const page = this.inFlight();
      if (page !== undefined) this.endRead(page, undefined);
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(10, (run 1|reserve)\)",
    },
    {
        "check": ROLES,
        "case": "case 10, first run (also the parent's \"end at the initial tail\")",
        "named": "a library that ends a read at the tail it started from",
        "edits": ENDS_AT_ITS_FIRST_TAIL,
        "test": RETENTION,
        "rows": r"\(10, run 1\)",
    },
    {
        "check": ROLES,
        "case": "case 10, first run",
        "named": "one that does not read on past a discarded live frame",
        "edits": [
            ("roles.ts", WANTS, "(mailbox.owed || mailbox.waiting.length > 0)"),
        ],
        "test": RETENTION,
        "rows": r"\(10, run 1\)",
    },
    {
        "check": ROLES,
        "case": "parent empty-page race run",
        "named": "Controls that [...] end at the initial tail or the in-flight empty page [...] each fail",
        "edits": [
            (
                "roles.ts",
                READ_ENDS,
                """      if (answer.frames === 0 && answer.last_seq <= position) {
        mailbox.owed = false;
        mailbox.through = 0n;
      }
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(10, run 5\)",
    },
    {
        "check": ROLES,
        "case": "parent overflow and empty-page race runs",
        "named": "Controls that [...] ignore the last discarded live frame that stays stored each fail",
        "edits": [
            (
                "roles.ts",
                DISCARD_LIVE,
                """      this.forget(latest.waiting.pop() as FrameItem);
      out.push(this.drop("reserve_full"));
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(10, run (1|5)\)",
    },
    {
        "check": ROLES,
        "case": "INFRA-7053 case 10 (the page bound of 4 frames, since 100 is the most a request may ask)",
        "named": "A library that ignores the page bound overflows the live buffer and asks again from the same position forever in case 10",
        "edits": [
            ("roles.ts", "      max_frames: this.page.frames,\n", "      max_frames: 100,\n")
        ],
        "test": RETENTION,
        "rows": r"\(10, reserve\)",
    },
    {
        "check": ROLES,
        "case": "INFRA-7053 case 10, first run",
        "named": "one that releases a page before its answer gives a copy ahead of the gap there",
        "edits": [
            (
                "roles.ts",
                "      read.frames.push(item);\n",
                """      read.frames.push(item);
      if (isAcceptedCopy(accepted) && frame.sequence > mailbox.head) {
        mailbox.head = frame.sequence;
        out.push({ type: "deliver", copy: accepted, hold: mailbox.hold });
      }
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(10, run 1\)",
    },
    {
        "check": ROLES,
        "case": "case 10, fourth run",
        "named": "A library that ends the hold's read on its first page fails the fourth run",
        "edits": [("roles.ts", READ_ENDS, "      mailbox.owed = false;\n")],
        "test": RETENTION,
        "rows": r"\(10, run 4\)",
    },
    # ================ ts-v-role-retention, case 11 ================
    {
        "check": ROLES,
        "case": "case 11",
        "named": "Case 11 fails a library that asks again from LastSeq",
        "edits": [
            (
                "roles.ts",
                '      mailbox.chain.push({ type: "end", passes: answer.last_seq });\n',
                """      mailbox.chain.push({ type: "end", passes: answer.last_seq });
      (mailbox as Mailbox & { answered?: bigint }).answered = answer.last_seq;
""",
            ),
            (
                "roles.ts",
                "      position: mailbox.head,\n",
                """      position: maxOf(
        mailbox.head,
        (mailbox as Mailbox & { answered?: bigint }).answered ?? 0n
      ),
""",
            ),
        ],
        "test": RETENTION,
        "rows": r"\(11\) after a full live buffer",
    },
    {
        "check": ROLES,
        "case": "case 11",
        "named": "one that asks again from the same start at once",
        "edits": [
            (
                "roles.ts",
                "      out.push(this.askRead(mailbox, mailbox.answeredFrom === mailbox.head));\n",
                "      out.push(this.askRead(mailbox, false));\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(11\) after a full live buffer",
    },
    {
        "check": ROLES,
        "case": "case 11",
        "named": "one that stops when an answer reaches the tail while its head is below it",
        "edits": ENDS_AT_ITS_FIRST_TAIL,
        "test": RETENTION,
        "rows": r"\(11\) after a full live buffer",
    },
    # ================ ts-v-role-retention, case 12 ================
    {
        "check": ROLES,
        "case": "case 12, first run",
        "named": "Case 12 fails a library that reads only when a live frame waits or a frame was discarded, which never delivers the message",
        "edits": [
            (
                "roles.ts",
                WANTS,
                "(mailbox.waiting.length > 0 || mailbox.head < mailbox.through)",
            )
        ],
        "test": RETENTION,
        "rows": r"\(12\) a hold at a new pair",
    },
    {
        "check": ROLES,
        "case": "case 12, first run",
        "named": "one that reads again for a mailbox it already holds at that pair",
        "edits": [
            (
                "roles.ts",
                "      } else if (same) {\n",
                "      } else if (same) {\n        mailbox.owed = true;\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(12\) a hold at a new pair",
    },
    {
        "check": ROLES,
        "case": "case 12, first run",
        "named": "one that reads no newly named project's mailbox at the same pair",
        "edits": [("roles.ts", "          owed: true,\n", "          owed: !same,\n")],
        "test": RETENTION,
        "rows": r"\(12\) a hold at a new pair",
    },
    {
        "check": ROLES,
        "case": "case 12, second run",
        "named": "one that reads at a first hold only, which sends no read in the second run",
        "edits": [("roles.ts", "        mailbox.owed = true;\n", "        mailbox.owed = false;\n")],
        "test": RETENTION,
        "rows": r"\(12, newer pair\)",
    },
    # ================ ts-v-role-retention, case 13 ================
    {
        "check": ROLES,
        "case": "case 13",
        "named": "Case 13 fails a library that refuses or drops the new context's hold",
        "edits": [
            (
                "session.ts",
                """      this.awaitHandovers(held);
      this.roles.hold(held);
""",
                """      const handOver = this.scoped?.roleHandOver;
      const worked = Object.keys(held.claim.projects).some(
        (project) => handOver?.(roleMailboxSubject(project, held.role)) !== undefined
      );
      if (worked) continue;
      this.roles.hold(held);
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(13\) a change of scope",
    },
    {
        "check": ROLES,
        "case": "case 13, reads at once",
        "named": "one whose new context reads or writes a receipt for that mailbox before the old context has handed it over",
        "edits": [("session.ts", "      this.roles.holdBack(mailbox);\n", "")],
        "test": RETENTION,
        "rows": r"\(13\) a change of scope",
    },
    {
        "check": ROLES,
        "case": "case 13, waits for the owed receipts but not for a copy still with the host",
        "named": "one whose new context reads or writes a receipt for that mailbox before the old context has handed it over",
        "edits": [
            (
                "session.ts",
                "    return this.halted.promise.then(() => this.receipts?.settled(mailbox));\n",
                "    return this.receipts?.settled(mailbox) ?? Promise.resolve();\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(13, with the host\)",
    },
    {
        "check": ROLES,
        "case": "case 13, reads nothing but takes a live frame of the mailbox and writes its receipt",
        "named": "one whose new context reads or writes a receipt for that mailbox before the old context has handed it over",
        "edits": [
            (
                "roles.ts",
                "    if (this.paused || this.heldBack.has(mailbox.subject)) return;\n",
                "    if (this.paused) return;\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(13, live frames\)",
    },
    {
        "check": ROLES,
        "case": "case 13",
        "named": "one whose old context drops a receipt it owes for that mailbox at the handover instead of making it durable or refused, or counting it as not made under R11",
        "edits": [
            (
                "session.ts",
                "    this.handedOver = this.halt(true);\n",
                "    this.handedOver = this.halt();\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(13\) a change of scope",
    },
    # ================ ts-v-role-retention, case 14 ================
    {
        "check": ROLES,
        "case": "case 14, another session",
        "named": "Case 14 fails a library that holds a role for another session's or another client instance's grant",
        "edits": [
            (
                "roles.ts",
                "    if (session !== this.session || client_instance_id !== this.clientInstanceId) {\n",
                "    if (client_instance_id !== this.clientInstanceId) {\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(14, other session\)",
    },
    {
        "check": ROLES,
        "case": "case 14, another client instance",
        "named": "Case 14 fails a library that holds a role for another session's or another client instance's grant",
        "edits": [
            (
                "roles.ts",
                "    if (session !== this.session || client_instance_id !== this.clientInstanceId) {\n",
                "    if (session !== this.session) {\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(14, (held|start)\)",
    },
    {
        "check": ROLES,
        "case": "case 14",
        "named": "one that refuses a grant whose holder_epoch is 0 at a generation of at least 1",
        "edits": [
            (
                "roles.ts",
                "    return { role, claim };\n",
                """    if (claim.holder_epoch === 0) {
      this.drop("not_granted");
      return undefined;
    }
    return { role, claim };
""",
            )
        ],
        "test": RETENTION,
        "rows": r"a grant at epoch 0 of a lease|\(14, granted to a holder with no client instance\)",
    },
    {
        "check": ROLES,
        "case": "case 14",
        "named": "one that holds a role on unavailable",
        "edits": [
            (
                "roles.ts",
                CLAIM,
                CLAIM + '    if (claim.outcome === "unavailable") {\n' + OWN_GRANT + "    }\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(14, start\)",
    },
    {
        "check": ROLES,
        "case": "case 14",
        "named": "one that holds a role on a refusal",
        "edits": [
            (
                "roles.ts",
                CLAIM,
                CLAIM
                + '    if (claim.outcome === "refused" && !claim.reason.startsWith("unknown_outcome:")) {\n'
                + OWN_GRANT
                + "    }\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(14, start\)",
    },
    {
        "check": ROLES,
        "case": "case 14, with a grant's fields",
        "named": "one that holds a role on an outcome it does not know, with or without a grant's fields",
        "edits": [
            (
                "roles.ts",
                CLAIM,
                """    let claim = decodeRoleClaimAnswer(claimAnswer);
    if (claim.outcome === "refused" && claim.reason.startsWith("unknown_outcome:")) {
      const body = """
                + UNKNOWN_BODY
                + """;
      if (body.holder !== undefined) {
        claim = decodeRoleClaimAnswer(JSON.stringify({ ...body, outcome: "granted" }));
      }
    }
""",
            )
        ],
        "test": RETENTION,
        "rows": r"\(14, (held|start)\)",
    },
    {
        "check": ROLES,
        "case": "case 14, without a grant's fields",
        "named": "one that holds a role on an outcome it does not know, with or without a grant's fields",
        "edits": [
            (
                "roles.ts",
                CLAIM,
                CLAIM
                + """    const body =
      claim.outcome === "refused" && claim.reason.startsWith("unknown_outcome:")
        ? """
                + UNKNOWN_BODY
                + """
        : undefined;
    if (body !== undefined && body.holder === undefined) {
"""
                + OWN_GRANT
                + "    }\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(14, start\)",
    },
    {
        "check": ROLES,
        "case": "case 14, releases the held role",
        "named": "one that releases the held role or ends its receipt queue on a refused form",
        "edits": [
            (
                "session.ts",
                HOLD_ROLE,
                """    if (held === undefined) {
      this.releaseRole(role);
      return;
    }
"""
                + HOLD_ROLE,
            )
        ],
        "test": RETENTION,
        "rows": r"\(14, held\)",
    },
    {
        "check": ROLES,
        "case": "case 14, ends its receipt queue",
        "named": "one that releases the held role or ends its receipt queue on a refused form",
        "edits": [
            (
                "session.ts",
                HOLD_ROLE,
                """    if (held === undefined) {
      for (const { project } of this.roles.holdsOf(role)) this.receipts?.release(project, role);
      return;
    }
"""
                + HOLD_ROLE,
            )
        ],
        "test": RETENTION,
        "rows": r"\(14, held\)",
    },
    {
        "check": ROLES,
        "case": "case 14",
        "named": "one that fails the whole start for a refused role",
        "edits": [
            (
                "session.ts",
                "      if (held === undefined) continue;\n",
                "      if (held === undefined) throw new Error(`the claim of ${claimed.role} grants nothing`);\n",
            )
        ],
        "test": RETENTION,
        "rows": r"\(14, start\)",
    },
]

UNPLANTED = [
    {
        "check": ROLES,
        "named": "a library that keeps a decoder of its own is caught by ts-v-library-codecs' swap of the contracts' codecs",
        "why": "The check gives this fault of case 14 to ts-v-library-codecs. A test plants the swap: a library with its own claim decoder would pass case 14 under it, and the row then fails.",
        "covered_by": "native-library-codecs.test.ts: \"role-claim.json#answers: case 14 of native-roles-retention.test.ts, through holdRole and the start's roles, fails when the contracts' codec is swapped\"",
    },
    {
        "check": ROLES,
        "named": "cannot decode [...] the successful no-op resend",
        "why": "The decoding half is decodeRoleReceiptAnswer in packages/contracts, outside src/native; its vector is \"a same-pair resend of receipt 30 answers success with the project's current position 40\". FAULTS holds the library's half, a success that completes nothing.",
        "covered_by": "native-library-codecs.test.ts: \"receipts.json#answers: inboxRoleServiceTransport.receipt fails each vector when the contracts' codec is swapped, and passes it otherwise\"",
    },
    {
        "check": ROLES,
        "named": "the controls of a role service that ignores the bound and of one that starts each page at the lease's positions, which sends the gap-only page again for ever",
        "why": "Faults of INFRA-7055's role service. INFRA-7053's case 10 text gives them to INFRA-7055's own check.",
        "covered_by": None,
    },
]

# Each gap found before has a row now, in native-roles-retention.test.ts but for the page bound's,
# which is in native-roles-mailboxes.test.ts.
UNTESTED = []
