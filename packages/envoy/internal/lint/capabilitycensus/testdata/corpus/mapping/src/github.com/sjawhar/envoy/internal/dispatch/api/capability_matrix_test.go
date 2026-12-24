package api

type capabilityMatrixState struct {
	cases     []string
	noFixture string
	noInput   string
}

type capabilityMatrixStates map[string]capabilityMatrixState

// The census is judged in this test pass. Each rule a row of the tree makes has a state, so the
// census's matrix check reports none of them.
var _ = capabilityMatrixStates{
	"api.refuseForeign":                 {noFixture: "a rule of the corpus's mapping tree"},
	"api.rowMissingAlias":               {noFixture: "a rule of the corpus's mapping tree"},
	"api.readBodyRow":                   {noFixture: "a rule of the corpus's mapping tree"},
	"api.readJudgedRow":                 {noFixture: "a rule of the corpus's mapping tree"},
	"api.readQuerierRow":                {noFixture: "a rule of the corpus's mapping tree"},
	"api.readJudgedQuerierRow":          {noFixture: "a rule of the corpus's mapping tree"},
	"api.server.handleRowQuerierRow":    {noFixture: "a rule of the corpus's mapping tree"},
	"api.server.handleShapedQuerierRow": {noFixture: "a rule of the corpus's mapping tree"},
	"api.readBatchTitle":                {noFixture: "a rule of the corpus's mapping tree"},
	"api.readJudgedBatchTitle":          {noFixture: "a rule of the corpus's mapping tree"},
	"api.readSeries":                    {noFixture: "a rule of the corpus's mapping tree"},
	"api.readNever":                     {noFixture: "a rule of the corpus's mapping tree"},
	"api.readClock":                     {noFixture: "a rule of the corpus's mapping tree"},
	"api.readSeriesSum":                 {noFixture: "a rule of the corpus's mapping tree"},
	"api.readLockedCount":               {noFixture: "a rule of the corpus's mapping tree"},
	"api.readWrappedTitle":              {noFixture: "a rule of the corpus's mapping tree"},
	"api.readTitlePastEquality":         {noFixture: "a rule of the corpus's mapping tree"},
	"api.readOwner":                     {noFixture: "a rule of the corpus's mapping tree"},
	"api.readTitleThenOwner":            {noFixture: "a rule of the corpus's mapping tree"},
	"api.insertRowKey":                  {noFixture: "a rule of the corpus's mapping tree"},
	"api.readCountSeries":               {noFixture: "a rule of the corpus's mapping tree"},
	"api.readOneRowEdited":              {noFixture: "a rule of the corpus's mapping tree"},
	"api.readCommentArtifact":           {noFixture: "a rule of the corpus's mapping tree"},
	"api.readArtifactName":              {noFixture: "a rule of the corpus's mapping tree"},
	"api.readArtifactTitle":             {noFixture: "a rule of the corpus's mapping tree"},
	"api.readHandedRankOf":              {noFixture: "a rule of the corpus's mapping tree"},
	"api.scanRankOf":                    {noFixture: "a rule of the corpus's mapping tree"},
	"api.readHidden":                    {noFixture: "a rule of the corpus's mapping tree"},
	"api.readTitleEqual":                {noFixture: "a rule of the corpus's mapping tree"},
	"api.readTitleUnless":               {noFixture: "a rule of the corpus's mapping tree"},
}
