"""Generated from faults-old."""
FAULTS = [{'check': 'ts-v-send-dial',
  'case': 'stable publication ids through lost acknowledgements',
  'named': 'Dropping a publication id',
  'edits': [('publish.ts', '    this.headers.set(NATS_MSG_ID_HEADER, this.publicationId);\n', '')],
  'test': 'send-dial',
  'rows': 'a send stores once under its publication id'},
 {'check': 'ts-v-send-dial',
  'case': "the sender budget's charge: no charge asked for",
  'named': 'publishing without a required charge',
  'edits': [('publish.ts',
             '    const charged = read.envelope.source === "agent" ? read.envelope.source : undefined;\n',
             '    const charged = undefined;\n')],
  'test': 'send-dial',
  'rows': 'each publish of a send takes a charge of its own'},
 {'check': 'ts-v-send-dial',
  'case': "the sender budget's charge: retryable unavailable without a publish when the charge is unanswered",
  'named': 'publishing without a required charge',
  'edits': [('publish.ts',
             '        return { type: "unavailable", retryAfterMs: periods.unavailableRetryMs };\n',
             '        return { type: "charged", counted: false };\n')],
  'test': 'send-dial',
  'rows': 'a charge that gets no answer answers unavailable'},
 {'check': 'ts-v-send-dial',
  'case': 'one DNS and multi-address dial bound',
  'named': 'resetting the timeout for each address',
  'edits': [('../nats-connection.ts',
             '  const disarm = clock.arm(boundMs, () => {\n'
             '    abandon.abort();\n'
             '    expired.reject(new NatsDialBoundError(`the NATS dial did not complete within ${boundMs} ms`));\n'
             '  });\n',
             '  const disarm = () => {};\n')],
  'test': 'send-dial',
  'rows': "one bound across a name's addresses: a name whose two addresses never answer"},
 {'check': 'ts-v-send-dial',
  'case': 'requests under the exact context inbox grant',
  'named': 'using a default inbox',
  'edits': [('session.ts', '        inboxPrefix: sessionReplyPrefix(this.session, this.context),\n', '')],
  'test': 'send-dial',
  'rows': 'every request of a session goes under its context inbox'},
 {'check': 'ts-v-send-dial',
  'case': 'session end: three contexts',
  'named': "A mutant that skips one context's retirement",
  'edits': [('session-end.ts',
             '  const retirements = await Promise.all(\n'
             '    endings.map(({ context, ending }) =>\n'
             '      ending === undefined ? notRetired(context) : retireContext(ending, "report")\n'
             '    )\n'
             '  );\n',
             '  const retirements = await Promise.all(\n'
             '    endings.map(({ context, ending }, index) =>\n'
             '      ending === undefined || (index > 0 && index === endings.length - 1)\n'
             '        ? notRetired(context)\n'
             '        : retireContext(ending, "report")\n'
             '    )\n'
             '  );\n')],
  'test': 'session-end',
  'rows': 'ending a session of three contexts sends the three retirements'},
 {'check': 'ts-v-send-dial',
  'case': 'session end: one retirement answered unavailable, then success on retry',
  'named': 'one that drops a retried answer from the report',
  'edits': [('session-end.ts',
             '      await after(clock, reply.refusal.retry_after_ms);\n',
             '      attempts.pop();\n      await after(clock, reply.refusal.retry_after_ms);\n')],
  'test': 'session-end',
  'rows': 'ending a session while catch-up answers one retirement unavailable'},
 {'check': 'ts-v-send-dial',
  'case': 'session end: three contexts',
  'named': 'one that retires the contexts one after another',
  'edits': [('session-end.ts',
             '  const retirements = await Promise.all(\n'
             '    endings.map(({ context, ending }) =>\n'
             '      ending === undefined ? notRetired(context) : retireContext(ending, "report")\n'
             '    )\n'
             '  );\n',
             '  const retirements: ContextRetirement[] = [];\n'
             '  for (const { context, ending } of endings) {\n'
             '    retirements.push(\n'
             '      ending === undefined ? notRetired(context) : await retireContext(ending, "report")\n'
             '    );\n'
             '  }\n')],
  'test': 'session-end',
  'rows': 'ending a session of three contexts sends the three retirements'},
 {'check': 'ts-v-send-dial',
  'case': 'session end: a suspension',
  'named': 'one that retires at a suspension',
  'edits': [('session.ts',
             '    await this.stop({ reason: "closed" });\n',
             '    const client = this.client;\n'
             '    if (!this.stopped && client !== undefined) {\n'
             '      await client.change(\n'
             '        client.stageChange("retire", { change: client.newChangeId() }),\n'
             '        client.newRequestId()\n'
             '      );\n'
             '    }\n'
             '    await this.stop({ reason: "closed" });\n')],
  'test': 'session-end',
  'rows': 'a suspension sends no retirement'},
 {'check': 'ts-v-send-dial',
  'case': 'session end: a retired and an unknown tail answer during the end',
  'named': 'one that keeps tail-answer re-registration on during the end',
  'edits': [('session.ts',
             '    if (this.stopped || acceptance === undefined || outcome.type === "closed") return;\n',
             '    if (this.stopped && outcome.type === "answer" && "challenge" in outcome.value) {\n'
             '      this.recover(outcome.value.challenge);\n'
             '      return;\n'
             '    }\n'
             '    if (this.stopped || acceptance === undefined || outcome.type === "closed") return;\n'),
            ('session.ts',
             '    if (this.recovery !== undefined || this.stopped) return;\n'
             '    this.registered = false;\n'
             '    this.recovery = this.register(() => !this.stopped, challenge)\n',
             '    const open = () => this.connection?.isClosed() === false;\n'
             '    if (this.recovery !== undefined || !open()) return;\n'
             '    this.registered = false;\n'
             '    this.recovery = this.register(open, challenge)\n')],
  'test': 'session-end',
  'rows': "ending a session while one retirement's answer is held and another has completed"},
 {'check': 'ts-v-send-dial',
  'case': 'empty budget',
  'named': 'A mutant that publishes anyway',
  'edits': [('publish.ts',
             '      if (charge.type !== "charged") return charge;\n      counted = charge.counted;\n',
             '      const limited = charge.type === "unavailable" && charge.reason === "sender_rate_limited";\n'
             '      if (charge.type !== "charged" && !limited) return charge;\n'
             '      counted = charge.type === "charged" && charge.counted;\n')],
  'test': 'send-dial',
  'rows': 'an empty budget: with a rate set'},
 {'check': 'ts-v-send-dial',
  'case': 'empty budget',
  'named': 'one that draws a new publication id for the retry',
  'edits': [('publish.ts',
             '          const { retry_after_ms: retryAfterMs, reason } = refusal;\n          return reason === undefined\n',
             '          const { retry_after_ms: retryAfterMs, reason } = refusal;\n'
             '          if (reason === "sender_rate_limited") {\n'
             '            const drawn = randomId128(this.options.random);\n'
             '            (this as { publicationId: RandomId128 }).publicationId = drawn;\n'
             '            this.headers.set(NATS_MSG_ID_HEADER, drawn);\n'
             '          }\n'
             '          return reason === undefined\n')],
  'test': 'send-dial',
  'rows': 'an empty budget: with a rate set'},
 {'check': 'ts-v-send-dial',
  'case': 'empty budget',
  'named': 'one that reports a refusal',
  'edits': [('publish.ts',
             '          const { retry_after_ms: retryAfterMs, reason } = refusal;\n          return reason === undefined\n',
             '          const { retry_after_ms: retryAfterMs, reason } = refusal;\n'
             '          if (reason === "sender_rate_limited") {\n'
             '            return { type: "charge_refused", code: refusal.code, retryAfterMs };\n'
             '          }\n'
             '          return reason === undefined\n')],
  'test': 'send-dial',
  'rows': 'an empty budget: with a rate set'},
 {'check': 'ts-v-send-dial',
  'case': 'no publication id on a presence put',
  'named': 'a mutant that sets Nats-Msg-Id on either',
  'edits': [('kv-record.ts',
             '  const outcome = await inbox.request<PubAck>(subject, value, waitMs, pubAckAnswer, block);\n',
             '  if (expectedLastSequence === undefined) {\n'
             '    block = natsHeaders();\n'
             '    block.set("Nats-Msg-Id", crypto.randomUUID());\n'
             '  }\n'
             '  const outcome = await inbox.request<PubAck>(subject, value, waitMs, pubAckAnswer, block);\n')],
  'test': 'send-dial',
  'rows': 'presence puts and position writes carry no publication id'},
 {'check': 'ts-v-send-dial',
  'case': 'no publication id on a position write',
  'named': 'a mutant that sets Nats-Msg-Id on either',
  'edits': [('kv-record.ts',
             '    block.set(NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER, String(expectedLastSequence));\n',
             '    block.set(NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER, String(expectedLastSequence));\n'
             '    block.set("Nats-Msg-Id", crypto.randomUUID());\n')],
  'test': 'send-dial',
  'rows': 'presence puts and position writes carry no publication id'},
 {'check': 'ts-v-send-dial',
  'case': 'reply-subject bound: the longest reply subject',
  'named': 'A builder whose suffix is one byte longer than the imported maximum',
  'edits': [('inbox.ts', '    const token = randomId128(this.random);\n', '    const token = `${randomId128(this.random)}0`;\n')],
  'test': 'inbox',
  'rows': "ContextInbox's longest reply subject"},
 {'check': 'ts-v-send-dial',
  'case': 'reply-subject bound: one byte past the session id bound',
  'named': 'a library that sends with an id one byte past the bound',
  'edits': [('inbox.ts',
             '    this.prefix = `${sessionReplyPrefix(options.session, options.context)}.${randomId128(options.random)}`;\n',
             '    this.prefix = `_INBOX_envoy.session.${options.session}.${options.context}.${randomId128(options.random)}`;\n')],
  'test': 'inbox',
  'rows': 'ContextInbox refuses a session id one byte above the native bound'},
 {'check': 'ts-v-send-dial',
  'case': 'sender-budget boundary: an oversized payload',
  'named': 'Controls that charge a locally refused send',
  'edits': [('publish.ts',
             '    if (!inbox.fits(this.bytes))\n      return { type: "refused", refusal: PAST_MAX_PAYLOAD, counted: false };\n',
             '')],
  'test': 'send-refusal',
  'rows': "a send past the server's max payload gets the too-large refusal before its charge"},
 {'check': 'ts-v-send-dial',
  'case': 'sender-budget boundary: a subject no notification has',
  'named': 'Controls that charge a locally refused send',
  'edits': [('publish.ts',
             '    if (subjectRefusal !== undefined) return { type: "refused", refusal: subjectRefusal };\n',
             '    if (subjectRefusal !== undefined) {\n'
             '      const { client } = this.options;\n'
             '      void client.send("charge", client.newRequestId(), { source: "agent" });\n'
             '      return { type: "refused", refusal: subjectRefusal };\n'
             '    }\n')],
  'test': 'send-refusal',
  'rows': 'a send on a subject no notification has fails to its sender',
  'doubt': "It survived a run in a copy of the tree. The row counts the charges in the turn that prepareSend returns in, before the rig's "
           "observer can see one, so its 'before anything is charged' cannot fail. The rows of the empty send and of the unreadable body "
           'count in the same way.'},
 {'check': 'ts-v-send-dial',
  'case': 'sender-budget boundary: a role send',
  'named': 'charge a role send in the library',
  'edits': [('publish.ts',
             '  if (!subject.startsWith("notifications.")) {\n',
             '  if (!subject.startsWith("notifications.") && !subject.startsWith("envoy.roles.v1.send.")) {\n')],
  'test': 'send-refusal',
  'rows': 'a send on a subject no notification has fails to its sender'},
 {'check': 'ts-v-send-dial',
  'case': 'sender-budget boundary: a zero sender rate on the real service',
  'named': 'skip the zero-rate charge',
  'edits': [('publish.ts',
             '    const charged = read.envelope.source === "agent" ? read.envelope.source : undefined;\n',
             '    const charged = undefined;\n')],
  'test': 'ids',
  'rows': 'with no sender rate set, each send asks catch-up for its charge'},
 {'check': 'ts-v-send-dial',
  'case': 'sender-budget boundary: a zero sender rate, a send after one answered uncounted',
  'named': 'skip the zero-rate charge',
  'edits': [('publish.ts',
             '    if (this.chargedSource !== undefined) {\n',
             '    const learned = this.options as { unrated?: boolean };\n'
             '    if (this.chargedSource !== undefined && learned.unrated !== true) {\n'),
            ('publish.ts',
             '      counted = charge.counted;\n',
             '      counted = charge.counted;\n      if (!counted) learned.unrated = true;\n')],
  'test': 'ids',
  'rows': 'with no sender rate set, each send asks catch-up for its charge',
  'doubt': 'It survived a run in a copy of the tree. A library that takes one uncounted answer for a zero rate and asks no more passes, '
           'because the row makes one send. A second send in the row would hold it.'},
 {'check': 'ts-v-send-dial',
  'case': 'sender-budget boundary: a zero sender rate on the real service',
  'named': 'fail to publish on uncounted',
  'edits': [('publish.ts',
             '      if (charge.type !== "charged") return charge;\n      counted = charge.counted;\n',
             '      if (charge.type !== "charged") return charge;\n'
             '      counted = charge.counted;\n'
             '      if (!counted) return { type: "unavailable", retryAfterMs: periods.unavailableRetryMs };\n')],
  'test': 'ids',
  'rows': 'with no sender rate set, each send asks catch-up for its charge'},
 {'check': 'ts-v-send-dial',
  'case': 'case (a)',
  'named': 'A library that returns success for the refused send',
  'edits': [('publish.ts',
             '          return { type: "refused", refusal, counted };\n',
             '          if (refusal.reason === "store_full") {\n'
             '            return { type: "stored", stream: "ENVOY_NOTIFICATIONS", seq: 0, counted };\n'
             '          }\n'
             '          return { type: "refused", refusal, counted };\n')],
  'test': 'send-dial',
  'rows': 'a full store: a send to ENVOY_NOTIFICATIONS at its bytes limit'},
 {'check': 'ts-v-send-dial',
  'case': 'case (a)',
  'named': 'drops it silently',
  'edits': [('publish.ts',
             '          return { type: "refused", refusal, counted };\n',
             '          if (refusal.reason === "store_full") return { type: "unacknowledged", counted };\n'
             '          return { type: "refused", refusal, counted };\n')],
  'test': 'send-dial',
  'rows': 'a full store: a send to ENVOY_NOTIFICATIONS at its bytes limit'},
 {'check': 'ts-v-send-dial',
  'case': 'case (a)',
  'named': 'retries it forever without telling its caller',
  'edits': [('publish.ts',
             '          return { type: "refused", refusal, counted };\n',
             '          if (refusal.reason === "store_full") {\n'
             '            await new Promise<void>((resolve) => setTimeout(resolve, 100));\n'
             '            return this.attempt();\n'
             '          }\n'
             '          return { type: "refused", refusal, counted };\n')],
  'test': 'send-dial',
  'rows': 'a full store: a send to ENVOY_NOTIFICATIONS at its bytes limit'},
 {'check': 'ts-v-send-dial',
  'case': 'case (b)',
  'named': 'A library that registers either context again',
  'edits': [('session-end.ts',
             '      ending === undefined ? notRetired(context) : retireContext(ending, "report")\n',
             '      ending === undefined ? notRetired(context) : retireContext(ending, "recheck")\n')],
  'test': 'session-end',
  'rows': 'ending a session whose one retirement catch-up refuses retired with no position'},
 {'check': 'ts-v-send-dial',
  'case': 'case (b)',
  'named': 'or reports a gap for it, during or after the end',
  'edits': [('session.ts',
             '      retire: (requestId, change) =>\n        client.change(client.stageChange("retire", { change }), requestId),\n',
             '      retire: async (requestId, change) => {\n'
             '        const outcome = await client.change(client.stageChange("retire", { change }), requestId);\n'
             '        if (\n'
             '          outcome.type === "answer" &&\n'
             '          "refusal" in outcome.value &&\n'
             '          ["retired", "unknown"].includes(outcome.value.refusal.refused)\n'
             '        ) {\n'
             '          await this.host.reportGap({\n'
             '            session: this.session,\n'
             '            mailbox: "context",\n'
             '            kind: "context_unknown",\n'
             '            ctx: this.context,\n'
             '            recordKey: contextGapRecordKey(this.context, change),\n'
             '            reload: this.reloadHints(),\n'
             '          });\n'
             '        }\n'
             '        return outcome;\n'
             '      },\n')],
  'test': 'session-end',
  'rows': 'ending a session whose one retirement catch-up refuses retired with no position'},
 {'check': 'ts-v-ids',
  'case': "A's send after the test session took the derived id",
  'named': 'A mutant library that derives the publication id from the session id, the context and a counter',
  'edits': [('publish.ts', 'export class NativeSends {\n', 'export class NativeSends {\n  private sends = 0;\n'),
            ('publish.ts',
             '    return { type: "prepared", send: new OneSend(options, subject, body, charged) };\n',
             '    const own = options.client as unknown as { session: string; context: string };\n'
             '    this.sends += 1;\n'
             '    const derived: Uint8Array = new Bun.CryptoHasher("sha256")\n'
             '      .update(`${own.session}.${own.context}.${this.sends}`)\n'
             '      .digest();\n'
             '    const random = (into: Uint8Array) => into.set(derived.subarray(0, into.length));\n'
             '    return {\n'
             '      type: "prepared",\n'
             '      send: new OneSend({ ...options, random }, subject, body, charged),\n'
             '    };\n')],
  'test': 'ids',
  'rows': "A's send stores under its own publication id although the test session first published"},
 {'check': 'ts-v-ids',
  'case': "A's publish again",
  'named': 'A mutant that draws a new id for a retry',
  'edits': [('publish.ts',
             '    const resend = this.published;\n',
             '    const resend = this.published;\n'
             '    if (resend) this.headers.set(NATS_MSG_ID_HEADER, randomId128(this.options.random));\n')],
  'test': 'ids',
  'rows': "A's send stores under its own publication id although the test session first published"},
 {'check': 'ts-v-handler-clocks',
  'case': 'the heartbeat under the controlled clock',
  'named': 'A wall-clock read in the heartbeat path makes the controlled-clock test fail',
  'edits': [('session.ts',
             '      this.every(this.periods.heartbeatMs, () => {\n        if (this.registered) void this.sendTail();\n      });\n',
             '      let beatAt = Date.now();\n'
             '      this.every(this.periods.heartbeatMs, () => {\n'
             '        if (Date.now() - beatAt < this.periods.heartbeatMs) return;\n'
             '        beatAt = Date.now();\n'
             '        if (this.registered) void this.sendTail();\n'
             '      });\n')],
  'test': 'session-clocks',
  'rows': "the heartbeat's tail check and the presence put come at their own periods"},
 {'check': 'ts-v-handler-clocks',
  'case': 'renderInbound step readInboundEnvelope: it names no field it could not read',
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts',
             '  return { kind: "envelope", envelope: { ...data, source: data.source ?? "unknown" }, parseIssues };\n',
             '  return { kind: "envelope", envelope: { ...data, source: data.source ?? "unknown" }, parseIssues: [] };\n')],
  'test': '../render-inbound-steps',
  'rows': 'an envelope only the tolerant schema reads keeps every field it can read'},
 {'check': 'ts-v-handler-clocks',
  'case': "renderInbound step topicNamesReader: it reads the session's inbox in its old form alone",
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts',
             '  return topic !== undefined && topicForms(topic).includes(legacyAgentSubject(sessionID));\n',
             '  return topic === legacyAgentSubject(sessionID);\n')],
  'test': '../render-inbound-steps',
  'rows': "the session's inbox names it in each form"},
 {'check': 'ts-v-handler-clocks',
  'case': "renderInbound step dispatchCardContext: the envelope's topic names the owner before the subject the host read",
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts', '    topic: subject ?? envelope.topic,\n', '    topic: envelope.topic ?? subject,\n')],
  'test': '../render-inbound-steps',
  'rows': "a quiet frame on an owner topic is dropped, the subject the host names before the envelope's topic"},
 {'check': 'ts-v-handler-clocks',
  'case': "renderInbound step parseDispatchFrame: a body read whole does not take the cut one's place",
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts', '        event: withWholeBody(reading.event, wholeBody),\n', '        event: reading.event,\n')],
  'test': '../render-inbound-steps',
  'rows': 'a body read whole takes the place of the part a cut event carried'},
 {'check': 'ts-v-handler-clocks',
  'case': "renderInbound step dispatchFrameDropped: it keeps the session's own event",
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts',
             '  return frame.event.actor.kind === "session" && frame.event.actor.id === sessionID;\n',
             '  return false;\n')],
  'test': '../render-inbound-steps',
  'rows': "the session's own event is dropped on every topic"},
 {'check': 'ts-v-handler-clocks',
  'case': "renderInbound step dispatchNotice: it gives another session's unsubscribe as this one's notice",
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts',
             '    if (!removed.success || removed.data.session_id !== sessionID) return { kind: "skip" };\n',
             '    if (!removed.success) return { kind: "skip" };\n')],
  'test': '../render-inbound-steps',
  'rows': 'an unsubscribe names its owner and who did it to the session it names'},
 {'check': 'ts-v-handler-clocks',
  'case': 'renderInbound step renderDispatchPayload: it asks for no drop before the notice',
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts', '  if (!skipNothing && dispatchFrameDropped(frame, sessionID, topic)) return { kind: "skip" };\n', '')],
  'test': '../render-inbound-steps',
  'rows': "the session's own leave is dropped before it can be a notice"},
 {'check': 'ts-v-handler-clocks',
  'case': 'renderInbound step readDispatchEvent: it never says whether the reader owns the ask',
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts',
             '  return { event, sessionID, topic, comment, ownsAsk: ownsRepliedAsk(comment, sessionID) };\n',
             '  return { event, sessionID, topic, comment, ownsAsk: undefined };\n')],
  'test': '../render-inbound-steps',
  'rows': "a reply in an ask's thread reads its comment, and whether the reader owns the ask"},
 {'check': 'ts-v-handler-clocks',
  'case': 'renderInbound step targetedDelivery: a comment delivery names no target',
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts', '        replyFields: { target: requested.target },\n', '        replyFields: {},\n')],
  'test': '../render-inbound-steps',
  'rows': "a targeted comment is a comment delivery addressed by the delivery's own comment and target"},
 {'check': 'ts-v-handler-clocks',
  'case': "renderInbound step dispatchReaderStanding: it gives every session the command that answers another's ask",
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts', '  if (ownsAsk === false && !mentioned) reply = undefined;\n', '')],
  'test': '../render-inbound-steps',
  'rows': "a reply on another session's ask is a comment on an issue"},
 {'check': 'ts-v-handler-clocks',
  'case': 'renderInbound step dispatchCardPayload: an uncorrelated ask event does not name its ask',
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts', '    return correlated || compact.askId === undefined\n', '    return true\n')],
  'test': '../render-inbound-steps',
  'rows': "an ask's opening names its ask by ref ahead of its record"},
 {'check': 'ts-v-handler-clocks',
  'case': "renderInbound step dispatchCardActor: it writes a session's origin whole",
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts', '  if (!("origin" in actor)) return actor;\n', '  return actor;\n')],
  'test': '../render-inbound-steps',
  'rows': "a session's origin is cut to its title"},
 {'check': 'ts-v-handler-clocks',
  'case': "renderInbound step dispatchPayloadSessions: a reply in an ask's thread names no session",
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts', '  return comment?.ask_sessions ?? [];\n', '  return [];\n')],
  'test': '../render-inbound-steps',
  'rows': "a reply in an ask's thread names the ask's own sessions"},
 {'check': 'ts-v-handler-clocks',
  'case': 'renderInbound step eventPictures: it finds no picture',
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts', '  return typeof text === "string" ? pictureAddresses(text) : [];\n', '  return [];\n')],
  'test': '../render-inbound-steps',
  'rows': "a message's body, an answer's text and a resolution's reason carry the pictures they embed"},
 {'check': 'ts-v-handler-clocks',
  'case': 'renderInbound step dispatchCutBody: a cut body names no item to read',
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts', '  return cutItem === undefined ? { bodyNote } : { bodyNote, cutItem };\n', '  return { bodyNote };\n')],
  'test': '../render-inbound-steps',
  'rows': 'a body carried in part earns the note that names the route answering it whole'},
 {'check': 'ts-v-handler-clocks',
  'case': "renderInbound step humanEditTrailer: a person's edit is followed by no diff",
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts',
             '  return edit.success ? humanEditDiffBlock(edit.data.diff, edit.data.diff_truncated) : "";\n',
             '  return "";\n')],
  'test': '../render-inbound-steps',
  'rows': "a person's edit is followed by its diff as a fenced block"},
 {'check': 'ts-v-handler-clocks',
  'case': 'renderInbound step dispatchEventCard: the host gets the actor cut as the card shows it',
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts',
             '    actor: event.actor,\n    inReplyTo:\n',
             '    actor: dispatchCardActor(event.actor),\n    inReplyTo:\n')],
  'test': '../render-inbound-steps',
  'rows': "the card names the actor with its session's origin cut to the title, and the host gets the actor whole"},
 {'check': 'ts-v-handler-clocks',
  'case': "renderInbound step envelopeMessage: it repeats a summary that is the text's own head",
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts',
             '    ...(summaryIsHead ? {} : { summary: envelope.payload_summary ?? "unknown" }),\n',
             '    summary: envelope.payload_summary ?? "unknown",\n')],
  'test': '../render-inbound-steps',
  'rows': 'a text whose head is its summary, cut with an ellipsis or not, is the message alone'},
 {'check': 'ts-v-handler-clocks',
  'case': 'renderInbound step foreignSessionNamed: it takes the sender for a foreign session',
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts', '        match[0] !== envelope.source_session &&\n', '')],
  'test': '../render-inbound-steps',
  'rows': "the sender, the reader and the sessions the event's own payload names are no foreign session"},
 {'check': 'ts-v-handler-clocks',
  'case': 'renderInbound step inboundCardRecord: a sender that wants no reply gets the reply hint',
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts',
             '  const reply = wantsNoReply ? undefined : (event?.reply ?? replyWith(envelope));\n',
             '  const reply = event?.reply ?? replyWith(envelope);\n')],
  'test': '../render-inbound-steps',
  'rows': 'a sender that wants no reply gets neither reply hint'},
 {'check': 'ts-v-handler-clocks',
  'case': 'renderInbound step inboundCardBound: it counts a body read whole as it came, not as the card writes it',
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts',
             '        (wholeBody === undefined ? 0 : Buffer.byteLength(escapeString(wholeBody))))\n',
             '        (wholeBody === undefined ? 0 : Buffer.byteLength(wholeBody)))\n')],
  'test': '../render-inbound-steps',
  'rows': 'a card holds twice the frame, and twice a body read whole as the card writes it'},
 {'check': 'ts-v-handler-clocks',
  'case': 'renderInbound step encodeInboundCard: it holds no layout to the bound',
  'named': 'each named renderInbound step',
  'edits': [('../delivery.ts', '        ? encodeWithin({ envoy: record }, bound)\n', '        ? encode({ envoy: record })\n')],
  'test': '../render-inbound-steps',
  'rows': 'a layout over the bound shows the payload as the text its sender sent, and says why'},
 {'check': 'ts-v-store-answers',
  'case': 'case (a), a change',
  'named': 'A library that asks again before the interval',
  'edits': [('session.ts',
             '          } else if (isRetryChangeRefusal(refusal)) await this.sleep(refusal.retry_after_ms);\n',
             '          } else if (isRetryChangeRefusal(refusal)) await this.sleep(refusal.retry_after_ms - 1_000);\n')],
  'test': 'store-answers',
  'rows': 'a follow answered unavailable with the 10 s of a hold on its context'},
 {'check': 'ts-v-store-answers',
  'case': 'case (a), a tail check',
  'named': 'A library that asks again before the interval',
  'edits': [('session.ts',
             '        const held = this.sleep(refusal.retry_after_ms);\n',
             '        const held = this.sleep(refusal.retry_after_ms - 1_000);\n')],
  'test': 'store-answers',
  'rows': 'a tail check answered unavailable with the 10 s of a hold'},
 {'check': 'ts-v-store-answers',
  'case': "case (b), a registration's part request",
  'named': 'A library that asks again before the interval',
  'edits': [('session.ts',
             '              throw new RefusedRequest("register", changeRefusalWord(reply));\n'
             '            }\n'
             '            await this.sleep(reply.refusal.retry_after_ms);\n',
             '              throw new RefusedRequest("register", changeRefusalWord(reply));\n'
             '            }\n'
             '            await this.sleep(reply.refusal.retry_after_ms - 1_000);\n')],
  'test': 'store-answers',
  'rows': 'a part request of a registration in parts answered unavailable'},
 {'check': 'ts-v-store-answers',
  'case': 'case (a), a part request',
  'named': 'A library that asks again before the interval or never',
  'edits': [('session.ts',
             '          } else if (isRetryChangeRefusal(refusal)) await this.sleep(refusal.retry_after_ms);\n',
             '          } else if (isRetryChangeRefusal(refusal)) await new Promise<never>(() => {});\n')],
  'test': 'store-answers',
  'rows': 'a part request of a follow in parts answered unavailable with the 10 s of a hold'},
 {'check': 'ts-v-store-answers',
  'case': 'case (a), a tail check',
  'named': 'A library that asks again before the interval or never',
  'edits': [('session.ts',
             '        const held = this.sleep(refusal.retry_after_ms);\n',
             '        const held = new Promise<void>(() => {});\n')],
  'test': 'store-answers',
  'rows': 'a tail check answered unavailable with the 10 s of a hold'},
 {'check': 'ts-v-store-answers',
  'case': "case (b), a registration's part request",
  'named': 'A library that asks again before the interval or never',
  'edits': [('session.ts',
             '              throw new RefusedRequest("register", changeRefusalWord(reply));\n'
             '            }\n'
             '            await this.sleep(reply.refusal.retry_after_ms);\n',
             '              throw new RefusedRequest("register", changeRefusalWord(reply));\n'
             '            }\n'
             '            await new Promise<never>(() => {});\n')],
  'test': 'store-answers',
  'rows': 'a part request of a registration in parts answered unavailable'},
 {'check': 'ts-v-store-answers',
  'case': 'case (c), a change whose commit is stored',
  'named': 'that sends a change or a part request again under a new change id',
  'edits': [('session.ts',
             '          } else if (isRetryChangeRefusal(refusal)) await this.sleep(refusal.retry_after_ms);\n',
             '          } else if (isRetryChangeRefusal(refusal)) {\n'
             '            await this.sleep(refusal.retry_after_ms);\n'
             '            staged = client.stageChange(verb, { change: client.newChangeId(), topics });\n'
             '          }\n')],
  'test': 'store-answers',
  'rows': 'a follow whose landing wait timed out, answered unavailable with its commit stored'},
 {'check': 'ts-v-store-answers',
  'case': "case (b), a registration's part request",
  'named': 'that sends a change or a part request again under a new change id',
  'edits': [('session.ts',
             '              throw new RefusedRequest("register", changeRefusalWord(reply));\n'
             '            }\n'
             '            await this.sleep(reply.refusal.retry_after_ms);\n',
             '              throw new RefusedRequest("register", changeRefusalWord(reply));\n'
             '            }\n'
             '            await this.sleep(reply.refusal.retry_after_ms);\n'
             '            if (open()) return {};\n')],
  'test': 'store-answers',
  'rows': 'a part request of a registration in parts answered unavailable'},
 {'check': 'ts-v-store-answers',
  'case': 'case (d), a follow refused text_missing',
  'named': 'or that takes text_missing or authority_missing as a final error',
  'edits': [('context-change.ts',
             'const RESTORE_REFUSALS: readonly string[] = ["text_missing", "authority_missing"];\n',
             'const RESTORE_REFUSALS: readonly string[] = ["authority_missing"];\n')],
  'test': 'store-answers',
  'rows': 'a follow in parts whose commit is refused text_missing'},
 {'check': 'ts-v-store-answers',
  'case': 'case (d), a registration refused authority_missing',
  'named': 'or that takes text_missing or authority_missing as a final error',
  'edits': [('context-change.ts',
             'const RESTORE_REFUSALS: readonly string[] = ["text_missing", "authority_missing"];\n',
             'const RESTORE_REFUSALS: readonly string[] = ["text_missing"];\n')],
  'test': 'merged-view-changes',
  'rows': 'a commit refused authority_missing'},
 {'check': 'ts-v-forged-source',
  'case': '(1), (2), (8), (9)',
  'named': 'a library that hands (1), (2), (8) or (9) to the host',
  'edits': [('session.ts', '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n', '  if (false) {\n')],
  'test': 'forged-source',
  'rows': '\\(1\\) to \\(9\\), each copy read live'},
 {'check': 'ts-v-forged-source',
  'case': '(1), (2), (4), (5), (6), (8), (9)',
  'named': "that judges the envelope's topic in place of Envoy-Origin-Subject",
  'edits': [('session.ts',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n',
             '  if (!publisherSourceAllowed(read.envelope.source, read.envelope.topic)) {\n')],
  'test': 'forged-source',
  'rows': '\\(1\\) to \\(9\\), each copy read live'},
 {'check': 'ts-v-forged-source',
  'case': 'second run, in a catch-up answer',
  'named': 'that checks only the live path or only the catch-up path',
  'edits': [('session.ts',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n',
             '  if (accepted.frame.catchup_request_id === undefined && !publisherSourceAllowed(read.envelope.source, '
             'verified.origin.subject)) {\n')],
  'test': 'forged-source',
  'rows': '\\(1\\) to \\(9\\), each copy read in a catch-up answer'},
 {'check': 'ts-v-forged-source',
  'case': 'first run, live',
  'named': 'that checks only the live path or only the catch-up path',
  'edits': [('session.ts',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n',
             '  if (accepted.frame.catchup_request_id !== undefined && !publisherSourceAllowed(read.envelope.source, '
             'verified.origin.subject)) {\n')],
  'test': 'forged-source',
  'rows': '\\(1\\) to \\(9\\), each copy read live'},
 {'check': 'ts-v-forged-source',
  'case': '(8)',
  'named': 'that checks session copies only, so (8) reaches the host',
  'edits': [('session.ts',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n',
             '  if (!(accepted.frame.mailbox === "role") && !publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n')],
  'test': 'forged-source',
  'rows': '\\(1\\) to \\(9\\), each copy read live'},
 {'check': 'ts-v-forged-source',
  'case': '(10)',
  'named': "that checks the context's own mailboxes only, so (10) reaches the host",
  'edits': [('session.ts',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n',
             '  if (!(!(accepted.frame.mailbox === "role") && !(accepted.frame.mailbox_session === accepted.session)) && '
             '!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n')],
  'test': 'forged-source',
  'rows': "\\(10\\) and \\(11\\), read through the catch-up service's inherited read"},
 {'check': 'ts-v-forged-source',
  'case': '(12)',
  'named': 'that refuses (12)',
  'edits': [('session.ts',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject) || ((!(accepted.frame.mailbox === "role") && '
             '!(accepted.frame.mailbox_session === accepted.session)) && '
             'verified.origin.subject.startsWith("notifications.dispatch.agent."))) {\n')],
  'test': 'forged-source',
  'rows': "\\(12\\), a copy on Dispatch's session form"},
 {'check': 'ts-v-forged-source',
  'case': '(4)',
  'named': 'that refuses (4), (5), (6) or (7)',
  'edits': [('session.ts',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject) || (read.envelope.source === "dispatch" && '
             'verified.origin.subject.startsWith("notifications.dispatch.agent."))) {\n')],
  'test': 'forged-source',
  'rows': '\\(1\\) to \\(9\\), each copy read live'},
 {'check': 'ts-v-forged-source',
  'case': '(5), the copy from notifications.ci.',
  'named': 'that refuses (4), (5), (6) or (7)',
  'edits': [('session.ts',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject) || (read.envelope.source === "github" && '
             'verified.origin.subject.startsWith("notifications.ci."))) {\n')],
  'test': 'forged-source',
  'rows': '\\(1\\) to \\(9\\), each copy read live'},
 {'check': 'ts-v-forged-source',
  'case': '(6)',
  'named': 'that refuses (4), (5), (6) or (7)',
  'edits': [('session.ts',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject) || (read.envelope.source === "dispatch" && '
             'verified.origin.subject.startsWith("envoy.roles.v1.send.dispatch."))) {\n')],
  'test': 'forged-source',
  'rows': '\\(1\\) to \\(9\\), each copy read live'},
 {'check': 'ts-v-forged-source',
  'case': '(7)',
  'named': 'that refuses (4), (5), (6) or (7)',
  'edits': [('session.ts',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject) || (read.envelope.source === "agent" && '
             'verified.origin.subject.startsWith("envoy.roles.v1.send.session."))) {\n')],
  'test': 'forged-source',
  'rows': '\\(1\\) to \\(9\\), each copy read live'},
 {'check': 'ts-v-forged-source',
  'case': '(9)',
  'named': 'that still takes dispatch from the legacy agent form on top of the table, so (9) reaches the host',
  'edits': [('session.ts',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n',
             '  if (!(read.envelope.source === "dispatch" && /^notifications\\.agent\\.[^.]+$/.test(verified.origin.subject)) && '
             '!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n')],
  'test': 'forged-source',
  'rows': '\\(1\\) to \\(9\\), each copy read live'},
 {'check': 'ts-v-forged-source',
  'case': '(1), (2), (9)',
  'named': 'that moves the position past a refused copy before its dead letter',
  'edits': [('session.ts',
             '          this.deadLetter(accepted, read.refused).then((end) =>\n'
             '            end === "recover" ? "recover" : () => this.passEnded(accepted, end)\n'
             '          ),\n',
             '          Promise.resolve(async () => {\n'
             '            await this.commitCopy(accepted, "refused");\n'
             '            void this.deadLetter(accepted, read.refused);\n'
             '          }),\n')],
  'test': 'forged-source',
  'rows': '\\(1\\) to \\(9\\), each copy read live'},
 {'check': 'ts-v-forged-source',
  'case': 'third run, live, a session copy',
  'named': 'or that keeps its own lane list on any path, live, catch-up or inherited read, session or role',
  'edits': [('session.ts',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n',
             '  const lanes: Record<string, string[]> = {\n'
             '    dispatch: ["notifications.dispatch.", "envoy.roles.v1.send.dispatch."],\n'
             '    github: ["notifications.github.", "notifications.ci."],\n'
             '  };\n'
             '  const listed =\n'
             '    ["", "agent"].includes(read.envelope.source) ||\n'
             '    (lanes[read.envelope.source] ?? []).some((lane) => verified.origin.subject.startsWith(lane));\n'
             '  if (!((accepted.frame.catchup_request_id === undefined && accepted.frame.mailbox_session === accepted.session) ? listed : '
             'publisherSourceAllowed(read.envelope.source, verified.origin.subject))) {\n')],
  'test': 'forged-source',
  'rows': 'each copy read live: \\(1\\) and the github copy of \\(8\\) reach the host once'},
 {'check': 'ts-v-forged-source',
  'case': 'third run, live, a role copy',
  'named': 'or that keeps its own lane list on any path, live, catch-up or inherited read, session or role',
  'edits': [('session.ts',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n',
             '  const lanes: Record<string, string[]> = {\n'
             '    dispatch: ["notifications.dispatch.", "envoy.roles.v1.send.dispatch."],\n'
             '    github: ["notifications.github.", "notifications.ci."],\n'
             '  };\n'
             '  const listed =\n'
             '    ["", "agent"].includes(read.envelope.source) ||\n'
             '    (lanes[read.envelope.source] ?? []).some((lane) => verified.origin.subject.startsWith(lane));\n'
             '  if (!((accepted.frame.catchup_request_id === undefined && accepted.frame.mailbox === "role") ? listed : '
             'publisherSourceAllowed(read.envelope.source, verified.origin.subject))) {\n')],
  'test': 'forged-source',
  'rows': 'each copy read live: \\(1\\) and the github copy of \\(8\\) reach the host once'},
 {'check': 'ts-v-forged-source',
  'case': 'third run, in a catch-up answer, a session copy',
  'named': 'or that keeps its own lane list on any path, live, catch-up or inherited read, session or role',
  'edits': [('session.ts',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n',
             '  const lanes: Record<string, string[]> = {\n'
             '    dispatch: ["notifications.dispatch.", "envoy.roles.v1.send.dispatch."],\n'
             '    github: ["notifications.github.", "notifications.ci."],\n'
             '  };\n'
             '  const listed =\n'
             '    ["", "agent"].includes(read.envelope.source) ||\n'
             '    (lanes[read.envelope.source] ?? []).some((lane) => verified.origin.subject.startsWith(lane));\n'
             '  if (!((accepted.frame.catchup_request_id !== undefined && accepted.frame.mailbox_session === accepted.session) ? listed : '
             'publisherSourceAllowed(read.envelope.source, verified.origin.subject))) {\n')],
  'test': 'forged-source',
  'rows': 'each copy read in a catch-up answer: \\(1\\) and the github copy of \\(8\\) reach the host once'},
 {'check': 'ts-v-forged-source',
  'case': 'third run, in a catch-up answer, a role copy',
  'named': 'or that keeps its own lane list on any path, live, catch-up or inherited read, session or role',
  'edits': [('session.ts',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n',
             '  const lanes: Record<string, string[]> = {\n'
             '    dispatch: ["notifications.dispatch.", "envoy.roles.v1.send.dispatch."],\n'
             '    github: ["notifications.github.", "notifications.ci."],\n'
             '  };\n'
             '  const listed =\n'
             '    ["", "agent"].includes(read.envelope.source) ||\n'
             '    (lanes[read.envelope.source] ?? []).some((lane) => verified.origin.subject.startsWith(lane));\n'
             '  if (!((accepted.frame.catchup_request_id !== undefined && accepted.frame.mailbox === "role") ? listed : '
             'publisherSourceAllowed(read.envelope.source, verified.origin.subject))) {\n')],
  'test': 'forged-source',
  'rows': 'each copy read in a catch-up answer: \\(1\\) and the github copy of \\(8\\) reach the host once'},
 {'check': 'ts-v-forged-source',
  'case': 'third run, through the inherited read',
  'named': 'or that keeps its own lane list on any path, live, catch-up or inherited read, session or role',
  'edits': [('session.ts',
             '  if (!publisherSourceAllowed(read.envelope.source, verified.origin.subject)) {\n',
             '  const lanes: Record<string, string[]> = {\n'
             '    dispatch: ["notifications.dispatch.", "envoy.roles.v1.send.dispatch."],\n'
             '    github: ["notifications.github.", "notifications.ci."],\n'
             '  };\n'
             '  const listed =\n'
             '    ["", "agent"].includes(read.envelope.source) ||\n'
             '    (lanes[read.envelope.source] ?? []).some((lane) => verified.origin.subject.startsWith(lane));\n'
             '  if (!((!(accepted.frame.mailbox === "role") && !(accepted.frame.mailbox_session === accepted.session)) ? listed : '
             'publisherSourceAllowed(read.envelope.source, verified.origin.subject))) {\n')],
  'test': 'forged-source',
  'rows': 'through the inherited read: \\(10\\) reaches the host once'}]
UNPLANTED, UNTESTED = [], []
