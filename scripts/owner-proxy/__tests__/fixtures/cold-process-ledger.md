# 2026-06-01

## proxy

**proxy** `principle_update` · principle_update

```json
{"id":"01MB0000000000000000000001","at":"2026-06-01T01:00:00Z","kind":"proxy","session":"fixture-learning","actor":"fixture-learning","project":"EXAMPLE","type":"principle_update","principle_id":"01MB0000000000000000000000","destination":"document","receipt":{"destination":{"kind":"document","ref":"dispatch://EXAMPLE-1/artifact/principles-md"},"publishedLine":"- Check the restore checksum.","link":"dispatch://EXAMPLE-1/artifact/principles-md@v2","documentVersion":2},"link":"dispatch://EXAMPLE-1/artifact/principles-md@v2"}
```

**proxy** `learning_skipped` · learning_skipped

```json
{"id":"01MB0000000000000000000002","at":"2026-06-01T01:01:00Z","kind":"proxy","session":"fixture-learning","actor":"fixture-learning","type":"learning_skipped","answer_id":"01MB0000000000000000000000","reason":"owner_rejected_lesson","principle_id":"01MB0000000000000000000000"}
```

**proxy** `round` · round

```json
{"id":"01MB0000000000000000000003","at":"2026-06-01T01:02:00Z","kind":"code_owner_reviews","session":"fixture-evaluation","actor":"fixture-evaluation","type":"round","measurement":"shadow","state":"met","owner_answers":480,"total":500,"disagreements":0,"confidence":0.9,"disagreement_limit":0.05,"upper_disagreement":0.004785564797816555,"measured_at":"2026-06-01T01:01:30Z","report":"dispatch://EXAMPLE-1/artifact/shadow-md"}
```

**proxy** `shadow_report` · shadow_report

```json
{"id":"01MB0000000000000000000004","at":"2026-06-01T01:03:00Z","kind":"code_owner_reviews","session":"fixture-evaluation","actor":"fixture-evaluation","type":"shadow_report","round_id":"01MB0000000000000000000003","report":"dispatch://EXAMPLE-1/artifact/shadow-md","ask":"dispatch://EXAMPLE-1/ask/54e1acf7-2641-4276-9310-f04f2b0e59ca","opened_at":"2026-06-01T01:02:15Z","answered_at":"2026-06-01T01:02:30Z","sample_count":500,"owner_answers":480,"unanswered":20,"matched":480,"state":"met"}
```

**proxy** `cover_cutoff` · cover_cutoff

```json
{"id":"01MB0000000000000000000005","at":"2026-06-01T01:04:00.000Z","kind":"code_owner_reviews","session":"fixture-cover","actor":"manual_cover","type":"cover_cutoff"}
```

**proxy** `handled` · handled

```json
{"id":"01MB0000000000000000000006","at":"2026-06-01T01:05:00Z","kind":"graph_items","session":"fixture-graph","actor":"fixture-graph","type":"handled"}
```

**proxy** `stop` · stop

```json
{"id":"01MB0000000000000000000007","at":"2026-06-01T01:09:00Z","kind":"proxy","session":"fixture-stop","actor":"fixture-stop","type":"stop"}
```

## questions

**questions** `dispatch://EXAMPLE-1/ask/54e1acf7-2641-4276-9310-f04f2b0e59ca` · decision_observed

```json
{"id":"01MB0000000000000000000008","at":"2026-06-01T01:05:35Z","kind":"questions","session":"fixture-follow","actor":"fixture-follow","item":"dispatch://EXAMPLE-1/ask/54e1acf7-2641-4276-9310-f04f2b0e59ca","project":"EXAMPLE","revision":null,"mode":"shadow","type":"decision_observed","decision":{"at":"2026-06-01T01:02:30Z","outcome":"answered","receipt":"/api/v2/events/42","kind":"questions","item":"dispatch://EXAMPLE-1/ask/54e1acf7-2641-4276-9310-f04f2b0e59ca","project":"EXAMPLE","revision":null}}
```

