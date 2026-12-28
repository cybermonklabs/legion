package envoyload

import (
	"net/http"
	"slices"
	"testing"
	"time"
)

func faultRecordOf(m jobj, fault string) jobj { return first(m["faults"].(jobj)[fault]) }

func editAct(fault string, edit func(act *StoreFaultAct)) func(m jobj) {
	return func(m jobj) { editEvidence(faultRecordOf(m, fault), "fault_act", edit) }
}

func editCommitted(fault string, edit func(read *StoreFaultCommitted)) func(m jobj) {
	return func(m jobj) { editEvidence(faultRecordOf(m, fault), "committed_read", edit) }
}

func editMetrics(when string, edit func(reads []ListenerMetricsRead) []ListenerMetricsRead) func(m jobj) {
	return func(m jobj) {
		editEvidence(faultRecordOf(m, "count_at_send"), "metrics_"+when, func(reads *[]ListenerMetricsRead) { *reads = edit(*reads) })
	}
}

func editUnfollowed(edit func(message *StoredMessage)) func(m jobj) {
	return func(m jobj) {
		editEvidence(faultRecordOf(m, "drop_after_storage"), "stored_messages", func(stored *[]StoredMessage) {
			edit(&(*stored)[slices.IndexFunc(*stored, func(message StoredMessage) bool { return message.Subject == madeUnfollowed })])
		})
	}
}

func lostAnswerRows() []evidenceRow {
	const fault, clause = "lost_publish_answer", "events.drive-faults"
	return []evidenceRow{
		{"a record that ends after its fault was removed", clause, "it did not end when its fault was removed", func(m jobj) {
			record := faultRecordOf(m, fault)
			record["ended_at"] = madeJSON[time.Time](record["ended_at"]).Add(time.Second)
		}},
		{"a fault armed after its phase started", clause, "it had its phase started before its fault armed", func(m jobj) {
			faultRecordOf(m, fault)["boundaries"].(jobj)["armed_at"] = madeJSON[time.Time](phaseOf(m, 0)["started_at"]).Add(time.Second)
		}},
		{"a fault removed after the bound of its last reads", clause, "it had the bound of its last reads before its fault removed", func(m jobj) {
			record, removed := faultRecordOf(m, fault), madeJSON[time.Time](phaseOf(m, 0)["comparison_cut_at"]).Add(faultFinalizeBound+time.Second)
			record["ended_at"], record["boundaries"].(jobj)["removed_at"] = removed, removed
		}},
		{"evidence written after the fault was removed", clause, "it had its fault removed before its evidence ", func(m jobj) {
			record := faultRecordOf(m, fault)
			evidence := record["evidence"].([]any)
			evidence[len(evidence)-1].(jobj)["at"] = madeJSON[time.Time](record["ended_at"]).Add(time.Second)
		}},
		{"a piece of evidence that the fault's maker does not write", clause, "pieces of evidence, and its maker writes", func(m jobj) {
			record := faultRecordOf(m, fault)
			evidence := record["evidence"].([]any)
			record["evidence"] = append(evidence, evidence[len(evidence)-1])
		}},
		{"receipts that the phase's transcripts do not show", clause, "its evidence fault_receipts is not what its maker writes from the record's reads", func(m jobj) {
			editEvidence(faultRecordOf(m, fault), "fault_receipts", func(receipts *[]FaultReceipt) { (*receipts)[0].Frames++ })
		}},
		{"a sender's status that its calls do not give", clause, "its sender_status is not what its maker writes from the record's reads", func(m jobj) {
			faultRecordOf(m, fault)["sender_status"].(jobj)["value"] = "accepted"
		}},
		{"a publish forwarded before the act began", clause, "it had the publish forwarded before its act begun", editAct(fault, func(act *StoreFaultAct) {
			act.ListenerStatus.ForwardedAt = act.ActedAt.Add(-time.Second)
		})},
		{"a send by a session that made no such call", clause, "send 0 from " + madeSession(1) + " to notifications.team." + madeSession(0) + " is 0 of the calls that the phase's answers hold", editAct(fault, func(act *StoreFaultAct) {
			act.Sends[0].Session = madeSession(1)
		})},
		{"a send with a status that its call did not have", clause, "send 0 reads unknown 500 ", editAct(fault, func(act *StoreFaultAct) {
			act.Sends[0].Status = http.StatusInternalServerError
		})},
		{"a send to another topic than the target's", clause, "send 0 went to notifications.team.another, not to its target " + madeSession(0), editAct(fault, func(act *StoreFaultAct) {
			act.Sends[0].To = "notifications.team.another"
		})},
		{"a read of a message that the act did not store", clause, "it read 2 committed messages again, and it stored 1", editCommitted(fault, func(read *StoreFaultCommitted) {
			read.Messages = append(read.Messages, FaultCommittedRead{StreamSeq: 1})
		})},
		{"a listener's answer with no body", clause, "the listener's answer to its publish is not the one of a stored message", editAct(fault, func(act *StoreFaultAct) {
			act.ListenerStatus.AnswerBytes = 0
		})},
		{"messages under another marker than the fault's", clause, `its messages carry "made", and a fault begun at`, editAct(fault, func(act *StoreFaultAct) { act.Marker = "made" })},
	}
}

