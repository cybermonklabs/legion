# Owner proxy record 2026-12-10

## code_owner_reviews

**code_owner_reviews** `acme/app#4` · approve (shadow) · The change touches only tests.

## graph_records

**graph_records** `questions/a.md` · in_progress (shadow) · listed: new

```json
{
  "kind": "graph_items",
  "id": "019a0000-0000-7000-8000-000000000e0a",
  "at": "2026-12-10T00:05:00.000Z",
  "session": "019a0000-0000-7000-8000-0000000000e1",
  "item": "questions/a.md",
  "revision": "fefd22bb20b1dca9de957b1d290c1f18ed4845040b175573d9d7c1796f72bb33",
  "roles": [
    "waiting_on"
  ],
  "mode": "shadow",
  "state": "in_progress",
  "verdict": null,
  "act": null,
  "evidence": [],
  "reason": "listed: new",
  "sha_after": null,
  "sha_expected": null,
  "reverse": null
}
```

**graph_records** `questions/b.md` · in_progress (shadow) · listed: new

```json
{
  "kind": "graph_items",
  "id": "019a0000-0000-7000-8000-000000000e0b",
  "at": "2026-12-10T00:05:00.000Z",
  "session": "019a0000-0000-7000-8000-0000000000e1",
  "item": "questions/b.md",
  "revision": "9470ef6de98ee23bd7b1d1b3e2743a88604f6fa60ebfc15f818cd824df6f4b70",
  "roles": [
    "waiting_on"
  ],
  "mode": "shadow",
  "state": "in_progress",
  "verdict": null,
  "act": null,
  "evidence": [],
  "reason": "listed: new",
  "sha_after": null,
  "sha_expected": null,
  "reverse": null
}
```

**graph_records** `questions/a.md` · close (shadow) · The pull request merged.

```json
{
  "kind": "graph_items",
  "id": "019a0000-0000-7000-8000-000000000e0a",
  "at": "2026-12-10T00:20:00.000Z",
  "session": "019a0000-0000-7000-8000-0000000000a1",
  "item": "questions/a.md",
  "revision": "fefd22bb20b1dca9de957b1d290c1f18ed4845040b175573d9d7c1796f72bb33",
  "roles": [
    "waiting_on"
  ],
  "mode": "shadow",
  "state": "final",
  "verdict": "close",
  "act": {
    "type": "close",
    "status": "answered",
    "evidence": {
      "source": "https://github.com/acme/graph/pull/4",
      "quote": "Merged.",
      "tier": 3
    }
  },
  "evidence": [
    "https://github.com/acme/graph/pull/4"
  ],
  "reason": "The pull request merged.",
  "sha_after": null,
  "sha_expected": null,
  "reverse": null
}
```

**graph_records** `questions/b.md` · ask (shadow) · Only the owner can renew.

```json
{
  "kind": "graph_items",
  "id": "019a0000-0000-7000-8000-000000000e0b",
  "at": "2026-12-10T00:40:00.000Z",
  "session": "019a0000-0000-7000-8000-0000000000b1",
  "item": "questions/b.md",
  "revision": "9470ef6de98ee23bd7b1d1b3e2743a88604f6fa60ebfc15f818cd824df6f4b70",
  "roles": [
    "waiting_on"
  ],
  "mode": "shadow",
  "state": "final",
  "verdict": "ask",
  "act": {
    "type": "ask",
    "ask_id": "019a0000-0000-7000-8000-00000000a5c2",
    "project": "REC",
    "reused": false,
    "tracked_by": null,
    "question": "Only you can say whether to renew the contract.\n\nOwner proxy graph item: questions/b.md",
    "options": [
      {
        "label": "Renew",
        "description": "Renew for one more year."
      },
      {
        "label": "Let it lapse",
        "description": "Write to the vendor that it ends."
      }
    ],
    "drafts": []
  },
  "evidence": [],
  "reason": "Only the owner can renew.",
  "sha_after": null,
  "sha_expected": null,
  "reverse": null
}
```

**graph_records** `questions/a.md` · in_progress (decide) · listed: new

```json
{
  "kind": "graph_items",
  "id": "019a0000-0000-7000-8000-000000000e01",
  "at": "2026-12-10T01:59:00.000Z",
  "session": "019a0000-0000-7000-8000-0000000000d1",
  "item": "questions/a.md",
  "revision": "fefd22bb20b1dca9de957b1d290c1f18ed4845040b175573d9d7c1796f72bb33",
  "roles": [
    "waiting_on"
  ],
  "mode": "decide",
  "state": "in_progress",
  "verdict": null,
  "act": null,
  "evidence": [],
  "reason": "listed: new",
  "sha_after": null,
  "sha_expected": null,
  "reverse": null
}
```

**graph_records** `questions/a.md` · close (decide) · The pull request merged.

```json
{
  "kind": "graph_items",
  "id": "019a0000-0000-7000-8000-000000000e01",
  "at": "2026-12-10T02:00:01.000Z",
  "session": "019a0000-0000-7000-8000-0000000000c1",
  "item": "questions/a.md",
  "revision": "fefd22bb20b1dca9de957b1d290c1f18ed4845040b175573d9d7c1796f72bb33",
  "roles": [
    "waiting_on"
  ],
  "mode": "decide",
  "state": "final",
  "verdict": "close",
  "act": {
    "type": "close",
    "status": "answered",
    "evidence": {
      "source": "https://github.com/acme/graph/pull/4",
      "quote": "Merged.",
      "tier": 3
    }
  },
  "evidence": [
    "https://github.com/acme/graph/pull/4"
  ],
  "reason": "The pull request merged.",
  "sha_after": "c0a806a063ab3846517ec5064cdadbfc610b26fdc0d82b7667bbcae8c05238e2",
  "sha_expected": null,
  "reverse": null
}
```

**graph_records** `questions/b.md` · ask (decide) · Only the owner can renew.

```json
{
  "kind": "graph_items",
  "id": "019a0000-0000-7000-8000-000000000e02",
  "at": "2026-12-10T03:00:00.000Z",
  "session": "019a0000-0000-7000-8000-0000000000c2",
  "item": "questions/b.md",
  "revision": "9470ef6de98ee23bd7b1d1b3e2743a88604f6fa60ebfc15f818cd824df6f4b70",
  "roles": [
    "waiting_on"
  ],
  "mode": "decide",
  "state": "final",
  "verdict": "ask",
  "act": {
    "type": "ask",
    "ask_id": "019a0000-0000-7000-8000-00000000a5c2",
    "project": "REC",
    "reused": false,
    "tracked_by": null,
    "question": "Only you can say whether to renew the contract.\n\nOwner proxy graph item: questions/b.md",
    "options": [
      {
        "label": "Renew",
        "description": "Renew for one more year."
      },
      {
        "label": "Let it lapse",
        "description": "Write to the vendor that it ends."
      }
    ],
    "drafts": []
  },
  "evidence": [],
  "reason": "Only the owner can renew.",
  "sha_after": null,
  "sha_expected": null,
  "reverse": null
}
```
