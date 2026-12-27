"""Generated from faults-old."""
FAULTS = [{'check': 'ts-v-protocol',
  'case': 'ENVOY_MAILBOXES republish vs ENVOY_NOTIFICATIONS',
  'named': 'A mutant that expects ENVOY_NOTIFICATIONS rejects the genuine republish.',
  'edits': [('frame-acceptance.ts',
             '    const decoded = decodeFrame(headers, message.payload);\n    if (!decoded.ok) return [this.dropRefused(decoded.refusal)];',
             '    const stream = headers.find(([name]) => name === NATS_STREAM_HEADER)?.[1];\n'
             '    if (stream !== "ENVOY_NOTIFICATIONS") return [this.drop("wrong_stream", NATS_STREAM_HEADER)];\n'
             '    const decoded = decodeFrame(headers, message.payload);\n'
             '    if (!decoded.ok) return [this.dropRefused(decoded.refusal)];')],
  'test': 'session-protocol',
  'rows': 'genuine republished frames reach the host once each in stored order'},
 {'check': 'ts-v-protocol',
  'case': 'ENVOY_MAILBOXES republish vs ENVOY_NOTIFICATIONS',
  'named': 'A mutant that ignores Nats-Stream accepts the wrong-stream frame.',
  'edits': [('frame-acceptance.ts',
             '    const decoded = decodeFrame(headers, message.payload);\n    if (!decoded.ok) return [this.dropRefused(decoded.refusal)];',
             '    const fixed: NativeHeaders = headers.map(([name, value]) =>\n'
             '      name === NATS_STREAM_HEADER ? [name, "ENVOY_MAILBOXES"] : [name, value]\n'
             '    );\n'
             '    const decoded = decodeFrame(fixed, message.payload);\n'
             '    if (!decoded.ok) return [this.dropRefused(decoded.refusal)];')],
  'test': 'session-protocol',
  'rows': 'an otherwise valid frame naming ENVOY_NOTIFICATIONS and a service frame carrying Nats-TTL'},
 {'check': 'ts-v-protocol',
  'case': 'injected PubAcks / accept-any-live-message',
  'named': 'Accept-any-live-message ... mutants each fail.',
  'edits': [('frame-acceptance.ts',
             '    const headers = message.headers;\n'
             '    if (headers === undefined || headers.length === 0) return [this.drop("not_a_frame")];',
             '    const headers = message.headers;\n    if (headers === undefined || headers.length === 0) return [{ type: "buffer" }];')],
  'test': 'session-protocol',
  'rows': 'headerless PubAcks aimed at the live subject'},
 {'check': 'ts-v-protocol',
  'case': 'watch and replay controls',
  'named': '... reply-required-for-watch ... mutants each fail.',
  'edits': [('session.ts',
             '    if (reply === undefined || reply === "") {\n'
             '      if (isExactControl(value, "watch")) this.options.onAgentStreamControl({ type: "watch" });\n'
             '      else this.controlDrops.replyless_not_watch += 1;\n'
             '      return;\n'
             '    }',
             '    if (reply === undefined || reply === "") {\n      this.controlDrops.replyless_not_watch += 1;\n      return;\n    }')],
  'test': 'session-protocol',
  'rows': "a replyless watch and a replay with a reply reach the host's control callback"},
 {'check': 'ts-v-protocol',
  'case': 'position advance after handling',
  'named': '... and advance-before-handling mutants each fail.',
  'edits': [('session.ts',
             '    return {\n'
             '      call: true,\n'
             '      start: () =>\n'
             '        this.show(accepted, read.origin).then((answer) =>\n'
             '          answer === "wait"\n'
             '            ? "wait"\n'
             '            : () => this.commitCopy(accepted, answer === "applied" ? "handled" : "repeat")\n'
             '        ),\n'
             '    };',
             '    return {\n'
             '      call: true,\n'
             '      start: () => {\n'
             '        void this.commitCopy(accepted, "handled");\n'
             '        return this.show(accepted, read.origin).then((answer) =>\n'
             '          answer === "wait"\n'
             '            ? "wait"\n'
             '            : () => this.commitCopy(accepted, answer === "applied" ? "handled" : "repeat")\n'
             '        );\n'
             '      },\n'
             '    };')],
  'test': 'handler-order',
  'rows': '\\(b\\)'},
 {'check': 'ts-v-protocol',
  'case': 'Nats-TTL on republish',
  'named': 'A mutant that refuses Nats-TTL on a republish drops every genuine republish and fails.',
  'edits': [('frame-acceptance.ts',
             '    const decoded = decodeFrame(headers, message.payload);\n    if (!decoded.ok) return [this.dropRefused(decoded.refusal)];',
             '    if (headers.some(([name]) => name === "Nats-TTL")) {\n'
             '      return [this.drop("forbidden_header", "Nats-TTL")];\n'
             '    }\n'
             '    const decoded = decodeFrame(headers, message.payload);\n'
             '    if (!decoded.ok) return [this.dropRefused(decoded.refusal)];')],
  'test': 'session-protocol',
  'rows': 'genuine republished frames reach the host once each in stored order'},
 {'check': 'ts-v-protocol',
  'case': 'transfer_pending',
  'named': 'A mutant that delivers or reports a gap on transfer_pending fails.',
  'edits': [('session.ts',
             '            if (!("refusal" in reply) || !isRetryChangeRefusal(reply.refusal)) {\n'
             '              throw new RefusedRequest("register", changeRefusalWord(reply));\n'
             '            }\n'
             '            await this.sleep(reply.refusal.retry_after_ms);\n'
             '            break;',
             '            if (!("refusal" in reply) || !isRetryChangeRefusal(reply.refusal)) {\n'
             '              throw new RefusedRequest("register", changeRefusalWord(reply));\n'
             '            }\n'
             '            if (reply.refusal.refused === "transfer_pending") {\n'
             '              await this.host.reportGap({\n'
             '                session: this.session,\n'
             '                mailbox: "context",\n'
             '                kind: "context_unknown",\n'
             '                ctx: this.context,\n'
             '                recordKey: `transfer_pending ${this.context}`,\n'
             '                reload: [],\n'
             '              });\n'
             '            }\n'
             '            await this.sleep(reply.refusal.retry_after_ms);\n'
             '            break;')],
  'test': 'session-protocol',
  'rows': 'a registration answered transfer_pending twice'},
 {'check': 'ts-v-protocol',
  'case': 'd1 and d2',
  'named': 'A mutant that asks again after copy_not_found or bad_request never hands over the further copy in d1 and d2',
  'edits': [('session.ts',
             '          if (code === "copy_not_found" || code === "bad_request") {\n'
             '            this.deadLetterRefusals[code] += 1;\n'
             '            console.error(\n'
             '              `ERROR envoy native session ${this.session} context ${this.context}: catch-up refused the dead letter of the '
             'copy at mailbox_seq ${sequence} of ${mailbox_stream_id} with ${code} (of reason ${refusal.reason}; publication digest '
             '${item.copy.publication_digest}); it passes with no dead letter`\n'
             '            );\n'
             '            return "excluded";\n'
             '          }',
             '          if (code === "copy_not_found" || code === "bad_request") {\n'
             '            await this.sleep(this.periods.unavailableRetryMs);\n'
             '            break;\n'
             '          }')],
  'test': 'session-protocol',
  'rows': '\\(d1\\)|\\(d2\\) a dead letter'},
 {'check': 'ts-v-protocol',
  'case': 'd5',
  'named': "and one that does so for a predecessor's copy alone fails d5",
  'edits': [('session.ts',
             '          if (code === "copy_not_found" || code === "bad_request") {\n'
             '            this.deadLetterRefusals[code] += 1;\n'
             '            console.error(\n'
             '              `ERROR envoy native session ${this.session} context ${this.context}: catch-up refused the dead letter of the '
             'copy at mailbox_seq ${sequence} of ${mailbox_stream_id} with ${code} (of reason ${refusal.reason}; publication digest '
             '${item.copy.publication_digest}); it passes with no dead letter`\n'
             '            );\n'
             '            return "excluded";\n'
             '          }',
             '          if (code === "copy_not_found" || code === "bad_request") {\n'
             '            if (this.predecessorOf(accepted) !== undefined) {\n'
             '              await this.sleep(this.periods.unavailableRetryMs);\n'
             '              break;\n'
             '            }\n'
             '            this.deadLetterRefusals[code] += 1;\n'
             '            console.error(\n'
             '              `ERROR envoy native session ${this.session} context ${this.context}: catch-up refused the dead letter of the '
             'copy at mailbox_seq ${sequence} of ${mailbox_stream_id} with ${code} (of reason ${refusal.reason}; publication digest '
             '${item.copy.publication_digest}); it passes with no dead letter`\n'
             '            );\n'
             '            return "excluded";\n'
             '          }')],
  'test': 'inherited-read',
  'rows': '\\(d5\\)'},
 {'check': 'ts-v-protocol',
  'case': 'd3',
  'named': 'one that ends the wait at any refusal, or at a lost answer, passes the copy in d3 with no dead letter',
  'edits': [('session.ts',
             '          if (isRetryRefusal(reply.refusal)) {\n'
             '            await this.sleep(reply.refusal.retry_after_ms);\n'
             '            break;\n'
             '          }',
             '          if (isRetryRefusal(reply.refusal)) {\n            return "excluded";\n          }')],
  'test': 'session-protocol',
  'rows': '\\(d3\\)'},
 {'check': 'ts-v-protocol',
  'case': 'd3',
  'named': 'one that ends the wait ... at a lost answer, passes the copy in d3 with no dead letter',
  'edits': [('session.ts',
             '        case "no_responders":\n'
             '          await this.sleep(this.periods.unavailableRetryMs);\n'
             '          break;\n'
             '        case "lost":\n'
             '          break;\n'
             '        case "closed":\n'
             '          return "passed";',
             '        case "no_responders":\n'
             '          await this.sleep(this.periods.unavailableRetryMs);\n'
             '          break;\n'
             '        case "lost":\n'
             '          return "excluded";\n'
             '        case "closed":\n'
             '          return "passed";')],
  'test': 'session-protocol',
  'rows': '\\(d3\\)'},
 {'check': 'ts-v-protocol',
  'case': 'd4',
  'named': 'one that asks on under the earlier identity never hands over the other copy in d4',
  'edits': [('session.ts',
             '    const anotherIdentity = () => {\n'
             '      const held = this.acceptance?.heldIdentity();\n'
             '      return held !== undefined && held !== mailbox_stream_id;\n'
             '    };',
             '    const anotherIdentity = () => false;')],
  'test': 'session-protocol',
  'rows': '\\(d4\\)'},
 {'check': 'ts-v-protocol',
  'case': 'd4',
  'named': 'and one that acts on the late answer moves its position to the old sequence there',
  'edits': [('session.ts',
             '      const outcome = await client.send("deadletter", requestId, body);\n      if (anotherIdentity()) return "passed";',
             '      const outcome = await client.send("deadletter", requestId, body);'),
            ('session.ts',
             '    if (end === "excluded") await this.passAccounted(accepted);',
             '    if (end === "excluded") {\n'
             '      const current = (this.keeper as PositionKeeper).current().mailbox_stream_id;\n'
             '      await (this.keeper as PositionKeeper).commit({\n'
             '        type: "accounted_item",\n'
             '        mailboxStreamId: current ?? accepted.frame.mailbox_stream_id,\n'
             '        seq: Number(accepted.frame.sequence),\n'
             '        activated: true,\n'
             '      });\n'
             '    }')],
  'test': 'session-protocol',
  'rows': '\\(d4\\)'},
 {'check': 'ts-v-protocol',
  'case': 'd4',
  'named': "one that names the identity of the moment and not the frame's gets a dead letter stored for the other copy in d4",
  'edits': [('session.ts',
             '    const anotherIdentity = () => {\n'
             '      const held = this.acceptance?.heldIdentity();\n'
             '      return held !== undefined && held !== mailbox_stream_id;\n'
             '    };\n'
             '    for (;;) {\n'
             '      if (this.stopped || anotherIdentity()) return "passed";\n'
             '      const outcome = await client.send("deadletter", requestId, body);',
             '    const anotherIdentity = () => false;\n'
             '    for (;;) {\n'
             '      if (this.stopped || anotherIdentity()) return "passed";\n'
             '      const currentId = this.acceptance?.heldIdentity() ?? mailbox_stream_id;\n'
             '      const outcome = await client.send("deadletter", requestId, {\n'
             '        ...body,\n'
             '        mailbox_stream_id: currentId,\n'
             '      });')],
  'test': 'session-protocol',
  'rows': '\\(d4\\)'},
 {'check': 'ts-v-protocol',
  'case': 'd4',
  'named': 'and one that moves its new position to the old sequence never hands that copy over',
  'edits': [('session.ts',
             '    if (end === "excluded") await this.passAccounted(accepted);\n'
             '    else if (end === "stored") await this.commitCopy(accepted, "refused");',
             '    if (end === "excluded") await this.passAccounted(accepted);\n'
             '    else if (end === "stored") await this.commitCopy(accepted, "refused");\n'
             '    else if (end === "passed") {\n'
             '      const current = (this.keeper as PositionKeeper).current().mailbox_stream_id;\n'
             '      if (current !== undefined) {\n'
             '        await (this.keeper as PositionKeeper).commit({\n'
             '          type: "copy",\n'
             '          outcome: "refused",\n'
             '          place: { mailboxStreamId: current, seq: Number(accepted.frame.sequence), own: true },\n'
             '        });\n'
             '      }\n'
             '    }')],
  'test': 'session-protocol',
  'rows': '\\(d4\\)'},
 {'check': 'ts-v-protocol',
  'case': 'd6',
  'named': 'one that hands on or refuses each frame of an inherited read as it comes fails d6',
  'edits': [('frame-acceptance.ts',
             '  private stepInherited(\n'
             '    buffered: Buffered,\n'
             '    inherited: InheritedAttempt,\n'
             '    out: FrameDecision[]\n'
             '  ): boolean {\n'
             '    if (inherited.sent === undefined) return false;\n'
             '    const { frame } = buffered;\n'
             '    // `readable` passed it for the covered predecessor its mailbox names.\n'
             '    const predecessor = frame.mailbox_session as string;\n'
             '    if (\n'
             '      frame.last_sequence !== inherited.head ||\n'
             '      frame.sequence > (inherited.sent.get(predecessor) ?? 0n)\n'
             '    ) {',
             '  private stepInherited(\n'
             '    buffered: Buffered,\n'
             '    inherited: InheritedAttempt,\n'
             '    out: FrameDecision[]\n'
             '  ): boolean {\n'
             '    const { frame } = buffered;\n'
             '    const predecessor = frame.mailbox_session as string;\n'
             '    if (inherited.sent === undefined) {\n'
             '      inherited.head = frame.sequence;\n'
             '      inherited.taken.set(predecessor, frame.sequence);\n'
             '      out.push(this.deliver(buffered));\n'
             '      return true;\n'
             '    }\n'
             '    // `readable` passed it for the covered predecessor its mailbox names.\n'
             '    if (\n'
             '      frame.last_sequence !== inherited.head ||\n'
             '      frame.sequence > (inherited.sent.get(predecessor) ?? 0n)\n'
             '    ) {')],
  'test': 'inherited-read',
  'rows': '\\(d6\\)'},
 {'check': 'ts-v-protocol',
  'case': 'd7',
  'named': 'one that takes retired or unknown as a final answer passes the copy in d7 with no dead letter',
  'edits': [('session.ts',
             '          if (isContextGone(reply.refusal)) return "recover";',
             '          if (isContextGone(reply.refusal)) return "excluded";')],
  'test': 'session-protocol',
  'rows': '\\(d7, '},
 {'check': 'ts-v-protocol',
  'case': 'd8',
  'named': 'one that reports no predecessor progress for a terminally refused copy alone never delivers B in d8',
  'edits': [('session.ts',
             '      if ("refused" in verified) {\n'
             '        const end = await this.deadLetter(accepted, verified.refused);\n'
             '        if (end !== "stored" && end !== "excluded") {\n'
             '          return end === "recover" ? "recover" : "done";\n'
             '        }\n'
             '      } else if ((await this.show(accepted, verified.origin)) === "wait") {\n'
             '        return "wait";\n'
             '      }',
             '      if ("refused" in verified) {\n'
             '        const end = await this.deadLetter(accepted, verified.refused);\n'
             '        if (end !== "stored") {\n'
             '          return end === "recover" ? "recover" : "done";\n'
             '        }\n'
             '      } else if ((await this.show(accepted, verified.origin)) === "wait") {\n'
             '        return "wait";\n'
             '      }')],
  'test': 'inherited-read',
  'rows': '\\(d8\\) terminal inherited prefix'},
 {'check': 'ts-v-protocol',
  'case': 'd8 (lost progress report)',
  'named': 'A control that reports each new prefix once and never again loses its only report, receives A at every read and never reaches '
           'B, so it fails.',
  'edits': [('session.ts',
             '  private progressReport(): ProgressReport {\n'
             '    return [...this.predecessorProgress].map(([session, last_seq]) => ({ session, last_seq }));\n'
             '  }',
             '  private readonly reportedOnce = new Map<string, bigint>();\n'
             '  private progressReport(): ProgressReport {\n'
             '    const out: { session: string; last_seq: bigint }[] = [];\n'
             '    for (const [session, last_seq] of this.predecessorProgress) {\n'
             '      if ((this.reportedOnce.get(session) ?? 0n) < last_seq) {\n'
             '        this.reportedOnce.set(session, last_seq);\n'
             '        out.push({ session, last_seq });\n'
             '      }\n'
             '    }\n'
             '    return out;\n'
             '  }')],
  'test': 'inherited-read',
  'rows': '\\(d8\\) lost predecessor-progress report'},
 {'check': 'ts-v-protocol',
  'case': 'd8 (retry barriers)',
  'named': "one that advances P's progress past A on a lost answer or unavailable ... fails d8",
  'edits': [('session.ts',
             '          if (isRetryRefusal(reply.refusal)) {\n'
             '            await this.sleep(reply.refusal.retry_after_ms);\n'
             '            break;\n'
             '          }',
             '          if (isRetryRefusal(reply.refusal)) {\n'
             '            const pred = this.predecessorOf(accepted);\n'
             '            if (pred !== undefined) this.predecessorProgress.set(pred, sequence);\n'
             '            await this.sleep(reply.refusal.retry_after_ms);\n'
             '            break;\n'
             '          }')],
  'test': 'inherited-read',
  'rows': '\\(d8\\) inherited prefix retry barriers'},
 {'check': 'ts-v-protocol',
  'case': 'd8 (pending host work)',
  'named': "one that advances P's progress ... past pending A0 fails d8",
  'edits': [('session.ts',
             '      if ("refused" in verified) {\n'
             '        const end = await this.deadLetter(accepted, verified.refused);\n'
             '        if (end !== "stored" && end !== "excluded") {\n'
             '          return end === "recover" ? "recover" : "done";\n'
             '        }\n'
             '      } else if ((await this.show(accepted, verified.origin)) === "wait") {\n'
             '        return "wait";\n'
             '      }',
             '      if ("refused" in verified) {\n'
             '        const end = await this.deadLetter(accepted, verified.refused);\n'
             '        if (end !== "stored" && end !== "excluded") {\n'
             '          return end === "recover" ? "recover" : "done";\n'
             '        }\n'
             '      } else {\n'
             '        const pendingSeq = accepted.frame.sequence;\n'
             '        const passed = this.predecessorProgress.get(predecessor);\n'
             '        if (passed === undefined || pendingSeq > passed) {\n'
             '          this.predecessorProgress.set(predecessor, pendingSeq);\n'
             '        }\n'
             '        if ((await this.show(accepted, verified.origin)) === "wait") return "wait";\n'
             '      }')],
  'test': 'inherited-read',
  'rows': '\\(d8\\) inherited prefix pending host work'},
 {'check': 'ts-v-protocol',
  'case': 'd1 to d8 (stored_at nanosecond)',
  'named': 'and one that rounds the stored time to a millisecond fails every case',
  'edits': [('session.ts',
             '      stored_at: formatNatsTimeStamp(stored_at_ns),',
             '      stored_at: formatNatsTimeStamp((stored_at_ns / 1_000_000n) * 1_000_000n),')],
  'test': 'session-protocol',
  'rows': '\\(d1\\)|\\(d2\\) a dead letter|\\(d3\\)'},
 {'check': 'ts-v-protocol',
  'case': 'd1, d2 and d5 (terminal dead-letter outcome)',
  'named': 'A control that writes handled for a terminal dead-letter answer fails d1, d2 and d5.',
  'edits': [('session.ts',
             '    if (end === "excluded") await this.passAccounted(accepted);',
             '    if (end === "excluded") await this.commitCopy(accepted, "handled");')],
  'test': 'session-protocol',
  'rows': '\\(d1\\)|\\(d2\\) a dead letter'},
 {'check': 'ts-v-protocol',
  'case': 'd5 (terminal dead-letter outcome)',
  'named': 'A control that writes handled for a terminal dead-letter answer fails d1, d2 and d5.',
  'edits': [('session.ts',
             '      if ("refused" in verified) {\n'
             '        const end = await this.deadLetter(accepted, verified.refused);\n'
             '        if (end !== "stored" && end !== "excluded") {\n'
             '          return end === "recover" ? "recover" : "done";\n'
             '        }\n'
             '      } else if ((await this.show(accepted, verified.origin)) === "wait") {\n'
             '        return "wait";\n'
             '      }',
             '      if ("refused" in verified) {\n'
             '        const end = await this.deadLetter(accepted, verified.refused);\n'
             '        if (end === "excluded") await this.commitCopy(accepted, "handled");\n'
             '        if (end !== "stored" && end !== "excluded") {\n'
             '          return end === "recover" ? "recover" : "done";\n'
             '        }\n'
             '      } else if ((await this.show(accepted, verified.origin)) === "wait") {\n'
             '        return "wait";\n'
             '      }')],
  'test': 'inherited-read',
  'rows': '\\(d5\\)'},
 {'check': 'ts-v-protocol',
  'case': 'agent-input cases',
  'named': 'Mutants that classify by a body field or a publisher header ... each fail.',
  'edits': [('origin.ts',
             'export function copyOrigin(accepted: AcceptedCopy): CopyOrigin {\n'
             '  const { session, frame } = accepted;\n'
             '  return readNativeOrigin({\n'
             '    session,\n'
             '    mailboxSubject: frame.subject,\n'
             '    originSubject: frame.item.copy.origin_subject,\n'
             '    originProject: frame.item.copy.origin_project,\n'
             '  });\n'
             '}',
             'export function copyOrigin(accepted: AcceptedCopy): CopyOrigin {\n'
             '  const { session, frame, payload } = accepted;\n'
             '  let originSubject = frame.item.copy.origin_subject;\n'
             '  try {\n'
             '    const parsed = JSON.parse(new TextDecoder().decode(payload)) as { payload?: string };\n'
             '    const inner = parsed.payload ? (JSON.parse(parsed.payload) as { origin_subject?: string }) : {};\n'
             '    if (typeof inner.origin_subject === "string") originSubject = inner.origin_subject;\n'
             '  } catch {\n'
             '    // keep frame header\n'
             '  }\n'
             '  return readNativeOrigin({\n'
             '    session,\n'
             '    mailboxSubject: frame.subject,\n'
             '    originSubject,\n'
             '    originProject: frame.item.copy.origin_project,\n'
             '  });\n'
             '}')],
  'test': 'session-protocol',
  'rows': 'agent-input family copies:'},
 {'check': 'ts-v-protocol',
  'case': 'agent-input cases',
  'named': 'Mutants that ... accept a role-mailbox or other-session family copy ... each fail.',
  'edits': [('origin.ts',
             '  return readNativeOrigin({\n'
             '    session,\n'
             '    mailboxSubject: frame.subject,\n'
             '    originSubject: frame.item.copy.origin_subject,\n'
             '    originProject: frame.item.copy.origin_project,\n'
             '  });',
             '  const result = readNativeOrigin({\n'
             '    session,\n'
             '    mailboxSubject: frame.subject,\n'
             '    originSubject: frame.item.copy.origin_subject,\n'
             '    originProject: frame.item.copy.origin_project,\n'
             '  });\n'
             '  if (\n'
             '    "refused" in result &&\n'
             '    (result.refused.case === "role_mailbox" || result.refused.case === "other_session")\n'
             '  ) {\n'
             '    return {\n'
             '      origin: {\n'
             '        subject: frame.item.copy.origin_subject,\n'
             '        project: frame.item.copy.origin_project,\n'
             '      },\n'
             '    };\n'
             '  }\n'
             '  return result;')],
  'test': 'session-protocol',
  'rows': "agent-input family copies:|an agent-input family copy in a held role's mailbox"},
 {'check': 'ts-v-protocol',
  'case': 'agent-input cases',
  'named': '... or give a malformed family copy to the host as ordinary input each fail.',
  'edits': [('origin.ts',
             '  return readNativeOrigin({\n'
             '    session,\n'
             '    mailboxSubject: frame.subject,\n'
             '    originSubject: frame.item.copy.origin_subject,\n'
             '    originProject: frame.item.copy.origin_project,\n'
             '  });',
             '  const result = readNativeOrigin({\n'
             '    session,\n'
             '    mailboxSubject: frame.subject,\n'
             '    originSubject: frame.item.copy.origin_subject,\n'
             '    originProject: frame.item.copy.origin_project,\n'
             '  });\n'
             '  if ("refused" in result && result.refused.case === "malformed") {\n'
             '    return {\n'
             '      origin: {\n'
             '        subject: frame.item.copy.origin_subject,\n'
             '        project: frame.item.copy.origin_project,\n'
             '      },\n'
             '    };\n'
             '  }\n'
             '  return result;')],
  'test': 'session-protocol',
  'rows': 'agent-input family copies:'},
 {'check': 'ts-v-protocol',
  'case': 'foreign session mailbox frame',
  'named': "The frame from another session's mailbox is dropped and counted, reaches no host, is not dead-lettered and moves no position; "
           'a mutant that accepts it fails.',
  'edits': [('frame-acceptance.ts',
             '    if (parseSessionMailboxSubject(mailbox)?.sid === this.session || this.heldRole(mailbox)) {\n      return true;\n    }',
             '    if (parseSessionMailboxSubject(mailbox) !== undefined || this.heldRole(mailbox)) {\n      return true;\n    }')],
  'test': 'session-protocol',
  'rows': "an otherwise valid frame from another session's mailbox"},
 {'check': 'ts-v-protocol',
  'case': "held role's family copy refusal receipt",
  'named': "a mutant that sends it to catch-up's dead-letter intake ... fails.",
  'edits': [('session.ts',
             '    if ("refused" in verified) {\n      receipts.enqueue(hold, sequence, verified.refused);\n      return "done";\n    }',
             '    if ("refused" in verified) {\n      await this.deadLetter(accepted, verified.refused);\n      return "done";\n    }')],
  'test': 'session-protocol',
  'rows': "an agent-input family copy in a held role's mailbox"},
 {'check': 'ts-v-protocol',
  'case': "held role's family copy refusal receipt",
  'named': 'a mutant that sends it ... as a handled receipt, fails.',
  'edits': [('session.ts',
             '    if ("refused" in verified) {\n      receipts.enqueue(hold, sequence, verified.refused);\n      return "done";\n    }',
             '    if ("refused" in verified) {\n      receipts.enqueue(hold, sequence);\n      return "done";\n    }')],
  'test': 'session-protocol',
  'rows': "an agent-input family copy in a held role's mailbox"},
 {'check': 'ts-v-protocol',
  'case': 'predecessor mail',
  'named': "A mutant that accepts P's mailbox on a live frame ... each fail.",
  'edits': [('frame-acceptance.ts',
             '    if (parseSessionMailboxSubject(mailbox)?.sid === this.session || this.heldRole(mailbox)) {\n      return true;\n    }',
             '    if (\n'
             '      parseSessionMailboxSubject(mailbox)?.sid === this.session ||\n'
             '      (frame.kind === "republished" && parseSessionMailboxSubject(mailbox) !== undefined) ||\n'
             '      this.heldRole(mailbox)\n'
             '    ) {\n'
             '      return true;\n'
             '    }')],
  'test': 'inherited-read',
  'rows': "after the context's activation a tail check that offers predecessor mail"},
 {'check': 'ts-v-protocol',
  'case': 'predecessor mail',
  'named': 'one that never reports its progress ... each fail.',
  'edits': [('session.ts',
             '  private progressReport(): ProgressReport {\n'
             '    return [...this.predecessorProgress].map(([session, last_seq]) => ({ session, last_seq }));\n'
             '  }',
             '  private progressReport(): ProgressReport {\n    return [];\n  }')],
  'test': 'inherited-read',
  'rows': "after the context's activation a tail check that offers predecessor mail"},
 {'check': 'ts-v-protocol',
  'case': 'predecessor mail',
  'named': 'one that writes the progress key itself ... each fail.',
  'edits': [('session.ts',
             '  type ProgressReport,\n  parseSessionMailboxSubject,',
             '  type ProgressReport,\n  parseSessionMailboxSubject,\n  predecessorProgressKeySubject,'),
            ('session.ts',
             '    const passed = this.predecessorProgress.get(predecessor);\n'
             '    if (passed === undefined || frame.sequence > passed) {\n'
             '      this.predecessorProgress.set(predecessor, frame.sequence);\n'
             '    }',
             '    const passed = this.predecessorProgress.get(predecessor);\n'
             '    if (passed === undefined || frame.sequence > passed) {\n'
             '      this.predecessorProgress.set(predecessor, frame.sequence);\n'
             '      this.connection?.publish(\n'
             '        predecessorProgressKeySubject(this.session, this.context, predecessor),\n'
             '        "{}"\n'
             '      );\n'
             '    }')],
  'test': 'inherited-read',
  'rows': "after the context's activation a tail check that offers predecessor mail"},
 {'check': 'ts-v-protocol',
  'case': 'predecessor mail',
  'named': 'one that stops inherited reads at activation ... each fail.',
  'edits': [('session.ts',
             '      !this.registered ||\n      client === undefined ||\n      acceptance?.heldIdentity() === undefined ||',
             '      !this.registered ||\n'
             '      client === undefined ||\n'
             '      acceptance?.heldIdentity() === undefined ||\n'
             '      acceptance.activated() ||')],
  'test': 'inherited-read',
  'rows': "after the context's activation a tail check that offers predecessor mail"},
 {'check': 'ts-v-protocol',
  'case': 'predecessor mail',
  'named': "one that drops the answer's continuation ... each fail.",
  'edits': [('session.ts',
             '    const next = cause === "complete" ? (attempt.answer?.next ?? null) : attempt.from;',
             '    const next = cause === "complete" ? null : attempt.from;')],
  'test': 'inherited-read',
  'rows': "before the context's activation an inherited read whose answer ends its page"},
 {'check': 'ts-v-protocol',
  'case': 'predecessor mail',
  'named': 'and one that keeps predecessor progress in read_seq each fail.',
  'edits': [('session.ts',
             '    const passed = this.predecessorProgress.get(predecessor);\n'
             '    if (passed === undefined || frame.sequence > passed) {\n'
             '      this.predecessorProgress.set(predecessor, frame.sequence);\n'
             '    }',
             '    const passed = this.predecessorProgress.get(predecessor);\n'
             '    if (passed === undefined || frame.sequence > passed) {\n'
             '      this.predecessorProgress.set(predecessor, frame.sequence);\n'
             '    }\n'
             '    await (this.keeper as PositionKeeper).commit({\n'
             '      type: "accounted_item",\n'
             '      mailboxStreamId: frame.mailbox_stream_id,\n'
             '      seq: Number(frame.sequence),\n'
             '      activated: false,\n'
             '    });')],
  'test': 'inherited-read',
  'rows': "after the context's activation a tail check that offers predecessor mail"},
 {'check': 'ts-v-protocol',
  'case': 'predecessor family copy refusal',
  'named': 'A library that reports progress past the copy before the acknowledgement loses the record and fails',
  'edits': [('session.ts',
             '      if ("refused" in verified) {\n'
             '        const end = await this.deadLetter(accepted, verified.refused);\n'
             '        if (end !== "stored" && end !== "excluded") {\n'
             '          return end === "recover" ? "recover" : "done";\n'
             '        }\n'
             '      } else if ((await this.show(accepted, verified.origin)) === "wait") {\n'
             '        return "wait";\n'
             '      }',
             '      if ("refused" in verified) {\n'
             '        this.predecessorProgress.set(predecessor, accepted.frame.sequence);\n'
             '        const end = await this.deadLetter(accepted, verified.refused);\n'
             '        if (end !== "stored" && end !== "excluded") {\n'
             '          return end === "recover" ? "recover" : "done";\n'
             '        }\n'
             '      } else if ((await this.show(accepted, verified.origin)) === "wait") {\n'
             '        return "wait";\n'
             '      }')],
  'test': 'inherited-read',
  'rows': 'a refused inherited copy is dead-lettered and the progress reported passes it only after the intake acknowledged it'},
 {'check': 'ts-v-protocol',
  'case': 'format cases',
  'named': 'A mutant that dead-letters the format-2 copy ... each fail.',
  'edits': [('session.ts',
             '  if ("newerFormat" in read) return read;',
             '  if ("newerFormat" in read) return { refused: { reason: "envelope_refused", detail: "newer format" } };')],
  'test': 'session-protocol',
  'rows': 'format cases: a copy with no format field'},
 {'check': 'ts-v-protocol',
  'case': 'format cases',
  'named': 'one that advances past it ... each fail.',
  'edits': [('session.ts',
             '    if ("newerFormat" in read) {\n      return { alone: async () => this.parkBehind(accepted, read.newerFormat) };\n    }',
             '    if ("newerFormat" in read) {\n'
             '      return {\n'
             '        alone: async () => {\n'
             '          this.parkBehind(accepted, read.newerFormat);\n'
             '          await this.passAccounted(accepted);\n'
             '          return "done";\n'
             '        },\n'
             '      };\n'
             '    }')],
  'test': 'session-protocol',
  'rows': 'format cases: a copy with no format field'},
 {'check': 'ts-v-protocol',
  'case': 'format cases',
  'named': 'and one that waits without telling the host each fail.',
  'edits': [('session.ts',
             '    this.host.waitsForNewerReader({\n'
             '      session,\n'
             '      publicationDigest: frame.item.copy.publication_digest,\n'
             '      format,\n'
             '      mailbox: {\n'
             '        subject: frame.subject,\n'
             '        sequence: frame.sequence,\n'
             '        mailboxStreamId: frame.mailbox_stream_id,\n'
             '      },\n'
             '      replay,\n'
             '    });',
             '')],
  'test': 'session-protocol',
  'rows': 'format cases: a copy with no format field'},
 {'check': 'ts-v-protocol',
  'case': 'catch-up attempt cases',
  'named': 'A mutant that counts an answer lost before R ... each fail.',
  'edits': [('inbox.ts',
             '    const cancel = this.clock.setTimer(waitMs, () => {\n'
             '      if (this.pending.delete(token)) resolve({ type: "lost" });\n'
             '    });',
             '    const cancel = this.clock.setTimer(Math.max(1, waitMs - 1), () => {\n'
             '      if (this.pending.delete(token)) resolve({ type: "lost" });\n'
             '    });')],
  'test': 'session-clocks',
  'rows': 'a catch-up answer counts as lost only once R has passed'},
 {'check': 'ts-v-protocol',
  'case': 'catch-up attempt cases',
  'named': 'one that retries under the same request id ... each fail.',
  'edits': [('session.ts',
             '    const position = (this.keeper as PositionKeeper).current();\n'
             '    const requestId = client.newRequestId();\n'
             '    const merged = !acceptance.activated();',
             '    const position = (this.keeper as PositionKeeper).current();\n'
             '    const requestId = (this.lastCatchupId ??= client.newRequestId());\n'
             '    const merged = !acceptance.activated();'),
            ('session.ts',
             '  private attempt: Attempt | undefined;',
             '  private attempt: Attempt | undefined;\n  private lastCatchupId: RandomId128 | undefined;')],
  'test': 'session-clocks',
  'rows': 'a catch-up answer counts as lost only once R has passed'},
 {'check': 'ts-v-protocol',
  'case': 'catch-up attempt cases',
  'named': "and one that accepts the ended attempt's late answer each fail.",
  'edits': [('catchup-client.ts', '      if (answer.request_id !== requestId) return { drop: "wrong_request_id" };', '')],
  'test': 'session-clocks',
  'rows': "an answer naming an ended attempt's request id changes nothing"},
 {'check': 'ts-v-protocol',
  'case': 'refusal-word cases',
  'named': 'A library that takes either word as a final error never applies the follow',
  'edits': [('session.ts', '          if (refusal.refused === "retired" || refusal.refused === "unknown") {', '          if (false) {')],
  'test': 'session-changes',
  'rows': 'a follow refused retired takes the tail check first|a follow refused unknown takes the tail check first'},
 {'check': 'ts-v-protocol',
  'case': 'refusal-word cases',
  'named': 'one that reports a gap on a registered recheck reports two',
  'edits': [('session.ts',
             '  private async recheck(): Promise<boolean> {\n'
             '    const reply = await this.tailDecides(() => this.sendTail());\n'
             '    if (reply !== undefined && "result" in reply) this.takeTailRegistration(reply.result);\n'
             '    await this.recovery;\n'
             '    return reply !== undefined && "result" in reply;\n'
             '  }',
             '  private async recheck(): Promise<boolean> {\n'
             '    const reply = await this.tailDecides(() => this.sendTail());\n'
             '    if (reply !== undefined && "result" in reply) {\n'
             '      await this.host.reportGap({\n'
             '        session: this.session,\n'
             '        mailbox: "context",\n'
             '        kind: "context_unknown",\n'
             '        ctx: this.context,\n'
             '        recordKey: `spurious ${this.context}`,\n'
             '        reload: [],\n'
             '      });\n'
             '      this.takeTailRegistration(reply.result);\n'
             '    }\n'
             '    await this.recovery;\n'
             '    return reply !== undefined && "result" in reply;\n'
             '  }')],
  'test': 'session-changes',
  'rows': 'a follow refused retired while another instance of the session registers the context again'},
 {'check': 'ts-v-protocol',
  'case': 'refusal-word cases',
  'named': 'one that registers again without the tail check reports no context_retired position',
  'edits': [('session.ts',
             '  private async recheck(): Promise<boolean> {\n'
             '    const reply = await this.tailDecides(() => this.sendTail());\n'
             '    if (reply !== undefined && "result" in reply) this.takeTailRegistration(reply.result);\n'
             '    await this.recovery;\n'
             '    return reply !== undefined && "result" in reply;\n'
             '  }',
             '  private async recheck(): Promise<boolean> {\n    this.recover();\n    await this.recovery;\n    return false;\n  }')],
  'test': 'session-changes',
  'rows': 'a follow refused retired takes the tail check first'},
 {'check': 'ts-v-protocol',
  'case': 'dead-letter code cases (known non-final codes)',
  'named': 'Controls that pass a copy on a known non-final code ... fail.',
  'edits': [('session.ts',
             '          const hold = DEAD_LETTER_HOLDS.find((held) => held === code);\n'
             '          if (hold === undefined) throw new RefusedRequest("deadletter", code);\n'
             '          this.deadLetterHolds[hold] += 1;',
             '          const hold = DEAD_LETTER_HOLDS.find((held) => held === code);\n'
             '          if (hold === undefined) throw new RefusedRequest("deadletter", code);\n'
             '          this.deadLetterHolds[hold] += 1;\n'
             '          return "excluded";')],
  'test': 'session-protocol',
  'rows': 'which ends nothing and names no retry'},
 {'check': 'ts-v-protocol',
  'case': 'dead-letter code cases (unlisted/malformed)',
  'named': 'Controls that pass a copy ... on the malformed answer ... fail.',
  'edits': [('catchup-client.ts',
             '      try {\n'
             '        answer = decodeCatchup(answerType, wireText(message.data));\n'
             '      } catch {\n'
             '        return { drop: "undecodable_answer" };\n'
             '      }',
             '      try {\n'
             '        answer = decodeCatchup(answerType, wireText(message.data));\n'
             '      } catch {\n'
             '        if (verb === "deadletter") {\n'
             '          return { value: { refusal: { code: "bad_request" } as CatchupRefusal } };\n'
             '        }\n'
             '        return { drop: "undecodable_answer" };\n'
             '      }')],
  'test': 'session-protocol',
  'rows': '\\(e, unlisted\\)'},
 {'check': 'ts-v-protocol',
  'case': 'dead-letter code cases (closed decoder)',
  'named': "Controls that ... open the decoder's closed list ... fail.",
  'edits': [('catchup-client.ts',
             '      try {\n'
             '        answer = decodeCatchup(answerType, wireText(message.data));\n'
             '      } catch {\n'
             '        return { drop: "undecodable_answer" };\n'
             '      }',
             '      try {\n'
             '        answer = decodeCatchup(answerType, wireText(message.data));\n'
             '      } catch {\n'
             '        if (verb === "deadletter") {\n'
             '          answer = JSON.parse(wireText(message.data)) as typeof answer;\n'
             '        } else {\n'
             '          return { drop: "undecodable_answer" };\n'
             '        }\n'
             '      }')],
  'test': 'session-protocol',
  'rows': '\\(e, unlisted\\)'},
 {'check': 'ts-v-protocol',
  'case': 'dead-letter code cases (log once per copy)',
  'named': 'Controls that ... log each retry as a new unexpected copy fail.',
  'edits': [('session.ts', '          if (!this.loggedHolds.has(key)) {\n            this.loggedHolds.add(key);', '          if (true) {')],
  'test': 'session-protocol',
  'rows': 'which ends nothing and names no retry'},
 {'check': 'ts-v-protocol',
  'case': 'dead-letter code cases (change-of-access during hold)',
  'named': 'A change-of-access run during either hold follows the approved change-of-access rule',
  'edits': [('session.ts',
             '    await Promise.race([written, limit, this.halted.promise]);',
             '    await Promise.race([written, this.halted.promise]);')],
  'test': 'merged-view-scope',
  'rows': "a change of scope while catch-up answers the old context's dead letter"},
 {'check': 'ts-v-protocol',
  'case': 'report-before-replacement',
  'named': 'Controls that register before success ... each fail.',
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
 {'check': 'ts-v-protocol',
  'case': 'report-before-replacement',
  'named': 'Controls that ... take wait or an error for success ... each fail.',
  'edits': [('session.ts',
             '      if (answer === "applied" || answer === "already-applied") break;',
             '      if (answer === "applied" || answer === "already-applied" || answer === "wait") break;')],
  'test': 'report-before-replacement',
  'rows': '\\(1, a\\)'},
 {'check': 'ts-v-protocol',
  'case': 'report-before-replacement',
  'named': 'Controls that ... take ... an error for success ... each fail.',
  'edits': [('session.ts',
             '      if (answer === "applied" || answer === "already-applied") break;',
             '      if (answer === "applied" || answer === "already-applied" || answer === undefined) break;')],
  'test': 'report-before-replacement',
  'rows': '\\(1, a\\)'},
 {'check': 'ts-v-protocol',
  'case': 'report-before-replacement',
  'named': 'Controls that ... reuse the old change id ... each fail.',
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
  'rows': '\\(1, a\\)'},
 {'check': 'ts-v-protocol',
  'case': 'report-before-replacement',
  'named': 'Controls that ... omit ctx or the record key ... each fail.',
  'edits': [('session.ts',
             '      ctx: this.context,\n      recordKey: contextGapRecordKey(this.context, gapChallengeRecordKey(binding)),',
             '      ctx: "",\n      recordKey: "", ')],
  'test': 'report-before-replacement',
  'rows': '\\(1, a\\)'},
 {'check': 'ts-v-protocol',
  'case': 'report-before-replacement',
  'named': 'Controls that ... suppress a changed-binding report ... each fail.',
  'edits': [('session.ts',
             '    const report = this.challengeReport(binding, topics);\n    if (this.wasRegistered) this.unsavedChallenge = report;',
             '    if (this.reportedAnyChallenge) return "settled";\n'
             '    this.reportedAnyChallenge = true;\n'
             '    const report = this.challengeReport(binding, topics);\n'
             '    if (this.wasRegistered) this.unsavedChallenge = report;'),
            ('session.ts',
             '  private ownCreationRecord = false;',
             '  private ownCreationRecord = false;\n  private reportedAnyChallenge = false;')],
  'test': 'report-before-replacement',
  'rows': '\\(4, 6, 11\\)'},
 {'check': 'ts-v-protocol',
  'case': 'report-before-replacement',
  'named': "Controls that ... acknowledge a missing head without the host's qualifying new answer ... each fail.",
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
  'rows': '\\(9\\) a new context of a session whose minting'},
 {'check': 'ts-v-protocol',
  'case': 'report-before-replacement',
  'named': 'Controls that ... treat a failed contextIsNew call as new each fail.',
  'edits': [('session.ts',
             '        if (answer === "new") return "new";\n        if (answer === "known") break;',
             '        if (answer === "new" || answer === undefined) return "new";\n        if (answer === "known") break;')],
  'test': 'report-before-replacement',
  'rows': '\\(b\\) a contextIsNew call that throws'},
 {'check': 'ts-v-after-crash',
  'case': 'case 1',
  'named': 'one that passes the message by its own clock',
  'edits': [('session.ts',
             '    const answer = await this.callHost(() => this.host.handle(copy));\n'
             '    if (HANDLE_OUTCOMES.includes(answer)) return answer;\n'
             '    throw new TypeError(`the host answered a copy ${String(answer)}`);',
             '    const answer = await this.callHost(() => this.host.handle(copy));\n'
             '    const age = BigInt(this.clock.now()) * 1_000_000n - frame.stored_at_ns;\n'
             '    if (answer === "wait" && age >= 72n * 3600n * 1_000_000_000n) return "applied";\n'
             '    if (HANDLE_OUTCOMES.includes(answer)) return answer;\n'
             '    throw new TypeError(`the host answered a copy ${String(answer)}`);')],
  'test': 'handler-order',
  'rows': '\\(after a crash 1\\)'},
 {'check': 'ts-v-after-crash',
  'case': 'case 1, another answer',
  'named': 'one that takes any answer as an end',
  'edits': [('session.ts',
             '    const answer = await this.callHost(() => this.host.handle(copy));\n'
             '    if (HANDLE_OUTCOMES.includes(answer)) return answer;\n'
             '    throw new TypeError(`the host answered a copy ${String(answer)}`);',
             '    const answer = await this.callHost(() => this.host.handle(copy));\n'
             '    return HANDLE_OUTCOMES.includes(answer) ? answer : "applied";')],
  'test': 'handler-order',
  'rows': '\\(after a crash 1, another answer\\)'},
 {'check': 'ts-v-after-crash',
  'case': 'case 2',
  'named': "One that sends the old message's receipt under the new pair, which the stand-in takes",
  'edits': [('receipts.ts',
             '    if (queue !== undefined && samePair(queue.hold.pair, hold.pair)) return;\n'
             '    if (queue !== undefined) this.end(queue);\n'
             '    this.queues.set(mailbox, {\n'
             '      hold,\n'
             '      receipts: [],\n'
             '      step: "idle",\n'
             '      turn: 0,\n'
             '      cancel: undefined,\n'
             '      ended: false,\n'
             '    });',
             '    if (queue !== undefined && samePair(queue.hold.pair, hold.pair)) return;\n'
             '    const kept = queue === undefined ? [] : [...queue.receipts];\n'
             '    if (queue !== undefined) this.end(queue);\n'
             '    const next: Queue = {\n'
             '      hold,\n'
             '      receipts: kept,\n'
             '      step: "idle",\n'
             '      turn: 0,\n'
             '      cancel: undefined,\n'
             '      ended: false,\n'
             '    };\n'
             '    this.queues.set(mailbox, next);\n'
             '    if (kept.length > 0) this.send(next);'),
            ('receipts.ts',
             '    if (queue === undefined || queue.ended || !samePair(queue.hold.pair, hold.pair)) {\n'
             '      this.counts.ended += 1;\n'
             '      return;\n'
             '    }',
             '    if (queue === undefined || queue.ended) {\n      this.counts.ended += 1;\n      return;\n    }')],
  'test': 'roles-retention',
  'rows': '\\(5, new claim\\)'},
 {'check': 'ts-v-protocol',
  'case': 'final-answer restart case (bad_request)',
  'named': 'A control that writes that position only with the next item receives the copy again after restart and fails.',
  'edits': [('session.ts', '    if (end === "excluded") await this.passAccounted(accepted);', '    if (end === "excluded") return;')],
  'test': 'session-protocol',
  'rows': '\\(d2, restart\\)'},
 {'check': 'ts-v-handle-order',
  'case': 'case (a) and (b)',
  'named': 'a library that starts calls out of stored order fails (a) and (b)',
  'edits': [('session.ts',
             '    const answer = await this.callHost(() => this.host.handle(copy));',
             '    if (this.started.length === 0) await new Promise((resolve) => setTimeout(resolve, 25));\n'
             '    const answer = await this.callHost(() => this.host.handle(copy));')],
  'test': 'handler-order',
  'rows': '\\(a\\)|\\(b\\)'},
 {'check': 'ts-v-handle-order',
  'case': 'case (b)',
  'named': 'one that writes a position record past an unanswered copy fails (b)',
  'edits': [('session.ts',
             '    started.answered.then(\n'
             '      (answered) => {\n'
             '        started.settled = true;\n'
             '        started.stops = typeof answered !== "function";\n'
             '      },',
             '    started.answered.then(\n'
             '      (answered) => {\n'
             '        started.settled = true;\n'
             '        started.stops = typeof answered !== "function";\n'
             '        if (typeof answered === "function") void answered();\n'
             '      },')],
  'test': 'handler-order',
  'rows': '\\(b\\)'},
 {'check': 'ts-v-handle-order',
  'case': 'case (a)',
  'named': 'one that moves the position past copy 2 before its dead letter ... fails (a)',
  'edits': [('session.ts',
             '      return {\n'
             '        call: true,\n'
             '        start: () =>\n'
             '          this.deadLetter(accepted, read.refused).then((end) =>\n'
             '            end === "recover" ? "recover" : () => this.passEnded(accepted, end)\n'
             '          ),\n'
             '      };',
             '      return {\n'
             '        call: true,\n'
             '        start: async () => {\n'
             '          void this.deadLetter(accepted, read.refused);\n'
             '          return () => this.commitCopy(accepted, "refused");\n'
             '        },\n'
             '      };')],
  'test': 'handler-order',
  'rows': '\\(a\\)'},
 {'check': 'ts-v-handle-order',
  'case': 'case (a)',
  'named': 'or hands copy 2 to the host, fails (a)',
  'edits': [('session.ts',
             '  if (!("envelope" in read)) return { refused: envelopeRefusal(read.error) };',
             '  if (!("envelope" in read)) return verified;')],
  'test': 'handler-order',
  'rows': '\\(a\\)'},
 {'check': 'ts-v-handle-order',
  'case': 'case (b)',
  'named': "one that hands one copy at a time, so call 2 waits for copy 1's answer",
  'edits': [('session.ts', 'const HANDLE_CALLS_IN_FLIGHT = 16;', 'const HANDLE_CALLS_IN_FLIGHT = 1;')],
  'test': 'handler-order',
  'rows': '\\(b\\)'},
 {'check': 'ts-v-handle-order',
  'case': 'case (b)',
  'named': 'one with more than 16 calls in flight',
  'edits': [('session.ts', 'const HANDLE_CALLS_IN_FLIGHT = 16;', 'const HANDLE_CALLS_IN_FLIGHT = 17;')],
  'test': 'handler-order',
  'rows': '\\(b\\)'},
 {'check': 'ts-v-handle-order',
  'case': 'case (b)',
  'named': 'one that starts call 17 before copy 1 is answered',
  'edits': [('session.ts',
             '        const callsOut = this.started.filter((started) => started.call).length;',
             '        const callsOut = this.started.filter((started) => started.call && !started.settled).length;')],
  'test': 'handler-order',
  'rows': '\\(b\\)'},
 {'check': 'ts-v-handle-order',
  'case': 'case (b)',
  'named': 'and one that never starts call 17 each fail (b)',
  'edits': [('session.ts',
             '        if (\n'
             '          work !== undefined &&\n'
             '          step !== undefined &&\n'
             '          "start" in step &&\n'
             '          (!step.call || callsOut < HANDLE_CALLS_IN_FLIGHT)\n'
             '        ) {\n'
             '          this.begin(work, step);\n'
             '          continue;\n'
             '        }',
             '        if (work !== undefined && step !== undefined && "start" in step) {\n'
             '          if (!step.call || callsOut < HANDLE_CALLS_IN_FLIGHT) this.begin(work, step);\n'
             '          else this.dequeue(work);\n'
             '          continue;\n'
             '        }')],
  'test': 'handler-order',
  'rows': '\\(b\\)'},
 {'check': 'ts-v-handle-order',
  'case': 'case (c)',
  'named': 'one that starts copy k+3 after the wait',
  'edits': [('session.ts',
             '        const mayStart =\n'
             '          this.registered &&\n'
             '          this.handing &&\n'
             '          !this.hostWaiting &&\n'
             '          !this.started.some((started) => started.stops);\n'
             '        const work = mayStart\n'
             '          ? this.queue.find(\n'
             '              (item) =>\n'
             '                !this.parked.has(this.orderOf(item)) &&\n'
             '                !(this.mailHeld && this.orderOf(item) === this.ownMailbox) &&\n'
             '                !this.started.some((started) => started.work === item)\n'
             '            )\n'
             '          : undefined;',
             '        const mayStart =\n'
             '          this.registered && this.handing && !this.started.some((started) => started.stops);\n'
             '        const work = mayStart\n'
             '          ? this.queue.find(\n'
             '              (item) =>\n'
             '                !(this.hostWaiting && this.steps.has(item)) &&\n'
             '                !this.parked.has(this.orderOf(item)) &&\n'
             '                !(this.mailHeld && this.orderOf(item) === this.ownMailbox) &&\n'
             '                !this.started.some((started) => started.work === item)\n'
             '            )\n'
             '          : undefined;')],
  'test': 'handler-order',
  'rows': '\\(c\\)'},
 {'check': 'ts-v-handle-order',
  'case': 'case (c)',
  'named': 'restarts from k+1 instead of k',
  'edits': [('session.ts',
             '  private async waitOut(): Promise<void> {\n'
             '    await Promise.allSettled(this.started.map((started) => started.answered));\n'
             '    this.started = [];\n'
             '    this.holdForHost();\n'
             '  }',
             '  private async waitOut(): Promise<void> {\n'
             '    await Promise.allSettled(this.started.map((started) => started.answered));\n'
             '    if (this.started[0] !== undefined) this.dequeue(this.started[0].work);\n'
             '    this.started = [];\n'
             '    this.holdForHost();\n'
             '  }')],
  'test': 'handler-order',
  'rows': '\\(c\\)'},
 {'check': 'ts-v-handle-order',
  'case': 'case (c)',
  'named': 'or calls k again before its retry period, fails (c).',
  'edits': [('session.ts',
             '  private holdForHost(): void {\n'
             '    this.hostWaiting = true;\n'
             '    this.after(this.periods.hostRetryMs, () => {\n'
             '      this.hostWaiting = false;\n'
             '      this.drain();\n'
             '    });\n'
             '  }',
             '  private holdForHost(): void {\n'
             '    this.hostWaiting = true;\n'
             '    this.after(this.periods.hostRetryMs - 1, () => {\n'
             '      this.hostWaiting = false;\n'
             '      this.drain();\n'
             '    });\n'
             '  }')],
  'test': 'handler-order',
  'rows': '\\(c\\)'},
 {'check': 'ts-v-protocol',
  'case': 'closed-project (run 1: retry)',
  'named': 'closed-project run 1: one that passes X without asking again after the lost request',
  'edits': [('session.ts',
             '        case "no_responders":\n'
             '          await this.sleep(this.periods.unavailableRetryMs);\n'
             '          break;\n'
             '        case "lost":\n'
             '          break;\n'
             '        case "closed":\n'
             '          return "passed";',
             '        case "no_responders":\n'
             '          await this.sleep(this.periods.unavailableRetryMs);\n'
             '          break;\n'
             '        case "lost":\n'
             '          return "excluded";\n'
             '        case "closed":\n'
             '          return "passed";')],
  'test': 'closed-project',
  'rows': '\\(closed-project, retry\\)'},
 {'check': 'ts-v-protocol',
  'case': 'closed-project (run 2: restart)',
  'named': 'closed-project run 2: a library that asks for the dead letter again after the restart',
  'edits': [('session.ts',
             'const served = new Map<string, Session>();',
             'const served = new Map<string, Session>();\n'
             'const rememberedDeadLetters = new Map<string, { readonly accepted: AcceptedCopy; readonly refusal: RoleReceiptRequestRefusal '
             '}>();'),
            ('session.ts',
             '    const body = {\n'
             '      mailbox_seq: Number(sequence),\n'
             '      mailbox_stream_id,\n'
             '      stored_at: formatNatsTimeStamp(stored_at_ns),\n'
             '      ...refusal,\n'
             '    };',
             '    const rememberedKey = servedKey(this.session, this.context);\n'
             '    rememberedDeadLetters.set(rememberedKey, { accepted, refusal });\n'
             '    const body = {\n'
             '      mailbox_seq: Number(sequence),\n'
             '      mailbox_stream_id,\n'
             '      stored_at: formatNatsTimeStamp(stored_at_ns),\n'
             '      ...refusal,\n'
             '    };'),
            ('session.ts',
             '      this.firstRegistration.resolve();\n      this.wasRegistered = true;\n      this.registered = true;',
             '      this.firstRegistration.resolve();\n'
             '      this.wasRegistered = true;\n'
             '      this.registered = true;\n'
             '      const remembered = rememberedDeadLetters.get(servedKey(this.session, this.context));\n'
             '      if (remembered !== undefined) {\n'
             '        rememberedDeadLetters.delete(servedKey(this.session, this.context));\n'
             '        void this.deadLetter(remembered.accepted, remembered.refusal);\n'
             '      }')],
  'test': 'closed-project',
  'rows': '\\(closed-project, restart\\)'},
 {'check': 'ts-v-protocol',
  'case': 'closed-project (counts refused copy as handled)',
  'named': 'closed-project: a library that counts the copy as handled',
  'edits': [('session.ts',
             '      if ("refused" in verified) {\n'
             '        const end = await this.deadLetter(accepted, verified.refused);\n'
             '        if (end !== "stored" && end !== "excluded") {\n'
             '          return end === "recover" ? "recover" : "done";\n'
             '        }\n'
             '      } else if ((await this.show(accepted, verified.origin)) === "wait") {\n'
             '        return "wait";\n'
             '      }',
             '      if ("refused" in verified) {\n'
             '        await this.show(accepted, {\n'
             '          subject: accepted.frame.item.copy.origin_subject,\n'
             '          project: accepted.frame.item.copy.origin_project,\n'
             '        });\n'
             '        const end = await this.deadLetter(accepted, verified.refused);\n'
             '        if (end !== "stored" && end !== "excluded") {\n'
             '          return end === "recover" ? "recover" : "done";\n'
             '        }\n'
             '      } else if ((await this.show(accepted, verified.origin)) === "wait") {\n'
             '        return "wait";\n'
             '      }')],
  'test': 'closed-project',
  'rows': '\\(closed-project, (retry|restart)\\)'},
 {'check': 'ts-v-protocol',
  'case': 'dead-letter code cases (closed-project inherited read)',
  'named': 'a later closed-project inherited read keeps its exclusion',
  'edits': [('session.ts',
             '          const hold = DEAD_LETTER_HOLDS.find((held) => held === code);\n'
             '          if (hold === undefined) throw new RefusedRequest("deadletter", code);\n'
             '          this.deadLetterHolds[hold] += 1;',
             '          const hold = DEAD_LETTER_HOLDS.find((held) => held === code);\n'
             '          if (hold === undefined) throw new RefusedRequest("deadletter", code);\n'
             '          this.deadLetterHolds[hold] += 1;\n'
             '          return "excluded";')],
  'test': 'inherited-read',
  'rows': '\\(e, closed project\\)'}]
UNPLANTED, UNTESTED = [], []
