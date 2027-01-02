package ext

import (
	"bytes"
	"strconv"
	"sync/atomic"
)

// ParsedDateTime holds calendar, wall-clock, and timezone components parsed
// from an ISO-8601 date or timestamp string with 0 B/op, 0 allocs/op.
type ParsedDateTime struct {
	Year      int
	Month     int // 1..12
	Day       int // 1..31
	Hour      int // 0..23
	Minute    int // 0..59
	Second    int // 0..59
	Microsec  int // 0..999999
	Weekday   int // 0=Sunday .. 6=Saturday
	Days      int32
	HasTZ     bool
	TZOffsetS int // signed offset seconds from UTC when HasTZ
	TZIsUTC   bool
}

var (
	monthsTitlePadded = [13]string{
		"",
		"January  ", "February ", "March    ", "April    ",
		"May      ", "June     ", "July     ", "August   ",
		"September", "October  ", "November ", "December ",
	}
	monthsTitle = [13]string{
		"",
		"January", "February", "March", "April",
		"May", "June", "July", "August",
		"September", "October", "November", "December",
	}
	monthsUpperPadded = [13]string{
		"",
		"JANUARY  ", "FEBRUARY ", "MARCH    ", "APRIL    ",
		"MAY      ", "JUNE     ", "JULY     ", "AUGUST   ",
		"SEPTEMBER", "OCTOBER  ", "NOVEMBER ", "DECEMBER ",
	}
	monthsUpper = [13]string{
		"",
		"JANUARY", "FEBRUARY", "MARCH", "APRIL",
		"MAY", "JUNE", "JULY", "AUGUST",
		"SEPTEMBER", "OCTOBER", "NOVEMBER", "DECEMBER",
	}
	monthsLowerPadded = [13]string{
		"",
		"january  ", "february ", "march    ", "april    ",
		"may      ", "june     ", "july     ", "august   ",
		"september", "october  ", "november ", "december ",
	}
	monthsLower = [13]string{
		"",
		"january", "february", "march", "april",
		"may", "june", "july", "august",
		"september", "october", "november", "december",
	}
	monTitle = [13]string{"", "Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}
	monUpper = [13]string{"", "JAN", "FEB", "MAR", "APR", "MAY", "JUN", "JUL", "AUG", "SEP", "OCT", "NOV", "DEC"}
	monLower = [13]string{"", "jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}

	romanMonthUpper       = [13]string{"", "I", "II", "III", "IV", "V", "VI", "VII", "VIII", "IX", "X", "XI", "XII"}
	romanMonthUpperPadded = [13]string{"", "I   ", "II  ", "III ", "IV  ", "V   ", "VI  ", "VII ", "VIII", "IX  ", "X   ", "XI  ", "XII "}
	romanMonthLower       = [13]string{"", "i", "ii", "iii", "iv", "v", "vi", "vii", "viii", "ix", "x", "xi", "xii"}
	romanMonthLowerPadded = [13]string{"", "i   ", "ii  ", "iii ", "iv  ", "v   ", "vi  ", "vii ", "viii", "ix  ", "x   ", "xi  ", "xii "}

	daysTitlePadded = [7]string{
		"Sunday   ", "Monday   ", "Tuesday  ", "Wednesday", "Thursday ", "Friday   ", "Saturday ",
	}
	daysTitle = [7]string{
		"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday",
	}
	daysUpperPadded = [7]string{
		"SUNDAY   ", "MONDAY   ", "TUESDAY  ", "WEDNESDAY", "THURSDAY ", "FRIDAY   ", "SATURDAY ",
	}
	daysUpper = [7]string{
		"SUNDAY", "MONDAY", "TUESDAY", "WEDNESDAY", "THURSDAY", "FRIDAY", "SATURDAY",
	}
	daysLowerPadded = [7]string{
		"sunday   ", "monday   ", "tuesday  ", "wednesday", "thursday ", "friday   ", "saturday ",
	}
	daysLower = [7]string{
		"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday",
	}
	dyTitle = [7]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
	dyUpper = [7]string{"SUN", "MON", "TUE", "WED", "THU", "FRI", "SAT"}
	dyLower = [7]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}
)

// ParseDateTime parses an ISO-8601 date or timestamp
// (`YYYY-MM-DD`, `YYYY-MM-DD[T ]HH:MM:SS[.frac][Z|±HH[:MM]]`) with 0 B/op, 0 allocs/op.
func ParseDateTime(b []byte) (ParsedDateTime, error) {
	b = trimASCIISpace(b)
	if len(b) < 10 || b[4] != '-' || b[7] != '-' {
		return ParsedDateTime{}, errInvalidText("invalid input syntax for type timestamp/date")
	}
	y, okY := parse4Digits(b[0:4])
	m, okM := parse2Digits(b[5:7])
	d, okD := parse2Digits(b[8:10])
	if !okY || !okM || !okD || m < 1 || m > 12 || d < 1 || d > daysInMonth(y, m) {
		return ParsedDateTime{}, errInvalidText("date/timestamp value out of range")
	}
	days := civilToDays(y, m, d)
	// 1970-01-01 was Thursday (4).
	wd := int((int64(days) + 4) % 7)
	if wd < 0 {
		wd += 7
	}
	dt := ParsedDateTime{
		Year:    y,
		Month:   m,
		Day:     d,
		Weekday: wd,
		Days:    days,
	}
	if len(b) == 10 {
		return dt, nil
	}
	if b[10] != 'T' && b[10] != 't' && b[10] != ' ' {
		return ParsedDateTime{}, errInvalidText("invalid date/time separator in timestamp")
	}
	pos := 11
	if len(b) < pos+8 || b[pos+2] != ':' || b[pos+5] != ':' {
		return ParsedDateTime{}, errInvalidText("invalid time component in timestamp")
	}
	hr, okH := parse2Digits(b[pos : pos+2])
	mi, okMi := parse2Digits(b[pos+3 : pos+5])
	sec, okS := parse2Digits(b[pos+6 : pos+8])
	if !okH || !okMi || !okS || hr > 23 || mi > 59 || sec > 59 {
		return ParsedDateTime{}, errInvalidText("time value out of range in timestamp")
	}
	dt.Hour, dt.Minute, dt.Second = hr, mi, sec
	pos += 8

	if pos < len(b) && b[pos] == '.' {
		pos++
		fracStart := pos
		us := 0
		digits := 0
		for pos < len(b) && uint8(b[pos]-'0') <= 9 {
			if digits < 6 {
				us = us*10 + int(b[pos]-'0')
			}
			digits++
			pos++
		}
		if pos == fracStart {
			return ParsedDateTime{}, errInvalidText("expected fractional digits after '.' in timestamp")
		}
		for digits < 6 {
			us *= 10
			digits++
		}
		dt.Microsec = us
	}

	if pos < len(b) {
		switch b[pos] {
		case 'Z', 'z':
			pos++
			dt.HasTZ = true
			dt.TZIsUTC = true
		case '+', '-':
			sign := 1
			if b[pos] == '-' {
				sign = -1
			}
			pos++
			if pos+2 > len(b) {
				return ParsedDateTime{}, errInvalidText("invalid timezone offset in timestamp")
			}
			tzH, ok1 := parse2Digits(b[pos : pos+2])
			if !ok1 || tzH > 23 {
				return ParsedDateTime{}, errInvalidText("timezone hour out of range")
			}
			pos += 2
			tzM := 0
			if pos < len(b) {
				if b[pos] == ':' {
					pos++
				}
				if pos+2 > len(b) {
					return ParsedDateTime{}, errInvalidText("invalid timezone minute in timestamp")
				}
				var ok2 bool
				tzM, ok2 = parse2Digits(b[pos : pos+2])
				if !ok2 || tzM > 59 {
					return ParsedDateTime{}, errInvalidText("timezone minute out of range")
				}
				pos += 2
			}
			dt.HasTZ = true
			dt.TZOffsetS = sign * (tzH*3600 + tzM*60)
			dt.TZIsUTC = dt.TZOffsetS == 0
		default:
			return ParsedDateTime{}, errInvalidText("unexpected trailing characters in timestamp")
		}
	}
	if pos != len(b) {
		return ParsedDateTime{}, errInvalidText("unexpected trailing characters in timestamp")
	}
	return dt, nil
}

func (dt ParsedDateTime) daysSinceEpoch() int32 {
	if dt.Days != 0 || (dt.Year == 1970 && dt.Month == 1 && dt.Day == 1) {
		return dt.Days
	}
	return civilToDays(dt.Year, dt.Month, dt.Day)
}

func (dt ParsedDateTime) isoWeekday() int {
	if dt.Weekday == 0 {
		return 7
	}
	return dt.Weekday
}

func (dt ParsedDateTime) dayOfYear() int {
	return int(dt.daysSinceEpoch()-civilToDays(dt.Year, 1, 1)) + 1
}

func (dt ParsedDateTime) isoWeekInfo() (isoYear, isoWeek, isoDOY int) {
	days := dt.daysSinceEpoch()
	isoWD := dt.isoWeekday()
	thu := days + int32(4-isoWD)
	isoYear, _, _ = daysToCivil(thu)
	jan1 := civilToDays(isoYear, 1, 1)
	isoWeek = int((thu-jan1)/7) + 1
	jan4 := civilToDays(isoYear, 1, 4)
	jan4WD := int((int64(jan4) + 4) % 7)
	if jan4WD < 0 {
		jan4WD += 7
	}
	if jan4WD == 0 {
		jan4WD = 7
	}
	firstMon := jan4 - int32(jan4WD-1)
	isoDOY = int(days-firstMon) + 1
	return isoYear, isoWeek, isoDOY
}

// --- Pre-compiled zero-alloc ToCharPlan -------------------------------------

type toCharOpKind uint8

const (
	tcLit toCharOpKind = iota
	tcYYYY
	tcYCommaYYY
	tcYYY
	tcYY
	tcY
	tcIYYY
	tcIYY
	tcIY
	tcI
	tcCC
	tcMM
	tcDD
	tcDDD
	tcD
	tcID
	tcIDDD
	tcIW
	tcWW
	tcW
	tcQ
	tcJ
	tcMonthUpper
	tcMonthTitle
	tcMonthLower
	tcMonUpper
	tcMonTitle
	tcMonLower
	tcDayUpper
	tcDayTitle
	tcDayLower
	tcDyUpper
	tcDyTitle
	tcDyLower
	tcRMUpper
	tcRMLower
	tcHH24
	tcHH12
	tcMI
	tcSS
	tcSSSS
	tcMS
	tcUS
	tcFF
	tcAMPMUpper
	tcAMPMLower
	tcAMPMDotUpper
	tcAMPMDotLower
	tcEraUpper
	tcEraLower
	tcEraDotUpper
	tcEraDotLower
	tcTZUpper
	tcTZLower
	tcOF
	tcTZH
	tcTZM
)

const (
	tcFlagFM      uint8 = 1 << 0
	tcFlagTH      uint8 = 1 << 1
	tcFlagTHUpper uint8 = 1 << 2
)

type toCharOp struct {
	kind  toCharOpKind
	flags uint8
	off   uint16
	n     uint16
}

// ToCharPlan is a pre-compiled PostgreSQL to_char datetime template that avoids
// re-parsing the format string on every row. Small templates stay entirely in
// inline fixed arrays (zero heap allocations).
type ToCharPlan struct {
	ops    [64]toCharOp
	nOps   int
	lit    [256]byte
	nLit   int
	opsExt []toCharOp
	litExt []byte
}

func (p *ToCharPlan) addOp(op toCharOp) {
	if p.opsExt != nil {
		p.opsExt = append(p.opsExt, op)
		return
	}
	if p.nOps < len(p.ops) {
		p.ops[p.nOps] = op
		p.nOps++
		return
	}
	p.opsExt = make([]toCharOp, p.nOps+1, p.nOps*2)
	copy(p.opsExt, p.ops[:p.nOps])
	p.opsExt[p.nOps] = op
	p.nOps++
}

func (p *ToCharPlan) addLitByte(b byte) {
	if p.litExt != nil {
		if len(p.opsExt) > 0 && p.opsExt[len(p.opsExt)-1].kind == tcLit {
			p.opsExt[len(p.opsExt)-1].n++
			p.litExt = append(p.litExt, b)
			return
		}
		if p.opsExt == nil && p.nOps > 0 && p.ops[p.nOps-1].kind == tcLit {
			p.ops[p.nOps-1].n++
			p.litExt = append(p.litExt, b)
			return
		}
		off := uint16(len(p.litExt))
		p.litExt = append(p.litExt, b)
		p.addOp(toCharOp{kind: tcLit, off: off, n: 1})
		return
	}
	if p.nLit < len(p.lit) {
		// Coalesce contiguous literals into a single tcLit op.
		if p.opsExt != nil {
			if len(p.opsExt) > 0 && p.opsExt[len(p.opsExt)-1].kind == tcLit &&
				int(p.opsExt[len(p.opsExt)-1].off+p.opsExt[len(p.opsExt)-1].n) == p.nLit {
				p.lit[p.nLit] = b
				p.nLit++
				p.opsExt[len(p.opsExt)-1].n++
				return
			}
		} else if p.nOps > 0 && p.ops[p.nOps-1].kind == tcLit &&
			int(p.ops[p.nOps-1].off+p.ops[p.nOps-1].n) == p.nLit {
			p.lit[p.nLit] = b
			p.nLit++
			p.ops[p.nOps-1].n++
			return
		}
		off := uint16(p.nLit)
		p.lit[p.nLit] = b
		p.nLit++
		p.addOp(toCharOp{kind: tcLit, off: off, n: 1})
		return
	}
	p.litExt = make([]byte, p.nLit+1, p.nLit*2)
	copy(p.litExt, p.lit[:p.nLit])
	p.litExt[p.nLit] = b
	off := uint16(p.nLit)
	p.nLit++
	p.addOp(toCharOp{kind: tcLit, off: off, n: 1})
}

func (p *ToCharPlan) opsSlice() []toCharOp {
	if p.opsExt != nil {
		return p.opsExt
	}
	return p.ops[:p.nOps]
}

func (p *ToCharPlan) litSlice() []byte {
	if p.litExt != nil {
		return p.litExt
	}
	return p.lit[:p.nLit]
}

func isNumericDateToken(k toCharOpKind) bool {
	switch k {
	case tcYYYY, tcYCommaYYY, tcYYY, tcYY, tcY, tcIYYY, tcIYY, tcIY, tcI, tcCC,
		tcMM, tcDD, tcDDD, tcD, tcID, tcIDDD, tcIW, tcWW, tcW, tcQ, tcJ,
		tcHH24, tcHH12, tcMI, tcSS, tcSSSS:
		return true
	default:
		return false
	}
}

// CompileToCharPlan compiles a PostgreSQL to_char datetime format template.
// Templates up to 64 ops and 256 literal bytes stay on the stack with 0 allocs.
func CompileToCharPlan(format []byte) ToCharPlan {
	var p ToCharPlan
	n := len(format)
	for i := 0; i < n; {
		if format[i] == '"' {
			i++
			for i < n {
				if format[i] == '\\' && i+1 < n {
					i++
					p.addLitByte(format[i])
					i++
					continue
				}
				if format[i] == '"' {
					i++
					break
				}
				p.addLitByte(format[i])
				i++
			}
			continue
		}

		var flags uint8
		if hasPrefixFoldASCII(format[i:], "FX") {
			i += 2
			continue
		}
		if hasPrefixFoldASCII(format[i:], "FM") {
			flags |= tcFlagFM
			i += 2
			if i >= n {
				break
			}
		}

		rem := format[i:]
		var op toCharOp
		step := 0
		switch {
		case hasPrefixFoldASCII(rem, "Y,YYY"):
			op, step = toCharOp{kind: tcYCommaYYY}, 5
		case hasPrefixFoldASCII(rem, "SSSSS"):
			op, step = toCharOp{kind: tcSSSS}, 5
		case hasPrefixBytes(rem, "MONTH"):
			op, step = toCharOp{kind: tcMonthUpper}, 5
		case hasPrefixBytes(rem, "Month"):
			op, step = toCharOp{kind: tcMonthTitle}, 5
		case hasPrefixBytes(rem, "month"):
			op, step = toCharOp{kind: tcMonthLower}, 5
		case hasPrefixFoldASCII(rem, "YYYY"):
			op, step = toCharOp{kind: tcYYYY}, 4
		case hasPrefixFoldASCII(rem, "IYYY"):
			op, step = toCharOp{kind: tcIYYY}, 4
		case hasPrefixFoldASCII(rem, "IDDD"):
			op, step = toCharOp{kind: tcIDDD}, 4
		case hasPrefixFoldASCII(rem, "HH24"):
			op, step = toCharOp{kind: tcHH24}, 4
		case hasPrefixFoldASCII(rem, "HH12"):
			op, step = toCharOp{kind: tcHH12}, 4
		case hasPrefixFoldASCII(rem, "SSSS"):
			op, step = toCharOp{kind: tcSSSS}, 4
		case hasPrefixBytes(rem, "A.M."), hasPrefixBytes(rem, "P.M."):
			op, step = toCharOp{kind: tcAMPMDotUpper}, 4
		case hasPrefixBytes(rem, "a.m."), hasPrefixBytes(rem, "p.m."):
			op, step = toCharOp{kind: tcAMPMDotLower}, 4
		case hasPrefixBytes(rem, "B.C."), hasPrefixBytes(rem, "A.D."):
			op, step = toCharOp{kind: tcEraDotUpper}, 4
		case hasPrefixBytes(rem, "b.c."), hasPrefixBytes(rem, "a.d."):
			op, step = toCharOp{kind: tcEraDotLower}, 4
		case hasPrefixFoldASCII(rem, "IYY"):
			op, step = toCharOp{kind: tcIYY}, 3
		case hasPrefixFoldASCII(rem, "YYY"):
			op, step = toCharOp{kind: tcYYY}, 3
		case hasPrefixFoldASCII(rem, "DDD"):
			op, step = toCharOp{kind: tcDDD}, 3
		case hasPrefixFoldASCII(rem, "TZH"):
			op, step = toCharOp{kind: tcTZH}, 3
		case hasPrefixFoldASCII(rem, "TZM"):
			op, step = toCharOp{kind: tcTZM}, 3
		case hasPrefixBytes(rem, "MON"):
			op, step = toCharOp{kind: tcMonUpper}, 3
		case hasPrefixBytes(rem, "Mon"):
			op, step = toCharOp{kind: tcMonTitle}, 3
		case hasPrefixBytes(rem, "mon"):
			op, step = toCharOp{kind: tcMonLower}, 3
		case hasPrefixBytes(rem, "DAY"):
			op, step = toCharOp{kind: tcDayUpper}, 3
		case hasPrefixBytes(rem, "Day"):
			op, step = toCharOp{kind: tcDayTitle}, 3
		case hasPrefixBytes(rem, "day"):
			op, step = toCharOp{kind: tcDayLower}, 3
		case len(rem) >= 3 && (rem[0] == 'F' || rem[0] == 'f') && (rem[1] == 'F' || rem[1] == 'f') && rem[2] >= '1' && rem[2] <= '6':
			op, step = toCharOp{kind: tcFF, n: uint16(rem[2] - '0')}, 3
		case hasPrefixFoldASCII(rem, "YY"):
			op, step = toCharOp{kind: tcYY}, 2
		case hasPrefixFoldASCII(rem, "IY"):
			op, step = toCharOp{kind: tcIY}, 2
		case hasPrefixFoldASCII(rem, "CC"):
			op, step = toCharOp{kind: tcCC}, 2
		case hasPrefixFoldASCII(rem, "MM"):
			op, step = toCharOp{kind: tcMM}, 2
		case hasPrefixFoldASCII(rem, "DD"):
			op, step = toCharOp{kind: tcDD}, 2
		case hasPrefixFoldASCII(rem, "ID"):
			op, step = toCharOp{kind: tcID}, 2
		case hasPrefixFoldASCII(rem, "IW"):
			op, step = toCharOp{kind: tcIW}, 2
		case hasPrefixFoldASCII(rem, "WW"):
			op, step = toCharOp{kind: tcWW}, 2
		case hasPrefixFoldASCII(rem, "HH"):
			op, step = toCharOp{kind: tcHH12}, 2
		case hasPrefixFoldASCII(rem, "MI"):
			op, step = toCharOp{kind: tcMI}, 2
		case hasPrefixFoldASCII(rem, "SS"):
			op, step = toCharOp{kind: tcSS}, 2
		case hasPrefixFoldASCII(rem, "MS"):
			op, step = toCharOp{kind: tcMS}, 2
		case hasPrefixFoldASCII(rem, "US"):
			op, step = toCharOp{kind: tcUS}, 2
		case hasPrefixBytes(rem, "RM"):
			op, step = toCharOp{kind: tcRMUpper}, 2
		case hasPrefixBytes(rem, "rm"):
			op, step = toCharOp{kind: tcRMLower}, 2
		case hasPrefixBytes(rem, "DY"):
			op, step = toCharOp{kind: tcDyUpper}, 2
		case hasPrefixBytes(rem, "Dy"):
			op, step = toCharOp{kind: tcDyTitle}, 2
		case hasPrefixBytes(rem, "dy"):
			op, step = toCharOp{kind: tcDyLower}, 2
		case hasPrefixBytes(rem, "AM"), hasPrefixBytes(rem, "PM"):
			op, step = toCharOp{kind: tcAMPMUpper}, 2
		case hasPrefixBytes(rem, "am"), hasPrefixBytes(rem, "pm"):
			op, step = toCharOp{kind: tcAMPMLower}, 2
		case hasPrefixBytes(rem, "BC"), hasPrefixBytes(rem, "AD"):
			op, step = toCharOp{kind: tcEraUpper}, 2
		case hasPrefixBytes(rem, "bc"), hasPrefixBytes(rem, "ad"):
			op, step = toCharOp{kind: tcEraLower}, 2
		case hasPrefixBytes(rem, "TZ"):
			op, step = toCharOp{kind: tcTZUpper}, 2
		case hasPrefixBytes(rem, "tz"):
			op, step = toCharOp{kind: tcTZLower}, 2
		case hasPrefixFoldASCII(rem, "OF"):
			op, step = toCharOp{kind: tcOF}, 2
		case rem[0] == 'Y' || rem[0] == 'y':
			op, step = toCharOp{kind: tcY}, 1
		case rem[0] == 'I' || rem[0] == 'i':
			op, step = toCharOp{kind: tcI}, 1
		case rem[0] == 'D' || rem[0] == 'd':
			op, step = toCharOp{kind: tcD}, 1
		case rem[0] == 'W' || rem[0] == 'w':
			op, step = toCharOp{kind: tcW}, 1
		case rem[0] == 'Q' || rem[0] == 'q':
			op, step = toCharOp{kind: tcQ}, 1
		case rem[0] == 'J' || rem[0] == 'j':
			op, step = toCharOp{kind: tcJ}, 1
		default:
			p.addLitByte(format[i])
			i++
			continue
		}
		i += step
		if isNumericDateToken(op.kind) && i+1 < n {
			if format[i] == 'T' && format[i+1] == 'H' {
				flags |= tcFlagTH | tcFlagTHUpper
				i += 2
			} else if format[i] == 't' && format[i+1] == 'h' {
				flags |= tcFlagTH
				i += 2
			}
		}
		op.flags = flags
		p.addOp(op)
	}
	return p
}

// Append formats dt according to the pre-compiled plan directly into dst with
// 0 B/op, 0 allocs/op.
func (p *ToCharPlan) Append(dst []byte, dt ParsedDateTime) []byte {
	ops := p.opsSlice()
	lit := p.litSlice()
	var isoValid bool
	var isoYear, isoWeek, isoDOY int
	ensureISO := func() {
		if !isoValid {
			isoYear, isoWeek, isoDOY = dt.isoWeekInfo()
			isoValid = true
		}
	}
	for _, op := range ops {
		fm := op.flags&tcFlagFM != 0
		valForTH := -1
		switch op.kind {
		case tcLit:
			dst = append(dst, lit[op.off:op.off+op.n]...)
		case tcYYYY:
			dst = appendFourDigits(dst, dt.Year)
			valForTH = dt.Year
		case tcYCommaYYY:
			y := dt.Year
			if y < 0 {
				y = -y
			}
			dst = append(dst, byte('0'+(y/1000)%10), ',', byte('0'+(y/100)%10), byte('0'+(y/10)%10), byte('0'+y%10))
			valForTH = y
		case tcYYY:
			dst = appendThreeDigits(dst, dt.Year%1000)
			valForTH = dt.Year % 1000
		case tcYY:
			dst = appendTwoDigits(dst, dt.Year%100, fm)
			valForTH = dt.Year % 100
		case tcY:
			dst = append(dst, byte('0'+dt.Year%10))
			valForTH = dt.Year % 10
		case tcIYYY:
			ensureISO()
			dst = appendFourDigits(dst, isoYear)
			valForTH = isoYear
		case tcIYY:
			ensureISO()
			dst = appendThreeDigits(dst, isoYear%1000)
			valForTH = isoYear % 1000
		case tcIY:
			ensureISO()
			dst = appendTwoDigits(dst, isoYear%100, fm)
			valForTH = isoYear % 100
		case tcI:
			ensureISO()
			dst = append(dst, byte('0'+isoYear%10))
			valForTH = isoYear % 10
		case tcCC:
			cc := (dt.Year-1)/100 + 1
			if dt.Year <= 0 {
				cc = 1 - dt.Year/100
			}
			dst = appendTwoDigits(dst, cc, fm)
			valForTH = cc
		case tcMM:
			dst = appendTwoDigits(dst, dt.Month, fm)
			valForTH = dt.Month
		case tcDD:
			dst = appendTwoDigits(dst, dt.Day, fm)
			valForTH = dt.Day
		case tcDDD:
			doy := dt.dayOfYear()
			if fm {
				dst = strconv.AppendInt(dst, int64(doy), 10)
			} else {
				dst = appendThreeDigits(dst, doy)
			}
			valForTH = doy
		case tcD:
			d := dt.Weekday + 1
			dst = append(dst, byte('0'+d))
			valForTH = d
		case tcID:
			id := dt.isoWeekday()
			dst = append(dst, byte('0'+id))
			valForTH = id
		case tcIDDD:
			ensureISO()
			if fm {
				dst = strconv.AppendInt(dst, int64(isoDOY), 10)
			} else {
				dst = appendThreeDigits(dst, isoDOY)
			}
			valForTH = isoDOY
		case tcIW:
			ensureISO()
			dst = appendTwoDigits(dst, isoWeek, fm)
			valForTH = isoWeek
		case tcWW:
			ww := (dt.dayOfYear()-1)/7 + 1
			dst = appendTwoDigits(dst, ww, fm)
			valForTH = ww
		case tcW:
			w := (dt.Day-1)/7 + 1
			dst = append(dst, byte('0'+w))
			valForTH = w
		case tcQ:
			q := (dt.Month-1)/3 + 1
			dst = append(dst, byte('0'+q))
			valForTH = q
		case tcJ:
			j := int64(dt.daysSinceEpoch()) + 2440588
			dst = strconv.AppendInt(dst, j, 10)
			valForTH = int(j % 100)
		case tcMonthUpper:
			if fm {
				dst = append(dst, monthsUpper[dt.Month]...)
			} else {
				dst = append(dst, monthsUpperPadded[dt.Month]...)
			}
		case tcMonthTitle:
			if fm {
				dst = append(dst, monthsTitle[dt.Month]...)
			} else {
				dst = append(dst, monthsTitlePadded[dt.Month]...)
			}
		case tcMonthLower:
			if fm {
				dst = append(dst, monthsLower[dt.Month]...)
			} else {
				dst = append(dst, monthsLowerPadded[dt.Month]...)
			}
		case tcMonUpper:
			dst = append(dst, monUpper[dt.Month]...)
		case tcMonTitle:
			dst = append(dst, monTitle[dt.Month]...)
		case tcMonLower:
			dst = append(dst, monLower[dt.Month]...)
		case tcDayUpper:
			if fm {
				dst = append(dst, daysUpper[dt.Weekday]...)
			} else {
				dst = append(dst, daysUpperPadded[dt.Weekday]...)
			}
		case tcDayTitle:
			if fm {
				dst = append(dst, daysTitle[dt.Weekday]...)
			} else {
				dst = append(dst, daysTitlePadded[dt.Weekday]...)
			}
		case tcDayLower:
			if fm {
				dst = append(dst, daysLower[dt.Weekday]...)
			} else {
				dst = append(dst, daysLowerPadded[dt.Weekday]...)
			}
		case tcDyUpper:
			dst = append(dst, dyUpper[dt.Weekday]...)
		case tcDyTitle:
			dst = append(dst, dyTitle[dt.Weekday]...)
		case tcDyLower:
			dst = append(dst, dyLower[dt.Weekday]...)
		case tcRMUpper:
			if fm {
				dst = append(dst, romanMonthUpper[dt.Month]...)
			} else {
				dst = append(dst, romanMonthUpperPadded[dt.Month]...)
			}
		case tcRMLower:
			if fm {
				dst = append(dst, romanMonthLower[dt.Month]...)
			} else {
				dst = append(dst, romanMonthLowerPadded[dt.Month]...)
			}
		case tcHH24:
			dst = appendTwoDigits(dst, dt.Hour, fm)
			valForTH = dt.Hour
		case tcHH12:
			h := dt.Hour % 12
			if h == 0 {
				h = 12
			}
			dst = appendTwoDigits(dst, h, fm)
			valForTH = h
		case tcMI:
			dst = appendTwoDigits(dst, dt.Minute, fm)
			valForTH = dt.Minute
		case tcSS:
			dst = appendTwoDigits(dst, dt.Second, fm)
			valForTH = dt.Second
		case tcSSSS:
			ssss := dt.Hour*3600 + dt.Minute*60 + dt.Second
			dst = strconv.AppendInt(dst, int64(ssss), 10)
			valForTH = ssss
		case tcMS:
			dst = appendThreeDigits(dst, dt.Microsec/1000)
		case tcUS:
			dst = appendThreeDigits(dst, dt.Microsec/1000)
			dst = appendThreeDigits(dst, dt.Microsec%1000)
		case tcFF:
			var frac [6]byte
			us := dt.Microsec
			frac[0] = byte('0' + (us/100000)%10)
			frac[1] = byte('0' + (us/10000)%10)
			frac[2] = byte('0' + (us/1000)%10)
			frac[3] = byte('0' + (us/100)%10)
			frac[4] = byte('0' + (us/10)%10)
			frac[5] = byte('0' + us%10)
			dst = append(dst, frac[:op.n]...)
		case tcAMPMUpper:
			if dt.Hour < 12 {
				dst = append(dst, 'A', 'M')
			} else {
				dst = append(dst, 'P', 'M')
			}
		case tcAMPMLower:
			if dt.Hour < 12 {
				dst = append(dst, 'a', 'm')
			} else {
				dst = append(dst, 'p', 'm')
			}
		case tcAMPMDotUpper:
			if dt.Hour < 12 {
				dst = append(dst, 'A', '.', 'M', '.')
			} else {
				dst = append(dst, 'P', '.', 'M', '.')
			}
		case tcAMPMDotLower:
			if dt.Hour < 12 {
				dst = append(dst, 'a', '.', 'm', '.')
			} else {
				dst = append(dst, 'p', '.', 'm', '.')
			}
		case tcEraUpper:
			if dt.Year <= 0 {
				dst = append(dst, 'B', 'C')
			} else {
				dst = append(dst, 'A', 'D')
			}
		case tcEraLower:
			if dt.Year <= 0 {
				dst = append(dst, 'b', 'c')
			} else {
				dst = append(dst, 'a', 'd')
			}
		case tcEraDotUpper:
			if dt.Year <= 0 {
				dst = append(dst, 'B', '.', 'C', '.')
			} else {
				dst = append(dst, 'A', '.', 'D', '.')
			}
		case tcEraDotLower:
			if dt.Year <= 0 {
				dst = append(dst, 'b', '.', 'c', '.')
			} else {
				dst = append(dst, 'a', '.', 'd', '.')
			}
		case tcTZUpper:
			dst = appendTZToken(dst, dt, false)
		case tcTZLower:
			dst = appendTZToken(dst, dt, true)
		case tcOF:
			dst = appendOFToken(dst, dt)
		case tcTZH:
			if dt.HasTZ {
				off := dt.TZOffsetS
				sign := byte('+')
				if off < 0 {
					sign = '-'
					off = -off
				}
				h := off / 3600
				dst = append(dst, sign, byte('0'+h/10), byte('0'+h%10))
			}
		case tcTZM:
			if dt.HasTZ {
				off := dt.TZOffsetS
				if off < 0 {
					off = -off
				}
				m := (off % 3600) / 60
				dst = append(dst, byte('0'+m/10), byte('0'+m%10))
			}
		}
		if op.flags&tcFlagTH != 0 && valForTH >= 0 {
			dst = appendOrdinalInt(dst, valForTH, op.flags&tcFlagTHUpper != 0)
		}
	}
	return dst
}

func appendOrdinalInt(dst []byte, v int, upper bool) []byte {
	if v < 0 {
		v = -v
	}
	mod100 := v % 100
	if mod100 >= 11 && mod100 <= 13 {
		if upper {
			return append(dst, 'T', 'H')
		}
		return append(dst, 't', 'h')
	}
	switch v % 10 {
	case 1:
		if upper {
			return append(dst, 'S', 'T')
		}
		return append(dst, 's', 't')
	case 2:
		if upper {
			return append(dst, 'N', 'D')
		}
		return append(dst, 'n', 'd')
	case 3:
		if upper {
			return append(dst, 'R', 'D')
		}
		return append(dst, 'r', 'd')
	default:
		if upper {
			return append(dst, 'T', 'H')
		}
		return append(dst, 't', 'h')
	}
}

// Lock-free direct-mapped cache for constant to_char format plans.
const toCharPlanCacheSize = 128

type toCharPlanCacheEntry struct {
	fmt  []byte
	plan ToCharPlan
}

var toCharPlanCache [toCharPlanCacheSize]atomic.Pointer[toCharPlanCacheEntry]

func toCharPlanCacheSlot(format []byte) uint32 {
	n := len(format)
	if n == 0 {
		return 0
	}
	h := uint32(n) * 2654435761
	h ^= uint32(format[0])<<8 | uint32(format[n-1])
	h ^= uint32(format[n>>1]) << 16
	h ^= h >> 15
	return h & (toCharPlanCacheSize - 1)
}

func cachedToCharPlan(format []byte) *ToCharPlan {
	if len(format) <= 128 {
		slot := toCharPlanCacheSlot(format)
		if e := toCharPlanCache[slot].Load(); e != nil && bytes.Equal(e.fmt, format) {
			return &e.plan
		}
		e := &toCharPlanCacheEntry{
			fmt:  append([]byte(nil), format...),
			plan: CompileToCharPlan(format),
		}
		toCharPlanCache[slot].Store(e)
		return &e.plan
	}
	plan := CompileToCharPlan(format)
	return &plan
}

func hasPrefixBytes(s []byte, p string) bool {
	if len(s) < len(p) {
		return false
	}
	for i := 0; i < len(p); i++ {
		if s[i] != p[i] {
			return false
		}
	}
	return true
}

func hasPrefixFoldASCII(s []byte, upper string) bool {
	if len(s) < len(upper) {
		return false
	}
	for i := 0; i < len(upper); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if c != upper[i] {
			return false
		}
	}
	return true
}

