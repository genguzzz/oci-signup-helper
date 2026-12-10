// Package catalog is backend/catalog.py: reference catalogs for the form (countries, home
// regions, cards, proxies) and the card-line / expiry / proxy-preset parsers.
package catalog

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"strings"

	"github.com/genguzzz/oci-signup-helper/internal/catalog/pyval"
	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
)

// Countries is COUNTRIES.
var Countries = []map[string]string{
	{"name": "United States", "label": "United States (美国)", "locale": "en-US", "timezone": "America/Denver"},
	{"name": "Canada", "label": "Canada (加拿大)", "locale": "en-CA", "timezone": "America/Toronto"},
	{"name": "United Kingdom", "label": "United Kingdom (英国)", "locale": "en-GB", "timezone": "Europe/London"},
	{"name": "Japan", "label": "Japan (日本)", "locale": "en-US", "timezone": "Asia/Tokyo"},
	{"name": "Singapore", "label": "Singapore (新加坡)", "locale": "en-US", "timezone": "Asia/Singapore"},
	{"name": "Germany", "label": "Germany (德国)", "locale": "en-US", "timezone": "Europe/Berlin"},
	{"name": "Australia", "label": "Australia (澳大利亚)", "locale": "en-AU", "timezone": "Australia/Sydney"},
	{"name": "South Korea", "label": "South Korea (韩国)", "locale": "en-US", "timezone": "Asia/Seoul"},
	{"name": "France", "label": "France (法国)", "locale": "en-US", "timezone": "Europe/Paris"},
	{"name": "Netherlands", "label": "Netherlands (荷兰)", "locale": "en-US", "timezone": "Europe/Amsterdam"},
	{"name": "Switzerland", "label": "Switzerland (瑞士)", "locale": "en-US", "timezone": "Europe/Zurich"},
	{"name": "Sweden", "label": "Sweden (瑞典)", "locale": "en-US", "timezone": "Europe/Stockholm"},
	{"name": "Brazil", "label": "Brazil (巴西)", "locale": "en-US", "timezone": "America/Sao_Paulo"},
	{"name": "India", "label": "India (印度)", "locale": "en-US", "timezone": "Asia/Kolkata"},
	{"name": "Mexico", "label": "Mexico (墨西哥)", "locale": "en-US", "timezone": "America/Mexico_City"},
	{"name": "Hong Kong", "label": "Hong Kong (中国香港)", "locale": "en-US", "timezone": "Asia/Hong_Kong"},
	{"name": "Taiwan", "label": "Taiwan (中国台湾)", "locale": "en-US", "timezone": "Asia/Taipei"},
	{"name": "China", "label": "China (中国)", "locale": "en-US", "timezone": "Asia/Shanghai"},
}

// Locales are the browser languages a task may use. The automation clicks the signup page's
// English labels, so only English variants are offered; a non-English browser language would
// switch the page language. The value drives navigator.language, Intl and Accept-Language.
var Locales = []map[string]string{
	{"id": "en-US", "label": "English (United States)"},
	{"id": "en-GB", "label": "English (United Kingdom)"},
	{"id": "en-CA", "label": "English (Canada)"},
	{"id": "en-AU", "label": "English (Australia)"},
	{"id": "en-NZ", "label": "English (New Zealand)"},
	{"id": "en-IE", "label": "English (Ireland)"},
	{"id": "en-IN", "label": "English (India)"},
	{"id": "en-SG", "label": "English (Singapore)"},
	{"id": "en-ZA", "label": "English (South Africa)"},
}

