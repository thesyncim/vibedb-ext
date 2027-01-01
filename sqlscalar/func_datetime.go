package sqlscalar

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	sqlast "github.com/thesyncim/vibedb-ext/sql"
	"github.com/thesyncim/vibeexpr/pginput"
	"github.com/thesyncim/vibeexpr/sqldatetime"
	"github.com/thesyncim/vibejson/x/byteview"
)

func equalFoldASCII(a, lower string) bool {
	return sqldatetime.EqualFoldASCII(a, lower)
}

func appendISODate(dst []byte, t time.Time) []byte {
	return sqldatetime.AppendISODate(dst, t)
}

func (r *State) evalDateTimeNonStrictFunc(
	name string,
	argIdx []int32,
	argc int,
	arena *[]byte,
) (ScalarValue, error) {
	switch name {
	case "now", "transaction_timestamp", "statement_timestamp", "clock_timestamp":
		if argc != 0 {
			return ScalarValue{}, fmt.Errorf("%w: %s takes no arguments", ErrScalarType, name)
		}
		var at time.Time
		switch name {
		case "statement_timestamp":
			at = microsTime(r.Clock.Statement)
		case "clock_timestamp":
			at = time.Now()
			if r.Clock.Submitted != 0 {
				at = microsTime(r.Clock.Submitted)
			}
		default:
			at = microsTime(r.Clock.Transaction)
		}
		start := len(*arena)
		*arena = appendCanonicalTimestampUTC(*arena, at)
		return arenaStringValue(arena, start), nil
	case "current_timestamp", "localtimestamp", "current_time", "localtime":
		now, err := r.sqlValueFuncNow(name, argIdx)
		if err != nil {
			return ScalarValue{}, err
		}
		start := len(*arena)
		switch name {
		case "current_time":
			*arena = appendPGTimeOfDay(*arena, now, true)
		case "localtime":
			*arena = appendPGTimeOfDay(*arena, now, false)
		default:
			// The session time zone is UTC, so LOCALTIMESTAMP's wall clock
			// and CURRENT_TIMESTAMP's instant share one canonical spelling;
			// the node's timestamp kind tells them apart.
			*arena = appendCanonicalTimestampUTC(*arena, now)
		}
		return arenaStringValue(arena, start), nil
	case "current_date":
		if argc != 0 {
			return ScalarValue{}, fmt.Errorf("%w: current_date takes no arguments", ErrScalarType)
		}
		start := len(*arena)
		*arena = appendISODate(*arena, microsTime(r.Clock.Transaction))
		return arenaStringValue(arena, start), nil
	default:
		return r.evalExtOrCustomFunc(name, argIdx, arena)
	}
}

