:::plan_task{#t1 size="480"}
Build the parser
:::

:::plan_task{#t2 size="360" needs="dispatch://CORE-1/artifact/plan-md#b-t1"}
Wire the parser in
:::

:::plan_task{#t3 size="120" needs="dispatch://CORE-1/artifact/plan-md#b-t2"}
Read the wired rows back
:::

:::plan_task{#t4}
Write the notes
:::
