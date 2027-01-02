package jsonpath

import (
	"bytes"
	"errors"
	"math"
	"strconv"

	"github.com/thesyncim/vibedb-ext/filterterm"
	"github.com/thesyncim/vibejson"
	"github.com/thesyncim/vibejson/document"
	"github.com/thesyncim/vibejson/x/byteview"
)

const (
	triUnknown int8 = -1
	triFalse   int8 = 0
	triTrue    int8 = 1
)

var errStrictMiss = errors.New("jsonpath strict miss")

type pathValKind uint8

const (
	pvNull pathValKind = iota
	pvBool
	pvNumber
	pvString
	pvArray
	pvObject
)

type pathVal struct {
	kind pathValKind
	b    bool
	f    float64
	hasF bool
	data []byte // decoded UTF-8 for pvString, JSON bytes for pvNumber/pvArray/pvObject
}

// EvalScratch holds reusable per-statement scratch buffers for SQLPath
// evaluation so warm row loops run at 0 B/op, 0 allocs/op.
type EvalScratch struct {
	items   []pathVal
	strBuf  []byte
	numBuf  []byte
	rootVal pathVal
	curVal  pathVal
	arrLen  int
	strict  bool
	depth   int
}

// Clear resets scratch state while retaining allocated capacity.
func (s *EvalScratch) Clear() {
	if s == nil {
		return
	}
	clear(s.items)
	s.items = s.items[:0]
	s.strBuf = s.strBuf[:0]
	s.numBuf = s.numBuf[:0]
	s.rootVal = pathVal{}
	s.curVal = pathVal{}
	s.arrLen = 0
	s.strict = false
	s.depth = 0
}

// Match evaluates PostgreSQL's `jsonb @@ jsonpath` (jsonb_path_match)
// predicate against a single JSON/JSONB document.
//
// When valid is false, the SQL result is NULL (empty/multi-element/non-boolean
// sequence, unknown comparison, or strict structural miss).
func (p *SQLPath) Match(doc []byte, scratch *EvalScratch) (matched, valid bool, err error) {
	if p == nil || !p.compiled {
		return false, false, errors.New("jsonpath: uncompiled SQLPath")
	}
	doc = trimWS(doc)
	if len(doc) == 0 {
		return false, false, nil
	}
	if scratch == nil {
		var local EvalScratch
		scratch = &local
	}
	scratch.Clear()
	scratch.strict = p.strict
	root, ok := classifyDocVal(vibejson.RawValue{Src: doc}, &scratch.strBuf)
	if !ok {
		return false, false, errors.New("jsonpath: invalid JSON input")
	}
	scratch.rootVal = root
	scratch.curVal = root

	start, end, evalErr := p.evalNode(p.root, scratch)
	if evalErr != nil {
		if errors.Is(evalErr, errStrictMiss) {
			return false, false, nil
		}
		return false, false, evalErr
	}
	if end-start != 1 {
		return false, false, nil
	}
	v := scratch.items[start]
	if v.kind != pvBool {
		return false, false, nil
	}
	return v.b, true, nil
}

func trimWS(b []byte) []byte {
	lo := 0
	for lo < len(b) && (b[lo] == ' ' || b[lo] == '\t' || b[lo] == '\n' || b[lo] == '\r') {
		lo++
	}
	hi := len(b)
	for hi > lo && (b[hi-1] == ' ' || b[hi-1] == '\t' || b[hi-1] == '\n' || b[hi-1] == '\r') {
		hi--
	}
	return b[lo:hi]
}

func classifyDocVal(rv vibejson.RawValue, strBuf *[]byte) (pathVal, bool) {
	b := rv.Bytes()
	if len(b) == 0 {
		return pathVal{}, false
	}
	switch rv.Kind() {
	case document.Null:
		return pathVal{kind: pvNull, data: b}, true
	case document.Bool:
		bv, ok := rv.Bool()
		if !ok {
			return pathVal{}, false
		}
		return pathVal{kind: pvBool, b: bv, data: b}, true
	case document.Number:
		return pathVal{kind: pvNumber, data: b}, true
	case document.String:
		if s, clean := rv.StringBytes(); clean {
			return pathVal{kind: pvString, data: s}, true
		}
		mark := len(*strBuf)
		out, ok, err := rv.AppendText(*strBuf)
		if !ok || err != nil {
			return pathVal{}, false
		}
		*strBuf = out
		return pathVal{kind: pvString, data: (*strBuf)[mark:len(*strBuf):len(*strBuf)]}, true
	case document.Array:
		return pathVal{kind: pvArray, data: b}, true
	case document.Object:
		return pathVal{kind: pvObject, data: b}, true
	default:
		return pathVal{}, false
	}
}

