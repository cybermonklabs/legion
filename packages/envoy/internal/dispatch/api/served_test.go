package api

// Each package the Dispatch server (cmd/dispatch) links that package api does not import, so that
// the capability census, in this test pass, decides its module-wide conditions over the whole
// served program (capabilitycensus, readOutside). dashboard, githubapi and routes import package
// api themselves, so no file of it can import them; the census's pass of cmd/dispatch reads them
// (servedPass). cmd/dispatch-modules' served_links_test.go holds this list to the binary as
// docker/Dockerfile builds it.
import (
	_ "github.com/sjawhar/envoy/agentloop/anthropicsdk"
	_ "github.com/sjawhar/envoy/agentloop/protocols"
	_ "github.com/sjawhar/envoy/agentloop/responsessdk"
	_ "github.com/sjawhar/envoy/envoybus"
	_ "github.com/sjawhar/envoy/githubrateevents"
	_ "github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	_ "github.com/sjawhar/envoy/internal/dispatch/config"
	_ "github.com/sjawhar/envoy/internal/dispatch/deliveryaudit"
	_ "github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	_ "github.com/sjawhar/envoy/internal/dispatch/issuerecords"
	_ "github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	_ "github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	_ "github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	_ "github.com/sjawhar/envoy/internal/dispatch/openapifiles"
	_ "github.com/sjawhar/envoy/internal/dispatch/outbox"
	_ "github.com/sjawhar/envoy/internal/dispatch/outbox/copyrule"
	_ "github.com/sjawhar/envoy/internal/dispatch/prclose"
	_ "github.com/sjawhar/envoy/internal/dispatch/privateprojects"
	_ "github.com/sjawhar/envoy/internal/dispatch/readiness"
	_ "github.com/sjawhar/envoy/internal/dispatch/redeliver"
	_ "github.com/sjawhar/envoy/internal/dispatch/startup"
	_ "github.com/sjawhar/envoy/internal/dispatch/store/projectowners"
	_ "github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	_ "github.com/sjawhar/envoy/internal/dispatch/textversions"
	_ "github.com/sjawhar/envoy/internal/envconf"
	_ "github.com/sjawhar/envoy/internal/kvchunk"
	_ "github.com/sjawhar/envoy/internal/mergestate"
	_ "github.com/sjawhar/envoy/internal/roles"
	_ "github.com/sjawhar/envoy/internal/session"
	_ "github.com/sjawhar/envoy/internal/store"
	_ "github.com/sjawhar/envoy/listenfd"
	_ "github.com/sjawhar/envoy/natsgrant"
)