func (r *State) evalDateTimeFunc(
	name string,
	argIdx []int32,
	argc int,
	arena *[]byte,
) (ScalarValue, error) {
	switch name {
	case "to_timestamp":
		if argc != 1 {
			return ScalarValue{}, fmt.Errorf("%w: to_timestamp takes 1 argument, seconds since 1970-01-01 00:00:00 UTC; to_timestamp(text, text) is not supported", ErrScalarType)
		}
		if r.Values[argIdx[0]].isNull() {
			return nullScalarValue(), nil
		}
		secs, err := requireNumberArg(name, r.Values[argIdx[0]])
		if err != nil {
			return ScalarValue{}, err
		}
		tm, err := timestampFromEpochSeconds(secs)
		if err != nil {
			return ScalarValue{}, err
		}
		start := len(*arena)
		*arena = appendCanonicalTimestampUTC(*arena, tm)
		return arenaStringValue(arena, start), nil
	case "date_trunc", "extract", "date_part":
		if argc != 2 {
			return ScalarValue{}, fmt.Errorf("%w: %s requires 2 arguments", ErrScalarType, name)
		}
		field, err := requireStringArg(name, r.Values[argIdx[0]])
		if err != nil {
			return ScalarValue{}, err
		}
		tsStr, err := requireStringArg(name, r.Values[argIdx[1]])
		if err != nil {
			return ScalarValue{}, err
		}
		if name != "date_trunc" && argIdx[1] >= 0 && int(argIdx[1]) < len(r.Nodes) {
			if argType := r.Nodes[argIdx[1]].SQLType; argType == sqlast.SQLTypeTime || argType == sqlast.SQLTypeTimeTZ {
				return evalExtractTime(field, tsStr, argType == sqlast.SQLTypeTimeTZ, arena)
			}
		}
		tm, err := parseFlexibleTimestamp(tsStr)
		infinite, isInfinite := "", false
		if err != nil {
			if name == "date_trunc" {
				infinite, isInfinite = sqlast.InfiniteTimestamp(tsStr)
			}
			if !isInfinite {
				return ScalarValue{}, fmt.Errorf("%w: %v", ErrScalarInvalidText, err)
			}
		}
		tm = tm.UTC()
		if name == "date_trunc" {
			var trunc time.Time
			switch {
			case equalFoldASCII(field, "year"):
				trunc = time.Date(tm.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
			case equalFoldASCII(field, "month"):
				trunc = time.Date(tm.Year(), tm.Month(), 1, 0, 0, 0, 0, time.UTC)
			case equalFoldASCII(field, "day"):
				trunc = time.Date(tm.Year(), tm.Month(), tm.Day(), 0, 0, 0, 0, time.UTC)
			case equalFoldASCII(field, "hour"):
				trunc = time.Date(tm.Year(), tm.Month(), tm.Day(), tm.Hour(), 0, 0, 0, time.UTC)
			case equalFoldASCII(field, "minute"):
				trunc = time.Date(tm.Year(), tm.Month(), tm.Day(), tm.Hour(), tm.Minute(), 0, 0, time.UTC)
			case equalFoldASCII(field, "second"):
				trunc = time.Date(tm.Year(), tm.Month(), tm.Day(), tm.Hour(), tm.Minute(), tm.Second(), 0, time.UTC)
			default:
				return ScalarValue{}, fmt.Errorf("%w: unsupported date_trunc field %q", ErrScalarInvalidText, field)
			}
			if isInfinite {
				return ScalarValue{Value: Scalar{Kind: KindString, SVal: infinite}}, nil
			}
			start := len(*arena)
			*arena = appendCanonicalTimestampUTC(*arena, trunc)
			return arenaStringValue(arena, start), nil
		}
		var val int64
		switch {
		case equalFoldASCII(field, "year"):
			val = int64(tm.Year())
		case equalFoldASCII(field, "month"):
			val = int64(tm.Month())
		case equalFoldASCII(field, "day"):
			val = int64(tm.Day())
		case equalFoldASCII(field, "hour"):
			val = int64(tm.Hour())
		case equalFoldASCII(field, "minute"):
			val = int64(tm.Minute())
		case equalFoldASCII(field, "second"):
			secMicros := int64(tm.Second())*1_000_000 + int64(tm.Nanosecond()/1000)
			return scaledMicrosValue(arena, secMicros, 1_000_000, 6), nil
		case equalFoldASCII(field, "dow"):
			val = int64(tm.Weekday())
		case equalFoldASCII(field, "doy"):
			val = int64(tm.YearDay())
		case equalFoldASCII(field, "epoch"):
			out := float64(tm.Unix()) + float64(tm.Nanosecond())/1e9
			return ScalarValue{Value: arenaFloatScalar(arena, out)}, nil
		default:
			return ScalarValue{}, fmt.Errorf("%w: unsupported extract field %q", ErrScalarInvalidText, field)
		}
		return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: val}}, nil
	default:
		return r.evalExtOrCustomFunc(name, argIdx, arena)
	}
}

type extractUnitError struct {
	code string
	msg  string
}

func (e *extractUnitError) Error() string    { return e.msg }
func (e *extractUnitError) SQLState() string { return e.code }

