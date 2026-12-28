package far

import (
	"github.com/sjawhar/envoy/internal/faults/via"
	"github.com/sjawhar/envoy/internal/faults/viatwo"
)

func Far() {
	_ = via.Get().Logf("%d", "far result")
	_ = via.Hidden.Hiddenf("%d", "far unexported type")
	_ = via.Holder{}.L.Logf("%d", "far field")
	_ = via.Embeds{}.Logf("%d", "far embedded")
	_ = via.Generic.Genf("%d", "far generic")
	_ = via.Inner().L.Logf("%d", "far field of an unexported type")
	_ = via.Alias{}.Logf("%d", "far alias")
	via.Callback(func(l via.Alias) { _ = l.Logf("%d", "far parameter") })
	_ = via.Zed().Logf("%d", "far interface method behind another name")
	_ = viatwo.Two.Logf("%d", "far two packages away")
	_ = viatwo.Embeds()[0]["a"].Logf("%d", "far embedded, two packages away")
}
