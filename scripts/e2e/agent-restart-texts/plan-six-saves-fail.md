:::plan_task{#first role="implementer" size="60"}
Do the steps of the issue's text in their order, each as a tool call of its own.
:::

:::plan_task{#second role="implementer" size="60"}
Do the steps of the issue's text in their order, each as a tool call of its own.
:::

:::plan_task{#third role="implementer" size="60"}
Do the steps of the issue's text in their order, each as a tool call of its own.
:::

:::plan_task{#check role="reviewer" needs="dispatch://{{ISSUE}}/artifact/plan-md#b-first dispatch://{{ISSUE}}/artifact/plan-md#b-second dispatch://{{ISSUE}}/artifact/plan-md#b-third" attests="dispatch://{{ISSUE}}/artifact/plan-md#b-first dispatch://{{ISSUE}}/artifact/plan-md#b-second dispatch://{{ISSUE}}/artifact/plan-md#b-third" size="10"}
Check that the steps ran in their order.
:::