func (p *SQLPath) nodeRaw(n *sqlPathNode) []byte {
	return p.raw[n.rawOff : n.rawOff+n.rawLen]
}

func (p *SQLPath) pushVal(s *EvalScratch, v pathVal) {
	s.items = append(s.items, v)
}

func (p *SQLPath) pushBoolOrNull(s *EvalScratch, t int8) (int, int) {
	start := len(s.items)
	switch t {
	case triTrue:
		p.pushVal(s, pathVal{kind: pvBool, b: true})
	case triFalse:
		p.pushVal(s, pathVal{kind: pvBool, b: false})
	default:
		p.pushVal(s, pathVal{kind: pvNull})
	}
	return start, len(s.items)
}

func (p *SQLPath) evalNode(idx int32, s *EvalScratch) (int, int, error) {
	s.depth++
	if s.depth > maxSQLPathDepth {
		s.depth--
		return 0, 0, errors.New("jsonpath: evaluation depth exceeded")
	}
	defer func() { s.depth-- }()

	n := &p.nodes[idx]
	switch n.kind {
	case spRoot:
		start := len(s.items)
		p.pushVal(s, s.rootVal)
		return start, len(s.items), nil
	case spCurrent:
		start := len(s.items)
		p.pushVal(s, s.curVal)
		return start, len(s.items), nil
	case spLast:
		start := len(s.items)
		mark := len(s.numBuf)
		s.numBuf = strconv.AppendInt(s.numBuf, int64(s.arrLen-1), 10)
		p.pushVal(s, pathVal{kind: pvNumber, f: float64(s.arrLen - 1), hasF: true, data: s.numBuf[mark:len(s.numBuf):len(s.numBuf)]})
		return start, len(s.items), nil
	case spNull:
		start := len(s.items)
		p.pushVal(s, pathVal{kind: pvNull})
		return start, len(s.items), nil
	case spBool:
		start := len(s.items)
		p.pushVal(s, pathVal{kind: pvBool, b: n.op != 0})
		return start, len(s.items), nil
	case spNumber:
		start := len(s.items)
		p.pushVal(s, pathVal{kind: pvNumber, data: p.nodeRaw(n)})
		return start, len(s.items), nil
	case spString:
		start := len(s.items)
		p.pushVal(s, pathVal{kind: pvString, data: p.nodeRaw(n)})
		return start, len(s.items), nil
	case spMember:
		return p.evalMember(n, s)
	case spWildMember:
		return p.evalWildMember(n, s)
	case spWildRecursive:
		return p.evalWildRecursive(n, s)
	case spWildSubscript:
		return p.evalWildSubscript(n, s)
	case spSubscript:
		return p.evalSubscript(n, s)
	case spFilter:
		return p.evalFilter(n, s)
	case spMethod:
		return p.evalMethod(n, s)
	case spNot:
		t, err := p.evalPred(n.left, s)
		if err != nil {
			return 0, 0, err
		}
		if t == triTrue {
			t = triFalse
		} else if t == triFalse {
			t = triTrue
		}
		a, b := p.pushBoolOrNull(s, t)
		return a, b, nil
	case spAnd:
		lt, err := p.evalPred(n.left, s)
		if err != nil && !errors.Is(err, errStrictMiss) {
			return 0, 0, err
		}
		if err != nil {
			lt = triUnknown
		}
		if lt == triFalse {
			a, b := p.pushBoolOrNull(s, triFalse)
			return a, b, nil
		}
		rt, err := p.evalPred(n.right, s)
		if err != nil && !errors.Is(err, errStrictMiss) {
			return 0, 0, err
		}
		if err != nil {
			rt = triUnknown
		}
		if rt == triFalse {
			a, b := p.pushBoolOrNull(s, triFalse)
			return a, b, nil
		}
		if lt == triTrue && rt == triTrue {
			a, b := p.pushBoolOrNull(s, triTrue)
			return a, b, nil
		}
		a, b := p.pushBoolOrNull(s, triUnknown)
		return a, b, nil
	case spOr:
		lt, err := p.evalPred(n.left, s)
		if err != nil && !errors.Is(err, errStrictMiss) {
			return 0, 0, err
		}
		if err != nil {
			lt = triUnknown
		}
		if lt == triTrue {
			a, b := p.pushBoolOrNull(s, triTrue)
			return a, b, nil
		}
		rt, err := p.evalPred(n.right, s)
		if err != nil && !errors.Is(err, errStrictMiss) {
			return 0, 0, err
		}
		if err != nil {
			rt = triUnknown
		}
		if rt == triTrue {
			a, b := p.pushBoolOrNull(s, triTrue)
			return a, b, nil
		}
		if lt == triUnknown || rt == triUnknown {
			a, b := p.pushBoolOrNull(s, triUnknown)
			return a, b, nil
		}
		a, b := p.pushBoolOrNull(s, triFalse)
		return a, b, nil
	case spIsUnknown:
		t, err := p.evalPred(n.left, s)
		if err != nil && !errors.Is(err, errStrictMiss) {
			return 0, 0, err
		}
		if err != nil || t == triUnknown {
			a, b := p.pushBoolOrNull(s, triTrue)
			return a, b, nil
		}
		a, b := p.pushBoolOrNull(s, triFalse)
		return a, b, nil
	case spExists:
		a, b, err := p.evalNode(n.left, s)
		s.items = s.items[:a]
		if err != nil {
			if errors.Is(err, errStrictMiss) {
				x, y := p.pushBoolOrNull(s, triUnknown)
				return x, y, nil
			}
			return 0, 0, err
		}
		if b > a {
			x, y := p.pushBoolOrNull(s, triTrue)
			return x, y, nil
		}
		x, y := p.pushBoolOrNull(s, triFalse)
		return x, y, nil
	case spStartsWith:
		return p.evalStartsWith(n, s)
	case spLikeRegex:
		return p.evalLikeRegex(n, s)
	case spCmp:
		return p.evalCmp(n, s)
	case spPos, spNeg:
		return p.evalUnaryArith(n, s)
	case spAdd, spSub, spMul, spDiv, spMod:
		return p.evalBinaryArith(n, s)
	default:
		return 0, 0, errors.New("jsonpath: unknown AST node")
	}
}