func pausedHolderRows() []evidenceRow {
	const fault, clause = "paused_former_holder", "events.drive-faults"
	return []evidenceRow{
		{"a former holder with no time of its disconnection", clause, "it does not say when it had the former holder disconnected", editAct(fault, func(act *StoreFaultAct) { act.DisconnectedAt = nil })},
		{"a message stored before the send whose text it carries", clause, "carries the text of send 0, and was not stored during it", editAct(fault, func(act *StoreFaultAct) {
			act.Stored[0].StoredAt = act.ActedAt.Add(-time.Second)
		})},
		{"an accepted send whose message only its copy shows", clause, "no message carries the text of send 0, which was accepted", func(m jobj) {
			editAct(fault, func(act *StoreFaultAct) { act.Stored = nil })(m)
			editCommitted(fault, func(read *StoreFaultCommitted) { read.Messages = nil })(m)
		}},
		{"a last sequence that earlier messages are past", clause, "the stream's last sequence 1 before its first send is not between", editAct(fault, func(act *StoreFaultAct) { act.Fence = 1 })},
		{"stored messages out of their order", clause, "is out of the order in which the stream stored them", func(m jobj) {
			editAct(fault, func(act *StoreFaultAct) { slices.Reverse(act.Stored) })(m)
			editCommitted(fault, func(read *StoreFaultCommitted) { slices.Reverse(read.Messages) })(m)
		}},
		{"a stored message by another sender than its phase shows", clause, "is not the one that its phase holds", editAct(fault, func(act *StoreFaultAct) { act.Stored[0].SenderSession = madeSession(1) })},
		{"a last read that found another message", clause, "its last read of message ", editCommitted(fault, func(read *StoreFaultCommitted) { read.Messages[0].EventID = "another" })},
		{"a role that no claim can name", clause, "its role: role legion-other-made works for project OTHER, and a claim of it cannot ask for project MADE", editAct(fault, func(act *StoreFaultAct) {
			act.Role = "MADE.legion-other-made"
		})},
		{"a claim read under another key than the role's", clause, `it read load-role-0 held by "` + madeSession(2) + `" at`, editAct(fault, func(act *StoreFaultAct) { act.HoldersAfter.Key = "another" })},
		{"a claim made before the role's claims show it", clause, "the role's claims show none of load-role-0 by " + madeSession(2), editAct(fault, func(act *StoreFaultAct) {
			act.Claim.At = act.Claim.At.Add(-time.Millisecond)
		})},
		{"a role that moved without a new revision", clause, "the role did not go from its target " + madeSession(0) + " to " + madeSession(2) + " by its claim", editAct(fault, func(act *StoreFaultAct) {
			act.HoldersAfter.Revision = act.HoldersBefore.Revision
		})},
		{"a send to another role", clause, "send 0 went to notifications.role.another, not to its role load-role-0", editAct(fault, func(act *StoreFaultAct) { act.Sends[0].To = "notifications.role.another" })},
		{"a former holder connected again before it registered", clause, madeSession(0) + " did not register again when it says that it was connected again", editAct(fault, func(act *StoreFaultAct) {
			act.ReconnectedAt = new(act.ReconnectedAt.Add(-time.Millisecond))
		})},
	}
}