func appendTwoDigits(dst []byte, v int, fm bool) []byte {
	if v < 0 {
		v = -v
	}
	if fm && v < 10 {
		return append(dst, byte('0'+v))
	}
	return append(dst, byte('0'+(v/10)%10), byte('0'+v%10))
}

func appendFourDigits(dst []byte, v int) []byte {
	if v < 0 {
		v = 0
	}
	return append(dst,
		byte('0'+(v/1000)%10),
		byte('0'+(v/100)%10),
		byte('0'+(v/10)%10),
		byte('0'+v%10),
	)
}

func appendThreeDigits(dst []byte, v int) []byte {
	if v < 0 {
		v = -v
	}
	return append(dst,
		byte('0'+(v/100)%10),
		byte('0'+(v/10)%10),
		byte('0'+v%10),
	)
}

func appendTZToken(dst []byte, dt ParsedDateTime, lower bool) []byte {
	if !dt.HasTZ {
		return dst
	}
	if dt.TZIsUTC {
		if lower {
			return append(dst, "utc"...)
		}
		return append(dst, "UTC"...)
	}
	return appendOFToken(dst, dt)
}

func appendOFToken(dst []byte, dt ParsedDateTime) []byte {
	if !dt.HasTZ {
		return dst
	}
	off := dt.TZOffsetS
	sign := byte('+')
	if off < 0 {
		sign = '-'
		off = -off
	}
	h := off / 3600
	m := (off % 3600) / 60
	return append(dst, sign, byte('0'+h/10), byte('0'+h%10), ':', byte('0'+m/10), byte('0'+m%10))
}

