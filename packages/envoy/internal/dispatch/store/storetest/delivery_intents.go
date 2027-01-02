package storetest

// DeliveryIntentColumns are the columns of delivery_intents that a test gives a value, as a build before the attempt held
// its own place in the queue wrote them. The others take their defaults: a sending that waits, with no try and no error.
const DeliveryIntentColumns = `post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
			addressee, reason, delivery, connected_only, dedupe_id, claimed_at`
