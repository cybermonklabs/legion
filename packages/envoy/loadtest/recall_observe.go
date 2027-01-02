package main

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"strings"
	"time"
)

type recallObserveBounds struct {
	StagingBuild        campaignDuration `json:"staging_build"`
	Transfer            campaignDuration `json:"transfer"`
	Readiness           campaignDuration `json:"readiness"`
	Work                campaignDuration `json:"observation_work"`
	CooperativeStop     campaignDuration `json:"cooperative_stop"`
	Escalation          campaignDuration `json:"escalation"`
	BackendConfirmation campaignDuration `json:"backend_confirmation"`
	TerminalPersistence campaignDuration `json:"terminal_persistence"`
	Collection          campaignDuration `json:"collection"`
	Cleanup             campaignDuration `json:"cleanup"`
}

var recallObserveIntervalNames = []string{"staging_build", "transfer", "readiness", "observation_work", "cooperative_stop", "escalation", "backend_confirmation", "terminal_persistence", "collection", "cleanup"}

func defaultRecallObserveBounds() recallObserveBounds {
	return recallObserveBounds{
		StagingBuild: campaignDuration(30 * time.Minute), Transfer: campaignDuration(30 * time.Minute),
		Readiness: campaignDuration(30 * time.Minute), Work: campaignDuration(time.Hour),
		CooperativeStop: campaignDuration(2 * time.Minute), Escalation: campaignDuration(time.Minute),
		BackendConfirmation: campaignDuration(5 * time.Minute), TerminalPersistence: campaignDuration(time.Minute),
		Collection: campaignDuration(15 * time.Minute), Cleanup: campaignDuration(3 * time.Minute),
	}
}

func (b recallObserveBounds) values() map[string]campaignDuration {
	return map[string]campaignDuration{
		"staging_build": b.StagingBuild, "transfer": b.Transfer, "readiness": b.Readiness,
		"observation_work": b.Work, "cooperative_stop": b.CooperativeStop, "escalation": b.Escalation,
		"backend_confirmation": b.BackendConfirmation, "terminal_persistence": b.TerminalPersistence,
		"collection": b.Collection, "cleanup": b.Cleanup,
	}
}

func (b recallObserveBounds) total() time.Duration {
	var total time.Duration
	for _, value := range b.values() {
		total += time.Duration(value)
	}
	return total
}

type recallObserveInstance struct {
	Name       string `json:"name"`
	Address    string `json:"address"`
	Secret     string `json:"secret"`
	Tier       string `json:"tier"`
	Edition    string `json:"edition"`
	DiskType   string `json:"dataDiskType"`
	DiskGB     int64  `json:"dataDiskSizeGb"`
	IOPS       int64  `json:"dataDiskProvisionedIops"`
	Throughput int64  `json:"dataDiskProvisionedThroughput"`
	DataCache  bool   `json:"dataCacheEnabled"`
}

type recallObserveRequest struct {
	Schema            string                `json:"schema"`
	Attempt           string                `json:"attempt"`
	ClaimUID          string                `json:"claim_uid"`
	Namespace         string                `json:"namespace"`
	Image             string                `json:"image"`
	GOARCH            string                `json:"goarch"`
	Repo              string                `json:"repo"`
	Command           string                `json:"command"`
	Inputs            []string              `json:"inputs"`
	BuildLock         string                `json:"build_lock"`
	Head              string                `json:"head"`
	Main              string                `json:"main"`
	ContentVersion    string                `json:"content_version"`
	FileVersion       string                `json:"file_version"`
	SourceFiles       map[string]string     `json:"source_files"`
	Stage             string                `json:"stage"`
	BinarySHA256      string                `json:"binary_sha256"`
	Instance          recallObserveInstance `json:"instance"`
	ProductionAddress string                `json:"production_address"`
	InstancePrefix    string                `json:"instance_prefix"`
	NeighbourPrefix   string                `json:"neighbour_prefix"`
	FrozenAt          time.Time             `json:"frozen_at"`
	ApprovedUntil     time.Time             `json:"approved_until"`
	Cache             string                `json:"cache"`
	ClaimBytes        int64                 `json:"claim_bytes"`
	EvidenceBytes     int64                 `json:"evidence_bytes"`
	StorageClass      string                `json:"storage_class"`
	ClusterSh         string                `json:"cluster_sh"`
	Loadgen           string                `json:"loadgen"`
	Values            map[string]string     `json:"values"`
	InputSHA256       map[string]string     `json:"input_sha256"`
	Bounds            recallObserveBounds   `json:"bounds"`
	Seconds           map[string]float64    `json:"seconds"`
}

