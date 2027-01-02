package sqlscalar

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/thesyncim/vibejson"
	"github.com/thesyncim/vibejson/document"
	"github.com/thesyncim/vibejson/x/byteview"

	"github.com/thesyncim/vibedb-ext/qcell"
)

var errJSONStop = errors.New("json stop")

var jsonNullLiteral = []byte("null")

func (r *State) scalarJSONBuildArray(
	argIdx []int32, arena *[]byte, intermediate *qcell.IntermediateBudget, charge *int64,
) (ScalarValue, error) {
	var need int64 = 2
	for i, idx := range argIdx {
		if i > 0 {
			need = saturatedBytes(need, 1)
		}
		need = saturatedBytes(need, scalarJSONEncodedLen(r.Values[idx]))
	}
	if err := reserveScalarArena(intermediate, charge, arena, need, "scalar json_build_array workspace"); err != nil {
		return ScalarValue{}, err
	}
	growScalarArena(arena, int(need))
	start := len(*arena)
	*arena = append(*arena, '[')
	for i, idx := range argIdx {
		if i > 0 {
			*arena = append(*arena, ',')
		}
		*arena = appendScalarJSON(*arena, r.Values[idx])
	}
	*arena = append(*arena, ']')
	return arenaJSONValue(arena, start), nil
}

func (r *State) scalarJSONObjectKey(
	name string, v ScalarValue, dedup bool,
	arena *[]byte, intermediate *qcell.IntermediateBudget, charge *int64,
) (string, error) {
	if v.isNull() {
		return "", fmt.Errorf("%w: %s key must not be null", ErrScalarType, name)
	}
	if v.Value.Kind == KindString {
		return v.Value.SVal, nil
	}
	if !dedup && (v.Direct || v.Exact) && len(v.Cell.Raw) != 0 {
		return byteview.String(v.Cell.Raw), nil
	}
	kLen := scalarDisplayLen(v)
	if err := reserveScalarArena(intermediate, charge, arena, kLen, "scalar json_build_object workspace"); err != nil {
		return "", err
	}
	growScalarArena(arena, int(kLen))
	ks := len(*arena)
	*arena = appendScalarDisplay(*arena, v)
	return byteview.String((*arena)[ks:len(*arena):len(*arena)]), nil
}

