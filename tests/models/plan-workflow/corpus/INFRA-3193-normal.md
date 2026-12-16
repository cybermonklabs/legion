:::plan_task{#config steps="implementer reviewer:lr"}
:::

:::plan_task{#go-record steps="implementer:core reviewer:lr"}
:::

:::plan_task{#gate needs="dispatch://INFRA-3193/artifact/plan-md#b-config dispatch://INFRA-3193/artifact/plan-md#b-go-record" steps="implementer:core tester+reviewer:lr" merges="true"}
:::

:::plan_task{#linux-roll needs="dispatch://INFRA-3193/artifact/plan-md#b-gate" steps="implementer:ops tester reviewer:or acceptance:owner" merges="true"}
:::

:::plan_task{#linux-enable needs="dispatch://INFRA-3193/artifact/plan-md#b-linux-roll" steps="implementer:ops tester+reviewer:or acceptance:owner"}
:::