func (r recallObserveRequest) claim() string { return r.Attempt + "-evidence" }
func (r recallObserveRequest) job() string   { return r.Attempt + "-observe" }

func (r recallObserveRequest) validate(now time.Time) error {
	if r.Schema != "recall-observe-request-v1" || !recallKubeName.MatchString(r.Attempt) || len(r.Attempt) > 48 || !recallKubeName.MatchString(r.Namespace) || !recallImageRef.MatchString(r.Image) || !observationOneOf(r.GOARCH, "amd64", "arm64") || !campaignFullCommit(r.Head) || !campaignFullCommit(r.Main) || !recallArtifactHash.MatchString(r.ContentVersion) || !recallArtifactHash.MatchString(r.FileVersion) {
		return errors.New("observation requires exact attempt, image, GOARCH and source identities")
	}
	for _, raw := range []string{r.Instance.Address, r.ProductionAddress} {
		address, err := netip.ParseAddr(raw)
		if err != nil || address.Zone() != "" {
			return errors.New("observation requires unzoned IP addresses")
		}
	}
	if !observationOneOf(r.Cache, "unknown", "cold_asserted", "warm_asserted") || r.FrozenAt.IsZero() || r.FrozenAt.After(now) || r.InstancePrefix == "" || r.NeighbourPrefix == "" || !strings.HasPrefix(r.Instance.Name, r.InstancePrefix) || !recallKubeName.MatchString(r.Instance.Secret) || r.Instance.Address == r.ProductionAddress {
		return errors.New("observation requires the saved freeze and guarded scratch instance, login and cache assertion")
	}
	if r.ClaimBytes <= 0 || r.EvidenceBytes <= 0 || r.EvidenceBytes > 1024<<30 || r.ClaimBytes < ((r.EvidenceBytes+(1<<30))*10+6)/7 {
		return errors.New("observation claim must hold its positive evidence allowance and 1 GiB overhead with 30 percent free")
	}
	for _, bound := range r.Bounds.values() {
		if bound <= 0 || time.Duration(bound) > 24*time.Hour {
			return errors.New("each observation interval needs a finite positive bound of at most 24 hours")
		}
	}
	if time.Duration(r.Bounds.Work) < time.Millisecond || time.Duration(r.Bounds.Work) > time.Hour {
		return errors.New("observation work must be between 1ms and 1h")
	}
	var ceiling time.Duration
	for _, bound := range r.Bounds.values() {
		ceiling += ((time.Duration(bound) + time.Second - 1) / time.Second) * time.Second
	}
	if now.Add(r.Bounds.total()).After(r.ApprovedUntil) || now.Add(ceiling).After(r.ApprovedUntil) {
		return errors.New("observation intervals do not fit the approved host lifetime; it is not extended")
	}
	return nil
}

func recallObserveShapeBinding(shape tableShape, instance recallObserveInstance) error {
	if shape.Name != "n4-48" || shape.Layout != "A" || shape.Case != shapeAlone || shape.Copy != tableCopyDerived || shape.Tier != "db-custom-N4-48-393216" || shape.Edition != "ENTERPRISE" || shape.DiskType != "HYPERDISK_BALANCED" || shape.DataCacheGB != 0 || shape.IOPS <= 0 || shape.ThroughputMiBps <= 0 || shape.StorageGB <= 0 {
		return errors.New("observation requires n4-48: shape A, Dispatch alone, Enterprise N4 48/384 and Hyperdisk Balanced")
	}
	if instance.Tier != shape.Tier || instance.Edition != shape.Edition || instance.DiskType != shape.DiskType || instance.DiskGB != shape.StorageGB || instance.IOPS != shape.IOPS || instance.Throughput != shape.ThroughputMiBps || instance.DataCache {
		return errors.New("actual instance provisioning does not match shape A")
	}
	return nil
}

type recallObserveTerminal struct {
	Schema     string    `json:"schema"`
	Attempt    string    `json:"attempt"`
	Claim      string    `json:"claim"`
	ClaimUID   string    `json:"claim_uid"`
	Job        string    `json:"job"`
	JobUID     string    `json:"job_uid"`
	Pod        string    `json:"pod"`
	PodUID     string    `json:"pod_uid"`
	Node       string    `json:"node,omitempty"`
	Condition  string    `json:"condition"`
	ExitStatus *int      `json:"exit_status"`
	StartedAt  time.Time `json:"started_at"`
	EndedAt    time.Time `json:"ended_at"`
}