func evalExtractTime(field, raw string, withZone bool, arena *[]byte) (ScalarValue, error) {
	us, zone, err := pginput.ParseTime(raw, withZone, time.Now())
	if err != nil {
		return ScalarValue{}, fmt.Errorf("%w: %v", ErrScalarInvalidText, err)
	}
	secs := us / 1_000_000
	fsec := us % 1_000_000
	secMicros := (secs%60)*1_000_000 + fsec
	low := strings.ToLower(strings.TrimSpace(field))
	typeName := "time without time zone"
	if withZone {
		typeName = "time with time zone"
	}
	switch low {
	case "microsecond", "microseconds":
		return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: secMicros}}, nil
	case "millisecond", "milliseconds":
		return scaledMicrosValue(arena, secMicros, 1_000, 3), nil
	case "second", "seconds":
		return scaledMicrosValue(arena, secMicros, 1_000_000, 6), nil
	case "minute", "minutes":
		return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: (secs / 60) % 60}}, nil
	case "hour", "hours":
		return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: secs / 3600}}, nil
	case "epoch":
		total := us
		if withZone {
			total -= int64(zone) * 1_000_000
		}
		return scaledMicrosValue(arena, total, 1_000_000, 6), nil
	case "timezone":
		if withZone {
			return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: int64(zone)}}, nil
		}
		return ScalarValue{}, &extractUnitError{code: "0A000", msg: fmt.Sprintf("unit %q not supported for type %s", low, typeName)}
	case "timezone_hour":
		if withZone {
			return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: int64(zone / 3600)}}, nil
		}
		return ScalarValue{}, &extractUnitError{code: "0A000", msg: fmt.Sprintf("unit %q not supported for type %s", low, typeName)}
	case "timezone_minute":
		if withZone {
			return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: int64((zone / 60) % 60)}}, nil
		}
		return ScalarValue{}, &extractUnitError{code: "0A000", msg: fmt.Sprintf("unit %q not supported for type %s", low, typeName)}
	case "day", "days", "month", "months", "quarter", "quarters", "year", "years",
		"decade", "decades", "century", "centuries", "millennium", "millennia", "millenniums",
		"isoyear", "isoyears", "dow", "isodow", "doy", "week", "weeks", "julian":
		return ScalarValue{}, &extractUnitError{code: "0A000", msg: fmt.Sprintf("unit %q not supported for type %s", low, typeName)}
	default:
		return ScalarValue{}, &extractUnitError{code: "22023", msg: fmt.Sprintf("unit %q not recognized for type %s", low, typeName)}
	}
}

func scaledMicrosValue(arena *[]byte, val, scale int64, digits int) ScalarValue {
	if val%scale == 0 {
		return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: val / scale}}
	}
	neg := val < 0
	if neg {
		val = -val
	}
	whole, frac := val/scale, val%scale
	start := len(*arena)
	if neg {
		*arena = append(*arena, '-')
	}
	*arena = strconv.AppendInt(*arena, whole, 10)
	*arena = append(*arena, '.')
	var fbuf [6]byte
	for i := digits - 1; i >= 0; i-- {
		fbuf[i] = byte('0' + frac%10)
		frac /= 10
	}
	end := digits
	for end > 0 && fbuf[end-1] == '0' {
		end--
	}
	*arena = append(*arena, fbuf[:end]...)
	return ScalarValue{Value: Scalar{Kind: KindNumber, Num: (*arena)[start:len(*arena):len(*arena)]}}
}

// canonicalTimestampLayout uses fixed-width 6-digit UTC microseconds so
// string-ordered comparisons, range scans, and ORDER BY agree with temporal
// ordering (unlike RFC3339Nano, where "...00Z" sorts after "...00.5Z").
func appendCanonicalTimestampUTC(dst []byte, tm time.Time) []byte {
	return sqlast.AppendCanonicalTimestamptzUTC(dst, tm)
}

func evalTimestampIntervalArith(arena *[]byte, tsStr, intervalStr string, subtract bool) (Scalar, bool) {
	years, months, days, dur, ok := parsePGInterval(intervalStr)
	if !ok && !subtract {
		// Support commutative INTERVAL + TIMESTAMP addition and INTERVAL + infinity.
		if years2, months2, days2, dur2, iok := parsePGInterval(tsStr); iok {
			tsStr, years, months, days, dur, ok = intervalStr, years2, months2, days2, dur2, true
		}
	}
	if !ok {
		return Scalar{}, false
	}
	start := len(*arena)
	out, ok := sqldatetime.AppendTimestampIntervalArith(*arena, tsStr, years, months, days, dur, subtract)
	if !ok {
		return Scalar{}, false
	}
	*arena = out
	return Scalar{Kind: KindString, SVal: byteview.String((*arena)[start:len(*arena):len(*arena)])}, true
}

// intervalRangeError reports component-wise interval overflow (SQLSTATE 22008).
type intervalRangeError struct{}

func (*intervalRangeError) Error() string    { return "interval out of range" }
func (*intervalRangeError) SQLState() string { return "22008" }
func (*intervalRangeError) Unwrap() error    { return ErrScalarNumericRange }

func appendPGIntervalValue(arena *[]byte, iv pginput.Interval) Scalar {
	start := len(*arena)
	*arena = pginput.AppendInterval(*arena, iv)
	return Scalar{Kind: KindString, SVal: byteview.String((*arena)[start:len(*arena):len(*arena)])}
}

