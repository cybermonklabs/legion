# Verification

:::check{#c-list-rows surface="cli" run="bun test src/list.test.ts" when="before_merge" negative_control="Returning the whole list fails the test."}
Passes when the list returns one page at the requested limit, with the rows in order (R1).
:::
