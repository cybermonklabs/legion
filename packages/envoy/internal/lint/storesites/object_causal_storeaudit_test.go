//go:build storeaudit

package storesites

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/siterecord"
	"github.com/sjawhar/envoy/internal/storeaudit"
	register "github.com/sjawhar/envoy/internal/storesites"
)

func objectKeys(t *testing.T, fixture *generatedFixture, records []storeaudit.Record, want ...register.SiteKey) {
	t.Helper()
	reached, unlisted, err := fixture.Consumer.Attribute(fixture.Root, records)
	if err != nil || len(unlisted) != 0 || len(reached) != len(want) {
		t.Fatalf("reached %v, unlisted %v, error %v; want exactly %v; records: %+v", reached, unlisted, err, want, records)
	}
	for _, key := range want {
		if !reached[key] {
			t.Errorf("reached[%s] = false, want true", key)
		}
	}
}

func objectRefused(t *testing.T, fixture *generatedFixture, records ...storeaudit.Record) error {
	t.Helper()
	reached, unlisted, err := fixture.Consumer.Attribute(fixture.Root, records)
	if err == nil || len(reached) != 0 || len(unlisted) != 0 {
		t.Fatalf("incomplete evidence reached %v, unlisted %v, error %v; want refusal without credit; records: %+v", reached, unlisted, err, records)
	}
	return err
}

func objectSubjects(t *testing.T, records []storeaudit.Record, want ...string) {
	t.Helper()
	got := make([]string, len(records))
	for i, record := range records {
		got[i] = record.Subject
	}
	if !slices.Equal(got, want) {
		t.Fatalf("confirmed subjects = %v, want %v", got, want)
	}
}

func objectSelected(records []storeaudit.Record, selected []int) []storeaudit.Record {
	out := make([]storeaudit.Record, len(selected))
	for i, index := range selected {
		out[i] = records[index]
	}
	return out
}

func objectWithoutFrames(t *testing.T, record storeaudit.Record, omit func(storeaudit.Frame) bool) storeaudit.Record {
	t.Helper()
	frames := slices.DeleteFunc(slices.Clone(record.Frames), omit)
	if len(frames) == len(record.Frames) {
		t.Fatal("native evidence omission removed no frames")
	}
	record.Frames = frames
	return record
}

func objectSubstituteNativeFrames(t *testing.T, record, donor storeaudit.Record) storeaudit.Record {
	t.Helper()
	native := func(frame storeaudit.Frame) bool {
		return strings.HasPrefix(frame.Function, "github.com/nats-io/nats")
	}
	held := slices.DeleteFunc(slices.Clone(record.Frames), func(frame storeaudit.Frame) bool { return !native(frame) })
	replacement := slices.DeleteFunc(slices.Clone(donor.Frames), func(frame storeaudit.Frame) bool { return !native(frame) })
	if len(held) == 0 || len(replacement) == 0 || slices.Equal(held, replacement) {
		t.Fatalf("candidate %d and donor %d lack distinct native frames", record.ID, donor.ID)
	}
	frames := make([]storeaudit.Frame, 0, len(record.Frames)-len(held)+len(replacement))
	inserted := false
	for _, frame := range record.Frames {
		if !native(frame) {
			frames = append(frames, frame)
		} else if !inserted {
			frames = append(frames, replacement...)
			inserted = true
		}
	}
	record.Frames = frames
	return record
}

func objectCopy(t *testing.T, record storeaudit.Record) storeaudit.Record {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	var copied storeaudit.Record
	if err := json.Unmarshal(data, &copied); err != nil {
		t.Fatal(err)
	}
	return copied
}

func objectWithoutNativeEvidence(t *testing.T, record storeaudit.Record, omit func(storeaudit.Frame) bool) storeaudit.Record {
	t.Helper()
	changed := objectCopy(t, record)
	changed.Frames = objectWithoutFrames(t, changed, omit).Frames
	segment := evidenceSegment(t, changed.Evidence, changed.Evidence.Segment)
	segment.Frames = slices.DeleteFunc(segment.Frames, func(frame siterecord.LogicalFrame) bool {
		return omit(storeaudit.Frame{Function: frame.Function, File: frame.File, Line: frame.Line})
	})
	for i := range segment.Frames {
		segment.Frames[i].Index = i
	}
	return changed
}

