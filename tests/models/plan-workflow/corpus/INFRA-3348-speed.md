:::plan_task{#follow-server serves="dispatch://INFRA-3348/spec#b-r6-deliver dispatch://INFRA-3348/spec#b-r4-measure" steps="implementer"}
:::

:::plan_task{#follow-client serves="dispatch://INFRA-3348/spec#b-r6-deliver dispatch://INFRA-3348/spec#b-r7-short" steps="implementer"}
:::

:::plan_task{#follow-texts serves="dispatch://INFRA-3348/spec#b-r6-deliver dispatch://INFRA-3348/spec#b-r7-short" steps="implementer"}
:::

:::plan_task{#follow-check needs="dispatch://INFRA-3348/artifact/plan-md#b-follow-server dispatch://INFRA-3348/artifact/plan-md#b-follow-client dispatch://INFRA-3348/artifact/plan-md#b-follow-texts" serves="dispatch://INFRA-3348/spec#b-r6-deliver dispatch://INFRA-3348/spec#b-r4-measure dispatch://INFRA-3348/spec#b-r7-short" steps="tester+reviewer" merges="true"}
:::

:::plan_task{#texts-controller serves="dispatch://INFRA-3348/spec#b-r2-decide dispatch://INFRA-3348/spec#b-r3-rule dispatch://INFRA-3348/spec#b-r5-defect dispatch://INFRA-3348/spec#b-r7-short" steps="implementer"}
:::

:::plan_task{#texts-architect serves="dispatch://INFRA-3348/spec#b-r2-decide dispatch://INFRA-3348/spec#b-r5-defect dispatch://INFRA-3348/spec#b-r7-short" steps="implementer"}
:::

:::plan_task{#texts-worker serves="dispatch://INFRA-3348/spec#b-r5-defect dispatch://INFRA-3348/spec#b-r7-short" steps="implementer"}
:::

:::plan_task{#texts-prompts serves="dispatch://INFRA-3348/spec#b-r2-decide dispatch://INFRA-3348/spec#b-r5-defect dispatch://INFRA-3348/spec#b-r7-short" steps="implementer"}
:::

:::plan_task{#texts-envoy serves="dispatch://INFRA-3348/spec#b-r2-decide dispatch://INFRA-3348/spec#b-r7-short" steps="implementer"}
:::

:::plan_task{#rig serves="dispatch://INFRA-3348/spec#b-r4-measure" steps="implementer reviewer:tr"}
:::

:::plan_task{#texts-check needs="dispatch://INFRA-3348/artifact/plan-md#b-texts-controller dispatch://INFRA-3348/artifact/plan-md#b-texts-architect dispatch://INFRA-3348/artifact/plan-md#b-texts-worker dispatch://INFRA-3348/artifact/plan-md#b-texts-prompts dispatch://INFRA-3348/artifact/plan-md#b-texts-envoy dispatch://INFRA-3348/artifact/plan-md#b-rig" serves="dispatch://INFRA-3348/spec#b-r2-decide dispatch://INFRA-3348/spec#b-r3-rule dispatch://INFRA-3348/spec#b-r5-defect dispatch://INFRA-3348/spec#b-r7-short dispatch://INFRA-3348/spec#b-r4-measure" steps="reviewer:tr tester acceptance:owner" merges="true"}
:::

:::plan_task{#clock owner="architect" serves="dispatch://INFRA-3348/spec#b-r1-clock dispatch://INFRA-3348/spec#b-r4-measure" merges="true"}
:::

:::plan_task{#clock-match parent="dispatch://INFRA-3348/artifact/plan-md#b-clock" serves="dispatch://INFRA-3348/spec#b-r1-clock" steps="implementer:clk"}
:::

:::plan_task{#clock-pilot parent="dispatch://INFRA-3348/artifact/plan-md#b-clock" needs="dispatch://INFRA-3348/artifact/plan-md#b-clock-match" serves="dispatch://INFRA-3348/spec#b-r1-clock dispatch://INFRA-3348/spec#b-r4-measure" steps="tester:lab"}
:::

:::plan_task{#clock-wire parent="dispatch://INFRA-3348/artifact/plan-md#b-clock" needs="dispatch://INFRA-3348/artifact/plan-md#b-clock-pilot" serves="dispatch://INFRA-3348/spec#b-r1-clock" steps="implementer:clk"}
:::

:::plan_task{#clock-check parent="dispatch://INFRA-3348/artifact/plan-md#b-clock" needs="dispatch://INFRA-3348/artifact/plan-md#b-clock-wire" serves="dispatch://INFRA-3348/spec#b-r1-clock dispatch://INFRA-3348/spec#b-r4-measure" steps="tester:lab+reviewer"}
:::