// AppendToChar formats an ISO-8601 date or timestamp input according to a
// PostgreSQL to_char template directly into dst with 0 B/op, 0 allocs/op on
// warm format templates.
func AppendToChar(dst, input, format []byte) ([]byte, error) {
	dt, err := ParseDateTime(input)
	if err != nil {
		return dst, err
	}
	return AppendToCharParsed(dst, dt, format), nil
}

// AppendToCharParsed formats an already-parsed ParsedDateTime directly into dst
// using a lock-free pre-compiled template plan cache (0 B/op, 0 allocs/op warm).
func AppendToCharParsed(dst []byte, dt ParsedDateTime, format []byte) []byte {
	return cachedToCharPlan(format).Append(dst, dt)
}

func evalToChar(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 2 || args[0].Kind != KindText || args[1].Kind != KindText {
		return dst, KindNull, false, errInvalidArg("to_char expects (date/timestamp text, format text)")
	}
	out, err := AppendToChar(dst, args[0].Bytes, args[1].Bytes)
	if err != nil {
		return dst, KindNull, false, err
	}
	return out, KindText, false, nil
}

func evalBatchToChar(rows int, inputs []BatchColumn, out *BatchOutput) error {
	if len(inputs) != 2 {
		return errInvalidArg("batch to_char expects 2 text columns")
	}
	dtCol, fmtCol := &inputs[0], &inputs[1]
	est := rows * 16
	var broadcastPlan ToCharPlan
	hasBroadcastPlan := false
	if fmtCol.Broadcast && rows > 0 && !fmtCol.IsNull(0) {
		fmtBytes := fmtCol.BytesAt(0)
		est = rows * (len(fmtBytes) + 8)
		broadcastPlan = CompileToCharPlan(fmtBytes)
		hasBroadcastPlan = true
	}
	out.ResetBytes(KindText, rows, est)
	for i := 0; i < rows; i++ {
		if dtCol.IsNull(i) || fmtCol.IsNull(i) {
			out.Nulls[i] = true
			out.Offsets[i+1] = int32(len(out.Bytes))
			continue
		}
		dt, err := ParseDateTime(dtCol.BytesAt(i))
		if err != nil {
			return err
		}
		if hasBroadcastPlan {
			out.Bytes = broadcastPlan.Append(out.Bytes, dt)
		} else {
			out.Bytes = AppendToCharParsed(out.Bytes, dt, fmtCol.BytesAt(i))
		}
		out.Offsets[i+1] = int32(len(out.Bytes))
	}
	return nil
}

func registerToChar() {
	defaultRegistry.MustRegister(&Extension{
		Name:        "pg_compat_format",
		Version:     "1.0",
		Comment:     "PostgreSQL compatible date/timestamp formatting (to_char)",
		Schema:      "public",
		Relocatable: true,
		ScalarFuncs: []ScalarFuncDef{
			{
				Name:       "to_char",
				MinArgs:    2,
				MaxArgs:    2,
				ReturnKind: KindText,
				Strict:     true,
				Volatility: VolatilityImmutable,
				Func:       ScalarFuncFunc(evalToChar),
			},
		},
		BatchFuncs: []BatchFuncDef{
			{
				Name:       "to_char",
				MinArgs:    2,
				MaxArgs:    2,
				ReturnKind: KindText,
				Func:       BatchFuncFunc(evalBatchToChar),
			},
		},
	})
}
