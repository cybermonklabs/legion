fix(dispatch): the size limit of a browser edit, after its review (INFRA-7364)

- An edit that makes a document render again is held to the size of the text that it leaves.
- Each edit that waits is looked at once when another edit is refused.
- The store of a refusal asks for the same access as the store of an edit. A refusal that follows
  from another one is stored only after that one.
- More of what an edit brings and the text does not show is counted.
- A message that needs too much work takes out an older edit that waits only where it repeats
  all of that edit.
- The Plan and Verification tabs say when an edit is not confirmed after 30 seconds.
- The page of kept edits says why an edit that was applied again was refused, and a tab counts an
  edit as kept where another tab kept it.
- A deletion asks for the clocks of the clients that it names alone.

Omp-Session: 01a2c09a-68b8-71e6-b718-24508eef5626
Legion-Role: implementer
