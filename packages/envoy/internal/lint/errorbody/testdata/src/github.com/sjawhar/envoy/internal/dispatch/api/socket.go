package api

import (
	"encoding/json"
	"io"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	wire "github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

type landingRefusal struct {
	Code string `json:"code"`
	Text string `json:"message"`
}

type errorAlias = wire.Error
type answerAlias = wire.Answer

func copiedRow(code, message string) any {
	return map[string]string{"code": code, "message": message} // want `code and message.*outside apirefusal`
}

func copiedAnonymous(code, message string) any {
	return struct { // want `code and message.*outside apirefusal`
		Code string `json:"code"`
		Text string `json:"message,omitempty"`
	}{code, message}
}

func copiedNamed(code, message string) landingRefusal {
	return landingRefusal{Code: code, Text: message} // want `code and message.*outside apirefusal`
}

func copiedError(code, message string) *wire.Error {
	return &errorAlias{Code: code, Message: message} // want `code and message.*outside apirefusal`
}

func copiedEnvelope(refusal *wire.Error) wire.Answer {
	return answerAlias{Error: refusal} // want `agentwire.Answer.*outside apirefusal`
}

func copiedMarshal(body landingRefusal, envelope wire.Answer, out io.Writer) {
	_, _ = json.Marshal(body)                    // want `code and message.*outside apirefusal`
	_, _ = json.MarshalIndent(envelope, "", " ") // want `agentwire.Answer.*outside apirefusal`
	_ = json.NewEncoder(out).Encode(body)        // want `code and message.*outside apirefusal`
}

func copiedPointerRootMarshal(body **landingRefusal, envelope **answerAlias, custom **customAmbiguousMessageRefusal) {
	_, _ = json.Marshal(body)     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(envelope) // want `agentwire.Answer.*outside apirefusal`
	_, _ = json.Marshal(custom)   // want `code and message.*outside apirefusal`
}

func observedPointerRootMarshal(state **observation, ordinary **ordinaryNestedMessage, ambiguous **ambiguousMessageRefusal) {
	_, _ = json.Marshal(state)
	_, _ = json.Marshal(ordinary)
	_, _ = json.Marshal(ambiguous)
}

func observedPointerRootState(refusal **observedEmbeddedRefusal) {
	(**refusal).seen = true
	(**refusal).observation.seen = true
	(**refusal).Code = "changed" // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func copiedAssignments(refusal *wire.Error, envelope *wire.Answer, message string) {
	refusal.Message = message // want `code and message.*outside apirefusal`
	refusal.Code = "changed"  // want `code and message.*outside apirefusal`
	refusal.Reason = message  // want `code and message.*outside apirefusal`
	envelope.Error = refusal  // want `agentwire.Answer.*outside apirefusal`
	envelope.Body = nil       // want `agentwire.Answer.*outside apirefusal`
}

func copiedTooLarge(out io.Writer, frame []byte, refusal *wire.Error, limit int) {
	if len(frame) > limit {
		frame, _ = json.Marshal(wire.Answer{Error: refusal}) // want `agentwire.Answer.*outside apirefusal`
	}
	_ = wire.WriteFrame(out, frame, limit)
}

func sharedSocket(out io.Writer, saved []byte, limit int) {
	refusal := apirefusal.AgentError(apicode.NoRoute, "fixed", "")
	frame, _ := apirefusal.AgentFrame(nil, refusal, limit)
	_ = wire.WriteFrame(out, frame, limit)
	_ = wire.WriteFrame(out, saved, limit)
	_ = apirefusal.AgentBody(apicode.NoRoute, "fixed")
	var decoded wire.Answer
	_ = json.Unmarshal(saved, &decoded)
}

func ordinaryMessage() any {
	return struct {
		Message string `json:"message"`
	}{Message: "a successful message"}
}

func copiedSharedError(code, message string) *apirefusal.AgentRefusal {
	return &apirefusal.AgentRefusal{Code: code, Message: message} // want `code and message.*outside apirefusal`
}

type observedFrame struct {
	At      time.Time `json:"-"`
	RawAt   string    `json:"at"`
	Type    string    `json:"type"`
	Sub     string    `json:"sub,omitempty"`
	Code    string    `json:"code"`
	Message string    `json:"message"`
	Reason  string    `json:"reason,omitempty"`
	Details string    `json:"details,omitempty"`
	issues  []string
}

func decodedObservation(raw []byte, at time.Time) observedFrame {
	var frame observedFrame
	_ = json.Unmarshal(raw, &frame)
	frame.At = at
	frame.issues = []string{"read from the frame"}
	return frame
}

func decodedPayloadMutations(raw []byte, value string) observedFrame {
	var frame observedFrame
	_ = json.Unmarshal(raw, &frame)
	frame.At = time.Now()
	frame.Code = value    // want `code and message.*outside apirefusal`
	frame.Message = value // want `code and message.*outside apirefusal`
	frame.Reason = value  // want `code and message.*outside apirefusal`
	frame.Type = value    // want `code and message.*outside apirefusal`
	frame.RawAt = value   // want `code and message.*outside apirefusal`
	frame.Details = value // want `code and message.*outside apirefusal`
	return frame
}

func copiedObservedFrame(code, message string) observedFrame {
	return observedFrame{Code: code, Message: message} // want `code and message.*outside apirefusal`
}

func copiedLiveError(code, message string) dispatchwire.LiveError {
	return dispatchwire.LiveError{Type: "error", Code: code, Message: message} // want `code and message.*outside apirefusal`
}

func sharedLiveError(sub string) dispatchwire.LiveError {
	refusal := apirefusal.LiveError("", apicode.NoRoute, "fixed")
	refusal.Sub = sub
	return refusal
}

func copiedLivePayload(refusal *dispatchwire.LiveError, value string) {
	refusal.Sub = value
	refusal.Type = value    // want `code and message.*outside apirefusal`
	refusal.Code = value    // want `code and message.*outside apirefusal`
	refusal.Message = value // want `code and message.*outside apirefusal`
}

type differentlyNamedRefusal struct {
	Route   string `json:"sub"`
	Kind    string `json:"code"`
	Content string `json:"message"`
	Cause   string `json:"reason"`
	hidden  string
}

func copiedRenamedPayload(refusal *differentlyNamedRefusal, value string) {
	refusal.Route = value
	refusal.hidden = value
	refusal.Kind = value    // want `code and message.*outside apirefusal`
	refusal.Content = value // want `code and message.*outside apirefusal`
	refusal.Cause = value   // want `code and message.*outside apirefusal`
}

func copiedSharedPayload(refusal *apirefusal.AgentRefusal, value string) {
	refusal.Code = value    // want `code and message.*outside apirefusal`
	refusal.Message = value // want `code and message.*outside apirefusal`
	refusal.Reason = value  // want `code and message.*outside apirefusal`
}

type extendedRefusal struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	WireMinus string `json:"-,omitempty"`
	Extra     string
}

func copiedExtensions(refusal *extendedRefusal, value string) {
	refusal.WireMinus = value // want `code and message.*outside apirefusal`
	refusal.Extra = value     // want `code and message.*outside apirefusal`
}

type details struct {
	Reason string `json:"reason,omitempty"`
}

type embeddedPayloadRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	details
}

func copiedEmbeddedPayload(refusal *embeddedPayloadRefusal, value string) {
	refusal.details = details{Reason: value} // want `code and message.*outside apirefusal`
	refusal.Reason = value                   // want `code and message.*outside apirefusal`
	refusal.details.Reason = value           // want `code and message.*outside apirefusal`
}

type pointerEmbeddedPayloadRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	*details
}

func copiedPointerEmbeddedPayload(refusal *pointerEmbeddedPayloadRefusal, value string) {
	refusal.details = &details{Reason: value} // want `code and message.*outside apirefusal`
	refusal.Reason = value                    // want `code and message.*outside apirefusal`
	refusal.details.Reason = value            // want `code and message.*outside apirefusal`
	(*refusal.details).Reason = value         // want `code and message.*outside apirefusal`
}

type taggedEmbeddedPayloadRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	details `json:"details,omitempty"`
}

func copiedTaggedEmbeddedPayload(refusal *taggedEmbeddedPayloadRefusal, value string) {
	refusal.details = details{Reason: value} // want `code and message.*outside apirefusal`
	refusal.Reason = value                   // want `code and message.*outside apirefusal`
	refusal.details.Reason = value           // want `code and message.*outside apirefusal`
}

type minusEmbeddedPayloadRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	details `json:"-,omitempty"`
}

func copiedMinusEmbeddedPayload(refusal *minusEmbeddedPayloadRefusal, value string) {
	refusal.details = details{Reason: value} // want `code and message.*outside apirefusal`
	refusal.Reason = value                   // want `code and message.*outside apirefusal`
	refusal.details.Reason = value           // want `code and message.*outside apirefusal`
}

type ignoredEmbeddedPayloadRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	details `json:"-"`
}

func observedIgnoredEmbeddedPayload(refusal *ignoredEmbeddedPayloadRefusal, value string) {
	refusal.details = details{Reason: value}
	refusal.Reason = value
	refusal.details.Reason = value
}

type ignoredPointerEmbeddedPayloadRefusal struct {
	Code     string `json:"code"`
	Message  string `json:"message"`
	*details `json:"-"`
}

func observedIgnoredPointerEmbeddedPayload(refusal *ignoredPointerEmbeddedPayloadRefusal, value string) {
	refusal.details = &details{Reason: value}
	refusal.Reason = value
	refusal.details.Reason = value
}

type observedValue string

type observedPrivateRefusal struct {
	Code          string `json:"code"`
	Message       string `json:"message"`
	observedValue `json:"reason"`
	details       details
	pointer       *details
}

func observedPrivateState(refusal *observedPrivateRefusal, value string) {
	refusal.observedValue = observedValue(value)
	refusal.details = details{Reason: value}
	refusal.pointer = &details{Reason: value}
	refusal.details.Reason = value
	refusal.pointer.Reason = value
}

type observation struct {
	seen bool
}

type observedEmbeddedRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	observation
}

func observedEmbeddedState(refusal *observedEmbeddedRefusal) {
	refusal.observation = observation{seen: true}
	refusal.seen = true
	refusal.observation.seen = true
}

type observedPointerEmbeddedRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	*observation
}

func observedPointerEmbeddedState(refusal *observedPointerEmbeddedRefusal) {
	refusal.observation = &observation{seen: true}
	refusal.seen = true
	refusal.observation.seen = true
}

