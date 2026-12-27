package language

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/generichelper"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/promoted"
	"github.com/sjawhar/envoy/internal/siterecord"
)

type resultTarget struct {
	name    string
	effects *[]string
	done    chan<- struct{}
	js      nats.JetStreamContext
}

func (target resultTarget) record(first, second string) {
	*target.effects = append(*target.effects, target.name+":"+first+":"+second)
	_, err := target.js.StreamInfo("S")
	*target.effects = append(*target.effects, text(err))
	target.done <- struct{}{}
}
func launchedResultsMethod(js nats.JetStreamContext) []string {
	var effects []string
	done := make(chan struct{})
	target := resultTarget{name: "before", effects: &effects, done: done, js: js}
	pair := func() (string, string) { effects = append(effects, "pair"); target.name = "after"; return "a", "b" }
	go target.record(pair())
	<-done
	makeTarget := func() resultTarget {
		effects = append(effects, "make")
		return resultTarget{name: "made", effects: &effects, done: done, js: js}
	}
	go makeTarget().record(pair())
	<-done
	return effects
}
func launchedResultsValue(js nats.JetStreamContext) []string {
	var effects []string
	done := make(chan struct{})
	target := resultTarget{name: "before", effects: &effects, done: done, js: js}
	run := target.record
	pair := func() (string, string) { effects = append(effects, "pair"); target.name = "after"; return "a", "b" }
	go run(pair())
	<-done
	return effects
}
func launchedPromoted() []string {
	var effects []string
	done := make(chan struct{}, 1)
	shell := promoted.NewShell(&effects, done)
	func() { go shell.Record("x"); <-done; defer shell.Record("y") }()
	return effects
}
func subjectAndData(effects *[]string) (string, []byte) {
	*effects = append(*effects, "operands")
	return "$JS.API.STREAM.INFO.S", nil
}
func publicationResults(ctx context.Context, conn *nats.Conn) []string {
	var effects []string
	request := siterecord.Raw(ctx, conn, "$JS.API.STREAM.INFO.S")
	err := conn.Publish(subjectAndData(&effects))
	request.Published()
	request.Returned(err)
	effects = append(effects, text(err))
	func() {
		request := siterecord.Raw(ctx, conn, "$JS.API.STREAM.INFO.S")
		defer func() { request.Published(); request.Returned(nil) }()
		defer conn.Publish(subjectAndData(&effects))
	}()
	return effects
}
func publicationPromoted(ctx context.Context, conn *nats.Conn) []string {
	link := promoted.NewLink(conn)
	message := &nats.Msg{Subject: "$JS.API.STREAM.INFO.S"}
	request := siterecord.Raw(ctx, conn, message.Subject)
	first := link.PublishMsg(message)
	request.Published()
	request.Returned(first)
	publish := link.PublishMsg
	request = siterecord.Raw(ctx, conn, message.Subject)
	second := publish(message)
	request.Published()
	request.Returned(second)
	return []string{text(first), text(second)}
}
func genericPartial(js nats.JetStreamContext) []string {
	var read func(nats.JetStreamContext, string) (*nats.StreamInfo, error) = generichelper.LookupAs[*nats.StreamInfo]
	_, err := read(js, "S")
	return []string{text(err)}
}

type nilTarget interface{ record(string) }

func launchedNilInterface() (effects []string) {
	defer func() {
		if recover() != nil {
			effects = append(effects, "parent-panic")
		}
	}()
	var target nilTarget
	go target.record("x")
	return []string{"launched"}
}
func deferredNilInterface() (effects []string) {
	defer func() {
		if recover() != nil {
			effects = append(effects, "parent-panic")
		}
	}()
	var target nilTarget
	defer target.record("x")
	effects = append(effects, "registered")
	return effects
}
func variadicStore(js nats.JetStreamContext, effects *[]string, original *[]int, numbers ...int) {
	*effects = append(*effects, fmt.Sprintf("nil=%t,len=%d", numbers == nil, len(numbers)))
	if len(numbers) > 0 {
		*effects = append(*effects, fmt.Sprint(&numbers[0] == &(*original)[0]))
		numbers[0] = 9
	}
	js.StreamInfo("S")
}
func variadicValue(js nats.JetStreamContext) []string {
	var effects []string
	var original []int
	consume := variadicStore
	var absent []int
	consume(js, &effects, &original, absent...)
	consume(js, &effects, &original, []int{}...)
	original = []int{1, 2}
	consume(js, &effects, &original, original...)
	return append(effects, fmt.Sprint(original))
}
func savedRecover(js nats.JetStreamContext) []string {
	var recovered any
	var requestError string
	target := recoverDirect
	func() { defer target(&recovered, &requestError, js); panic("sentinel") }()
	return []string{fmt.Sprint(recovered), requestError}
}