func unreadMailRows() []evidenceRow {
	const fault, clause = "role_transfer_unread_mail", "events.drive-faults"
	return []evidenceRow{
		{"a role that moved by no recorded claim", clause, "it does not hold the role's claim before and after its act", editAct(fault, func(act *StoreFaultAct) { act.Claim = nil })},
		{"no count of the former holder's unread messages", clause, fault + "[0] does not show its fault: the former holder had no unread message before the claim", editAct(fault, func(act *StoreFaultAct) { act.Unread = nil })},
		{"unread messages of another consumer than the former holder's", clause, "consumer another of " + madeSession(2) + " had 1 unread messages above", editAct(fault, func(act *StoreFaultAct) {
			act.Unread.Consumer = "another"
		})},
	}
}

func expiredStreamRows() []evidenceRow {
	const fault, clause = "expired_or_restored_stream", "events.drive-faults"
	return []evidenceRow{
		{"a target that first came back from another position", clause, madeSession(0) + " came back from another position than it held", func(m jobj) {
			p := phaseOf(m, 3)
			registrations := p["registration_transcripts"].([]any)
			earlier := madeJSON[jobj](registrations[len(registrations)-1])
			for _, at := range []string{"SentAt", "At"} {
				earlier[at] = madeJSON[time.Time](earlier[at]).Add(-time.Millisecond)
			}
			earlier["ResumeSeq"] = 1
			p["registration_transcripts"] = append(registrations, earlier)
		}},
		{"no read of the stream's age after the act", clause, "it does not hold the stream's age before and after its act and the position of its target", editCommitted(fault, func(read *StoreFaultCommitted) { read.MaxAge = nil })},
		{"another duplicate window before the act than the steps read", clause, "told duplicates for 73h0m0s and began at", editAct(fault, func(act *StoreFaultAct) { act.Expiry.DuplicatesBefore += time.Hour })},
		{"a duplicate window longer than the lower age", clause, "its lower age 10s, with duplicates for 11s, removed", editAct(fault, func(act *StoreFaultAct) { act.Expiry.DuplicatesSet += time.Second })},
		{"a message that was gone before its age ended", clause, ", and its age kept it", editAct(fault, func(act *StoreFaultAct) {
			act.Expiry.LoweredAt, act.Expiry.ReadAt = act.Expiry.LoweredAt.Add(-time.Second), act.Expiry.ReadAt.Add(-time.Second)
		})},
		{"an age that is back by no read", clause, "it says that the stream's age is back (true), and it read", editCommitted(fault, func(read *StoreFaultCommitted) { read.MaxAge.Reads = 0 })},
		{"a lost message that the fault did not remove", clause, "its phase lost message 1 to " + madeSession(1) + ", which the fault did not remove", func(m jobj) {
			p := phaseOf(m, 3)
			p["lost_deliveries"] = append(p["lost_deliveries"].([]any), madeJSON[jobj](LostDelivery{SessionID: madeSession(1), StreamSeq: 1, Subject: madeUnfollowed, StoredAt: madeAt(0)}))
		}},
	}
}

