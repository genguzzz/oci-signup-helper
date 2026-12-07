package browser

// Private copy of backend/privacy.py redact_text for the network error parser.
// TODO(port): use the internal/engine privacy port once the platform half is merged.

import (
	"regexp"
	"strings"
)

var (
	telegramTokenRE = regexp.MustCompile(`\b\d{6,12}:[A-Za-z0-9_-]{20,}\b`)
	bearerRE        = regexp.MustCompile(`(?i)(Bearer\s+)[^\s"']+`)
	apiKeyHeaderRE  = regexp.MustCompile(`(?i)(x-api-key\s*[:=]\s*)[^\s"',;]+`)
	skTokenRE       = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{16,}|ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})\b`)
	emailRedactRE   = regexp.MustCompile(`\b([A-Za-z0-9._%+-]{1,2})[A-Za-z0-9._%+-]*@([A-Za-z0-9.-]+\.[A-Za-z]{2,})\b`)
	phoneRE         = regexp.MustCompile(`\+\d[\d\s\-()]{7,}\d`)
)

// LuhnValid mirrors privacy.luhn_valid.
func LuhnValid(s string) bool {
	var d []byte
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			d = append(d, s[i])
		}
	}
	if len(d) < 13 || len(d) > 19 {
		return false
	}
	total := 0
	alt := false
	for i := len(d) - 1; i >= 0; i-- {
		n := int(d[i] - '0')
		if alt {
			n *= 2
			if n > 9 {
				n -= 9
			}
		}
		total += n
		alt = !alt
	}
	return total%10 == 0
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

// cardCandidates finds matches of (?<!\d)(?:\d[ -]?){13,19}(?!\d) (RE2 has no lookarounds).
func cardCandidates(s string) [][2]int {
	var out [][2]int
	i := 0
	for i < len(s) {
		if !isDigit(s[i]) || (i > 0 && isDigit(s[i-1])) {
			i++
			continue
		}
		// Greedily consume up to 19 groups of a digit plus an optional separator.
		type grp struct{ endNoSep, endSep int }
		var groups []grp
		p := i
		for len(groups) < 19 && p < len(s) && isDigit(s[p]) {
			g := grp{endNoSep: p + 1, endSep: -1}
			p++
			if p < len(s) && (s[p] == ' ' || s[p] == '-') {
				g.endSep = p + 1
				p++
			}
			groups = append(groups, g)
		}
		matched := -1
		for k := len(groups); k >= 13 && matched < 0; k-- {
			g := groups[k-1]
			for _, end := range []int{g.endSep, g.endNoSep} {
				if end < 0 {
					continue
				}
				if end >= len(s) || !isDigit(s[end]) {
					matched = end
					break
				}
			}
		}
		if matched < 0 {
			i++
			continue
		}
		out = append(out, [2]int{i, matched})
		i = matched
	}
	return out
}

// RedactText removes tokens, card numbers, emails and phones from a log string.
func RedactText(text string, extraSecrets ...string) string {
	out := text
	for _, sec := range extraSecrets {
		if len(sec) >= 4 {
			out = strings.ReplaceAll(out, sec, "[REDACTED]")
		}
	}
	out = telegramTokenRE.ReplaceAllString(out, "[REDACTED_BOT_TOKEN]")
	out = bearerRE.ReplaceAllString(out, "${1}[REDACTED]")
	out = apiKeyHeaderRE.ReplaceAllString(out, "${1}[REDACTED]")
	out = skTokenRE.ReplaceAllString(out, "[REDACTED_KEY]")
	var b strings.Builder
	last := 0
	for _, m := range cardCandidates(out) {
		b.WriteString(out[last:m[0]])
		if LuhnValid(out[m[0]:m[1]]) {
			b.WriteString("[REDACTED_CARD]")
		} else {
			b.WriteString(out[m[0]:m[1]])
		}
		last = m[1]
	}
	b.WriteString(out[last:])
	out = b.String()
	out = emailRedactRE.ReplaceAllString(out, "${1}***@${2}")
	out = phoneRE.ReplaceAllString(out, "[REDACTED_PHONE]")
	return out
}
