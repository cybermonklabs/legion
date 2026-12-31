package model

import wireevents "github.com/cybermonklabs/legion/packages/envoy/dispatchwire/events"

// GitHubRepositoryInvalidated binds github_repository.invalidated writers and readers to its payload type.
var GitHubRepositoryInvalidated = declareEventPayload[wireevents.GitHubRepositoryInvalidatedEventPayload](wireevents.GitHubRepositoryInvalidatedEvent)
