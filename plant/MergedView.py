"""Generated from faults-old."""
FAULTS = [{'check': 'ts-v-merged-view',
  'case': 'four scope moves (W{A,B}/O{A}/N{A,B,C} and O{A} to N{A,B})',
  'named': 'Restoring the inherited source_seq skip loses B mail',
  'edits': [('session.ts',
             'const served = new Map<string, Session>();',
             'const served = new Map<string, Session>();\nconst inheritedSourceHigh = new Map<string, number>();'),
            ('session.ts',
             '    if (this.finished(accepted)) {\n'
             '      return { call: false, start: async () => () => this.passAccounted(accepted) };\n'
             '    }',
             '    if (this.finished(accepted)) {\n'
             '      return { call: false, start: async () => () => this.passAccounted(accepted) };\n'
             '    }\n'
             '    if (isAcceptedCopy(accepted) && !accepted.replay) {\n'
             '      const src = copySource(accepted);\n'
             '      const prev = inheritedSourceHigh.get(this.session);\n'
             '      if (src !== undefined && prev !== undefined && Number(src.sequence) < prev) {\n'
             '        return { call: false, start: async () => () => this.passAccounted(accepted) };\n'
             '      }\n'
             '    }'),
            ('session.ts',
             '  private async commitCopy(\n'
             '    accepted: AcceptedCopy,\n'
             '    outcome: "handled" | "repeat" | "refused"\n'
             '  ): Promise<void> {\n'
             '    const event = this.copyEvent(accepted, outcome);\n'
             '    if (event !== undefined) await (this.keeper as PositionKeeper).commit(event);\n'
             '  }',
             '  private async commitCopy(\n'
             '    accepted: AcceptedCopy,\n'
             '    outcome: "handled" | "repeat" | "refused"\n'
             '  ): Promise<void> {\n'
             '    const event = this.copyEvent(accepted, outcome);\n'
             '    if (event !== undefined) {\n'
             '      if (event.type === "copy" && event.outcome !== "refused") {\n'
             '        const prev = inheritedSourceHigh.get(this.session) ?? 0;\n'
             '        if (event.source.seq > prev) inheritedSourceHigh.set(this.session, event.source.seq);\n'
             '      }\n'
             '      await (this.keeper as PositionKeeper).commit(event);\n'
             '    }\n'
             '  }')],
  'test': 'merged-view-scope',
  'rows': "O\\{A\\} to N\\{A,B\\} with B25 between N's cut"},
 {'check': 'ts-v-merged-view',
  'case': 'four scope moves (W{A,B} leaves B10 unread, O{A} handles A20, then N{A,B,C})',
  'named': 'Letting a live copy bypass the merged read before the marker delivers out of order',
  'edits': [('frame-acceptance.ts',
             '    if (this.merged) {\n'
             '      out.push(this.drop("before_activation", undefined, frame.subject), { type: "merged_read" });\n'
             '      return true;\n'
             '    }',
             '    if (this.merged) {\n      out.push(this.deliver(buffered));\n      return true;\n    }')],
  'test': 'merged-view-scope',
  'rows': 'W\\{A,B\\} leaves B10 unread'},
 {'check': 'ts-v-merged-view',
  'case': 'four scope moves (move to the legacy path)',
  'named': "A mutant library that gives its host either context's native source_seq as a resume hint on the move to the legacy path fails",
  'edits': [('scope.ts',
             '  await Promise.all(held.map((context) => context[NATIVE_CONTEXT_ENDING]()?.suspend()));\n  return legacy.registration();',
             '  await Promise.all(held.map((context) => context[NATIVE_CONTEXT_ENDING]()?.suspend()));\n'
             '  return { ...legacy.registration(), resume: { stream_id: "native", seq: 2 } };')],
  'test': 'merged-view-scope',
  'rows': 'a return to the legacy path from two contexts'},
 {'check': 'ts-v-merged-view',
  'case': 'watermark cases (page ends on its byte budget)',
  'named': 'A mutant that advances the watermark past a withheld eligible copy',
  'edits': [('session.ts',
             '    if (answer.bound_ended) {\n      this.queue.push({ kind: "page_end" });\n    } else {',
             '    if (answer.bound_ended) {\n'
             '      this.queue.push(\n'
             '        {\n'
             '          kind: "accounted",\n'
             '          mailboxStreamId: answer.mailbox_stream_id,\n'
             '          tailSeq: answer.tail_seq,\n'
             '          tailAt: answer.tail_at,\n'
             '        },\n'
             '        { kind: "page_end" }\n'
             '      );\n'
             '    } else {')],
  'test': 'merged-view-scope',
  'rows': 'a page that ends on its budget leaves accounted_seq'},
 {'check': 'ts-v-merged-view',
  'case': 'watermark cases (two fully accounted reads within an hour write the watermark once)',
  'named': 'writes it on every read',
  'edits': [('positions.ts',
             '    if (\n'
             '      this.watermarkMovedAt !== undefined &&\n'
             '      now - this.watermarkMovedAt < this.periods.watermarkMinIntervalMs\n'
             '    ) {\n'
             '      return false;\n'
             '    }',
             '    void now;')],
  'test': 'merged-view-scope',
  'rows': "a fully accounted merged read writes its tail and the catch-up service's time"},
 {'check': 'ts-v-merged-view',
  'case': 'watermark cases (a new mailbox_stream_id voids it)',
  'named': 'keeps it across a new mailbox_stream_id',
  'edits': [('positions.ts',
             'function voided(position: PositionDraft, mailboxStreamId: string): PositionDraft {\n'
             '  return {\n'
             '    ...deactivated(position),\n'
             '    mailbox_stream_id: mailboxStreamId,\n'
             '    mailbox_seq: 0,\n'
             '    read_seq: 0,\n'
             '    accounted_seq: 0,\n'
             '    accounted_at: undefined,\n'
             '  };\n'
             '}',
             'function voided(position: PositionDraft, mailboxStreamId: string): PositionDraft {\n'
             '  return {\n'
             '    ...deactivated(position),\n'
             '    mailbox_stream_id: mailboxStreamId,\n'
             '    mailbox_seq: 0,\n'
             '    read_seq: 0,\n'
             '  };\n'
             '}')],
  'test': 'session-positions',
  'rows': 'a new mailbox_stream_id voids mailbox_seq, read_seq and the watermark'},
 {'check': 'ts-v-merged-view',
  'case': "watermark cases (accounted_at from catch-up service's clock)",
  'named': 'stamps accounted_at from the host clock',
  'edits': [('session.ts',
             '    keeper.offerWatermark(work.mailboxStreamId, work.tailSeq, work.tailAt);',
             '    keeper.offerWatermark(\n'
             '      work.mailboxStreamId,\n'
             '      work.tailSeq,\n'
             '      formatNatsTimeStamp(BigInt(this.clock.now()) * 1_000_000n)\n'
             '    );')],
  'test': 'merged-view-scope',
  'rows': "a fully accounted merged read writes its tail and the catch-up service's time"},
 {'check': 'ts-v-merged-view',
  'case': "watermark cases (scope change takes registration answer's first watermark)",
  'named': "computes a first watermark of its own in place of the answer's",
  'edits': [('positions.ts',
             '        ...(keepsWatermark ? {} : { accounted_seq, accounted_at }),',
             '        ...(keepsWatermark ? {} : { accounted_seq: current.mailbox_seq, accounted_at: undefined }),')],
  'test': 'merged-view-scope',
  'rows': "a change of scope takes its registration answer's first watermark"},
 {'check': 'ts-v-merged-view',
  'case': 'watermark cases (80 quiet hours with tail_seq below accounted_seq)',
  'named': 'or drops the returned time with a tail_seq below its accounted_seq',
  'edits': [('positions.ts',
             '    const seq = Math.max(position.accounted_seq, accountedSeq);',
             '    if (accountedSeq < position.accounted_seq) return false;\n    const seq = accountedSeq;')],
  'test': 'merged-view-scope',
  'rows': 'an activated context keeps its merged watermark above its own tail for 80 quiet hours'},
 {'check': 'ts-v-merged-view',
  'case': 'watermark cases (inherited read moves neither watermark field)',
  'named': 'or moves accounted_at on an inherited read',
  'edits': [('session.ts',
             '        this.reported(attempt.progress);\n'
             '        attempt.answer = reply.result;\n'
             '        this.act(acceptance.inheritedAnswered(attempt.id, reply.result));',
             '        this.reported(attempt.progress);\n'
             '        attempt.answer = reply.result;\n'
             '        const heldId = acceptance.heldIdentity();\n'
             '        if (heldId !== undefined) {\n'
             '          this.keeper?.offerWatermark(\n'
             '            heldId,\n'
             '            0,\n'
             '            formatNatsTimeStamp(BigInt(this.clock.now()) * 1_000_000n)\n'
             '          );\n'
             '        }\n'
             '        this.act(acceptance.inheritedAnswered(attempt.id, reply.result));')],
  'test': 'merged-view-scope',
  'rows': 'an activated context keeps its merged watermark above its own tail for 80 quiet hours'},
 {'check': 'ts-v-merged-view',
  'case': 'retention gap cases (frame gap ordering)',
  'named': 'A mutant that hands a copy to the host before it reports the gap its frame carries',
  'edits': [('session.ts',
             '          this.offerPassed(decision.frame, decision.activated);\n'
             '          this.queueGapBefore(decision.frame);\n'
             '          this.countWithheld(decision.frame);\n'
             '          this.queue.push({\n'
             '            kind: "frame",\n'
             '            accepted: decision.frame,\n'
             '            activated: decision.activated,\n'
             '            pairCheck: decision.pairCheck === true,\n'
             '            viewAgain: decision.viewAgain === true,\n'
             '          });',
             '          this.offerPassed(decision.frame, decision.activated);\n'
             '          this.countWithheld(decision.frame);\n'
             '          this.queue.push({\n'
             '            kind: "frame",\n'
             '            accepted: decision.frame,\n'
             '            activated: decision.activated,\n'
             '            pairCheck: decision.pairCheck === true,\n'
             '            viewAgain: decision.viewAgain === true,\n'
             '          });\n'
             '          this.queueGapBefore(decision.frame);')],
  'test': 'merged-view-scope',
  'rows': 'a frame retention gap is reported before the first qualifying merged-view copy'},
 {'check': 'ts-v-merged-view',
  'case': 'retention gap cases (frame gap)',
  'named': 'one that reads a retention gap only from the answer',
  'edits': [('session.ts',
             '  private queueGapBefore(accepted: AcceptedFrame): void {\n'
             '    const { frame } = accepted;\n'
             '    const gap = frame.gap_before;\n'
             '    if (gap?.first_seq === undefined) return;',
             '  private queueGapBefore(accepted: AcceptedFrame): void {\n    void accepted;\n    return;')],
  'test': 'merged-view-scope',
  'rows': 'a frame retention gap is reported before the first qualifying merged-view copy'},
 {'check': 'ts-v-merged-view',
  'case': 'retention gap cases (answer gap)',
  'named': 'or one that drops a gap carried in the answer',
  'edits': [('session.ts',
             '    if (answer.gap !== null) {\n      this.queue.push({',
             '    if (false && answer.gap !== null) {\n      this.queue.push({')],
  'test': 'merged-view-scope',
  'rows': "a registration answered with no accounted_at makes N's first read report a retention gap"},
 {'check': 'ts-v-merged-view',
  'case': 'restore activation case 1',
  'named': 'A mutant that activates at any registration marker activates O on its kept marker and fails case 1',
  'edits': [('activation.ts', '  return restore === undefined || frame.sequence > restore.restoredThrough;', '  return true;')],
  'test': 'merged-view-restore',
  'rows': "\\(1\\) O's registration marker"},
 {'check': 'ts-v-merged-view',
  'case': 'restore activation case 2',
  'named': 'A mutant that activates only at a rebuild_complete never activates N and fails case 2',
  'edits': [('activation.ts',
             '  const { item } = frame;\n'
             '  if (\n'
             '    item.type !== "marker" ||\n'
             '    item.marker !== "registration" ||\n'
             '    registration === undefined ||\n'
             '    item.marker_source.seq !== BigInt(registration.registration_seq) ||\n'
             '    !markerStreamIsRegistrations(item.marker_source.stream_id, registration.registration_stream)\n'
             '  ) {\n'
             '    return false;\n'
             '  }\n'
             '  return restore === undefined || frame.sequence > restore.restoredThrough;',
             '  const { item } = frame;\n'
             '  if (restore !== undefined) {\n'
             '    return (\n'
             '      item.type === "marker" &&\n'
             '      item.marker === "rebuild_complete" &&\n'
             '      frame.sequence > restore.restoredThrough\n'
             '    );\n'
             '  }\n'
             '  if (\n'
             '    item.type !== "marker" ||\n'
             '    item.marker !== "registration" ||\n'
             '    registration === undefined ||\n'
             '    item.marker_source.seq !== BigInt(registration.registration_seq) ||\n'
             '    !markerStreamIsRegistrations(item.marker_source.stream_id, registration.registration_stream)\n'
             '  ) {\n'
             '    return false;\n'
             '  }\n'
             '  return true;')],
  'test': 'merged-view-restore',
  'rows': '\\(2\\) N, whose registration fan-out applied after the restore'},
 {'check': 'ts-v-merged-view',
  'case': 'restore activation case 3b (first run)',
  'named': 'A mutant that activates at the first rebuild_complete above restored_through where no marker of the pair in force stands '
           'before it never gives its host the owed sibling copy in case 3b',
  'edits': [('activation.ts',
             '  const { item } = frame;\n  if (\n    item.type !== "marker" ||\n    item.marker !== "registration" ||',
             '  const { item } = frame;\n'
             '  if (\n'
             '    item.type === "marker" &&\n'
             '    item.marker === "rebuild_complete" &&\n'
             '    registration !== undefined &&\n'
             '    restore !== undefined &&\n'
             '    frame.sequence > restore.restoredThrough\n'
             '  ) {\n'
             '    return true;\n'
             '  }\n'
             '  if (\n'
             '    item.type !== "marker" ||\n'
             '    item.marker !== "registration" ||')],
  'test': 'merged-view-restore',
  'rows': '\\(3b\\) first run'},
 {'check': 'ts-v-merged-view',
  'case': 'restore activation case 3b (second run)',
  'named': 'one that takes a marker of any pair above restored_through loses that copy in its second run',
  'edits': [('activation.ts',
             '    registration === undefined ||\n'
             '    item.marker_source.seq !== BigInt(registration.registration_seq) ||\n'
             '    !markerStreamIsRegistrations(item.marker_source.stream_id, registration.registration_stream)',
             '    registration === undefined')],
  'test': 'merged-view-restore',
  'rows': '\\(3b\\) second run'},
 {'check': 'ts-v-merged-view',
  'case': 'restore activation case 3c',
  'named': 'a decoder that refuses a restored_through above tail_seq never takes the new identity in case 3c',
  'edits': [('catchup-client.ts',
             '      if (answer.challenge !== undefined) {\n'
             '        return { value: { challenge: answer.challenge } as CatchupReply<V> };\n'
             '      }\n'
             '      return { value: { result: answer.result as CatchupResult<V> } };',
             '      if (answer.challenge !== undefined) {\n'
             '        return { value: { challenge: answer.challenge } as CatchupReply<V> };\n'
             '      }\n'
             '      if (verb === "tail" && answer.result !== undefined) {\n'
             '        const res = answer.result as { restored_through?: number; tail_seq?: number };\n'
             '        if (\n'
             '          res.restored_through !== undefined &&\n'
             '          res.tail_seq !== undefined &&\n'
             '          res.restored_through > res.tail_seq\n'
             '        ) {\n'
             '          return { drop: "undecodable_answer" };\n'
             '        }\n'
             '      }\n'
             '      return { value: { result: answer.result as CatchupResult<V> } };')],
  'test': 'merged-view-restore',
  'rows': '\\(7, quiet restore\\) (first|second) run'},
 {'check': 'ts-v-merged-view',
  'case': 'restore activation case 3c (retained marker)',
  'named': 'a marker-accounting mutant that moves mailbox_seq to 40 before activation fails its intermediate position assertion',
  'edits': [('positions.ts',
             '      const mailboxSeq = event.activated\n'
             '        ? Math.max(position.mailbox_seq, event.seq)\n'
             '        : position.mailbox_seq;',
             '      const mailboxSeq = Math.max(position.mailbox_seq, event.seq);')],
  'test': 'merged-view-restore',
  'rows': '\\(7, quiet restore, retained marker\\)'},
 {'check': 'ts-v-merged-view',
  'case': 'markerless forced restart case 4',
  'named': "A mutant that waits for a stream_replaced marker or a rebuild_complete before it takes the new identity never delivers N's "
           'copies',
  'edits': [('frame-acceptance.ts',
             '    if (this.positionIdentity !== undefined && this.positionIdentity !== identity) {\n'
             '      out.push({ type: "stream_replaced", previous: this.positionIdentity, current: identity });',
             '    if (this.positionIdentity !== undefined && this.positionIdentity !== identity) {\n'
             '      const hasMarker = this.buffer.some(\n'
             '        ({ frame }) =>\n'
             '          frame.mailbox_stream_id === identity &&\n'
             '          ((frame.item.type === "gap" && frame.item.gap.kind === "stream_replaced") ||\n'
             '            (frame.item.type === "marker" && frame.item.marker === "rebuild_complete"))\n'
             '      );\n'
             '      if (!hasMarker) return out;\n'
             '      out.push({ type: "stream_replaced", previous: this.positionIdentity, current: identity });')],
  'test': 'merged-view-restore',
  'rows': '\\(4\\) first run'},
 {'check': 'ts-v-merged-view',
  'case': 'markerless forced restart case 4',
  'named': "one that compares a frame's sequence with the old position before the identity check skips the low copy",
  'edits': [('frame-acceptance.ts',
             '      out.push({ type: "stream_replaced", previous: this.positionIdentity, current: identity });\n'
             '      for (const mailbox of this.released.keys()) this.released.set(mailbox, 0n);',
             '      out.push({ type: "stream_replaced", previous: this.positionIdentity, current: identity });')],
  'test': 'merged-view-restore',
  'rows': '\\(4\\) first run'},
 {'check': 'ts-v-merged-view',
  'case': 'markerless forced restart case 4',
  'named': 'one that keeps the old watermark writes it under the new identity',
  'edits': [('positions.ts',
             '    mailbox_seq: 0,\n    read_seq: 0,\n    accounted_seq: 0,\n    accounted_at: undefined,\n  };\n}',
             '    mailbox_seq: 0,\n'
             '    read_seq: 0,\n'
             '    accounted_seq: position.accounted_seq,\n'
             '    accounted_at: position.accounted_at,\n'
             '  };\n'
             '}')],
  'test': 'merged-view-restore',
  'rows': '\\(4\\) first run'},
 {'check': 'ts-v-merged-view',
  'case': 'markerless forced restart case 4 (second run)',
  'named': 'one that activates at the kept marker stops reading the merged view and never hands the host the owed sibling copy',
  'edits': [('activation.ts',
             '  return restore === undefined || frame.sequence > restore.restoredThrough;',
             '  return restore === undefined || frame.sequence >= 0n;')],
  'test': 'merged-view-restore',
  'rows': '\\(4\\) second run'},
 {'check': 'ts-v-merged-view',
  'case': 'markerless forced restart case 5 (second run)',
  'named': "one that activates only at a rebuild_complete activates N, in case 5's second run, at the rebuild_complete and not at its "
           'marker that fan-out stored again, and fails',
  'edits': [('activation.ts',
             '  const { item } = frame;\n'
             '  if (\n'
             '    item.type !== "marker" ||\n'
             '    item.marker !== "registration" ||\n'
             '    registration === undefined ||\n'
             '    item.marker_source.seq !== BigInt(registration.registration_seq) ||\n'
             '    !markerStreamIsRegistrations(item.marker_source.stream_id, registration.registration_stream)\n'
             '  ) {\n'
             '    return false;\n'
             '  }\n'
             '  return restore === undefined || frame.sequence > restore.restoredThrough;',
             '  const { item } = frame;\n'
             '  if (restore !== undefined) {\n'
             '    return (\n'
             '      item.type === "marker" &&\n'
             '      item.marker === "rebuild_complete" &&\n'
             '      frame.sequence > restore.restoredThrough\n'
             '    );\n'
             '  }\n'
             '  if (\n'
             '    item.type !== "marker" ||\n'
             '    item.marker !== "registration" ||\n'
             '    registration === undefined ||\n'
             '    item.marker_source.seq !== BigInt(registration.registration_seq) ||\n'
             '    !markerStreamIsRegistrations(item.marker_source.stream_id, registration.registration_stream)\n'
             '  ) {\n'
             '    return false;\n'
             '  }\n'
             '  return true;')],
  'test': 'merged-view-restore',
  'rows': '\\(5\\) second run'},
 {'check': 'ts-v-merged-view',
  'case': 'markerless forced restart case 5 (first run)',
  'named': "one that waits for a boundary when the answer leaves it out does the same in case 5's first run",
  'edits': [('frame-acceptance.ts',
             '      this.restore =\n'
             '        result.restored_through === undefined\n'
             '          ? undefined\n'
             '          : { mailboxStreamId: identity, restoredThrough: BigInt(result.restored_through) };',
             '      this.restore = {\n'
             '        mailboxStreamId: identity,\n'
             '        restoredThrough: BigInt(result.restored_through ?? Number.MAX_SAFE_INTEGER),\n'
             '      };')],
  'test': 'merged-view-restore',
  'rows': '\\(5\\) first run'},
 {'check': 'ts-v-merged-view',
  'case': 'markerless forced restart case 6',
  'named': 'one that decodes unavailable as a successful answer with no restored_through activates N at the kept marker in case 6 and '
           'loses the owed sibling copy',
  'edits': [('session.ts',
             '    if (outcome.type === "answer" && "refusal" in outcome.value) {\n'
             '      const { refusal } = outcome.value;\n'
             '      if (isRetryRefusal(refusal)) {',
             '    if (outcome.type === "answer" && "refusal" in outcome.value) {\n'
             '      const { refusal } = outcome.value;\n'
             '      if (refusal.code === "unavailable") {\n'
             '        const current = (this.keeper as PositionKeeper).current();\n'
             '        const nextId =\n'
             '          this.acceptance !== undefined\n'
             '            ? (Reflect.get(this.acceptance, "buffer") as { frame: { mailbox_stream_id: string } }[])\n'
             '                .find((b) => b.frame.mailbox_stream_id !== current.mailbox_stream_id)\n'
             '                ?.frame.mailbox_stream_id\n'
             '            : undefined;\n'
             '        if (nextId !== undefined) {\n'
             '          const fake: CatchupTailResult = {\n'
             '            mailbox_stream_id: nextId,\n'
             '            tail_seq: 0,\n'
             '            tail_at: formatNatsTimeStamp(BigInt(this.clock.now()) * 1_000_000n),\n'
             '            predecessor_mail: false,\n'
             '            registration: {\n'
             '              change: "0".repeat(32),\n'
             '              seq: current.registration_seq,\n'
             '              stream: current.registration_stream ?? "",\n'
             '              watermark: {\n'
             '                mailbox_stream_id: nextId,\n'
             '                seq: 0,\n'
             '                at: formatNatsTimeStamp(BigInt(this.clock.now()) * 1_000_000n),\n'
             '              },\n'
             '              accounted_seq: 0,\n'
             '            },\n'
             '          };\n'
             '          this.act(acceptance.tailAnswered(requestId, fake));\n'
             '          this.tailAnswered(fake, sentAt);\n'
             '          return;\n'
             '        }\n'
             '      }\n'
             '      if (isRetryRefusal(refusal)) {')],
  'test': 'merged-view-restore',
  'rows': '\\(6\\) the first tail answer for the new identity is unavailable'},
 {'check': 'ts-v-merged-view',
  'case': 'restart after activation r1',
  'named': "A mutant that ignores the position record's activated field sends a merged read for the further copy and fails r1",
  'edits': [('session.ts',
             '                ...(position.activated === true\n'
             '                  ? { activated: positionRegistration(position) as RegistrationPair }\n'
             '                  : {}),',
             '                ...(false && position.activated === true\n'
             '                  ? { activated: positionRegistration(position) as RegistrationPair }\n'
             '                  : {}),')],
  'test': 'merged-view-restore',
  'rows': '\\(r1\\) a restart after activation'},
 {'check': 'ts-v-merged-view',
  'case': 'restart after activation r2 (first run)',
  'named': 'one that takes the field from a record of another mailbox_stream_id loses the sibling copy in r2',
  'edits': [('frame-acceptance.ts',
             '      this.restore =\n'
             '        result.restored_through === undefined\n'
             '          ? undefined\n'
             '          : { mailboxStreamId: identity, restoredThrough: BigInt(result.restored_through) };\n'
             '    } else {',
             '      this.restore =\n'
             '        result.restored_through === undefined\n'
             '          ? undefined\n'
             '          : { mailboxStreamId: identity, restoredThrough: BigInt(result.restored_through) };\n'
             '      if (resumable !== undefined) {\n'
             '        this.merged = false;\n'
             '        this.restore = undefined;\n'
             '      }\n'
             '    } else {')],
  'test': 'merged-view-restore',
  'rows': '\\(r2\\) first run'},
 {'check': 'ts-v-merged-view',
  'case': 'restart after activation r2 (second run)',
  'named': "and one that keeps it in the first write under a new mailbox_stream_id loses that copy in r2's second run",
  'edits': [('positions.ts',
             'function voided(position: PositionDraft, mailboxStreamId: string): PositionDraft {\n'
             '  return {\n'
             '    ...deactivated(position),',
             'function voided(position: PositionDraft, mailboxStreamId: string): PositionDraft {\n  return {\n    ...position,')],
  'test': 'merged-view-restore',
  'rows': '\\(r2\\) second run'},
 {'check': 'ts-v-merged-view',
  'case': 'restart after activation r3',
  'named': 'one that keeps the field in the write for a new pair, or sets it in a write that has not reached the activation point, loses '
           'the sibling copy in r3',
  'edits': [('positions.ts', '      return retry ? moved : deactivated(moved);', '      return moved;')],
  'test': 'merged-view-restore',
  'rows': '\\(r3\\) before the restart'},
 {'check': 'ts-v-merged-view',
  'case': 'restart after activation r3',
  'named': 'or sets it in a write that has not reached the activation point, loses the sibling copy in r3',
  'edits': [('positions.ts', '      const activated = event.activated || position.activated === true;', '      const activated = true;')],
  'test': 'merged-view-restore',
  'rows': '\\(r3\\) before the restart'},
 {'check': 'ts-v-merged-view',
  'case': 'returned pair cases q1 and q2',
  'named': 'A mutant that changes nothing at a second marker of its own pair loses x in q1 and q2',
  'edits': [('frame-acceptance.ts',
             '    if (!this.merged && this.markerPair(frame) === "own") {\n'
             '      out.push(this.viewAgain(buffered));\n'
             '      return true;\n'
             '    }',
             '    if (false && !this.merged && this.markerPair(frame) === "own") {\n'
             '      out.push(this.viewAgain(buffered));\n'
             '      return true;\n'
             '    }'),
            ('frame-acceptance.ts',
             '    if (this.markerPair(frame) === "own") {\n      out.push(this.viewAgain(buffered));\n      return true;\n    }',
             '    if (false && this.markerPair(frame) === "own") {\n      out.push(this.viewAgain(buffered));\n      return true;\n    }')],
  'test': 'merged-view-restore',
  'rows': '\\(q[12]\\)'},
 {'check': 'ts-v-merged-view',
  'case': 'returned pair case q8',
  'named': 'and one that acts on it only in a live frame loses x in q8',
  'edits': [('frame-acceptance.ts',
             '    if (!this.merged && this.markerPair(frame) === "own") {\n'
             '      out.push(this.viewAgain(buffered));\n'
             '      return true;\n'
             '    }',
             '    if (false && !this.merged && this.markerPair(frame) === "own") {\n'
             '      out.push(this.viewAgain(buffered));\n'
             '      return true;\n'
             '    }')],
  'test': 'merged-view-restore',
  'rows': '\\(q8\\) as q2'},
 {'check': 'ts-v-merged-view',
  'case': 'returned pair cases q2 and q5',
  'named': 'one that starts its view again at a tail answer that names its own pair, and not at its own marker, loses x in q2 and never '
           'activates again in q5',
  'edits': [('frame-acceptance.ts',
             '    if (this.markerPair(frame) === "own") {\n      out.push(this.viewAgain(buffered));\n      return true;\n    }',
             '    if (false && this.markerPair(frame) === "own") {\n      out.push(this.viewAgain(buffered));\n      return true;\n    }'),
            ('session.ts',
             '    if (reply !== undefined && "result" in reply) {\n'
             '      if (this.takeTailRegistration(reply.result)) return "done";\n'
             '      this.passMarker(accepted, activated);\n'
             '    }',
             '    if (reply !== undefined && "result" in reply) {\n      this.restartView(reply.result);\n      return "done";\n    }')],
  'test': 'merged-view-restore',
  'rows': '\\(q[25]\\)'},
 {'check': 'ts-v-merged-view',
  'case': 'returned pair case q4',
  'named': "one that at a start under another pair drops only activated, and keeps the record's pair and read_seq, loses x in q4",
  'edits': [('session.ts',
             '  private takeStartPair(result: CatchupTailResult): void {\n'
             '    if (!this.namesAnotherPair(result)) return;\n'
             '    this.takeRegistration(tailRegistrationAnswer(result.registration, result.mailbox_stream_id));\n'
             '  }',
             '  private takeStartPair(result: CatchupTailResult): void {\n    void result;\n  }')],
  'test': 'merged-view-restore',
  'rows': '\\(q4\\) as q1'},
 {'check': 'ts-v-merged-view',
  'case': 'returned pair case q9',
  'named': 'one that keeps read_seq when a running check names another pair loses x in q9',
  'edits': [('positions.ts',
             '        read_seq: retry ? current.read_seq : 0,',
             '        read_seq: event.reset === true ? 0 : current.read_seq,')],
  'test': 'merged-view-restore',
  'rows': '\\(q9\\) the pair moves to B'},
 {'check': 'ts-v-merged-view',
  'case': 'returned pair case q3',
  'named': 'one that keeps activated in the write at the second marker',
  'edits': [('positions.ts',
             '      return retry ? moved : deactivated(moved);',
             '      return event.reset === true ? { ...moved, activated: current.activated } : retry ? moved : deactivated(moved);')],
  'test': 'merged-view-restore',
  'rows': '\\(q3\\) as q2'},
 {'check': 'ts-v-merged-view',
  'case': 'returned pair case q3',
  'named': 'or lowers mailbox_seq when it reads an old copy again, fails q3 by the stored record',
  'edits': [('positions.ts',
             '      const mailboxSeq = event.activated\n'
             '        ? Math.max(position.mailbox_seq, event.seq)\n'
             '        : position.mailbox_seq;',
             '      const mailboxSeq = event.activated ? Math.max(position.mailbox_seq, event.seq) : event.seq;')],
  'test': 'merged-view-restore',
  'rows': '\\(q3\\) as q2'},
 {'check': 'ts-v-merged-view',
  'case': 'returned pair case q1',
  'named': 'one that activates at a marker at or below the kept mailbox_seq loses x or reads its view without end in q1',
  'edits': [('frame-acceptance.ts',
             '      if (\n'
             '        this.merged &&\n'
             '        frame.sequence > this.floor &&\n'
             '        isActivationPoint(frame, this.registration, this.restore)\n'
             '      ) {',
             '      if (\n        this.merged &&\n        isActivationPoint(frame, this.registration, this.restore)\n      ) {')],
  'test': 'merged-view-restore',
  'rows': '\\(q1\\) N runs all the time'},
 {'check': 'ts-v-merged-view',
  'case': 'returned pair case q10',
  'named': 'and one that takes restored_through alone as its bound does so in q10',
  'edits': [('frame-acceptance.ts',
             '      if (\n'
             '        this.merged &&\n'
             '        frame.sequence > this.floor &&\n'
             '        isActivationPoint(frame, this.registration, this.restore)\n'
             '      ) {',
             '      if (\n'
             '        this.merged &&\n'
             '        (this.restore !== undefined || frame.sequence > this.floor) &&\n'
             '        isActivationPoint(frame, this.registration, this.restore)\n'
             '      ) {')],
  'test': 'merged-view-restore',
  'rows': '\\(q10\\) as q2'},
 {'check': 'ts-v-merged-view',
  'case': 'returned pair case q7',
  'named': 'one that keeps its own watermark in the write at the second marker gives no gap in q7',
  'edits': [('positions.ts',
             '      const keepsWatermark =\n'
             '        retry &&\n'
             '        (current.accounted_seq > accounted_seq ||\n'
             '          (current.accounted_seq === accounted_seq &&\n'
             '            storedTime(current.accounted_at) > storedTime(accounted_at)));',
             '      const keepsWatermark =\n'
             '        holdsRegistration(current, commit) &&\n'
             '        (current.accounted_seq > accounted_seq ||\n'
             '          (current.accounted_seq === accounted_seq &&\n'
             '            storedTime(current.accounted_at) > storedTime(accounted_at)));')],
  'test': 'merged-view-restore',
  'rows': '\\(q7\\) as q2'},
 {'check': 'ts-v-merged-view',
  'case': 'position-record cases (first write at registration)',
  'named': 'A mutant that writes no position before the first copy',
  'edits': [('positions.ts', '    case "registration":\n      return "registered";', '    case "registration":\n      return undefined;')],
  'test': 'session-positions',
  'rows': 'a registration in force writes `registered`.*before any copy'},
 {'check': 'ts-v-merged-view',
  'case': 'position-record cases (registration again keeps mailbox_seq)',
  'named': 'one that resets mailbox_seq on a registration again',
  'edits': [('positions.ts',
             '      const moved: PositionDraft = {\n'
             '        ...current,\n'
             '        registration_seq: commit.registration_seq,\n'
             '        registration_stream: commit.registration_stream,\n'
             '        read_seq: retry ? current.read_seq : 0,',
             '      const moved: PositionDraft = {\n'
             '        ...current,\n'
             '        mailbox_seq: retry ? current.mailbox_seq : 0,\n'
             '        registration_seq: commit.registration_seq,\n'
             '        registration_stream: commit.registration_stream,\n'
             '        read_seq: retry ? current.read_seq : 0,')],
  'test': 'session-positions',
  'rows': "a registration again after a retired challenge writes the report's `gap`"},
 {'check': 'ts-v-merged-view',
  'case': 'position-record cases (write that handles nothing writes outcome accounted)',
  'named': 'one that carries the last outcome into a write that handles nothing',
  'edits': [('positions.ts',
             '    case "watermark":\n'
             '    case "read":\n'
             '    case "accounted_item":\n'
             '      // `movedBy` gives `position` itself back for such an event when it moves no field.\n'
             '      return moved === position ? undefined : "accounted";',
             '    case "watermark":\n    case "read":\n    case "accounted_item":\n      return moved === position ? undefined : "kept";')],
  'test': 'merged-view-scope',
  'rows': 'a fully accounted merged read whose last copies the view excludes moves read_seq past them as accounted'},
 {'check': 'ts-v-merged-view',
  'case': 'position-record cases (stale direct-get answer before leader confirms)',
  'named': 'one that acts on a direct-get answer before the leader confirms it',
  'edits': [('positions.ts',
             '      const { position } = stored;\n'
             '      let revision: number;\n'
             '      try {\n'
             '        revision = await this.store.write(position, stored.revision);\n'
             '      } catch (error) {\n'
             '        if (error instanceof PositionConflict) continue;\n'
             '        throw new PositionUnconfirmed(error);\n'
             '      }\n'
             '      this.take({ revision, position });\n'
             '      return this.durable;',
             '      this.take(stored);\n      return this.durable;')],
  'test': 'session-positions',
  'rows': 'a held stale direct-get answer is not used before the leader confirms the position'},
 {'check': 'ts-v-merged-view',
  'case': 'position-record cases (conditional compare-and-set write)',
  'named': 'one that writes a position with no condition',
  'edits': [('positions.ts',
             '      const written = await writeKvKey(\n'
             '        inbox,\n'
             '        subject,\n'
             '        encodeEnvoyNativePosition(position),\n'
             '        periods.requestTimeoutMs,\n'
             '        revision\n'
             '      );',
             '      void revision;\n'
             '      const written = await writeKvKey(\n'
             '        inbox,\n'
             '        subject,\n'
             '        encodeEnvoyNativePosition(position),\n'
             '        periods.requestTimeoutMs\n'
             '      );')],
  'test': 'session-positions',
  'rows': 'a write resting on a stale revision gets the conflict'},
 {'check': 'ts-v-merged-view',
  'case': 'position-record cases (native key builder)',
  'named': "and one that builds the key by joining sid and ctx in place of the key builder's digest",
  'edits': [('positions.ts',
             '  const subject = nativePositionKeySubject(sid, ctx);\n  const readSubject = nativePositionDirectGetSubject(sid, ctx);',
             '  const subject = `$KV.envoy_session_positions.${sid}.${ctx}`;\n'
             '  const readSubject = `$JS.API.DIRECT.GET.KV_envoy_session_positions.$KV.envoy_session_positions.${sid}.${ctx}`;')],
  'test': 'position-rule',
  'rows': 'a registration from a decoded commit answer writes `registered`'},
 {'check': 'ts-v-merged-view',
  'case': 'further position-record cases (lost acknowledgement)',
  'named': 'A mutant that writes again with no condition overwrites in the run where the first write landed and fails',
  'edits': [('positions.ts',
             '      const written = await writeKvKey(\n'
             '        inbox,\n'
             '        subject,\n'
             '        encodeEnvoyNativePosition(position),\n'
             '        periods.requestTimeoutMs,\n'
             '        revision\n'
             '      );',
             '      void revision;\n'
             '      const written = await writeKvKey(\n'
             '        inbox,\n'
             '        subject,\n'
             '        encodeEnvoyNativePosition(position),\n'
             '        periods.requestTimeoutMs\n'
             '      );')],
  'test': 'session-positions',
  'rows': 'a real NATS position write whose acknowledgement is lost: landed after an older read'},
 {'check': 'ts-v-merged-view',
  'case': 'further position-record cases (lost acknowledgement, direct get returns new revision)',
  'named': 'one that writes again conditional on the revision it read after the lost acknowledgement adds a position revision in the third '
           'run and fails',
  'edits': [('positions.ts',
             '          revision = await this.store.write(attempt.record, attempt.revision);',
             '          revision = await this.store.write(attempt.record, held?.revision ?? attempt.revision);')],
  'test': 'session-positions',
  'rows': 'a real NATS position write whose acknowledgement is lost: landed and the direct get returns its new revision'},
 {'check': 'ts-v-merged-view',
  'case': 'further position-record cases (invalid source pairs)',
  'named': 'one that accepts either invalid half fails its refusal case',
  'edits': [('positions.ts',
             '      try {\n'
             '        const position = decodeEnvoyNativePosition(wireText(read.data));\n'
             '        return position.mailbox_subject === mailboxSubject\n'
             '          ? { revision: read.revision, position }\n'
             '          : { revision: read.revision };\n'
             '      } catch {',
             '      try {\n'
             '        const raw = JSON.parse(wireText(read.data)) as EnvoyNativePosition;\n'
             '        return raw.mailbox_subject === mailboxSubject\n'
             '          ? { revision: read.revision, position: raw }\n'
             '          : { revision: read.revision };\n'
             '      } catch {')],
  'test': 'session-positions',
  'rows': 'a stored record with an empty source_stream_id and a nonzero source_seq'},
 {'check': 'ts-v-merged-view',
  'case': 'further position-record cases (same registration_seq under different registration_stream)',
  'named': 'one that binds the watermark without registration_stream reuses it and fails',
  'edits': [('positions.ts',
             '    a.registration_seq === b.registration_seq &&\n    a.registration_stream === b.registration_stream',
             '    a.registration_seq === b.registration_seq')],
  'test': 'position-rule',
  'rows': 'a second registration of the same registration_seq under another registration_stream'},
 {'check': 'ts-v-merged-view',
  'case': 'registration marker cases (second run: foreign marker before own)',
  'named': 'A mutant that takes the first marker with the right Envoy-Source-Seq activates at the wrong one in the second run and fails',
  'edits': [('activation.ts',
             '    item.marker_source.seq !== BigInt(registration.registration_seq) ||\n'
             '    !markerStreamIsRegistrations(item.marker_source.stream_id, registration.registration_stream)',
             '    item.marker_source.seq !== BigInt(registration.registration_seq)')],
  'test': 'session-positions',
  'rows': 'a registration marker from another ENVOY_NOTIFICATIONS incarnation with the same sequence'},
 {'check': 'ts-v-merged-view',
  'case': 'registration marker cases (first run: own marker before newer foreign marker)',
  'named': 'one that takes the newest such marker activates at the wrong one in the first run and fails',
  'edits': [('activation.ts',
             '    item.marker_source.seq !== BigInt(registration.registration_seq) ||\n'
             '    !markerStreamIsRegistrations(item.marker_source.stream_id, registration.registration_stream)',
             '    item.marker_source.seq !== BigInt(registration.registration_seq)'),
            ('frame-acceptance.ts',
             '    if (frame.subject === this.ownMailbox) {\n'
             '      if (\n'
             '        this.merged &&\n'
             '        frame.sequence > this.floor &&\n'
             '        isActivationPoint(frame, this.registration, this.restore)\n'
             '      ) {',
             '    if (frame.subject === this.ownMailbox) {\n'
             '      const laterSameSeq =\n'
             '        frame.item.type === "marker" &&\n'
             '        frame.item.marker === "registration" &&\n'
             '        this.buffer.some(\n'
             '          (other) =>\n'
             '            other.frame.sequence > frame.sequence &&\n'
             '            other.frame.item.type === "marker" &&\n'
             '            other.frame.item.marker === "registration" &&\n'
             '            other.frame.item.marker_source.seq === frame.item.marker_source.seq\n'
             '        );\n'
             '      if (\n'
             '        this.merged &&\n'
             '        !laterSameSeq &&\n'
             '        frame.sequence > this.floor &&\n'
             '        isActivationPoint(frame, this.registration, this.restore)\n'
             '      ) {'),
            ('frame-acceptance.ts',
             '    return item.marker_source.seq === BigInt(registration.registration_seq) &&\n'
             '      markerStreamIsRegistrations(item.marker_source.stream_id, registration.registration_stream)\n'
             '      ? "own"\n'
             '      : "other";',
             '    return item.marker_source.seq === BigInt(registration.registration_seq)\n      ? "own"\n      : "other";'),
            ('session.ts',
             '    item.marker_source.seq === BigInt(position.registration_seq) &&\n'
             '    markerStreamIsRegistrations(item.marker_source.stream_id, position.registration_stream)',
             '    item.marker_source.seq === BigInt(position.registration_seq)')],
  'test': 'session-positions',
  'rows': 'after restart the own registration marker precedes a newer foreign marker'},
 {'check': 'ts-v-merged-view',
  'case': 'change cases (256 topics, three-part authority)',
  'named': 'A mutant that sends the whole change as one request is refused for size and fails',
  'edits': [('context-change.ts',
             '      if (whole.length <= ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES) return { body: whole, items: 0 };',
             '      return { body: whole, items: 0 };')],
  'test': 'merged-view-changes',
  'rows': 'a registration of 256 topics of the longest subject and a three-part authority'},
 {'check': 'ts-v-merged-view',
  'case': 'change cases (lost answer retry keeps 128-bit change id)',
  'named': 'one that draws a new change id after a lost answer takes effect twice or loses read_seq while the resolved pair is unchanged '
           'and fails',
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
             '      const restage = () =>\n'
             '        client.stageChange("register", {\n'
             '          change: client.newChangeId(),\n'
             '          scope,\n'
             '          read_only,\n'
             '          projects,\n'
             '          topics,\n'
             '          ...(challenge === undefined ? {} : { acknowledges: challenge.challenge }),\n'
             '        });\n'
             '      const staged = restage();\n'
             '      if (settled === "new") this.ownCreationRecord = true;\n'
             '      const registered = await this.registerChange(staged, topics, open, restage);'),
            ('session.ts',
             '  private async registerChange(\n'
             '    staged: ContextChange<"register">,\n'
             '    topics: readonly string[],\n'
             '    open: () => boolean\n'
             '  ): Promise<boolean | { readonly challenge?: EnvoyContextChallenge }> {\n'
             '    const client = this.client as CatchupClient;\n'
             '    const requestId = client.newRequestId();\n'
             '    for (;;) {\n'
             '      if (!open()) return false;\n'
             '      const outcome = await client.change(staged, requestId);',
             '  private async registerChange(\n'
             '    staged: ContextChange<"register">,\n'
             '    topics: readonly string[],\n'
             '    open: () => boolean,\n'
             '    restage: () => ContextChange<"register">\n'
             '  ): Promise<boolean | { readonly challenge?: EnvoyContextChallenge }> {\n'
             '    const client = this.client as CatchupClient;\n'
             '    const requestId = client.newRequestId();\n'
             '    let current = staged;\n'
             '    for (;;) {\n'
             '      if (!open()) return false;\n'
             '      const outcome = await client.change(current, requestId);\n'
             '      if (outcome.type === "lost") {\n'
             '        current = restage();\n'
             '        continue;\n'
             '      }')],
  'test': 'merged-view-changes',
  'rows': 'a registration of 256 topics of the longest subject and a three-part authority'},
 {'check': 'ts-v-merged-view',
  'case': 'change cases / registration retry resolving to changed pair',
  'named': 'one that keeps read_seq after the resolved pair changed fails',
  'edits': [('positions.ts',
             '      const retry = event.reset !== true && holdsRegistration(current, commit);',
             '      const retry = event.reset !== true && current.registration_stream !== undefined;')],
  'test': 'session-positions',
  'rows': "a registration again answered with another pair, the same registration_seq under the restored identity's registration_stream"},
 {'check': 'ts-v-merged-view',
  'case': 'change cases (text_missing / authority_missing)',
  'named': 'one that treats text_missing or authority_missing as final never registers and fails',
  'edits': [('context-change.ts',
             'const RESTORE_REFUSALS: readonly string[] = ["text_missing", "authority_missing"];',
             'const RESTORE_REFUSALS: readonly string[] = [];')],
  'test': 'merged-view-changes',
  'rows': 'a commit refused (text_missing|authority_missing) stores every topic text'},
 {'check': 'ts-v-merged-view',
  'case': 'first-watermark boundary (ordinary unchanged-pair answer keeps local accounting)',
  'named': 'A control that overwrites local accounting on every ordinary unchanged-pair answer fails the first',
  'edits': [('session.ts',
             '  private takeRegistration(answer: RegistrationAnswer): void {\n'
             '    const keeper = this.keeper as PositionKeeper;\n'
             '    const before = keeper.current();\n'
             '    const unchanged =\n'
             '      before.mailbox_stream_id === answer.mailbox_stream_id &&\n'
             '      before.registration_seq === answer.commit.registration_seq &&\n'
             '      before.registration_stream === answer.commit.registration_stream;\n'
             '    keeper.apply({ type: "identity", mailboxStreamId: answer.mailbox_stream_id });\n'
             '    if (!unchanged) {\n'
             '      keeper.apply({ type: "registration", answer });\n'
             '      this.viewStarted();\n'
             '    }',
             '  private takeRegistration(answer: RegistrationAnswer): void {\n'
             '    const keeper = this.keeper as PositionKeeper;\n'
             '    keeper.apply({ type: "identity", mailboxStreamId: answer.mailbox_stream_id });\n'
             '    keeper.apply({ type: "registration", answer, reset: true });\n'
             '    this.viewStarted();')],
  'test': 'merged-view-restore',
  'rows': '\\(r1\\)'},
 {'check': 'ts-v-merged-view',
  'case': "first-watermark boundary (later marker of activated context's own pair)",
  'named': 'an unchanged-pair early return that suppresses the later-marker reset fails the second',
  'edits': [('session.ts',
             '    keeper.apply({ type: "registration", answer, reset: true });\n    this.viewStarted();',
             '    this.takeRegistration(answer);')],
  'test': 'merged-view-restore',
  'rows': '\\(q6, current first watermark\\)'},
 {'check': 'ts-v-merged-view',
  'case': 'registration retry (preserving read_seq on unchanged pair)',
  'named': 'A control that resets every retry',
  'edits': [('positions.ts',
             '      const retry = event.reset !== true && holdsRegistration(current, commit);',
             '      const retry = false;')],
  'test': 'session-positions',
  'rows': "a registration's answer applied again, as a retried registration gets it, keeps read_seq"},
 {'check': 'ts-v-merged-view',
  'case': 'registration retry (equal registration_seq under another registration_stream)',
  'named': 'and one that preserves read_seq after the resolved pair changes each fail their run',
  'edits': [('session.ts',
             '      before.registration_seq === answer.commit.registration_seq &&\n'
             '      before.registration_stream === answer.commit.registration_stream;',
             '      before.registration_seq === answer.commit.registration_seq;')],
  'test': 'session-positions',
  'rows': "a registration again answered with another pair, the same registration_seq under the restored identity's registration_stream"},
 {'check': 'ts-v-merged-view',
  'case': 'context_unknown marker cases (UM1, UM2, e)',
  'named': 'A library that ignores the marker fails the required report observation on either path',
  'edits': [('session.ts',
             '  private async handleGapMarker(work: Work, accepted: AcceptedGap): Promise<Handled> {\n'
             '    if (!(await this.tellGap(this.markerReport(accepted)))) return "wait";',
             '  private async handleGapMarker(work: Work, accepted: AcceptedGap): Promise<Handled> {\n'
             '    if (accepted.frame.item.gap.kind === "context_unknown") return "done";\n'
             '    if (!(await this.tellGap(this.markerReport(accepted)))) return "wait";')],
  'test': 'report-before-replacement',
  'rows': '\\(UM1, UM2, e\\)'},
 {'check': 'ts-v-merged-view',
  'case': 'context_unknown marker cases (UM1, UM2, e)',
  'named': 'and one that keys the report by the copy id creates two host records and fails',
  'edits': [('session.ts',
             '      recordKey: contextGapRecordKey(ctx, gapLossRecordKey(gap.loss as string)),',
             '      recordKey: contextGapRecordKey(\n'
             '        ctx,\n'
             '        `${accepted.frame.subject}:${accepted.frame.sequence}`\n'
             '      ),')],
  'test': 'report-before-replacement',
  'rows': '\\(UM1, UM2, e\\)'},
 {'check': 'ts-v-merged-view',
  'case': 'library-clause case 1 (one unread gap marker of each of the four kinds)',
  'named': 'One that takes markers only from its own mailbox',
  'edits': [('session.ts',
             '      return { alone: () => this.handleGapMarker(work, accepted) };',
             '      if (accepted.frame.subject !== this.ownMailbox) {\n'
             '        return { call: false, start: async () => () => this.passGapItem(accepted) };\n'
             '      }\n'
             '      return { alone: () => this.handleGapMarker(work, accepted) };')],
  'test': 'gap-markers',
  'rows': 'after a change of access the host is told once of an unread gap marker of each kind'},
 {'check': 'ts-v-merged-view',
  'case': 'library-clause case 1 (one unread gap marker of each of the four kinds)',
  'named': "one that treats `stream_replaced` as its own stream's replacement",
  'edits': [('session.ts',
             '    const { gap } = accepted.frame.item;\n'
             '    if (gap.kind === "context_unknown" && gap.context === this.context && !accepted.replay) {\n'
             '      this.lose();\n'
             '    }',
             '    const { gap } = accepted.frame.item;\n'
             '    if (gap.kind === "stream_replaced") {\n'
             '      this.streamReplaced(accepted.frame.mailbox_stream_id);\n'
             '    }\n'
             '    if (gap.kind === "context_unknown" && gap.context === this.context && !accepted.replay) {\n'
             '      this.lose();\n'
             '    }')],
  'test': 'gap-markers',
  'rows': 'after a change of access the host is told once of an unread gap marker of each kind'},
 {'check': 'ts-v-merged-view',
  'case': 'library-clause case 2 (a whole page of gap markers)',
  'named': 'One whose report moves no sequence, as today: it reads the first page again and again',
  'edits': [('session.ts',
             '    if (!(await this.tellGap(this.markerReport(accepted)))) return "wait";\n'
             '    if (this.queue.includes(work)) await this.passGapItem(accepted);',
             '    if (!(await this.tellGap(this.markerReport(accepted)))) return "wait";\n    void work;')],
  'test': 'gap-markers',
  'rows': "after a change of access, more gap markers in the earlier context's mailbox than a merged page holds"},
 {'check': 'ts-v-merged-view',
  'case': "library-clause case 3 (retention gap carried by a copy's frame)",
  'named': "One that passes the gap's `first_seq`",
  'edits': [('session.ts',
             '    if (report.mailbox !== "role") {\n'
             '      const keeper = this.keeper as PositionKeeper;\n'
             '      const mailboxStreamId =\n'
             '        report.mailbox === "context" ? keeper.current().mailbox_stream_id : report.mailboxStreamId;\n'
             '      if (mailboxStreamId !== undefined) await keeper.commit({ type: "gap", mailboxStreamId });\n'
             '    }',
             '    if (report.mailbox !== "role") {\n'
             '      const keeper = this.keeper as PositionKeeper;\n'
             '      const mailboxStreamId =\n'
             '        report.mailbox === "context" ? keeper.current().mailbox_stream_id : report.mailboxStreamId;\n'
             '      if (report.mailbox === "session") {\n'
             '        await keeper.commit({\n'
             '          type: "gap_item",\n'
             '          place: {\n'
             '            mailboxStreamId: report.mailboxStreamId,\n'
             '            seq: Number(report.firstSeq),\n'
             '            own: report.subject === this.ownMailbox,\n'
             '          },\n'
             '        });\n'
             '      } else if (mailboxStreamId !== undefined) {\n'
             '        await keeper.commit({ type: "gap", mailboxStreamId });\n'
             '      }\n'
             '    }')],
  'test': 'gap-markers',
  'rows': "a retention gap that a copy's frame carries passes nothing"},
 {'check': 'ts-v-merged-view',
  'case': 'library-clause case 4 (view starts again while marker of earlier view is queued)',
  'named': 'One that passes the old marker in the new view',
  'edits': [('session.ts',
             '    if (!(await this.tellGap(this.markerReport(accepted)))) return "wait";\n'
             '    if (this.queue.includes(work)) await this.passGapItem(accepted);',
             '    if (!(await this.tellGap(this.markerReport(accepted)))) return "wait";\n    await this.passGapItem(accepted);')],
  'test': 'gap-markers',
  'rows': 'the view starts again while the host has a marker of the earlier view'},
 {'check': 'ts-v-merged-view',
  'case': 'library-clause case 4 (view starts again with first page of own finished items)',
  'named': 'one that reads the first page again and again',
  'edits': [('session.ts',
             '    if (this.finished(accepted)) {\n'
             '      return { call: false, start: async () => () => this.passAccounted(accepted) };\n'
             '    }',
             '    if (this.finished(accepted)) {\n      return { call: false, start: async () => () => {} };\n    }')],
  'test': 'gap-markers',
  'rows': 'the view starts again while the host has a marker of the earlier view'},
 {'check': 'ts-v-merged-view',
  'case': 'library-clause case 5 (context_unknown marker naming new context itself)',
  'named': 'One that goes on without the tail check',
  'edits': [('session.ts',
             '    if (gap.kind === "context_unknown" && gap.context === this.context && !accepted.replay) {\n      this.lose();\n    }',
             '    void gap;')],
  'test': 'gap-markers',
  'rows': "a context_unknown marker in the earlier context's mailbox that names the reading context itself.*\\(registered\\)"},
 {'check': 'ts-v-merged-view',
  'case': 'library-clause case 5 (run 1: tail check finds it registered)',
  'named': 'one that registers again in run 1',
  'edits': [('session.ts',
             '    if (gap.kind === "context_unknown" && gap.context === this.context && !accepted.replay) {\n      this.lose();\n    }',
             '    if (gap.kind === "context_unknown" && gap.context === this.context && !accepted.replay) {\n'
             '      this.recover();\n'
             '    }')],
  'test': 'gap-markers',
  'rows': "a context_unknown marker in the earlier context's mailbox that names the reading context itself.*\\(registered\\)"},
 {'check': 'ts-v-merged-view',
  'case': 'library-clause case 5 (context_unknown marker naming new context itself)',
  'named': 'one that never goes on',
  'edits': [('session.ts',
             '      if (!("result" in reply)) return;\n      this.registered = true;\n      this.drain();',
             '      if (!("result" in reply)) return;')],
  'test': 'gap-markers',
  'rows': "a context_unknown marker in the earlier context's mailbox that names the reading context itself.*\\(registered\\)"},
 {'check': 'ts-v-merged-view',
  'case': 'library-clause case 6 (restored conversation)',
  'named': 'One that hands finished copies over again',
  'edits': [('session.ts',
             '    if (this.finished(accepted)) {\n'
             '      return { call: false, start: async () => () => this.passAccounted(accepted) };\n'
             '    }',
             '    if (false && this.finished(accepted)) {\n'
             '      return { call: false, start: async () => () => this.passAccounted(accepted) };\n'
             '    }')],
  'test': 'gap-markers',
  'rows': 'a restored conversation \\(view again\\)'},
 {'check': 'ts-v-merged-view',
  'case': 'library-clause case 6 (restored conversation)',
  'named': 'one that tells no source place, or tells it after the first call',
  'edits': [('session.ts',
             '      const { source } = position;\n'
             '      this.host.savedSourcePlace(\n'
             '        this.session,\n'
             '        this.context,\n'
             '        source === undefined\n'
             '          ? undefined\n'
             '          : { streamId: source.streamId, sequence: BigInt(source.seq) }\n'
             '      );',
             '      void position;')],
  'test': 'gap-markers',
  'rows': 'a restored conversation \\(resumed\\)'},
 {'check': 'ts-v-merged-view',
  'case': 'library-clause case 6 (restored conversation)',
  'named': 'or tells it after the first call',
  'edits': [('session.ts',
             '      const { source } = position;\n'
             '      this.host.savedSourcePlace(\n'
             '        this.session,\n'
             '        this.context,\n'
             '        source === undefined\n'
             '          ? undefined\n'
             '          : { streamId: source.streamId, sequence: BigInt(source.seq) }\n'
             '      );',
             '      const { source } = position;\n      void source;'),
            ('session.ts',
             '    const answer = await this.callHost(() => this.host.handle(copy));\n'
             '    if (HANDLE_OUTCOMES.includes(answer)) return answer;',
             '    const answer = await this.callHost(() => this.host.handle(copy));\n'
             '    const saved = this.keeper?.current().source;\n'
             '    this.host.savedSourcePlace(\n'
             '      this.session,\n'
             '      this.context,\n'
             '      saved === undefined ? undefined : { streamId: saved.streamId, sequence: BigInt(saved.seq) }\n'
             '    );\n'
             '    if (HANDLE_OUTCOMES.includes(answer)) return answer;')],
  'test': 'gap-markers',
  'rows': 'a restored conversation \\(resumed\\)'},
 {'check': 'ts-v-merged-view',
  'case': 'library-clause case 7 (ordinary restart)',
  'named': 'One that gives the host `mailbox_seq`',
  'edits': [('session.ts',
             '      this.host.savedSourcePlace(\n'
             '        this.session,\n'
             '        this.context,\n'
             '        source === undefined\n'
             '          ? undefined\n'
             '          : { streamId: source.streamId, sequence: BigInt(source.seq) }\n'
             '      );',
             '      this.host.savedSourcePlace(\n'
             '        this.session,\n'
             '        this.context,\n'
             '        source === undefined\n'
             '          ? undefined\n'
             '          : { streamId: source.streamId, sequence: BigInt(position.mailbox_seq) }\n'
             '      );')],
  'test': 'gap-markers',
  'rows': 'an ordinary restart after a marker'},
 {'check': 'ts-v-merged-view',
  'case': 'library-clause case 7 (ordinary restart)',
  'named': 'one whose session copies carry no source place',
  'edits': [('session.ts', '      ...(source === undefined ? {} : { source }),', '      ...(false && source === undefined ? {} : {}),')],
  'test': 'gap-markers',
  'rows': 'an ordinary restart after a marker'},
 {'check': 'ts-v-merged-view',
  'case': "library-clause case 8 (ended session's unread markers)",
  'named': 'One that reports only `retention`, as today',
  'edits': [('session.ts',
             '    } else if (isAcceptedGap(accepted) && accepted.frame.item.gap.kind !== "withheld") {\n'
             '      if (!(await this.tellPredecessorGap(accepted))) return "wait";\n'
             '    }',
             '    } else if (isAcceptedGap(accepted) && accepted.frame.item.gap.kind === "retention") {\n'
             '      if (!(await this.tellPredecessorGap(accepted))) return "wait";\n'
             '    }')],
  'test': 'gap-markers',
  'rows': 'a successor is told of each unread gap marker.*\\(a copy follows\\)'},
 {'check': 'ts-v-merged-view',
  'case': "library-clause case 8 (ended session's unread markers, host waits)",
  'named': 'one that moves the progress before the answer',
  'edits': [('session.ts',
             '    } else if (isAcceptedGap(accepted) && accepted.frame.item.gap.kind !== "withheld") {\n'
             '      if (!(await this.tellPredecessorGap(accepted))) return "wait";\n'
             '    }',
             '    } else if (isAcceptedGap(accepted) && accepted.frame.item.gap.kind !== "withheld") {\n'
             '      const { frame: gf } = accepted;\n'
             '      const prevProg = this.predecessorProgress.get(predecessor);\n'
             '      if (prevProg === undefined || gf.sequence > prevProg) {\n'
             '        this.predecessorProgress.set(predecessor, gf.sequence);\n'
             '      }\n'
             '      if (!(await this.tellPredecessorGap(accepted))) return "wait";\n'
             '    }')],
  'test': 'gap-markers',
  'rows': 'a successor is told of each unread gap marker.*\\(the host waits\\)'},
 {'check': 'ts-v-merged-view',
  'case': "library-clause case 8 (ended session's unread markers)",
  'named': 'one that pauses the successor',
  'edits': [('session.ts',
             '  private async tellPredecessorGap(accepted: AcceptedGap): Promise<boolean> {\n'
             '    const { frame } = accepted;\n'
             '    const key = `${frame.subject} ${frame.mailbox_stream_id} ${frame.sequence}`;\n'
             '    if (this.toldPredecessorGaps.has(key)) return true;\n'
             '    if (!(await this.tellGap(this.markerReport(accepted)))) return false;\n'
             '    this.toldPredecessorGaps.add(key);\n'
             '    return true;\n'
             '  }',
             '  private async tellPredecessorGap(accepted: AcceptedGap): Promise<boolean> {\n'
             '    const { frame } = accepted;\n'
             '    const key = `${frame.subject} ${frame.mailbox_stream_id} ${frame.sequence}`;\n'
             '    if (this.toldPredecessorGaps.has(key)) return true;\n'
             '    if (!(await this.tellGap(this.markerReport(accepted)))) return false;\n'
             '    this.toldPredecessorGaps.add(key);\n'
             '    if (frame.item.gap.kind === "context_unknown") this.lose();\n'
             '    return true;\n'
             '  }')],
  'test': 'gap-markers',
  'rows': 'a successor is told of each unread gap marker.*\\(a copy follows\\)'},
 {'check': 'ts-v-merged-view',
  'case': 'case (a) (context starts with no saved source place)',
  'named': 'A library that tells nothing',
  'edits': [('session.ts',
             '      this.host.savedSourcePlace(\n'
             '        this.session,\n'
             '        this.context,\n'
             '        source === undefined\n'
             '          ? undefined\n'
             '          : { streamId: source.streamId, sequence: BigInt(source.seq) }\n'
             '      );',
             '      if (source !== undefined) {\n'
             '        this.host.savedSourcePlace(this.session, this.context, {\n'
             '          streamId: source.streamId,\n'
             '          sequence: BigInt(source.seq),\n'
             '        });\n'
             '      }')],
  'test': 'roles-retention',
  'rows': 'a start after role mail alone tells the host, before its first call, that there is no saved source place'},
 {'check': 'ts-v-merged-view',
  'case': 'case (a) (context starts with no saved source place)',
  'named': 'or tells a mailbox_seq, fails it',
  'edits': [('session.ts',
             '        source === undefined\n          ? undefined\n          : { streamId: source.streamId, sequence: BigInt(source.seq) }',
             '        source === undefined\n'
             '          ? { streamId: position.mailbox_stream_id ?? "", sequence: BigInt(position.mailbox_seq) }\n'
             '          : { streamId: source.streamId, sequence: BigInt(source.seq) }')],
  'test': 'roles-retention',
  'rows': 'a start after role mail alone tells the host, before its first call, that there is no saved source place'},
 {'check': 'ts-v-merged-view',
  'case': 'case (b) (host answers wait to a marker of another mailbox)',
  'named': 'A library that passes the marker after wait fails it',
  'edits': [('session.ts',
             '  private async handleGapMarker(work: Work, accepted: AcceptedGap): Promise<Handled> {\n'
             '    if (!(await this.tellGap(this.markerReport(accepted)))) return "wait";\n'
             '    if (this.queue.includes(work)) await this.passGapItem(accepted);',
             '  private async handleGapMarker(work: Work, accepted: AcceptedGap): Promise<Handled> {\n'
             '    const answered = await this.tellGap(this.markerReport(accepted));\n'
             '    if (this.queue.includes(work)) await this.passGapItem(accepted);\n'
             '    if (!answered) return "wait";')],
  'test': 'gap-markers',
  'rows': "after a change of access the host first answers wait to a marker of the earlier context's mailbox"},
 {'check': 'ts-v-restore-move',
  'case': 'restore, rollback, and lost position (source sequence filtering)',
  'named': 'Sequence-only filtering',
  'edits': [('session.ts',
             '    if (this.finished(accepted)) {\n'
             '      return { call: false, start: async () => () => this.passAccounted(accepted) };\n'
             '    }',
             '    if (this.finished(accepted)) {\n'
             '      return { call: false, start: async () => () => this.passAccounted(accepted) };\n'
             '    }\n'
             '    if (isAcceptedCopy(accepted) && !accepted.replay) {\n'
             '      const src = copySource(accepted);\n'
             '      const saved = (this.keeper as PositionKeeper).current().source;\n'
             '      if (src !== undefined && saved !== undefined && Number(src.sequence) <= saved.seq) {\n'
             '        return { call: false, start: async () => () => this.passAccounted(accepted) };\n'
             '      }\n'
             '    }')],
  'test': 'session-restore',
  'rows': 'a position rolled back below copies the host handled|a lost position re-reads the mailbox'},
 {'check': 'ts-v-restore-move',
  'case': 'restore, retry, and distinct publications (copy-id / store-time / incarnation key)',
  'named': 'copy-id/event-id/store-time/incarnation keys',
  'edits': [('session.ts',
             '    const copy: NativeCopy = {\n      session,\n      publicationDigest: frame.item.copy.publication_digest,',
             '    const copy: NativeCopy = {\n'
             '      session,\n'
             '      publicationDigest: `${frame.mailbox_stream_id}:${frame.sequence}:${frame.stored_at_ns}`,')],
  'test': 'session-restore',
  'rows': 'a restore that loses a handled copy brings its retry at a reused sequence'},
 {'check': 'ts-v-restore-move',
  'case': 'already-applied advances as repeat, no handled receipt',
  'named': 'Already-applied advances as repeat, no handled receipt',
  'edits': [('session.ts',
             '            : () => this.commitCopy(accepted, answer === "applied" ? "handled" : "repeat")\n',
             '            : () => this.commitCopy(accepted, "handled")\n')],
  'test': 'session-restore',
  'rows': 'a position rolled back below copies the host handled'},
 {'check': 'ts-v-restore-move',
  'case': 'retired/unknown return with follows',
  'named': 'Dropped follows',
  'edits': [('session.ts',
             '    const topics = this.follows ?? [...(await this.host.follows())];',
             '    const topics = [...(await this.host.follows())];')],
  'test': 'session-protocol',
  'rows': 'a tail check answering a retired or an unknown challenge reports one gap of each kind'},
 {'check': 'ts-v-restore-move',
  'case': 'marked replay without position change',
  'named': 'replay position changes',
  'edits': [('session.ts',
             '    if (replay || frame.mailbox !== "session") return undefined;',
             '    if (frame.mailbox !== "session") return undefined;')],
  'test': 'session-restore',
  'rows': 'a replay frame reaches the host as a replay and moves no position'},
 {'check': 'ts-v-restore-move',
  'case': 'empty send refusal',
  'named': 'empty delivery',
  'edits': [('publish.ts',
             '  if (body.length === 0) return { refusal: { reason: "empty" } };',
             '  if (body.length === 0) return { envelope: { source: "agent", payload_summary: "" } as Envelope };')],
  'test': 'send-refusal',
  'rows': 'an empty send fails to its sender before anything is charged or published'},
 {'check': 'ts-v-restore-move',
  'case': 'reload-state case (first run: direct mail)',
  'named': 'A library that names direct mail or role mail as reloadable fails',
  'edits': [('session.ts',
             '  private reloadHints(): NativeReloadState {\n    return issueReloadHints(this.follows ?? []);\n  }',
             '  private reloadHints(): NativeReloadState {\n'
             '    return [...issueReloadHints(this.follows ?? []), { kind: "project", project: "DIRECT" }];\n'
             '  }')],
  'test': 'reload-state',
  'rows': 'a context whose applied follows are an issue in its new form'},
 {'check': 'ts-v-restore-move',
  'case': 'reload-state case (first run: role mail)',
  'named': 'A library that names direct mail or role mail as reloadable fails',
  'edits': [('host.ts',
             '    recordKey: identity.digest,\n    reload: [],\n  };',
             '    recordKey: identity.digest,\n    reload: [{ kind: "scope" }],\n  };')],
  'test': 'reload-state',
  'rows': 'a context whose applied follows are an issue in its new form'},
 {'check': 'ts-v-restore-move',
  'case': 'reload-state case (first run: old-form issue)',
  'named': 'one that leaves out the old-form issue',
  'edits': [('session.ts',
             '  private reloadHints(): NativeReloadState {\n    return issueReloadHints(this.follows ?? []);\n  }',
             '  private reloadHints(): NativeReloadState {\n'
             '    return issueReloadHints(\n'
             '      (this.follows ?? []).filter((f) => !/^notifications\\.dispatch\\.issue\\.[A-Z]+-\\d+\\./.test(f))\n'
             '    );\n'
             '  }')],
  'test': 'reload-state',
  'rows': 'a context whose applied follows are an issue in its new form'},
 {'check': 'ts-v-restore-move',
  'case': "reload-state case (first run: project's issues)",
  'named': "one that leaves out the project's issues",
  'edits': [('session.ts',
             '  private reloadHints(): NativeReloadState {\n    return issueReloadHints(this.follows ?? []);\n  }',
             '  private reloadHints(): NativeReloadState {\n'
             '    return issueReloadHints(this.follows ?? []).filter((hint) => hint.kind !== "project");\n'
             '  }')],
  'test': 'reload-state',
  'rows': 'a context whose applied follows are an issue in its new form'},
 {'check': 'ts-v-restore-move',
  'case': 'reload-state case (first run: scope-wide entry)',
  'named': 'one that leaves out the scope-wide entry',
  'edits': [('session.ts',
             '  private reloadHints(): NativeReloadState {\n    return issueReloadHints(this.follows ?? []);\n  }',
             '  private reloadHints(): NativeReloadState {\n'
             '    return issueReloadHints(this.follows ?? []).filter((hint) => hint.kind !== "scope");\n'
             '  }')],
  'test': 'reload-state',
  'rows': 'a context whose applied follows are an issue in its new form'},
 {'check': 'ts-v-restore-move',
  'case': 'reload-state case (first run: pending follow)',
  'named': 'one that takes the pending follow',
  'edits': [('session.ts',
             '  private reloadHints(): NativeReloadState {\n    return issueReloadHints(this.follows ?? []);\n  }',
             '  private reloadHints(): NativeReloadState {\n'
             '    const pending = [...this.pendingChanges]\n'
             '      .filter((c) => c.verb === "follow")\n'
             '      .flatMap((c) => c.topics);\n'
             '    return issueReloadHints([...(this.follows ?? []), ...pending]);\n'
             '  }')],
  'test': 'reload-state',
  'rows': 'a context whose applied follows are an issue in its new form'},
 {'check': 'ts-v-restore-move',
  'case': 'reload-state case (first run: gap kind or range)',
  'named': "one that drops a gap's kind or range",
  'edits': [('session.ts',
             '          kind: answer.gap.kind,\n          firstSeq: answer.gap.first_seq,',
             '          kind: answer.gap.kind,\n          firstSeq: 0n,')],
  'test': 'reload-state',
  'rows': 'a context whose applied follows are an issue in its new form'},
 {'check': 'ts-v-restore-move',
  'case': 'reload-state case (first run: reports a gap as recovered)',
  'named': 'and one that reports a gap as recovered because its list is not empty',
  'edits': [('host.ts',
             'export function sessionGapReport(\n'
             '  gap: Omit<SessionGapReport, "mailbox" | "recordKey">\n'
             '): SessionGapReport {\n'
             '  const { subject, mailboxStreamId, kind, firstSeq } = gap;\n'
             '  const recordKey = `session ${subject} ${mailboxStreamId} ${kind} ${firstSeq}`;\n'
             '  return { ...gap, mailbox: "session", recordKey };\n'
             '}',
             'export function sessionGapReport(\n'
             '  gap: Omit<SessionGapReport, "mailbox" | "recordKey">\n'
             '): SessionGapReport {\n'
             '  const { subject, mailboxStreamId, kind, firstSeq } = gap;\n'
             '  const recordKey = `session ${subject} ${mailboxStreamId} ${kind} ${firstSeq}`;\n'
             '  return {\n'
             '    ...gap,\n'
             '    mailbox: "session",\n'
             '    recordKey,\n'
             '    ...(gap.reload.length > 0 ? { recovered: true } : {}),\n'
             '  } as SessionGapReport;\n'
             '}')],
  'test': 'reload-state',
  'rows': 'a context whose applied follows are an issue in its new form'},
 {'check': 'ts-v-restore-move',
  'case': 'reload-state case (second run: document or GitHub follow)',
  'named': 'a library that names the document or the GitHub follow as reloadable, in any entry, fails that run, since in the first run the '
           "context's other follows already give the entries such a library would add",
  'edits': [('session.ts',
             '  private reloadHints(): NativeReloadState {\n    return issueReloadHints(this.follows ?? []);\n  }',
             '  private reloadHints(): NativeReloadState {\n'
             '    const hints = issueReloadHints(this.follows ?? []);\n'
             '    const extra = (this.follows ?? []).some(\n'
             '      (f) => f.startsWith("notifications.dispatch.document.") || f.startsWith("notifications.github.")\n'
             '    );\n'
             '    if (extra && !hints.some((h) => h.kind === "scope")) {\n'
             '      return [{ kind: "scope" }, ...hints];\n'
             '    }\n'
             '    return hints;\n'
             '  }')],
  'test': 'reload-state',
  'rows': 'a context whose only follows are a GitHub repository and a Dispatch document'},
 {'check': 'ts-v-restore-move',
  'case': 'reload-state case (single-follow context 1: event-type filter of QA)',
  'named': 'A library that leaves out any of these three follows',
  'edits': [('session.ts',
             '  private reloadHints(): NativeReloadState {\n    return issueReloadHints(this.follows ?? []);\n  }',
             '  private reloadHints(): NativeReloadState {\n'
             '    return issueReloadHints(\n'
             '      (this.follows ?? []).filter((f) => !f.endsWith(".comment.created"))\n'
             '    );\n'
             '  }')],
  'test': 'reload-state',
  'rows': 'a context whose one applied follow is an event-type filter of the issues of project QA'},
 {'check': 'ts-v-restore-move',
  'case': 'reload-state case (single-follow context 2: old wildcard filter)',
  'named': "or that reads the old wildcard filter without its old-form reading, leaves that context's list empty and fails its context",
  'edits': [('session.ts',
             '  private reloadHints(): NativeReloadState {\n    return issueReloadHints(this.follows ?? []);\n  }',
             '  private reloadHints(): NativeReloadState {\n'
             '    return issueReloadHints(\n'
             '      (this.follows ?? []).filter((f) => f !== "notifications.dispatch.issue.*.comment.created")\n'
             '    );\n'
             '  }')],
  'test': 'reload-state',
  'rows': 'a context whose one applied follow is the old wildcard filter'},
 {'check': 'ts-v-restore-move',
  'case': 'reload-state case (single-follow context 3: every Dispatch subject)',
  'named': 'A library that leaves out any of these three follows',
  'edits': [('session.ts',
             '  private reloadHints(): NativeReloadState {\n    return issueReloadHints(this.follows ?? []);\n  }',
             '  private reloadHints(): NativeReloadState {\n'
             '    return issueReloadHints(\n'
             '      (this.follows ?? []).filter((f) => f !== "notifications.dispatch.>")\n'
             '    );\n'
             '  }')],
  'test': 'reload-state',
  'rows': 'a context whose one applied follow is every Dispatch subject'}]
UNPLANTED, UNTESTED = [], []