// Timezones are the IANA zones a task may pin. Empty (the default) aligns the browser to the
// proxy exit IP instead, which is what a real user's machine shows; pin only to override that.
var Timezones = []map[string]string{
	{"id": "America/New_York", "label": "New York (US Eastern)", "group": "Americas"},
	{"id": "America/Chicago", "label": "Chicago (US Central)", "group": "Americas"},
	{"id": "America/Denver", "label": "Denver (US Mountain)", "group": "Americas"},
	{"id": "America/Phoenix", "label": "Phoenix (US Arizona)", "group": "Americas"},
	{"id": "America/Los_Angeles", "label": "Los Angeles (US Pacific)", "group": "Americas"},
	{"id": "America/Anchorage", "label": "Anchorage (US Alaska)", "group": "Americas"},
	{"id": "Pacific/Honolulu", "label": "Honolulu (US Hawaii)", "group": "Americas"},
	{"id": "America/Toronto", "label": "Toronto", "group": "Americas"},
	{"id": "America/Vancouver", "label": "Vancouver", "group": "Americas"},
	{"id": "America/Mexico_City", "label": "Mexico City", "group": "Americas"},
	{"id": "America/Sao_Paulo", "label": "São Paulo", "group": "Americas"},
	{"id": "Europe/London", "label": "London", "group": "Europe"},
	{"id": "Europe/Dublin", "label": "Dublin", "group": "Europe"},
	{"id": "Europe/Paris", "label": "Paris", "group": "Europe"},
	{"id": "Europe/Berlin", "label": "Berlin", "group": "Europe"},
	{"id": "Europe/Amsterdam", "label": "Amsterdam", "group": "Europe"},
	{"id": "Europe/Zurich", "label": "Zurich", "group": "Europe"},
	{"id": "Europe/Stockholm", "label": "Stockholm", "group": "Europe"},
	{"id": "Europe/Madrid", "label": "Madrid", "group": "Europe"},
	{"id": "Europe/Rome", "label": "Rome", "group": "Europe"},
	{"id": "Asia/Shanghai", "label": "Shanghai / Beijing", "group": "Asia Pacific"},
	{"id": "Asia/Hong_Kong", "label": "Hong Kong", "group": "Asia Pacific"},
	{"id": "Asia/Taipei", "label": "Taipei", "group": "Asia Pacific"},
	{"id": "Asia/Tokyo", "label": "Tokyo", "group": "Asia Pacific"},
	{"id": "Asia/Seoul", "label": "Seoul", "group": "Asia Pacific"},
	{"id": "Asia/Singapore", "label": "Singapore", "group": "Asia Pacific"},
	{"id": "Asia/Kolkata", "label": "Kolkata (India)", "group": "Asia Pacific"},
	{"id": "Asia/Dubai", "label": "Dubai", "group": "Asia Pacific"},
	{"id": "Australia/Sydney", "label": "Sydney", "group": "Asia Pacific"},
	{"id": "Australia/Perth", "label": "Perth", "group": "Asia Pacific"},
	{"id": "Pacific/Auckland", "label": "Auckland", "group": "Asia Pacific"},
}

// CheckLocaleTimezone validates a task's or address's browser locale and pinned timezone against
// Locales and Timezones; an empty timezone (follow the exit IP) is valid.
func CheckLocaleTimezone(locale, timezone string) error {
	if !hasID(Locales, locale) {
		return fmt.Errorf("unsupported locale %q: use an English locale such as en-US", locale)
	}
	if timezone != "" && !hasID(Timezones, timezone) {
		return fmt.Errorf("unsupported timezone %q: pick one from the list or leave it empty to follow the proxy exit IP", timezone)
	}
	return nil
}

func hasID(items []map[string]string, id string) bool {
	for _, it := range items {
		if it["id"] == id {
			return true
		}
	}
	return false
}