func (r *State) evalJSONNonStrictFunc(
	name string,
	argIdx []int32,
	argc int,
	arena *[]byte,
	intermediate *qcell.IntermediateBudget,
	intermediateCharge *int64,
) (ScalarValue, error) {
	switch name {
	case "json_build_array", "jsonb_build_array":
		return r.scalarJSONBuildArray(argIdx, arena, intermediate, intermediateCharge)
	case "json_build_object", "jsonb_build_object":
		if argc%2 != 0 {
			return ScalarValue{}, fmt.Errorf("%w: %s requires an even number of arguments", ErrScalarType, name)
		}
		nPairs := argc / 2
		isJSONB := name == "jsonb_build_object"
		if isJSONB && nPairs > 1 {
			type jsonbBuildEntry struct {
				key string
				val int32
			}
			var entryStack [16]jsonbBuildEntry
			var entries []jsonbBuildEntry
			if nPairs <= len(entryStack) {
				entries = entryStack[:nPairs]
			} else {
				entries = make([]jsonbBuildEntry, nPairs)
			}
			for i := range nPairs {
				k, err := r.scalarJSONObjectKey(name, r.Values[argIdx[i*2]], true, arena, intermediate, intermediateCharge)
				if err != nil {
					return ScalarValue{}, err
				}
				entries[i] = jsonbBuildEntry{key: k, val: argIdx[i*2+1]}
			}
			// Stable sort by PostgreSQL canonical jsonb key order (length
			// ascending, then lexicographic bytes) so duplicate keys stay in
			// argument order for last-wins deduplication.
			if len(entries) <= 32 {
				for i := 1; i < len(entries); i++ {
					cur := entries[i]
					j := i - 1
					for j >= 0 && (len(entries[j].key) > len(cur.key) ||
						(len(entries[j].key) == len(cur.key) && entries[j].key > cur.key)) {
						entries[j+1] = entries[j]
						j--
					}
					entries[j+1] = cur
				}
			} else {
				slices.SortStableFunc(entries, func(a, b jsonbBuildEntry) int {
					if c := cmp.Compare(len(a.key), len(b.key)); c != 0 {
						return c
					}
					return cmp.Compare(a.key, b.key)
				})
			}
			out := 0
			for i := range entries {
				if out > 0 && entries[out-1].key == entries[i].key {
					entries[out-1] = entries[i]
				} else {
					entries[out] = entries[i]
					out++
				}
			}
			entries = entries[:out]
			var need int64 = 2
			for i, e := range entries {
				if i > 0 {
					need = saturatedBytes(need, 1)
				}
				need = saturatedBytes(saturatedBytes(need, jsonStringEncodedLen(e.key)), 1)
				need = saturatedBytes(need, scalarJSONEncodedLen(r.Values[e.val]))
			}
			if err := reserveScalarArena(intermediate, intermediateCharge, arena, need, "scalar json_build_object workspace"); err != nil {
				return ScalarValue{}, err
			}
			growScalarArena(arena, int(need))
			start := len(*arena)
			*arena = append(*arena, '{')
			for i, e := range entries {
				if i > 0 {
					*arena = append(*arena, ',')
				}
				*arena = appendJSONString(*arena, e.key)
				*arena = append(*arena, ':')
				*arena = appendScalarJSON(*arena, r.Values[e.val])
			}
			*arena = append(*arena, '}')
			return arenaJSONValue(arena, start), nil
		}
		var keyStack [16]string
		var keys []string
		if nPairs <= len(keyStack) {
			keys = keyStack[:nPairs]
		} else {
			keys = make([]string, nPairs)
		}
		for i := range nPairs {
			k, err := r.scalarJSONObjectKey(name, r.Values[argIdx[i*2]], false, arena, intermediate, intermediateCharge)
			if err != nil {
				return ScalarValue{}, err
			}
			keys[i] = k
		}
		var need int64 = 2
		for i := range nPairs {
			if i > 0 {
				need = saturatedBytes(need, 1)
			}
			need = saturatedBytes(saturatedBytes(need, jsonStringEncodedLen(keys[i])), 1)
			need = saturatedBytes(need, scalarJSONEncodedLen(r.Values[argIdx[i*2+1]]))
		}
		if err := reserveScalarArena(intermediate, intermediateCharge, arena, need, "scalar json_build_object workspace"); err != nil {
			return ScalarValue{}, err
		}
		growScalarArena(arena, int(need))
		start := len(*arena)
		*arena = append(*arena, '{')
		for i := range nPairs {
			if i > 0 {
				*arena = append(*arena, ',')
			}
			*arena = appendJSONString(*arena, keys[i])
			*arena = append(*arena, ':')
			*arena = appendScalarJSON(*arena, r.Values[argIdx[i*2+1]])
		}
		*arena = append(*arena, '}')
		return arenaJSONValue(arena, start), nil
	case "to_json", "to_jsonb":
		if argc != 1 {
			return ScalarValue{}, fmt.Errorf("%w: %s requires 1 argument", ErrScalarType, name)
		}
		need := scalarJSONEncodedLen(r.Values[argIdx[0]])
		if err := reserveScalarArena(intermediate, intermediateCharge, arena, need, "scalar to_json workspace"); err != nil {
			return ScalarValue{}, err
		}
		growScalarArena(arena, int(need))
		start := len(*arena)
		*arena = appendScalarJSON(*arena, r.Values[argIdx[0]])
		return arenaJSONValueBounded(arena, start, intermediate, intermediateCharge, "scalar to_json workspace")
	case "json_typeof", "jsonb_typeof":
		if argc != 1 {
			return ScalarValue{}, fmt.Errorf("%w: %s requires 1 argument", ErrScalarType, name)
		}
		v := r.Values[argIdx[0]]
		if v.isNull() {
			return nullScalarValue(), nil
		}
		return ScalarValue{Value: Scalar{Kind: KindString, SVal: scalarJSONTypeOf(v)}}, nil
	default:
		return r.evalExtOrCustomFunc(name, argIdx, arena)
	}
}