func countAtSendRows() []evidenceRow {
	const fault, clause = "count_at_send", "events.count-at-send"
	return []evidenceRow{
		{"a phase that the run does not plant it in", clause, fault + "[0] names no phase that plants it", func(m jobj) { faultRecordOf(m, fault)["phase"] = "another" }},
		{"a stop whose time is a leap second", clause, "second out of range", func(m jobj) { first(phaseOf(m, 0)["session_stops"])["started_at"] = "2026-12-10T23:59:60Z" }},
		{"a phase that did not settle", clause, "phase count-at-send holds no counts, no settle or no follows and claims", func(m jobj) { phaseOf(m, 0)["settled_at"] = nil }},
		{"no read of the counters before the phase", clause, "it holds no metrics_before evidence", func(m jobj) {
			record := faultRecordOf(m, fault)
			record["evidence"] = slices.DeleteFunc(record["evidence"].([]any), func(evidence any) bool { return evidence.(jobj)["kind"] == "metrics_"+metricsBefore })
		}},
		{"a read of the counters that is cut short", clause, "its metrics_before evidence does not read: ", func(m jobj) {
			for _, evidence := range faultRecordOf(m, fault)["evidence"].([]any) {
				if evidence := evidence.(jobj); evidence["kind"] == "metrics_"+metricsBefore {
					evidence["detail"] = evidence["detail"].(string)[:1]
				}
			}
		}},
		{"a read of the counters whose body is not stored", clause, "listener machine-0-a's /metrics body: ", editMetrics(metricsBefore, func(reads []ListenerMetricsRead) []ListenerMetricsRead {
			reads[0].Object.Object = "metrics/another.prom"
			return reads
		})},
		{"a last read asked for before the window ended", clause, "it had asked for the counters after before the time to read the counters after", editMetrics(metricsAfter, func(reads []ListenerMetricsRead) []ListenerMetricsRead {
			reads[0].AskedAt = reads[0].AskedAt.Add(-time.Second)
			return reads
		})},
		{"no first read of one listener", clause, "its metrics_before evidence is not one read of each listener", editMetrics(metricsBefore, func(reads []ListenerMetricsRead) []ListenerMetricsRead { return reads[:1] })},
	}
}

func droppedDeliveryRows() []evidenceRow {
	const clause = "events.drop"
	return []evidenceRow{
		{"a message stored after its window", clause, "is out of the order or the window in which the stream stored them", editUnfollowed(func(message *StoredMessage) { message.StoredAt = message.StoredAt.Add(time.Second) })},
		{"a stored message of no size", clause, "has another family than its subject " + madeUnfollowed + ", or no size", editUnfollowed(func(message *StoredMessage) { message.Bytes = 0 })},
		{"a message for a role that no session follows", clause, `names the role "made", the recipient "" and the sender ""`, editUnfollowed(func(message *StoredMessage) { message.Role = "made" })},
		{"a stored message on another subject than its phase counts", clause, "its stored messages are not those of phase drop-after-storage", editUnfollowed(func(message *StoredMessage) { message.Subject += "-again" })},
		{"a message by another sender than the one told of its storing", clause, "on " + madeUnfollowed + " is not the one whose storing its sender was told of", editUnfollowed(func(message *StoredMessage) { message.SenderSession = madeSession(1) })},
	}
}

// Each rule that holds a planted fault's record to the rest of its run refuses the made record that
// breaks it, in the words of that rule.
func TestEachRuleOfAPlantedFaultRefusesTheRecordThatBreaksIt(t *testing.T) {
	t.Parallel()
	storeFaults := once(madeStoreFaults)
	for _, planted := range []struct {
		fault string
		whole func() jobj
		rows  []evidenceRow
	}{
		{"lost_publish_answer", storeFaults, lostAnswerRows()},
		{"paused_former_holder", storeFaults, pausedHolderRows()},
		{"role_transfer_unread_mail", storeFaults, unreadMailRows()},
		{"expired_or_restored_stream", storeFaults, expiredStreamRows()},
		{"count_at_send", once(func() *madeCase { return madeCountAtSend(2) }), countAtSendRows()},
		{"drop_after_storage", once(func() *madeCase { return madeDrop(1545, 16) }), droppedDeliveryRows()},
	} {
		t.Run(planted.fault, func(t *testing.T) {
			t.Parallel()
			for _, row := range append([]evidenceRow{{name: "the made record as it is"}}, planted.rows...) {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					m := planted.whole()
					if row.change != nil {
						row.change(m)
					}
					judgeEvidence(t, "h-v-event-faults", m, JudgeOptions{}, row)
				})
			}
		})
	}
}