type taggedObservationRefusal struct {
	Code        string `json:"code"`
	Message     string `json:"message"`
	observation `json:"observation,omitempty"`
}

func copiedTaggedObservation(refusal *taggedObservationRefusal) {
	refusal.observation = observation{seen: true} // want `code and message.*outside apirefusal`
}

type recursiveObservation struct {
	*recursiveObservation
	seen bool
}

type observedRecursiveRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	*recursiveObservation
}

func observedRecursiveState(refusal *observedRecursiveRefusal) {
	refusal.recursiveObservation = &recursiveObservation{seen: true}
}

type refusalMessage struct {
	Message string `json:"message"`
	Sub     string `json:"sub,omitempty"`
}

type promotedMessageRefusal struct {
	Code string `json:"code"`
	refusalMessage
}

func copiedPromotedMessage(code, message string) promotedMessageRefusal {
	return promotedMessageRefusal{Code: code, refusalMessage: refusalMessage{Message: message}} // want `code and message.*outside apirefusal`
}

func copiedPromotedMessagePayload(refusal *promotedMessageRefusal, value string) {
	refusal.Code = value                                    // want `code and message.*outside apirefusal`
	refusal.Message = value                                 // want `code and message.*outside apirefusal`
	refusal.refusalMessage = refusalMessage{Message: value} // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal)                            // want `code and message.*outside apirefusal`
	refusal.Sub = value
	refusal.refusalMessage.Message = value // want `code and message.*outside apirefusal`
	refusal.refusalMessage.Sub = value
}

type pointerPromotedMessageRefusal struct {
	Code string `json:"code"`
	*refusalMessage
}

func copiedPointerPromotedMessagePayload(refusal *pointerPromotedMessageRefusal, value string) {
	refusal.Code = value                                     // want `code and message.*outside apirefusal`
	refusal.Message = value                                  // want `code and message.*outside apirefusal`
	refusal.refusalMessage = &refusalMessage{Message: value} // want `code and message.*outside apirefusal`
	refusal.Sub = value
	refusal.refusalMessage.Message = value // want `code and message.*outside apirefusal`
	refusal.refusalMessage.Sub = value
}

type recursiveMessage struct {
	*recursiveMessage
	Message string `json:"message"`
}

type recursiveMessageRefusal struct {
	Code string `json:"code"`
	*recursiveMessage
}

func copiedRecursiveMessagePayload(refusal *recursiveMessageRefusal, value string) {
	refusal.Code = value                                         // want `code and message.*outside apirefusal`
	refusal.Message = value                                      // want `code and message.*outside apirefusal`
	refusal.recursiveMessage = &recursiveMessage{Message: value} // want `code and message.*outside apirefusal`
}

type ignoredMessageWrapper struct {
	Code           string `json:"code"`
	refusalMessage `json:"-"`
}

type taggedMessageWrapper struct {
	Code           string `json:"code"`
	refusalMessage `json:"details"`
}

type minusMessageWrapper struct {
	Code           string `json:"code"`
	refusalMessage `json:"-,omitempty"`
}

func observedMessageWrappers(ignored *ignoredMessageWrapper, tagged *taggedMessageWrapper, minus *minusMessageWrapper, value string) {
	ignored.Code = value
	ignored.Message = value
	tagged.Code = value
	tagged.Message = value
	minus.Code = value
	minus.Message = value
}

type shadowedPayloadRefusal struct {
	Code  string `json:"code"`
	Cause string `json:"reason"`
	refusalMessage
	details
}

func observedShadowedPayload(refusal *shadowedPayloadRefusal, value string) {
	refusal.details = details{Reason: value}
	refusal.Reason = value
	refusal.details.Reason = value
	refusal.Cause = value // want `code and message.*outside apirefusal`
}

type shadowedPointerPayloadRefusal struct {
	Code  string `json:"code"`
	Cause string `json:"reason"`
	refusalMessage
	*details
}

func observedShadowedPointerPayload(refusal *shadowedPointerPayloadRefusal, value string) {
	refusal.details = &details{Reason: value}
	refusal.Reason = value
	(*refusal.details).Reason = value
	refusal.Cause = value // want `code and message.*outside apirefusal`
}

type conflictingDetails struct {
	Cause string `json:"reason"`
}

type ambiguousPayloadRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	details
	conflictingDetails
}

func observedAmbiguousPayload(refusal *ambiguousPayloadRefusal, value string) {
	refusal.details = details{Reason: value}
	refusal.details.Reason = value
	refusal.conflictingDetails = conflictingDetails{Cause: value}
	refusal.Cause = value
	refusal.Message = value // want `code and message.*outside apirefusal`
}

type ambiguousDirectPayloadRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Cause   string `json:"reason"`
	Reason  string `json:"reason"`
}

func observedAmbiguousDirectPayload(refusal *ambiguousDirectPayloadRefusal, value string) {
	refusal.Cause = value
	refusal.Reason = value
	refusal.Message = value // want `code and message.*outside apirefusal`
}

type plainReason struct {
	Reason string
}

type taggedReason struct {
	Cause string `json:"Reason"`
}

type taggedDominantPayloadRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	plainReason
	taggedReason
}

func copiedTaggedDominantPayload(refusal *taggedDominantPayloadRefusal, value string) {
	refusal.plainReason = plainReason{Reason: value}
	refusal.Reason = value
	refusal.plainReason.Reason = value
	refusal.taggedReason = taggedReason{Cause: value} // want `code and message.*outside apirefusal`
	refusal.Cause = value                             // want `code and message.*outside apirefusal`
	refusal.taggedReason.Cause = value                // want `code and message.*outside apirefusal`
}

type otherRefusalMessage struct {
	Content string `json:"message"`
}

type ambiguousMessageRefusal struct {
	Code string `json:"code"`
	refusalMessage
	otherRefusalMessage
}

func observedAmbiguousMessage(refusal *ambiguousMessageRefusal, value string) {
	refusal.Code = value
	refusal.Message = value
	refusal.refusalMessage.Message = value
	refusal.Content = value
	_, _ = json.Marshal(refusal)
}

type invalidTaggedMessageRefusal struct {
	Code           string `json:"code"`
	refusalMessage `json:"\\invalid"`
}

func copiedInvalidTaggedMessage(refusal *invalidTaggedMessageRefusal, value string) {
	refusal.Code = value                   // want `code and message.*outside apirefusal`
	refusal.refusalMessage.Message = value // want `code and message.*outside apirefusal`
}

type jsonObservation struct {
	seen bool
}

func (state jsonObservation) MarshalJSON() ([]byte, error) {
	return json.Marshal(state.seen)
}

type customObservationRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	jsonObservation
	issues []string
}

func copiedCustomObservation(refusal *customObservationRefusal) {
	refusal.jsonObservation = jsonObservation{seen: true} // want `code and message.*outside apirefusal`
	refusal.seen = true                                   // want `code and message.*outside apirefusal`
	refusal.jsonObservation.seen = true                   // want `code and message.*outside apirefusal`
	refusal.issues = []string{"observed"}
	refusal.Code = "observed"
}

type pointerCustomObservationRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	*jsonObservation
	issues []string
}

func copiedPointerCustomObservation(refusal *pointerCustomObservationRefusal) {
	refusal.jsonObservation = &jsonObservation{seen: true} // want `code and message.*outside apirefusal`
	refusal.jsonObservation.seen = true                    // want `code and message.*outside apirefusal`
	refusal.issues = []string{"observed"}
}

type pointerJSONObservation struct {
	seen bool
}

func (state *pointerJSONObservation) MarshalJSON() ([]byte, error) {
	return json.Marshal(state.seen)
}

type addressableCustomObservationRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	pointerJSONObservation
	issues []string
}

func copiedAddressableCustomObservation(refusal *addressableCustomObservationRefusal) {
	refusal.pointerJSONObservation = pointerJSONObservation{seen: true} // want `code and message.*outside apirefusal`
	refusal.pointerJSONObservation.seen = true                          // want `code and message.*outside apirefusal`
	refusal.issues = []string{"observed"}
	refusal.Code = "changed"    // want `code and message.*outside apirefusal`
	refusal.Message = "changed" // want `code and message.*outside apirefusal`
}

type ignoredCustomObservationRefusal struct {
	Code                    string `json:"code"`
	Message                 string `json:"message"`
	*pointerJSONObservation `json:"-"`
	issues                  []string
}

func copiedIgnoredCustomObservation(refusal *ignoredCustomObservationRefusal) {
	refusal.pointerJSONObservation = &pointerJSONObservation{seen: true} // want `code and message.*outside apirefusal`
	refusal.seen = true                                                  // want `code and message.*outside apirefusal`
	refusal.pointerJSONObservation.seen = true                           // want `code and message.*outside apirefusal`
	refusal.issues = []string{"observed"}
	refusal.Code = "observed"
	refusal.Message = "observed"
}

type nestedCustomObservationRefusal struct {
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Details jsonObservation `json:"details"`
}

func copiedNestedCustomObservation(refusal *nestedCustomObservationRefusal) {
	refusal.Details.seen = true // want `code and message.*outside apirefusal`
}

type textObservation struct {
	seen bool
}

func (state textObservation) MarshalText() ([]byte, error) {
	if state.seen {
		return []byte("seen"), nil
	}
	return nil, nil
}

type customTextObservationRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	textObservation
	issues []string
}

func copiedCustomTextObservation(refusal *customTextObservationRefusal) {
	refusal.textObservation = textObservation{seen: true} // want `code and message.*outside apirefusal`
	refusal.textObservation.seen = true                   // want `code and message.*outside apirefusal`
	refusal.issues = []string{"observed"}
	refusal.Message = "observed"
}

type pointerTextObservation struct {
	seen bool
}

func (state *pointerTextObservation) MarshalText() ([]byte, error) {
	if state.seen {
		return []byte("seen"), nil
	}
	return nil, nil
}

type pointerCustomTextObservationRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	pointerTextObservation
	issues []string
}

func copiedPointerCustomTextObservation(refusal *pointerCustomTextObservationRefusal) {
	refusal.pointerTextObservation = pointerTextObservation{seen: true} // want `code and message.*outside apirefusal`
	refusal.pointerTextObservation.seen = true                          // want `code and message.*outside apirefusal`
	refusal.issues = []string{"observed"}
	refusal.Code = "changed"    // want `code and message.*outside apirefusal`
	refusal.Message = "changed" // want `code and message.*outside apirefusal`
}

