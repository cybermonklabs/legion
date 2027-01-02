:::plan_task{#work role="implementer" agent="implementer" size="60"}
Do the steps of the issue's text in their order, each as a tool call of its own.
:::

:::plan_task{#check role="reviewer" needs="dispatch://{{ISSUE}}/artifact/plan-md#b-work" attests="dispatch://{{ISSUE}}/artifact/plan-md#b-work" size="10"}
Check that the steps ran in their order.
:::
