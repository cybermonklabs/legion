package listenerwire

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/httpoutage"
)

const MaxSessionQueryIDs = 200

const FaultStatus = http.StatusInternalServerError

func Outage(status int) bool {
	return httpoutage.Is(status) && status != FaultStatus
}

type SessionState string

type RoleState string

type TmuxPlace struct {
	Socket      string `json:"socket"`
	ServerPID   string `json:"server_pid"`
	SessionName string `json:"session_name"`
	WindowID    string `json:"window_id"`
	WindowIndex int    `json:"window_index"`
	WindowName  string `json:"window_name"`
	PaneID      string `json:"pane_id"`
	PaneIndex   int    `json:"pane_index"`
	Layout      string `json:"layout,omitempty"`
	Zoomed      bool   `json:"zoomed"`
}

type APIError struct {
	Code     string   `json:"code,omitempty"`
	Error    string   `json:"error"`
	Expected []string `json:"expected,omitempty"`
}

type SenderRateLimited struct {
	Error             string `json:"error"`
	Reason            string `json:"reason"`
	RetryAfterSeconds int    `json:"retry_after_seconds"`
	MessagesPerMinute int    `json:"messages_per_minute"`
	Burst             int    `json:"burst"`
}

const PublishDeniedPrefix = "envoy: the message bus denied the publish under this listener's own permissions"

const CodeMaybeStored = "maybe_stored"

const CodeIdentityUnchecked = "identity_unchecked"

const CodeHandoverUnrecorded = "handover_unrecorded"

const CodeRoleClaimNotWritten = "role_claim_not_written"

const CodeRoleNotKept = "role_not_kept"

const CodeMalformedRecord = "malformed_record"

const (
	ReadsHeader   = "Envoy-Reads"
	ReadsKeyTaken = "key-taken"
)

type EdgeRefusal struct {
	Error    string   `json:"error"`
	Reason   string   `json:"reason"`
	Refused  []string `json:"refused,omitempty"`
	Expected []string `json:"expected,omitempty"`
}

type MessageBody struct {
	Source         string          `json:"source,omitempty"`
	SourceSession  string          `json:"source_session,omitempty"`
	Message        string          `json:"message,omitempty"`
	Payload        *string         `json:"payload,omitempty"`
	IdempotencyKey string          `json:"idempotency_key,omitempty"`
	DedupeKey      string          `json:"dedupe_key,omitempty"`
	InReplyTo      *string         `json:"in_reply_to,omitempty"`
	Supersedes     *string         `json:"supersedes,omitempty"`
	Urgency        *string         `json:"urgency,omitempty"`
	ExpectsReply   json.RawMessage `json:"expects_reply,omitempty"`
	ExpiresAt      *int64          `json:"expires_at,omitempty"`
	Handoff        *bool           `json:"handoff,omitempty"`
}

type SendRequest struct {
	MessageBody
	TargetSession string `json:"target_session,omitempty"`
	ConnectedOnly bool   `json:"connected_only,omitempty"`
	Role          string `json:"role,omitempty"`
	KeepFor       string `json:"keep_for,omitempty"`
}

type PublishRequest struct {
	MessageBody
	Topic         string        `json:"topic,omitempty"`
	Keep          *bool         `json:"keep,omitempty"`
	ConnectedOnly bool          `json:"connected_only,omitempty"`
	KeepFor       string        `json:"keep_for,omitempty"`
	DispatchPost  *DispatchPost `json:"dispatch_post,omitempty"`
}

const (
	DispatchPostComment = "comment"
	DispatchPostMessage = "message"
)

type DispatchPost struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type SendResponse struct {
	Envelope
	ExpectsReply   json.RawMessage `json:"expects_reply,omitempty"`
	Recipient      string          `json:"recipient"`
	RecipientState SessionState    `json:"recipient_state,omitempty"`
	State          string          `json:"state"`
	LastSeen       int64           `json:"last_seen,omitempty"`
	Duplicate      bool            `json:"duplicate,omitempty"`
}

type KeptSendResponse struct {
	Envelope
	ExpectsReply json.RawMessage `json:"expects_reply,omitempty"`
	Recipient    string          `json:"recipient"`
	Holder       string          `json:"holder,omitempty"`
	Kept         bool            `json:"kept"`
	KeptUntil    int64           `json:"kept_until"`
	Duplicate    bool            `json:"duplicate,omitempty"`
}