func (p *SQLPath) evalPred(idx int32, s *EvalScratch) (int8, error) {
	a, b, err := p.evalNode(idx, s)
	if err != nil {
		return triUnknown, err
	}
	if b-a != 1 {
		s.items = s.items[:a]
		return triUnknown, nil
	}
	v := s.items[a]
	s.items = s.items[:a]
	if v.kind != pvBool {
		return triUnknown, nil
	}
	if v.b {
		return triTrue, nil
	}
	return triFalse, nil
}

func (p *SQLPath) unwrapArray(v pathVal, s *EvalScratch) error {
	if v.kind != pvArray {
		p.pushVal(s, v)
		return nil
	}
	return vibejson.EachArray(v.data, func(_ int, elem vibejson.RawValue) error {
		ev, ok := classifyDocVal(elem, &s.strBuf)
		if !ok {
			return errors.New("jsonpath: invalid array element")
		}
		p.pushVal(s, ev)
		return nil
	})
}

func (p *SQLPath) evalMember(n *sqlPathNode, s *EvalScratch) (int, int, error) {
	ba, bb, err := p.evalNode(n.left, s)
	if err != nil {
		return 0, 0, err
	}
	key := byteview.String(p.nodeRaw(n))
	outStart := len(s.items)
	for i := ba; i < bb; i++ {
		if err := p.extractMember(s.items[i], key, s); err != nil {
			return 0, 0, err
		}
	}
	return p.compact(ba, outStart, len(s.items), s)
}

