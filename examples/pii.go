package examples

import (
	"strconv"

	ext "github.com/thesyncim/vibedb-ext"
	"github.com/thesyncim/vibedb-ext/examples/internal/pii"
)

// PIIGuard demonstrates borrowed text, append-only results and streaming rows.
func PIIGuard() *ext.Extension {
	e := &ext.Extension{Name: "pii-guard", Version: "2.0.0"}
	e.AddKernel("redact_pii", ext.TextKernel(func(dst, in []byte) ([]byte, error) { return pii.AppendRedacted(dst, in, false), nil }), ext.VolatilityImmutable)
	e.AddKernel("extract_domain", ext.TextKernel(pii.AppendDomain), ext.VolatilityImmutable)
	e.AddKernel("luhn_valid", ext.TextPredicate(pii.LuhnValid), ext.VolatilityImmutable)
	e.ScalarFuncs = append(e.ScalarFuncs, scalar("redact_pii_mode", 2, ext.KindText, redactMode))
	tokens := table{[]ext.TableColumn{{Name: "kind", Kind: ext.KindText}, {Name: "masked", Kind: ext.KindText}, {Name: "offset", Kind: ext.KindInt64}}, visitTokens}
	e.TableFuncs = []ext.TableFuncDef{tokens.definition("extract_pii_tokens")}
	return e
}

func redactMode(dst []byte, a []ext.Arg) ([]byte, ext.Kind, bool, error) {
	if a[0].Kind != ext.KindText || a[1].Kind != ext.KindText {
		return dst, ext.KindNull, false, errInput
	}
	in := a[0].Bytes
	switch string(a[1].Bytes) {
	case "strict", "mask_last4":
		dst = pii.AppendRedacted(dst, in, string(a[1].Bytes) == "mask_last4")
	case "audit":
		var n int64
		err := pii.ScanTokens(in, func(_, _ []byte, _ int64) error { n++; return nil })
		if err != nil {
			return dst, ext.KindNull, false, err
		}
		dst = strconv.AppendInt(append(dst, "pii_count="...), n, 10)
	default:
		return dst, ext.KindNull, false, errInput
	}
	return dst, ext.KindText, false, nil
}

func visitTokens(in []byte, yield func([]ext.Arg) bool) error {
	var row [3]ext.Arg
	return pii.ScanTokens(in, func(kind, masked []byte, offset int64) error {
		row[0], row[1], row[2] = ext.TextArg(kind), ext.TextArg(masked), ext.Int64Arg(offset)
		if !yield(row[:]) {
			return errStop
		}
		return nil
	})
}