func objectSubstituteNativeEvidence(t *testing.T, record, donor storeaudit.Record) storeaudit.Record {
	t.Helper()
	changed := objectCopy(t, record)
	changed.Frames = objectSubstituteNativeFrames(t, changed, donor).Frames
	segment := evidenceSegment(t, changed.Evidence, changed.Evidence.Segment)
	var replacement []siterecord.LogicalFrame
	for _, frame := range donor.Frames {
		if strings.HasPrefix(frame.Function, "github.com/nats-io/nats") {
			replacement = append(replacement, siterecord.LogicalFrame{Function: frame.Function, File: frame.File, Line: frame.Line})
		}
	}
	var frames []siterecord.LogicalFrame
	inserted := false
	for _, frame := range segment.Frames {
		if !strings.HasPrefix(frame.Function, "github.com/nats-io/nats") {
			frames = append(frames, frame)
		} else if !inserted {
			frames = append(frames, replacement...)
			inserted = true
		}
	}
	if !inserted {
		t.Fatal("the request evidence has no native frames to substitute")
	}
	for i := range frames {
		frames[i].Index = i
	}
	segment.Frames = frames
	return changed
}

func objectRefusesDamage(t *testing.T, fixture *generatedFixture, changed, valid storeaudit.Record) {
	t.Helper()
	t.Logf("damaged candidate %d: %v", changed.ID, objectRefused(t, fixture, changed))
	t.Run("beside an independently valid request", func(t *testing.T) {
		t.Logf("damaged candidate %d beside valid candidate %d: %v", changed.ID, valid.ID, objectRefused(t, fixture, valid, changed))
	})
}

