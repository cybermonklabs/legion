import re,sys
get,post=open('get.go.txt').read(),open('post.go.txt').read()
def desc(src):
    m=re.search(r'Description: (.*?),\n\t\tHandler:',src,re.S)
    return m[1]
def indent(text,by):
    lines=text.split('\n')
    return '\n'.join([lines[0]]+[l.replace('\t\t\t',by,1) if l.startswith('\t\t\t') else l for l in lines[1:]])
out='''// Package deploys declares Dispatch's deploys: which build of each program of a repository runs, and who
// recorded it.
package deploys

import (
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("deploys", routing.Policy{
	Resource: "deploys",
	Kind:     routing.KindCollection,
	Versions: routing.OnlyV2,
	Caller:   routing.Caller{Kind: routing.CallerSignedIn},
	Sight:    routing.SightOpenOnly,
})

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/deploys",
		Description: @GET@,
	},
	Policy: routing.Policy{
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Refusals: []apicode.Refusal{
			undeclaredKey,
			{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit},
			{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset},
			inputInvalid,
		},
	},
})

var Create = routing.Declare(Operations, routing.Operation[CreateInput, Answer]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/deploys",
		DefaultStatus: http.StatusCreated,
		Description: @POST@,
	},
	Policy: routing.Policy{
		Scope:        routing.ScopeDeployment,
		DeploysScope: true,
		Refusals: []apicode.Refusal{
			undeclaredKey,
			inputInvalid,
			{Condition: apicode.DeployRecorderRowNotGranted, Code: apicode.DeploysOnlyToken},
			{Condition: apicode.DeployCommitAbsent, Code: apicode.DeployCommitUnknown},
			{Condition: apicode.DeployOlderThanCurrent, Code: apicode.DeployNotNewest},
			{Condition: apicode.DeployReceiptWriterNotGranted, Code: apicode.DeployReceiptForbidden},
			{Condition: apicode.DeployReceiptUnprovable, Code: apicode.DeployReceiptInvalid},
			{Condition: apicode.DeployReceiptKeyTaken, Code: apicode.DeployReceiptConflict},
			{Condition: apicode.DeployReceiptsHeld, Code: apicode.DeployReceiptsNotAdmitted},
		},
	},
	Answers: routing.AnswerForm{Also: []routing.StatusBody{{Status: http.StatusOK, Body: model.Deploy{}}}},
})

var (
	undeclaredKey = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	inputInvalid  = apicode.Refusal{Condition: apicode.DeployInputInvalid, Code: apicode.DeployInput}
)

type ListInput struct {
	routing.Chain
	Limit              int    `query:"limit" minimum:"1" maximum:"200" default:"50"`
	Offset             int    `query:"offset" minimum:"0" default:"0"`
	Repo               string `query:"repo" allowEmptyValue:"true"`
	Program            string `query:"program" allowEmptyValue:"true"`
	OriginRepositoryID string `query:"origin_repository_id" allowEmptyValue:"true"`
	RunID              string `query:"run_id" allowEmptyValue:"true"`
	RunAttempt         string `query:"run_attempt" allowEmptyValue:"true"`
	RecordKey          string `query:"record_key" allowEmptyValue:"true"`
}

type CreateInput struct {
	routing.Chain
	Body DeployInput
}

type ListAnswer struct{ Body dispatchwire.Page[model.Deploy] }

// Answer is 201 with a deploy that the write stored, and 200 with one that was stored before it.
type Answer struct {
	Status int
	Body   model.Deploy
}

type DeployInput struct {
	Repo              string             `json:"repo" required:"true"`
	Program           string             `json:"program" required:"true"`
	Commit            string             `json:"commit" required:"true"`
	DeployedAt        *time.Time         `json:"deployed_at"`
	URL               string             `json:"url"`
	Generation        *int64             `json:"generation"`
	ImageDigest       *string            `json:"image_digest"`
	ConfigFingerprint *string            `json:"config_fingerprint"`
	ApplyReceipt      *ApplyReceiptInput `json:"apply_receipt"`
}

// ApplyReceiptInput is the run of a workflow that made a deploy, as the deploy's recorder proved it.
type ApplyReceiptInput struct {
	OriginRepositoryID string `json:"origin_repository_id" required:"true"`
	RunID              string `json:"run_id" required:"true"`
	RunAttempt         string `json:"run_attempt" required:"true"`
	RecordKey          string `json:"record_key" required:"true"`
	ArchiveDigest      string `json:"archive_digest" required:"true"`
	Adopts             string `json:"adopts"`
}
'''
out=out.replace('@GET@',indent(desc(get),'\t\t\t')).replace('@POST@',indent(desc(post),'\t\t\t'))
open('deploys.go','w').write(out)