// HomeRegions is HOME_REGIONS.
var HomeRegions = []map[string]string{
	{"name": "US West (San Jose)", "query": "San Jose", "group": "North America"},
	{"name": "US West (Phoenix)", "query": "Phoenix", "group": "North America"},
	{"name": "US East (Ashburn)", "query": "Ashburn", "group": "North America"},
	{"name": "US Midwest (Chicago)", "query": "Chicago", "group": "North America"},
	{"name": "Canada Southeast (Toronto)", "query": "Toronto", "group": "North America"},
	{"name": "Canada Southeast (Montreal)", "query": "Montreal", "group": "North America"},
	{"name": "Japan East (Tokyo)", "query": "Tokyo", "group": "Asia Pacific"},
	{"name": "Japan Central (Osaka)", "query": "Osaka", "group": "Asia Pacific"},
	{"name": "Singapore", "query": "Singapore", "group": "Asia Pacific"},
	{"name": "South Korea Central (Seoul)", "query": "Seoul", "group": "Asia Pacific"},
	{"name": "South Korea North (Chuncheon)", "query": "Chuncheon", "group": "Asia Pacific"},
	{"name": "Australia East (Sydney)", "query": "Sydney", "group": "Asia Pacific"},
	{"name": "Australia Southeast (Melbourne)", "query": "Melbourne", "group": "Asia Pacific"},
	{"name": "UK South (London)", "query": "London", "group": "Europe"},
	{"name": "UK West (Newport)", "query": "Newport", "group": "Europe"},
	{"name": "Germany Central (Frankfurt)", "query": "Frankfurt", "group": "Europe"},
	{"name": "Netherlands Northwest (Amsterdam)", "query": "Amsterdam", "group": "Europe"},
	{"name": "France Central (Paris)", "query": "Paris", "group": "Europe"},
	{"name": "Switzerland North (Zurich)", "query": "Zurich", "group": "Europe"},
	{"name": "Sweden Central (Stockholm)", "query": "Stockholm", "group": "Europe"},
	{"name": "Italy Northwest (Milan)", "query": "Milan", "group": "Europe"},
	{"name": "Spain Central (Madrid)", "query": "Madrid", "group": "Europe"},
	{"name": "Brazil East (Sao Paulo)", "query": "Sao Paulo", "group": "South America"},
	{"name": "India West (Mumbai)", "query": "Mumbai", "group": "Asia Pacific"},
	{"name": "UAE East (Dubai)", "query": "Dubai", "group": "Middle East"},
	{"name": "Israel Central (Jerusalem)", "query": "Jerusalem", "group": "Middle East"},
}

// USStates is US_STATES.
var USStates = []string{
	"Alabama", "Alaska", "Arizona", "Arkansas", "California", "Colorado", "Connecticut", "Delaware",
	"District of Columbia", "Florida", "Georgia", "Hawaii", "Idaho", "Illinois", "Indiana", "Iowa",
	"Kansas", "Kentucky", "Louisiana", "Maine", "Maryland", "Massachusetts", "Michigan", "Minnesota",
	"Mississippi", "Missouri", "Montana", "Nebraska", "Nevada", "New Hampshire", "New Jersey",
	"New Mexico", "New York", "North Carolina", "North Dakota", "Ohio", "Oklahoma", "Oregon",
	"Pennsylvania", "Rhode Island", "South Carolina", "South Dakota", "Tennessee", "Texas", "Utah",
	"Vermont", "Virginia", "Washington", "West Virginia", "Wisconsin", "Wyoming",
}

// CardBrands is CARD_BRANDS.
var CardBrands = map[string]map[string]string{
	"visa":       {"code": "001", "label": "Visa", "selector": "#card_type_001"},
	"mastercard": {"code": "002", "label": "Mastercard", "selector": "#card_type_002"},
	"amex":       {"code": "003", "label": "American Express", "selector": "#card_type_003"},
	"discover":   {"code": "004", "label": "Discover", "selector": "#card_type_004"},
}

// CardBrandOrder is the insertion order of CARD_BRANDS (Go maps are unordered).
var CardBrandOrder = []string{"visa", "mastercard", "amex", "discover"}

// DefaultProxyPresets is DEFAULT_PROXY_PRESETS.
var DefaultProxyPresets = []map[string]string{
	{"id": "local-socks", "label": "Local SOCKS5 (10808)", "url": "socks5://127.0.0.1:10808"},
	{"id": "local-http", "label": "Local HTTP (10809)", "url": "http://127.0.0.1:10809"},
	{"id": "direct", "label": "Direct (No Proxy)", "url": ""},
}

func copyPresets(in []map[string]string) []map[string]string {
	out := make([]map[string]string, 0, len(in))
	for _, p := range in {
		c := make(map[string]string, len(p))
		for k, v := range p {
			c[k] = v
		}
		out = append(out, c)
	}
	return out
}