type NoLiveSessionRefusal struct {
	Error    string       `json:"error"`
	State    SessionState `json:"state"`
	LastSeen int64        `json:"last_seen,omitempty"`
	Handoff  bool         `json:"handoff,omitempty"`
}

type PublishResponse struct {
	Envelope
	ExpectsReply        json.RawMessage `json:"expects_reply,omitempty"`
	Holder              string          `json:"holder,omitempty"`
	HolderState         SessionState    `json:"holder_state,omitempty"`
	Kept                bool            `json:"kept,omitempty"`
	KeptReason          RoleState       `json:"kept_reason,omitempty"`
	Recipient           string          `json:"recipient,omitempty"`
	KeptUntil           int64           `json:"kept_until,omitempty"`
	LastSeen            *int64          `json:"last_seen,omitempty"`
	Recipients          *int            `json:"recipients,omitempty"`
	RecipientsConnected *int            `json:"recipients_connected,omitempty"`
	Duplicate           bool            `json:"duplicate,omitempty"`
	Warnings            []string        `json:"warnings,omitempty"`
}

type SessionInfo struct {
	SessionID        string       `json:"session_id"`
	State            SessionState `json:"state"`
	MachineID        string       `json:"machine_id"`
	Host             string       `json:"host"`
	MachineLabel     string       `json:"machine_label,omitempty"`
	TmuxPlace        *TmuxPlace   `json:"tmux_place,omitempty"`
	Dir              string       `json:"dir"`
	Port             int          `json:"port"`
	Title            string       `json:"title"`
	Capabilities     []string     `json:"capabilities"`
	SelfSubscribed   bool         `json:"self_subscribed"`
	Topics           []string     `json:"topics"`
	Roles            []string     `json:"roles"`
	UpdatedAt        int64        `json:"updated_at"`
	LastSeen         int64        `json:"last_seen"`
	Plugin           string       `json:"plugin,omitempty"`
	PluginVersion    string       `json:"plugin_version,omitempty"`
	Delivery         string       `json:"delivery"`
	ClientInstanceID string       `json:"client_instance_id,omitempty"`
}

type StoppedSessionInfo struct {
	SessionID    string   `json:"session_id"`
	State        string   `json:"state"`
	LastSeen     int64    `json:"last_seen"`
	Title        string   `json:"title"`
	Capabilities []string `json:"capabilities"`
	Topics       []string `json:"topics"`
}

const LiveMoveRegistrationView = "live-move-registration"

type LiveMoveRegistration struct {
	SessionID             string `json:"session_id"`
	KeyThumbprint         string `json:"key_thumbprint,omitempty"`
	ProofHash             string `json:"proof_hash,omitempty"`
	RegistrationPrincipal string `json:"registration_principal,omitempty"`
}

const StoppedMoveOwnerView = "stopped-move-owner"

type StoppedMoveOwner struct {
	SessionID   string `json:"session_id"`
	Person      string `json:"person,omitempty"`
	NonPerson   bool   `json:"non_person,omitempty"`
	Unsupported bool   `json:"unsupported,omitempty"`
}

type SessionRegistration struct {
	SessionID        string       `json:"session_id"`
	State            SessionState `json:"state"`
	LastSeen         int64        `json:"last_seen"`
	UpdatedAt        int64        `json:"updated_at"`
	ClientInstanceID string       `json:"client_instance_id,omitempty"`
}

type DeleteSessionResponse struct {
	Deleted *bool  `json:"deleted"`
	Reason  string `json:"reason,omitempty"`
}

type SessionSuccessors struct {
	SessionID   string   `json:"session_id"`
	Principal   string   `json:"principal"`
	Successors  []string `json:"successors"`
	ReadPending bool     `json:"read_pending,omitempty"`
}

type Interest struct {
	SessionID string   `json:"session_id"`
	MachineID string   `json:"machine_id"`
	Dir       string   `json:"dir"`
	Topics    []string `json:"topics"`
	UpdatedAt int64    `json:"updated_at"`
	Stopped   bool     `json:"stopped,omitempty"`
}

type InterestRow struct {
	Interest
	LastSeen int64 `json:"last_seen,omitempty"`
}