func (t recallObserveTerminal) validate(r recallObserveRequest) error {
	if t.Schema != "recall-observation-terminal-v1" || t.Attempt != r.Attempt || t.Claim != r.claim() || t.ClaimUID != r.ClaimUID || t.Job != r.job() || !observationOneOf(t.Condition, "Complete", "Failed", "Lost") {
		return errors.New("terminal receipt is not this original observation claim")
	}
	if t.ExitStatus != nil && (*t.ExitStatus < 0 || *t.ExitStatus > 255) {
		return errors.New("invalid observation exit")
	}
	if !t.StartedAt.IsZero() && !t.EndedAt.IsZero() && t.EndedAt.Before(t.StartedAt) {
		return errors.New("reversed observation terminal times")
	}
	if t.Condition == "Complete" && (t.ExitStatus == nil || *t.ExitStatus != 0 || t.JobUID == "" || t.PodUID == "" || t.StartedAt.IsZero() || t.EndedAt.IsZero()) {
		return errors.New("completed observation lacks actual writer identities, exit or times")
	}
	return nil
}

type recallObserveBackendReceipt struct {
	Schema      string    `json:"schema"`
	Attempt     string    `json:"attempt"`
	Terminal    int       `json:"terminal"`
	Unknown     int       `json:"unknown"`
	ConfirmedAt time.Time `json:"confirmed_at"`
}

type recallObserveCollection struct {
	Schema      string                `json:"schema"`
	Claim       string                `json:"claim"`
	ClaimUID    string                `json:"claim_uid"`
	Files       []recallCollectedFile `json:"files"`
	Retained    bool                  `json:"claim_retained"`
	CollectedAt time.Time             `json:"collected_at"`
}

type recallObserveInterval struct {
	Limit     campaignDuration `json:"limit"`
	StartedAt *time.Time       `json:"started_at"`
	EndedAt   *time.Time       `json:"ended_at"`
	Status    string           `json:"status"`
	Source    string           `json:"source,omitempty"`
}

type recallObserveReceipt struct {
	Schema              string                           `json:"schema"`
	Attempt             string                           `json:"attempt"`
	Claim               string                           `json:"claim"`
	ClaimUID            string                           `json:"claim_uid"`
	Outcome             string                           `json:"outcome"`
	ContentVersion      string                           `json:"content_version"`
	FileVersion         string                           `json:"file_version"`
	BinarySHA256        string                           `json:"binary_sha256"`
	Image               string                           `json:"image"`
	GOARCH              string                           `json:"goarch"`
	ApprovedUntil       time.Time                        `json:"approved_until"`
	HostResumePermitted bool                             `json:"host_resume_permitted"`
	ClaimRetained       bool                             `json:"claim_retained"`
	BackendsTerminal    int                              `json:"backends_terminal"`
	BackendsUnknown     int                              `json:"backends_unknown"`
	EvidenceAbsent      bool                             `json:"evidence_absent"`
	Protocol            recallObserveProtocol            `json:"protocol"`
	Terminal            *recallObserveTerminal           `json:"terminal"`
	Collection          *recallObserveCollection         `json:"collection"`
	Intervals           map[string]recallObserveInterval `json:"intervals"`
	PrivateDirectory    string                           `json:"-"`
	StateDirectory      string                           `json:"-"`
}

type recallObserveJournal struct {
	Schema            string               `json:"schema"`
	Request           recallObserveRequest `json:"request"`
	ClaimIntent       bool                 `json:"claim_intent"`
	Submitted         bool                 `json:"submitted"`
	TerminalPersisted bool                 `json:"terminal_persisted"`
	WriterCleaned     bool                 `json:"writer_cleaned"`
	Collected         bool                 `json:"collected"`
	Receipt           recallObserveReceipt `json:"receipt"`
}

type recallObserveEvent struct {
	Stage        string
	BinarySHA256 string
	ClaimUID     string
	Terminal     *recallObserveTerminal
}

type recallObserveCluster interface {
	claimUID(context.Context, recallObserveRequest) (string, error)
	phase(context.Context, string, *recallObserveRequest) (recallObserveEvent, error)
	collect(context.Context, recallObserveRequest, string) (recallObserveCollection, error)
}

func recallObserve(ctx context.Context, dir string, request recallObserveRequest, resume bool, cluster recallObserveCluster, out io.Writer) (recallObserveReceipt, error) {
	if _, real := cluster.(*kubeRecallObserve); real {
		return recallObserveReceipt{}, errRecallCustody
	}
	return recallObserveRun(ctx, dir, request, resume, cluster, out)
}