// ParseProxyPresets parses the optional SELFHOST_PROXY_PRESETS env var (JSON array or
// 'Label=url;Label2=url2').
func ParseProxyPresets(raw string) []map[string]string {
	text := jsonval.Strip(raw)
	if text == "" {
		return copyPresets(DefaultProxyPresets)
	}
	if strings.HasPrefix(text, "[") {
		dec := json.NewDecoder(strings.NewReader(text))
		dec.UseNumber()
		var parsed, extra any
		if err := dec.Decode(&parsed); err == nil && dec.Decode(&extra) == io.EOF {
			{
				if list, ok := parsed.([]any); ok {
					var out []map[string]string
					for idx, it := range list {
						item, ok := it.(map[string]any)
						if !ok || !jsonval.Bool(item["label"]) {
							continue
						}
						out = append(out, map[string]string{
							"id":    jsonval.StringOr(item["id"], fmt.Sprintf("env-%d", idx+1)),
							"label": jsonval.Strip(jsonval.String(item["label"])),
							"url":   jsonval.Strip(jsonval.StringOr(item["url"], "")),
						})
					}
					if len(out) > 0 {
						return out
					}
				}
			}
		}
	}
	var out []map[string]string
	for idx, chunk := range strings.Split(text, ";") {
		part := jsonval.Strip(chunk)
		if part == "" || !strings.Contains(part, "=") {
			continue
		}
		label, url, _ := strings.Cut(part, "=")
		label = jsonval.Strip(label)
		url = jsonval.Strip(url)
		if label != "" {
			out = append(out, map[string]string{"id": fmt.Sprintf("env-%d", idx+1), "label": label, "url": url})
		}
	}
	if len(out) == 0 {
		return copyPresets(DefaultProxyPresets)
	}
	return out
}

// DetectCardBrand detects the card brand from leading BIN digits.
func DetectCardBrand(digits string) string {
	d := pyval.Digits(digits)
	if d == "" {
		return "visa"
	}
	if strings.HasPrefix(d, "4") {
		return "visa"
	}
	n := pyval.Len(d)
	if n >= 2 {
		if h := jsonval.TruncRunes(d, 2); h == "34" || h == "37" {
			return "amex"
		}
	}
	if n >= 2 {
		p2 := pyval.Atoi(jsonval.TruncRunes(d, 2))
		if p2 >= 51 && p2 <= 55 {
			return "mastercard"
		}
	}
	if n >= 4 {
		p4 := pyval.Atoi(jsonval.TruncRunes(d, 4))
		if p4 >= 2221 && p4 <= 2720 {
			return "mastercard"
		}
		if p4 == 6011 || (p4 >= 6440 && p4 <= 6499) {
			return "discover"
		}
	}
	if strings.HasPrefix(d, "65") {
		return "discover"
	}
	return "visa"
}

var wsRunRE = regexp.MustCompile(`[` + pyval.SpaceClass + `]+`)

// SplitCardholderName splits a full name into (first_name, last_name) for billing fields.
func SplitCardholderName(fullName string) (string, string) {
	cleaned := wsRunRE.ReplaceAllString(jsonval.Strip(fullName), " ")
	if cleaned == "" {
		return "", ""
	}
	parts := strings.Split(cleaned, " ")
	if len(parts) == 1 {
		return parts[0], parts[0]
	}
	return strings.Join(parts[:len(parts)-1], " "), parts[len(parts)-1]
}

var (
	expiryMYRE = regexp.MustCompile(`^(\p{Nd}{1,2})[` + pyval.SpaceClass + `]*[/\-.][` + pyval.SpaceClass + `]*(\p{Nd}{2,4})$`)
	expiryYMRE = regexp.MustCompile(`^(\p{Nd}{4})[` + pyval.SpaceClass + `]*[/\-.][` + pyval.SpaceClass + `]*(\p{Nd}{1,2})$`)
)

// ErrExpiry is the ValueError parse_expiry raises (a plain ValueError, not CardVaultError).
var ErrExpiry = errors.New("expiry must be MM/YYYY (e.g. 10/2029)")

// ParseExpiry parses '10/2029', '10/29', '2029-10', '10-2029' into ("MM", "YYYY").
func ParseExpiry(raw string) (string, string, error) {
	s := jsonval.Strip(raw)
	if m := expiryMYRE.FindStringSubmatch(s); m != nil {
		monthI := pyval.Atoi(m[1])
		yearS := m[2]
		var yearI int
		if pyval.Len(yearS) == 2 {
			yearI = 2000 + pyval.Atoi(yearS)
		} else {
			yearI = pyval.Atoi(yearS)
		}
		if monthI >= 1 && monthI <= 12 && yearI >= 2024 && yearI <= 2050 {
			return fmt.Sprintf("%02d", monthI), fmt.Sprint(yearI), nil
		}
	}
	if m := expiryYMRE.FindStringSubmatch(s); m != nil {
		yearI := pyval.Atoi(m[1])
		monthI := pyval.Atoi(m[2])
		if monthI >= 1 && monthI <= 12 && yearI >= 2024 && yearI <= 2050 {
			return fmt.Sprintf("%02d", monthI), fmt.Sprint(yearI), nil
		}
	}
	return "", "", ErrExpiry
}