func (r *State) evalJSONFunc(
	name string,
	argIdx []int32,
	argc int,
	arena *[]byte,
	intermediate *qcell.IntermediateBudget,
	intermediateCharge *int64,
	cancel *qcell.CancelFlag,
) (ScalarValue, error) {
	switch name {
	case "json_array_length", "jsonb_array_length":
		if argc != 1 {
			return ScalarValue{}, fmt.Errorf("%w: %s requires 1 argument", ErrScalarType, name)
		}
		raw := scalarJSONBytes(r.Values[argIdx[0]], arena)
		var count int64
		if err := vibejson.EachArray(raw, func(_ int, _ vibejson.RawValue) error {
			count++
			return nil
		}); err != nil {
			return ScalarValue{}, fmt.Errorf("%w: %s expects a JSON array", ErrScalarType, name)
		}
		return ScalarValue{Value: arenaIntScalar(arena, count)}, nil
	case "json_extract_path", "jsonb_extract_path", "json_extract_path_text", "jsonb_extract_path_text":
		if argc < 1 {
			return ScalarValue{}, fmt.Errorf("%w: %s requires at least 1 argument", ErrScalarType, name)
		}
		rawBytes, err := scalarJSONBytesBounded(r.Values[argIdx[0]], arena, intermediate, intermediateCharge, "scalar json_extract_path workspace")
		if err != nil {
			return ScalarValue{}, err
		}
		raw := trimASCIIBytes(rawBytes)
		if !vibejson.Valid(raw) {
			return ScalarValue{}, fmt.Errorf("%w: invalid input syntax for type json", ErrScalarInvalidText)
		}
		cur := vibejson.RawValue{Src: raw}
		for _, pathIdx := range argIdx[1:] {
			key, err := requireStringArg(name, r.Values[pathIdx])
			if err != nil {
				return ScalarValue{}, err
			}
			switch cur.Kind() {
			case document.Object:
				var next vibejson.RawValue
				found := false
				if err := vibejson.EachObject(cur.Bytes(), func(k string, v vibejson.RawValue) error {
					if k == key {
						next = v
						found = true
					}
					return nil
				}); err != nil || !found {
					return nullScalarValue(), nil
				}
				cur = next
			case document.Array:
				idx, ok := parseASCIIInt(key)
				if !ok {
					return nullScalarValue(), nil
				}
				if idx < 0 {
					arrLen := 0
					if err := vibejson.EachArray(cur.Bytes(), func(_ int, _ vibejson.RawValue) error {
						arrLen++
						return nil
					}); err != nil {
						return nullScalarValue(), nil
					}
					idx = arrLen + idx
					if idx < 0 {
						return nullScalarValue(), nil
					}
				}
				var next vibejson.RawValue
				found := false
				if err := vibejson.EachArray(cur.Bytes(), func(i int, v vibejson.RawValue) error {
					if i == idx {
						next = v
						found = true
						return errJSONStop
					}
					return nil
				}); (err != nil && !errors.Is(err, errJSONStop)) || !found {
					return nullScalarValue(), nil
				}
				cur = next
			default:
				return nullScalarValue(), nil
			}
		}
		if cur.IsNull() {
			if strings.HasSuffix(name, "_text") {
				return nullScalarValue(), nil
			}
			return ScalarValue{
				Value: Scalar{Kind: KindNull, Raw: jsonNullLiteral},
				Cell:  qcell.NullCell(),
				Exact: true,
			}, nil
		}
		if strings.HasSuffix(name, "_text") {
			if cur.Kind() == document.String {
				if content, clean := cur.StringBytes(); clean {
					return ScalarValue{Value: Scalar{Kind: KindString, SVal: byteview.String(content)}}, nil
				}
				curBytes := cur.Bytes()
				if err := reserveScalarArena(intermediate, intermediateCharge, arena, int64(len(curBytes)), "scalar json_extract_path workspace"); err != nil {
					return ScalarValue{}, err
				}
				start := len(*arena)
				var ok bool
				var err error
				*arena, ok, err = cur.AppendText(*arena)
				if !ok || err != nil {
					*arena = append(*arena, curBytes...)
				}
				return arenaStringValue(arena, start), nil
			}
			return ScalarValue{Value: Scalar{Kind: KindString, SVal: byteview.String(cur.Bytes())}}, nil
		}
		if err := appendArenaRaw(arena, cur.Bytes(), intermediate, intermediateCharge, "scalar json_extract_path workspace"); err != nil {
			return ScalarValue{}, err
		}
		return arenaJSONValueBounded(arena, len(*arena)-len(cur.Bytes()), intermediate, intermediateCharge, "scalar json_extract_path workspace")
	case "json_strip_nulls", "jsonb_strip_nulls":
		if argc != 1 {
			return ScalarValue{}, fmt.Errorf("%w: %s requires 1 argument", ErrScalarType, name)
		}
		rawBytes, err := scalarJSONBytesBounded(r.Values[argIdx[0]], arena, intermediate, intermediateCharge, "scalar json_strip_nulls workspace")
		if err != nil {
			return ScalarValue{}, err
		}
		raw := trimASCIIBytes(rawBytes)
		if err := vibejson.Validate(raw); err != nil {
			return ScalarValue{}, err
		}
		start := len(*arena)
		if err := appendStripJSONNulls(arena, vibejson.RawValue{Src: raw}, intermediate, intermediateCharge, cancel); err != nil {
			return ScalarValue{}, err
		}
		return arenaJSONValueBounded(arena, start, intermediate, intermediateCharge, "scalar json_strip_nulls workspace")
	case "jsonb_pretty":
		if argc != 1 {
			return ScalarValue{}, fmt.Errorf("%w: jsonb_pretty requires 1 argument", ErrScalarType)
		}
		raw, err := scalarJSONBytesBounded(r.Values[argIdx[0]], arena, intermediate, intermediateCharge, "scalar jsonb_pretty workspace")
		if err != nil {
			return ScalarValue{}, err
		}
		if err := vibejson.Validate(raw); err != nil {
			return ScalarValue{}, err
		}
		need := jsonPrettyUpperBound(raw)
		if err := reserveScalarArena(intermediate, intermediateCharge, arena, need, "scalar jsonb_pretty workspace"); err != nil {
			return ScalarValue{}, err
		}
		growScalarArena(arena, int(need))
		start := len(*arena)
		*arena, err = vibejson.AppendIndent(*arena, raw, "", "    ")
		if err != nil {
			return ScalarValue{}, err
		}
		return arenaStringValue(arena, start), nil
	case "jsonb_set", "json_set":
		if argc < 3 || argc > 4 {
			return ScalarValue{}, fmt.Errorf("%w: %s requires 3 or 4 arguments", ErrScalarType, name)
		}
		targetRaw, err := scalarJSONSetTarget(r.Values[argIdx[0]], arena, intermediate, intermediateCharge)
		if err != nil {
			if isScalarControlErr(err) {
				return ScalarValue{}, err
			}
			return ScalarValue{}, fmt.Errorf("%w: %s target is not valid JSON", ErrScalarType, name)
		}
		pathStr, err := requireStringArg(name, r.Values[argIdx[1]])
		if err != nil {
			return ScalarValue{}, err
		}
		var pathBuf [16]string
		segments, err := parsePGJSONPathInto(pathStr, pathBuf[:0], arena, intermediate, intermediateCharge)
		if err != nil {
			return ScalarValue{}, err
		}
		newValRaw, err := scalarJSONSetValue(r.Values[argIdx[2]], arena, intermediate, intermediateCharge)
		if err != nil {
			return ScalarValue{}, err
		}
		createMissing := true
		if argc == 4 {
			if r.Values[argIdx[3]].Value.Kind != KindBool {
				return ScalarValue{}, fmt.Errorf("%w: %s create_if_missing argument must be boolean", ErrScalarType, name)
			}
			createMissing = r.Values[argIdx[3]].Value.BVal
		}
		start := len(*arena)
		if err := appendJSONSetPath(arena, vibejson.RawValue{Src: targetRaw}, segments, newValRaw, createMissing, intermediate, intermediateCharge, cancel); err != nil {
			return ScalarValue{}, err
		}
		return arenaJSONValueBounded(arena, start, intermediate, intermediateCharge, "scalar jsonb_set workspace")
	default:
		return r.evalExtOrCustomFunc(name, argIdx, arena)
	}
}

