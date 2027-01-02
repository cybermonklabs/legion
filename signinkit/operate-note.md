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

Reviewer's points on #22411 (message 9727d4b5ae749910db1be7e95a985559, 2 January 05:04Z), for the change that sets envoy-login's two settings. 2 and 3 are conditions for it:
1. decideProgram drops `placed`: refuse with noAccount, as decideService does, where the layout has no account for programs.
2. check() only counts AgentAccounts. The setting has to refuse an entry that it cannot read (wrong or empty Kind), and a project id likewise.
3. envoy-login has to set Deps.Ended and Deps.Label, or the start has to refuse programs without them.
4. The row "Google's other spelling of its issuer" runs on a stand-in verifier; the real one refuses that spelling before the name is made.
INFRA-9351's S1 rule is the first implementer's, not mine (architect, 04:36Z).

From INFRA-9351's implementer (2bed521aff2b543cb410b41a68a48762, 2 January 05:16Z), for the pull request of the two settings:
- Deps.Ended is filled only where the cut is on (BROKER_NATS_SERVER_NAMES). With ENVOY_LOGIN_WITHOUT_CUT=true it stays nil, and natscallout.Start then refuses programs without naming a setting. The pull request refuses that combination itself, by the names of both settings.
- They write when legion/INFRA-9351.login-judge-program has its first push and again when it is on main.

Reviewer's two smaller points on #22492 (review 6588341088, 2 January 05:39Z), for the next change of these tests, so the pull request of the two settings:
- layout_native_live_test.go, the loop at line 300 can call drain too.
- A "no responders" that crosses to another login would not show in the last part, since drain skips it.

Ten stored faults of natscallout did not apply on main at 48869ea394cd (2 January 05:33Z), none of them mine. Tell INFRA-9351's implementer with the next message.