var cardSplitRE = regexp.MustCompile(`[，,;\t|]+`)

func splitFields(line string) []string {
	var parts []string
	for _, p := range cardSplitRE.Split(line, -1) {
		if q := jsonval.Strip(p); q != "" {
			parts = append(parts, q)
		}
	}
	return parts
}

// CardSource is one (line_no, raw_record) pair yielded by iter_card_sources.
type CardSource struct {
	LineNo int
	Raw    string
}

// IterCardSources returns (line_no, raw_record) from either layout, without interpreting
// secrets:
//   - one card per line: 姓名，卡号，安全码，MM/YYYY
//   - one card per four lines: name, number, security code, MM/YYYY
//
// The error is the ValueError the Python generator raises (no records are returned then,
// matching list(iter_card_sources(text))).
func IterCardSources(text string) ([]CardSource, error) {
	type pend struct {
		lineno int
		part   string
	}
	var out []CardSource
	var pending []pend
	for i, raw := range jsonval.SplitLines(text) {
		lineno := i + 1
		line := strings.TrimLeft(jsonval.Strip(raw), "\ufeff")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := splitFields(line)
		if len(parts) >= 4 {
			if len(pending) > 0 {
				return nil, fmt.Errorf("line %d: incomplete card block", pending[0].lineno)
			}
			out = append(out, CardSource{lineno, line})
			continue
		}
		if len(parts) != 1 {
			return nil, fmt.Errorf("line %d: expected one field or four comma-separated fields", lineno)
		}
		pending = append(pending, pend{lineno, parts[0]})
		if len(pending) == 4 {
			joined := make([]string, 0, 4)
			for _, p := range pending {
				joined = append(joined, p.part)
			}
			out = append(out, CardSource{pending[0].lineno, strings.Join(joined, "，")})
			pending = nil
		}
	}
	if len(pending) > 0 {
		return nil, fmt.Errorf("line %d: incomplete card block", pending[0].lineno)
	}
	return out, nil
}

// ParseCardLine parses one '姓名，卡号，安全码，xx/xxxx' line (Chinese or ASCII comma/tab).
// An empty or comment line returns an empty map. Errors are plain ValueErrors.
func ParseCardLine(line string) (map[string]any, error) {
	raw := jsonval.Strip(line)
	if raw == "" || strings.HasPrefix(raw, "#") {
		return map[string]any{}, nil
	}
	parts := splitFields(raw)
	if len(parts) < 4 {
		return nil, errors.New("expected 4 fields: 姓名, 卡号, 安全码, MM/YYYY")
	}
	name, numberRaw, cvvRaw, expRaw := parts[0], parts[1], parts[2], parts[3]
	digits := pyval.Digits(numberRaw)
	cvv := pyval.Digits(cvvRaw)
	if n := pyval.Len(digits); n < 13 || n > 19 {
		return nil, errors.New("card number must be 13-19 digits")
	}
	if n := pyval.Len(cvv); n < 3 || n > 4 {
		return nil, errors.New("security code (CVV) must be 3-4 digits")
	}
	expMonth, expYear, err := ParseExpiry(expRaw)
	if err != nil {
		return nil, err
	}
	first, last := SplitCardholderName(name)
	brand := DetectCardBrand(digits)
	var label string
	if len(parts) >= 5 {
		label = parts[4]
	} else {
		label = CardBrands[brand]["label"] + " •••• " + pyval.Tail(digits, 4)
	}
	return map[string]any{
		"label":            label,
		"brand":            brand,
		"cardholder_name":  name,
		"cardholder_first": first,
		"cardholder_last":  last,
		"number":           digits,
		"cvv":              cvv,
		"exp_month":        expMonth,
		"exp_year":         expYear,
	}, nil
}

var parenRE = regexp.MustCompile(`\(([^)]+)\)`)

