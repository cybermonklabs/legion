:::plan_task{#retrieval owner="architect" serves="dispatch://INFRA-1042/spec#b-r2 dispatch://INFRA-1042/spec#b-r3 dispatch://INFRA-1042/spec#b-r4 dispatch://INFRA-1042/spec#b-r5 dispatch://INFRA-1042/spec#b-r16"}
:::

:::plan_task{#cases parent="dispatch://INFRA-1042/artifact/plan-md#b-retrieval" steps="implementer tester+reviewer" serves="dispatch://INFRA-1042/spec#b-r2 dispatch://INFRA-1042/spec#b-r4 dispatch://INFRA-1042/spec#b-r5"}
:::

:::plan_task{#index parent="dispatch://INFRA-1042/artifact/plan-md#b-retrieval" steps="implementer:db tester+reviewer" serves="dispatch://INFRA-1042/spec#b-r4 dispatch://INFRA-1042/spec#b-r5"}
:::

:::plan_task{#coverage parent="dispatch://INFRA-1042/artifact/plan-md#b-retrieval" needs="dispatch://INFRA-1042/artifact/plan-md#b-index" steps="implementer:db tester+reviewer" serves="dispatch://INFRA-1042/spec#b-r5"}
:::

:::plan_task{#ranking parent="dispatch://INFRA-1042/artifact/plan-md#b-retrieval" needs="dispatch://INFRA-1042/artifact/plan-md#b-cases dispatch://INFRA-1042/artifact/plan-md#b-index" steps="implementer:retriever tester+reviewer:sql-review" serves="dispatch://INFRA-1042/spec#b-r2 dispatch://INFRA-1042/spec#b-r4"}
:::

:::plan_task{#queries parent="dispatch://INFRA-1042/artifact/plan-md#b-retrieval" needs="dispatch://INFRA-1042/artifact/plan-md#b-ranking" steps="implementer:retriever tester+reviewer:sql-review" serves="dispatch://INFRA-1042/spec#b-r3 dispatch://INFRA-1042/spec#b-r4 dispatch://INFRA-1042/spec#b-r16"}
:::

:::plan_task{#scope steps="implementer:palette tester+reviewer" serves="dispatch://INFRA-1042/spec#b-r1"}
:::

:::plan_task{#catalogue steps="implementer tester+reviewer" serves="dispatch://INFRA-1042/spec#b-r7"}
:::

:::plan_task{#bar owner="architect" needs="dispatch://INFRA-1042/artifact/plan-md#b-retrieval dispatch://INFRA-1042/artifact/plan-md#b-scope dispatch://INFRA-1042/artifact/plan-md#b-catalogue" serves="dispatch://INFRA-1042/spec#b-r1 dispatch://INFRA-1042/spec#b-r2 dispatch://INFRA-1042/spec#b-r3 dispatch://INFRA-1042/spec#b-r7 dispatch://INFRA-1042/spec#b-r10 dispatch://INFRA-1042/spec#b-r14 dispatch://INFRA-1042/spec#b-r16"}
:::

:::plan_task{#rows parent="dispatch://INFRA-1042/artifact/plan-md#b-bar" steps="implementer:palette tester+reviewer" serves="dispatch://INFRA-1042/spec#b-r2 dispatch://INFRA-1042/spec#b-r3"}
:::

:::plan_task{#filters-actions parent="dispatch://INFRA-1042/artifact/plan-md#b-bar" needs="dispatch://INFRA-1042/artifact/plan-md#b-rows" steps="implementer:palette tester+reviewer" serves="dispatch://INFRA-1042/spec#b-r7 dispatch://INFRA-1042/spec#b-r16"}
:::

:::plan_task{#send parent="dispatch://INFRA-1042/artifact/plan-md#b-bar" needs="dispatch://INFRA-1042/artifact/plan-md#b-rows" steps="implementer" serves="dispatch://INFRA-1042/spec#b-r10"}
:::

:::plan_task{#file parent="dispatch://INFRA-1042/artifact/plan-md#b-bar" needs="dispatch://INFRA-1042/artifact/plan-md#b-rows" steps="implementer" serves="dispatch://INFRA-1042/spec#b-r14"}
:::

:::plan_task{#prove-offers parent="dispatch://INFRA-1042/artifact/plan-md#b-bar" needs="dispatch://INFRA-1042/artifact/plan-md#b-send dispatch://INFRA-1042/artifact/plan-md#b-file" attests="dispatch://INFRA-1042/artifact/plan-md#b-send dispatch://INFRA-1042/artifact/plan-md#b-file" steps="tester+reviewer" serves="dispatch://INFRA-1042/spec#b-r10 dispatch://INFRA-1042/spec#b-r14"}
:::

:::plan_task{#release needs="dispatch://INFRA-1042/artifact/plan-md#b-bar" merges="true" steps="implementer tester+reviewer acceptance:owner" serves="dispatch://INFRA-1042/spec#b-r1 dispatch://INFRA-1042/spec#b-r2 dispatch://INFRA-1042/spec#b-r3 dispatch://INFRA-1042/spec#b-r4 dispatch://INFRA-1042/spec#b-r5 dispatch://INFRA-1042/spec#b-r7 dispatch://INFRA-1042/spec#b-r10 dispatch://INFRA-1042/spec#b-r14 dispatch://INFRA-1042/spec#b-r16"}
:::