**questions** `dispatch://EXAMPLE-3/ask/54e1acf7-2641-4276-9310-f04f2b0e59ca` · verdict_before

```json
{"id":"01MB000000000000000000000D","at":"2026-06-01T01:06:45Z","kind":"questions","session":"77792ab5-31e7-4756-b431-083bd4530020","actor":"77792ab5-31e7-4756-b431-083bd4530020","judge_session":"77792ab5-31e7-4756-b431-083bd4530020","item":"dispatch://EXAMPLE-3/ask/54e1acf7-2641-4276-9310-f04f2b0e59ca","project":"EXAMPLE","revision":null,"arrived":"2026-06-01T01:06:45Z","mode":"shadow","type":"verdict_before","state":"judging","verdict_before":{"verdict":"hold","hold_reason":"owner-only-setting","evidence":[{"link":"dispatch://EXAMPLE-3/ask/54e1acf7-2641-4276-9310-f04f2b0e59ca","quote":"The change requires an organization owner."}]},"verdict_before_at":"2026-06-01T01:06:45Z","verdict_before_hash":"9086386492096f96592c75f797d328147bf6b5eed523897db3584ca51a2eaa16","evidence":[{"link":"dispatch://EXAMPLE-3/ask/54e1acf7-2641-4276-9310-f04f2b0e59ca","quote":"The change requires an organization owner."}],"initial_reads":"{}"}
```

**questions** `dispatch://EXAMPLE-1/ask/a7d0960f-f18b-4124-b16d-be7b886dd402` · judging

```json
{"id":"01MB0000000000000000000009","at":"2026-06-01T01:07:00Z","kind":"questions","session":"d37aceed-38ef-4ea7-a7ee-ba5ffecf4159","actor":"d37aceed-38ef-4ea7-a7ee-ba5ffecf4159","judge_session":"d37aceed-38ef-4ea7-a7ee-ba5ffecf4159","item":"dispatch://EXAMPLE-1/ask/a7d0960f-f18b-4124-b16d-be7b886dd402","project":"EXAMPLE","revision":null,"mode":"shadow","type":"judging","state":"judging"}
```

**questions** `dispatch://EXAMPLE-2/ask/ba82cd11-cf8f-4ffb-a9d0-9221ae3694ed` · sending

```json
{"id":"01MB000000000000000000000A","at":"2026-06-01T01:08:00Z","kind":"questions","session":"c4af1045-adc2-4057-9f28-5cb7c447a899","actor":"c4af1045-adc2-4057-9f28-5cb7c447a899","judge_session":"c4af1045-adc2-4057-9f28-5cb7c447a899","item":"dispatch://EXAMPLE-2/ask/ba82cd11-cf8f-4ffb-a9d0-9221ae3694ed","project":"EXAMPLE","revision":1,"mode":"decide","type":"sending","state":"sending"}
```

## graph_items

**graph_items** `https://github.com/example/graph/blob/main/a.md` · judging

```json
{"id":"01MB000000000000000000000B","at":"2026-06-01T01:06:00Z","type":"judging","kind":"graph_items","item":"https://github.com/example/graph/blob/main/a.md","project":"EXAMPLE","revision":{"sha256":"70ce871f8a3d3fb449bc3c3ace6547cef02dfc74ffe48d912532a724bfdbe5b9","work":"new"},"mode":"shadow","state":"judging","session":"fixture-graph","actor":"fixture-graph"}
```

**graph_items** `https://github.com/example/graph/blob/main/a.md` · retry

```json
{"id":"01MB000000000000000000000C","at":"2026-06-01T01:06:30Z","type":"retry","kind":"graph_items","item":"https://github.com/example/graph/blob/main/a.md","project":"EXAMPLE","revision":{"sha256":"70ce871f8a3d3fb449bc3c3ace6547cef02dfc74ffe48d912532a724bfdbe5b9","work":"new"},"mode":"shadow","state":"waiting","session":"fixture-graph","actor":"fixture-graph"}
```
