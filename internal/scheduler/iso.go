package scheduler

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

var errISO = errors.New("invalid isoformat string")

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func atoi(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		n = n*10 + int(s[i]-'0')
	}
	return n
}

// parseHHMMSSFF parses "HH[:MM[:SS[.f+]]]" or the basic "HH[MM[SS[.f+]]]" form like
// datetime._parse_hh_mm_ss_ff (Python 3.11+): returns hour, minute, second, microsecond.
func parseHHMMSSFF(s string) ([4]int, error) {
	var comps [4]int
	pos := 0
	hasSep := false
	for comp := 0; comp < 3; comp++ {
		if len(s)-pos < 2 || !isDigits(s[pos:pos+2]) {
			return comps, errISO
		}
		comps[comp] = atoi(s[pos : pos+2])
		pos += 2
		if comp == 0 {
			hasSep = pos < len(s) && s[pos] == ':'
		}
		if pos >= len(s) || comp >= 2 {
			break
		}
		if hasSep && s[pos] != ':' {
			return comps, errISO
		}
		if hasSep {
			pos++
		}
	}
	if pos < len(s) {
		if s[pos] != '.' && s[pos] != ',' {
			return comps, errISO
		}
		pos++
		rem := len(s) - pos
		toParse := rem
		if toParse > 6 {
			toParse = 6
		}
		if toParse == 0 || !isDigits(s[pos:pos+toParse]) {
			return comps, errISO
		}
		us := atoi(s[pos : pos+toParse])
		for i := toParse; i < 6; i++ {
			us *= 10
		}
		comps[3] = us
		if rem > toParse && !isDigits(s[pos+toParse:]) {
			return comps, errISO
		}
	}
	return comps, nil
}

// pyFromISOFormat emulates datetime.fromisoformat (Python 3.11+ grammar used by the 3.12 runtime):
// calendar dates (extended or basic), any single separator character, optional time with fraction,
// and an optional "Z"/±HH[:MM[:SS[.ffffff]]] offset. aware reports whether an offset was present.
// TODO(port): ISO week dates (2026-W49-1) and ordinal dates are not supported.
func pyFromISOFormat(s string) (t time.Time, aware bool, err error) {
	var dateStr, rest string
	switch {
	case len(s) >= 10 && s[4] == '-' && s[7] == '-':
		dateStr, rest = s[:4]+s[5:7]+s[8:10], s[10:]
		if !isDigits(dateStr) {
			return t, false, errISO
		}
	case len(s) >= 8 && isDigits(s[:8]):
		dateStr, rest = s[:8], s[8:]
	default:
		return t, false, errISO
	}
	year, month, day := atoi(dateStr[:4]), atoi(dateStr[4:6]), atoi(dateStr[6:8])
	if year < 1 || month < 1 || month > 12 {
		return t, false, errors.New("month must be in 1..12")
	}
	if day < 1 || day > daysIn(year, month) {
		return t, false, errors.New("day is out of range for month")
	}
	var comps [4]int
	loc := time.UTC
	if rest != "" {
		// separator: any single character
		_, size := firstRune(rest)
		tstr := rest[size:]
		if len(tstr) < 2 {
			return t, false, errISO
		}
		tzPos := strings.IndexAny(tstr, "Z+-")
		timeStr := tstr
		if tzPos >= 0 {
			timeStr = tstr[:tzPos]
		}
		if comps, err = parseHHMMSSFF(timeStr); err != nil {
			return t, false, err
		}
		if tzPos >= 0 {
			aware = true
			tz := tstr[tzPos:]
			if tz != "Z" {
				sign := 1
				if tz[0] == '-' {
					sign = -1
				}
				body := tz[1:]
				if tz[0] == 'Z' || len(body) == 0 || len(body) == 1 || len(body) == 3 {
					return t, false, errISO
				}
				off, err := parseHHMMSSFF(body)
				if err != nil {
					return t, false, err
				}
				if off[0] > 23 || off[1] > 59 || off[2] > 59 {
					return t, false, errors.New("offset must be a timedelta strictly between -timedelta(hours=24) and timedelta(hours=24)")
				}
				secs := sign * (off[0]*3600 + off[1]*60 + off[2])
				// TODO(port): sub-second UTC offsets are truncated (Go zones are whole seconds).
				loc = time.FixedZone("", secs)
			}
		}
	}
	if comps[0] > 23 {
		return t, false, errors.New("hour must be in 0..23")
	}
	if comps[1] > 59 {
		return t, false, errors.New("minute must be in 0..59")
	}
	if comps[2] > 59 {
		return t, false, errors.New("second must be in 0..59")
	}
	return time.Date(year, time.Month(month), day, comps[0], comps[1], comps[2], comps[3]*1000, loc), aware, nil
}

func firstRune(s string) (rune, int) { return utf8.DecodeRuneInString(s) }

func daysIn(year, month int) int {
	return time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}