func jsonPrettyUpperBound(raw []byte) int64 {
	total := int64(len(raw))
	var depth int64
	inString := false
	escaped := false
	for _, b := range raw {
		if inString {
			if escaped {
				escaped = false
			} else if b == '\\' {
				escaped = true
			} else if b == '"' {
				inString = false
			}
			continue
		}
		switch b {
		case '"':
			inString = true
		case '{', '[':
			depth++
			total = saturatedBytes(total, saturatedBytes(1, saturatedProduct(depth, 4)))
		case ',':
			total = saturatedBytes(total, saturatedBytes(1, saturatedProduct(depth, 4)))
		case ':':
			total = saturatedBytes(total, 1)
		case '}', ']':
			if depth > 0 {
				depth--
			}
			total = saturatedBytes(total, saturatedBytes(1, saturatedProduct(depth, 4)))
		}
	}
	return total
}

func parsePGJSONPathInto(
	s string,
	dst []string,
	arena *[]byte,
	intermediate *qcell.IntermediateBudget,
	charge *int64,
) ([]string, error) {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '{' && s[len(s)-1] == '}' {
		return parsePGArrayPathInto(s[1:len(s)-1], dst, arena, intermediate, charge)
	}
	if len(s) >= 2 && s[0] == '[' && s[len(s)-1] == ']' {
		baseLen := len(dst)
		var controlErr error
		err := vibejson.EachArray(byteview.Bytes(s), func(_ int, elem vibejson.RawValue) error {
			if elem.Kind() != document.String {
				return ErrScalarType
			}
			if content, clean := elem.StringBytes(); clean {
				dst = append(dst, byteview.String(content))
				return nil
			}
			if err := reserveScalarArena(intermediate, charge, arena, int64(len(elem.Bytes())), "scalar jsonb_set workspace"); err != nil {
				controlErr = err
				return err
			}
			start := len(*arena)
			var ok bool
			var decErr error
			*arena, ok, decErr = elem.AppendText(*arena)
			if !ok || decErr != nil {
				return ErrScalarType
			}
			dst = append(dst, byteview.String((*arena)[start:len(*arena):len(*arena)]))
			return nil
		})
		if controlErr != nil {
			return nil, controlErr
		}
		if err == nil {
			return dst, nil
		}
		dst = dst[:baseLen]
	}
	if s == "" {
		return dst, nil
	}
	return append(dst, s), nil
}

