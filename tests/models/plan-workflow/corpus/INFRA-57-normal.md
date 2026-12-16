:::plan_task{#rule merges="true" steps="implementer tester+reviewer"}
:::

:::plan_task{#release owner="architect"}
:::

:::plan_task{#r-component parent="dispatch://INFRA-57/artifact/plan-md#b-release" merges="true" steps="planner implementer tester+reviewer"}
:::

:::plan_task{#r-server parent="dispatch://INFRA-57/artifact/plan-md#b-release" owner="architect" merges="true"}
:::

:::plan_task{#s-rig parent="dispatch://INFRA-57/artifact/plan-md#b-r-server" steps="implementer reviewer"}
:::

:::plan_task{#s-delivery parent="dispatch://INFRA-57/artifact/plan-md#b-r-server" needs="dispatch://INFRA-57/artifact/plan-md#b-s-rig" steps="implementer reviewer"}
:::

:::plan_task{#s-stream parent="dispatch://INFRA-57/artifact/plan-md#b-r-server" needs="dispatch://INFRA-57/artifact/plan-md#b-s-rig" steps="implementer reviewer"}
:::

:::plan_task{#s-docs parent="dispatch://INFRA-57/artifact/plan-md#b-r-server" needs="dispatch://INFRA-57/artifact/plan-md#b-s-rig" steps="planner implementer reviewer"}
:::

:::plan_task{#s-loops parent="dispatch://INFRA-57/artifact/plan-md#b-r-server" needs="dispatch://INFRA-57/artifact/plan-md#b-s-rig" steps="implementer reviewer"}
:::

:::plan_task{#s-twobuilds parent="dispatch://INFRA-57/artifact/plan-md#b-r-server" needs="dispatch://INFRA-57/artifact/plan-md#b-s-rig" owner="architect"}
:::

:::plan_task{#tb-server parent="dispatch://INFRA-57/artifact/plan-md#b-s-twobuilds" steps="implementer reviewer"}
:::

:::plan_task{#tb-web parent="dispatch://INFRA-57/artifact/plan-md#b-s-twobuilds" steps="implementer reviewer"}
:::

:::plan_task{#tb-test parent="dispatch://INFRA-57/artifact/plan-md#b-s-twobuilds" needs="dispatch://INFRA-57/artifact/plan-md#b-tb-server dispatch://INFRA-57/artifact/plan-md#b-tb-web" steps="tester+reviewer:release-rev"}
:::

:::plan_task{#s-test parent="dispatch://INFRA-57/artifact/plan-md#b-r-server" needs="dispatch://INFRA-57/artifact/plan-md#b-s-delivery dispatch://INFRA-57/artifact/plan-md#b-s-stream dispatch://INFRA-57/artifact/plan-md#b-s-docs dispatch://INFRA-57/artifact/plan-md#b-s-loops dispatch://INFRA-57/artifact/plan-md#b-s-twobuilds" steps="tester+reviewer:release-rev"}
:::

:::plan_task{#r-measure parent="dispatch://INFRA-57/artifact/plan-md#b-release" merges="true" steps="implementer tester+reviewer"}
:::

:::plan_task{#r-ci-gate parent="dispatch://INFRA-57/artifact/plan-md#b-release" needs="dispatch://INFRA-57/artifact/plan-md#b-r-server" merges="true" steps="implementer reviewer"}
:::

:::plan_task{#r-rollout parent="dispatch://INFRA-57/artifact/plan-md#b-release" needs="dispatch://INFRA-57/artifact/plan-md#b-r-component dispatch://INFRA-57/artifact/plan-md#b-r-server dispatch://INFRA-57/artifact/plan-md#b-r-measure" merges="true" steps="implementer:rollout tester+reviewer"}
:::

:::plan_task{#r-replicas parent="dispatch://INFRA-57/artifact/plan-md#b-release" needs="dispatch://INFRA-57/artifact/plan-md#b-r-rollout" merges="true" steps="implementer:rollout reviewer"}
:::

:::plan_task{#r-measured parent="dispatch://INFRA-57/artifact/plan-md#b-release" needs="dispatch://INFRA-57/artifact/plan-md#b-r-replicas" merges="true" steps="implementer:rollout tester"}
:::

:::plan_task{#mover owner="architect"}
:::

:::plan_task{#m-upstream parent="dispatch://INFRA-57/artifact/plan-md#b-mover" merges="true" steps="implementer reviewer"}
:::

:::plan_task{#m-mover parent="dispatch://INFRA-57/artifact/plan-md#b-mover" merges="true" steps="planner implementer:mover tester+reviewer:mover-rev"}
:::

:::plan_task{#m-verify parent="dispatch://INFRA-57/artifact/plan-md#b-mover" needs="dispatch://INFRA-57/artifact/plan-md#b-m-mover dispatch://INFRA-57/artifact/plan-md#b-m-upstream" merges="true" steps="implementer:mover tester+reviewer:mover-rev"}
:::

:::plan_task{#arm needs="dispatch://INFRA-57/artifact/plan-md#b-release dispatch://INFRA-57/artifact/plan-md#b-mover" merges="true" steps="implementer reviewer acceptance:owner"}
:::

:::plan_task{#e2e needs="dispatch://INFRA-57/artifact/plan-md#b-arm dispatch://INFRA-57/artifact/plan-md#b-rule" steps="implementer tester+reviewer acceptance:owner"}
:::
