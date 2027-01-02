# v-forward-count: fault controls

Each fault has its own patch to the test's fixtures and fails its own unlabelled matcher of the Bun test `scripts/forward-count/forward-count.test.ts > collect and resolve with local readers > v-forward-count: task returns, mixed causes, last pass and unread project`.

- 1: 1.patch; the steps route hides the seeded task "own", so the task keys toEqual fails with the expected key "own" missing.
- 2: 2.patch; the mixed return's reason loses its failed required check, so the mixed row toMatchObject fails: the expected ci cause "established" and class "mixed" are missing, and the received row has causes [] and class "against-R23".
- 3: 3.patch; the issue listing of BLIND answers an empty list, so the BLIND summary toContain fails: Expected to contain "unknown: BLIND 2026-11-20", and the received summary says "unknown: none".
- Build-service runs of //packages/pi-legion:bun_test_plugin at infra-3570/fc-expect 80aedaaaec87 (forward-count.test.ts blob e80b290da658), with --nocache_test_results; each run record binds the commit it ran:
  - treatment 20270102T105814Z-80aedaaaec87-0988 at 80aedaaaec87: exit 0, the named case passes, target PASSED, no Expect matches; artifacts sha256 0d2e4c37ac9e7e22c8e85736f9da6b572fafa0eb54fd8c7227f40fc1a8f42eb6.
  - control 1 20270102T105814Z-be235a1acb1b-89e2 at be235a1acb1b (infra-3570/fc-expect-c1): exit 3, fails at "AssertionError: expect(received).toEqual(expected)" with "own" missing; artifacts sha256 6db1dc2f002634d195cd00f05e647a2e5742a9ff4683977b7deadbf6f9ef2de0.
  - control 2 20270102T105814Z-3a98c10c90e5-263d at 3a98c10c90e5 (infra-3570/fc-expect-c2): exit 3, fails at "AssertionError: expect(received).toMatchObject(expected)" with received causes [] and class "against-R23"; artifacts sha256 440a0ccc030363a394a3ad6693692650e4a3f924714c0e5db6f3fa2df170bd41.
  - control 3 20270102T105814Z-77c56aeeb5e9-ab23 at 77c56aeeb5e9 (infra-3570/fc-expect-c3): exit 3, fails at "AssertionError: expect(received).toContain(expected)" with "unknown: BLIND 2026-11-20" missing and "unknown: none" received; artifacts sha256 636fcdb2c119359992ff4a0d83dbe135d1be19fec53ba02fbf72d37b6c42cf3c.
