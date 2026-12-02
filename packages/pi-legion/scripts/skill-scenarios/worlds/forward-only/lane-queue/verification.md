# Verification

:::check{#c-list-rows surface="cli" run="bun test src/list.test.ts" when="before_merge" negative_control="Reversing the order of the list fails the test."}
Passes when a page starts at the requested offset and returns the rows in order.
:::
