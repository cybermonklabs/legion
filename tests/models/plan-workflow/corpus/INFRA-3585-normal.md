:::plan_task{#worker-binding serves="dispatch://INFRA-3585/spec#b-r-read dispatch://INFRA-3585/spec#b-r-no-password" steps="implementer"}
:::

:::plan_task{#database-reader serves="dispatch://INFRA-3585/spec#b-r-read dispatch://INFRA-3585/spec#b-r-no-password" steps="implementer:pg"}
:::

:::plan_task{#pod-command needs="dispatch://INFRA-3585/artifact/plan-md#b-worker-binding dispatch://INFRA-3585/artifact/plan-md#b-database-reader" serves="dispatch://INFRA-3585/spec#b-r-read dispatch://INFRA-3585/spec#b-r-no-password dispatch://INFRA-3585/spec#b-r-command" steps="implementer:pg"}
:::

:::plan_task{#prove-access needs="dispatch://INFRA-3585/artifact/plan-md#b-worker-binding dispatch://INFRA-3585/artifact/plan-md#b-database-reader dispatch://INFRA-3585/artifact/plan-md#b-pod-command" attests="dispatch://INFRA-3585/artifact/plan-md#b-worker-binding dispatch://INFRA-3585/artifact/plan-md#b-database-reader dispatch://INFRA-3585/artifact/plan-md#b-pod-command" serves="dispatch://INFRA-3585/spec#b-r-read dispatch://INFRA-3585/spec#b-r-no-password dispatch://INFRA-3585/spec#b-r-command" steps="tester+reviewer acceptance:owner"}
:::
