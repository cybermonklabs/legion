:::plan_task{#t1 size="60"}
Stand the harness up
:::

:::plan_task{#t2 size="60" needs="dispatch://CORE-1/artifact/plan-md#b-t1"}
Read the rows back
:::

:::plan_task{#t3 size="60" needs="dispatch://CORE-1/artifact/plan-md#b-t2"}
Write the notes down
:::
