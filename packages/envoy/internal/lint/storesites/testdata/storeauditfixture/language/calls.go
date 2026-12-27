package language

import (
	"context"
	"fmt"
	"runtime"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/siterecord"
)

type definedLookup func(string, ...nats.JSOpt) (*nats.StreamInfo, error)

func (definedLookup) Marker() string { return "defined" }

type publisher interface{ PublishMsg(*nats.Msg) error }
type lookupConstraint interface {
	~func(string, ...nats.JSOpt) (*nats.StreamInfo, error)
}

func text(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func publicationArgument(held **nats.Conn, message *nats.Msg, effects *[]string) *nats.Msg {
	*effects = append(*effects, "argument")
	*held = nil
	return message
}
func operands(ctx context.Context, conn *nats.Conn) ([]string, error) {
	var effects []string
	held := conn
	message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.S", Reply: conn.NewInbox()}
	replies, err := conn.SubscribeSync(message.Reply)
	if err != nil {
		return nil, err
	}
	defer replies.Unsubscribe()
	recorded := siterecord.Raw(ctx, conn, message.Subject)
	receiver := func() *nats.Conn { effects = append(effects, "receiver"); return held }
	err = receiver().PublishMsg(publicationArgument(&held, message, &effects))
	recorded.Published()
	if err == nil {
		var reply *nats.Msg
		reply, err = replies.NextMsgWithContext(ctx)
		if reply != nil {
			recorded.Answered()
		}
	}
	recorded.Returned(err)
	effects = append(effects, fmt.Sprint(held == nil), text(err))
	return effects, err
}

func messageLaterOperand(ctx context.Context, conn *nats.Conn) ([]string, error) {
	message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.S"}
	var effects []string
	later := func() time.Duration {
		effects = append(effects, message.Subject)
		message.Subject = "$JS.API.STREAM.INFO.T"
		return 5 * time.Second
	}
	recorded := siterecord.Raw(ctx, conn, "$JS.API.STREAM.INFO.T")
	reply, err := conn.RequestMsg(message, later())
	recorded.Published()
	if reply != nil {
		recorded.Answered()
	}
	recorded.Returned(err)
	effects = append(effects, message.Subject, text(err))
	return effects, err
}

func nilConnection() []string {
	var conn *nats.Conn
	err := conn.PublishMsg(&nats.Msg{Subject: "fixture.nil"})
	return []string{text(err)}
}
func nilInterface() (effects []string) {
	defer func() {
		if recover() != nil {
			effects = append(effects, "panic")
		}
	}()
	var conn publisher
	argument := func() *nats.Msg { effects = append(effects, "argument"); return &nats.Msg{Subject: "fixture.nil"} }
	conn.PublishMsg(argument())
	return effects
}
func defined(js nats.JetStreamContext) []string {
	value := definedLookup(js.StreamInfo)
	_, same := any(value).(definedLookup)
	_, err := value("S")
	return []string{fmt.Sprint(same), value.Marker(), text(err)}
}
func nilDefined() []string {
	var value definedLookup
	var copied any = value
	_, same := copied.(definedLookup)
	return []string{fmt.Sprint(value == nil), fmt.Sprint(same)}
}
func variadic(js nats.JetStreamContext) []string {
	var effects []string
	var original []int
	consume := func(numbers ...int) {
		effects = append(effects, fmt.Sprintf("nil=%t,len=%d", numbers == nil, len(numbers)))
		if len(numbers) > 0 {
			effects = append(effects, fmt.Sprint(&numbers[0] == &original[0]))
			numbers[0] = 9
		}
		js.StreamInfo("S")
	}
	var absent []int
	consume(absent...)
	consume([]int{}...)
	original = []int{1, 2}
	consume(original...)
	return append(effects, fmt.Sprint(original))
}
func inferred[F lookupConstraint](callback F) error { _, err := callback("S"); return err }
func generic(js nats.JetStreamContext) []string {
	err := inferred(definedLookup(js.StreamInfo))
	return []string{text(err)}
}
func recursive(js nats.JetStreamContext) []string {
	callback := js.StreamInfo
	var visit func(int) error
	visit = func(depth int) error {
		if depth > 0 {
			return visit(depth - 1)
		}
		_, err := callback("S")
		return err
	}
	return []string{text(visit(3))}
}
func recursiveDeferred(js nats.JetStreamContext) (effects []string) {
	var visit func(int)
	visit = func(depth int) {
		if depth > 0 {
			visit(depth - 1)
			return
		}
		defer js.StreamInfo("S")
		effects = append(effects, "registered")
	}
	visit(129)
	return effects
}
func makeReturned(callback definedLookup) func() error {
	type local int
	count := local(0)
	return func() error { count++; _, err := callback("S"); return err }
}
func returned(js nats.JetStreamContext) []string {
	callback := makeReturned(definedLookup(js.StreamInfo))
	return []string{text(callback())}
}
func deferredSaved(js nats.JetStreamContext) (effects []string) {
	callback := js.StreamInfo
	defer func(saved definedLookup) { _, err := saved("S"); effects = append(effects, text(err)) }(definedLookup(callback))
	callback = js.StreamInfo
	return []string{"registered"}
}
func nilDeferred() (effects []string) {
	defer func() {
		if recover() != nil {
			effects = append(effects, "panic")
		}
	}()
	var callback func()
	defer callback()
	effects = append(effects, "registered")
	return effects
}
func recoverDirect(value *any, requestError *string, js nats.JetStreamContext) {
	*value = recover()
	_, err := js.StreamInfo("S")
	*requestError = text(err)
}
func directRecover(js nats.JetStreamContext) (effects []string) {
	var value any
	var requestError string
	func() { defer recoverDirect(&value, &requestError, js); panic("sentinel") }()
	return []string{fmt.Sprint(value), requestError}
}
func indirectRecover(js nats.JetStreamContext) (effects []string) {
	var value any
	var requestError string
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				effects = append(effects, fmt.Sprint(recovered))
			}
		}()
		defer func() { recoverDirect(&value, &requestError, js) }()
		panic("sentinel")
	}()
	return append(effects, fmt.Sprint(value), requestError)
}
func goexit(js nats.JetStreamContext) []string {
	done := make(chan struct{})
	var effects []string
	go func() {
		defer close(done)
		func() {
			defer func() { effects = append(effects, "cleanup") }()
			defer func() { _, err := js.StreamInfo("S"); effects = append(effects, text(err)) }()
			runtime.Goexit()
		}()
	}()
	<-done
	_, err := js.StreamInfo("S")
	return append(effects, "joined", text(err))
}
func launchChild(js nats.JetStreamContext, release <-chan struct{}, done chan<- string) {
	callback := js.StreamInfo
	go func() { <-release; _, err := callback("S"); done <- text(err) }()
}
func childAfterReturn(js nats.JetStreamContext) []string {
	release := make(chan struct{})
	done := make(chan string)
	launchChild(js, release, done)
	close(release)
	return []string{"parent-returned", <-done}
}
func goOperands(js nats.JetStreamContext) []string {
	var effects []string
	done := make(chan struct{})
	callee := func() func(string) {
		effects = append(effects, "callee")
		return func(name string) { _, err := js.StreamInfo(name); effects = append(effects, text(err)); close(done) }
	}
	argument := func() string { effects = append(effects, "argument"); return "S" }
	go callee()(argument())
	<-done
	return effects
}
func watchedStatus(kv bus.KeyValue) []string {
	status, err := kv.Status()
	if err != nil {
		return []string{text(err)}
	}
	return []string{status.Bucket(), text(err)}
}

