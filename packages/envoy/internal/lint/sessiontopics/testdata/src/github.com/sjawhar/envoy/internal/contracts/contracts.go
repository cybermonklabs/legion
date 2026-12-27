package contracts

const AgentTopicPrefix = "notifications.agent."

func AgentSubject(project, id string) string { return AgentTopicPrefix + project + "." + id }
func LegacyAgentSubject(id string) string    { return AgentTopicPrefix + id }

const RoleTopicPrefix = "notifications.role."

func LegacyDispatchIssueSubject(key, eventType string) string { return "" }
func AgentSendEnvelope(session string) string                 { return session }
