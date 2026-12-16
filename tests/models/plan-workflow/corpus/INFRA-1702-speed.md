:::plan_task{#addr serves="dispatch://INFRA-1702/spec#b-r1-every-node-has-an-address dispatch://INFRA-1702/spec#b-r5-people-are-referenceable dispatch://INFRA-1702/spec#b-r7-one-reader-in-the-browser dispatch://INFRA-1702/spec#b-r10-nothing-else" steps="implementer"}
:::

:::plan_task{#addr-att needs="dispatch://INFRA-1702/artifact/plan-md#b-addr" steps="tester+reviewer" merges="true"}
:::

:::plan_task{#reads serves="dispatch://INFRA-1702/spec#b-r2-one-picker-three-doors dispatch://INFRA-1702/spec#b-r1-every-node-has-an-address" steps="implementer"}
:::

:::plan_task{#reads-att needs="dispatch://INFRA-1702/artifact/plan-md#b-reads" steps="tester+reviewer:sr" merges="true"}
:::

:::plan_task{#lists serves="dispatch://INFRA-1702/spec#b-r9-the-two-lists" steps="implementer tester+reviewer+acceptance:owner" merges="true"}
:::

:::plan_task{#reader needs="dispatch://INFRA-1702/artifact/plan-md#b-addr" serves="dispatch://INFRA-1702/spec#b-r7-one-reader-in-the-browser" steps="implementer tester+reviewer" merges="true"}
:::

:::plan_task{#mention needs="dispatch://INFRA-1702/artifact/plan-md#b-addr dispatch://INFRA-1702/artifact/plan-md#b-reads" serves="dispatch://INFRA-1702/spec#b-r4-a-mention-is-a-reference dispatch://INFRA-1702/spec#b-r10-nothing-else" steps="implementer tester+reviewer:sr" merges="true"}
:::

:::plan_task{#picker needs="dispatch://INFRA-1702/artifact/plan-md#b-addr" serves="dispatch://INFRA-1702/spec#b-r2-one-picker-three-doors dispatch://INFRA-1702/spec#b-r3-one-field" steps="implementer"}
:::

:::plan_task{#sources needs="dispatch://INFRA-1702/artifact/plan-md#b-addr dispatch://INFRA-1702/artifact/plan-md#b-reads" serves="dispatch://INFRA-1702/spec#b-r2-one-picker-three-doors dispatch://INFRA-1702/spec#b-r5-people-are-referenceable" steps="implementer"}
:::

:::plan_task{#picker-att needs="dispatch://INFRA-1702/artifact/plan-md#b-picker dispatch://INFRA-1702/artifact/plan-md#b-sources" steps="tester+reviewer" merges="true"}
:::

:::plan_task{#field needs="dispatch://INFRA-1702/artifact/plan-md#b-picker dispatch://INFRA-1702/artifact/plan-md#b-sources dispatch://INFRA-1702/artifact/plan-md#b-lists dispatch://INFRA-1702/artifact/plan-md#b-mention" serves="dispatch://INFRA-1702/spec#b-r3-one-field dispatch://INFRA-1702/spec#b-r2-one-picker-three-doors" steps="implementer tester:wt+reviewer+acceptance:owner" merges="true"}
:::

:::plan_task{#composer needs="dispatch://INFRA-1702/artifact/plan-md#b-picker dispatch://INFRA-1702/artifact/plan-md#b-sources dispatch://INFRA-1702/artifact/plan-md#b-lists dispatch://INFRA-1702/artifact/plan-md#b-mention dispatch://INFRA-1702/artifact/plan-md#b-reader" serves="dispatch://INFRA-1702/spec#b-r3-one-field dispatch://INFRA-1702/spec#b-r4-a-mention-is-a-reference dispatch://INFRA-1702/spec#b-r5-people-are-referenceable dispatch://INFRA-1702/spec#b-r2-one-picker-three-doors" steps="implementer tester:wt+reviewer+acceptance:owner" merges="true"}
:::

:::plan_task{#doc-body needs="dispatch://INFRA-1702/artifact/plan-md#b-picker dispatch://INFRA-1702/artifact/plan-md#b-sources dispatch://INFRA-1702/artifact/plan-md#b-lists" serves="dispatch://INFRA-1702/spec#b-r3-one-field" steps="implementer tester:wt+reviewer+acceptance:owner" merges="true"}
:::

:::plan_task{#live needs="dispatch://INFRA-1702/artifact/plan-md#b-picker dispatch://INFRA-1702/artifact/plan-md#b-sources dispatch://INFRA-1702/artifact/plan-md#b-lists" serves="dispatch://INFRA-1702/spec#b-r3-one-field dispatch://INFRA-1702/spec#b-r2-one-picker-three-doors" steps="implementer tester:wt+reviewer+acceptance:owner" merges="true"}
:::

:::plan_task{#render needs="dispatch://INFRA-1702/artifact/plan-md#b-addr dispatch://INFRA-1702/artifact/plan-md#b-lists" serves="dispatch://INFRA-1702/spec#b-r6-one-renderer dispatch://INFRA-1702/spec#b-r7-one-reader-in-the-browser dispatch://INFRA-1702/spec#b-r8-one-naming-rule dispatch://INFRA-1702/spec#b-r9-the-two-lists" owner="architect"}
:::

:::plan_task{#r-core parent="dispatch://INFRA-1702/artifact/plan-md#b-render" serves="dispatch://INFRA-1702/spec#b-r6-one-renderer dispatch://INFRA-1702/spec#b-r7-one-reader-in-the-browser dispatch://INFRA-1702/spec#b-r8-one-naming-rule" steps="implementer"}
:::

:::plan_task{#r-core-att parent="dispatch://INFRA-1702/artifact/plan-md#b-render" needs="dispatch://INFRA-1702/artifact/plan-md#b-r-core" steps="tester:rt+reviewer" merges="true"}
:::

:::plan_task{#r-agents parent="dispatch://INFRA-1702/artifact/plan-md#b-render" needs="dispatch://INFRA-1702/artifact/plan-md#b-r-core" serves="dispatch://INFRA-1702/spec#b-r6-one-renderer" steps="implementer tester:rt+reviewer+acceptance:owner" merges="true"}
:::

:::plan_task{#r-records parent="dispatch://INFRA-1702/artifact/plan-md#b-render" needs="dispatch://INFRA-1702/artifact/plan-md#b-r-core" serves="dispatch://INFRA-1702/spec#b-r6-one-renderer dispatch://INFRA-1702/spec#b-r8-one-naming-rule" steps="implementer tester:rt+reviewer+acceptance:owner" merges="true"}
:::

:::plan_task{#r-inbox parent="dispatch://INFRA-1702/artifact/plan-md#b-render" needs="dispatch://INFRA-1702/artifact/plan-md#b-r-core" serves="dispatch://INFRA-1702/spec#b-r6-one-renderer" steps="implementer tester:rt+reviewer+acceptance:owner" merges="true"}
:::

:::plan_task{#r-cards parent="dispatch://INFRA-1702/artifact/plan-md#b-render" needs="dispatch://INFRA-1702/artifact/plan-md#b-r-core" serves="dispatch://INFRA-1702/spec#b-r6-one-renderer" steps="implementer tester:rt+reviewer+acceptance:owner" merges="true"}
:::