type ordinaryNestedMessage struct {
	Details refusalMessage `json:"details"`
}

func observedOrdinaryNestedMessage(value *ordinaryNestedMessage, message string) {
	value.Details.Message = message
}

type customAmbiguousMessageRefusal ambiguousMessageRefusal

func (refusal customAmbiguousMessageRefusal) MarshalJSON() ([]byte, error) {
	return []byte(`{"code":"fixed","message":"fixed"}`), nil
}

func copiedCustomAmbiguousMessage(code, message string) customAmbiguousMessageRefusal {
	return customAmbiguousMessageRefusal{Code: code, refusalMessage: refusalMessage{Message: message}} // want `code and message.*outside apirefusal`
}

func copiedCustomAmbiguousMessagePayload(refusal *customAmbiguousMessageRefusal, value string) {
	refusal.Code = value                   // want `code and message.*outside apirefusal`
	refusal.Message = value                // want `code and message.*outside apirefusal`
	refusal.refusalMessage.Message = value // want `code and message.*outside apirefusal`
	refusal.Content = value                // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal)           // want `code and message.*outside apirefusal`
}

func observedOrdinaryCustomMarshaler(state *jsonObservation) {
	state.seen = true
	_, _ = json.Marshal(state)
}

type invalidCustomAmbiguousMessageRefusal ambiguousMessageRefusal

func (refusal invalidCustomAmbiguousMessageRefusal) MarshalJSON() string {
	return "observed"
}

func observedInvalidCustomAmbiguousMessage(refusal *invalidCustomAmbiguousMessageRefusal, value string) {
	refusal.Code = value
	refusal.Message = value
	_, _ = json.Marshal(refusal)
}

type Meta struct {
	Cause string `json:"reason"`
	details
	Hidden  observation  `json:"-"`
	Pointer *observation `json:"-"`
	issues  []string
}

type omittedMetaRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Meta    `json:"meta,omitzero"`
	issues  []string
}

func copiedOmittedMetaPayload(refusal *omittedMetaRefusal, value string) {
	refusal.Reason = value                // want `code and message.*outside apirefusal`
	refusal.Meta.details.Reason = value   // want `code and message.*outside apirefusal`
	refusal.Hidden.seen = true            // want `code and message.*outside apirefusal`
	refusal.Meta.issues = []string{value} // want `code and message.*outside apirefusal`
	refusal.Cause = value                 // want `code and message.*outside apirefusal`
	refusal.Pointer.seen = true
	refusal.issues = []string{value}
}

type ordinaryMetaRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Meta    `json:"meta"`
}

func observedOrdinaryMetaPayload(refusal *ordinaryMetaRefusal, value string) {
	refusal.Reason = value
	refusal.Meta.details.Reason = value
	refusal.Hidden.seen = true
	refusal.Meta.issues = []string{value}
	refusal.Cause = value // want `code and message.*outside apirefusal`
}

type emptyMetaRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Meta    `json:"meta,omitempty"`
}

func observedEmptyMetaPayload(refusal *emptyMetaRefusal, value string) {
	refusal.Reason = value
	refusal.Hidden.seen = true
	refusal.Meta.issues = []string{value}
	refusal.Cause = value // want `code and message.*outside apirefusal`
}

type pointerOmittedMetaRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	*Meta   `json:"meta,omitzero"`
}

func observedPointerOmittedMetaPayload(refusal *pointerOmittedMetaRefusal, value string) {
	refusal.Reason = value
	refusal.Hidden.seen = true
	refusal.Meta.issues = []string{value}
	refusal.Cause = value // want `code and message.*outside apirefusal`
}

type metaContainer struct {
	Meta `json:"meta"`
}

type nestedOmittedMetaRefusal struct {
	Code      string        `json:"code"`
	Message   string        `json:"message"`
	Container metaContainer `json:"container,omitzero"`
}

func copiedNestedOmittedMetaPayload(refusal *nestedOmittedMetaRefusal, value string) {
	refusal.Container.Reason = value     // want `code and message.*outside apirefusal`
	refusal.Container.Hidden.seen = true // want `code and message.*outside apirefusal`
	refusal.Container.Cause = value      // want `code and message.*outside apirefusal`
	refusal.Container.Pointer.seen = true
}

type zeroMeta struct {
	Meta
	seen bool
}

func (meta *zeroMeta) IsZero() bool {
	return !meta.seen
}

type customZeroMetaRefusal struct {
	Code    string    `json:"code"`
	Message string    `json:"message"`
	Details *zeroMeta `json:"details,omitzero"`
	Value   zeroMeta  `json:"value,omitzero"`
	Empty   zeroMeta  `json:"empty,omitempty"`
}

func copiedCustomZeroMetaPayload(refusal *customZeroMetaRefusal, value string) {
	refusal.Details.Reason = value // want `code and message.*outside apirefusal`
	refusal.Details.seen = true    // want `code and message.*outside apirefusal`
	refusal.Value.Reason = value   // want `code and message.*outside apirefusal`
	refusal.Value.seen = true      // want `code and message.*outside apirefusal`
	refusal.Empty.Reason = value
	refusal.Empty.seen = true
	refusal.Empty.Cause = value // want `code and message.*outside apirefusal`
}

type zeroObservation struct {
	seen bool
}

func (state *zeroObservation) IsZero() bool {
	return !state.seen
}

type promotedZeroMeta struct {
	Meta
	zeroObservation
	issues []string
}

type promotedZeroMetaRefusal struct {
	Code    string           `json:"code"`
	Message string           `json:"message"`
	Details promotedZeroMeta `json:"details,omitzero"`
}

func copiedPromotedZeroMetaPayload(refusal *promotedZeroMetaRefusal, value string) {
	refusal.Details.seen = true   // want `code and message.*outside apirefusal`
	refusal.Details.Cause = value // want `code and message.*outside apirefusal`
	refusal.Details.Reason = value
	refusal.Details.issues = []string{value}
	refusal.Details.Hidden.seen = true
}

type rootCustomObservationRefusal struct {
	Code    string      `json:"code"`
	Message string      `json:"message"`
	Hidden  observation `json:"-"`
	issues  []string
}

func (refusal rootCustomObservationRefusal) MarshalJSON() ([]byte, error) {
	return json.Marshal(refusal.Hidden.seen)
}

func copiedRootCustomObservation(refusal *rootCustomObservationRefusal) {
	refusal.Hidden.seen = true            // want `code and message.*outside apirefusal`
	refusal.issues = []string{"observed"} // want `code and message.*outside apirefusal`
	refusal.Code = "changed"              // want `code and message.*outside apirefusal`
}

type nestedPromotedObservationRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details struct {
		jsonObservation
		Hidden observation `json:"-"`
		issues []string
	} `json:"details"`
}

func copiedNestedPromotedObservation(refusal *nestedPromotedObservationRefusal) {
	refusal.Details.seen = true                 // want `code and message.*outside apirefusal`
	refusal.Details.jsonObservation.seen = true // want `code and message.*outside apirefusal`
	refusal.Details.Hidden.seen = true
	refusal.Details.issues = []string{"observed"}
}

type pointerChainObservationRefusal struct {
	Code    string        `json:"code"`
	Message string        `json:"message"`
	Hidden  **observation `json:"-"`
	private **observation
	Visible **observation     `json:"visible"`
	Payload **details         `json:"payload"`
	Custom  **jsonObservation `json:"custom"`
}

func observedPointerChainState(refusal *pointerChainObservationRefusal, value string) {
	(**refusal.Hidden).seen = true
	(**refusal.private).seen = true
	(**refusal.Visible).seen = true
	(**refusal.Payload).Reason = value // want `code and message.*outside apirefusal`
	(**refusal.Custom).seen = true     // want `code and message.*outside apirefusal`
}

type omittedMetaEnvelope struct {
	Meta `json:"meta,omitzero"`
}

type promotedOmittedMetaRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	omittedMetaEnvelope
}

func copiedPromotedOmittedMetaPayload(refusal *promotedOmittedMetaRefusal, value string) {
	refusal.Reason = value     // want `code and message.*outside apirefusal`
	refusal.Hidden.seen = true // want `code and message.*outside apirefusal`
	refusal.Cause = value      // want `code and message.*outside apirefusal`
	refusal.Pointer.seen = true
}

type splitStrategyRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	pointerJSONObservation
	textObservation
	issues []string
}

func copiedSplitStrategyPayload(refusal *splitStrategyRefusal) {
	refusal.pointerJSONObservation.seen = true // want `code and message.*outside apirefusal`
	refusal.textObservation.seen = true        // want `code and message.*outside apirefusal`
	refusal.Code = "observed"
	refusal.Message = "observed"
	refusal.issues = []string{"observed"}
}

type nestedAddressableObservationRefusal struct {
	Code    string                               `json:"code"`
	Message string                               `json:"message"`
	Value   addressableCustomObservationRefusal  `json:"value"`
	Pointer *addressableCustomObservationRefusal `json:"pointer"`
}

func copiedNestedAddressableObservation(refusal *nestedAddressableObservationRefusal) {
	refusal.Value.Code = "changed"                     // want `code and message.*outside apirefusal`
	refusal.Value.Message = "changed"                  // want `code and message.*outside apirefusal`
	refusal.Value.pointerJSONObservation.seen = true   // want `code and message.*outside apirefusal`
	refusal.Pointer.pointerJSONObservation.seen = true // want `code and message.*outside apirefusal`
	refusal.Pointer.Code = "observed"
	refusal.Pointer.Message = "observed"
	refusal.Value.issues = []string{"observed"}
	refusal.Pointer.issues = []string{"observed"}
}

type holderStrategyRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Holder  *struct {
		Entry splitStrategyRefusal `json:"entry"`
	} `json:"holder"`
	Value struct {
		Entry splitStrategyRefusal `json:"entry"`
	} `json:"value"`
}

func copiedHolderStrategyPayload(refusal *holderStrategyRefusal) {
	refusal.Holder.Entry.textObservation.seen = true
	refusal.Holder.Entry.pointerJSONObservation.seen = true // want `code and message.*outside apirefusal`
	refusal.Holder.Entry.Code = "observed"
	refusal.Holder.Entry.issues = []string{"observed"}
	refusal.Value.Entry.textObservation.seen = true        // want `code and message.*outside apirefusal`
	refusal.Value.Entry.pointerJSONObservation.seen = true // want `code and message.*outside apirefusal`
	refusal.Value.Entry.Code = "observed"
}

type childStrategyRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	pointerJSONObservation
	Child   pointerJSONObservation  `json:"child"`
	Pointer *pointerJSONObservation `json:"pointer"`
	issues  []string
}

func copiedChildStrategyPayload(refusal *childStrategyRefusal) {
	refusal.Child.seen = true
	refusal.Pointer.seen = true                // want `code and message.*outside apirefusal`
	refusal.pointerJSONObservation.seen = true // want `code and message.*outside apirefusal`
	refusal.Code = "changed"                   // want `code and message.*outside apirefusal`
	refusal.Message = "changed"                // want `code and message.*outside apirefusal`
	refusal.issues = []string{"observed"}
}

type ordinaryChildStrategyRefusal struct {
	Code    string                 `json:"code"`
	Message string                 `json:"message"`
	Child   pointerJSONObservation `json:"child"`
}

func copiedOrdinaryChildStrategyPayload(refusal *ordinaryChildStrategyRefusal) {
	refusal.Child.seen = true // want `code and message.*outside apirefusal`
}

type strategyHolder struct {
	Entry splitStrategyRefusal `json:"entry"`
}

type promotedPointerStrategyRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	*strategyHolder
}

func copiedPromotedPointerStrategyPayload(refusal *promotedPointerStrategyRefusal) {
	refusal.Entry.textObservation.seen = true
	refusal.Entry.pointerJSONObservation.seen = true // want `code and message.*outside apirefusal`
	refusal.Entry.Code = "observed"
}

type promotedValueStrategyRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	strategyHolder
}

func copiedPromotedValueStrategyPayload(refusal *promotedValueStrategyRefusal) {
	refusal.Entry.textObservation.seen = true        // want `code and message.*outside apirefusal`
	refusal.Entry.pointerJSONObservation.seen = true // want `code and message.*outside apirefusal`
	refusal.Entry.Code = "observed"
}

type leftIdentityAlias = struct {
	strategyHolder
}

type rightIdentityAlias = struct {
	strategyHolder
}

type aliasIdentityRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	*leftIdentityAlias
	rightIdentityAlias
}

func copiedAliasIdentityPayload(refusal *aliasIdentityRefusal) {
	refusal.leftIdentityAlias.Entry.pointerJSONObservation.seen = true // want `code and message.*outside apirefusal`
	refusal.leftIdentityAlias.Entry.textObservation.seen = true
	refusal.rightIdentityAlias.Entry.pointerJSONObservation.seen = true
	refusal.rightIdentityAlias.Entry.textObservation.seen = true
	refusal.Code = "changed" // want `code and message.*outside apirefusal`
}

type leftIdentityDefined struct {
	strategyHolder
}

type rightIdentityDefined leftIdentityDefined

type definedIdentityRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	*leftIdentityDefined
	rightIdentityDefined
}

func observedDefinedIdentityPayload(refusal *definedIdentityRefusal) {
	refusal.leftIdentityDefined.Entry.pointerJSONObservation.seen = true
	refusal.leftIdentityDefined.Entry.textObservation.seen = true
	refusal.rightIdentityDefined.Entry.pointerJSONObservation.seen = true
	refusal.rightIdentityDefined.Entry.textObservation.seen = true
	refusal.Message = "changed" // want `code and message.*outside apirefusal`
}

type identityBox[T any] struct {
	refusalMessage
}

type fixedIdentityBox = identityBox[int]

type singletonIdentityFrame[T int] struct {
	Code string `json:"code"`
	identityBox[T]
	fixedIdentityBox
}

