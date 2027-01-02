package storetest

// DeliveryIntentColumns are the columns of delivery_intents that a test gives a value, as a build before the attempt held
// its own place in the queue wrote them. The others take their defaults: a sending that waits, with no try and no error.
const DeliveryIntentColumns = `post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
			addressee, reason, delivery, connected_only, dedupe_id, claimed_at`

// LeaveTheQueueSQL takes attempts out of the queue, so that they stand as one that was never in it. The caller adds which ones.
const LeaveTheQueueSQL = `update comment_deliveries set send_event_id = null, send_event_owner = null, send_event_seq = null, send_key = null,
			send_queued_at = null, send_tries = null, send_first_tried_at = null, send_next_try_at = null, send_last_error = null,
			send_holder = null, send_holder_epoch = null, send_ended_at = null, send_outcome = null, send_receipt_event_id = null `
