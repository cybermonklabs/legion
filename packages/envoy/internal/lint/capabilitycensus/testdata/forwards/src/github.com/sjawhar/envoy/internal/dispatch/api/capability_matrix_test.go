package api

type capabilityMatrixState struct {
	cases     []string
	noFixture string
	noInput   string
}

type capabilityMatrixStates map[string]capabilityMatrixState

// The census is judged in this test pass. Each rule of the module, a read whose not-found a route
// answers or a sentinel only a decide-helper maps, has a state, so the census's matrix check
// reports none of them.
var _ = capabilityMatrixStates{
	"api.readTitle":                                {noFixture: "a read of the forwards module"},
	"api.readCount":                                {noFixture: "a read of the forwards module"},
	"api.checkRetired":                             {noFixture: "a rule of the forwards module"},
	"api.checkSchema":                              {noFixture: "a rule of the forwards module"},
	"api.reclaimRow":                               {noFixture: "a read of the forwards module"},
	"api.stalePinned":                              {noFixture: "a read of the forwards module"},
	"api.scanKeyTwice":                             {noFixture: "a read of the forwards module"},
	"indexer.ReadTitle":                            {noFixture: "a read of the forwards module"},
	"api.builtLimited":                             {noFixture: "a read of the forwards module"},
	"api.updatedPinned":                            {noFixture: "a read of the forwards module"},
	"api.scanInto":                                 {noFixture: "a rule of the forwards module"},
	"api.server.handleSpreadNoted":                 {noFixture: "a rule of the forwards module"},
	"api.methodRow":                                {noFixture: "a rule of the forwards module"},
	"api.twoPaths":                                 {noFixture: "a rule of the forwards module"},
	"indexer.HandedTitle":                          {noFixture: "a rule of the forwards module"},
	"api.server.handleFlusher":                     {noFixture: "a rule of the forwards module"},
	"api.server.handleOpenStep":                    {noFixture: "a rule of the forwards module"},
	"indexer.QueuedStep":                           {noFixture: "a rule of the forwards module"},
	"indexer.poolTitler.Title":                     {noFixture: "a rule of the forwards module"},
	"indexer.TitleStep":                            {noFixture: "a rule of the forwards module"},
	"the function literal #1 in indexer.TitleStep": {noFixture: "a rule of the forwards module"},
	"indexer.ReturnedStep":                         {noFixture: "a rule of the forwards module"},
	"indexer.ReceiverStep":                         {noFixture: "a rule of the forwards module"},
	"indexer.UsesCaptured":                         {noFixture: "a rule of the forwards module"},
	"indexer.StoredStep":                           {noFixture: "a rule of the forwards module"},
	"indexer.KindStep":                             {noFixture: "a rule of the forwards module"},
	"api.server.handleClosersOther":                {noFixture: "a rule of the forwards module"},
	"api.server.handleClosersOwn":                  {noFixture: "a rule of the forwards module"},
	"api.server.handleGenericCollect":              {noFixture: "a rule of the forwards module"},
	"api.server.handleStoppedLiteral":              {noFixture: "a rule of the forwards module"},
	"api.server.handleWrappedNoted":                {noFixture: "a rule of the forwards module"},
	"api.childParent":                              {noFixture: "a rule of the forwards module"},
	"api.parentTitle":                              {noFixture: "a rule of the forwards module"},
	"indexer.AddBoth":                              {noFixture: "a rule of the forwards module"},
	"indexer.HookB":                                {noFixture: "a rule of the forwards module"},
	"indexer.Later.Run":                            {noFixture: "a rule of the forwards module"},
	"indexer.LaterOther":                           {noFixture: "a rule of the forwards module"},
	"indexer.LaterOwn":                             {noFixture: "a rule of the forwards module"},
	"indexer.Steps.Run":                            {noFixture: "a rule of the forwards module"},
	"indexer.StepsOther":                           {noFixture: "a rule of the forwards module"},
	"indexer.OtherStep":                            {noFixture: "a rule of the forwards module"},
	"indexer.TableStep":                            {noFixture: "a rule of the forwards module"},
	"indexer.OwnStep":                              {noFixture: "a rule of the forwards module"},
	"indexer.closeArgument.Close":                  {noFixture: "a rule of the forwards module"},
	"indexer.closeAssigned.Close":                  {noFixture: "a rule of the forwards module"},
	"indexer.closeField.Close":                     {noFixture: "a rule of the forwards module"},
	"indexer.closeGeneric.Close":                   {noFixture: "a rule of the forwards module"},
	"indexer.closeMapped.Close":                    {noFixture: "a rule of the forwards module"},
	"indexer.closeOther.Close":                     {noFixture: "a rule of the forwards module"},
	"indexer.closeReturned.Close":                  {noFixture: "a rule of the forwards module"},
	"indexer.closeSent.Close":                      {noFixture: "a rule of the forwards module"},
	"indexer.closeSliced.Close":                    {noFixture: "a rule of the forwards module"},
	"indexer.closeStartup.Close":                   {noFixture: "a rule of the forwards module"},
	"indexer.closeTyped.Close":                     {noFixture: "a rule of the forwards module"},
	"indexer.poolStepper.Step":                     {noFixture: "a rule of the forwards module"},
}