func parsePGArrayPathInto(
	inner string,
	dst []string,
	arena *[]byte,
	intermediate *qcell.IntermediateBudget,
	charge *int64,
) ([]string, error) {
	baseLen := len(dst)
	i := 0
	for i < len(inner) && isASCIISpace(inner[i]) {
		i++
	}
	if i == len(inner) {
		return dst, nil
	}
	for {
		if i >= len(inner) {
			return dst[:baseLen], fmt.Errorf("%w: malformed JSON path array", ErrScalarType)
		}
		if inner[i] == '"' {
			i++
			start := i
			hasEscape := false
			closed := false
			for i < len(inner) {
				b := inner[i]
				if b == '\\' {
					if i+1 >= len(inner) {
						return dst[:baseLen], fmt.Errorf("%w: malformed JSON path array", ErrScalarType)
					}
					hasEscape = true
					i += 2
					continue
				}
				if b == '"' {
					closed = true
					break
				}
				i++
			}
			if !closed {
				return dst[:baseLen], fmt.Errorf("%w: malformed JSON path array", ErrScalarType)
			}
			raw := inner[start:i]
			i++
			var elem string
			if !hasEscape {
				elem = raw
			} else {
				var err error
				elem, err = unescapePGArrayElem(raw, arena, intermediate, charge)
				if err != nil {
					return dst[:baseLen], err
				}
			}
			dst = append(dst, elem)
			for i < len(inner) && isASCIISpace(inner[i]) {
				i++
			}
			if i == len(inner) {
				return dst, nil
			}
			if inner[i] != ',' {
				return dst[:baseLen], fmt.Errorf("%w: malformed JSON path array", ErrScalarType)
			}
			i++
			for i < len(inner) && isASCIISpace(inner[i]) {
				i++
			}
			continue
		}
		start := i
		hasEscape := false
		lastEnd := i
		for i < len(inner) && inner[i] != ',' {
			b := inner[i]
			if b == '\\' {
				if i+1 >= len(inner) {
					return dst[:baseLen], fmt.Errorf("%w: malformed JSON path array", ErrScalarType)
				}
				hasEscape = true
				i += 2
				lastEnd = i
				continue
			}
			if b == '"' {
				return dst[:baseLen], fmt.Errorf("%w: malformed JSON path array", ErrScalarType)
			}
			i++
			if !isASCIISpace(b) {
				lastEnd = i
			}
		}
		if lastEnd == start {
			return dst[:baseLen], fmt.Errorf("%w: malformed JSON path array", ErrScalarType)
		}
		raw := inner[start:lastEnd]
		var elem string
		if !hasEscape {
			elem = raw
		} else {
			var err error
			elem, err = unescapePGArrayElem(raw, arena, intermediate, charge)
			if err != nil {
				return dst[:baseLen], err
			}
		}
		dst = append(dst, elem)
		if i == len(inner) {
			return dst, nil
		}
		i++ // ','
		for i < len(inner) && isASCIISpace(inner[i]) {
			i++
		}
	}
}

