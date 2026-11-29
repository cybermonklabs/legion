:::plan_task{#model-route serves="dispatch://INFRA-1042/spec#b-r6 dispatch://INFRA-1042/spec#b-r13" steps="implementer:gw tester+reviewer" merges="true"}
:::

:::plan_task{#catalogue serves="dispatch://INFRA-1042/spec#b-r7 dispatch://INFRA-1042/spec#b-r11" steps="implementer reviewer" merges="true"}
:::

:::plan_task{#search serves="dispatch://INFRA-1042/spec#b-r3 dispatch://INFRA-1042/spec#b-r4 dispatch://INFRA-1042/spec#b-r5" owner="architect" merges="true"}
:::

:::plan_task{#search-harness parent="dispatch://INFRA-1042/artifact/plan-md#b-search" serves="dispatch://INFRA-1042/spec#b-r2 dispatch://INFRA-1042/spec#b-r4" steps="implementer"}
:::

:::plan_task{#search-spec-text parent="dispatch://INFRA-1042/artifact/plan-md#b-search" serves="dispatch://INFRA-1042/spec#b-r4" steps="implementer reviewer:sr" merges="true"}
:::

:::plan_task{#search-one-list parent="dispatch://INFRA-1042/artifact/plan-md#b-search" serves="dispatch://INFRA-1042/spec#b-r4 dispatch://INFRA-1042/spec#b-r5" steps="implementer:srch"}
:::

:::plan_task{#search-query parent="dispatch://INFRA-1042/artifact/plan-md#b-search" serves="dispatch://INFRA-1042/spec#b-r3 dispatch://INFRA-1042/spec#b-r4" needs="dispatch://INFRA-1042/artifact/plan-md#b-search-one-list" steps="implementer:srch"}
:::

:::plan_task{#search-index parent="dispatch://INFRA-1042/artifact/plan-md#b-search" serves="dispatch://INFRA-1042/spec#b-r5" needs="dispatch://INFRA-1042/artifact/plan-md#b-search-one-list" steps="implementer"}
:::

:::plan_task{#search-proof parent="dispatch://INFRA-1042/artifact/plan-md#b-search" serves="dispatch://INFRA-1042/spec#b-r3 dispatch://INFRA-1042/spec#b-r4 dispatch://INFRA-1042/spec#b-r5" needs="dispatch://INFRA-1042/artifact/plan-md#b-search-harness dispatch://INFRA-1042/artifact/plan-md#b-search-spec-text dispatch://INFRA-1042/artifact/plan-md#b-search-one-list dispatch://INFRA-1042/artifact/plan-md#b-search-query dispatch://INFRA-1042/artifact/plan-md#b-search-index" attests="dispatch://INFRA-1042/artifact/plan-md#b-search-harness dispatch://INFRA-1042/artifact/plan-md#b-search-one-list dispatch://INFRA-1042/artifact/plan-md#b-search-query dispatch://INFRA-1042/artifact/plan-md#b-search-index" steps="tester+reviewer:sr"}
:::

:::plan_task{#bar serves="dispatch://INFRA-1042/spec#b-r1 dispatch://INFRA-1042/spec#b-r7 dispatch://INFRA-1042/spec#b-r10 dispatch://INFRA-1042/spec#b-r14" owner="architect" merges="true"}
:::

:::plan_task{#bar-open parent="dispatch://INFRA-1042/artifact/plan-md#b-bar" serves="dispatch://INFRA-1042/spec#b-r1" steps="implementer:bar"}
:::

:::plan_task{#bar-page-actions parent="dispatch://INFRA-1042/artifact/plan-md#b-bar" serves="dispatch://INFRA-1042/spec#b-r7" needs="dispatch://INFRA-1042/artifact/plan-md#b-bar-open" steps="implementer:bar"}
:::

:::plan_task{#bar-send parent="dispatch://INFRA-1042/artifact/plan-md#b-bar" serves="dispatch://INFRA-1042/spec#b-r10" needs="dispatch://INFRA-1042/artifact/plan-md#b-bar-open" steps="implementer"}
:::

:::plan_task{#bar-new-issue parent="dispatch://INFRA-1042/artifact/plan-md#b-bar" serves="dispatch://INFRA-1042/spec#b-r14" needs="dispatch://INFRA-1042/artifact/plan-md#b-bar-open" steps="implementer"}
:::

:::plan_task{#bar-proof parent="dispatch://INFRA-1042/artifact/plan-md#b-bar" serves="dispatch://INFRA-1042/spec#b-r1 dispatch://INFRA-1042/spec#b-r7 dispatch://INFRA-1042/spec#b-r10 dispatch://INFRA-1042/spec#b-r14" needs="dispatch://INFRA-1042/artifact/plan-md#b-bar-open dispatch://INFRA-1042/artifact/plan-md#b-bar-page-actions dispatch://INFRA-1042/artifact/plan-md#b-bar-send dispatch://INFRA-1042/artifact/plan-md#b-bar-new-issue" steps="tester+reviewer:ux"}
:::

:::plan_task{#bar-search serves="dispatch://INFRA-1042/spec#b-r2" needs="dispatch://INFRA-1042/artifact/plan-md#b-search dispatch://INFRA-1042/artifact/plan-md#b-bar" steps="implementer tester+reviewer:sr acceptance:owner"}
:::

:::plan_task{#model-table serves="dispatch://INFRA-1042/spec#b-r12" owner="architect" merges="true"}
:::

:::plan_task{#table-cases parent="dispatch://INFRA-1042/artifact/plan-md#b-model-table" serves="dispatch://INFRA-1042/spec#b-r12" steps="implementer"}
:::

:::plan_task{#table-runner parent="dispatch://INFRA-1042/artifact/plan-md#b-model-table" serves="dispatch://INFRA-1042/spec#b-r12" steps="implementer:score"}
:::

:::plan_task{#table-score parent="dispatch://INFRA-1042/artifact/plan-md#b-model-table" serves="dispatch://INFRA-1042/spec#b-r12" needs="dispatch://INFRA-1042/artifact/plan-md#b-table-cases dispatch://INFRA-1042/artifact/plan-md#b-table-runner" steps="implementer:score"}
:::

:::plan_task{#table-review parent="dispatch://INFRA-1042/artifact/plan-md#b-model-table" serves="dispatch://INFRA-1042/spec#b-r12" needs="dispatch://INFRA-1042/artifact/plan-md#b-table-cases dispatch://INFRA-1042/artifact/plan-md#b-table-runner dispatch://INFRA-1042/artifact/plan-md#b-table-score" steps="reviewer"}
:::

:::plan_task{#answer serves="dispatch://INFRA-1042/spec#b-r6 dispatch://INFRA-1042/spec#b-r8 dispatch://INFRA-1042/spec#b-r9 dispatch://INFRA-1042/spec#b-r13" needs="dispatch://INFRA-1042/artifact/plan-md#b-model-route dispatch://INFRA-1042/artifact/plan-md#b-catalogue dispatch://INFRA-1042/artifact/plan-md#b-bar" owner="architect" merges="true"}
:::

:::plan_task{#answer-stream parent="dispatch://INFRA-1042/artifact/plan-md#b-answer" serves="dispatch://INFRA-1042/spec#b-r6" steps="implementer:ans"}
:::

:::plan_task{#answer-writes parent="dispatch://INFRA-1042/artifact/plan-md#b-answer" serves="dispatch://INFRA-1042/spec#b-r8" steps="implementer:wr"}
:::

:::plan_task{#answer-ops parent="dispatch://INFRA-1042/artifact/plan-md#b-answer" serves="dispatch://INFRA-1042/spec#b-r8" needs="dispatch://INFRA-1042/artifact/plan-md#b-answer-stream dispatch://INFRA-1042/artifact/plan-md#b-answer-writes" steps="implementer:ans"}
:::

:::plan_task{#answer-runs parent="dispatch://INFRA-1042/artifact/plan-md#b-answer" serves="dispatch://INFRA-1042/spec#b-r9" needs="dispatch://INFRA-1042/artifact/plan-md#b-answer-writes" steps="implementer:wr"}
:::

:::plan_task{#answer-unconfigured parent="dispatch://INFRA-1042/artifact/plan-md#b-answer" serves="dispatch://INFRA-1042/spec#b-r13" needs="dispatch://INFRA-1042/artifact/plan-md#b-answer-stream" steps="implementer:gw"}
:::

:::plan_task{#answer-proof-ui parent="dispatch://INFRA-1042/artifact/plan-md#b-answer" serves="dispatch://INFRA-1042/spec#b-r6 dispatch://INFRA-1042/spec#b-r8 dispatch://INFRA-1042/spec#b-r13" needs="dispatch://INFRA-1042/artifact/plan-md#b-answer-stream dispatch://INFRA-1042/artifact/plan-md#b-answer-ops dispatch://INFRA-1042/artifact/plan-md#b-answer-unconfigured" steps="tester+reviewer:ux"}
:::

:::plan_task{#answer-proof-server parent="dispatch://INFRA-1042/artifact/plan-md#b-answer" serves="dispatch://INFRA-1042/spec#b-r8 dispatch://INFRA-1042/spec#b-r9" needs="dispatch://INFRA-1042/artifact/plan-md#b-answer-writes dispatch://INFRA-1042/artifact/plan-md#b-answer-runs" steps="reviewer"}
:::

:::plan_task{#threshold serves="dispatch://INFRA-1042/spec#b-r8a" needs="dispatch://INFRA-1042/artifact/plan-md#b-answer dispatch://INFRA-1042/artifact/plan-md#b-model-table" steps="implementer tester+reviewer:ux acceptance:owner"}
:::