func (p *SQLPath) extractMember(v pathVal, key string, s *EvalScratch) error {
	if v.kind == pvArray && !s.strict {
		return vibejson.EachArray(v.data, func(_ int, elem vibejson.RawValue) error {
			ev, ok := classifyDocVal(elem, &s.strBuf)
			if !ok {
				return errors.New("jsonpath: invalid array element")
			}
			return p.extractMemberObject(ev, key, s)
		})
	}
	return p.extractMemberObject(v, key, s)
}

func (p *SQLPath) extractMemberObject(v pathVal, key string, s *EvalScratch) error {
	if v.kind != pvObject {
		if s.strict {
			return errStrictMiss
		}
		return nil
	}
	var found pathVal
	okFound := false
	if err := vibejson.EachObject(v.data, func(k string, val vibejson.RawValue) error {
		if k == key {
			cv, ok := classifyDocVal(val, &s.strBuf)
			if !ok {
				return errors.New("jsonpath: invalid object member")
			}
			found = cv
			okFound = true
		}
		return nil
	}); err != nil {
		return err
	}
	if !okFound {
		if s.strict {
			return errStrictMiss
		}
		return nil
	}
	p.pushVal(s, found)
	return nil
}

func (p *SQLPath) evalWildMember(n *sqlPathNode, s *EvalScratch) (int, int, error) {
	ba, bb, err := p.evalNode(n.left, s)
	if err != nil {
		return 0, 0, err
	}
	outStart := len(s.items)
	for i := ba; i < bb; i++ {
		if err := p.extractAllMembers(s.items[i], s); err != nil {
			return 0, 0, err
		}
	}
	return p.compact(ba, outStart, len(s.items), s)
}

func (p *SQLPath) extractAllMembers(v pathVal, s *EvalScratch) error {
	if v.kind == pvArray && !s.strict {
		return vibejson.EachArray(v.data, func(_ int, elem vibejson.RawValue) error {
			ev, ok := classifyDocVal(elem, &s.strBuf)
			if !ok {
				return errors.New("jsonpath: invalid array element")
			}
			return p.extractAllMembers(ev, s)
		})
	}
	if v.kind != pvObject {
		if s.strict {
			return errStrictMiss
		}
		return nil
	}
	return vibejson.EachObject(v.data, func(_ string, val vibejson.RawValue) error {
		cv, ok := classifyDocVal(val, &s.strBuf)
		if !ok {
			return errors.New("jsonpath: invalid object member")
		}
		p.pushVal(s, cv)
		return nil
	})
}

func (p *SQLPath) evalWildRecursive(n *sqlPathNode, s *EvalScratch) (int, int, error) {
	ba, bb, err := p.evalNode(n.left, s)
	if err != nil {
		return 0, 0, err
	}
	outStart := len(s.items)
	for i := ba; i < bb; i++ {
		if err := p.collectRecursive(s.items[i], s, 0); err != nil {
			return 0, 0, err
		}
	}
	return p.compact(ba, outStart, len(s.items), s)
}

func (p *SQLPath) collectRecursive(v pathVal, s *EvalScratch, depth int) error {
	if depth > maxSQLPathDepth {
		return errors.New("jsonpath: recursive descent depth exceeded")
	}
	p.pushVal(s, v)
	switch v.kind {
	case pvArray:
		return vibejson.EachArray(v.data, func(_ int, elem vibejson.RawValue) error {
			ev, ok := classifyDocVal(elem, &s.strBuf)
			if !ok {
				return errors.New("jsonpath: invalid array element")
			}
			return p.collectRecursive(ev, s, depth+1)
		})
	case pvObject:
		return vibejson.EachObject(v.data, func(_ string, val vibejson.RawValue) error {
			cv, ok := classifyDocVal(val, &s.strBuf)
			if !ok {
				return errors.New("jsonpath: invalid object member")
			}
			return p.collectRecursive(cv, s, depth+1)
		})
	default:
		return nil
	}
}