func panickingSaved(js nats.JetStreamContext) (effects []string) {
	callback := js.StreamInfo
	defer func() { effects = append(effects, fmt.Sprint(recover())) }()
	defer callback("S")
	panic("sentinel")
}

const storeauditReserved = "enabled"
const storeauditCreation = "created"

func recoverInPublicationOperand(effects *[]string) {
	var conn *nats.Conn
	err := conn.Publish("fixture.recovery", []byte(fmt.Sprint(recover())))
	*effects = append(*effects, text(err))
}

func recoverBeforePublication(effects *[]string) {
	value := recover()
	var conn *nats.Conn
	err := conn.Publish("fixture.recovery", []byte(fmt.Sprint(value)))
	*effects = append(*effects, fmt.Sprint(value), text(err))
}

func recoverBesideLiteral(effects *[]string) {
	var conn *nats.Conn
	err := conn.Publish("fixture.recovery", append([]byte(fmt.Sprint(recover())), func() byte { return 0 }()))
	*effects = append(*effects, text(err))
}

func recoverInPublicationReceiver(effects *[]string) {
	var conn *nats.Conn
	err := map[any]*nats.Conn{"sentinel": conn}[recover()].Publish("fixture.recovery", nil)
	*effects = append(*effects, text(err))
}

func recoverInPublicationMessage(effects *[]string) {
	var conn *nats.Conn
	err := conn.PublishMsg(&nats.Msg{Subject: "fixture.recovery", Data: []byte(fmt.Sprint(recover()))})
	*effects = append(*effects, text(err))
}

func publicationRecovery(target func(*[]string)) (effects []string) {
	defer func() {
		if value := recover(); value != nil {
			effects = append(effects, "escaped:"+fmt.Sprint(value))
		}
	}()
	func() { defer target(&effects); panic("sentinel") }()
	return effects
}

func recoverGeneric[N ~string](js nats.JetStreamContext, name N, effects *[]string) {
	*effects = append(*effects, fmt.Sprint(recover()))
	_, err := js.StreamInfo(string(name))
	*effects = append(*effects, text(err))
}

func genericRecovery(js nats.JetStreamContext) (effects []string) {
	var target func(nats.JetStreamContext, string, *[]string) = recoverGeneric
	func() { defer target(js, "S", &effects); panic("sentinel") }()
	return effects
}

func reservedName(js nats.JetStreamContext) (effects []string) {
	defer func() {
		if any(storeauditReserved) == "enabled" {
			_, err := js.StreamInfo("S")
			effects = append(effects, text(err))
		}
	}()
	return effects
}

func createdNameTarget(js nats.JetStreamContext, name string, effects *[]string) func() {
	return func() {
		if any(storeauditCreation) == "created" {
			_, err := js.StreamInfo(name)
			*effects = append(*effects, text(err))
		}
	}
}

func createdName(js nats.JetStreamContext) []string {
	var effects []string
	createdNameTarget(js, "S", &effects)()
	return effects
}

func genericExplicit(js nats.JetStreamContext) []string {
	_, first := generichelper.LookupHidden[string](js, "S")
	_, second := generichelper.LookupAs[*nats.StreamInfo, string](js, "S")
	return []string{text(first), text(second)}
}

func methodExpressions(js nats.JetStreamContext) []string {
	_, direct := nats.JetStreamManager.StreamInfo(js, "S")
	_, helped := generichelper.Reader.Lookup[string](generichelper.Reader{}, js, "S")
	_, opened := nats.KeyValueManager.KeyValue(js, "missing")
	return []string{text(direct), text(helped), text(opened)}
}