func evalIntervalBinary(arena *[]byte, leftStr, rightStr string, subtract bool) (Scalar, bool, error) {
	a, err := pginput.ParseInterval(leftStr)
	if err != nil {
		return Scalar{}, false, nil
	}
	b, err := pginput.ParseInterval(rightStr)
	if err != nil {
		return Scalar{}, false, nil
	}
	var months, days int64
	var micros int64
	var ok bool
	if subtract {
		months = int64(a.Months) - int64(b.Months)
		days = int64(a.Days) - int64(b.Days)
		micros, ok = checkedSubInt64(a.Micros, b.Micros)
	} else {
		months = int64(a.Months) + int64(b.Months)
		days = int64(a.Days) + int64(b.Days)
		micros, ok = checkedAddInt64(a.Micros, b.Micros)
	}
	if !ok || months > math.MaxInt32 || months < math.MinInt32 || days > math.MaxInt32 || days < math.MinInt32 {
		return Scalar{}, true, &intervalRangeError{}
	}
	return appendPGIntervalValue(arena, pginput.Interval{
		Months: int32(months),
		Days:   int32(days),
		Micros: micros,
	}), true, nil
}

func evalIntervalUnary(arena *[]byte, s string, negate bool) (Scalar, bool, error) {
	a, err := pginput.ParseInterval(s)
	if err != nil {
		return Scalar{}, false, nil
	}
	if negate {
		if a.Months == math.MinInt32 || a.Days == math.MinInt32 || a.Micros == math.MinInt64 {
			return Scalar{}, true, &intervalRangeError{}
		}
		a.Months = -a.Months
		a.Days = -a.Days
		a.Micros = -a.Micros
	}
	return appendPGIntervalValue(arena, a), true, nil
}

// parsePGInterval reads interval text with PostgreSQL's interval input
// function. Months and days stay apart from the clock part; years fold into
// months, as PostgreSQL stores them.
func parsePGInterval(s string) (years, months, days int, dur time.Duration, ok bool) {
	iv, err := pginput.ParseInterval(s)
	if err != nil || iv.Micros > math.MaxInt64/1000 || iv.Micros < math.MinInt64/1000 {
		return 0, 0, 0, 0, false
	}
	return 0, int(iv.Months), int(iv.Days), time.Duration(iv.Micros) * time.Microsecond, true
}

// timestampFromEpochSeconds converts seconds since 1970-01-01 00:00:00 UTC to
// a UTC timestamp the way PostgreSQL's to_timestamp(double precision) does:
// the value is shifted to the 2000-01-01 epoch and then rounded to the nearest
// microsecond, ties to even. The shift comes first because it decides how the
// floating-point product rounds.
func timestampFromEpochSeconds(secs float64) (time.Time, error) {
	t, err := sqldatetime.TimestampFromEpochSeconds(secs)
	if err != nil {
		if errors.Is(err, sqldatetime.ErrNumericRange) {
			return time.Time{}, fmt.Errorf("%w: timestamp out of range", ErrScalarNumericRange)
		}
		return time.Time{}, err
	}
	return t, nil
}

func parseFlexibleTimestamp(s string) (time.Time, error) {
	return sqldatetime.ParseFlexibleTimestamp(s)
}

// sqlValueFuncNow returns the transaction start for CURRENT_TIME,
// CURRENT_TIMESTAMP, LOCALTIME and LOCALTIMESTAMP, rounded to the optional
// precision the way PostgreSQL's AdjustTimestampForTypmod rounds: half away
// from zero, with precisions above 6 reduced to microseconds.
func (r *State) sqlValueFuncNow(name string, argIdx []int32) (time.Time, error) {
	now := microsTime(r.Clock.Transaction)
	switch len(argIdx) {
	case 0:
		return now.Truncate(time.Microsecond), nil
	case 1:
	default:
		return time.Time{}, fmt.Errorf("%w: %s takes at most one precision", ErrScalarType, name)
	}
	p, err := requireNumberArg(name, r.Values[argIdx[0]])
	if err != nil {
		return time.Time{}, err
	}
	if p < 0 || p != math.Trunc(p) {
		return time.Time{}, fmt.Errorf("%w: %s precision must be a non-negative integer", ErrScalarType, name)
	}
	if p >= 6 {
		return now.Truncate(time.Microsecond), nil
	}
	unit := time.Second
	for i := 0; i < int(p); i++ {
		unit /= 10
	}
	return now.Truncate(time.Microsecond).Round(unit), nil
}

// appendPGTimeOfDay appends t's UTC time of day in PostgreSQL's TIME output
// format: HH:MM:SS, then the fractional seconds with trailing zeros removed,
// then "+00" for TIME WITH TIME ZONE in the UTC session zone.
func appendPGTimeOfDay(dst []byte, t time.Time, withTZ bool) []byte {
	return sqldatetime.AppendPGTimeOfDay(dst, t, withTZ)
}
