package natsgrant

import "strings"

// RenderFamilyRow is scratch for INFRA-9600 (TaskGC.Render83 G render (copy of TaskGC.Render70's zz_render70_v79.go)), not for merge: one row of
// protectedFamilies with its unexported fields. This commit's rows have no hostOnly field.
type RenderFamilyRow struct {
	Deny     string   `json:"deny"`
	Capture  string   `json:"capture"`
	Writers  []string `json:"writers"`
	HostOnly bool     `json:"hostOnly"`
	Unheard  bool     `json:"unheard"`
}

func RenderFamilyRows() []RenderFamilyRow {
	rows := protectedFamilies()
	out := make([]RenderFamilyRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, RenderFamilyRow{Deny: row.deny, Capture: row.Capture, Writers: row.Writers, Unheard: row.unheard})
	}
	return out
}

// RenderProtectedConsumer is one consumer of a ProtectedConsumers inventory, by stream.name.
type RenderProtectedConsumer struct {
	Consumer   string `json:"consumer"`
	Family     int    `json:"family"`
	Key        string `json:"key"`
	Generation int    `json:"generation"`
}

func RenderProtectedConsumers(pc *ProtectedConsumers) []RenderProtectedConsumer {
	out := make([]RenderProtectedConsumer, 0, len(pc.names))
	for _, name := range pc.names {
		out = append(out, RenderProtectedConsumer{Consumer: strings.TrimPrefix(name.forms[3], jsAPI+"CONSUMER.DELETE."),
			Family: int(name.family), Key: name.key, Generation: name.generation})
	}
	return out
}
