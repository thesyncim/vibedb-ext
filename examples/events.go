package examples

import (
	"bytes"
	"strconv"

	ext "github.com/thesyncim/vibedb-ext"
	"github.com/thesyncim/vibejson"
)

// Events injects the application's authorization capability explicitly. A
// missing policy denies access. The callback must not retain its inputs.
func Events(allowed func(key, action []byte) (bool, error)) *ext.Extension {
	auth := scalar("authorize_tenant", 2, ext.KindBool, func(dst []byte, a []ext.Arg) ([]byte, ext.Kind, bool, error) {
		if a[0].Kind != ext.KindText || a[1].Kind != ext.KindText {
			return dst, ext.KindNull, false, errInput
		}
		var ok bool
		var err error
		if allowed != nil {
			ok, err = allowed(a[0].Bytes, a[1].Bytes)
		}
		if err != nil {
			return dst, ext.KindNull, false, err
		}
		return ext.AppendBool(dst, ok), ext.KindBool, false, nil
	})
	auth.Volatility = ext.VolatilityVolatile
	tags := table{[]ext.TableColumn{{Name: "tag", Kind: ext.KindText}, {Name: "weight", Kind: ext.KindFloat64}}, visitTags}
	return &ext.Extension{Name: "event-router", Version: "1.0.0",
		ScalarFuncs: []ext.ScalarFuncDef{auth, scalar("enrich_event", 2, ext.KindText, enrich)},
		TableFuncs:  []ext.TableFuncDef{tags.definition("explode_tags")},
	}
}

func enrich(dst []byte, a []ext.Arg) ([]byte, ext.Kind, bool, error) {
	doc := bytes.TrimSpace(a[0].Bytes)
	if a[0].Kind != ext.KindText || a[1].Kind != ext.KindText || len(doc) < 2 || doc[0] != '{' {
		return dst, ext.KindNull, false, errInput
	}
	// Reject conflicting routing fields instead of creating duplicate JSON keys.
	if err := vibejson.EachObject(doc, func(key string, _ vibejson.RawValue) error {
		switch key {
		case "env", "tier", "sla_ms":
			return errInput
		}
		return nil
	}); err != nil {
		return dst, ext.KindNull, false, err
	}
	budget, tier := int64(250), "standard"
	switch string(a[1].Bytes) {
	case "prod":
		budget, tier = 50, "critical"
	case "staging":
		budget, tier = 150, "elevated"
	}
	dst = append(dst, '{')
	if body := bytes.TrimSpace(doc[1 : len(doc)-1]); len(body) > 0 {
		dst = append(dst, body...)
		dst = append(dst, ',')
	}
	dst = vibejson.AppendStringBytes(append(dst, "\"env\":"...), a[1].Bytes)
	dst = vibejson.AppendString(append(dst, ",\"tier\":"...), tier)
	dst = strconv.AppendInt(append(dst, ",\"sla_ms\":"...), budget, 10)
	return append(dst, '}'), ext.KindText, false, nil
}

func visitTags(doc []byte, yield func([]ext.Arg) bool) error {
	tags, ok, err := vibejson.GetRaw(doc, "/tags")
	if err != nil || !ok {
		return err
	}
	var row [2]ext.Arg
	var scratch []byte
	return vibejson.EachArray(tags.Bytes(), func(i int, v vibejson.RawValue) error {
		b, ok := v.StringBytes()
		if !ok {
			var err error
			scratch, ok, err = v.AppendText(scratch[:0])
			if err != nil {
				return err
			}
			if !ok {
				return errInput
			}
			b = scratch
		}
		row[0], row[1] = ext.TextArg(b), ext.Float64Arg(1/float64(i+1))
		if !yield(row[:]) {
			return errStop
		}
		return nil
	})
}

// SLA is mergeable per-worker state for sla_compliance_pct.
type SLA struct{ passed, total uint64 }

func (s *SLA) Add(latency, budget int64) {
	s.total++
	if latency <= budget {
		s.passed++
	}
}
func (s *SLA) Merge(other SLA) { s.passed += other.passed; s.total += other.total }
func (s SLA) Percent() float64 {
	if s.total == 0 {
		return 100
	}
	return 100 * float64(s.passed) / float64(s.total)
}
