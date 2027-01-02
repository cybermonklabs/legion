**`GET /api/v2/events`, for INFRA-10462.** The route is written. It is not on `main` yet. This text is its contract, taken from the code. The address is there today for the whole log alone.

One address lists events: the whole log, those of one issue, or those of one document of a project. It takes the place of these three, which go on 6 January:

- `GET /api/v2/issues/{key}/events`
- `GET /api/v2/artifacts/{id}/events`
- `GET /api/v2/events/pages`. No program on `main` calls it, so `issue` takes one key. A reader of several issues sends one request for each.

## Request

All in the query, all optional. Without `issue` and `artifact` you read the whole log.

| Key | Value | Default | With |
| --- | --- | --- | --- |
| `issue` | An issue's key | | not with `artifact` |
| `artifact` | The id of a document of a project, or its first 8 or more characters. For a document of an issue, send `issue` | | not with `issue` |
| `after_seq` | The events above this `seq`, 0 or more. `seq` counts the events of one issue or one document | | only with `issue` or `artifact`; not with `after` |
| `after` | The events above this `id`, 0 or more | | all; not with `after_seq` |
| `before` | The events below this `id` | | all |
| `ids` | The events with these ids, comma-separated, at most 50 | | all |
| `types` | The events of these types, comma-separated, at most 50 | all types | only with `issue` or `artifact` |
| `exclude_types` | Not the events of these types, at most 50. Empty leaves out none | none | only with `issue` or `artifact` |
| `sort` | `id` is oldest first, `-id` is newest first | `id`; with `before` alone `-id` | all |
| `limit` | 1 to 200 with `issue` or `artifact`, 1 to 1000 for the whole log | the most allowed | all |
| `offset` | Events to pass over, 0 or more | 0 | only the whole log |
| `as_of` | An RFC 3339 time with an offset: the list as it was then | now | all |

- Header `Dispatch-Trees: 1` (optional) adds the display trees of each event's texts.
- Filters given together all apply. `after` with `before` is a window.
- `issue=`, `artifact=`, `after_seq=`, `types=` and `ids=` with no value are refused. So an empty variable in a script never gives you the whole log.
- A query key that is not in this table is refused.

## Answer: 200

| Member | Type | Meaning |
| --- | --- | --- |
| `items` | list of events | The page |
| `next` | string or null | The address of the next page, path and query. Send it as it stands. Null on the last page |
| `limit`, `offset` | integer | Those of this request |
| `total` | null | Always null. Do not count with it |

An event:

| Member | Type | Meaning |
| --- | --- | --- |
| `id` | integer | Its place in the whole log. Unique |
| `seq` | integer | Its place among the events of its issue or document |
| `issue_key`, `artifact_id` | string or null | Whose event it is. Both are null where it belongs to neither |
| `project` | string | |
| `type` | string | For example `comment.created` |
| `actor` | object | Who did it: `kind`, `id` and more |
| `notify` | boolean | |
| `created_at` | string, a time | |
| `payload` | object | Depends on `type` |
| `trees` | object, optional | Only with `Dispatch-Trees: 1` |
| `question_document`, `ask_question_document` | string or null, optional | The document that `#id` in the event's texts refers to |

- A row of type `event.withheld` has an empty payload. It stands in an issue's list where you may not see an event of a child issue. It counts in `limit`, and `types` and `exclude_types` take it under that name.
- Where an answer has an `ETag`, as an issue's list of now has for a full member, you can send it back as `If-None-Match`: an unchanged page is then `304` with no body.

## How a reader goes on

1. Read pages by `next` until it is null.
2. To look for later events, send the last event's `seq` as `after_seq`, or its `id` as `after`. Keep that value yourself: `next` is null on the last page.
3. If nothing is new, the answer comes at once: `200`, `items` empty, `next` null. Ask again later with the same value. Send only a value that you read: the whole log refuses an `after` above its newest event, while the list of an issue or a document answers it with an empty page.