func TestRecordedObjectLinksKeepIndependentObligations(t *testing.T) {
	const root = "github.com/sjawhar/envoy/internal/lint/storesites/testdata/objectcausal"
	const legacy = "(github.com/nats-io/nats.go.ObjectStore).GetBytes"
	const modern = "(github.com/nats-io/nats.go/jetstream.ObjectStore).GetBytes"
	fixture := loadGeneratedFixture(t, "runner")
	for _, mode := range []struct {
		api     string
		helpers bool
	}{{"legacy", false}, {"modern", false}, {"legacy", true}, {"modern", true}} {
		group := mode.api
		if mode.helpers {
			group += " helpers"
		}
		t.Run(group, func(t *testing.T) {
			for _, same := range []bool{false, true} {
				name, function, call := "cross bucket", "ReadLegacy", legacy
				if mode.api == "modern" {
					function, call = "ReadModern", modern
				}
				if same {
					name, function = "same bucket", "SameLegacy"
					if mode.api == "modern" {
						function = "SameModern"
					}
				}
				if mode.helpers {
					function, call = "ReadHelpersLegacy", root+".nestedLegacy"
					if mode.api == "modern" {
						function, call = "ReadHelpersModern", root+".nestedModern"
					}
					if same {
						function = "SameHelpersLegacy"
						if mode.api == "modern" {
							function = "SameHelpersModern"
						}
					}
				}
				t.Run(name, func(t *testing.T) {
					records := fixture.Run(t, "objectcausal/"+function).Records
					if same {
						objectSubjects(t, records, "$JS.API.STREAM.MSG.GET.OBJ_A", "$JS.API.STREAM.MSG.GET.OBJ_A")
					} else {
						objectSubjects(t, records, "$JS.API.STREAM.MSG.GET.OBJ_A", "$JS.API.STREAM.INFO.OBJ_B", "$JS.API.STREAM.MSG.GET.OBJ_B",
							"$JS.API.STREAM.MSG.GET.OBJ_B", "$JS.API.STREAM.INFO.OBJ_C", "$JS.API.STREAM.MSG.GET.OBJ_C")
					}
					key := func(store string, ordinal int) register.SiteKey {
						if mode.helpers {
							if ordinal%2 == 1 {
								leaf, native := "readLegacy", legacy
								if mode.api == "modern" {
									leaf, native = "readModern", modern
								}
								return register.SiteKey{Package: root, Function: leaf, Call: native, Store: store}
							}
							ordinal /= 2
						}
						return register.SiteKey{Package: root, Function: function, Call: call, Store: store, Ordinal: ordinal}
					}
					cases := []struct {
						name     string
						selected []int
						want     []register.SiteKey
					}{
						{"complete", []int{0, 1, 2, 3, 4, 5}, []register.SiteKey{key("OBJ_A", 0), key("OBJ_B", 1), key("OBJ_B", 2), key("OBJ_C", 3)}},
						{"second omitted", []int{0, 1, 2}, []register.SiteKey{key("OBJ_A", 0), key("OBJ_B", 1)}},
						{"receiver omitted", []int{1, 2, 3, 4, 5}, []register.SiteKey{key("OBJ_B", 1), key("OBJ_B", 2), key("OBJ_C", 3)}},
						{"link omitted", []int{0, 3, 4, 5}, []register.SiteKey{key("OBJ_A", 0), key("OBJ_B", 2), key("OBJ_C", 3)}},
						{"metadata without INFO", []int{0, 2, 3, 5}, []register.SiteKey{key("OBJ_A", 0), key("OBJ_B", 1), key("OBJ_B", 2), key("OBJ_C", 3)}},
						{"linked INFO only", []int{1}, []register.SiteKey{key("OBJ_B", 1)}},
						{"linked MSG.GET only", []int{2}, []register.SiteKey{key("OBJ_B", 1)}},
						{"second receiver only", []int{3}, []register.SiteKey{key("OBJ_B", 2)}},
					}
					if same {
						cases = []struct {
							name     string
							selected []int
							want     []register.SiteKey
						}{
							{"complete", []int{0, 1}, []register.SiteKey{key("OBJ_A", 0), key("OBJ_A", 1)}},
							{"receiver omitted", []int{1}, []register.SiteKey{key("OBJ_A", 1)}},
							{"link omitted", []int{0}, []register.SiteKey{key("OBJ_A", 0)}},
						}
						incomplete := objectWithoutFrames(t, records[0], func(frame storeaudit.Frame) bool {
							return !strings.HasPrefix(frame.Function, root+".")
						})
						objectRefused(t, fixture, incomplete)
						for i, role := range []string{"receiver", "link"} {
							t.Run(role+" native prefix substituted", func(t *testing.T) {
								changed := objectSubstituteNativeFrames(t, records[i], records[1-i])
								t.Logf("damaged candidate %d: %v", changed.ID, objectRefused(t, fixture, changed))
								t.Run("beside a whole one", func(t *testing.T) {
									t.Logf("damaged candidate %d beside valid candidate %d: %v", changed.ID, records[1-i].ID,
										objectRefused(t, fixture, records[1-i], changed))
								})
							})
						}
					}
					for _, row := range cases {
						t.Run(row.name, func(t *testing.T) {
							objectKeys(t, fixture, objectSelected(records, row.selected), row.want...)
						})
					}
				})
			}
		})
	}
	key := func(function, call string, ordinal int) register.SiteKey {
		return register.SiteKey{Package: root, Function: function, Call: call, Store: "OBJ_A", Ordinal: ordinal}
	}
	t.Run("mixed stream APIs", func(t *testing.T) {
		records := fixture.Run(t, "objectcausal/MixedStreamAPIs").Records
		objectSubjects(t, records, "$JS.API.STREAM.INFO.OBJ_A", "$JS.API.STREAM.INFO.OBJ_A")
		sharedKey := key("MixedStreamAPIs", root+".mixedStreamAPIs", 0)
		objectKeys(t, fixture, records, sharedKey)
		objectKeys(t, fixture, records[:1], sharedKey)
		objectKeys(t, fixture, records[1:], sharedKey)
		for i, api := range []string{"legacy", "modern"} {
			t.Run(api+" native evidence omitted", func(t *testing.T) {
				incomplete := objectWithoutFrames(t, records[i], func(frame storeaudit.Frame) bool {
					return strings.HasPrefix(frame.Function, "github.com/nats-io/nats")
				})
				t.Logf("damaged candidate %d: %v", incomplete.ID, objectRefused(t, fixture, incomplete))
				t.Run("beside the other API", func(t *testing.T) {
					t.Logf("damaged candidate %d beside valid candidate %d: %v", incomplete.ID, records[1-i].ID,
						objectRefused(t, fixture, records[1-i], incomplete))
				})
			})
			t.Run(api+" native evidence substituted", func(t *testing.T) {
				changed := objectSubstituteNativeFrames(t, records[i], records[1-i])
				t.Logf("damaged candidate %d: %v", changed.ID, objectRefused(t, fixture, changed))
				t.Run("beside the other API", func(t *testing.T) {
					t.Logf("damaged candidate %d beside valid candidate %d: %v", changed.ID, records[1-i].ID,
						objectRefused(t, fixture, records[1-i], changed))
				})
			})
			t.Run(api+" native evidence coherently omitted", func(t *testing.T) {
				changed := objectWithoutNativeEvidence(t, records[i], func(frame storeaudit.Frame) bool {
					return strings.HasPrefix(frame.Function, "github.com/nats-io/nats")
				})
				objectRefusesDamage(t, fixture, changed, records[1-i])
			})
			t.Run(api+" native evidence coherently substituted", func(t *testing.T) {
				changed := objectSubstituteNativeEvidence(t, records[i], records[1-i])
				objectRefusesDamage(t, fixture, changed, records[1-i])
			})
		}
	})
	for _, api := range []string{"legacy", "modern"} {
		t.Run("mixed operations "+api, func(t *testing.T) {
			function, helper := "MixedOperationsLegacy", "mixedOperationsLegacy"
			if api == "modern" {
				function, helper = "MixedOperationsModern", "mixedOperationsModern"
			}
			records := fixture.Run(t, "objectcausal/"+function).Records
			objectSubjects(t, records, "$JS.API.STREAM.MSG.GET.OBJ_A", "$JS.API.STREAM.MSG.GET.OBJ_A")
			metadataKey := key(function, root+"."+helper, 0)
			receiverKey := key(function, root+"."+helper, 1)
			objectKeys(t, fixture, records, metadataKey, receiverKey)
			objectKeys(t, fixture, records[:1], metadataKey)
			objectKeys(t, fixture, records[1:], receiverKey)
			t.Run("metadata operation evidence omitted", func(t *testing.T) {
				incomplete := objectWithoutFrames(t, records[0], func(frame storeaudit.Frame) bool {
					return strings.HasPrefix(frame.Function, "github.com/nats-io/nats") && strings.HasSuffix(frame.Function, ".(*obs).GetInfo")
				})
				objectRefused(t, fixture, incomplete)
			})
			t.Run("metadata operation evidence coherently omitted", func(t *testing.T) {
				changed := objectWithoutNativeEvidence(t, records[0], func(frame storeaudit.Frame) bool {
					return strings.HasPrefix(frame.Function, "github.com/nats-io/nats") && strings.HasSuffix(frame.Function, ".(*obs).GetInfo")
				})
				objectRefusesDamage(t, fixture, changed, records[1])
			})
			t.Run("receiver role evidence omitted", func(t *testing.T) {
				incomplete := objectWithoutFrames(t, records[1], func(frame storeaudit.Frame) bool {
					return strings.HasPrefix(frame.Function, "github.com/nats-io/nats") &&
						(strings.HasSuffix(frame.Function, ".(*obs).Get") || strings.HasSuffix(frame.Function, ".(*obs).get"))
				})
				objectRefused(t, fixture, incomplete)
			})
			t.Run("receiver role evidence coherently omitted", func(t *testing.T) {
				changed := objectWithoutNativeEvidence(t, records[1], func(frame storeaudit.Frame) bool {
					return strings.HasPrefix(frame.Function, "github.com/nats-io/nats") &&
						(strings.HasSuffix(frame.Function, ".(*obs).Get") || strings.HasSuffix(frame.Function, ".(*obs).get"))
				})
				objectRefusesDamage(t, fixture, changed, records[0])
			})
			for i, operation := range []string{"metadata", "receiver"} {
				t.Run(operation+" native operation substituted", func(t *testing.T) {
					changed := objectSubstituteNativeFrames(t, records[i], records[1-i])
					t.Logf("damaged candidate %d: %v", changed.ID, objectRefused(t, fixture, changed))
					t.Run("beside a whole one", func(t *testing.T) {
						t.Logf("damaged candidate %d beside valid candidate %d: %v", changed.ID, records[1-i].ID,
							objectRefused(t, fixture, records[1-i], changed))
					})
				})
				t.Run(operation+" native operation coherently substituted", func(t *testing.T) {
					changed := objectSubstituteNativeEvidence(t, records[i], records[1-i])
					objectRefusesDamage(t, fixture, changed, records[1-i])
				})
			}
		})
	}
	t.Run("mixed object APIs", func(t *testing.T) {
		records := fixture.Run(t, "objectcausal/MixedReadAPIs").Records
		objectSubjects(t, records, "$JS.API.STREAM.MSG.GET.OBJ_A", "$JS.API.STREAM.MSG.GET.OBJ_A",
			"$JS.API.STREAM.MSG.GET.OBJ_A", "$JS.API.STREAM.MSG.GET.OBJ_A")
		receiver := key("MixedReadAPIs", root+".mixedReadAPIs", 0)
		legacyLink := key("mixedReadAPIs", legacy, 0)
		modernLink := key("mixedReadAPIs", modern, 0)
		for _, row := range []struct {
			name     string
			selected []int
			want     []register.SiteKey
		}{
			{"complete", []int{0, 1, 2, 3}, []register.SiteKey{receiver, legacyLink, modernLink}},
			{"modern omitted", []int{0, 1}, []register.SiteKey{receiver, legacyLink}},
			{"legacy omitted", []int{2, 3}, []register.SiteKey{receiver, modernLink}},
			{"legacy receiver only", []int{0}, []register.SiteKey{receiver}},
			{"legacy link only", []int{1}, []register.SiteKey{legacyLink}},
			{"modern receiver only", []int{2}, []register.SiteKey{receiver}},
			{"modern link only", []int{3}, []register.SiteKey{modernLink}},
			{"receivers omitted", []int{1, 3}, []register.SiteKey{legacyLink, modernLink}},
			{"links omitted", []int{0, 2}, []register.SiteKey{receiver}},
		} {
			t.Run(row.name, func(t *testing.T) {
				objectKeys(t, fixture, objectSelected(records, row.selected), row.want...)
			})
		}
		for i, api := range []string{"legacy", "modern"} {
			for role, name := range []string{"receiver", "link"} {
				omission := api + " role evidence omitted"
				if role != 0 {
					omission = api + " link role evidence omitted"
				}
				t.Run(omission, func(t *testing.T) {
					incomplete := objectWithoutFrames(t, records[2*i+role], func(frame storeaudit.Frame) bool {
						return strings.HasPrefix(frame.Function, "github.com/nats-io/nats") &&
							(strings.HasSuffix(frame.Function, ".(*obs).Get") || strings.HasSuffix(frame.Function, ".(*obs).get"))
					})
					t.Logf("damaged candidate %d: %v", incomplete.ID, objectRefused(t, fixture, incomplete))
					t.Run("beside the other API", func(t *testing.T) {
						valid := records[2*(1-i)+role]
						t.Logf("damaged candidate %d beside valid candidate %d: %v", incomplete.ID, valid.ID,
							objectRefused(t, fixture, valid, incomplete))
					})
				})
				t.Run(api+" "+name+" role evidence coherently omitted", func(t *testing.T) {
					changed := objectWithoutNativeEvidence(t, records[2*i+role], func(frame storeaudit.Frame) bool {
						return strings.HasPrefix(frame.Function, "github.com/nats-io/nats") &&
							(strings.HasSuffix(frame.Function, ".(*obs).Get") || strings.HasSuffix(frame.Function, ".(*obs).get"))
					})
					objectRefusesDamage(t, fixture, changed, records[2*(1-i)+role])
				})
				t.Run(api+" "+name+" API evidence coherently substituted", func(t *testing.T) {
					changed := objectSubstituteNativeEvidence(t, records[2*i+role], records[2*(1-i)+role])
					objectRefusesDamage(t, fixture, changed, records[2*(1-i)+role])
				})
				t.Run(api+" "+name+" role evidence substituted", func(t *testing.T) {
					changed := objectSubstituteNativeFrames(t, records[2*i+role], records[2*i+1-role])
					t.Logf("damaged candidate %d: %v", changed.ID, objectRefused(t, fixture, changed))
					t.Run("beside the other API", func(t *testing.T) {
						valid := records[2*(1-i)+role]
						t.Logf("damaged candidate %d beside valid candidate %d: %v", changed.ID, valid.ID,
							objectRefused(t, fixture, valid, changed))
					})
				})
			}
		}
		for i, api := range []string{"legacy", "modern"} {
			t.Run(api+" partial recursive native omission", func(t *testing.T) {
				record := records[2*i+1]
				var recursive []storeaudit.Frame
				for _, frame := range record.Frames {
					if strings.HasPrefix(frame.Function, "github.com/nats-io/nats") &&
						(strings.HasSuffix(frame.Function, ".(*obs).Get") && api == "legacy" || strings.HasSuffix(frame.Function, ".(*obs).get") && api == "modern") {
						recursive = append(recursive, frame)
					}
				}
				if len(recursive) != 2 || recursive[0] == recursive[1] {
					t.Fatalf("the link request has recursive native frames %+v, want metadata and recursive calls", recursive)
				}
				changed := objectWithoutNativeEvidence(t, record, func(frame storeaudit.Frame) bool { return frame == recursive[0] })
				objectRefusesDamage(t, fixture, changed, records[2*(1-i)+1])
			})
		}
	})
}

