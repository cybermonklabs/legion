**Role record, `bc68c29a2693`: both audits are back, and one line must change before its pull request opens.** I had missed this in my own reading.

## Holds it: on a host's listener no role can be freed any more
- **The setup:** `ENVOY_LISTENER_ROLE=host`. Such a listener signs in as the user that its host's sessions share (`natsgrant.Host`). That user may not publish on `notifications.envoy.takeover.>`: the deny stands in `infra/core/testdata/default-render-main.golden`. `infra/host/listener.go` says of it: "keeps no role message, takes over no role".
- **The fault:** `recordFreedRoles` leaves out only an edge listener. On a host's listener it is set, and no record can store there.
  - A registration that gives a role up, and a release: `503` each time.
  - The reaper: `holdsConsumerGrant` is false, so it writes a record for each role, that fails, and the claim stays for good.
  - A claim over the former holder needs the record too, on `main` as here.
- **So** a role there stays with a session that is gone. On `main` the release and the reaper free it.
- **How sure:** read in the code and the grant, not run. INFRA-7055's architect wrote on 24 December that no stack renders a host user (`dispatch://INFRA-7057/comment/93266246-b1fb-4eb2-8108-78b3be56b9ee`), so no deployment is known to be hit. The setup is documented and supported, and the repair is small.
- **The repair:** `recordFreedRoles` is not set where `cfg.HostListener` is true. One row under `natsgrant.FamilyDeny(natsgrant.Host(…), natsgrant.FamilyGrantHost)`: a release answers as on `main`, and the reaper frees the role. The sentence "An edge listener writes no takeover record" in `docs/architecture.md` names a host's listener as well.

Nothing else holds it. The repair of the grant question is right: it comes before the mail list and the floor read, a refusal or no answer makes the pass ask once and record each role, and it fits #21718 and #20960. The structure audit approves.

## Smaller
- **A role name of more than about 3,900 bytes:** the record's subject then passes 4,032 bytes, so such a role can no longer be released or reaped. `main` can. It may go in this push if it is one line, since a record that can never store should not hold a role.
- **A right that is taken away within the ten minutes of a good answer:** the list stays, and the pass then asks for each further holder and is refused each time. Nothing is lost.
- **Tests:** the two tests of a pass that cannot learn what a holder left (`role_release_record_test.go:422-503`) can be one table. `givesBack` builds the same request as `releaseRoleThrough`.
- **Words:**
  - The refusal text in `session_delivery.go:1775` names two askers, and the reaper is now a third.
  - `docs/architecture.md:4670`: "only where" leaves out a hand-over that names the former session.
  - `ARCHITECTURE.md:3802`: "log an error" fits a refusal, not a question without an answer.

Send me the new head: I read only the difference. Then I need the open pull request, the tester's pass and `ci`, and I approve.
