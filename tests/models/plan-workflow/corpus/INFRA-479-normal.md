:::plan_task{#owner-settings steps="architect:owner"}
:::

:::plan_task{#l-workflows steps="implementer:lnames tester+reviewer:rw" merges="true"}
:::

:::plan_task{#l-daemon-renames steps="implementer:ld tester+reviewer" merges="true"}
:::

:::plan_task{#l-launcher-owners steps="implementer tester+reviewer" merges="true"}
:::

:::plan_task{#l-envoy-alias steps="implementer:env tester+reviewer" merges="true"}
:::

:::plan_task{#a-both-names steps="implementer:ai tester+reviewer:rai" merges="true"}
:::

:::plan_task{#apply-owners needs="dispatch://INFRA-479/artifact/plan-md#b-a-both-names dispatch://INFRA-479/artifact/plan-md#b-owner-settings" steps="architect:owner"}
:::

:::plan_task{#a-ctx-memory needs="dispatch://INFRA-479/artifact/plan-md#b-apply-owners" steps="implementer reviewer" merges="true"}
:::

:::plan_task{#a-worker-infra needs="dispatch://INFRA-479/artifact/plan-md#b-l-daemon-renames dispatch://INFRA-479/artifact/plan-md#b-l-launcher-owners" steps="implementer:ld reviewer" merges="true"}
:::

:::plan_task{#a-daemon-pin needs="dispatch://INFRA-479/artifact/plan-md#b-a-worker-infra" steps="implementer:ld tester+reviewer acceptance:owner" merges="true"}
:::

:::plan_task{#a-listener-alias needs="dispatch://INFRA-479/artifact/plan-md#b-l-envoy-alias" steps="implementer:env tester+reviewer acceptance:owner" merges="true"}
:::

:::plan_task{#transfer needs="dispatch://INFRA-479/artifact/plan-md#b-owner-settings dispatch://INFRA-479/artifact/plan-md#b-l-workflows dispatch://INFRA-479/artifact/plan-md#b-apply-owners dispatch://INFRA-479/artifact/plan-md#b-a-daemon-pin dispatch://INFRA-479/artifact/plan-md#b-a-listener-alias" steps="architect:owner"}
:::

:::plan_task{#l-cutover needs="dispatch://INFRA-479/artifact/plan-md#b-transfer" owner="architect" merges="true"}
:::

:::plan_task{#l-ci-images parent="dispatch://INFRA-479/artifact/plan-md#b-l-cutover" steps="implementer"}
:::

:::plan_task{#l-old-names parent="dispatch://INFRA-479/artifact/plan-md#b-l-cutover" steps="implementer:lnames"}
:::

:::plan_task{#l-cutover-verify parent="dispatch://INFRA-479/artifact/plan-md#b-l-cutover" needs="dispatch://INFRA-479/artifact/plan-md#b-l-ci-images dispatch://INFRA-479/artifact/plan-md#b-l-old-names" attests="dispatch://INFRA-479/artifact/plan-md#b-l-ci-images dispatch://INFRA-479/artifact/plan-md#b-l-old-names" steps="tester+reviewer:rw"}
:::

:::plan_task{#l-release-check needs="dispatch://INFRA-479/artifact/plan-md#b-l-cutover" steps="architect:owner"}
:::

:::plan_task{#a-cutover needs="dispatch://INFRA-479/artifact/plan-md#b-l-release-check" owner="architect" merges="true"}
:::

:::plan_task{#a-scan parent="dispatch://INFRA-479/artifact/plan-md#b-a-cutover" steps="implementer:ai"}
:::

:::plan_task{#a-pins parent="dispatch://INFRA-479/artifact/plan-md#b-a-cutover" steps="implementer"}
:::

:::plan_task{#a-plugin parent="dispatch://INFRA-479/artifact/plan-md#b-a-cutover" steps="implementer"}
:::

:::plan_task{#a-text parent="dispatch://INFRA-479/artifact/plan-md#b-a-cutover" steps="implementer"}
:::

:::plan_task{#a-verify parent="dispatch://INFRA-479/artifact/plan-md#b-a-cutover" needs="dispatch://INFRA-479/artifact/plan-md#b-a-scan dispatch://INFRA-479/artifact/plan-md#b-a-pins dispatch://INFRA-479/artifact/plan-md#b-a-plugin dispatch://INFRA-479/artifact/plan-md#b-a-text" attests="dispatch://INFRA-479/artifact/plan-md#b-a-scan dispatch://INFRA-479/artifact/plan-md#b-a-pins dispatch://INFRA-479/artifact/plan-md#b-a-plugin dispatch://INFRA-479/artifact/plan-md#b-a-text" steps="tester+reviewer:rai acceptance:owner"}
:::