func Run(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, kv bus.KeyValue, name string, args ...string) (any, error) {
	if len(args) != 0 {
		return nil, fmt.Errorf("language/%s takes no arguments", name)
	}
	switch name {
	case "operands":
		return operands(ctx, conn)
	case "message-later-operand":
		return messageLaterOperand(ctx, conn)
	case "nil-connection":
		return nilConnection(), nil
	case "nil-interface":
		return nilInterface(), nil
	case "defined":
		return defined(js), nil
	case "nil-defined":
		return nilDefined(), nil
	case "variadic":
		return variadic(js), nil
	case "generic":
		return generic(js), nil
	case "recursive":
		return recursive(js), nil
	case "returned":
		return returned(js), nil
	case "defer":
		return deferredSaved(js), nil
	case "nil-defer":
		return nilDeferred(), nil
	case "direct-recover":
		return directRecover(js), nil
	case "indirect-recover":
		return indirectRecover(js), nil
	case "goexit":
		return goexit(js), nil
	case "child-after-return":
		return childAfterReturn(js), nil
	case "go-operands":
		return goOperands(js), nil
	case "watched-status":
		return watchedStatus(kv), nil
	case "launched-results-method":
		return launchedResultsMethod(js), nil
	case "launched-results-value":
		return launchedResultsValue(js), nil
	case "launched-promoted":
		return launchedPromoted(), nil
	case "publication-results":
		return publicationResults(ctx, conn), nil
	case "publication-promoted":
		return publicationPromoted(ctx, conn), nil
	case "generic-partial":
		return genericPartial(js), nil
	case "launched-nil-interface":
		return launchedNilInterface(), nil
	case "deferred-nil-interface":
		return deferredNilInterface(), nil
	case "variadic-value":
		return variadicValue(js), nil
	case "saved-recover":
		return savedRecover(js), nil
	case "panicking-saved":
		return panickingSaved(js), nil
	case "generic-hidden":
		return genericHidden(js), nil
	case "initializer-ordering":
		return initializerOrdering(js), nil
	case "launched-hidden":
		return launchedHidden(js), nil
	case "launched-method":
		return launchedMethod(js), nil
	case "launched-comparison":
		return launchedComparison(js), nil
	case "promoted-saved":
		return promotedSaved(ctx, conn)
	case "promoted-mutated":
		return promotedMutated(ctx, conn)
	case "promoted-anonymous":
		return promotedAnonymous(ctx, conn), nil
	case "promoted-deferred":
		return promotedDeferred(ctx, conn), nil
	case "promoted-methods":
		return promotedMethods(), nil
	case "dispatched-holder":
		return dispatchedHolder(ctx, conn), nil
	case "dispatched-anonymous":
		return dispatchedAnonymous(ctx, conn), nil
	case "dispatched-local":
		return dispatchedLocal(ctx, conn), nil
	case "dispatched-generic":
		return dispatchedGenericHolder(ctx, conn), nil
	case "dispatched-saved":
		return dispatchedSaved(ctx, conn), nil
	case "dispatched-boxed":
		return dispatchedBoxed(ctx, conn), nil
	case "dispatched-zero":
		return dispatchedZero(), nil
	case "recover-in-publication-operand":
		return publicationRecovery(recoverInPublicationOperand), nil
	case "recover-before-publication":
		return publicationRecovery(recoverBeforePublication), nil
	case "recover-beside-literal":
		return publicationRecovery(recoverBesideLiteral), nil
	case "recover-in-publication-receiver":
		return publicationRecovery(recoverInPublicationReceiver), nil
	case "recover-in-publication-message":
		return publicationRecovery(recoverInPublicationMessage), nil
	case "deferred-nil-publisher":
		return deferredNilPublisher(), nil
	case "deferred-publisher":
		return deferredPublisher(ctx, conn, false), nil
	case "deferred-saved-publisher":
		return deferredPublisher(ctx, conn, true), nil
	case "recovering-deferred-publisher":
		return recoveringDeferredPublisher(false), nil
	case "recovering-saved-publisher":
		return recoveringDeferredPublisher(true), nil
	case "launched-generic-method":
		return launchedGenericMethod(conn)
	case "reserved-name":
		return reservedName(js), nil
	case "created-name":
		return createdName(js), nil
	case "generic-explicit":
		return genericExplicit(js), nil
	case "method-expressions":
		return methodExpressions(js), nil
	case "evidence-launch-siblings":
		return EvidenceLaunchSiblings(conn)
	case "evidence-interface-requests":
		return EvidenceInterfaceRequests(ctx, conn), nil
	case "evidence-ambiguous-raw":
		return EvidenceAmbiguousRaw(ctx, conn), nil
	case "shadowed-recover":
		return shadowedRecover(js), nil
	case "reflected-method-parameter":
		return reflectedMethodParameter(ctx, conn), nil
	case "generic-recovery":
		return genericRecovery(js), nil
	case "recursive-deferred":
		return recursiveDeferred(js), nil
	default:
		return nil, fmt.Errorf("unknown language case %q", name)
	}
}