func (p *SQLPath) evalWildSubscript(n *sqlPathNode, s *EvalScratch) (int, int, error) {
	ba, bb, err := p.evalNode(n.left, s)
	if err != nil {
		return 0, 0, err
	}
	outStart := len(s.items)
	for i := ba; i < bb; i++ {
		v := s.items[i]
		if v.kind == pvArray {
			if err := p.unwrapArray(v, s); err != nil {
				return 0, 0, err
			}
		} else if !s.strict {
			p.pushVal(s, v)
		} else {
			return 0, 0, errStrictMiss
		}
	}
	return p.compact(ba, outStart, len(s.items), s)
}

func (p *SQLPath) evalSubscript(n *sqlPathNode, s *EvalScratch) (int, int, error) {
	ba, bb, err := p.evalNode(n.left, s)
	if err != nil {
		return 0, 0, err
	}
	subs := p.subs[n.extraOff : n.extraOff+n.extraLen]
	outStart := len(s.items)
	savedArrLen := s.arrLen
	defer func() { s.arrLen = savedArrLen }()

	for i := ba; i < bb; i++ {
		v := s.items[i]
		if v.kind != pvArray {
			if s.strict {
				return 0, 0, errStrictMiss
			}
			s.arrLen = 1
			for _, sub := range subs {
				lo, hi, ok, err := p.evalSubRange(sub, s)
				if err != nil {
					return 0, 0, err
				}
				if ok && lo <= 0 && 0 <= hi {
					p.pushVal(s, v)
				}
			}
			continue
		}
		elemStart := len(s.items)
		if err := p.unwrapArray(v, s); err != nil {
			return 0, 0, err
		}
		arrLen := len(s.items) - elemStart
		s.arrLen = arrLen
		pickStart := len(s.items)
		for _, sub := range subs {
			lo, hi, ok, err := p.evalSubRange(sub, s)
			if err != nil {
				return 0, 0, err
			}
			if !ok {
				continue
			}
			if lo < 0 {
				if s.strict {
					return 0, 0, errStrictMiss
				}
				lo = 0
			}
			if hi >= arrLen {
				if s.strict {
					return 0, 0, errStrictMiss
				}
				hi = arrLen - 1
			}
			for j := lo; j <= hi; j++ {
				p.pushVal(s, s.items[elemStart+j])
			}
		}
		// Move picked elements over elemStart..pickStart.
		picked := len(s.items) - pickStart
		copy(s.items[elemStart:], s.items[pickStart:])
		s.items = s.items[:elemStart+picked]
	}
	return p.compact(ba, outStart, len(s.items), s)
}

func (p *SQLPath) evalSubRange(sub sqlPathSubscript, s *EvalScratch) (lo, hi int, ok bool, err error) {
	lo, ok, err = p.evalInt(sub.from, s)
	if err != nil || !ok {
		return 0, 0, false, err
	}
	if sub.to < 0 {
		return lo, lo, true, nil
	}
	hi, ok, err = p.evalInt(sub.to, s)
	if err != nil || !ok {
		return 0, 0, false, err
	}
	return lo, hi, true, nil
}

func (p *SQLPath) evalInt(idx int32, s *EvalScratch) (int, bool, error) {
	a, b, err := p.evalNode(idx, s)
	if err != nil {
		return 0, false, err
	}
	if b-a != 1 {
		s.items = s.items[:a]
		return 0, false, nil
	}
	v := s.items[a]
	s.items = s.items[:a]
	f, ok := valAsFloat64(v)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false, nil
	}
	return int(math.Trunc(f)), true, nil
}

