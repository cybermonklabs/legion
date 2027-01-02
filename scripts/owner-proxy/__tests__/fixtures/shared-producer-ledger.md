# 2026-12-29

## proxy

**proxy** `principle_update` · principle_update

```json
{"id":"01MB0Z6XPW9EQKGZGZH837273R","at":"2026-12-29T13:18:08.092Z","kind":"proxy","session":"t7-fixture-parent","actor":"agent:t7-fixture-parent","project":"LAB","type":"principle_update","principle_id":"01MB0Z6W2BWSVJ0AZYMMBYB4WC","destination":"document","receipt":{"destination":{"kind":"document","ref":"dispatch://LAB-42/artifact/principles-md"},"publishedLine":"- Compare restore checksums before draining replicas. [Owner answer](dispatch://LAB-42/ask/139736cc-b6cf-47b5-91b1-45792f5318fa#b-540ddf6b-e1ba-47a6-bf62-d01a4b8ac610)","link":"dispatch://LAB-42/artifact/principles-md@v2","documentVersion":2,"reviewAsk":"dispatch://LAB-42/ask/bd896e43-b93a-469a-9178-e3cc82b901fe"},"link":"dispatch://LAB-42/artifact/principles-md@v2","review_ask":"dispatch://LAB-42/ask/bd896e43-b93a-469a-9178-e3cc82b901fe"}
```

**proxy** `round` · round

```json
{"id":"01MB12A40299MZVAN5JRES0V0D","at":"2026-12-29T14:11:38.534Z","actor":"agent:producer-fixture","session":"producer-fixture","type":"round","measurement":"shadow","kind":"code_owner_reviews","state":"met","owner_answers":480,"total":500,"disagreements":0,"confidence":0.9,"disagreement_limit":0.05,"upper_disagreement":0.004785564797816555,"measured_at":"2026-12-29T14:11:28.534Z","report":"dispatch://EXAMPLE-1/artifact/shadow-md"}
```

**proxy** `shadow_report` · shadow_report

```json
{"id":"01MB12A40F6BTD9FRVH6PBT0MQ","at":"2026-12-29T14:12:18.575Z","actor":"agent:producer-fixture","session":"producer-fixture","type":"shadow_report","kind":"code_owner_reviews","round_id":"01MB12A40299MZVAN5JRES0V0D","report":"dispatch://EXAMPLE-1/artifact/shadow-md","ask":"dispatch://EXAMPLE-1/ask/54e1acf7-2641-4276-9310-f04f2b0e59ca","opened_at":"2026-12-29T14:11:48.534Z","answered_at":"2026-12-29T14:11:58.534Z","sample_count":500,"owner_answers":480,"unanswered":20,"matched":480,"interval":{"lower":0.99,"upper":1,"confidence":0.9},"state":"met"}
```

**proxy** `learning_skipped` · learning_skipped

```json
{"id":"01MB12A8X5MYY0ZAFD9XFTVZST","at":"2026-12-29T14:12:23.589Z","kind":"proxy","session":"producer-fixture","actor":"agent:producer-fixture","type":"learning_skipped","answer_id":"01MB12A887Q9GNX8QD04MQ6CER","reason":"owner_rejected_lesson","principle_id":"01MB12A6VV1ZZGG4BW31XGVND4"}
```

**proxy** `cover_cutoff` · cover_cutoff

```json
{"id":"01MB12AATNXR7590JWX4FRNTFJ","at":"2026-12-29T14:12:25.557Z","type":"cover_cutoff","kind":"code_owner_reviews","actor":"manual_cover","session":"fixture-cover"}
```

## questions

**questions** `dispatch://EXAMPLE-1/ask/54e1acf7-2641-4276-9310-f04f2b0e59ca` · decision_observed

```json
{"id":"01MB12A5F0T52YV6CN8SF27AM2","at":"2026-12-29T14:12:20.064Z","actor":"agent:producer-fixture","session":"producer-fixture","kind":"questions","item":"dispatch://EXAMPLE-1/ask/54e1acf7-2641-4276-9310-f04f2b0e59ca","project":"EXAMPLE","revision":null,"mode":"shadow","type":"decision_observed","decision":{"at":"2026-12-29T14:11:58.534Z","outcome":"answered","receipt":"/api/v2/events/42","kind":"questions","item":"dispatch://EXAMPLE-1/ask/54e1acf7-2641-4276-9310-f04f2b0e59ca","project":"EXAMPLE","revision":null}}
```

**questions** `dispatch://EXAMPLE-1/ask/54e1acf7-2641-4276-9310-f04f2b0e59ca` · next_due

```json
{"id":"01MB12A64PAKKRP7FC5H71BF5W","at":"2026-12-29T14:12:20.758Z","actor":"agent:producer-fixture","session":"producer-fixture","kind":"questions","item":"dispatch://EXAMPLE-1/ask/54e1acf7-2641-4276-9310-f04f2b0e59ca","project":"EXAMPLE","revision":null,"mode":"shadow","follow":{"decision":{"at":"2026-12-29T14:11:58.534Z","outcome":"answered","receipt":"/api/v2/events/42","kind":"questions","item":"dispatch://EXAMPLE-1/ask/54e1acf7-2641-4276-9310-f04f2b0e59ca","project":"EXAMPLE","revision":null},"step":"asker_action","since":"2026-12-29T14:11:58.534Z","due":"2026-12-29T18:11:58.534Z","stalls":0},"type":"next_due","state":"waiting","due":"2026-12-29T18:11:58.534Z"}
```

## graph_items

**graph_items** `https://github.com/acme/graph/blob/HEAD/q/a.md` · found

```json
{"id":"01MB12EGR84A4S9BT5CRDR5TP1","at":"2026-12-29T14:14:42.696Z","type":"found","kind":"graph_items","item":"https://github.com/acme/graph/blob/HEAD/q/a.md","project":"REC","revision":{"sha256":"70ce871f8a3d3fb449bc3c3ace6547cef02dfc74ffe48d912532a724bfdbe5b9","work":"new"},"mode":"shadow","state":"waiting","arrived":"2026-12-29T14:14:42.695Z","session":"proxy","actor":"proxy"}
```

## graph_records

**graph_records** `q/a.md` · in_progress (shadow) · `listed: new`

```json
{"kind":"graph_items","id":"01930000-0000-7000-8000-000000000001","at":"2026-12-29T14:14:42.695Z","session":"01930000-0000-7000-8000-0000000000ff","item":"q/a.md","revision":"70ce871f8a3d3fb449bc3c3ace6547cef02dfc74ffe48d912532a724bfdbe5b9","roles":["waiting_on"],"mode":"shadow","state":"in_progress","verdict":null,"act":null,"evidence":[],"reason":"listed: new","sha_after":null,"sha_expected":null,"reverse":null}
```