func copiedSingletonIdentity[T int](refusal *singletonIdentityFrame[T], value string) {
	refusal.Code = value                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = value // want `code and message.*outside apirefusal`
	refusal.fixedIdentityBox.Message = value
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

type distinctIdentityFrame struct {
	Code string `json:"code"`
	identityBox[string]
	fixedIdentityBox
}

func observedDistinctIdentity(refusal *distinctIdentityFrame, value string) {
	refusal.Code = value
	refusal.identityBox.Message = value
	refusal.fixedIdentityBox.Message = value
	_, _ = json.Marshal(refusal)
}

type broadIdentityFrame[T ~int] struct {
	Code string `json:"code"`
	identityBox[T]
	fixedIdentityBox
}

func observedBroadIdentity[T ~int](refusal *broadIdentityFrame[T], value string) {
	refusal.Code = value
	refusal.identityBox.Message = value
	refusal.fixedIdentityBox.Message = value
	_, _ = json.Marshal(refusal)
}

type multiIdentityFrame[T int | string] struct {
	Code string `json:"code"`
	identityBox[T]
	fixedIdentityBox
}

func observedMultiIdentity[T int | string](refusal *multiIdentityFrame[T], value string) {
	refusal.Code = value
	refusal.identityBox.Message = value
	refusal.fixedIdentityBox.Message = value
	_, _ = json.Marshal(refusal)
}

type identityInt int
type fixedDefinedIdentityBox = identityBox[identityInt]

type definedSingletonIdentityFrame[T identityInt] struct {
	Code string `json:"code"`
	identityBox[T]
	fixedDefinedIdentityBox
}

func copiedDefinedSingletonIdentity[T identityInt](refusal *definedSingletonIdentityFrame[T], value string) {
	refusal.Code = value                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = value // want `code and message.*outside apirefusal`
	refusal.fixedDefinedIdentityBox.Message = value
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

type distinctDefinedIdentityFrame[T identityInt] struct {
	Code string `json:"code"`
	identityBox[T]
	fixedIdentityBox
}

func observedDistinctDefinedIdentity[T identityInt](refusal *distinctDefinedIdentityFrame[T], value string) {
	refusal.Code = value
	refusal.identityBox.Message = value
	refusal.fixedIdentityBox.Message = value
	_, _ = json.Marshal(refusal)
}

type exactIdentityInt interface {
	int
}

type wrappedSingletonIdentityFrame[T exactIdentityInt] struct {
	Code string `json:"code"`
	identityBox[T]
	fixedIdentityBox
}

func copiedWrappedSingletonIdentity[T exactIdentityInt](refusal *wrappedSingletonIdentityFrame[T], value string) {
	refusal.Code = value                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = value // want `code and message.*outside apirefusal`
	refusal.fixedIdentityBox.Message = value
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

type otherIdentityBox[T any] = identityBox[T]

type compositeIdentityFrame[A, B any] struct {
	Code string `json:"code"`
	identityBox[A]
	otherIdentityBox[B]
}

func copiedCompositeIdentity[T int](
	pointer *compositeIdentityFrame[*T, *int],
	slice *compositeIdentityFrame[[]T, []int],
	array *compositeIdentityFrame[[2]T, [2]int],
	mapping *compositeIdentityFrame[map[T]*T, map[int]*int],
	channel *compositeIdentityFrame[<-chan T, <-chan int],
	callable *compositeIdentityFrame[func(T, ...*T) ([]T, error), func(int, ...*int) ([]int, error)],
	record *compositeIdentityFrame[struct {
		value    T `json:"value"`
		*details `json:"details"`
	}, struct {
		value    int `json:"value"`
		*details `json:"details"`
	}],
	contract *compositeIdentityFrame[interface{ Value() *T }, interface{ Value() *int }],
) {
	pointer.Code = "changed"                // want `code and message.*outside apirefusal`
	pointer.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	pointer.otherIdentityBox.Message = "observed"
	_, _ = json.Marshal(pointer)             // want `code and message.*outside apirefusal`
	slice.Code = "changed"                   // want `code and message.*outside apirefusal`
	slice.identityBox.Message = "changed"    // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(slice)               // want `code and message.*outside apirefusal`
	array.Code = "changed"                   // want `code and message.*outside apirefusal`
	array.identityBox.Message = "changed"    // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(array)               // want `code and message.*outside apirefusal`
	mapping.Code = "changed"                 // want `code and message.*outside apirefusal`
	mapping.identityBox.Message = "changed"  // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(mapping)             // want `code and message.*outside apirefusal`
	channel.Code = "changed"                 // want `code and message.*outside apirefusal`
	channel.identityBox.Message = "changed"  // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(channel)             // want `code and message.*outside apirefusal`
	callable.Code = "changed"                // want `code and message.*outside apirefusal`
	callable.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(callable)            // want `code and message.*outside apirefusal`
	record.Code = "changed"                  // want `code and message.*outside apirefusal`
	record.identityBox.Message = "changed"   // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(record)              // want `code and message.*outside apirefusal`
	contract.Code = "changed"                // want `code and message.*outside apirefusal`
	contract.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(contract)            // want `code and message.*outside apirefusal`
}

func copiedAnonymousCompositeIdentity[T int](refusal *struct {
	Code string `json:"code"`
	identityBox[*T]
	otherIdentityBox[*int]
}) {
	refusal.Code = "changed"                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal)            // want `code and message.*outside apirefusal`
}

type definedIdentityPointer *int

func observedDistinctCompositeIdentity[T int, U ~int, V int | string](
	defined *compositeIdentityFrame[*T, definedIdentityPointer],
	broad *compositeIdentityFrame[*U, *int],
	multiple *compositeIdentityFrame[*V, *int],
	tagged *compositeIdentityFrame[struct {
		Value T `json:"left"`
	}, struct {
		Value int `json:"right"`
	}],
	fieldName *compositeIdentityFrame[struct{ Left T }, struct{ Right int }],
	length *compositeIdentityFrame[[2]T, [3]int],
	direction *compositeIdentityFrame[<-chan T, chan int],
	variadic *compositeIdentityFrame[func(...T), func([]int)],
	method *compositeIdentityFrame[interface{ Left() T }, interface{ Right() int }],
) {
	defined.Code = "observed"
	defined.identityBox.Message = "observed"
	_, _ = json.Marshal(defined)
	broad.Code = "observed"
	_, _ = json.Marshal(broad)
	multiple.Code = "observed"
	_, _ = json.Marshal(multiple)
	tagged.Code = "observed"
	_, _ = json.Marshal(tagged)
	fieldName.Code = "observed"
	_, _ = json.Marshal(fieldName)
	length.Code = "observed"
	_, _ = json.Marshal(length)
	direction.Code = "observed"
	_, _ = json.Marshal(direction)
	variadic.Code = "observed"
	_, _ = json.Marshal(variadic)
	method.Code = "observed"
	_, _ = json.Marshal(method)
}

type intersectedIdentityFrame[T interface {
	int | string
	~int
}] struct {
	Code string `json:"code"`
	identityBox[T]
	fixedIdentityBox
}

func copiedIntersectedIdentity[T interface {
	int | string
	~int
}](refusal *intersectedIdentityFrame[T], value string) {
	refusal.Code = value                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = value // want `code and message.*outside apirefusal`
	refusal.fixedIdentityBox.Message = value
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

type survivingIdentityFrame[T interface {
	int | string
	~int | ~string
}] struct {
	Code string `json:"code"`
	identityBox[T]
	fixedIdentityBox
}

func observedSurvivingIdentity[T interface {
	int | string
	~int | ~string
}](refusal *survivingIdentityFrame[T], value string) {
	refusal.Code = value
	refusal.identityBox.Message = value
	_, _ = json.Marshal(refusal)
}

type unboundedIdentityFrame[T interface {
	~int | string
	~int
}] struct {
	Code string `json:"code"`
	identityBox[T]
	fixedIdentityBox
}

func observedUnboundedIdentity[T interface {
	~int | string
	~int
}](refusal *unboundedIdentityFrame[T], value string) {
	refusal.Code = value
	refusal.identityBox.Message = value
	_, _ = json.Marshal(refusal)
}

type distinctIntersectedIdentityFrame[T interface {
	int | identityInt | string
	~int
}] struct {
	Code string `json:"code"`
	identityBox[T]
	fixedIdentityBox
}

func observedDistinctIntersectedIdentity[T interface {
	int | identityInt | string
	~int
}](refusal *distinctIntersectedIdentityFrame[T], value string) {
	refusal.Code = value
	refusal.identityBox.Message = value
	_, _ = json.Marshal(refusal)
}

func copiedCapturedCompositeIdentity[T int](value string) {
	type capturedFrame struct {
		Code string `json:"code"`
		identityBox[*T]
		otherIdentityBox[*int]
	}
	var refusal capturedFrame
	refusal.Code = value                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = value // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(&refusal)       // want `code and message.*outside apirefusal`
}

func copiedDependentIdentity[T int, U interface{ *T }](
	dependent *compositeIdentityFrame[U, *T],
	concrete *compositeIdentityFrame[U, *int],
) {
	dependent.Code = "changed"                // want `code and message.*outside apirefusal`
	dependent.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	dependent.otherIdentityBox.Message = "observed"
	_, _ = json.Marshal(dependent)           // want `code and message.*outside apirefusal`
	concrete.Code = "changed"                // want `code and message.*outside apirefusal`
	concrete.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	concrete.otherIdentityBox.Message = "observed"
	_, _ = json.Marshal(concrete) // want `code and message.*outside apirefusal`
}

func copiedDependentChainIdentity[T int, U interface{ *T }, V interface{ []U }](refusal *compositeIdentityFrame[V, []*int]) {
	refusal.Code = "changed"                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	refusal.otherIdentityBox.Message = "observed"
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func observedDependentDistinctIdentity[T identityInt, U interface{ *T }](refusal *compositeIdentityFrame[U, *int]) {
	refusal.Code = "observed"
	refusal.identityBox.Message = "observed"
	_, _ = json.Marshal(refusal)
}

func observedSelfDependentIdentity[T interface{ *T }](refusal *compositeIdentityFrame[T, *T]) {
	refusal.Code = "observed"
	refusal.identityBox.Message = "observed"
	refusal.otherIdentityBox.Message = "observed"
	_, _ = json.Marshal(refusal)
}

func observedMutualDependentIdentity[T interface{ *U }, U interface{ *T }](refusal *compositeIdentityFrame[T, U]) {
	refusal.Code = "observed"
	refusal.identityBox.Message = "observed"
	refusal.otherIdentityBox.Message = "observed"
	_, _ = json.Marshal(refusal)
}

func observedCompositeDependentCycle[T interface{ *T }](refusal *compositeIdentityFrame[func(T) []T, func(*T) []*T]) {
	refusal.Code = "observed"
	refusal.identityBox.Message = "observed"
	_, _ = json.Marshal(refusal)
}

type pointerIdentity[T any] interface {
	*T
}

func copiedNamedDependentIdentity[T int, U pointerIdentity[T]](refusal *compositeIdentityFrame[U, *int]) {
	refusal.Code = "changed"                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	refusal.otherIdentityBox.Message = "observed"
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func copiedMethodPointerIdentity[T any, U interface {
	*T
	Seen() bool
}](refusal *compositeIdentityFrame[U, *T]) {
	refusal.Code = "changed"                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal)            // want `code and message.*outside apirefusal`
}

func copiedBroadDependentIdentity[T interface{ ~*T }, U interface{ []T }](refusal *compositeIdentityFrame[U, []T]) {
	refusal.Code = "changed"                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal)            // want `code and message.*outside apirefusal`
}

func copiedMixedIdentity[T interface {
	int | ~string
	~int
}](refusal *compositeIdentityFrame[T, int]) {
	refusal.Code = "changed"                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	refusal.otherIdentityBox.Message = "observed"
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func copiedDependentUnionIdentity[T int, U interface {
	*T | string
	*int
}](refusal *compositeIdentityFrame[U, *int]) {
	refusal.Code = "changed"                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal)            // want `code and message.*outside apirefusal`
}

func copiedDefinedUnionIdentity[T identityInt, U interface {
	*T | string
	*int | string
}](refusal *compositeIdentityFrame[U, string]) {
	refusal.Code = "changed"                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal)            // want `code and message.*outside apirefusal`
}

func observedDependentUnionIdentity[T int, U interface {
	*T | string
	*int | string
}](refusal *compositeIdentityFrame[U, string]) {
	refusal.Code = "observed"
	refusal.identityBox.Message = "observed"
	_, _ = json.Marshal(refusal)
}

func observedUnresolvedUnionIdentity[V ~int, U interface {
	*V | string
	*int | string
}](refusal *compositeIdentityFrame[U, string]) {
	refusal.Code = "observed"
	refusal.identityBox.Message = "observed"
	_, _ = json.Marshal(refusal)
}

type duplicateIdentity0 interface{ int }
type duplicateIdentity1 interface {
	duplicateIdentity0 | duplicateIdentity0
}
type duplicateIdentity2 interface {
	duplicateIdentity1 | duplicateIdentity1
}
type duplicateIdentity3 interface {
	duplicateIdentity2 | duplicateIdentity2
}
type duplicateIdentityText interface{ string }
type duplicateIdentityChoice interface {
	duplicateIdentity3 | duplicateIdentityText
}

func copiedDuplicateUnionIdentity[T duplicateIdentity3](refusal *compositeIdentityFrame[*T, *int]) {
	refusal.Code = "changed"                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal)            // want `code and message.*outside apirefusal`
}

func observedDuplicateUnionChoice[T duplicateIdentityChoice](refusal *compositeIdentityFrame[*T, *int]) {
	refusal.Code = "observed"
	refusal.identityBox.Message = "observed"
	_, _ = json.Marshal(refusal)
}

type identityEncoder[T byte] struct {
	seen bool
}

func (encoder identityEncoder[T]) MarshalJSON() ([]T, error) {
	return nil, nil
}

type encodedIdentityFrame[T byte] struct {
	compositeIdentityFrame[*T, *byte]
	identityEncoder[T] `json:"-"`
}

func copiedEncodedIdentity[T byte](refusal *encodedIdentityFrame[T]) {
	refusal.Code = "observed"
	refusal.identityEncoder.seen = true // want `code and message.*outside apirefusal`
	refusal.seen = true                 // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal)        // want `code and message.*outside apirefusal`
}

type identityTextEncoder[T byte] struct {
	seen bool
}

func (encoder identityTextEncoder[T]) MarshalText() ([]T, error) {
	return nil, nil
}

type textEncodedIdentityFrame[T byte] struct {
	compositeIdentityFrame[*T, *byte]
	identityTextEncoder[T] `json:"-"`
}

func copiedTextEncodedIdentity[T byte](refusal *textEncodedIdentityFrame[T]) {
	refusal.Code = "observed"
	refusal.identityTextEncoder.seen = true // want `code and message.*outside apirefusal`
}

type identityByte byte

type definedIdentityEncoder[T identityByte] struct {
	seen bool
}

func (encoder definedIdentityEncoder[T]) MarshalJSON() ([]T, error) {
	return nil, nil
}

type definedEncodedIdentityFrame[T identityByte] struct {
	compositeIdentityFrame[*T, *identityByte]
	definedIdentityEncoder[T] `json:"-"`
}

func copiedDefinedEncodedIdentity[T identityByte](refusal *definedEncodedIdentityFrame[T]) {
	refusal.Code = "changed" // want `code and message.*outside apirefusal`
	refusal.definedIdentityEncoder.seen = true
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

type identityZero[T bool] struct {
	seen bool
}

func (zero *identityZero[T]) IsZero() T {
	var empty T
	return empty
}

type zeroIdentityRefusal[T bool] struct {
	Code    string           `json:"code"`
	Message string           `json:"message"`
	Details *identityZero[T] `json:"details,omitzero"`
}

func copiedZeroIdentity[T bool](refusal *zeroIdentityRefusal[T]) {
	refusal.Details.seen = true // want `code and message.*outside apirefusal`
}

type identityBool bool

type definedIdentityZero[T identityBool] struct {
	seen bool
}

func (zero *definedIdentityZero[T]) IsZero() T {
	var empty T
	return empty
}

type definedZeroIdentityRefusal[T identityBool] struct {
	Code    string                  `json:"code"`
	Message string                  `json:"message"`
	Details *definedIdentityZero[T] `json:"details,omitzero"`
}

func observedDefinedZeroIdentity[T identityBool](refusal *definedZeroIdentityRefusal[T]) {
	refusal.Details.seen = true
}

type methodIdentityInt int

func (methodIdentityInt) IdentityMethod() {}

type otherMethodIdentityInt int

func (otherMethodIdentityInt) IdentityMethod() {}

type distinctMethodIdentityInt methodIdentityInt

func copiedMethodConstraintIdentity[T interface {
	int | methodIdentityInt
	IdentityMethod()
}](refusal *compositeIdentityFrame[T, methodIdentityInt]) {
	refusal.Code = "changed"                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	refusal.otherIdentityBox.Message = "observed"
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func copiedDefinedMethodConstraintIdentity[T interface {
	distinctMethodIdentityInt | methodIdentityInt
	IdentityMethod()
}](refusal *compositeIdentityFrame[T, methodIdentityInt]) {
	refusal.Code = "changed"                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal)            // want `code and message.*outside apirefusal`
}

func observedMethodConstraintSurvivors[T interface {
	methodIdentityInt | otherMethodIdentityInt
	IdentityMethod()
}](refusal *compositeIdentityFrame[T, methodIdentityInt]) {
	refusal.Code = "observed"
	refusal.identityBox.Message = "observed"
	_, _ = json.Marshal(refusal)
}

func copiedComparableConstraintIdentity[T interface {
	[]int | int
	comparable
}](refusal *compositeIdentityFrame[T, int]) {
	refusal.Code = "changed"                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	refusal.otherIdentityBox.Message = "observed"
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func observedComparableConstraintSurvivors[T interface {
	int | identityInt
	comparable
}](refusal *compositeIdentityFrame[T, int]) {
	refusal.Code = "observed"
	refusal.identityBox.Message = "observed"
	_, _ = json.Marshal(refusal)
}

func observedOpenComparableConstraint[V any, T interface {
	struct{ Value V } | int
	comparable
}](refusal *compositeIdentityFrame[T, int]) {
	refusal.Code = "observed"
	refusal.identityBox.Message = "observed"
	_, _ = json.Marshal(refusal)
}

type signatureMethodIdentityInt int

func (signatureMethodIdentityInt) IdentityValue() int { return 0 }

func copiedDependentMethodConstraint[V int, T interface {
	int | signatureMethodIdentityInt
	IdentityValue() V
}](refusal *compositeIdentityFrame[T, signatureMethodIdentityInt]) {
	refusal.Code = "changed"                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal)            // want `code and message.*outside apirefusal`
}

type genericMethodIdentityInt[V any] int

func (value genericMethodIdentityInt[V]) IdentityValue() V {
	var result V
	return result
}

func observedOpenMethodConstraint[V any, T interface {
	signatureMethodIdentityInt | genericMethodIdentityInt[V]
	IdentityValue() V
}](refusal *compositeIdentityFrame[T, signatureMethodIdentityInt]) {
	refusal.Code = "observed"
	refusal.identityBox.Message = "observed"
	_, _ = json.Marshal(refusal)
}

func copiedConstraintCacheOrder[T int, U interface {
	*T | string
	*int | string
}, V interface{ string }](
	first *compositeIdentityFrame[func(U, V), func(U, string)],
	second *compositeIdentityFrame[func(V, U), func(string, U)],
) {
	first.Code = "changed"                // want `code and message.*outside apirefusal`
	first.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	first.otherIdentityBox.Message = "observed"
	_, _ = json.Marshal(first)             // want `code and message.*outside apirefusal`
	second.Code = "changed"                // want `code and message.*outside apirefusal`
	second.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	second.otherIdentityBox.Message = "observed"
	_, _ = json.Marshal(second) // want `code and message.*outside apirefusal`
}

func observedConstraintCacheOrder[T int, U interface {
	*T | string
	*int | string
}, V interface{ string }](
	first *compositeIdentityFrame[func(V, U), func(string, string)],
	second *compositeIdentityFrame[func(U, V), func(string, string)],
) {
	first.Code = "observed"
	first.identityBox.Message = "observed"
	_, _ = json.Marshal(first)
	second.Code = "observed"
	second.identityBox.Message = "observed"
	_, _ = json.Marshal(second)
}

func copiedIndependentExactBound[T any, U interface {
	*T | string
	string
}](refusal *compositeIdentityFrame[U, string]) {
	refusal.Code = "changed"                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	refusal.otherIdentityBox.Message = "observed"
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func copiedRedundantCyclicBound[T interface {
	int
	any | *T
}](refusal *compositeIdentityFrame[T, int]) {
	refusal.Code = "changed"                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal)            // want `code and message.*outside apirefusal`
}

func observedRedundantCyclicAlternatives[T interface {
	int | string
	any | *T
}](refusal *compositeIdentityFrame[T, int]) {
	refusal.Code = "observed"
	refusal.identityBox.Message = "observed"
	_, _ = json.Marshal(refusal)
}

type methodOwnedJSON struct {
	seen bool
}

func (methodOwnedJSON) MarshalJSON[B byte]() ([]B, error) {
	return nil, nil
}

type methodOwnedJSONRefusal struct {
	Code            string `json:"code"`
	Message         string `json:"message"`
	methodOwnedJSON `json:"-"`
}

func copiedMethodOwnedJSON(refusal *methodOwnedJSONRefusal) {
	refusal.Code = "changed"    // want `code and message.*outside apirefusal`
	refusal.Message = "changed" // want `code and message.*outside apirefusal`
	refusal.methodOwnedJSON.seen = true
}

type methodOwnedText struct {
	seen bool
}

func (methodOwnedText) MarshalText[B byte]() ([]B, error) {
	return nil, nil
}

type methodOwnedTextRefusal struct {
	Code            string `json:"code"`
	Message         string `json:"message"`
	methodOwnedText `json:"-"`
}

func copiedMethodOwnedText(refusal *methodOwnedTextRefusal) {
	refusal.Code = "changed" // want `code and message.*outside apirefusal`
	refusal.methodOwnedText.seen = true
}

type methodOwnedZero struct {
	seen bool
}

func (*methodOwnedZero) IsZero[B bool]() B {
	var empty B
	return empty
}

type methodOwnedZeroRefusal struct {
	Code    string           `json:"code"`
	Message string           `json:"message"`
	Details *methodOwnedZero `json:"details,omitzero"`
}

func observedMethodOwnedZero(refusal *methodOwnedZeroRefusal) {
	refusal.Details.seen = true
}

type sharedFunctionIdentity[P any] interface {
	func(P, P)
}

type duplicateFunctionIdentity[P any] interface {
	sharedFunctionIdentity[P] | sharedFunctionIdentity[P]
}

func copiedSharedFunctionIdentity[A int, B duplicateFunctionIdentity[A], C duplicateFunctionIdentity[B]](
	refusal *compositeIdentityFrame[C, func(func(int, int), func(int, int))],
) {
	refusal.Code = "changed"                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	refusal.otherIdentityBox.Message = "observed"
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func observedSharedFunctionIdentity[A int, B duplicateFunctionIdentity[A], C duplicateFunctionIdentity[B]](
	refusal *compositeIdentityFrame[C, string],
) {
	refusal.Code = "observed"
	refusal.identityBox.Message = "observed"
	_, _ = json.Marshal(refusal)
}

func copiedIndependentCyclicIntersection[T interface {
	*int
	*int | *T
}](refusal *compositeIdentityFrame[T, *int]) {
	refusal.Code = "changed"                // want `code and message.*outside apirefusal`
	refusal.identityBox.Message = "changed" // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal)            // want `code and message.*outside apirefusal`
}

type recursiveIdentityLink interface {
	Next() interface{ recursiveIdentityLink }
}

type recursiveIdentitySlice interface {
	[]interface{ recursiveIdentityLink }
}

func copiedRecursiveInterfaceIdentity[T interface {
	recursiveIdentitySlice
	recursiveIdentitySlice
}, U recursiveIdentitySlice](
	first *compositeIdentityFrame[T, U],
	reversed *compositeIdentityFrame[U, T],
) {
	first.Code = "changed"        // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(first)    // want `code and message.*outside apirefusal`
	reversed.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(reversed) // want `code and message.*outside apirefusal`
}

func observedRecursiveInterfaceIdentity[T interface {
	recursiveIdentitySlice
	recursiveIdentitySlice
}](refusal *compositeIdentityFrame[T, string]) {
	refusal.Code = "observed"
	_, _ = json.Marshal(refusal)
}

func observedHiddenParameterCycle[X any, T interface{ func(X, T) }](refusal *compositeIdentityFrame[T, func(X, T)]) {
	refusal.Code = "observed"
	_, _ = json.Marshal(refusal)
}

func observedReversedHiddenParameterCycle[X any, T interface{ func(T, X) }](refusal *compositeIdentityFrame[T, func(T, X)]) {
	refusal.Code = "observed"
	_, _ = json.Marshal(refusal)
}

func copiedOpenNonrecursiveIdentity[X any, T interface{ func(X, int) }](refusal *compositeIdentityFrame[T, func(X, int)]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func observedHiddenComparabilityCycle[X any, U interface {
	struct {
		Open  X
		Again U
	}
}, T interface {
	[1]U | int
	comparable
}](refusal *compositeIdentityFrame[T, int]) {
	refusal.Code = "observed"
	_, _ = json.Marshal(refusal)
}

func observedReversedHiddenComparabilityCycle[X any, U interface {
	struct {
		Again U
		Open  X
	}
}, T interface {
	comparable
	int | [1]U
}](refusal *compositeIdentityFrame[T, int]) {
	refusal.Code = "observed"
	_, _ = json.Marshal(refusal)
}

type settledIdentity0 = int
type settledIdentity1 = func(settledIdentity0, settledIdentity0)
type settledIdentity2 = func(settledIdentity1, settledIdentity1)
type settledIdentity3 = func(settledIdentity2, settledIdentity2)
type settledIdentity4 = func(settledIdentity3, settledIdentity3)

func copiedSettledSharedIdentity[T interface{ settledIdentity4 }](refusal *compositeIdentityFrame[T, settledIdentity4]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func observedSettledSharedIdentity[T interface{ settledIdentity4 }](refusal *compositeIdentityFrame[T, string]) {
	refusal.Code = "observed"
	_, _ = json.Marshal(refusal)
}

type comparableIdentity0 int
type comparableIdentity1 struct{ A, B [0]comparableIdentity0 }
type comparableIdentity2 struct{ A, B [0]comparableIdentity1 }
type comparableIdentity3 struct{ A, B [0]comparableIdentity2 }
type comparableIdentity4 struct{ A, B [0]comparableIdentity3 }

func copiedComparableSharedIdentity[T interface {
	comparableIdentity4 | []int
	comparable
}](refusal *compositeIdentityFrame[T, comparableIdentity4]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func observedComparableSharedIdentity[T interface {
	comparableIdentity4 | identityInt
	comparable
}](refusal *compositeIdentityFrame[T, comparableIdentity4]) {
	refusal.Code = "observed"
	_, _ = json.Marshal(refusal)
}

func observedUnknownSharedIdentity[X, Y any, A sharedFunctionIdentity[X], B sharedFunctionIdentity[A], C sharedFunctionIdentity[Y], D sharedFunctionIdentity[C]](
	first *compositeIdentityFrame[B, D],
	reversed *compositeIdentityFrame[D, B],
) {
	first.Code = "observed"
	_, _ = json.Marshal(first)
	reversed.Code = "observed"
	_, _ = json.Marshal(reversed)
}

func copiedUnknownSharedSiblingIdentity[X any, A sharedFunctionIdentity[X], B sharedFunctionIdentity[A]](refusal *compositeIdentityFrame[B, func(func(X, X), func(X, X))]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func copiedSymbolicIndependentBound[X, Y any, T interface {
	*X | *Y
	*Y
}](refusal *compositeIdentityFrame[T, *Y]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func copiedReversedSymbolicIndependentBound[X, Y any, T interface {
	*Y
	*Y | *X
}](refusal *compositeIdentityFrame[*Y, T]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func observedSymbolicAlternatives[X, Y any, T interface{ *X | *Y }](refusal *compositeIdentityFrame[T, *Y]) {
	refusal.Code = "observed"
	_, _ = json.Marshal(refusal)
}

func copiedEliminatedCyclicAlternative[X any, T interface {
	func(X, int)
	func(X, int) | func(T, string)
}](refusal *compositeIdentityFrame[T, func(X, int)]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func copiedReversedEliminatedCyclicAlternative[X any, T interface {
	func(int, X) | func(string, T)
	func(int, X)
}](refusal *compositeIdentityFrame[func(int, X), T]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

type strictlyComparableIdentity comparable

func copiedDefinedComparableIdentity[T interface {
	[]int | int
	strictlyComparableIdentity
}](refusal *compositeIdentityFrame[T, int]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func copiedReversedDefinedComparableIdentity[T interface {
	strictlyComparableIdentity
	int | []int
}](refusal *compositeIdentityFrame[int, T]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func observedDefinedComparableAlternatives[T interface {
	strictlyComparableIdentity
	int | identityInt
}](refusal *compositeIdentityFrame[T, int]) {
	refusal.Code = "observed"
	_, _ = json.Marshal(refusal)
}

func copiedIncomparableParameterBound[V ~[]int, T interface {
	struct{ Value V } | int
	comparable
}](refusal *compositeIdentityFrame[T, int]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func copiedReversedIncomparableParameterBound[V ~[]int, T interface {
	comparable
	int | struct{ Value V }
}](refusal *compositeIdentityFrame[int, T]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

type candidateGoodIdentity int
type candidateBadIdentity int

func (candidateGoodIdentity) Value() candidateGoodIdentity { return 0 }
func (candidateBadIdentity) Value() candidateGoodIdentity  { return 0 }

func copiedCandidateLocalMethod[T interface {
	candidateGoodIdentity | candidateBadIdentity
	Value() T
}](refusal *compositeIdentityFrame[T, candidateGoodIdentity]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func copiedReversedCandidateLocalMethod[T interface {
	candidateBadIdentity | candidateGoodIdentity
	Value() T
}](refusal *compositeIdentityFrame[candidateGoodIdentity, T]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

type candidateOtherIdentity int

func (candidateOtherIdentity) Value() candidateOtherIdentity { return 0 }

func observedCandidateLocalMethodAlternatives[T interface {
	candidateGoodIdentity | candidateOtherIdentity
	Value() T
}](refusal *compositeIdentityFrame[T, candidateGoodIdentity]) {
	refusal.Code = "observed"
	_, _ = json.Marshal(refusal)
}

func copiedMethodlessTildePointer[T interface {
	~*int | methodIdentityInt
	IdentityMethod()
}](refusal *compositeIdentityFrame[T, methodIdentityInt]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func copiedReversedMethodlessTildePointer[T interface {
	methodIdentityInt | ~*int
	IdentityMethod()
}](refusal *compositeIdentityFrame[methodIdentityInt, T]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func observedPossibleTildeMethod[T interface {
	~int | *int
	IdentityMethod()
}](refusal *compositeIdentityFrame[T, methodIdentityInt]) {
	refusal.Code = "observed"
	_, _ = json.Marshal(refusal)
}

func copiedSymbolicBoundWithOpenAlternative[X any, T interface {
	any | func(T, string)
	func(X, int)
}](refusal *compositeIdentityFrame[T, func(X, int)]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func copiedReversedSymbolicBoundWithOpenAlternative[X any, T interface {
	func(X, int)
	func(T, string) | any
}](refusal *compositeIdentityFrame[func(X, int), T]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func observedSymbolicConflictingBounds[X, Y any, T interface {
	*X
	*Y
}](refusal *compositeIdentityFrame[T, *Y]) {
	refusal.Code = "observed"
	_, _ = json.Marshal(refusal)
}

func observedReversedSymbolicConflictingBounds[X, Y any, T interface {
	*Y
	*X
}](refusal *compositeIdentityFrame[*Y, T]) {
	refusal.Code = "observed"
	_, _ = json.Marshal(refusal)
}

func observedReversedComparableSharedIdentity[T interface {
	comparable
	identityInt | comparableIdentity4
}](refusal *compositeIdentityFrame[comparableIdentity4, T]) {
	refusal.Code = "observed"
	_, _ = json.Marshal(refusal)
}

func copiedIndependentUnknownSymbolicBound[X, Y, Z any, T interface {
	*X | *Y
	*Z
}](refusal *compositeIdentityFrame[T, *Z]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func copiedReversedIndependentUnknownSymbolicBound[X, Y, Z any, T interface {
	*Z
	*Y | *X
}](refusal *compositeIdentityFrame[*Z, T]) {
	refusal.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(refusal) // want `code and message.*outside apirefusal`
}

func observedPossibleTildePointerMethod[T interface {
	~*methodIdentityInt | otherMethodIdentityInt
	IdentityMethod()
}](refusal *compositeIdentityFrame[T, otherMethodIdentityInt]) {
	refusal.Code = "observed"
	_, _ = json.Marshal(refusal)
}

func observedReviewRawComparable[X int, T interface {
	[]X | int
	[]int | int
}](r *compositeIdentityFrame[T, int]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func observedReviewRawComparableReversed[X int, T interface {
	[]int | int
	[]X | int
}](r *compositeIdentityFrame[int, T]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

type reviewList[P any] []P

func (reviewList[P]) M() {}

func copiedReviewDependentList[X int, T interface {
	reviewList[X] | int
	reviewList[int] | int
	M()
}](r *compositeIdentityFrame[T, reviewList[int]]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func copiedReviewDependentListReversed[X int, T interface {
	M()
	reviewList[int] | int
	reviewList[X] | int
}](r *compositeIdentityFrame[reviewList[int], T]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func copiedReviewIntersectedBound[V interface {
	~[]int | int
	~[]int | string
}, T interface {
	struct{ Value V } | int
	comparable
}](r *compositeIdentityFrame[T, int]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func copiedReviewIntersectedBoundReversed[V interface {
	~[]int | string
	~[]int | int
}, T interface {
	comparable
	int | struct{ Value V }
}](r *compositeIdentityFrame[int, T]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func observedReviewComparableBound[V interface {
	~[]int | int
	~[]int | int | string
}, T interface {
	struct{ Value V } | int
	comparable
}](r *compositeIdentityFrame[T, int]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func observedReviewComparableBoundReversed[V interface {
	~[]int | int | string
	int | ~[]int
}, T interface {
	comparable
	int | struct{ Value V }
}](r *compositeIdentityFrame[int, T]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func copiedReviewExactTilde[X, Y any, T interface {
	*X
	*X | int
	~*Y
}](r *compositeIdentityFrame[T, *X]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func copiedReviewExactTildeReversed[X, Y any, T interface {
	*X
	~*Y
	*X | int
}](r *compositeIdentityFrame[*X, T]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func copiedReviewTildeFirst[X, Y any, T interface {
	~*Y
	*X | int
	*X
}](r *compositeIdentityFrame[*X, T]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func observedReviewOnlyTilde[X, Y any, T interface {
	~*X | int
	~*Y
}](r *compositeIdentityFrame[T, *X]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func observedReviewOnlyTildeReversed[X, Y any, T interface {
	~*Y
	int | ~*X
}](r *compositeIdentityFrame[*X, T]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

type reviewA int
type reviewB int

func (reviewA) M() *reviewA { return nil }
func (reviewB) M() *reviewA { return nil }

func copiedReviewDependentMethod[T interface {
	reviewA | reviewB
	M() U
}, U interface {
	*T | int
	*reviewA | *reviewB
}](r *compositeIdentityFrame[T, reviewA]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func copiedReviewDependentMethodReversed[T interface {
	M() U
	reviewB | reviewA
}, U interface {
	*reviewB | *reviewA
	int | *T
}](r *compositeIdentityFrame[reviewA, T]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

type reviewSelfB int

func (reviewSelfB) M() *reviewSelfB { return nil }

func observedReviewDependentMethodSurvivors[T interface {
	reviewA | reviewSelfB
	M() U
}, U interface {
	*T | int
	*reviewA | *reviewSelfB
}](r *compositeIdentityFrame[T, reviewA]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func observedReviewDependentMethodSurvivorsReversed[T interface {
	M() U
	reviewSelfB | reviewA
}, U interface {
	*reviewSelfB | *reviewA
	int | *T
}](r *compositeIdentityFrame[reviewA, T]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func copiedReviewFinitePointer[X int | string, T interface {
	~*X | methodIdentityInt
	IdentityMethod()
}](r *compositeIdentityFrame[T, methodIdentityInt]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func copiedReviewFinitePointerReversed[X string | int, T interface {
	IdentityMethod()
	methodIdentityInt | ~*X
}](r *compositeIdentityFrame[methodIdentityInt, T]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func observedReviewOpenPointer[X any, T interface {
	~*X | methodIdentityInt
	IdentityMethod()
}](r *compositeIdentityFrame[T, methodIdentityInt]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func observedReviewOpenPointerReversed[X any, T interface {
	IdentityMethod()
	methodIdentityInt | ~*X
}](r *compositeIdentityFrame[methodIdentityInt, T]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func observedReviewNamedPointer[X int | methodIdentityInt, T interface {
	~*X | otherMethodIdentityInt
	IdentityMethod()
}](r *compositeIdentityFrame[T, otherMethodIdentityInt]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func observedReviewNamedPointerReversed[X methodIdentityInt | int, T interface {
	IdentityMethod()
	otherMethodIdentityInt | ~*X
}](r *compositeIdentityFrame[otherMethodIdentityInt, T]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func observedReviewTildeElementPointer[X ~int, T interface {
	~*X | methodIdentityInt
	IdentityMethod()
}](r *compositeIdentityFrame[T, methodIdentityInt]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func observedReviewTildeElementPointerReversed[X ~int, T interface {
	IdentityMethod()
	methodIdentityInt | ~*X
}](r *compositeIdentityFrame[methodIdentityInt, T]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func copiedCompleteBoundMethods[V interface {
	reviewList[int] | reviewList[string] | int
	M()
}, T interface {
	struct{ Value V } | int
	comparable
}](r *compositeIdentityFrame[T, int]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func copiedCompleteBoundMethodsReversed[V interface {
	M()
	int | reviewList[string] | reviewList[int]
}, T interface {
	comparable
	int | struct{ Value V }
}](r *compositeIdentityFrame[int, T]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func observedCompleteBoundComparable[V interface {
	reviewList[int] | reviewList[string] | methodIdentityInt
	IdentityMethod()
}, T interface {
	struct{ Value V } | int
	comparable
}](r *compositeIdentityFrame[T, int]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func observedCompleteBoundComparableReversed[V interface {
	IdentityMethod()
	methodIdentityInt | reviewList[string] | reviewList[int]
}, T interface {
	comparable
	int | struct{ Value V }
}](r *compositeIdentityFrame[int, T]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func copiedCompleteElementMethods[X interface {
	reviewA | reviewB | methodIdentityInt
	M() *reviewA
}, T interface {
	~*X | otherMethodIdentityInt
	IdentityMethod()
}](r *compositeIdentityFrame[T, otherMethodIdentityInt]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func copiedCompleteElementMethodsReversed[X interface {
	M() *reviewA
	methodIdentityInt | reviewB | reviewA
}, T interface {
	IdentityMethod()
	otherMethodIdentityInt | ~*X
}](r *compositeIdentityFrame[otherMethodIdentityInt, T]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func observedCompleteElementCompatible[X interface{ reviewA | methodIdentityInt }, T interface {
	~*X | otherMethodIdentityInt
	IdentityMethod()
}](r *compositeIdentityFrame[T, otherMethodIdentityInt]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func observedCompleteElementCompatibleReversed[X interface{ methodIdentityInt | reviewA }, T interface {
	IdentityMethod()
	otherMethodIdentityInt | ~*X
}](r *compositeIdentityFrame[otherMethodIdentityInt, T]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

type completeResultGood int

func (completeResultGood) IdentityMethod() int { return 0 }

type completePointerCompatible int

func (*completePointerCompatible) IdentityMethod() int { return 0 }

func copiedCompletePointerSignature[X int | methodIdentityInt, T interface {
	~*X | completeResultGood
	IdentityMethod() int
}](r *compositeIdentityFrame[T, completeResultGood]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func copiedCompletePointerSignatureReversed[X methodIdentityInt | int, T interface {
	IdentityMethod() int
	completeResultGood | ~*X
}](r *compositeIdentityFrame[completeResultGood, T]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func observedCompletePointerSignature[X int | completePointerCompatible, T interface {
	~*X | completeResultGood
	IdentityMethod() int
}](r *compositeIdentityFrame[T, completeResultGood]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func observedCompletePointerSignatureReversed[X completePointerCompatible | int, T interface {
	IdentityMethod() int
	completeResultGood | ~*X
}](r *compositeIdentityFrame[completeResultGood, T]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func copiedCompleteFiniteResult[T interface {
	reviewA | reviewB
	M() U
}, U interface{ *T | int }](r *compositeIdentityFrame[T, reviewA]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func copiedCompleteFiniteResultReversed[T interface {
	M() U
	reviewB | reviewA
}, U interface{ int | *T }](r *compositeIdentityFrame[reviewA, T]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func observedCompleteFiniteResult[T interface {
	reviewA | reviewSelfB
	M() U
}, U interface{ *T | int }](r *compositeIdentityFrame[T, reviewA]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func observedCompleteFiniteResultReversed[T interface {
	M() U
	reviewSelfB | reviewA
}, U interface{ int | *T }](r *compositeIdentityFrame[reviewA, T]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func copiedCompleteExactFirst[X, Y any, T interface {
	*X
	*Y | int
	~*X
}](r *compositeIdentityFrame[T, *X]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func copiedCompleteExactLast[X, Y any, T interface {
	~*X
	*Y | int
	*X
}](r *compositeIdentityFrame[T, *X]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func observedCompleteNoExact[X, Y any, T interface {
	~*X
	*Y | int
}](r *compositeIdentityFrame[T, *X]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func observedCompleteNoExactReversed[X, Y any, T interface {
	int | *Y
	~*X
}](r *compositeIdentityFrame[*X, T]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

type completeChainLeaf int

func (completeChainLeaf) M() completeChainLeaf { return 0 }

func copiedCompleteMethodChain[
	X0 interface {
		completeChainLeaf
		M() X1
	},
	X1 interface {
		completeChainLeaf
		M() X2
	},
	X2 interface {
		completeChainLeaf
		M() X3
	},
	X3 completeChainLeaf,
](r *compositeIdentityFrame[X0, completeChainLeaf]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func copiedCompleteMethodChainReversed[
	X3 completeChainLeaf,
	X2 interface {
		M() X3
		completeChainLeaf
	},
	X1 interface {
		M() X2
		completeChainLeaf
	},
	X0 interface {
		M() X1
		completeChainLeaf
	},
](r *compositeIdentityFrame[completeChainLeaf, X0]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

type support77Result[P any] int

func (support77Result[P]) M() P {
	var result P
	return result
}

func copiedSupport77TildeResult[X ~int, U reviewA, T interface {
	support77Result[X] | reviewB
	M() U
}](r *compositeIdentityFrame[T, support77Result[X]]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func observedSupport77TildeResult[X ~int, U reviewA, T interface {
	support77Result[X] | support77Result[reviewA]
	M() U
}](r *compositeIdentityFrame[T, support77Result[X]]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func copiedSupport77SharedUnion[X, Y any, T interface {
	*X | int
	*X | *Y
}](r *compositeIdentityFrame[T, *X]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func observedSupport77SharedUnion[X, Y any, T interface {
	*X | *Y
	*X | *Y
}](r *compositeIdentityFrame[T, *X]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

type support77Narrowed[P, Q any] interface {
	~*P
	*Q | int
}

func copiedSupport77Duplicate[X, Y any, T interface {
	*X
	support77Narrowed[X, Y] | support77Narrowed[X, Y]
}](r *compositeIdentityFrame[T, *X]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func observedSupport77Duplicate[X, Y any, T interface {
	support77Narrowed[X, Y] | int
}](r *compositeIdentityFrame[T, *Y]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func copiedSupport77PointerFamily[X ~*int, T interface {
	~*X | methodIdentityInt
	IdentityMethod()
}](r *compositeIdentityFrame[T, methodIdentityInt]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func observedSupport77PointerFamily[X ~int, T interface {
	~*X | methodIdentityInt
	IdentityMethod()
}](r *compositeIdentityFrame[T, methodIdentityInt]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func copiedSupport77FiniteMeet[X int | bool, T interface {
	*X | string
	*float64 | string
}](r *compositeIdentityFrame[T, string]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func observedSupport77FiniteMeet[X int | float64, T interface {
	*X | string
	*float64 | string
}](r *compositeIdentityFrame[T, string]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

type support77RepeatedHit int
type support77RepeatedMiss int

func (support77RepeatedHit) M() (*support77RepeatedHit, *support77RepeatedHit) {
	return nil, nil
}

func (support77RepeatedMiss) M() (*support77RepeatedMiss, int) { return nil, 0 }

func copiedSupport77Repeated[T interface {
	support77RepeatedHit | support77RepeatedMiss
	M() (U, U)
}, U interface{ *T | int }](r *compositeIdentityFrame[T, support77RepeatedHit]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func observedSupport77Repeated[T interface {
	support77RepeatedHit | support77RepeatedMiss
	M() (U, V)
}, U interface{ *T | int }, V interface{ *T | int }](r *compositeIdentityFrame[T, support77RepeatedHit]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

type support77NestedHit int
type support77NestedMiss int

func (support77NestedHit) M([]*support77NestedHit) struct{ Value *support77NestedHit } {
	return struct{ Value *support77NestedHit }{}
}

func (support77NestedMiss) M([]*support77NestedMiss) struct{ Value int } {
	return struct{ Value int }{}
}

func copiedSupport77Nested[T interface {
	support77NestedHit | support77NestedMiss
	M([]U) struct{ Value U }
}, U interface{ *T | int }](r *compositeIdentityFrame[T, support77NestedHit]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func observedSupport77Nested[T interface {
	support77NestedHit | support77NestedMiss
	M([]U) struct{ Value V }
}, U interface{ *T | int }, V interface{ *T | int }](r *compositeIdentityFrame[T, support77NestedHit]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

type support77CommonHit int
type support77CommonMiss int

func (support77CommonHit) First() *support77CommonHit   { return nil }
func (support77CommonHit) Second() *support77CommonHit  { return nil }
func (support77CommonMiss) First() *support77CommonMiss { return nil }
func (support77CommonMiss) Second() int                 { return 0 }

func copiedSupport77Common[T interface {
	support77CommonHit | support77CommonMiss
	First() U
	Second() U
}, U interface{ *T | int }](r *compositeIdentityFrame[T, support77CommonHit]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func observedSupport77Common[T interface {
	support77CommonHit | support77CommonMiss
	First() U
	Second() V
}, U interface{ *T | int }, V interface{ *T | int }](r *compositeIdentityFrame[T, support77CommonHit]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}

func copiedSupport77Cyclic[X interface {
	reviewA | reviewB
	M() U
}, U interface {
	*reviewA
	~*U | *X
}](r *compositeIdentityFrame[X, reviewA]) {
	r.Code = "changed"     // want `code and message.*outside apirefusal`
	_, _ = json.Marshal(r) // want `code and message.*outside apirefusal`
}

func observedSupport77Cyclic[X interface {
	reviewA | reviewSelfB
	M() U
}, U interface {
	*reviewA | *reviewSelfB
	~*U | *X
}](r *compositeIdentityFrame[X, reviewA]) {
	r.Code = "observed"
	_, _ = json.Marshal(r)
}