func (p *SQLPath) evalFilter(n *sqlPathNode, s *EvalScratch) (int, int, error) {
	ba, bb, err := p.evalNode(n.left, s)
	if err != nil {
		return 0, 0, err
	}
	savedCur := s.curVal
	defer func() { s.curVal = savedCur }()

	outStart := len(s.items)
	for i := ba; i < bb; i++ {
		v := s.items[i]
		if v.kind == pvArray && !s.strict {
			elemStart := len(s.items)
			if err := p.unwrapArray(v, s); err != nil {
				return 0, 0, err
			}
			elemEnd := len(s.items)
			keepStart := elemEnd
			for j := elemStart; j < elemEnd; j++ {
				s.curVal = s.items[j]
				t, err := p.evalPred(n.right, s)
				if err != nil && !errors.Is(err, errStrictMiss) {
					return 0, 0, err
				}
				if err == nil && t == triTrue {
					p.pushVal(s, s.items[j])
				}
			}
			kept := len(s.items) - keepStart
			copy(s.items[elemStart:], s.items[keepStart:])
			s.items = s.items[:elemStart+kept]
			continue
		}
		s.curVal = v
		t, err := p.evalPred(n.right, s)
		if err != nil && !errors.Is(err, errStrictMiss) {
			return 0, 0, err
		}
		if err == nil && t == triTrue {
			p.pushVal(s, v)
		}
	}
	return p.compact(ba, outStart, len(s.items), s)
}

func (p *SQLPath) evalMethod(n *sqlPathNode, s *EvalScratch) (int, int, error) {
	ba, bb, err := p.evalNode(n.left, s)
	if err != nil {
		return 0, 0, err
	}
	method := sqlPathMethod(n.op)
	outStart := len(s.items)
	for i := ba; i < bb; i++ {
		v := s.items[i]
		switch method {
		case spMethodType:
			var tname string
			switch v.kind {
			case pvNull:
				tname = "null"
			case pvBool:
				tname = "boolean"
			case pvNumber:
				tname = "number"
			case pvString:
				tname = "string"
			case pvArray:
				tname = "array"
			case pvObject:
				tname = "object"
			}
			p.pushVal(s, pathVal{kind: pvString, data: byteview.Bytes(tname)})
		case spMethodSize:
			sz := 1
			if v.kind == pvArray {
				sz = 0
				_ = vibejson.EachArray(v.data, func(_ int, _ vibejson.RawValue) error {
					sz++
					return nil
				})
			} else if s.strict {
				return 0, 0, errStrictMiss
			}
			mark := len(s.numBuf)
			s.numBuf = strconv.AppendInt(s.numBuf, int64(sz), 10)
			p.pushVal(s, pathVal{kind: pvNumber, f: float64(sz), hasF: true, data: s.numBuf[mark:len(s.numBuf):len(s.numBuf)]})
		case spMethodAbs, spMethodFloor, spMethodCeiling, spMethodDouble:
			f, ok := valAsFloat64(v)
			if !ok {
				if s.strict {
					return 0, 0, errStrictMiss
				}
				continue
			}
			switch method {
			case spMethodAbs:
				f = math.Abs(f)
			case spMethodFloor:
				f = math.Floor(f)
			case spMethodCeiling:
				f = math.Ceil(f)
			}
			if math.IsNaN(f) || math.IsInf(f, 0) {
				return 0, 0, errStrictMiss
			}
			mark := len(s.numBuf)
			s.numBuf = strconv.AppendFloat(s.numBuf, f, 'g', -1, 64)
			p.pushVal(s, pathVal{kind: pvNumber, f: f, hasF: true, data: s.numBuf[mark:len(s.numBuf):len(s.numBuf)]})
		}
	}
	return p.compact(ba, outStart, len(s.items), s)
}

func (p *SQLPath) evalStartsWith(n *sqlPathNode, s *EvalScratch) (int, int, error) {
	la, lb, err := p.evalNode(n.left, s)
	if err != nil {
		return 0, 0, err
	}
	ra, rb, err := p.evalNode(n.right, s)
	if err != nil {
		return 0, 0, err
	}
	if rb-ra != 1 || s.items[ra].kind != pvString {
		s.items = s.items[:la]
		a, b := p.pushBoolOrNull(s, triUnknown)
		return a, b, nil
	}
	prefix := s.items[ra].data
	sawUnknown := false
	matched := false
	for i := la; i < lb; i++ {
		v := s.items[i]
		if v.kind != pvString {
			sawUnknown = true
			continue
		}
		if bytes.HasPrefix(v.data, prefix) {
			matched = true
			break
		}
	}
	s.items = s.items[:la]
	res := triFalse
	if matched {
		res = triTrue
	} else if sawUnknown {
		res = triUnknown
	}
	a, b := p.pushBoolOrNull(s, res)
	return a, b, nil
}

