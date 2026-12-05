:::plan_task{#wait-record steps="implementer:d reviewer:r"}
:::

:::plan_task{#wait-end needs="dispatch://INFRA-1742/artifact/plan-md#b-wait-record" steps="implementer:d reviewer:r"}
:::

:::plan_task{#plugins needs="dispatch://INFRA-1742/artifact/plan-md#b-wait-record" steps="implementer:p reviewer:r"}
:::

:::plan_task{#accept needs="dispatch://INFRA-1742/artifact/plan-md#b-wait-end dispatch://INFRA-1742/artifact/plan-md#b-plugins" attests="dispatch://INFRA-1742/artifact/plan-md#b-wait-record dispatch://INFRA-1742/artifact/plan-md#b-wait-end dispatch://INFRA-1742/artifact/plan-md#b-plugins" steps="tester+reviewer:r acceptance:owner"}
:::