// RegionSearchQuery resolves a home-region label to the search string for the region combobox.
func RegionSearchQuery(regionName string) string {
	target := jsonval.Strip(regionName)
	if target == "" {
		return "San Jose"
	}
	lt := strings.ToLower(target)
	for _, item := range HomeRegions {
		if strings.ToLower(item["name"]) == lt || strings.ToLower(item["query"]) == lt {
			return item["query"]
		}
	}
	if m := parenRE.FindStringSubmatch(target); m != nil {
		return jsonval.Strip(m[1])
	}
	return target
}

// CountryDefaults is country_defaults: {"locale": ..., "timezone": ...}.
func CountryDefaults(countryName string) map[string]string {
	name := countryName
	if name == "" {
		name = "United States"
	}
	target := strings.ToLower(jsonval.Strip(name))
	for _, item := range Countries {
		if strings.ToLower(item["name"]) == target {
			return map[string]string{"locale": item["locale"], "timezone": item["timezone"]}
		}
	}
	return map[string]string{"locale": "en-US", "timezone": "America/Denver"}
}

const (
	asciiUpper   = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	asciiLower   = "abcdefghijklmnopqrstuvwxyz"
	asciiDigits  = "0123456789"
	safeSpecials = "!@#%^-_=+"
)

func randBelow(n int) int {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return int(v.Int64())
}

func choice(s string) byte { return s[randBelow(len(s))] }

// GenerateAutoPassword generates a password that meets the site page rules
// (default length 16, clamped to 12..32): 8-40 chars; >=1 upper, >=1 lower, >=1 digit,
// >=1 special; no spaces or ` ~ < > \.
func GenerateAutoPassword(length ...int) string {
	n := 16
	if len(length) > 0 {
		n = length[0]
	}
	n = max(12, min(n, 32))
	chars := []byte{choice(asciiUpper), choice(asciiLower), choice(asciiDigits), choice(safeSpecials)}
	pool := asciiUpper + asciiLower + asciiDigits + safeSpecials
	for len(chars) < n {
		chars = append(chars, choice(pool))
	}
	for i := len(chars) - 1; i > 0; i-- {
		j := randBelow(i + 1)
		chars[i], chars[j] = chars[j], chars[i]
	}
	return string(chars)
}

// BrowserKernels are the selectable browser engines (per-task or server default).
var BrowserKernels = []map[string]string{
	{
		"id":          "cloakbrowser",
		"label":       "CloakBrowser (Stealth Chromium)",
		"engine":      "chromium",
		"description": "C++-patched stealth Chromium with native Windows persona & Patchright CDP driver",
	},
	{
		"id":          "camoufox",
		"label":       "Camoufox (Stealth Firefox)",
		"engine":      "firefox",
		"description": "C++-patched stealth Firefox with bundled Windows fonts & distinct Gecko/TLS fingerprint",
	},
	{
		"id":          "chromium",
		"label":       "Patchright Chromium (Fallback)",
		"engine":      "chromium",
		"description": "Standard Patchright Chromium without C++ fingerprint overrides",
	},
}

// NormalizeBrowserKernel validates a browser kernel id. Empty is allowed when allowEmpty=true
// (meaning "use server default").
func NormalizeBrowserKernel(raw string, allowEmpty bool) (string, error) {
	k := strings.ToLower(strings.TrimSpace(raw))
	if k == "" {
		if allowEmpty {
			return "", nil
		}
		return "cloakbrowser", nil
	}
	for _, item := range BrowserKernels {
		if item["id"] == k {
			return k, nil
		}
	}
	return "", fmt.Errorf("browser_kernel must be one of: cloakbrowser, camoufox, chromium (or empty for default)")
}

// CatalogPayload is catalog_payload.
func CatalogPayload() map[string]any {
	brands := make([]map[string]any, 0, len(CardBrandOrder))
	for _, k := range CardBrandOrder {
		v := CardBrands[k]
		brands = append(brands, map[string]any{"id": k, "label": v["label"], "code": v["code"]})
	}
	return map[string]any{
		"countries":       Countries,
		"locales":         Locales,
		"timezones":       Timezones,
		"home_regions":    HomeRegions,
		"us_states":       USStates,
		"card_brands":     brands,
		"browser_kernels": BrowserKernels,
	}
}