type SubscribeRequest struct {
	SessionID         string             `json:"session_id,omitempty"`
	Dir               string             `json:"dir,omitempty"`
	RegistrationProof string             `json:"registration_proof,omitempty"`
	Topics            []string           `json:"topics"`
	Port              int                `json:"port,omitempty"`
	Title             string             `json:"title,omitempty"`
	Capabilities      []string           `json:"capabilities"`
	SelfSubscribed    bool               `json:"self_subscribed,omitempty"`
	Host              string             `json:"host,omitempty"`
	MachineLabel      string             `json:"machine_label,omitempty"`
	TmuxPlace         *TmuxPlace         `json:"tmux_place,omitempty"`
	Plugin            string             `json:"plugin,omitempty"`
	PluginVersion     string             `json:"plugin_version,omitempty"`
	ClientInstanceID  string             `json:"client_instance_id,omitempty"`
	Delivery          *SubscribeDelivery `json:"delivery,omitempty"`
	HolderEpochs      map[string]uint64  `json:"holder_epochs,omitempty"`
}

type SubscribeDelivery struct {
	Consumer bool             `json:"consumer,omitempty"`
	Epoch    string           `json:"epoch,omitempty"`
	Resume   *SubscribeResume `json:"resume,omitempty"`
}

type SubscribeResume struct {
	StreamID string  `json:"stream_id,omitempty"`
	Seq      *uint64 `json:"seq,omitempty"`
}

type SubscribeResponse struct {
	Interest
	Warnings                  []string            `json:"warnings,omitempty"`
	Delivery                  *DeliveryAnswer     `json:"delivery,omitempty"`
	RoleRefusals              []RoleEffectRefusal `json:"role_refusals,omitempty"`
	SubagentDirect            bool                `json:"subagent_direct,omitempty"`
	RegistrationProof         string              `json:"registration_proof,omitempty"`
	RegistrationProofRevision *uint64             `json:"registration_proof_revision,string,omitempty"`
	RegistrationProofBucket   string              `json:"registration_proof_bucket,omitempty"`
}

type RoleEffectRefusal struct {
	Role   string `json:"role"`
	Reason string `json:"reason"`
}

const RoleEffectSuperseded = "superseded"

type DeliveryAnswer struct {
	Mode          string `json:"mode"`
	Subject       string `json:"subject,omitempty"`
	StreamID      string `json:"stream_id,omitempty"`
	Gap           *bool  `json:"gap,omitempty"`
	ConsumerStart uint64 `json:"consumer_start,omitempty"`
}

type DeliveryRefusal struct {
	Error  string `json:"error"`
	Reason string `json:"reason"`
}

type UnsubscribeRequest struct {
	SessionID        string            `json:"session_id,omitempty"`
	Topics           []string          `json:"topics,omitempty"`
	ClientInstanceID string            `json:"client_instance_id,omitempty"`
	HolderEpochs     map[string]uint64 `json:"holder_epochs,omitempty"`
}

type UnsubscribeResponse struct {
	Removed      []string            `json:"removed"`
	RoleRefusals []RoleEffectRefusal `json:"role_refusals,omitempty"`
}

type RoleHolder struct {
	Capabilities     []string     `json:"capabilities"`
	ClaimRevision    uint64       `json:"claim_revision"`
	ClaimedAt        int64        `json:"claimed_at,omitempty"`
	ClientInstanceID string       `json:"client_instance_id,omitempty"`
	Dir              string       `json:"dir"`
	HandedBack       bool         `json:"handed_back,omitempty"`
	Holder           string       `json:"holder"`
	HolderEpoch      uint64       `json:"holder_epoch,omitempty"`
	HolderState      SessionState `json:"holder_state"`
	Host             string       `json:"host"`
	LastSeen         *int64       `json:"last_seen"`
	MachineID        string       `json:"machine_id"`
	Role             string       `json:"role"`
	Title            string       `json:"title"`
}

type RoleRefusal struct {
	Code             string       `json:"code,omitempty"`
	Error            string       `json:"error"`
	Reason           RoleState    `json:"reason"`
	Holder           string       `json:"holder,omitempty"`
	HolderEpoch      uint64       `json:"holder_epoch,omitempty"`
	HolderState      SessionState `json:"holder_state,omitempty"`
	ClientInstanceID string       `json:"client_instance_id,omitempty"`
	HandedBack       bool         `json:"handed_back,omitempty"`
	ClaimRevision    uint64       `json:"claim_revision"`
	ClaimedAt        int64        `json:"claimed_at,omitempty"`
	LastSeen         *int64       `json:"last_seen,omitempty"`
	ClaimReleased    *bool        `json:"claim_released,omitempty"`
	Answering        bool         `json:"answering,omitempty"`
}

