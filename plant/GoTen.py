"""Faults for the ten Go-client findings checked in the TypeScript library: findings 2, 3, 4, 5, 7, 8, 9 and 10."""
FAULTS = [
    # Finding 2: position keeper writes or re-reads after closed
    {"check": "ts-v-access-change", "case": "finding 2, position keeper", "named": "a start whose read or confirming write returned after the keeper closed still writes",
     "edits": [("positions.ts", "    while (!this.closed) {\n      const stored = await this.store.read();\n      if (this.closed) break;", "    for (;;) {\n      const stored = await this.store.read();"),
               ("positions.ts", "    throw new PositionUnconfirmed(new Error(\"the position keeper closed\"));\n", "")],
     "test": "position-rule", "rows": "starts no request once closed"},
    {"check": "ts-v-access-change", "case": "finding 2, position keeper", "named": "an unanswered write goes again, or a refused write reads again, after the keeper closed",
     "edits": [("positions.ts", "        const held = resend === undefined ? undefined : await this.readHolding(resend);\n        if (this.closed) return;", "        const held = resend === undefined ? undefined : await this.readHolding(resend);"),
               ("positions.ts", "        } catch (error) {\n          if (this.closed) return;", "        } catch (error) {")],
     "test": "position-rule", "rows": "starts no request once closed"},
    # Finding 2: scope return while first return's start is under way
    {"check": "ts-v-access-change", "case": "finding 2, returns twice", "named": "a return to an access starts beside an earlier return whose start is still under way",
     "edits": [("scope.ts", "    for (const earlier of earlierStarts) await earlier.startOver();\n", "")],
     "test": "access-change", "rows": "\\(4, returns twice\\)"},
    {"check": "ts-v-access-change", "case": "finding 2, returns twice", "named": "a return that starts an earlier one over loses the retirement that got no answer",
     "edits": [("scope.ts", "      earlierStarts.find((earlier) => earlier.retirement !== undefined)?.retirement ??\n", "")],
     "test": "access-change", "rows": "\\(4, returns twice, a retirement lost\\)"},
    {"check": "ts-v-access-change", "case": "finding 2, a replaced return", "named": "a return that waits to register again never ends once a second one replaced it",
     "edits": [("scope.ts", "      const ending = run.context[NATIVE_CONTEXT_ENDING]();\n      await (ending === undefined ? run.context.close() : ending.suspend());\n", "      await run.context.close();\n")],
     "test": "merged-view-scope", "rows": "answered unavailable, so that it waits to register again"},
    # Finding 3: late tail loss report during middle change
    {"check": "ts-v-access-change", "case": "finding 3, late tail loss", "named": "one that lets the last context hand over mail while an earlier context's late loss report is open",
     "edits": [("session.ts", "    while (this.openCalls.size > 0) await Promise.allSettled([...this.openCalls]);\n    const written = this.drainDone.then(() => this.keeper?.whenDurable());\n    await Promise.race([written, limit, this.halted.promise]);\n", "")],
     "test": "access-change", "rows": "\\(4, late tail loss\\)"},
    # Finding 5: earlier role receipt's two-heartbeat deadline on a return
    {"check": "ts-v-access-change", "case": "finding 5, refusal deadline on return", "named": "a return drops or restarts the earlier role receipt's two-heartbeat limit",
     "edits": [("session.ts", "    void limit.then(() => this.receipts?.close());", "")],
     "test": "roles-retention", "rows": "\\(access 4\\) the session changes to N"},
    # Finding 7: held mail across two mailboxes of one ended session
    {"check": "ts-v-access-change", "case": "finding 7, ended session mailboxes", "named": "held copies of one ended session compared within one mailbox alone",
     "edits": [("session.ts", "const ownAlone = predecessor === undefined && this.pastActivation;", "const ownAlone = predecessor !== undefined || this.pastActivation;")],
     "test": "access-change", "rows": "\\(7, ended session mailboxes\\)"},
    # Finding 8: newer role pair in new context ends old context's receipts
    {"check": "ts-v-role-retention", "case": "finding 8, newer pair in new context", "named": "a newer pair in the new context leaves the old context's receipts under way",
     "edits": [("receipts.ts", "if (queue.hold.role === role && olderPair(queue.hold.pair, pair)) this.end(queue);", "")],
     "test": "roles-retention", "rows": "\\(13, newer pair"},
    # Finding 9: held mail admitted by registration's topics, not later follows
    {"check": "ts-v-access-change", "case": "finding 9, later follow", "named": "held mail admitted by a follow committed after the registration",
     "edits": [("session.ts", "acceptedTopics: this.acceptedTopics,", "acceptedTopics: this.follows ?? [],")],
     "test": "access-change", "rows": "\\(7, later follow\\)"},
]
UNPLANTED, UNTESTED = [], []