func unescapePGArrayElem(
	raw string,
	arena *[]byte,
	intermediate *qcell.IntermediateBudget,
	charge *int64,
) (string, error) {
	if err := reserveScalarArena(intermediate, charge, arena, int64(len(raw)), "scalar jsonb_set workspace"); err != nil {
		return "", err
	}
	start := len(*arena)
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) {
			i++
		}
		*arena = append(*arena, raw[i])
	}
	return byteview.String((*arena)[start:len(*arena):len(*arena)]), nil
}

func trimASCIIBytes(b []byte) []byte {
	start, end := 0, len(b)
	for start < end && isASCIISpace(b[start]) {
		start++
	}
	for end > start && isASCIISpace(b[end-1]) {
		end--
	}
	return b[start:end]
}

func appendJSONStringFallback(
	arena *[]byte,
	s string,
	intermediate *qcell.IntermediateBudget,
	charge *int64,
	resource string,
) ([]byte, error) {
	need := jsonStringEncodedLen(s)
	if err := reserveScalarArena(intermediate, charge, arena, need, resource); err != nil {
		return nil, err
	}
	growScalarArena(arena, int(need))
	start := len(*arena)
	*arena = appendJSONString(*arena, s)
	return (*arena)[start:len(*arena):len(*arena)], nil
}

func scalarJSONSetTarget(
	v ScalarValue,
	arena *[]byte,
	intermediate *qcell.IntermediateBudget,
	charge *int64,
) ([]byte, error) {
	const resource = "scalar jsonb_set workspace"
	if !v.Direct && !v.Exact && v.Value.Kind == KindString {
		trimmed := strings.TrimSpace(v.Value.SVal)
		if len(trimmed) > 0 && vibejson.Valid(byteview.Bytes(trimmed)) {
			return byteview.Bytes(trimmed), nil
		}
		return appendJSONStringFallback(arena, v.Value.SVal, intermediate, charge, resource)
	}
	rawBytes, err := scalarJSONBytesBounded(v, arena, intermediate, charge, resource)
	if err != nil {
		return nil, err
	}
	raw := trimASCIIBytes(rawBytes)
	if err := vibejson.Validate(raw); err != nil {
		return nil, err
	}
	rv := vibejson.RawValue{Src: raw}
	if rv.Kind() == document.String {
		if content, clean := rv.StringBytes(); clean {
			trimmed := trimASCIIBytes(content)
			if len(trimmed) > 0 && vibejson.Valid(trimmed) {
				return trimmed, nil
			}
		} else {
			if err := reserveScalarArena(intermediate, charge, arena, int64(len(raw)), resource); err != nil {
				return nil, err
			}
			start := len(*arena)
			if decoded, ok, err := rv.AppendText(*arena); ok && err == nil {
				*arena = decoded
				cand := trimASCIIBytes((*arena)[start:len(*arena):len(*arena)])
				if len(cand) > 0 && vibejson.Valid(cand) {
					return cand, nil
				}
			}
		}
	}
	return raw, nil
}

func scalarJSONSetValue(
	v ScalarValue,
	arena *[]byte,
	intermediate *qcell.IntermediateBudget,
	charge *int64,
) ([]byte, error) {
	const resource = "scalar jsonb_set workspace"
	if v.Direct || v.Exact {
		raw, err := scalarJSONBytesBounded(v, arena, intermediate, charge, resource)
		if err != nil {
			return nil, err
		}
		trimmed := trimASCIIBytes(raw)
		if len(trimmed) == 0 || !vibejson.Valid(trimmed) {
			return nil, fmt.Errorf("%w: invalid input syntax for type json", ErrScalarInvalidText)
		}
		return trimmed, nil
	}
	if v.Value.Kind == KindString {
		trimmed := trimASCIIBytes(byteview.Bytes(v.Value.SVal))
		if len(trimmed) == 0 || !vibejson.Valid(trimmed) {
			return nil, fmt.Errorf("%w: invalid input syntax for type json", ErrScalarInvalidText)
		}
		return trimmed, nil
	}
	return scalarJSONBytesBounded(v, arena, intermediate, charge, resource)
}

