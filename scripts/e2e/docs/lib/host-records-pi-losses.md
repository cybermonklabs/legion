# lib/host-records-pi-losses.ts

`noticedLosses` runs the three `expiry` schedules of the [relay proof](../host-records-relay.md) on an Oh My Pi release without the confirmed calls.
`PiScenarios` selects it when `HOST_RECORDS_PI_UNCONFIRMED=1` is set; other releases run the schedules that read the `gap` records.
Such a release saves no `gap` record, so the schedule counts the notices "messages may be missing" in the conversation.

`two-losses-quiet-control` stops the host for each loss, `reconnect-losses` cuts its NATS connection, and `unread-losses` also pauses the listeners.
Each expires a real message that the session was not shown, twice.

The schedule requires:

- exactly one notice of the first loss

- no row of an expired message

- no notice in a session that lost nothing, also after a restart; `unread-losses` has no such session

A release without the records can repeat the notice at a restart, or tell no second loss.
The schedule does not judge either; the `loss-notices` note holds the three counts and says which of the two happened.
A pass is therefore evidence of the first notice only.
