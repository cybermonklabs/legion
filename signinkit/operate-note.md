For operate.md, with the two settings (INFRA-9351 plan v12, login page v84):
- A stack sets ENVOY_LOGIN_PROGRAM_GOOGLE_PROJECTS and ENVOY_LOGIN_PROGRAM_AGENT_ACCOUNTS only once Cipher's own part is off at each copy.
- If somebody switches Cipher's part on again before the new keys, programs are out until it is off.

Two small points on #22155, for its next push if a review asks for one, else for the next change of these files:
- nativeclient/newer.go, NewerCopy: "this call shortens no pause" -> "no such pause". It can cut short the wait that an answer names for the mail alone. The pull request's body says so already.
- presence/newer.go, NewerProcess: a record that expires between the listing and its read gives an Outage. readSession lists again first. It costs one heartbeat without a word.

INFRA-9351's spec v116, S1 (approved; its architect, 2 January 04:35Z), for the change that ends the old path:
- A session whose newest recorded change leads to legacy never gets native by itself.
- It has to hold in Admit too, not only in newSessionsPath (internal/cipher/sessionpath/store.go). Else Tell answers native with not_moved and Admit stores native.
- V1's case in sessionpath/store_test.go, lines 603 to 614, says the opposite today and changes with it.
- An actor that was moved back and whose row has lapsed gets legacy by the request "from":"none" first. It is moved only after its program has asked for a token again. Else program_too_old, and its id is used up.