func appendArenaRaw(arena *[]byte, src []byte, intermediate *qcell.IntermediateBudget, charge *int64, resource string) error {
	if err := reserveScalarArena(intermediate, charge, arena, int64(len(src)), resource); err != nil {
		return err
	}
	*arena = append(*arena, src...)
	return nil
}

func appendJSONArraySep(arena *[]byte, first *bool, intermediate *qcell.IntermediateBudget, charge *int64, resource string) error {
	if *first {
		*first = false
		return nil
	}
	if err := reserveScalarArena(intermediate, charge, arena, 1, resource); err != nil {
		return err
	}
	*arena = append(*arena, ',')
	return nil
}

func appendJSONObjectKeyPrefix(arena *[]byte, k string, first *bool, intermediate *qcell.IntermediateBudget, charge *int64, resource string) error {
	if err := reserveScalarArena(intermediate, charge, arena, saturatedBytes(jsonStringEncodedLen(k), 2), resource); err != nil {
		return err
	}
	if !*first {
		*arena = append(*arena, ',')
	}
	*first = false
	*arena = appendJSONString(*arena, k)
	*arena = append(*arena, ':')
	return nil
}

func writeJSONSetTarget(
	arena *[]byte,
	v vibejson.RawValue,
	path []string,
	newVal []byte,
	createMissing bool,
	intermediate *qcell.IntermediateBudget,
	charge *int64,
	cancel *qcell.CancelFlag,
	resource string,
) error {
	if len(path) == 1 {
		return appendArenaRaw(arena, newVal, intermediate, charge, resource)
	}
	return appendJSONSetPath(arena, v, path[1:], newVal, createMissing, intermediate, charge, cancel)
}

func appendJSONSetPath(
	arena *[]byte,
	target vibejson.RawValue,
	path []string,
	newVal []byte,
	createMissing bool,
	intermediate *qcell.IntermediateBudget,
	charge *int64,
	cancel *qcell.CancelFlag,
) error {
	const resource = "scalar jsonb_set workspace"
	if len(path) == 0 {
		return appendArenaRaw(arena, newVal, intermediate, charge, resource)
	}
	key := path[0]
	switch target.Kind() {
	case document.Object:
		if err := reserveScalarArena(intermediate, charge, arena, 2, resource); err != nil {
			return err
		}
		*arena = append(*arena, '{')
		first, found, count := true, false, 0
		err := vibejson.EachObject(target.Bytes(), func(k string, v vibejson.RawValue) error {
			if err := cancel.Checkpoint(count); err != nil {
				return err
			}
			count++
			if err := appendJSONObjectKeyPrefix(arena, k, &first, intermediate, charge, resource); err != nil {
				return err
			}
			if k == key {
				found = true
				return writeJSONSetTarget(arena, v, path, newVal, createMissing, intermediate, charge, cancel, resource)
			}
			return appendArenaRaw(arena, v.Bytes(), intermediate, charge, resource)
		})
		if err != nil {
			return err
		}
		if !found && createMissing && len(path) == 1 {
			if err := appendJSONObjectKeyPrefix(arena, key, &first, intermediate, charge, resource); err != nil {
				return err
			}
			if err := appendArenaRaw(arena, newVal, intermediate, charge, resource); err != nil {
				return err
			}
		}
		*arena = append(*arena, '}')
		return nil
	case document.Array:
		idx, ok := parseASCIIInt(key)
		if !ok {
			return appendArenaRaw(arena, target.Bytes(), intermediate, charge, resource)
		}
		arrLen := 0
		if err := vibejson.EachArray(target.Bytes(), func(_ int, _ vibejson.RawValue) error {
			arrLen++
			return nil
		}); err != nil {
			return err
		}
		if idx < 0 {
			idx = arrLen + idx
		}
		outOfBounds := idx < 0 || idx >= arrLen
		if outOfBounds && (!createMissing || len(path) != 1) {
			return appendArenaRaw(arena, target.Bytes(), intermediate, charge, resource)
		}
		if err := reserveScalarArena(intermediate, charge, arena, 2, resource); err != nil {
			return err
		}
		*arena = append(*arena, '[')
		first := true
		if outOfBounds && idx < 0 {
			first = false
			if err := appendArenaRaw(arena, newVal, intermediate, charge, resource); err != nil {
				return err
			}
		}
		if err := vibejson.EachArray(target.Bytes(), func(i int, v vibejson.RawValue) error {
			if err := cancel.Checkpoint(i); err != nil {
				return err
			}
			if err := appendJSONArraySep(arena, &first, intermediate, charge, resource); err != nil {
				return err
			}
			if !outOfBounds && i == idx {
				return writeJSONSetTarget(arena, v, path, newVal, createMissing, intermediate, charge, cancel, resource)
			}
			return appendArenaRaw(arena, v.Bytes(), intermediate, charge, resource)
		}); err != nil {
			return err
		}
		if outOfBounds && idx >= arrLen {
			if err := appendJSONArraySep(arena, &first, intermediate, charge, resource); err != nil {
				return err
			}
			if err := appendArenaRaw(arena, newVal, intermediate, charge, resource); err != nil {
				return err
			}
		}
		*arena = append(*arena, ']')
		return nil
	default:
		return appendArenaRaw(arena, target.Bytes(), intermediate, charge, resource)
	}
}

