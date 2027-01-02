package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerReadsSessionAnswers reads the answers of one agent, by the access that the statement itself is given. An agent's login
// can hold back the words of a limited member, and a limited member's request finds nobody else in people. The rule
// answers the items and the cursor alone, and not who is limited.
const OwnerReadsSessionAnswers ownerrule.Rule = "list an agent's answers without the words that its login holds back"