type RoleSendFailure struct {
	Error     string `json:"error"`
	Reason    string `json:"reason"`
	EventID   string `json:"event_id"`
	DedupeKey string `json:"dedupe_key"`
	Holder    string `json:"holder"`
	Attempts  int    `json:"attempts"`
}

type CapabilityRefusal struct {
	Error  string `json:"error"`
	Reason string `json:"reason"`
	Holder string `json:"holder"`
}

type LegionAgentEntry struct {
	SessionID     string `json:"session_id"`
	LegionProject string `json:"legion_project"`
	Issue         string `json:"issue"`
	Role          string `json:"role"`
	RoleToken     string `json:"role_token"`
	Title         string `json:"title"`
	Harness       string `json:"harness"`
	StartedAt     string `json:"started_at"`
	RecordedAt    string `json:"recorded_at,omitempty"`
}

type LegionAgent struct {
	LegionAgentEntry
	ReplacedBy *string `json:"replaced_by"`
	ReplacedAt *string `json:"replaced_at"`
}

type LegionAgentAnswer struct {
	LegionAgent
	Live      bool `json:"live"`
	Answering bool `json:"answering"`
}

type LegionAgentList struct {
	Entries []LegionAgentAnswer `json:"entries"`
}

type LegionRoleAgentList struct {
	LegionAgentList
	Answering bool `json:"answering"`
}

type LegionAgentBatch struct {
	Entries []LegionAgentEntry `json:"entries"`
}

type LegionProjectRequest struct {
	Answering *bool  `json:"answering,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

type LegionProject struct {
	Answering bool   `json:"answering"`
	UpdatedAt string `json:"updated_at"`
}

type LegionHandoff struct {
	OriginalTopic string   `json:"original_topic"`
	TargetSession string   `json:"target_session"`
	RoleToken     string   `json:"role_token"`
	Project       string   `json:"project"`
	Envelope      Envelope `json:"envelope"`
}

func LegionHandoffSubject(project, session string) string {
	return "notifications.legion." + project + ".agents." + session
}

const (
	HealthStarting  = "starting"
	HealthNotReady  = "not_ready"
	HealthHealthy   = "healthy"
	HealthDegraded  = "degraded"
	HealthUnhealthy = "unhealthy"
	HealthWaiting   = "waiting"
)

type Health struct {
	Bucket               string   `json:"bucket,omitempty"`
	CICache              string   `json:"ci_cache,omitempty"`
	ConsumerNames        string   `json:"consumer_names,omitempty"`
	ConsumerNamesUnknown string   `json:"consumer_names_unknown,omitempty"`
	Cutover              *string  `json:"cutover,omitempty"`
	Error                string   `json:"error,omitempty"`
	Google               *bool    `json:"google"`
	Key                  string   `json:"key,omitempty"`
	MissingBuckets       []string `json:"missing_buckets,omitempty"`
	*DurableLag
	OIDC            *bool            `json:"oidc"`
	Reason          string           `json:"reason,omitempty"`
	RoleClaimRepair *RoleClaimRepair `json:"role_claim_repair,omitempty"`
	*SessionCache
	Status string `json:"status"`
}

type DurableLag struct {
	NumAckPending int    `json:"num_ack_pending"`
	NumPending    uint64 `json:"num_pending"`
}

type SessionCache struct {
	SessionCacheReady  bool   `json:"session_cache_ready"`
	SessionCacheSize   int    `json:"session_cache_size"`
	SessionGoneHorizon string `json:"session_gone_horizon"`
	SessionMaxAge      string `json:"session_max_age"`
	SessionWatchError  string `json:"session_watch_error"`
}

type RoleClaimRepair struct {
	CompletedAt  *string  `json:"completed_at"`
	AgeSeconds   *float64 `json:"age_seconds"`
	BoundSeconds float64  `json:"bound_seconds"`
	PutBack      int      `json:"put_back"`
	TookOut      int      `json:"took_out"`
}