func appendStripJSONNulls(
	arena *[]byte,
	raw vibejson.RawValue,
	intermediate *qcell.IntermediateBudget,
	charge *int64,
	cancel *qcell.CancelFlag,
) error {
	const resource = "scalar json_strip_nulls workspace"
	switch raw.Kind() {
	case document.Object:
		if err := reserveScalarArena(intermediate, charge, arena, 2, resource); err != nil {
			return err
		}
		*arena = append(*arena, '{')
		first, count := true, 0
		err := vibejson.EachObject(raw.Bytes(), func(k string, v vibejson.RawValue) error {
			if err := cancel.Checkpoint(count); err != nil {
				return err
			}
			count++
			if v.IsNull() {
				return nil
			}
			if err := appendJSONObjectKeyPrefix(arena, k, &first, intermediate, charge, resource); err != nil {
				return err
			}
			return appendStripJSONNulls(arena, v, intermediate, charge, cancel)
		})
		if err != nil {
			return err
		}
		*arena = append(*arena, '}')
		return nil
	case document.Array:
		if err := reserveScalarArena(intermediate, charge, arena, 2, resource); err != nil {
			return err
		}
		*arena = append(*arena, '[')
		err := vibejson.EachArray(raw.Bytes(), func(i int, v vibejson.RawValue) error {
			if err := cancel.Checkpoint(i); err != nil {
				return err
			}
			if i > 0 {
				if err := reserveScalarArena(intermediate, charge, arena, 1, resource); err != nil {
					return err
				}
				*arena = append(*arena, ',')
			}
			return appendStripJSONNulls(arena, v, intermediate, charge, cancel)
		})
		if err != nil {
			return err
		}
		*arena = append(*arena, ']')
		return nil
	default:
		return appendArenaRaw(arena, raw.Bytes(), intermediate, charge, resource)
	}
}

func jsonTypeFromRaw(raw []byte) string {
	for _, b := range raw {
		if isASCIISpace(b) {
			continue
		}
		switch b {
		case '{':
			return "object"
		case '[':
			return "array"
		case '"':
			return "string"
		case 't', 'f':
			return "boolean"
		case 'n':
			return "null"
		default:
			return "number"
		}
	}
	return "null"
}

func scalarJSONTypeOf(v ScalarValue) string {
	if v.Direct || v.Exact {
		switch v.Cell.Kind {
		case qcell.KindNull:
			return "null"
		case qcell.KindBool:
			return "boolean"
		case qcell.KindNumber:
			return "number"
		case qcell.KindString:
			return "string"
		default:
			return jsonTypeFromRaw(v.Cell.Raw)
		}
	}
	switch v.Value.Kind {
	case KindString:
		return "string"
	case KindBool:
		return "boolean"
	case KindNumber:
		return "number"
	case KindNull:
		return "null"
	default:
		return jsonTypeFromRaw(v.Value.Raw)
	}
}