func (p *SQLPath) evalLikeRegex(n *sqlPathNode, s *EvalScratch) (int, int, error) {
	la, lb, err := p.evalNode(n.left, s)
	if err != nil {
		return 0, 0, err
	}
	re := p.regexes[n.extraOff]
	sawUnknown := false
	matched := false
	for i := la; i < lb; i++ {
		v := s.items[i]
		if v.kind != pvString {
			sawUnknown = true
			continue
		}
		if re.Match(v.data) {
			matched = true
			break
		}
	}
	s.items = s.items[:la]
	res := triFalse
	if matched {
		res = triTrue
	} else if sawUnknown {
		res = triUnknown
	}
	a, b := p.pushBoolOrNull(s, res)
	return a, b, nil
}

func (p *SQLPath) evalCmp(n *sqlPathNode, s *EvalScratch) (int, int, error) {
	la, lb, err := p.evalNode(n.left, s)
	if err != nil {
		return 0, 0, err
	}
	ra, rb, err := p.evalNode(n.right, s)
	if err != nil {
		return 0, 0, err
	}
	// In lax mode, unwrap arrays on both sides for comparisons.
	luStart := len(s.items)
	if !s.strict {
		for i := la; i < lb; i++ {
			if err := p.unwrapArray(s.items[i], s); err != nil {
				return 0, 0, err
			}
		}
	} else {
		s.items = append(s.items, s.items[la:lb]...)
	}
	luEnd := len(s.items)
	ruStart := luEnd
	if !s.strict {
		for i := ra; i < rb; i++ {
			if err := p.unwrapArray(s.items[i], s); err != nil {
				return 0, 0, err
			}
		}
	} else {
		s.items = append(s.items, s.items[ra:rb]...)
	}
	ruEnd := len(s.items)

	op := sqlPathCmpOp(n.op)
	sawUnknown := false
	matched := false
	for i := luStart; i < luEnd && !matched; i++ {
		for j := ruStart; j < ruEnd; j++ {
			t := comparePathVals(s.items[i], s.items[j], op)
			if t == triTrue {
				matched = true
				break
			}
			if t == triUnknown {
				sawUnknown = true
			}
		}
	}
	s.items = s.items[:la]
	res := triFalse
	if matched {
		res = triTrue
	} else if sawUnknown {
		res = triUnknown
	}
	a, b := p.pushBoolOrNull(s, res)
	return a, b, nil
}

func comparePathVals(a, b pathVal, op sqlPathCmpOp) int8 {
	if a.kind == pvNull || b.kind == pvNull {
		switch op {
		case spCmpEq:
			if a.kind == pvNull && b.kind == pvNull {
				return triTrue
			}
			return triFalse
		case spCmpNe:
			if a.kind == pvNull && b.kind == pvNull {
				return triFalse
			}
			return triTrue
		default:
			return triUnknown
		}
	}
	if a.kind != b.kind {
		return triUnknown
	}
	var c int
	switch a.kind {
	case pvBool:
		if op != spCmpEq && op != spCmpNe {
			return triUnknown
		}
		if a.b == b.b {
			c = 0
		} else if !a.b {
			c = -1
		} else {
			c = 1
		}
	case pvNumber:
		if a.hasF && b.hasF {
			if a.f < b.f {
				c = -1
			} else if a.f > b.f {
				c = 1
			}
		} else {
			c = filterterm.CompareValidatedJSONNumbers(a.data, b.data)
		}
	case pvString:
		c = bytes.Compare(a.data, b.data)
	default:
		return triUnknown
	}
	switch op {
	case spCmpEq:
		if c == 0 {
			return triTrue
		}
	case spCmpNe:
		if c != 0 {
			return triTrue
		}
	case spCmpLt:
		if c < 0 {
			return triTrue
		}
	case spCmpLe:
		if c <= 0 {
			return triTrue
		}
	case spCmpGt:
		if c > 0 {
			return triTrue
		}
	case spCmpGe:
		if c >= 0 {
			return triTrue
		}
	}
	return triFalse
}

