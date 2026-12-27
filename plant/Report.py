"""Generated from faults-old."""
FAULTS = [{'check': 'ts-v-report-before-replacement',
  'case': 'schedule (1) and (a)',
  'named': "a library that acknowledges before the host's success",
  'edits': [('session.ts',
             '    for (;;) {\n'
             '      const answer = await this.askHost(() => this.host.reportGap(report));\n'
             '      if (!open()) return "closed";\n'
             '      if (answer === "applied" || answer === "already-applied") break;\n'
             '      await this.sleep(this.periods.hostRetryMs);\n'
             '      if (!open()) return "closed";\n'
             '    }',
             '    void this.askHost(() => this.host.reportGap(report));')],
  'test': 'report-before-replacement',
  'rows': '\\(1, a\\)'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'schedule (9), second history',
  'named': 'one that skips a report for an equal binding',
  'edits': [('session.ts',
             'const served = new Map<string, Session>();',
             'const served = new Map<string, Session>();\nconst skippedEqualBindings = new Set<string>();'),
            ('session.ts',
             '    const report = this.challengeReport(binding, topics);\n    if (this.wasRegistered) this.unsavedChallenge = report;',
             '    const equalKey = JSON.stringify({ ...binding, at: "" });\n'
             '    if (skippedEqualBindings.has(equalKey)) return "settled";\n'
             '    skippedEqualBindings.add(equalKey);\n'
             '    const report = this.challengeReport(binding, topics);\n'
             '    if (this.wasRegistered) this.unsavedChallenge = report;')],
  'test': 'report-before-replacement',
  'rows': '\\(9, second history\\)'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'schedule (11)',
  'named': 'one that sends the acknowledged registration under its old change id',
  'edits': [('session.ts',
             '    let challenge = challenged;\n'
             '    for (;;) {\n'
             '      const settled =\n'
             '        challenge === undefined ? undefined : await this.settleChallenge(challenge, topics, open);\n'
             '      if (settled === "closed") return false;\n'
             '      const staged = client.stageChange("register", {\n'
             '        change: client.newChangeId(),',
             '    let challenge = challenged;\n'
             '    const reusedChange = client.newChangeId();\n'
             '    for (;;) {\n'
             '      const settled =\n'
             '        challenge === undefined ? undefined : await this.settleChallenge(challenge, topics, open);\n'
             '      if (settled === "closed") return false;\n'
             '      const staged = client.stageChange("register", {\n'
             '        change: reusedChange,')],
  'test': 'report-before-replacement',
  'rows': '\\(11, found change over lost head\\)'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'schedule (2)',
  'named': 'one that sends a full-set registration on a marker',
  'edits': [('session.ts',
             '  private async checkPair(accepted: AcceptedFrame, activated: boolean): Promise<Handled> {\n'
             '    const acceptance = this.acceptance as FrameAcceptance;\n'
             '    if (marksRegistration(accepted.frame.item, (this.keeper as PositionKeeper).current())) {\n'
             '      return "done";\n'
             '    }\n'
             '    const reply = await this.tailDecides(() => this.sendTail());\n'
             '    if (reply !== undefined && "result" in reply) {\n'
             '      if (this.takeTailRegistration(reply.result)) return "done";\n'
             '      this.passMarker(accepted, activated);\n'
             '    } else {\n'
             '      await this.recovery;\n'
             '    }\n'
             '    this.act(acceptance.pairChecked());\n'
             '    return "done";\n'
             '  }',
             '  private async checkPair(accepted: AcceptedFrame, _activated: boolean): Promise<Handled> {\n'
             '    const acceptance = this.acceptance as FrameAcceptance;\n'
             '    if (marksRegistration(accepted.frame.item, (this.keeper as PositionKeeper).current())) {\n'
             '      return "done";\n'
             '    }\n'
             '    this.recover();\n'
             '    await this.recovery;\n'
             '    this.act(acceptance.pairChecked());\n'
             '    return "done";\n'
             '  }')],
  'test': 'report-before-replacement',
  'rows': '\\(2\\) a registration started by a marker'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'delivery-v-unknown-marker (own mailbox)',
  'named': 'one that ignores a context_unknown marker',
  'edits': [('session.ts',
             '  private async handleGapMarker(work: Work, accepted: AcceptedGap): Promise<Handled> {\n'
             '    if (!(await this.tellGap(this.markerReport(accepted)))) return "wait";',
             '  private async handleGapMarker(work: Work, accepted: AcceptedGap): Promise<Handled> {\n'
             '    if (\n'
             '      accepted.frame.item.gap.kind === "context_unknown" &&\n'
             '      accepted.frame.item.gap.context === this.context\n'
             '    ) {\n'
             '      return "done";\n'
             '    }\n'
             '    if (!(await this.tellGap(this.markerReport(accepted)))) return "wait";')],
  'test': 'report-before-replacement',
  'rows': '\\(UM1, UM2, e\\)'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'delivery-v-unknown-marker (merged view)',
  'named': 'one that ignores a context_unknown marker ... read through its merged view',
  'edits': [('session.ts',
             '  private async handleGapMarker(work: Work, accepted: AcceptedGap): Promise<Handled> {\n'
             '    if (!(await this.tellGap(this.markerReport(accepted)))) return "wait";',
             '  private async handleGapMarker(work: Work, accepted: AcceptedGap): Promise<Handled> {\n'
             '    if (\n'
             '      accepted.frame.item.gap.kind === "context_unknown" &&\n'
             '      work.kind === "frame" &&\n'
             '      !work.activated\n'
             '    ) {\n'
             '      return "done";\n'
             '    }\n'
             '    if (!(await this.tellGap(this.markerReport(accepted)))) return "wait";')],
  'test': 'report-before-replacement',
  'rows': '\\(UM1, UM2, e\\)'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'delivery-v-unknown-marker',
  'named': "a report keyed by the marker's copy id, which gives the host one record for each mailbox of S",
  'edits': [('session.ts',
             '      recordKey: contextGapRecordKey(ctx, gapLossRecordKey(gap.loss as string)),',
             '      recordKey: contextGapRecordKey(ctx, `${accepted.frame.subject}:${accepted.frame.sequence}`),')],
  'test': 'report-before-replacement',
  'rows': '\\(UM1, UM2, e\\)'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'schedule (4), (6), (9)',
  'named': 'one whose report carries no context or record key, so a second loss is answered already-applied',
  'edits': [('session.ts',
             '      recordKey: contextGapRecordKey(this.context, gapChallengeRecordKey(binding)),',
             '      recordKey: `context ${binding.reason}`,')],
  'test': 'report-before-replacement',
  'rows': '\\(9, second history\\)'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'schedule (9)',
  'named': 'one that registers a missing head without asking its host',
  'edits': [('session.ts',
             '    if (head !== undefined) {\n'
             '      for (;;) {\n'
             '        const answer = await this.askHost(() =>\n'
             '          this.host.contextIsNew(this.session, this.context, challenge.generation_seen)\n'
             '        );\n'
             '        if (!open()) return "closed";\n'
             '        if (answer === "new") return "new";\n'
             '        if (answer === "known") break;\n'
             '        await this.sleep(this.periods.hostRetryMs);\n'
             '        if (!open()) return "closed";\n'
             '      }\n'
             '    }',
             '    if (head !== undefined) return "new";')],
  'test': 'report-before-replacement',
  'rows': '\\(9\\) a new context of a minted session'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'schedule (9)',
  'named': "one that passes contextIsNew no generation_seen or another than the challenge's",
  'edits': [('session.ts',
             '        const answer = await this.askHost(() =>\n'
             '          this.host.contextIsNew(this.session, this.context, challenge.generation_seen)\n'
             '        );',
             '        const answer = await this.askHost(() =>\n'
             '          this.host.contextIsNew(this.session, this.context, undefined)\n'
             '        );')],
  'test': 'report-before-replacement',
  'rows': '\\(9\\) a new context of a minted session'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'schedule (9)',
  'named': 'one that reports a gap for a new context that its host answers new',
  'edits': [('session.ts',
             '        if (answer === "new") return "new";\n        if (answer === "known") break;',
             '        if (answer === "new" || answer === "known") break;')],
  'test': 'report-before-replacement',
  'rows': '\\(9\\) a new context of a minted session'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'case (a)',
  'named': 'one that takes wait ... as success ... in (a)',
  'edits': [('session.ts',
             '      if (answer === "applied" || answer === "already-applied") break;',
             '      if (answer === "applied" || answer === "already-applied" || answer === "wait") break;')],
  'test': 'report-before-replacement',
  'rows': '\\(1, a\\)'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'case (a)',
  'named': 'one that takes ... an error as success ... in (a)',
  'edits': [('session.ts',
             '      if (answer === "applied" || answer === "already-applied") break;',
             '      if (answer === "applied" || answer === "already-applied" || answer === undefined) break;')],
  'test': 'report-before-replacement',
  'rows': '\\(1, a\\)'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'case (a)',
  'named': 'or stops after an error in (a)',
  'edits': [('session.ts',
             '      const answer = await this.askHost(() => this.host.reportGap(report));',
             '      const answer = await this.host.reportGap(report);')],
  'test': 'report-before-replacement',
  'rows': '\\(1, a\\)'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'case (b)',
  'named': 'one that takes a failed contextIsNew as known ... in (b)',
  'edits': [('session.ts',
             '        if (answer === "new") return "new";\n        if (answer === "known") break;',
             '        if (answer === "new") return "new";\n        if (answer === "known" || answer === undefined) break;')],
  'test': 'report-before-replacement',
  'rows': '\\(b\\) a contextIsNew call'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'case (b)',
  'named': 'one that takes a failed contextIsNew ... as new in (b)',
  'edits': [('session.ts',
             '        if (answer === "new") return "new";\n        if (answer === "known") break;',
             '        if (answer === "new" || answer === undefined) return "new";\n        if (answer === "known") break;')],
  'test': 'report-before-replacement',
  'rows': '\\(b\\) a contextIsNew call'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'case (c) and (d)',
  'named': 'one that asks its host over every unknown challenge, which shows no gap in (c)',
  'edits': [('session.ts',
             'function missingHead(binding: EnvoyContextBinding): "no_value" | "creation" | undefined {\n'
             '  if (binding.reason !== "unknown") return undefined;\n'
             '  if (binding.state === sha256("")) return "no_value";\n'
             '  if (binding.state === sha256(encodeCatchup("CatchupContextCreation", { create: true }))) {\n'
             '    return "creation";\n'
             '  }\n'
             '  return undefined;\n'
             '}',
             'function missingHead(binding: EnvoyContextBinding): "no_value" | "creation" | undefined {\n'
             '  if (binding.reason !== "unknown") return undefined;\n'
             '  return "no_value";\n'
             '}')],
  'test': 'report-before-replacement',
  'rows': '\\(c, ENVOY_NOTIFICATIONS restore\\)'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'case (f)',
  'named': "one that reports context_unknown for its own acknowledged registration's creation record, or calls contextIsNew for it a "
           'second time, in (f)',
  'edits': [('session.ts', '    if (head === "creation" && this.ownCreationRecord) return "settled";', '')],
  'test': 'report-before-replacement',
  'rows': '\\(f\\) one session registers two new contexts'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'case (g)',
  'named': "one that skips the question for another run's creation record in (g)",
  'edits': [('session.ts',
             '    if (head === "creation" && this.ownCreationRecord) return "settled";',
             '    if (head === "creation") return "settled";')],
  'test': 'report-before-replacement',
  'rows': '\\(g\\) a later run of the session'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'case (e)',
  'named': 'one whose reload list includes the pending change ... in (e)',
  'edits': [('session.ts',
             '      reload: issueReloadHints(topics),',
             '      reload: issueReloadHints([\n'
             '        ...topics,\n'
             '        ...[...this.pendingChanges]\n'
             '          .filter((pending) => pending.verb === "follow")\n'
             '          .flatMap((pending) => pending.topics),\n'
             '      ]),')],
  'test': 'report-before-replacement',
  'rows': "\\(e\\) a challenge's report"},
 {'check': 'ts-v-report-before-replacement',
  'case': 'case (e)',
  'named': 'one whose reload list ... leaves out the committed follow ... in (e)',
  'edits': [('session.ts',
             '  private applied(verb: NativeChangeVerb, topics: readonly string[]): void {\n'
             '    const held = this.follows ?? [];\n'
             '    this.follows =\n'
             '      verb === "follow"\n'
             '        ? [...held, ...topics.filter((topic) => !held.includes(topic))]\n'
             '        : held.filter((topic) => !topics.includes(topic));\n'
             '  }',
             '  private applied(_verb: NativeChangeVerb, _topics: readonly string[]): void {}')],
  'test': 'report-before-replacement',
  'rows': "\\(e\\) a challenge's report"},
 {'check': 'ts-v-report-before-replacement',
  'case': 'case (e)',
  'named': "one whose reload list ... takes the reading context's follows ... in (e)",
  'edits': [('session.ts',
             '      reload: served.get(servedKey(this.session, ctx))?.reloadHints() ?? [],',
             '      reload: this.reloadHints(),')],
  'test': 'report-before-replacement',
  'rows': '\\(UM1, UM2, e\\)'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'case (e)',
  'named': 'one whose reload list ... gives the two copies of one loss different lists ... in (e)',
  'edits': [('session.ts',
             '      reload: served.get(servedKey(this.session, ctx))?.reloadHints() ?? [],',
             '      reload: ctx === this.context ? this.reloadHints() : [],')],
  'test': 'report-before-replacement',
  'rows': '\\(UM1, UM2, e\\)'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'case (e)',
  'named': 'or gives a context it does not serve a list, in (e)',
  'edits': [('session.ts',
             '      reload: served.get(servedKey(this.session, ctx))?.reloadHints() ?? [],',
             '      reload: served.get(servedKey(this.session, ctx))?.reloadHints() ?? this.reloadHints(),')],
  'test': 'report-before-replacement',
  'rows': '\\(UM1, UM2, e\\)'},
 {'check': 'ts-v-report-before-replacement',
  'case': 'schedule (13)',
  'named': 'a library that retries under a new change id in (13), so the change applies twice',
  'edits': [('session.ts',
             '      const staged = client.stageChange("register", {\n'
             '        change: client.newChangeId(),\n'
             '        scope,\n'
             '        read_only,\n'
             '        projects,\n'
             '        topics,\n'
             '        ...(challenge === undefined ? {} : { acknowledges: challenge.challenge }),\n'
             '      });\n'
             '      if (settled === "new") this.ownCreationRecord = true;\n'
             '      const registered = await this.registerChange(staged, topics, open);',
             '      const makeStaged = () =>\n'
             '        client.stageChange("register", {\n'
             '          change: client.newChangeId(),\n'
             '          scope,\n'
             '          read_only,\n'
             '          projects,\n'
             '          topics,\n'
             '          ...(challenge === undefined ? {} : { acknowledges: challenge.challenge }),\n'
             '        });\n'
             '      const staged = makeStaged();\n'
             '      if (settled === "new") this.ownCreationRecord = true;\n'
             '      const registered = await this.registerChange(staged, topics, open, makeStaged);'),
            ('session.ts',
             '  private async registerChange(\n'
             '    staged: ContextChange<"register">,\n'
             '    topics: readonly string[],\n'
             '    open: () => boolean\n'
             '  ): Promise<boolean | { readonly challenge?: EnvoyContextChallenge }> {',
             '  private async registerChange(\n'
             '    staged: ContextChange<"register">,\n'
             '    topics: readonly string[],\n'
             '    open: () => boolean,\n'
             '    restage?: () => ContextChange<"register">\n'
             '  ): Promise<boolean | { readonly challenge?: EnvoyContextChallenge }> {'),
            ('session.ts',
             '            if (!("refusal" in reply) || !isRetryChangeRefusal(reply.refusal)) {\n'
             '              throw new RefusedRequest("register", changeRefusalWord(reply));\n'
             '            }\n'
             '            await this.sleep(reply.refusal.retry_after_ms);\n'
             '            break;',
             '            if (!("refusal" in reply) || !isRetryChangeRefusal(reply.refusal)) {\n'
             '              throw new RefusedRequest("register", changeRefusalWord(reply));\n'
             '            }\n'
             '            await this.sleep(reply.refusal.retry_after_ms);\n'
             '            if (restage !== undefined) staged = restage();\n'
             '            break;')],
  'test': 'report-before-replacement',
  'rows': '\\(13\\) an acknowledged registration'},
 {'check': 'ts-v-pair-change',
  'case': 'first run',
  'named': 'a library that keeps its old pair after the marker',
  'edits': [('session.ts',
             '    const reply = await this.tailDecides(() => this.sendTail());\n'
             '    if (reply !== undefined && "result" in reply) {\n'
             '      if (this.takeTailRegistration(reply.result)) return "done";\n'
             '      this.passMarker(accepted, activated);',
             '    const reply = await this.tailDecides(() => this.sendTail());\n'
             '    if (reply !== undefined && "result" in reply) {\n'
             '      this.passMarker(accepted, activated);')],
  'test': 'pair-change',
  'rows': '\\(1\\) a marker naming another pair'},
 {'check': 'ts-v-pair-change',
  'case': 'third run',
  'named': 'is not activated and takes a rebuilt marker of the same pair as a change',
  'edits': [('session.ts', '    if (!acceptance.activated()) {\n      this.takeTailRegistration(result);\n      return;\n    }', ''),
            ('frame-acceptance.ts',
             '  private pairCheck: bigint | undefined;',
             '  private pairCheck: bigint | undefined;\n  private readonly takenAsChange = new Set<bigint>();'),
            ('frame-acceptance.ts',
             '    if (frame.subject === this.ownMailbox) {\n'
             '      if (\n'
             '        this.merged &&\n'
             '        frame.sequence > this.floor &&\n'
             '        isActivationPoint(frame, this.registration, this.restore)\n'
             '      ) {',
             '    if (frame.subject === this.ownMailbox) {\n'
             '      if (\n'
             '        this.merged &&\n'
             '        this.restore !== undefined &&\n'
             '        frame.sequence > this.restore.restoredThrough &&\n'
             '        this.markerPair(frame) === "own" &&\n'
             '        !this.takenAsChange.has(frame.sequence)\n'
             '      ) {\n'
             '        this.takenAsChange.add(frame.sequence);\n'
             '        out.push(this.viewAgain(buffered));\n'
             '        return true;\n'
             '      }\n'
             '      if (\n'
             '        this.merged &&\n'
             '        frame.sequence > this.floor &&\n'
             '        isActivationPoint(frame, this.registration, this.restore)\n'
             '      ) {')],
  'test': 'pair-change',
  'rows': '\\(3\\) R1 retired for absence'},
 {'check': 'ts-v-pair-change',
  'case': 'second and third runs',
  'named': "takes a marker's pair without asking catch-up",
  'edits': [('session.ts', '  publisherSourceAllowed,', '  publisherSourceAllowed,\n  registrationStream,'),
            ('session.ts',
             '  private async checkPair(accepted: AcceptedFrame, activated: boolean): Promise<Handled> {\n'
             '    const acceptance = this.acceptance as FrameAcceptance;\n'
             '    if (marksRegistration(accepted.frame.item, (this.keeper as PositionKeeper).current())) {\n'
             '      return "done";\n'
             '    }\n'
             '    const reply = await this.tailDecides(() => this.sendTail());\n'
             '    if (reply !== undefined && "result" in reply) {\n'
             '      if (this.takeTailRegistration(reply.result)) return "done";\n'
             '      this.passMarker(accepted, activated);\n'
             '    } else {\n'
             '      await this.recovery;\n'
             '    }\n'
             '    this.act(acceptance.pairChecked());\n'
             '    return "done";\n'
             '  }',
             '  private async checkPair(accepted: AcceptedFrame, _activated: boolean): Promise<Handled> {\n'
             '    const acceptance = this.acceptance as FrameAcceptance;\n'
             '    if (marksRegistration(accepted.frame.item, (this.keeper as PositionKeeper).current())) {\n'
             '      return "done";\n'
             '    }\n'
             '    if (accepted.frame.item.type === "marker" && accepted.frame.item.marker === "registration") {\n'
             '      const keeper = this.keeper as PositionKeeper;\n'
             '      const cur = keeper.current();\n'
             '      const seq = Number(accepted.frame.item.marker_source.seq);\n'
             '      const stream = registrationStream(accepted.frame.item.marker_source.stream_id);\n'
             '      this.takeRegistration({\n'
             '        commit: {\n'
             '          change: "marker",\n'
             '          seq,\n'
             '          registration_seq: seq,\n'
             '          registration_stream: stream,\n'
             '          watermark: { seq: cur.accounted_seq, at: cur.accounted_at ?? new Date(0).toISOString() },\n'
             '        },\n'
             '        mailbox_stream_id: accepted.frame.mailbox_stream_id,\n'
             '        accounted_seq: cur.accounted_seq,\n'
             '        ...(cur.accounted_at === undefined ? {} : { accounted_at: cur.accounted_at }),\n'
             '      });\n'
             '      this.requestCatchup();\n'
             '      return "done";\n'
             '    }\n'
             '    this.act(acceptance.pairChecked());\n'
             '    return "done";\n'
             '  }')],
  'test': 'pair-change',
  'rows': '\\(2\\) after R2, a restore of ENVOY_MAILBOXES'},
 {'check': 'ts-v-pair-change',
  'case': 'first run / retried registration / q7',
  'named': 'keeps its watermark of the old pair',
  'edits': [('positions.ts',
             '      const keepsWatermark =\n'
             '        retry &&\n'
             '        (current.accounted_seq > accounted_seq ||\n'
             '          (current.accounted_seq === accounted_seq &&\n'
             '            storedTime(current.accounted_at) > storedTime(accounted_at)));',
             '      const keepsWatermark = current.accounted_at !== undefined;')],
  'test': 'pair-change',
  'rows': 'a registration again whose resolved pair changed'},
 {'check': 'ts-v-pair-change',
  'case': "first run / follow under another process's registration",
  'named': 'computes a first watermark of its own',
  'edits': [('session.ts',
             '    ...(watermark.mailbox_stream_id !== identity\n'
             '      ? { accounted_seq: 0 }\n'
             '      : { accounted_seq, ...(accounted_at === undefined ? {} : { accounted_at }) }),',
             '    accounted_seq: watermark.seq,\n    accounted_at: watermark.at,')],
  'test': 'pair-change',
  'rows': 'a follow that commits under a registration another process made'},
 {'check': 'ts-v-pair-change',
  'case': 'second run',
  'named': 'activates at the kept marker M1',
  'edits': [('activation.ts', '  return restore === undefined || frame.sequence > restore.restoredThrough;', '  return true;')],
  'test': 'merged-view-restore',
  'rows': "\\(1\\) O's registration marker, which the restore kept below restored_through"},
 {'check': 'ts-v-pair-change',
  'case': "second run's variant",
  'named': "activates at the first rebuild_complete above restored_through in the second run's variant",
  'edits': [('activation.ts',
             '  if (\n'
             '    item.type !== "marker" ||\n'
             '    item.marker !== "registration" ||\n'
             '    registration === undefined ||\n'
             '    item.marker_source.seq !== BigInt(registration.registration_seq) ||\n'
             '    !markerStreamIsRegistrations(item.marker_source.stream_id, registration.registration_stream)\n'
             '  ) {\n'
             '    return false;\n'
             '  }',
             '  if (item.type === "marker" && item.marker === "rebuild_complete") {\n'
             '    return restore === undefined || frame.sequence > restore.restoredThrough;\n'
             '  }\n'
             '  if (\n'
             '    item.type !== "marker" ||\n'
             '    item.marker !== "registration" ||\n'
             '    registration === undefined ||\n'
             '    item.marker_source.seq !== BigInt(registration.registration_seq) ||\n'
             '    !markerStreamIsRegistrations(item.marker_source.stream_id, registration.registration_stream)\n'
             '  ) {\n'
             '    return false;\n'
             '  }'),
            ('session.ts',
             '      activated:\n        activated && (position.activated === true || marksRegistration(frame.item, position)),',
             '      activated:\n'
             '        activated &&\n'
             '        (position.activated === true ||\n'
             '          marksRegistration(frame.item, position) ||\n'
             '          (frame.item.type === "marker" && frame.item.marker === "rebuild_complete")),')],
  'test': 'merged-view-restore',
  'rows': '\\(3b\\) first run'},
 {'check': 'ts-v-pair-change',
  'case': 'fourth run',
  'named': 'ignores a marker naming a pair it held before',
  'edits': [('frame-acceptance.ts',
             '  private registration: RegistrationPair | undefined;',
             '  private registration: RegistrationPair | undefined;\n  private readonly heldPairs: RegistrationPair[] = [];'),
            ('frame-acceptance.ts',
             '    this.registration = {\n'
             '      registration_seq: registration.registration_seq,\n'
             '      registration_stream: registration.registration_stream,\n'
             '    };',
             '    this.registration = {\n'
             '      registration_seq: registration.registration_seq,\n'
             '      registration_stream: registration.registration_stream,\n'
             '    };\n'
             '    this.heldPairs.push(this.registration);'),
            ('frame-acceptance.ts',
             '    return item.marker_source.seq === BigInt(registration.registration_seq) &&\n'
             '      markerStreamIsRegistrations(item.marker_source.stream_id, registration.registration_stream)\n'
             '      ? "own"\n'
             '      : "other";',
             '    if (\n'
             '      item.marker_source.seq === BigInt(registration.registration_seq) &&\n'
             '      markerStreamIsRegistrations(item.marker_source.stream_id, registration.registration_stream)\n'
             '    ) {\n'
             '      return "own";\n'
             '    }\n'
             '    const seen = this.heldPairs.some(\n'
             '      (pair) =>\n'
             '        item.marker_source.seq === BigInt(pair.registration_seq) &&\n'
             '        markerStreamIsRegistrations(item.marker_source.stream_id, pair.registration_stream)\n'
             '    );\n'
             '    return seen ? undefined : "other";')],
  'test': 'pair-change',
  'rows': '\\(4\\) a pair from old to new and back:'},
 {'check': 'ts-v-pair-change',
  'case': 'fourth run',
  'named': 'activates at the first old35 marker in the fourth run',
  'edits': [('frame-acceptance.ts',
             '      if (\n'
             '        this.merged &&\n'
             '        frame.sequence > this.floor &&\n'
             '        isActivationPoint(frame, this.registration, this.restore)\n'
             '      ) {',
             '      if (\n        this.merged &&\n        isActivationPoint(frame, this.registration, this.restore)\n      ) {')],
  'test': 'pair-change',
  'rows': '\\(4\\) a pair from old to new and back:'},
 {'check': 'ts-v-pair-change',
  'case': 'fourth run variants (a), (b), (c)',
  'named': 'a library to which a second marker of its own pair changes nothing misses the copy at new37 in (a), (b) and (c)',
  'edits': [('frame-acceptance.ts',
             '    if (!this.merged && this.markerPair(frame) === "own") {\n'
             '      out.push(this.viewAgain(buffered));\n'
             '      return true;\n'
             '    }',
             ''),
            ('frame-acceptance.ts',
             '    if (this.markerPair(frame) === "own") {\n      out.push(this.viewAgain(buffered));\n      return true;\n    }',
             '')],
  'test': 'pair-change',
  'rows': "a later marker of the library's own pair tail-checks"},
 {'check': 'ts-v-pair-change',
  'case': 'fourth run variant (a)',
  'named': 'one that acts on a second own marker only in a live frame misses it in (a)',
  'edits': [('frame-acceptance.ts',
             '    if (!this.merged && this.markerPair(frame) === "own") {\n'
             '      out.push(this.viewAgain(buffered));\n'
             '      return true;\n'
             '    }',
             '')],
  'test': 'merged-view-restore',
  'rows': '\\(q8\\) as q2, but X and the second marker of A are stored while the session is stopped'},
 {'check': 'ts-v-pair-change',
  'case': 'fourth run variants (b) and (c)',
  'named': 'one that writes activated again before it reads the marker at which it next activates, since the pair is its own, stores a '
           'position that holds activated too early in (b) and (c)',
  'edits': [('positions.ts',
             '      return retry ? moved : deactivated(moved);',
             '      return holdsRegistration(current, commit) ? moved : deactivated(moved);')],
  'test': 'pair-change',
  'rows': "a later marker of the library's own pair tail-checks"},
 {'check': 'ts-v-pair-change',
  'case': 'fourth run variant (d)',
  'named': "one that at a start whose tail answer names another pair only drops activated, and keeps its record's pair and read_seq, "
           'misses that copy in (d)',
  'edits': [('session.ts',
             '  private takeStartPair(result: CatchupTailResult): void {\n'
             '    if (!this.namesAnotherPair(result)) return;\n'
             '    this.takeRegistration(tailRegistrationAnswer(result.registration, result.mailbox_stream_id));\n'
             '  }',
             '  private takeStartPair(_result: CatchupTailResult): void {}')],
  'test': 'merged-view-restore',
  'rows': "\\(q4\\) as q1, but the session stops once N has passed B's marker"},
 {'check': 'ts-v-pair-change',
  'case': 'fourth run variant (e)',
  'named': 'one that takes the activation bound from restored_through alone reads its view again and again in (e)',
  'edits': [('frame-acceptance.ts',
             '        this.merged &&\n'
             '        frame.sequence > this.floor &&\n'
             '        isActivationPoint(frame, this.registration, this.restore)',
             '        this.merged &&\n        isActivationPoint(frame, this.registration, this.restore)')],
  'test': 'merged-view-restore',
  'rows': '\\(q10\\) as q2, but ENVOY_MAILBOXES was restored'},
 {'check': 'ts-v-pair-change',
  'case': 'fourth run variant (e), second round',
  'named': "one that lowers its mailbox_seq when its view reads an old copy of its own again reads its view again and again in (e)'s "
           'second round',
  'edits': [('positions.ts',
             '      const mailboxSeq = event.activated\n'
             '        ? Math.max(position.mailbox_seq, event.seq)\n'
             '        : position.mailbox_seq;',
             '      const mailboxSeq = event.activated\n        ? Math.max(position.mailbox_seq, event.seq)\n        : event.seq;')],
  'test': 'pair-change',
  'rows': "a later marker of the library's own pair tail-checks"},
 {'check': 'ts-v-pair-change',
  'case': "fourth run's last variant",
  'named': "one that takes a tail answer that names its own pair as a changed pair on an older registration's marker never goes live again "
           'in the last variant',
  'edits': [('session.ts',
             '    if (reply !== undefined && "result" in reply) {\n'
             '      if (this.takeTailRegistration(reply.result)) return "done";\n'
             '      this.passMarker(accepted, activated);\n'
             '    } else {',
             '    if (reply !== undefined && "result" in reply) {\n'
             '      this.restartView(reply.result);\n'
             '      return "done";\n'
             '    } else {')],
  'test': 'pair-change',
  'rows': '\\(3\\) R1 retired for absence'},
 {'check': 'ts-v-pair-change',
  'case': 'first and seventh runs',
  'named': 'sends a full-set registration on a marker',
  'edits': [('session.ts',
             '  private async checkPair(accepted: AcceptedFrame, activated: boolean): Promise<Handled> {\n'
             '    const acceptance = this.acceptance as FrameAcceptance;\n'
             '    if (marksRegistration(accepted.frame.item, (this.keeper as PositionKeeper).current())) {\n'
             '      return "done";\n'
             '    }\n'
             '    const reply = await this.tailDecides(() => this.sendTail());\n'
             '    if (reply !== undefined && "result" in reply) {\n'
             '      if (this.takeTailRegistration(reply.result)) return "done";\n'
             '      this.passMarker(accepted, activated);\n'
             '    } else {\n'
             '      await this.recovery;\n'
             '    }\n'
             '    this.act(acceptance.pairChecked());\n'
             '    return "done";\n'
             '  }',
             '  private async checkPair(accepted: AcceptedFrame, _activated: boolean): Promise<Handled> {\n'
             '    const acceptance = this.acceptance as FrameAcceptance;\n'
             '    if (marksRegistration(accepted.frame.item, (this.keeper as PositionKeeper).current())) {\n'
             '      return "done";\n'
             '    }\n'
             '    this.recover();\n'
             '    await this.recovery;\n'
             '    this.act(acceptance.pairChecked());\n'
             '    return "done";\n'
             '  }')],
  'test': 'pair-change',
  'rows': '\\(1\\) a marker naming another pair'},
 {'check': 'ts-v-pair-change',
  'case': 'seventh and eighth runs',
  'named': "registers before its host's report succeeds in the seventh and eighth runs",
  'edits': [('session.ts',
             '    for (;;) {\n'
             '      const answer = await this.askHost(() => this.host.reportGap(report));\n'
             '      if (!open()) return "closed";\n'
             '      if (answer === "applied" || answer === "already-applied") break;\n'
             '      await this.sleep(this.periods.hostRetryMs);\n'
             '      if (!open()) return "closed";\n'
             '    }',
             '    void this.askHost(() => this.host.reportGap(report));')],
  'test': 'pair-change',
  'rows': '\\(7\\) a marker naming another pair while the registration resolves unknown'},
 {'check': 'ts-v-pair-change',
  'case': 'seventh run',
  'named': 'or counts its old watermark after the new registration in the seventh run',
  'edits': [('positions.ts',
             '      const keepsWatermark =\n'
             '        retry &&\n'
             '        (current.accounted_seq > accounted_seq ||\n'
             '          (current.accounted_seq === accounted_seq &&\n'
             '            storedTime(current.accounted_at) > storedTime(accounted_at)));',
             '      const keepsWatermark = current.accounted_at !== undefined;')],
  'test': 'pair-change',
  'rows': '\\(7\\) a marker naming another pair while the registration resolves unknown'},
 {'check': 'ts-v-pair-change',
  'case': 'equal registration',
  'named': "a library that takes the equal registration's answer as a new commit and resets read_seq",
  'edits': [('session.ts',
             '    if (!unchanged) {\n      keeper.apply({ type: "registration", answer });\n      this.viewStarted();\n    }',
             '    keeper.apply({ type: "registration", answer, reset: true });\n    this.viewStarted();')],
  'test': 'pair-change',
  'rows': "an equal registration answered with the registration in force's change id"},
 {'check': 'ts-v-pair-change',
  'case': 'retried registration whose resolved pair changed',
  'named': 'one that keeps read_seq or its first watermark across a changed pair',
  'edits': [('positions.ts',
             '      const retry = event.reset !== true && holdsRegistration(current, commit);',
             '      const retry = current.registration_stream !== undefined;')],
  'test': 'pair-change',
  'rows': 'a registration again whose resolved pair changed'},
 {'check': 'ts-v-pair-change',
  'case': 'position write after empty direct get',
  'named': "one whose position write expects nothing, so it replaces the other writer's record",
  'edits': [('kv-record.ts',
             '  if (expectedLastSequence !== undefined) {\n'
             '    block = natsHeaders();\n'
             '    block.set(NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER, String(expectedLastSequence));\n'
             '  }',
             '  if (expectedLastSequence !== undefined && expectedLastSequence > 0) {\n'
             '    block = natsHeaders();\n'
             '    block.set(NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER, String(expectedLastSequence));\n'
             '  }')],
  'test': 'session-positions',
  'rows': 'a write after a direct get that read no key is a create'},
 {'check': 'ts-v-withheld-term',
  'case': 'case (1)',
  'named': 'a library that hands the host a message for a withheld item',
  'edits': [('session.ts',
             '    if (isAcceptedGap(accepted)) {\n'
             '      if (accepted.frame.item.gap.kind === "withheld") {\n'
             '        return { call: false, start: async () => () => this.passGapItem(accepted) };\n'
             '      }',
             '    if (isAcceptedGap(accepted)) {\n'
             '      if (accepted.frame.item.gap.kind === "withheld") {\n'
             '        return {\n'
             '          call: true,\n'
             '          start: async () => {\n'
             '            await this.host.handle({\n'
             '              session: this.session,\n'
             '              publicationDigest: "0".repeat(64),\n'
             '              origin: { subject: this.ownMailbox, project: "INFRA" },\n'
             '              envelope: new Uint8Array(),\n'
             '              mailbox: {\n'
             '                subject: accepted.frame.subject,\n'
             '                sequence: accepted.frame.sequence,\n'
             '                mailboxStreamId: accepted.frame.mailbox_stream_id,\n'
             '              },\n'
             '              storedAtNs: accepted.frame.stored_at_ns,\n'
             '              replay: false,\n'
             '            });\n'
             '            return () => this.passGapItem(accepted);\n'
             '          },\n'
             '        };\n'
             '      }')],
  'test': 'withheld-gap',
  'rows': 'the host gets each copy once and no message or gap report for a withheld item'},
 {'check': 'ts-v-withheld-term',
  'case': 'case (1)',
  'named': 'one that reports a withheld item through reportGap',
  'edits': [('session.ts',
             '    if (isAcceptedGap(accepted)) {\n'
             '      if (accepted.frame.item.gap.kind === "withheld") {\n'
             '        return { call: false, start: async () => () => this.passGapItem(accepted) };\n'
             '      }',
             '    if (isAcceptedGap(accepted)) {')],
  'test': 'withheld-gap',
  'rows': 'the host gets each copy once and no message or gap report for a withheld item'},
 {'check': 'ts-v-withheld-term',
  'case': 'case (1)',
  'named': 'one that writes no receipt for it, so mailbox_seq stops at 11',
  'edits': [('session.ts',
             '      if (accepted.frame.item.gap.kind === "withheld") {\n'
             '        return { call: false, start: async () => () => this.passGapItem(accepted) };\n'
             '      }',
             '      if (accepted.frame.item.gap.kind === "withheld") {\n'
             '        return { call: false, start: async () => () => {} };\n'
             '      }')],
  'test': 'withheld-gap',
  'rows': 'the host gets each copy once and no message or gap report for a withheld item'},
 {'check': 'ts-v-withheld-term',
  'case': 'case (1)',
  'named': 'one that never calls withheldCopies',
  'edits': [('session.ts',
             '  private tellWithheld(): void {\n'
             '    if (this.withheld === undefined) return;\n'
             '    this.queue.push({ kind: "withheld", count: this.withheld.count });\n'
             '    this.withheld = undefined;\n'
             '  }',
             '  private tellWithheld(): void {\n    this.withheld = undefined;\n  }')],
  'test': 'withheld-gap',
  'rows': 'the host gets each copy once and no message or gap report for a withheld item'},
 {'check': 'ts-v-withheld-term',
  'case': 'case (1)',
  'named': 'one that calls it once for each item',
  'edits': [('session.ts',
             '    if (this.withheld?.requestId !== request) {\n'
             '      this.tellWithheld();\n'
             '      this.withheld = { requestId: request, count: 0 };\n'
             '    }\n'
             '    this.withheld.count += 1;',
             '    this.queue.push({ kind: "withheld", count: 1 });')],
  'test': 'withheld-gap',
  'rows': 'the host gets each copy once and no message or gap report for a withheld item'},
 {'check': 'ts-v-withheld-term',
  'case': 'case (2)',
  'named': 'a library that drops the term marker sends a catch-up request in its first run',
  'edits': [('frame-acceptance.ts',
             '    if (frame.sequence <= position) {\n'
             '      out.push(this.drop("repeat", undefined, frame.subject));\n'
             '      return true;\n'
             '    }',
             '    if (frame.item.type === "marker" && frame.item.marker === "term") {\n'
             '      out.push(this.drop("not_a_frame"));\n'
             '      return true;\n'
             '    }\n'
             '    if (frame.sequence <= position) {\n'
             '      out.push(this.drop("repeat", undefined, frame.subject));\n'
             '      return true;\n'
             '    }')],
  'test': 'term-marker',
  'rows': "\\(2\\) a term marker naming the subject's last copy"},
 {'check': 'ts-v-withheld-term',
  'case': 'case (2)',
  'named': 'one that hands the host a message for it gets two deliveries',
  'edits': [('session.ts',
             '    if (!isAcceptedCopy(accepted)) {\n'
             '      return { call: false, start: async () => () => this.passMarker(accepted, activated) };\n'
             '    }',
             '    if (!isAcceptedCopy(accepted)) {\n'
             '      if (accepted.frame.item.type === "marker" && accepted.frame.item.marker === "term") {\n'
             '        return {\n'
             '          call: true,\n'
             '          start: async () => {\n'
             '            await this.host.handle({\n'
             '              session: this.session,\n'
             '              publicationDigest: "0".repeat(64),\n'
             '              origin: { subject: this.ownMailbox, project: "INFRA" },\n'
             '              envelope: new Uint8Array(),\n'
             '              mailbox: {\n'
             '                subject: accepted.frame.subject,\n'
             '                sequence: accepted.frame.sequence,\n'
             '                mailboxStreamId: accepted.frame.mailbox_stream_id,\n'
             '              },\n'
             '              storedAtNs: accepted.frame.stored_at_ns,\n'
             '              replay: false,\n'
             '            });\n'
             '            return () => this.passMarker(accepted, activated);\n'
             '          },\n'
             '        };\n'
             '      }\n'
             '      return { call: false, start: async () => () => this.passMarker(accepted, activated) };\n'
             '    }')],
  'test': 'term-marker',
  'rows': "\\(2\\) a term marker naming the subject's last copy"},
 {'check': 'ts-v-withheld-term',
  'case': 'case (2)',
  'named': 'one that takes the marker of another identity moves its position',
  'edits': [('frame-acceptance.ts',
             '    if (frame.mailbox_stream_id !== this.held) {\n'
             '      if (buffered.arrival >= this.decidedBefore) return false;\n'
             '      out.push(this.drop("other_identity"));\n'
             '      return true;\n'
             '    }',
             '    if (\n'
             '      frame.mailbox_stream_id !== this.held &&\n'
             '      !(frame.item.type === "marker" && frame.item.marker === "term")\n'
             '    ) {\n'
             '      if (buffered.arrival >= this.decidedBefore) return false;\n'
             '      out.push(this.drop("other_identity"));\n'
             '      return true;\n'
             '    }'),
            ('session.ts',
             '    keeper.apply({\n'
             '      type: "accounted_item",\n'
             '      mailboxStreamId: frame.mailbox_stream_id,\n'
             '      seq: Number(frame.sequence),',
             '    keeper.apply({\n'
             '      type: "accounted_item",\n'
             '      mailboxStreamId:\n'
             '        frame.item.marker === "term"\n'
             '          ? (position.mailbox_stream_id ?? frame.mailbox_stream_id)\n'
             '          : frame.mailbox_stream_id,\n'
             '      seq: Number(frame.sequence),')],
  'test': 'term-marker',
  'rows': '\\(2\\) a term marker under another mailbox_stream_id'},
 {'check': 'ts-v-withheld-term',
  'case': 'case (3)',
  'named': 'a library that hands the host the live copy of (3) or moves a position past it',
  'edits': [('frame-acceptance.ts',
             '    if (named !== undefined && frame.kind === "republished") {\n'
             '      const parsed = parseMailboxPredecessor(named[1]);\n'
             '      if (parsed === undefined) return [this.drop("invalid_header", MAILBOX_PREDECESSOR_HEADER)];\n'
             '      predecessor = parsed.seq;\n'
             '    }',
             '    if (named !== undefined && frame.kind === "republished") {\n'
             '      const parsed = parseMailboxPredecessor(named[1]);\n'
             '      if (parsed !== undefined) predecessor = parsed.seq;\n'
             '    }')],
  'test': 'term-marker',
  'rows': '\\(3\\) a live copy whose Envoy-Mailbox-Predecessor does not parse'},
 {'check': 'ts-v-withheld-term',
  'case': 'case (3)',
  'named': 'or drops a copy that has no header, fails (3)',
  'edits': [('frame-acceptance.ts',
             '    if (named !== undefined && frame.kind === "republished") {\n'
             '      const parsed = parseMailboxPredecessor(named[1]);\n'
             '      if (parsed === undefined) return [this.drop("invalid_header", MAILBOX_PREDECESSOR_HEADER)];\n'
             '      predecessor = parsed.seq;\n'
             '    }',
             '    if (frame.kind === "republished") {\n'
             '      if (named === undefined) return [this.drop("invalid_header", MAILBOX_PREDECESSOR_HEADER)];\n'
             '      const parsed = parseMailboxPredecessor(named[1]);\n'
             '      if (parsed === undefined) return [this.drop("invalid_header", MAILBOX_PREDECESSOR_HEADER)];\n'
             '      predecessor = parsed.seq;\n'
             '    }')],
  'test': 'term-marker',
  'rows': '\\(3\\) a live copy whose Envoy-Mailbox-Predecessor does not parse'},
 {'check': 'ts-v-withheld-term',
  'case': 'case (4)',
  'named': 'a library that drops the gap item, so it tells no gap',
  'edits': [('session.ts',
             '    } else if (isAcceptedGap(accepted) && accepted.frame.item.gap.kind !== "withheld") {\n'
             '      if (!(await this.tellPredecessorGap(accepted))) return "wait";\n'
             '    }',
             '    }')],
  'test': 'term-marker',
  'rows': '\\(4\\) the item at 32 in the place of copy 32'},
 {'check': 'ts-v-withheld-term',
  'case': 'case (4)',
  'named': 'one that reports the gap again after applied in the same run of the session or reports a second gap',
  'edits': [('session.ts', '    if (this.toldPredecessorGaps.has(key)) return true;', '')],
  'test': 'term-marker',
  'rows': '\\(4\\) the item at 32 in the place of copy 32'},
 {'check': 'ts-v-withheld-term',
  'case': 'case (4), restarted',
  'named': "one that, in the session's new run, passes 32 without telling the gap again",
  'edits': [('session.ts',
             'const served = new Map<string, Session>();',
             'const served = new Map<string, Session>();\nconst persistedPredecessorGaps = new Set<string>();'),
            ('session.ts',
             '    if (this.toldPredecessorGaps.has(key)) return true;\n'
             '    if (!(await this.tellGap(this.markerReport(accepted)))) return false;\n'
             '    this.toldPredecessorGaps.add(key);',
             '    if (this.toldPredecessorGaps.has(key) || persistedPredecessorGaps.has(key)) return true;\n'
             '    if (!(await this.tellGap(this.markerReport(accepted)))) return false;\n'
             '    this.toldPredecessorGaps.add(key);\n'
             '    persistedPredecessorGaps.add(key);')],
  'test': 'term-marker',
  'rows': '\\(4\\) restarted:'},
 {'check': 'ts-v-withheld-term',
  'case': 'case (4), restarted',
  'named': "one that, in the session's new run, ... never passes it",
  'edits': [('session.ts',
             '    if (!(await this.tellGap(this.markerReport(accepted)))) return false;',
             '    const gapAnswer: unknown = await this.callHost(() => this.host.reportGap(this.markerReport(accepted)));\n'
             '    if (gapAnswer !== "applied") return false;')],
  'test': 'term-marker',
  'rows': '\\(4\\) restarted:'},
 {'check': 'ts-v-withheld-term',
  'case': 'case (4), restarted',
  'named': "or tells it under another record key than that report's, so the stand-in records it again",
  'edits': [('session.ts',
             '    if (!(await this.tellGap(this.markerReport(accepted)))) return false;',
             '    const report = this.markerReport(accepted);\n'
             '    if (!(await this.tellGap({ ...report, recordKey: `${report.recordKey} ${randomId128()}` }))) return false;')],
  'test': 'term-marker',
  'rows': '\\(4\\) restarted:'},
 {'check': 'ts-v-withheld-term',
  'case': 'case (4)',
  'named': "one that moves the predecessor's progress past the item before the host's applied",
  'edits': [('session.ts',
             '    } else if (isAcceptedGap(accepted) && accepted.frame.item.gap.kind !== "withheld") {\n'
             '      if (!(await this.tellPredecessorGap(accepted))) return "wait";\n'
             '    }\n'
             '    const { frame } = accepted;\n'
             '    const { mailbox_stream_id } = (this.keeper as PositionKeeper).current();\n'
             '    if (held || frame.mailbox_stream_id !== mailbox_stream_id) return "done";\n'
             '    const passed = this.predecessorProgress.get(predecessor);\n'
             '    if (passed === undefined || frame.sequence > passed) {\n'
             '      this.predecessorProgress.set(predecessor, frame.sequence);\n'
             '    }',
             '    }\n'
             '    const { frame } = accepted;\n'
             '    const { mailbox_stream_id } = (this.keeper as PositionKeeper).current();\n'
             '    if (!held && frame.mailbox_stream_id === mailbox_stream_id) {\n'
             '      const passed = this.predecessorProgress.get(predecessor);\n'
             '      if (passed === undefined || frame.sequence > passed) {\n'
             '        this.predecessorProgress.set(predecessor, frame.sequence);\n'
             '      }\n'
             '    }\n'
             '    if (!isAcceptedCopy(accepted) && isAcceptedGap(accepted) && accepted.frame.item.gap.kind !== "withheld") {\n'
             '      if (!(await this.tellPredecessorGap(accepted))) return "wait";\n'
             '    }')],
  'test': 'term-marker',
  'rows': '\\(4\\) the item at 32 in the place of copy 32'},
 {'check': 'ts-v-withheld-term',
  'case': 'case (4)',
  'named': 'and one whose progress for the predecessor stops below the item each fail (4)',
  'edits': [('session.ts',
             '    } else if (isAcceptedGap(accepted) && accepted.frame.item.gap.kind !== "withheld") {\n'
             '      if (!(await this.tellPredecessorGap(accepted))) return "wait";\n'
             '    }',
             '    } else if (isAcceptedGap(accepted) && accepted.frame.item.gap.kind !== "withheld") {\n'
             '      if (!(await this.tellPredecessorGap(accepted))) return "wait";\n'
             '      return "done";\n'
             '    }')],
  'test': 'term-marker',
  'rows': '\\(4\\) the item at 32 in the place of copy 32'},
 {'check': 'ts-v-after-crash',
  'case': 'case 1, the same answer to a gap report',
  'named': 'one that takes any answer as an end of a loss',
  'edits': [('session.ts',
             '    if (answer === "applied" || answer === "already-applied") return true;\n'
             '    if (answer === "wait") return false;\n'
             '    throw new TypeError(`the host answered a gap report ${String(answer)}`);',
             '    return answer !== "wait";')],
  'test': 'gap-markers',
  'rows': 'a gap report answered neither applied, already-applied nor wait'}]
UNPLANTED, UNTESTED = [], []