**A script that reads one issue's events after a position** sends today `GET /api/v2/issues/ABC-12/events?after=41`. The new form is `GET /api/v2/events?issue=ABC-12&after_seq=41`. Each row has the keys that it has today, and `next` leads to the rest.

**There is no long wait.** The server never holds the request open. A `wait` may come later as an optional key, and would break nobody.

The whole log stops before the oldest event whose write is not finished, so a reader by `after` misses none. Such an event comes in a later answer. An `ids` read does not stop there; it leaves out an id that is unknown, hidden from you or not finished. So compare the ids that you got with those that you asked for.

## Refusals

Form: `application/problem+json`, with `code`, `error`, `status` and more.

| Status and code | When |
| --- | --- |
| `400 INVALID_INPUT` | A pair that the table above excludes; an unknown event type, or an empty item in a list of types |
| `400 INVALID_QUERY` | A key with no value (see above); an id in `ids` that is no integer; another `sort`; a key given twice that takes one value |
| `400 POSITION_INVALID` | `after`, `before` or `after_seq` is no integer of 0 or more, or `after_seq` is above 2147483647, the largest that the store holds (for `after` and `before` the largest is 9223372036854775807). In the whole log also: `after` is above the newest event's `id`. Equal to it is right, and gives an empty page. With `as_of`, an `after` above the newest event is an empty page too |
| `400 INVALID_LIMIT`, `400 INVALID_OFFSET` | Outside the bounds above |
| `400 CAP_EXCEEDED` | More than 50 items in `ids`, `types` or `exclude_types` |
| `400 INVALID_AS_OF` | `as_of` is no such time |
| `400 QUERY_KEY_UNKNOWN` | A key that is not in the table, `page_token` for example |
| `400 ARTIFACT_LINKED` | The document belongs to an issue: send `issue` |
| `400 ARTIFACT_AGENT_OWNED` | The file belongs to an agent's conversation |
| `403 RESTRICTED_MEMBER` | A limited member asks for the whole log. They may read one issue or one document |
| `404 ISSUE_NOT_FOUND`, `404 ARTIFACT_NOT_FOUND` | It is not there, or you may not see it. The two cases look the same |

Besides these come the refusals of a missing or wrong credential (`401`, `403`), as at every address.

## Examples

Each answer shows `payload` shortened.

One issue, oldest first, after the event 41 of that issue:

```
GET /api/v2/events?issue=ABC-12&after_seq=41&limit=1

{"items": [{"id": 90312, "issue_key": "ABC-12", "artifact_id": null, "project": "ABC", "seq": 42,
  "type": "comment.created", "actor": {"kind": "user", "id": "alice"}, "notify": true,
  "created_at": "2027-01-02T03:00:00Z", "payload": {}}],
 "total": null, "limit": 1, "offset": 0,
 "next": "/api/v2/events?after_seq=42&issue=ABC-12&limit=1"}
```

One document, its newest two events. `next` goes down by `before`:

```
GET /api/v2/events?artifact=3b6f0a52-8d0f-4a55-b0a5-6a1a3c0f9e21&sort=-id&limit=2
```

Events by their ids, here one of two that you may see:

```
GET /api/v2/events?ids=90312,90400

{"items": [{"id": 90312, "...": "..."}], "total": null, "limit": 1000, "offset": 0, "next": null}
```

The whole log from an event on, and the same when nothing is new:

```
GET /api/v2/events?after=90312

{"items": [], "total": null, "limit": 1000, "offset": 0, "next": null}
```

## What changes for a caller of the old lists

1. `after` and `before` were a `seq` there. Here they are an `id`. Send your old `after` as `after_seq`. There is no `before_seq`: to read down, use `sort=-id` and follow `next`.
2. `sort` takes `id` and `-id`, not `seq`.
3. `total` was the number of events. Here it is null: follow `next`.
4. `offset` is not taken with `issue` or `artifact`.