func valAsFloat64(v pathVal) (float64, bool) {
	if v.kind != pvNumber {
		return 0, false
	}
	if v.hasF {
		return v.f, true
	}
	f, err := strconv.ParseFloat(byteview.String(v.data), 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

func (p *SQLPath) evalUnaryArith(n *sqlPathNode, s *EvalScratch) (int, int, error) {
	ba, bb, err := p.evalNode(n.left, s)
	if err != nil {
		return 0, 0, err
	}
	outStart := len(s.items)
	for i := ba; i < bb; i++ {
		v := s.items[i]
		if v.kind == pvArray && !s.strict {
			elemStart := len(s.items)
			if err := p.unwrapArray(v, s); err != nil {
				return 0, 0, err
			}
			elemEnd := len(s.items)
			for j := elemStart; j < elemEnd; j++ {
				f, ok := valAsFloat64(s.items[j])
				if !ok {
					if s.strict {
						return 0, 0, errStrictMiss
					}
					continue
				}
				if n.kind == spNeg {
					f = -f
				}
				mark := len(s.numBuf)
				s.numBuf = strconv.AppendFloat(s.numBuf, f, 'g', -1, 64)
				p.pushVal(s, pathVal{kind: pvNumber, f: f, hasF: true, data: s.numBuf[mark:len(s.numBuf):len(s.numBuf)]})
			}
			kept := len(s.items) - elemEnd
			copy(s.items[elemStart:], s.items[elemEnd:])
			s.items = s.items[:elemStart+kept]
			continue
		}
		f, ok := valAsFloat64(v)
		if !ok {
			if s.strict {
				return 0, 0, errStrictMiss
			}
			continue
		}
		if n.kind == spNeg {
			f = -f
		}
		mark := len(s.numBuf)
		s.numBuf = strconv.AppendFloat(s.numBuf, f, 'g', -1, 64)
		p.pushVal(s, pathVal{kind: pvNumber, f: f, hasF: true, data: s.numBuf[mark:len(s.numBuf):len(s.numBuf)]})
	}
	return p.compact(ba, outStart, len(s.items), s)
}

func (p *SQLPath) evalBinaryArith(n *sqlPathNode, s *EvalScratch) (int, int, error) {
	la, lb, err := p.evalNode(n.left, s)
	if err != nil {
		return 0, 0, err
	}
	ra, rb, err := p.evalNode(n.right, s)
	if err != nil {
		return 0, 0, err
	}
	if lb-la != 1 || rb-ra != 1 {
		if s.strict {
			return 0, 0, errStrictMiss
		}
		s.items = s.items[:la]
		return la, la, nil
	}
	lf, lok := valAsFloat64(s.items[la])
	rf, rok := valAsFloat64(s.items[ra])
	s.items = s.items[:la]
	if !lok || !rok {
		if s.strict {
			return 0, 0, errStrictMiss
		}
		return la, la, nil
	}
	var out float64
	switch n.kind {
	case spAdd:
		out = lf + rf
	case spSub:
		out = lf - rf
	case spMul:
		out = lf * rf
	case spDiv:
		if rf == 0 {
			return 0, 0, errStrictMiss
		}
		out = lf / rf
	case spMod:
		if rf == 0 {
			return 0, 0, errStrictMiss
		}
		out = math.Mod(lf, rf)
	}
	if math.IsNaN(out) || math.IsInf(out, 0) {
		return 0, 0, errStrictMiss
	}
	mark := len(s.numBuf)
	s.numBuf = strconv.AppendFloat(s.numBuf, out, 'g', -1, 64)
	p.pushVal(s, pathVal{kind: pvNumber, f: out, hasF: true, data: s.numBuf[mark:len(s.numBuf):len(s.numBuf)]})
	return la, la + 1, nil
}

func (p *SQLPath) compact(dstStart, srcStart, srcEnd int, s *EvalScratch) (int, int, error) {
	n := srcEnd - srcStart
	if dstStart != srcStart {
		copy(s.items[dstStart:], s.items[srcStart:srcEnd])
	}
	s.items = s.items[:dstStart+n]
	return dstStart, dstStart + n, nil
}
