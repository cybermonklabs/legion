# Reason-802 payloads

`reason_802_close_test.go` loads each payload here by name.

`newest-delivered.json` and `ambiguous-newest-generation.json` are the bytes that
`TestImportSelectsTheUniqueResultOfTheNewestEarlierGeneration`
(`packages/daemon/internal/daemon/reason_802_two_generation_test.go`) writes
at 5b3882c62032959d90631bbc26a92d2cf0206d37 with `LEGION_TEST_REASON802_GENERATIONS_WRITE=1`.
Each of their issue launches stands at `legion/LEGION-9633`.

`daemon-8247a797/` holds the same two payloads as the generator wrote them
at 8247a797fce9e49794c3ba8d6488cee10c16ca1f.
Daemons from #13801 (993265ea) until #19182 (9b48c93b) placed the issue launch of a run
with no branch at its task key, so these payloads put each launch at `default/default`.
No test reads them.
