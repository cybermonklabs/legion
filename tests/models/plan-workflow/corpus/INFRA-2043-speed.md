:::plan_task{#controls steps="implementer:controls tester+reviewer" merges="true"}
:::

:::plan_task{#rule steps="implementer:rule"}
:::

:::plan_task{#read-rule needs="dispatch://INFRA-2043/artifact/plan-md#b-rule" steps="reviewer" attests="dispatch://INFRA-2043/artifact/plan-md#b-rule"}
:::

:::plan_task{#hold needs="dispatch://INFRA-2043/artifact/plan-md#b-rule" steps="implementer:hold"}
:::

:::plan_task{#wake needs="dispatch://INFRA-2043/artifact/plan-md#b-rule" steps="implementer:wake"}
:::

:::plan_task{#prove needs="dispatch://INFRA-2043/artifact/plan-md#b-controls dispatch://INFRA-2043/artifact/plan-md#b-rule dispatch://INFRA-2043/artifact/plan-md#b-read-rule dispatch://INFRA-2043/artifact/plan-md#b-hold dispatch://INFRA-2043/artifact/plan-md#b-wake" steps="tester+reviewer" attests="dispatch://INFRA-2043/artifact/plan-md#b-rule dispatch://INFRA-2043/artifact/plan-md#b-hold dispatch://INFRA-2043/artifact/plan-md#b-wake"}
:::
