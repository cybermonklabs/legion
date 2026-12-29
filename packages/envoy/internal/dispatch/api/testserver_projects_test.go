package api

type projectsTestOptions struct {
	admins                   []string
	accessAccounts           []ServiceSubject
	privacyStores            PrivacyStores
	projectRepositoryReaders []ServiceSubject
	sessionMoveConsumers     []ServiceSubject
	exclusionRosterReaders   map[string]string
	passkeyLinksAvailable    bool
}

func projectsTestInput(options projectsTestOptions) ProjectsDepsInput {
	return ProjectsDepsInput{
		Admins:                   options.admins,
		AccessAccounts:           options.accessAccounts,
		PrivacyStores:            options.privacyStores,
		ProjectRepositoryReaders: options.projectRepositoryReaders,
		SessionMoveConsumers:     options.sessionMoveConsumers,
		ExclusionRosterReaders:   options.exclusionRosterReaders,
		PasskeyLinksAvailable:    options.passkeyLinksAvailable,
	}
}