func objectWithout(record storeaudit.Record, id uint64) storeaudit.Record {
	evidence := record.Evidence
	at := slices.IndexFunc(evidence.Applications, func(a siterecord.Application) bool { return a.ID == id })
	outer := evidence.Applications[at].Parent
	evidence.Applications = slices.Delete(evidence.Applications, at, at+1)
	for i := range evidence.Applications {
		if evidence.Applications[i].Parent == id {
			evidence.Applications[i].Parent = outer
		}
	}
	if evidence.Application == id {
		evidence.Application = outer
	}
	evidence.Joins = slices.DeleteFunc(evidence.Joins, func(j siterecord.AncestryJoin) bool { return j.Application == id && j.Kind == "creation" })
	for i := range evidence.Joins {
		if evidence.Joins[i].Ancestor == id {
			evidence.Joins[i].Ancestor = outer
		}
		if evidence.Joins[i].Application == id {
			evidence.Joins[i].Application = outer
		}
	}
	return record
}

func TestAConfirmedRequestNeedsItsWholeGeneratedProof(t *testing.T) {
	const root = "github.com/sjawhar/envoy/internal/lint/storesites/testdata/objectcausal"
	const generated = "/storeaudit.generated/"
	fixture := loadGeneratedFixture(t, "runner")
	records := fixture.Run(t, "objectcausal/SameHelpersLegacy").Records
	objectSubjects(t, records, "$JS.API.STREAM.MSG.GET.OBJ_A", "$JS.API.STREAM.MSG.GET.OBJ_A")
	receiver := records[0]
	objectKeys(t, fixture, []storeaudit.Record{receiver}, register.SiteKey{Package: root, Function: "SameHelpersLegacy", Call: root + ".nestedLegacy", Store: "OBJ_A"})

	stack := func(t *testing.T, record *storeaudit.Record) *siterecord.FrameSegment {
		t.Helper()
		for i := range record.Evidence.Segments {
			if segment := &record.Evidence.Segments[i]; segment.ID == record.Evidence.Segment {
				return segment
			}
		}
		t.Fatal("the request names no frame segment")
		return nil
	}
	frameOf := func(t *testing.T, segment *siterecord.FrameSegment, function string) int {
		t.Helper()
		at := slices.IndexFunc(segment.Frames, func(frame siterecord.LogicalFrame) bool {
			return frame.Function == root+"."+function && strings.HasPrefix(frame.File, generated)
		})
		if at < 0 {
			t.Fatalf("%s has no generated frame in %+v", function, segment.Frames)
		}
		return at
	}
	sameFrame := func(held siterecord.LogicalFrame) func(storeaudit.Frame) bool {
		return func(frame storeaudit.Frame) bool {
			return frame == storeaudit.Frame{Function: held.Function, File: held.File, Line: held.Line}
		}
	}
	for _, row := range []struct {
		name   string
		change func(*testing.T, *storeaudit.Record)
	}{
		{"no evidence", func(_ *testing.T, r *storeaudit.Record) { r.Evidence = nil }},
		{"evidence the recorder refused", func(_ *testing.T, r *storeaudit.Record) { r.Evidence.Valid = false }},
		{"evidence of another protocol", func(_ *testing.T, r *storeaudit.Record) { r.Evidence.Version++ }},
		{"evidence of another root", func(_ *testing.T, r *storeaudit.Record) { r.Evidence.Root += "/other" }},
		{"evidence of another build", func(_ *testing.T, r *storeaudit.Record) { r.Evidence.Prelink = strings.Repeat("0", 64) }},
		{"native frames withheld only from its record", func(t *testing.T, r *storeaudit.Record) {
			r.Frames = objectWithoutFrames(t, *r, func(frame storeaudit.Frame) bool {
				return strings.HasPrefix(frame.Function, "github.com/nats-io/nats")
			}).Frames
		}},
		{"a link's native prefix substituted only in its record", func(t *testing.T, r *storeaudit.Record) {
			r.Frames = objectSubstituteNativeFrames(t, *r, records[1]).Frames
		}},
		{"an application of another root", func(_ *testing.T, r *storeaudit.Record) { r.Evidence.Applications[0].Root += "/other" }},
		{"the application that sent it withheld", func(_ *testing.T, r *storeaudit.Record) {
			r.Evidence.Applications = slices.DeleteFunc(r.Evidence.Applications, func(a siterecord.Application) bool { return a.ID == r.Evidence.Application })
			r.Evidence.Application = 0
		}},
		{"an application that names no parent it has", func(_ *testing.T, r *storeaudit.Record) { r.Evidence.Applications[0].Parent = 1 << 40 }},
		{"an application the source map lacks", func(_ *testing.T, r *storeaudit.Record) {
			for i := range r.Evidence.Applications {
				if a := &r.Evidence.Applications[i]; a.ID == r.Evidence.Application {
					a.Entry, a.Origin = "entry:absent.go:1:1", ""
				}
			}
		}},
		{"its frame segment withheld", func(_ *testing.T, r *storeaudit.Record) {
			r.Evidence.Segments = slices.DeleteFunc(r.Evidence.Segments, func(s siterecord.FrameSegment) bool { return s.ID == r.Evidence.Segment })
		}},
		{"an incomplete frame segment", func(t *testing.T, r *storeaudit.Record) { stack(t, r).Complete = false }},
		{"a gap at an intermediate helper", func(t *testing.T, r *storeaudit.Record) {
			segment := stack(t, r)
			at := frameOf(t, segment, "nestedLegacy")
			segment.Frames = slices.Delete(segment.Frames, at, at+1)
		}},
		{"an intermediate helper withheld from every stack", func(t *testing.T, r *storeaudit.Record) {
			segment := stack(t, r)
			at := frameOf(t, segment, "nestedLegacy")
			r.Frames = slices.DeleteFunc(r.Frames, sameFrame(segment.Frames[at]))
			segment.Frames = slices.Delete(segment.Frames, at, at+1)
			for i := range segment.Frames {
				segment.Frames[i].Index = i
			}
		}},
		{"an intermediate frame at no mapped call", func(t *testing.T, r *storeaudit.Record) {
			segment := stack(t, r)
			at := frameOf(t, segment, "nestedLegacy")
			moved := slices.IndexFunc(r.Frames, sameFrame(segment.Frames[at]))
			if moved < 0 {
				t.Fatal("the candidate lacks its own helper frame")
			}
			segment.Frames[at].Line, r.Frames[moved].Line = 1, 1
		}},
		{"frames of another stack", func(t *testing.T, r *storeaudit.Record) {
			segment := stack(t, r)
			segment.Frames[frameOf(t, segment, "SameHelpersLegacy")].Line++
		}},
		{"an application of another execution", func(_ *testing.T, r *storeaudit.Record) {
			for _, a := range r.Evidence.Applications {
				for i := range r.Evidence.Segments {
					if s := &r.Evidence.Segments[i]; a.ID == r.Evidence.Application && s.ID == a.Segment {
						s.Frames[len(s.Frames)-1].Line++
					}
				}
			}
		}},
		{"two joins with one identity", func(_ *testing.T, r *storeaudit.Record) {
			to := r.Evidence.Applications[0].Segment
			join := siterecord.AncestryJoin{ID: 1 << 40, Kind: "adopt", From: r.Evidence.Segment, To: to}
			r.Evidence.Joins = append(r.Evidence.Joins, join, join)
		}},
		{"two creations of one application", func(_ *testing.T, r *storeaudit.Record) {
			to := r.Evidence.Applications[0].Segment
			join := siterecord.AncestryJoin{ID: 1 << 40, Kind: "creation", From: r.Evidence.Segment, To: to, Application: r.Evidence.Application}
			other := join
			other.ID++
			r.Evidence.Joins = append(r.Evidence.Joins, join, other)
		}},
		{"a verb its native operation does not send", func(_ *testing.T, r *storeaudit.Record) { r.Verb = register.VerbDelete }},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := objectCopy(t, receiver)
			row.change(t, &changed)
			t.Logf("damaged candidate %d: %v", changed.ID, objectRefused(t, fixture, changed))
			t.Run("beside a whole one", func(t *testing.T) {
				t.Logf("damaged candidate %d beside valid candidate %d: %v", changed.ID, records[1].ID,
					objectRefused(t, fixture, records[1], changed))
			})
		})
	}
	t.Run("two values of one shared record", func(t *testing.T) {
		changed := objectCopy(t, records[1])
		shared := slices.IndexFunc(changed.Evidence.Segments, func(s siterecord.FrameSegment) bool {
			return slices.ContainsFunc(receiver.Evidence.Segments, func(held siterecord.FrameSegment) bool { return held.ID == s.ID })
		})
		if shared < 0 {
			t.Fatal("two requests of one call share no frame segment")
		}
		changed.Evidence.Segments[shared].Kind += " changed"
		if reached, _, err := fixture.Consumer.Attribute(fixture.Root, []storeaudit.Record{changed}); err != nil || len(reached) != 1 {
			t.Fatalf("the changed request alone reached %v, error %v; want one key", reached, err)
		}
		objectRefused(t, fixture, receiver, changed)
	})
	t.Run("another root's requests", func(t *testing.T) {
		if reached, _, err := fixture.Consumer.Attribute(fixture.Root+"/other", records); err == nil || len(reached) != 0 {
			t.Fatalf("attribution of another root reached %v, error %v", reached, err)
		}
	})
}

func TestASavedCallKeepsItsOwnOrigin(t *testing.T) {
	fixture := loadGeneratedFixture(t, "callables")
	records := fixture.Run(t, "saved-siblings").Records
	objectSubjects(t, records, "$JS.API.STREAM.INFO.S", "$JS.API.STREAM.INFO.S")
	origin := func(t *testing.T, record storeaudit.Record) *siterecord.Application {
		t.Helper()
		for i := range record.Evidence.Applications {
			if a := &record.Evidence.Applications[i]; a.Origin != "" {
				return a
			}
		}
		t.Fatalf("a saved call ran no origin: %+v", record.Evidence.Applications)
		return nil
	}
	changed := objectCopy(t, records[0])
	own, other := origin(t, changed), origin(t, records[1])
	if own.Origin == other.Origin {
		t.Fatalf("both saved calls ran origin %s", own.Origin)
	}
	own.Origin = other.Origin
	objectRefused(t, fixture, changed)
}
