:::plan_task{#env serves="dispatch://INFRA-4681/spec#b-r-ctx" steps="implementer"}
:::

:::plan_task{#membership serves="dispatch://INFRA-4681/spec#b-r-ctx dispatch://INFRA-4681/spec#b-r-docs" steps="implementer"}
:::

:::plan_task{#references serves="dispatch://INFRA-4681/spec#b-r-docs" steps="implementer tester+reviewer" merges="true"}
:::

:::plan_task{#operator-guide serves="dispatch://INFRA-4681/spec#b-r-ctx dispatch://INFRA-4681/spec#b-r-docs" steps="implementer"}
:::

:::plan_task{#service-notes serves="dispatch://INFRA-4681/spec#b-r-docs" steps="implementer"}
:::

:::plan_task{#bot-row serves="dispatch://INFRA-4681/spec#b-r-bot" steps="implementer tester+reviewer" merges="true"}
:::

:::plan_task{#config-check serves="dispatch://INFRA-4681/spec#b-r-ctx" needs="dispatch://INFRA-4681/artifact/plan-md#b-env dispatch://INFRA-4681/artifact/plan-md#b-membership" attests="dispatch://INFRA-4681/artifact/plan-md#b-env dispatch://INFRA-4681/artifact/plan-md#b-membership" steps="tester+reviewer"}
:::

:::plan_task{#linux-release serves="dispatch://INFRA-4681/spec#b-r-ctx dispatch://INFRA-4681/spec#b-r-slack dispatch://INFRA-4681/spec#b-r-docs" needs="dispatch://INFRA-4681/artifact/plan-md#b-config-check dispatch://INFRA-4681/artifact/plan-md#b-references dispatch://INFRA-4681/artifact/plan-md#b-operator-guide dispatch://INFRA-4681/artifact/plan-md#b-service-notes" attests="dispatch://INFRA-4681/artifact/plan-md#b-operator-guide dispatch://INFRA-4681/artifact/plan-md#b-service-notes" steps="tester+reviewer" merges="true"}
:::
