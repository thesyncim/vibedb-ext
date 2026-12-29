// Package sqloracle provides deterministic SQL schema/query generators and
// differential parity oracles (TLP, NoREC, DQP, DML maintenance, and
// columnar-vs-document parity) built solely on database/sql and
// github.com/thesyncim/vibekit/bytemap.
package sqloracle

import (
	"fmt"
	"math/big"
	"strconv"
)

func encodeDriverCellForDiff(v any, colType ColType) (string, error) {
	if v == nil {
		return "N", nil
	}
	switch x := v.(type) {
	case bool:
		if x {
			return "B:1", nil
		}
		return "B:0", nil
	case int64:
		return "Q:" + new(big.Rat).SetInt64(x).RatString(), nil
	case float64:
		r, ok, err := parseExactRat(x)
		if err != nil || !ok {
			return "", fmt.Errorf("invalid driver float64 %v: %v", x, err)
		}
		return "Q:" + r.RatString(), nil
	case []byte:
		if colType == ColNumeric || colType == ColInteger {
			r, ok, err := parseExactRat(x)
			if err != nil || !ok {
				return "", fmt.Errorf("invalid driver numeric %q: %v", string(x), err)
			}
			return "Q:" + r.RatString(), nil
		}
		s := string(x)
		return "S:" + strconv.Itoa(len(s)) + ":" + s, nil
	case string:
		if colType == ColNumeric || colType == ColInteger {
			r, ok, err := parseExactRat(x)
			if err != nil || !ok {
				return "", fmt.Errorf("invalid driver numeric %q: %v", x, err)
			}
			return "Q:" + r.RatString(), nil
		}
		return "S:" + strconv.Itoa(len(x)) + ":" + x, nil
	default:
		s := fmt.Sprint(x)
		return "O:" + strconv.Itoa(len(s)) + ":" + s, nil
	}
}
